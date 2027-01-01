/**
 * HarnessSession — one task / conversation on the single harness.
 *
 * Owns:
 *   - the persisted session record + message transcript
 *   - the main HarnessRunner (one persistent kernel session)
 *   - the task file space (inputs + deliverables)
 *   - native subagent runs (persisted per run, streamed live)
 *   - turn lifecycle: queued → running → ready / accepted / attention / interrupted
 *   - SSE fan-out: persisted state/message events + ephemeral streaming deltas
 */
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { createLogger } from "../log.js";
import { normalizeRule } from "../hooks.js";
import { detectGitBranch } from "../projects.js";
import { restoreChildThinking } from "./kernel_backend.js";
import { HarnessRunner } from "./runner.js";
import { FileSpace } from "./files.js";
import { validateUserImages } from "./images.js";
import { resolveMessageReferences } from "./references.js";
import { TurnChangeTracker, summarizeTurnChangeRecord } from "./turn_changes.js";
import { normalizeCriteriaList, normalizeEvidence, evaluateGoalChecklist } from "./goal_criteria.js";
import { CONTRACT_STATUS, GOAL_CRITERION_STATUS } from "../kernel/contracts.js";
import { ArtifactManager } from "../artifacts/index.js";
import { DEFAULT_PRESET_KEY, getPreset, parseModeCommands, readOnlyDenyRule, taskFileWriteDenyRule } from "./presets.js";
import { SUBAGENT_TOOL_NAME } from "./subagent.js";

const log = createLogger("harness.session");

const DELTA_FLUSH_MS = 110;
const DELTA_FLUSH_CHARS = 600;
const ACTIVITY_LIMIT = 200;

// Keep only the child model's display streams. Never persist provider frames,
// signatures or tool argument deltas. A completed segment seals its live text.
function recordChildActivity(run, event) {
  const log = run.events;
  const last = log.at(-1);
  if (event.type === "tool_update") return;
  if (last?.partial && last.type === event.type) {
    if (event.partial) last.text += event.text;
    else log[log.length - 1] = event;
    return;
  }
  if (last?.partial) last.partial = false;
  if (log.length < ACTIVITY_LIMIT) log.push(event);
  else if (log.length === ACTIVITY_LIMIT) log.push({ type: "truncated", note: "后续活动未保存" });
}
const TERMINAL_OK = new Set(["ready", "accepted"]);
const BUSY_STATES = new Set(["queued", "running"]);

/**
 * 用户明确要求对交付物进行人工审阅/验收的措辞（BUG-11）：
 * 区分「请你帮我审查这份资料」（让代理审查用户资料，不进待验收）与
 * 「交付后等我审阅/验收」「完成后请审阅」（等待用户审阅正式交付物，进入待验收）。
 */
const USER_ACCEPTANCE_REQUEST_RE = /(?:完成后|交付后?|生成后?|修改后?|更新后?|做完后?|给我|交给我|等我|提交|供我?)(?:请|来|再)?(?:审阅|验收|评审|复核|确认|把关)|待我?(?:审阅|验收)|请验收|验收确认|给我把好关|帮我把?关/i;
const AGENT_REVIEWS_INPUT_RE = /(?:请你?|帮我|帮忙)(?:审查|审阅|审读|复核|复查|评审|review)(?:一下|下|这|该|那|上面|当前|附件|资料|文档|代码|文件|报告)/i;
const REVIEW_REQUEST_RE = /审阅|审查|审读|复核|复查|验收|评审|给我把好关|帮我把?关|cross[- ]?check|\breview\b/i;

/** 会话/本轮只读的范围取值（false = 关闭）。 */
const READ_ONLY_SCOPES = new Set(["turn", "session"]);

/** 是否是「明确要求用户审阅/验收交付物」的原话。 */
export function isReviewRequest(text) {
  const s = String(text ?? "");
  if (USER_ACCEPTANCE_REQUEST_RE.test(s)) return true;
  if (AGENT_REVIEWS_INPUT_RE.test(s)) return false;
  return REVIEW_REQUEST_RE.test(s);
}

function nowIso() {
  return new Date().toISOString();
}

function errorMessage(err) {
  return String(err?.message || err || "unknown error");
}

function statusError(message, status) {
  return Object.assign(new Error(message), { status });
}

export class HarnessSession {
  constructor(options = {}) {
    const record = options.record || {};
    this.store = options.store || null;
    this.events = options.events || null;
    this.engine = options.engine || null;
    this.hooks = options.hooks ?? null;
    this.skills = options.skills || null;
    this.approval = options.approval || null;
    this.memory = options.memory || null;
    this.telemetry = options.telemetry || null;
    this.automation = options.automation || null;
    this.mcpManager = options.mcpManager || null;
    this.pluginManager = options.pluginManager || null;
    this.manager = options.manager || null;
    this.approvalTimeoutMs = options.approvalTimeoutMs;
    this._runnerFactory = typeof options.runnerFactory === "function" ? options.runnerFactory : null;

    this.session_id = String(record.session_id || record.id || "");
    if (!this.session_id) throw new Error("HarnessSession requires session_id");
    this.title = String(record.title || "");
    this.presetKey = String(record.preset || DEFAULT_PRESET_KEY);
    this.preset = getPreset(this.presetKey) || getPreset(DEFAULT_PRESET_KEY);
    this.presetKey = this.preset.key;
    this.project_id = record.project_id || null;
    this.settings = {
      allow_browser: this.preset.allowBrowser,
      allow_computer: this.preset.allowComputer,
      thinking_level: "off",
      watchdog_timeout_ms: 120_000,
      ...(record.settings && typeof record.settings === "object" ? record.settings : {}),
    };
    // 只读范围（自然对话化 §02「用户对权限有最终控制」）：会话只读持久化在 settings
    // （只存 "session" 或 false，绝不把 "turn" 持久化成会话只读）；本轮只读只活到当前回合结束。
    // 预设自带只读（review / research）的旧会话保留既有权限。
    if (this.settings.read_only !== undefined) {
      this.settings.read_only = this.settings.read_only === "session" || this.settings.read_only === true
        ? "session"
        : false;
    }
    // 兼容旧的单一 preset，两个开关可以叠加在同一会话上。
    this.planMode = this.settings.plan_mode === true || this.presetKey === "plan";
    this.goalMode = this.settings.goal_mode === true || this.presetKey === "goal";
    this._turnReadOnly = null;
    this._turnTaskFileWrite = null;
    // 已绑定项目目录不可用时的原路径（null = 可用 / 未绑定）。禁止悄悄切换目录：
    // 不可用时本轮在隔离工作区执行并明确提示重新选择（自然对话化 §01）。
    this.projectUnavailablePath = null;
    const state = BUSY_STATES.has(record.state) ? record.state : (record.state || "idle");
    const savedReview = this.settings.workbench;
    this.settings.workbench = {
      preset: this.presetKey,
      state,
      error: record.error || null,
      ...(savedReview?.approved_plan ? { approved_plan: structuredClone(savedReview.approved_plan) } : {}),
      ...(savedReview?.pending_review ? { pending_review: structuredClone(savedReview.pending_review) } : {}),
      ...(savedReview?.accepted_review ? { accepted_review: structuredClone(savedReview.accepted_review) } : {}),
    };
    this.model = record.model || null;
    this.created_at = record.created_at || nowIso();
    this.updated_at = record.updated_at || this.created_at;
    this.last_message_at = record.last_message_at || null;
    this.error = record.error || null;

    this.messages = options.messages || this.store?.listHarnessMessages?.(this.session_id, { limit: 2000 }) || [];
    this.subruns = new Map();
    for (const run of options.subruns || this.store?.listHarnessSubruns?.(this.session_id) || []) {
      this.subruns.set(run.run_id, run);
    }
    this._restoredRuns = [...this.subruns.values()];
    this.fileSpace = options.fileSpace || new FileSpace({ sessionId: this.session_id, store: this.store, events: this.events });

    this._runner = null;
    this._runnerProjectSig = null;
    this._lastKnownProjectPath = null;
    this._queue = Promise.resolve();
    this._abortController = null;
    this._turnTimedOut = false;
    this._activeTurnId = null;
    this._disposed = false;
    this._deltaBuffer = [];
    this._deltaTimer = null;
    this._deltaChars = 0;
    // ask_user 的回合内挂起（06-interactive-paradigms.md §1）：随回合生灭、不落库——
    // 服务重启时进行中回合本就转 interrupted，asks 是活跃回合状态而非持久数据。
    this._pendingAsks = new Map();
    this._waitingApprovals = new Set();
  }

  get state() {
    return this.settings.workbench?.state || "idle";
  }

  get busy() {
    return this._savingMarkdown === true || BUSY_STATES.has(this.state);
  }

  get last_round_id() {
    return this._activeTurnId;
  }

  /* ------------------------------------------------------------- persistence */

  _persistState(state, error = null) {
    if (this._disposed) return;
    this.settings.workbench = { ...(this.settings.workbench || {}), preset: this.presetKey, state, error: error || null };
    this.error = error || null;
    this.updated_at = nowIso();
    try {
      this.store?.patchHarnessSession?.(this.session_id, {
        state,
        error: error || null,
        settings: this.settings,
        model: this.model || null,
        title: this.title,
        project_id: this.project_id,
      });
    } catch (err) {
      log.warn("persist session state failed:", err?.message || err);
    }
  }

  _setState(state, error = null) {
    if (this._disposed) return;
    this._persistState(state, error);
    void this._publish("state_changed", { state, error: error || null });
    void this._publish("updated", this.summary(), "server");
  }

  setTitle(title) {
    const clean = String(title || "").trim().slice(0, 120);
    if (!clean) return this.title;
    this.title = clean;
    // 立即取消排队/在途的自动标题任务，防止迟到结果覆盖或继续消耗额度。
    this._notifyAux("onTitleLocked", this);
    try {
      if (typeof this.store?.compareAndSaveTitle === "function" && typeof this.store?.getTitleState === "function") {
        // 仅更新标题相关列（绝不调用 patchHarnessSession，不触碰 updated_at / last_message_at 排序字段）。
        for (let attempt = 0; attempt < 4; attempt += 1) {
          const state = this.store.getTitleState(this.session_id);
          if (!state || state.exists === false) break;
          const nextTask = state.titleTask && state.titleTask.status !== "done"
            ? { ...state.titleTask, status: "skipped", reason: "locked", updatedAt: Date.now() }
            : undefined;
          const res = this.store.compareAndSaveTitle(this.session_id, {
            expectRevision: Number(state.titleRevision) || 0,
            title: this.title,
            titleSource: "manual",
            ...(nextTask !== undefined ? { titleTask: nextTask } : {}),
          });
          if (res?.ok || res?.reason === "missing_session") break;
        }
      } else {
        this.store?.patchHarnessSession?.(this.session_id, { title: this.title });
      }
    } catch (err) {
      log.warn("setTitle failed:", err?.message || err);
    }
    void this._publish("updated", this.summary(), "server");
    return this.title;
  }

  /* ----------------------------------------------------------------- events */

  async _publish(kind, payload = {}, sender = "harness") {
    if (this._disposed || !this.events?.publish) return null;
    try {
      return await this.events.publish({
        topic: `session.${this.session_id}.${kind}`,
        sender,
        payload,
        thread_id: `session:${this.session_id}`,
      });
    } catch (err) {
      log.warn("publish failed", kind, err?.message || err);
      return null;
    }
  }

  _publishEphemeral(payload) {
    if (this._disposed) return;
    try {
      this.events?.publishEphemeral?.({
        topic: `session.${this.session_id}.turn_event`,
        sender: "harness",
        payload,
        thread_id: `session:${this.session_id}`,
      });
    } catch (err) {
      log.debug("ephemeral publish failed", err?.message || err);
    }
  }

  _flushDeltas() {
    if (this._deltaTimer) {
      clearTimeout(this._deltaTimer);
      this._deltaTimer = null;
    }
    if (!this._deltaBuffer.length) return;
    const batch = this._deltaBuffer.splice(0);
    this._deltaChars = 0;
    // Merge consecutive same-kind deltas (same run, same stream) into one frame.
    const merged = [];
    for (const item of batch) {
      const last = merged.at(-1);
      if (last && last.run_id === item.run_id && last.kind === item.kind) {
        last.delta += item.delta;
      } else {
        merged.push({ ...item });
      }
    }
    for (const item of merged) {
      const run = item.run_id && this.subruns.get(item.run_id);
      let offset;
      if (run) {
        const type = item.kind === "thinking" ? "thinking" : "text_segment";
        const last = run.events.at(-1);
        offset = last?.partial && last.type === type ? Buffer.byteLength(last.text) : 0;
        recordChildActivity(run, { type, text: item.delta, partial: true });
      }
      this._publishEphemeral({
        type: "stream",
        kind: item.kind,
        delta: item.delta,
        ...(item.run_id ? { offset, run_id: item.run_id, tool_call_id: item.tool_call_id || null, agent: item.agent || null } : {}),
        turn_id: item.turn_id,
      });
    }
  }

  _bufferDelta(item) {
    this._deltaBuffer.push(item);
    this._deltaChars += item.delta.length;
    if (this._deltaChars >= DELTA_FLUSH_CHARS) {
      this._flushDeltas();
      return;
    }
    if (!this._deltaTimer) {
      this._deltaTimer = setTimeout(() => this._flushDeltas(), DELTA_FLUSH_MS);
      this._deltaTimer.unref?.();
    }
  }

  /* --------------------------------------------------------------- snapshots */

  usageTotals() {
    // summary() runs on every state publish (several per turn) while messages
    // only ever grow (appendHarnessMessage + push, incl. the DB-restore
    // constructor path). A count-validated memo skips the full scan on repeat
    // calls and can never drift from a fresh scan the way append-time
    // accumulation could — restore and any external append invalidate for free.
    const cache = this._usageTotalsCache ?? (this._usageTotalsCache = { count: -1, total: null });
    if (cache.count !== this.messages.length) {
      const total = { input: 0, output: 0, cache_read: 0, cache_write: 0, ms: 0, turns: 0 };
      for (const message of this.messages) {
        if (message.speaker !== "assistant") continue;
        const usage = message.meta?.usage;
        if (!usage && !message.meta?.ms) continue;
        total.turns += 1;
        total.input += Number(usage?.input) || 0;
        total.output += Number(usage?.output) || 0;
        total.cache_read += Number(usage?.cacheRead) || 0;
        total.cache_write += Number(usage?.cacheWrite) || 0;
        total.ms += Number(message.meta?.ms) || 0;
      }
      cache.count = this.messages.length;
      cache.total = total;
    }
    const total = cache.total;
    const subagents = { input: 0, output: 0, cache_read: 0, cache_write: 0, ms: 0, runs: 0 };
    for (const run of this.subruns.values()) {
      subagents.runs += 1;
      subagents.input += Number(run.usage?.input) || 0;
      subagents.output += Number(run.usage?.output) || 0;
      subagents.cache_read += Number(run.usage?.cacheRead) || 0;
      subagents.cache_write += Number(run.usage?.cacheWrite) || 0;
      subagents.ms += Number(run.ms) || 0;
    }
    return { ...total, subagents };
  }

  filesView() {
    return this.fileSpace.list().map((f) => ({
      file_id: f.file_id,
      path: f.path,
      name: path.posix.basename(f.path),
      description: f.description || "",
      tags: Array.isArray(f.tags) ? f.tags : [],
      updated_at: f.updated_at || null,
    }));
  }

  summary() {
    const files = this.fileSpace.list();
    // Reverse scan without copying the transcript (summary runs on every state publish).
    let last = null;
    for (let i = this.messages.length - 1; i >= 0; i -= 1) {
      if (this.messages[i].kind !== "system") {
        last = this.messages[i];
        break;
      }
    }
    return {
      session_id: this.session_id,
      id: this.session_id,
      title: this.title,
      preset: this.presetKey,
      preset_label: [this.planMode && "先规划", this.goalMode && "目标驱动"].filter(Boolean).join(" · ") || this.preset.label,
      plan_mode: this.planMode,
      goal_mode: this.goalMode,
      project_id: this.project_id,
      state: this.state,
      error: this.error || null,
      busy: this.busy,
      active: this._activeTurnId,
      model: this.model || null,
      created_at: this.created_at,
      updated_at: this.updated_at,
      last_message_at: this.last_message_at,
      message_count: this.messages.length,
      file_count: files.length,
      subrun_count: this.subruns.size,
      usage: this.usageTotals(),
      last_preview: last ? String(last.content || "").replace(/\s+/g, " ").slice(0, 140) : "",
      last_speaker: last?.speaker || null,
      // 自然对话化：只读范围、任务文件写入权限、项目目录可用性与正式交付验收绑定随 summary 广播。
      read_only: this.readOnlyScope() || false,
      allow_task_file_write: this._effectiveAllowTaskFileWrite(),
      project_unavailable: this.projectUnavailablePath || null,
      pending_review: this.settings.workbench?.pending_review || null,
      accepted_review: this.settings.workbench?.accepted_review || null,
      pending_asks: this.pendingAsksView(),
      plan_pending: this._planning() && this.state === "ready" && Boolean(this.settings.workbench.pending_review),
      latest_turn_changes: this.latestTurnChangesSummary(),
      goal_progress: this.goalProgressSummary(),
    };
  }

  _loadRawGoalChecklist() {
    if (this._goalChecklistCache !== undefined) return this._goalChecklistCache;
    const saved = this.store?.getHarnessGoalChecklist?.(this.session_id) || null;
    this._goalChecklistCache = saved;
    return saved;
  }

  _saveRawGoalChecklist(checklist) {
    const saved = this.store?.saveHarnessGoalChecklist?.(this.session_id, checklist) || {
      session_id: this.session_id,
      ...checklist,
    };
    this._goalChecklistCache = saved;
    return saved;
  }

  /** Live-evaluated Goal acceptance checklist (re-verifies artifact versions, source hashes & workspace revision). */
  goalChecklistView() {
    const raw = this._loadRawGoalChecklist();
    if (!raw && !this.goalMode) return null;
    const binding = this._resolveProjectBinding();
    return evaluateGoalChecklist(raw, {
      store: this.store,
      projectRoot: binding.projectDir || null,
      planning: this._planning(),
    });
  }

  goalProgressSummary() {
    const evaluated = this.goalChecklistView();
    if (!evaluated) return null;
    return {
      contract_status: evaluated.contract_status,
      plan_draft_only: evaluated.plan_draft_only,
      total: evaluated.total,
      passed: evaluated.passed,
      failed: evaluated.failed,
      blocked: evaluated.blocked,
      pending: evaluated.pending,
      stale: evaluated.stale,
      label: evaluated.label,
      all_passed: evaluated.all_passed,
    };
  }

  setGoalCriteria(rawCriteria, { actor = "agent" } = {}) {
    if (this._disposed) throw statusError("会话已关闭", 410);
    const planning = this._planning();
    const existing = this._loadRawGoalChecklist();
    const binding = this._resolveProjectBinding();
    const workspaceRevision = Number(existing?.workspace_revision) || 0;
    const criteria = normalizeCriteriaList(rawCriteria, {
      existing: existing?.criteria || [],
      planning,
      workspaceRevision,
      turnId: this._activeTurnId || null,
      projectRoot: binding.projectDir || null,
      store: this.store,
    });
    const next = {
      contract_status: planning ? CONTRACT_STATUS.DRAFT : (existing?.contract_status === CONTRACT_STATUS.DRAFT ? CONTRACT_STATUS.AGREED : (existing?.contract_status || CONTRACT_STATUS.AGREED)),
      plan_artifact_id: existing?.plan_artifact_id || this.settings.workbench?.approved_plan?.artifact_id || null,
      plan_version: existing?.plan_version ?? this.settings.workbench?.approved_plan?.version ?? null,
      workspace_revision: workspaceRevision,
      criteria,
      updated_at: Date.now(),
    };
    this._saveRawGoalChecklist(next);
    const evaluated = this.goalChecklistView();
    void this._publish("goal_updated", { actor, checklist: evaluated });
    void this._publish("updated", this.summary(), "server");
    return evaluated;
  }

  updateGoalCriterion(criterionId, patch = {}, { actor = "agent" } = {}) {
    if (this._disposed) throw statusError("会话已关闭", 410);
    const id = String(criterionId || "").trim();
    if (!id) throw statusError("请指定验收标准 ID（criterion_id）", 400);
    const existing = this._loadRawGoalChecklist();
    if (!existing || !Array.isArray(existing.criteria)) {
      throw statusError("当前会话尚未设定验收标准，请先调用 set_criteria 设定标准", 404);
    }
    const idx = existing.criteria.findIndex((c) => String(c.id) === id);
    if (idx < 0) throw statusError(`找不到验收标准：${id}`, 404);

    const planning = this._planning();
    const requestedStatus = patch.status !== undefined ? String(patch.status).trim().toLowerCase() : existing.criteria[idx].status;
    if (planning && (requestedStatus === GOAL_CRITERION_STATUS.PASSED || (Array.isArray(patch.evidence) && patch.evidence.length > 0))) {
      throw statusError("计划批准前仅允许拟定验收标准，不能标记通过或提交执行证据。", 409);
    }
    if (!Object.values(GOAL_CRITERION_STATUS).includes(requestedStatus)) {
      throw statusError("status 须为 pending、passed、failed 或 blocked", 400);
    }

    const binding = this._resolveProjectBinding();
    const workspaceRevision = Number(existing.workspace_revision) || 0;
    const now = Date.now();
    const prev = existing.criteria[idx];
    const nextEvidence = patch.evidence !== undefined
      ? (Array.isArray(patch.evidence) ? patch.evidence : []).map((ev) => normalizeEvidence(ev, {
          workspaceRevision,
          turnId: this._activeTurnId || null,
          projectRoot: binding.projectDir || null,
          store: this.store,
          now,
        }))
      : (prev.evidence || []);
    const nextDescription = patch.description !== undefined
      ? String(patch.description).trim().slice(0, 400)
      : prev.description;
    if (!nextDescription) throw statusError("验收标准描述不能为空", 400);

    const updatedItem = {
      ...prev,
      description: nextDescription,
      status: planning ? GOAL_CRITERION_STATUS.PENDING : requestedStatus,
      reason: patch.reason !== undefined ? String(patch.reason).trim().slice(0, 400) : (requestedStatus === GOAL_CRITERION_STATUS.PASSED ? "" : prev.reason || ""),
      evidence: planning ? [] : nextEvidence,
      manual_stale: false,
      stale_reason: "",
      verified_at: !planning && requestedStatus === GOAL_CRITERION_STATUS.PASSED && nextEvidence.length ? now : prev.verified_at ?? null,
      updated_at: now,
    };

    const nextCriteria = [...existing.criteria];
    nextCriteria[idx] = updatedItem;
    this._saveRawGoalChecklist({ ...existing, criteria: nextCriteria, updated_at: now });
    const evaluated = this.goalChecklistView();
    void this._publish("goal_updated", { actor, criterion_id: id, checklist: evaluated });
    void this._publish("updated", this.summary(), "server");
    return evaluated;
  }

  revalidateGoalCriterion(criterionId, { reason = "已请求重新验证" } = {}) {
    if (this._disposed) throw statusError("会话已关闭", 410);
    const id = String(criterionId || "").trim();
    const existing = this._loadRawGoalChecklist();
    if (!existing || !Array.isArray(existing.criteria)) {
      throw statusError("当前会话没有验收标准", 404);
    }
    const idx = existing.criteria.findIndex((c) => String(c.id) === id);
    if (idx < 0) throw statusError(`找不到验收标准：${id}`, 404);
    const now = Date.now();
    const prev = existing.criteria[idx];
    const staleReason = String(reason || "已请求重新验证").trim().slice(0, 300);
    const nextCriteria = [...existing.criteria];
    nextCriteria[idx] = {
      ...prev,
      manual_stale: true,
      stale_reason: staleReason,
      evidence: (prev.evidence || []).map((ev) => ({ ...ev, invalidated_at: now, stale_reason: staleReason })),
      updated_at: now,
    };
    this._saveRawGoalChecklist({ ...existing, criteria: nextCriteria, updated_at: now });
    const evaluated = this.goalChecklistView();
    void this._publish("goal_updated", { actor: "user", criterion_id: id, checklist: evaluated });
    void this._publish("updated", this.summary(), "server");
    return evaluated;
  }

  _onWorkspaceMutated(_info) {
    const existing = this._loadRawGoalChecklist();
    if (!existing) return;
    const next = {
      ...existing,
      workspace_revision: (Number(existing.workspace_revision) || 0) + 1,
      updated_at: Date.now(),
    };
    this._saveRawGoalChecklist(next);
  }

  async _handleGoalToolAction(params = {}) {
    const action = String(params.action || "").trim().toLowerCase();
    if (action === "get") {
      return this.goalChecklistView() || evaluateGoalChecklist(null, { planning: this._planning() });
    }
    if (action === "set_criteria") {
      return this.setGoalCriteria(params.criteria, { actor: "agent" });
    }
    if (action === "update_item") {
      return this.updateGoalCriterion(params.criterion_id, params, { actor: "agent" });
    }
    if (action === "mark_stale") {
      return this.revalidateGoalCriterion(params.criterion_id, { reason: params.reason || "证据已过期，需重新验证" });
    }
    throw statusError(`未知 action：${params.action}（可选 get / set_criteria / update_item / mark_stale）`, 400);
  }

  latestTurnChangesSummary() {
    try {
      if (this._latestTurnChanges === undefined) {
        this._latestTurnChanges = this.store?.getLatestHarnessTurnChanges?.(this.session_id) || null;
      }
      const latest = this._latestTurnChanges;
      if (!latest) return null;
      return {
        turn_id: latest.turn_id,
        capture_status: latest.capture_status,
        summary_state: latest.summary_state,
        controlled_count: latest.controlled_count,
        unattributed_count: latest.unattributed_count,
        warnings: latest.warnings || [],
        turn_status: latest.turn_status,
        is_git: Boolean(latest.is_git),
      };
    } catch {
      return null;
    }
  }

  turnChangesView({ limit = 20 } = {}) {
    try {
      const list = this.store?.listHarnessTurnChanges?.(this.session_id, { limit }) || [];
      return list.map((rec) => summarizeTurnChangeRecord(rec));
    } catch {
      return [];
    }
  }

  _planning() {
    return this.planMode && !this.settings.workbench.approved_plan;
  }

  // 批准针对用户看到的正式计划。任务文件可能在交付后被改成草稿，版本号相同也要核对内容。
  _currentPlan(binding) {
    if (!binding?.file_id) return false;
    const artifact = this.store.getArtifact(binding.artifact_id);
    if (artifact?.status !== "active" || artifact.current_version !== binding.version ||
        artifact.session_id !== this.session_id || artifact.file_id !== binding.file_id ||
        (artifact.project_id || null) !== this.project_id) return false;
    const version = this.store.getArtifactVersion(binding.artifact_id, binding.version);
    const file = this.fileSpace.get(binding.file_id);
    if (file?.path !== "计划.md" || !version?.content_hash) return false;
    try {
      const bytes = fs.readFileSync(this.fileSpace.absPath(file.path).abs);
      return crypto.createHash("sha256").update(bytes).digest("hex") === version.content_hash;
    } catch {
      return false;
    }
  }

  /* ------------------------------------------------------------------- ask */

  /** 当前挂起中的用户提问（快照/广播字段）。 */
  pendingAsksView() {
    if (!this._pendingAsks.size) return [];
    const out = [];
    for (const [id, entry] of this._pendingAsks) {
      out.push({ id, question: entry.question, options: [...entry.options], created_at: entry.createdAt });
    }
    return out;
  }

  /**
   * ask_user 工具的挂起点（06-interactive-paradigms.md §1）：注册提问、广播事件、
   * 返回等待用户回答的 Promise。答案由 answerAsk() 注入；超时/停止/销毁统一收口。
   */
  _handleAsk({ question, options = [], signal } = {}) {
    if (this._disposed || signal?.aborted || this._abortController?.signal.aborted) {
      return Promise.resolve({ status: "aborted", text: "本轮已停止，问题未获回答。" });
    }
    const text = String(question ?? "").trim();
    if (!text) return Promise.resolve({ status: "invalid", text: "问题不能为空" });
    const opts = [...new Set((Array.isArray(options) ? options : [])
      .map((o) => String(o ?? "").trim()).filter(Boolean))].slice(0, 4);
    const id = `ask-${crypto.randomUUID()}`;
    const createdAt = nowIso();
    const timeoutMs = Math.max(1000, Number(this.approvalTimeoutMs) || 10 * 60_000);
    return new Promise((resolveAsk) => {
      const abort = () => finish("aborted", "本轮已停止，问题未获回答。");
      const finish = (status, text) => {
        if (!this._pendingAsks.delete(id)) return;
        clearTimeout(timer);
        signal?.removeEventListener("abort", abort);
        this._resetWatchdog?.();
        void this._publish("ask_answered", { id, status });
        resolveAsk({ status, text });
      };
      const timer = setTimeout(() => finish("timeout", "用户未回应（等待超时）。请基于现有信息收尾，或说明缺少哪些确认。"), timeoutMs);
      this._pendingAsks.set(id, { question: text, options: opts, createdAt, finish });
      signal?.addEventListener("abort", abort, { once: true });
      this._resetWatchdog?.();
      void this._publish("ask_requested", { id, question: text, options: opts, created_at: createdAt });
    });
  }

  /**
   * 用户回答一条挂起的提问（POST /api/sessions/:id/asks/:askId/answer）。
   * 返回 answered 的提问对象；不存在或已回答返回 null（端点转 404/409）。
   */
  answerAsk(askId, text) {
    const id = String(askId ?? "").trim();
    const answer = String(text ?? "").trim();
    if (!id || !answer) return null;
    const entry = this._pendingAsks.get(id);
    if (!entry) return null;
    entry.finish("answered", answer);
    return { id, question: entry.question, options: [...entry.options], created_at: entry.createdAt, answer };
  }

  /** 停止/销毁时把挂起的提问统一收口，避免工具 Promise 悬空。 */
  _settleAsks(text) {
    for (const entry of this._pendingAsks.values()) entry.finish("aborted", text);
  }

  /**
   * 当前生效的只读范围（"turn" | "session" | "preset" | null）。
   * 预设自带只读 > 会话只读 > 本轮只读；都未启用时返回 null。
   */
  readOnlyScope() {
    if (this.preset.readOnly) return "preset";
    if (this.settings.read_only === "session") return "session";
    if (this._turnReadOnly === "turn") return "turn";
    return null;
  }

  /** 只读是否在本回合生效（供 runner 与工具闸门收口）。 */
  _effectiveReadOnly() {
    return this.readOnlyScope() !== null;
  }

  /**
   * 当前回合是否允许代理写入任务文件空间（task_file_save / task_file_move）。
   * 更严格的上层策略（preset 或会话 settings.task_file_write=false）始终优先。
   */
  _effectiveAllowTaskFileWrite() {
    if (this.preset.allowTaskFileWrite === false) return false;
    if (this.settings.task_file_write === false) return false;
    if (this._turnTaskFileWrite === false) return false;
    return true;
  }

  /**
   * 工具闸门的规则表：用户 hooks.json 规则 + 只读 / 禁写任务文件拒绝规则（排最前，deny 优先于 allow）。
   * 覆盖 preset / session / turn 全部只读来源，确保注册层与执行层规则一致。
   */
  _effectiveHooks() {
    const scope = this.readOnlyScope();
    const allowTaskFileWrite = this._effectiveAllowTaskFileWrite();
    if (!scope && allowTaskFileWrite) {
      return this.hooks ?? null;
    }
    const base = Array.isArray(this.hooks) ? this.hooks : this.hooks ? [this.hooks] : [];
    const rule = scope
      ? normalizeRule(readOnlyDenyRule(scope, { allowTaskFileWrite }), 0, "tool_call")
      : normalizeRule(taskFileWriteDenyRule(), 0, "tool_call");
    return [rule, ...base.filter((r) => r?.id !== rule.id)];
  }

  /** 会话级只读与任务文件写入开关（持久化到 settings，并同步到已缓存 runner）。 */
  setReadOnly(scope, { allowTaskFileWrite } = {}) {
    if (this.busy) throw statusError("本轮仍在运行，结束后再修改读写范围。", 409);
    if (scope !== undefined && scope !== null && scope !== false && scope !== "off" && scope !== "session") {
      throw statusError("read_only 须为 session、false 或 off", 400);
    }
    if (allowTaskFileWrite !== undefined && typeof allowTaskFileWrite !== "boolean") {
      throw statusError("task_file_write 须为布尔值", 400);
    }
    if (scope === "session") {
      this.settings.read_only = "session";
    } else if (scope === false || scope === "off") {
      // 预设只读不可解：只关闭可关闭的会话级覆盖，readOnlyScope() 仍返回 "preset"。
      if (!this.preset.readOnly) {
        this.settings.read_only = false;
      }
    }
    if (typeof allowTaskFileWrite === "boolean") {
      this.settings.task_file_write = this.preset.allowTaskFileWrite === false ? false : allowTaskFileWrite;
    }
    this._turnReadOnly = null;
    this._turnTaskFileWrite = null;
    if (this._runner) {
      this._runner.setReadOnly?.(this.readOnlyScope() || false);
      this._runner.setTaskFileWrite?.(this._effectiveAllowTaskFileWrite());
      this._runner.hooks = this._effectiveHooks();
    }
    try {
      this.store?.patchHarnessSession?.(this.session_id, { settings: this.settings });
    } catch (err) {
      log.warn("setReadOnly persist failed:", err?.message || err);
    }
    void this._publish("updated", this.summary(), "server");
    return this.snapshot();
  }

  snapshot() {
    for (const run of this._restoredRuns) restoreChildThinking(this.session_id, run);
    this._restoredRuns = [];
    return {
      ...this.summary(),
      settings: {
        ...this.settings,
        workbench: { ...(this.settings.workbench || {}) },
      },
      messages: this.messages,
      subruns: Array.from(this.subruns.values()).sort((a, b) => String(a.created_at).localeCompare(String(b.created_at))),
      files: this.filesView(),
      turn_changes: this.turnChangesView({ limit: 10 }),
      goal_checklist: this.goalChecklistView(),
      subagents: {
        enabled: this.preset.allowSubagents !== false,
        allowed: this.preset.allowSubagents === false ? [] : (this.preset.subagents ? [...this.preset.subagents] : null),
      },
    };
  }

  /* -------------------------------------------------------------- files/user */

  async saveInputFile(file, index = 0) {
    return this.fileSpace.save({
      name: `inputs/${index + 1}-${file.name}`,
      content: file.content,
      description: "任务输入资料",
      tags: ["input"],
      actor: "user",
    });
  }

  /* --------------------------------------------------------------- runner */

  resolveProject() {
    if (!this.project_id) return null;
    try {
      return this.store?.getProject?.(this.project_id) || null;
    } catch {
      return null;
    }
  }

  /**
   * 校验当前绑定项目的真实身份与有效根目录（H-01）：
   * - 未绑定项目：使用独立隔离工作区（不回退到默认项目）；
   * - 项目行已被删除：标示不可用、退回隔离工作区（绝不沿用旧目录或回退默认项目）；
   * - 项目目录在磁盘上失效或不是目录：标示不可用、退回隔离工作区，不私自重建；
   * - 项目目录恢复或修改到新路径：生成新签名，触发旧 Runner 失效与重建。
   */
  _resolveProjectBinding() {
    if (!this.project_id) {
      return { sig: "unbound", project: null, projectDir: null, projectUnavailable: null, deleted: false };
    }
    const project = this.resolveProject();
    if (!project) {
      const label = this._lastKnownProjectPath
        ? `${this._lastKnownProjectPath}（项目已删除）`
        : `项目已删除（${this.project_id}）`;
      return {
        sig: `deleted:${this.project_id}:${label}`,
        project: null,
        projectDir: null,
        projectUnavailable: label,
        deleted: true,
      };
    }
    const rawRoot = String(project.root_path || "").trim();
    if (rawRoot) this._lastKnownProjectPath = rawRoot;
    if (!rawRoot) {
      const label = `项目目录未配置（${this.project_id}）`;
      return {
        sig: `missing:${this.project_id}:${label}`,
        project: null,
        projectDir: null,
        projectUnavailable: label,
        deleted: false,
      };
    }
    try {
      if (fs.existsSync(rawRoot) && fs.statSync(rawRoot).isDirectory()) {
        let resolvedDir = path.resolve(rawRoot);
        try { resolvedDir = fs.realpathSync.native(resolvedDir); } catch { /* keep resolved */ }
        return {
          sig: `bound:${this.project_id}:${resolvedDir}`,
          project,
          projectDir: resolvedDir,
          projectUnavailable: null,
          deleted: false,
        };
      }
    } catch {
      /* treat as unavailable */
    }
    return {
      sig: `missing:${this.project_id}:${rawRoot}`,
      project: null,
      projectDir: null,
      projectUnavailable: rawRoot,
      deleted: false,
    };
  }

  /**
   * 当项目路径被修改、项目被删除或目录失效时使旧 Runner 与执行上下文失效（H-01）。
   */
  invalidateProjectBinding({ deleted = false, oldPath = null } = {}) {
    if (oldPath && !this._lastKnownProjectPath) this._lastKnownProjectPath = String(oldPath);
    try {
      this._runner?.dispose?.();
    } catch {
      /* ignore */
    }
    this._runner = null;
    this._runnerProjectSig = null;
    const binding = this._resolveProjectBinding();
    if (binding.projectUnavailable) {
      const prev = this.projectUnavailablePath;
      this.projectUnavailablePath = binding.projectUnavailable;
      if (prev !== binding.projectUnavailable) {
        void this._publish("project_unavailable", {
          project_id: this.project_id,
          path: binding.projectUnavailable,
          deleted: Boolean(deleted || binding.deleted),
          note: (deleted || binding.deleted)
            ? "原绑定项目已删除，请重新选择项目或解绑；在此之前代理只在隔离工作区执行，不会访问旧目录或默认项目。"
            : "项目目录不可用，请重新选择项目或解绑；在此之前代理只在隔离工作区执行。",
        });
      }
    } else if (this.projectUnavailablePath !== null) {
      this.projectUnavailablePath = null;
    }
    void this._publish("updated", this.summary(), "server");
  }

  ensureRunner() {
    const binding = this._resolveProjectBinding();
    const { project, projectDir, projectUnavailable, deleted } = binding;
    // 项目目录不可用 / 项目已删除：不悄悄换目录执行、不回退旧目录或默认项目——
    // 本轮退回隔离工作区并记录原路径，summary 与系统提示都会明确提示重新选择。
    if (projectUnavailable && this.projectUnavailablePath !== projectUnavailable) {
      this.projectUnavailablePath = projectUnavailable;
      void this._publish("project_unavailable", {
        project_id: this.project_id,
        path: projectUnavailable,
        deleted: Boolean(deleted),
        note: deleted
          ? "原绑定项目已删除，请重新选择项目或解绑；在此之前代理只在隔离工作区执行，不会访问旧目录或默认项目。"
          : "项目目录不可用，请重新选择项目或解绑；在此之前代理只在隔离工作区执行。",
      });
    } else if (!projectUnavailable && this.projectUnavailablePath !== null) {
      this.projectUnavailablePath = null;
      void this._publish("updated", this.summary(), "server");
    }
    if (this._runner && this._runner.engine === this.engine && this._runnerProjectSig === binding.sig) {
      return this._runner;
    }
    try {
      this._runner?.dispose?.();
    } catch {
      /* ignore */
    }
    this._runner = null;
    this._runnerProjectSig = binding.sig;
    const projectObj = projectDir
      ? { name: project?.name || "", root_path: projectDir, git_branch: detectGitBranch(projectDir) }
      : null;
    // 新客户端省略 preset（settings.promptless）→ 不注入默认任务话术（01-natural-dialog §03
    // 迁移原则：服务端逐步移除默认话术；旧客户端显式传 preset 与旧会话保持原样）。
    const omitPresetPrompt = ["plan", "goal"].includes(this.presetKey) ||
      (this.settings.promptless === true && this.preset.key === DEFAULT_PRESET_KEY);
    const preset = omitPresetPrompt ? { ...this.preset, prompt: "" } : this.preset;
    const scope = this.readOnlyScope();
    const options = {
      engine: this.engine,
      store: this.store,
      events: this.events,
      // 只读时把拒绝规则排进规则表最前（执行层闸门）；注册层另有 runner.readOnly。
      hooks: this._effectiveHooks(),
      skills: this.skills,
      approval: this.approval,
      approvalTimeoutMs: this.approvalTimeoutMs,
      memory: this.memory,
      telemetry: this.telemetry,
      automation: this.automation,
      mcpManager: this.mcpManager,
      pluginManager: this.pluginManager,
      sessionId: this.session_id,
      role: "main",
      initialTurnNumber: this.messages.filter((message) => message.speaker === "assistant").length,
      preset,
      fileSpace: this.fileSpace,
      project: projectObj,
      internalWorkspace: !projectDir,
      model: this.model || null,
      thinkingLevel: this.settings.thinking_level || "off",
      readOnly: this._effectiveReadOnly(),
      readOnlyScope: scope,
      projectUnavailable,
      disabledToolsets: [
        ...(preset.disabledToolsets || []),
        ...(Array.isArray(this.settings.disabled_toolsets) ? this.settings.disabled_toolsets : []),
      ],
      allowSubagents: preset.allowSubagents !== false && this.settings.subagents_enabled !== false,
      subagents: preset.subagents || null,
      allowBrowser: this.settings.allow_browser === true,
      allowComputer: this.settings.allow_computer !== undefined ? Boolean(this.settings.allow_computer) : Boolean(preset.allowComputer),
      allowTaskFileWrite: this._effectiveAllowTaskFileWrite(),
      runnerKey: "main",
      approvalContext: { roomId: this.session_id, botId: "main" },
      // ask_user 工具挂到 session 的提问注册点（tools.js askUserTools）。
      onAsk: (payload) => this._handleAsk(payload),
      // AF04: goal_criteria 工具与上下文挂起点。
      onGoalAction: (params) => this._handleGoalToolAction(params),
      getGoalChecklist: () => this.goalChecklistView(),
      // runner 跨回合复用，每次重建系统提示时再取当前阶段。
      modePrompt: () => {
        if (this._planning()) {
          return [getPreset("plan").prompt, this.goalMode
            ? "目标驱动也已开启。当前仅在计划中明确目标与可验证的验收标准，并可用 goal_criteria(action=\"set_criteria\") 保存草稿标准；批准前不可标记通过或开始执行，批准后再迭代验证。" : ""].join("\n");
        }
        const plan = this.settings.workbench.approved_plan;
        return [
          this.planMode && plan && `执行阶段：用户已批准《计划.md》v${plan.version}（file_id=${plan.file_id}）。读取并按计划执行，遵守本轮权限，完成后用 task_file_save(deliver=true) 正式交付结果。`,
          this.goalMode && getPreset("goal").prompt,
        ].filter(Boolean).join("\n");
      },
      onApprovalRequested: (request, detail) => {
        this._waitingApprovals.add(request.id);
        this._resetWatchdog?.();
        void this._publish("approval_requested", {
          id: request?.id,
          status: request?.status,
          tool: detail?.tool || null,
          reason: detail?.verdict?.reason || detail?.reason || null,
        });
      },
      onApprovalResolved: (info) => {
        this._waitingApprovals.delete(info.requestId);
        this._resetWatchdog?.();
        void this._publish("approval_resolved", info);
      },
    };
    this._runner = this._runnerFactory ? this._runnerFactory(options) : new HarnessRunner(options);
    return this._runner;
  }

  /* ------------------------------------------------------------------ say */

  setModel(modelId) {
    const next = modelId ? String(modelId).trim() : null;
    if (this.model === next) return;
    this.model = next;
    try {
      this.store?.patchHarnessSession?.(this.session_id, { model: this.model });
    } catch (err) {
      log.warn("persist session model failed:", err?.message || err);
    }
    if (this._runner && !this.busy) {
      try { this._runner.dispose?.(); } catch { /* ignore */ }
      this._runner = null;
    }
    void this._publish("updated", this.summary(), "server");
  }

  /**
   * 发送一条消息并排队执行一个回合。
   * @param {object} input
   * @param {"user"|"assistant"} [input.speaker]
   * @param {string} input.content 消息正文
   * @param {string} [input.markdown] 长文本（保存为任务文件后按 file_id 读取）
   * @param {Array<object>} [input.images] 已校验或待校验的图片附件（AF01）
   * @param {string} [input.imagePolicy] "require_vision" | "strip_images"
   * @param {string} [input.model] 切换本次及会话使用的模型
   * @param {string} [input.thinkingLevel] 本轮思考强度
   * @param {false|"turn"|"session"} [input.readOnly] 只读范围：
   *   "turn" 只约束本回合（回合结束自动失效）、"session" 持久化到会话设置。
   *   应用自身保存这条消息不受只读影响（保存消息与标题和代理写文件分开管理）。
   */
  async say({ speaker = "user", content, markdown, images = [], imagePolicy = "require_vision", references = [], confirmStale = false, resolvedReferences = null, model, thinkingLevel, readOnly, taskFileWrite, approvePlan } = {}) {
    if (this._disposed) throw statusError("会话已关闭", 410);
    if (
      readOnly !== undefined && readOnly !== null &&
      readOnly !== false && readOnly !== "off" &&
      !READ_ONLY_SCOPES.has(readOnly)
    ) {
      throw statusError("read_only 须为 turn、session、false 或 off", 400);
    }
    if (taskFileWrite !== undefined && typeof taskFileWrite !== "boolean") {
      throw statusError("task_file_write 须为布尔值", 400);
    }
    const stripImages = imagePolicy === "strip_images";
    const validatedImages = !stripImages && Array.isArray(images) && images.length > 0
      ? (images.every((img) => img && Buffer.isBuffer(img.buffer) && typeof img.base64 === "string")
          ? images
          : validateUserImages(images))
      : [];
    const refBundle = resolvedReferences
      ? resolvedReferences
      : resolveMessageReferences(references, {
          project: this.resolveProject(),
          session: this,
          artifactManager: this.store ? new ArtifactManager({ store: this.store }) : null,
          confirmStale: Boolean(confirmStale),
        });
    const metaReferences = refBundle?.metaReferences || [];
    const refPromptBlock = refBundle?.promptBlock || "";
    const modes = speaker === "user" ? parseModeCommands(content) : { text: String(content ?? "").trim() };
    const { text } = modes;
    if ((modes.plan || modes.goal) && approvePlan !== undefined) throw statusError("批准计划时不能同时切换任务模式", 400);
    if ((modes.plan || modes.goal) && !text && !markdown && !validatedImages.length && !metaReferences.length) throw statusError("请在命令后输入任务内容。", 400);
    if (!text && !markdown && !validatedImages.length && !metaReferences.length) throw statusError("content is required", 400);
    if (this.busy) throw statusError("任务正在执行，请等当前回合结束", 409);

    let approved = null;
    if (approvePlan !== undefined) {
      const pending = this.settings.workbench.pending_review;
      if (!this._planning() || this.state !== "ready" || !pending ||
          approvePlan?.artifact_id !== pending.artifact_id || approvePlan?.version !== pending.version ||
          !this._currentPlan(pending)) {
        throw statusError("计划已变化或当前没有待批准计划，请刷新并查看最新计划。", 409);
      }
      if (markdown || validatedImages.length || metaReferences.length || readOnly !== undefined) throw statusError("批准计划时不能同时附加资料或改变只读策略", 400);
      approved = { artifact_id: pending.artifact_id, version: pending.version, file_id: pending.file_id };
    }

    let instruction = text;
    let display = text;
    const savedImageMeta = [];
    const imageBlocks = [];
    if (markdown || validatedImages.length) {
      // Reserve this turn across asynchronous file_saved notifications.
      this._savingMarkdown = true;
      try {
        if (markdown) {
          const file = await this.fileSpace.save({
            name: `inputs/${crypto.randomUUID()}/长文本.md`,
            content: markdown, description: "输入的长文本", tags: ["input"], actor: "user",
          });
          if (this._disposed) throw statusError("会话已关闭", 410);
          display = [text, `长文本.md · ${file.file_id}`].filter(Boolean).join("\n\n");
          const purpose = text ? "这是本轮附带的资料。" : "这是本轮的完整用户输入。";
          instruction = [text, `${purpose}请用 task_file_read 读取长文本.md（file_id: ${file.file_id}），按 next 分页读完再处理。`]
            .filter(Boolean).join("\n\n");
        }
        for (const img of validatedImages) {
          const saved = await this.fileSpace.save({
            name: `inputs/images/${crypto.randomBytes(4).toString("hex")}-${img.name}`,
            bytes: img.buffer,
            description: `用户图片附件（${img.width}×${img.height}）`,
            tags: ["input", "image"],
            actor: "user",
          });
          if (this._disposed) throw statusError("会话已关闭", 410);
          savedImageMeta.push({
            file_id: saved.file_id,
            name: img.name,
            path: saved.path,
            mime_type: img.mimeType,
            bytes: img.bytes,
            width: img.width,
            height: img.height,
            sha256: img.sha256,
            sent_to_model: true,
          });
          imageBlocks.push({
            type: "image",
            data: img.base64,
            mimeType: img.mimeType,
            width: img.width,
            height: img.height,
          });
        }
      } finally {
        this._savingMarkdown = false;
      }
    }
    if (!display && savedImageMeta.length) {
      display = savedImageMeta.length === 1
        ? `[图片] ${savedImageMeta[0].name}`
        : `[图片] ${savedImageMeta.length} 张图片`;
    }
    if (!display && metaReferences.length) {
      display = metaReferences.map((r) => `@${r.label}`).join(" ");
    }
    if (refPromptBlock) {
      instruction = [instruction, refPromptBlock].filter(Boolean).join("\n\n");
    }
    if (!instruction && imageBlocks.length) {
      instruction = "请查看附带的图片并按用户意图回复。";
    }
    if (model && String(model).trim() && String(model).trim() !== this.model) {
      this.setModel(String(model).trim());
    }
    // 校验与长文本/图片落盘全部通过后才落定本轮 / 会话权限，失败绝不泄漏或污染后续回合。
    if (readOnly === "session") {
      this.settings.read_only = "session";
      if (typeof taskFileWrite === "boolean") this.settings.task_file_write = this.preset.allowTaskFileWrite !== false && taskFileWrite;
      try {
        this.store?.patchHarnessSession?.(this.session_id, { settings: this.settings });
      } catch (err) {
        log.warn("persist read_only failed:", err?.message || err);
      }
    } else if (readOnly === false || readOnly === "off") {
      if (!this.preset.readOnly) {
        this.settings.read_only = false;
        try {
          this.store?.patchHarnessSession?.(this.session_id, { settings: this.settings });
        } catch (err) {
          log.warn("persist read_only off failed:", err?.message || err);
        }
      }
    }
    // 普通追问（含修改计划）仍处于规划阶段，只有版本匹配的显式批准才能开始执行。
    const turnReadOnly = readOnly === "turn" || modes.plan || (this._planning() && !approved) ? "turn" : null;
    const turnTaskFileWrite = taskFileWrite === false ? false : null;
    this._turnReadOnly = turnReadOnly;
    this._turnTaskFileWrite = turnTaskFileWrite;

    const userMeta = {};
    if (savedImageMeta.length) userMeta.images = savedImageMeta;
    if (metaReferences.length) userMeta.references = metaReferences;
    const message = this.store.appendHarnessMessage(this.session_id, {
      speaker,
      content: display,
      kind: speaker === "user" ? "user" : speaker,
      ...(Object.keys(userMeta).length ? { meta: userMeta } : {}),
    });
    // 消息写入成功后才持久化开关。已经执行过的会话可用 /plan 发起新一轮规划。
    if (modes.goal) this.goalMode = this.settings.goal_mode = true;
    if (modes.plan) {
      if (!this._planning()) {
        delete this.settings.workbench.approved_plan;
        this.settings.workbench.pending_review = null;
        // Re-entering planning invalidates prior execution evidence on Goal checklist
        const existingGoal = this._loadRawGoalChecklist();
        if (existingGoal) {
          const now = Date.now();
          this._saveRawGoalChecklist({
            ...existingGoal,
            contract_status: CONTRACT_STATUS.DRAFT,
            criteria: (existingGoal.criteria || []).map((c) => ({
              ...c,
              status: GOAL_CRITERION_STATUS.PENDING,
              manual_stale: Boolean(c.evidence?.length),
              stale_reason: c.evidence?.length ? "已重新进入规划阶段，需在计划批准后重新验证" : "",
              updated_at: now,
            })),
            updated_at: now,
          });
        }
      }
      this.planMode = this.settings.plan_mode = true;
    }
    if (approved) {
      this.settings.workbench.approved_plan = approved;
      this.settings.workbench.pending_review = null;
      const existingGoal = this._loadRawGoalChecklist();
      if (existingGoal) {
        this._saveRawGoalChecklist({
          ...existingGoal,
          contract_status: CONTRACT_STATUS.AGREED,
          plan_artifact_id: approved.artifact_id,
          plan_version: approved.version,
          updated_at: Date.now(),
        });
        void this._publish("goal_updated", { actor: "user", checklist: this.goalChecklistView() });
      }
    }
    this.messages.push(message);
    this.last_message_at = message.ts;
    this.updated_at = message.ts;
    void this._publish("message", { message });
    if (speaker === "user") this._notifyAux("onUserMessageSaved", this, this._titleTurn(message, text, markdown));
    this._enqueueTurn({ instruction, images: imageBlocks, thinkingLevel, userText: text, userMessageSeq: message.seq, turnReadOnly, turnTaskFileWrite });
    return { status: "accepted", session_id: this.session_id, message };
  }

  /** 辅助服务通知（fire-and-forget）：manager.aux 未注入时零开销。 */
  _notifyAux(method, ...args) {
    try {
      const hook = this.manager?.aux?.[method];
      if (typeof hook === "function") Promise.resolve(hook(...args)).catch((err) => {
        log.debug(`aux ${method} failed`, err?.message || err);
      });
    } catch (err) {
      log.debug(`aux ${method} failed`, err?.message || err);
    }
  }

  /**
   * 标题服务的回合输入（TitleTurn）：typed text 优先；markdown_input 的 pastedText 用原始文本
   * （绝不用临时文件名「长文本.md」）；attachmentNames 为会话文件空间里的输入资料，排除临时粘贴文件。
   */
  _titleTurn(message, text, markdown) {
    const pasted = typeof markdown === "string" ? markdown.trim() : "";
    const pastedPathPattern = /^inputs\/[0-9a-f-]{36}\/长文本\.md$/i;
    const attachmentNames = this.fileSpace.list()
      .filter((f) => Array.isArray(f.tags) && f.tags.includes("input") && !f.tags.includes("pasted_text") && !pastedPathPattern.test(String(f.path || "")))
      .map((f) => path.posix.basename(f.path));
    return { seq: message.seq, text: String(text ?? ""), ...(pasted ? { pastedText: pasted } : {}), attachmentNames };
  }

  _enqueueTurn({ instruction, images = [], thinkingLevel, userText = "", userMessageSeq = null, turnReadOnly = null, turnTaskFileWrite = null }) {
    if (this._disposed) return this._queue;
    this._persistState("queued", null);
    void this._publish("state_changed", { state: "queued", error: null });
    void this._publish("updated", this.summary(), "server");
    this._queue = this._queue
      .then(() => this._runTurn({ instruction, images, thinkingLevel, userText, userMessageSeq, turnReadOnly, turnTaskFileWrite }))
      .catch((err) => {
        if (this._disposed) return;
        log.error("turn queue failed", err?.stack || err);
        this._persistState("attention", errorMessage(err));
        void this._publish("state_changed", { state: "attention", error: errorMessage(err) });
      });
    return this._queue;
  }

  /** Resolves when all queued turns of this session have finished. */
  waitForIdle() {
    return this._queue;
  }

  steer(turnId, content) {
    const text = typeof content === "string" ? content.trim() : "";
    if (!text) throw statusError("请输入插话内容", 400);
    if (!turnId || turnId !== this._activeTurnId || !this._abortController ||
        this._abortController.signal.aborted || !this._turnTimeline || !this._runner?.steer?.(text)) {
      throw statusError("当前回合尚未就绪或已结束，插话未发送", 409);
    }
    // Keep the intervention next to the step it interrupted. Only the kernel's
    // steered event confirms that the text actually entered model history.
    this._turnTimeline.push({ type: "steering", text, delivered: false });
    this._publishEphemeral({ type: "steering", text, turn_id: turnId });
    return { turn_id: turnId, queued: true };
  }

  abort(reason = "已手动停止") {
    if (!this.busy) return false;
    // 先收口挂起的提问再中止回合（06-interactive-paradigms.md §1 停止语义）。
    this._settleAsks("用户已停止本轮，问题未获回答。");
    if (!this._abortController || this._abortController.signal.aborted) return false;
    try {
      this._abortController.abort(new Error(reason));
      return true;
    } catch {
      return false;
    }
  }

  abortRound(reason = "已手动停止") {
    return this.abort(reason);
  }

  /* --------------------------------------------------------------- turn work */

  _handleTurnEvent(evt, turnId, timeline) {
    if (this._disposed || !evt || !evt.type) return;
    if (evt.type === "steered") {
      const pending = timeline.find((e) => e.type === "steering" && !e.delivered && e.text === evt.text);
      if (pending) pending.delivered = true;
    }
    // Flush pending chunks before a boundary, including abort. This keeps
    // tool calls, thinking and visible text in the same order on replay.
    if (evt.type === "subagent_finished" || evt.type === "text_segment" ||
        (evt.type === "subagent_activity" && !["text_delta", "thinking_delta", "tool_update"].includes(evt.event?.type))) {
      this._flushDeltas();
    }
    // 1) Persisted timeline construction.
    if (evt.type === "text_segment") {
      const text = String(evt.text || "").trim();
      if (text) timeline.push({ type: "text", text });
    } else if (evt.type === "tool_start") {
      if (evt.tool === SUBAGENT_TOOL_NAME) {
        const args = evt.args || {};
        const mode = Array.isArray(args.tasks) ? "parallel" : Array.isArray(args.chain) ? "chain" : "single";
        timeline.push({
          type: "subagent_call",
          tool_call_id: evt.toolCallId || null,
          name: evt.tool,
          mode,
          ok: null,
          ms: null,
          subrun_ids: [],
        });
      } else {
        timeline.push({
          type: "tool",
          tool_call_id: evt.toolCallId || null,
          name: evt.tool || "tool",
          args_preview: JSON.stringify(evt.args ?? {}).slice(0, 300),
          ok: null,
          ms: null,
        });
      }
    } else if (evt.type === "tool_end") {
      const item = [...timeline].reverse().find((entry) =>
        (entry.type === "tool" || entry.type === "subagent_call") && entry.tool_call_id === evt.toolCallId && entry.ok === null);
      if (item) {
        item.ok = !evt.error;
        item.ms = Number(evt.ms) || null;
      }
    } else if (evt.type === "subagent_started") {
      let item = [...timeline].reverse().find((entry) => entry.type === "subagent_call" && entry.ok === null);
      if (!item) {
        item = { type: "subagent_call", tool_call_id: evt.tool_call_id || null, name: SUBAGENT_TOOL_NAME, mode: evt.mode || "single", ok: null, ms: null, subrun_ids: [] };
        timeline.push(item);
      }
      if (evt.run_id && !item.subrun_ids.includes(evt.run_id)) item.subrun_ids.push(evt.run_id);
      const run = {
        session_id: this.session_id,
        run_id: evt.run_id,
        tool_call_id: evt.tool_call_id || null,
        parent_run_id: null,
        mode: evt.mode || "single",
        agent: evt.agent || "worker",
        task: evt.task || "",
        status: "running",
        result: null,
        error: null,
        usage: null,
        ms: null,
        events: [],
        created_at: nowIso(),
        updated_at: nowIso(),
        turn_id: turnId,
      };
      this.subruns.set(evt.run_id, run);
      try {
        this.store?.upsertHarnessSubrun?.(this.session_id, run);
      } catch (err) {
        log.warn("persist subrun start failed:", err?.message || err);
      }
    } else if (evt.type === "subagent_activity") {
      const run = this.subruns.get(evt.run_id);
      const inner = evt.event;
      if (run && inner && inner.type !== "text_delta" && inner.type !== "thinking_delta") {
        recordChildActivity(run, inner);
      }
    } else if (evt.type === "subagent_finished") {
      const run = this.subruns.get(evt.run_id);
      if (run) {
        run.status = evt.status || "done";
        run.result = evt.result ?? "";
        run.error = evt.error || null;
        run.usage = evt.usage || null;
        run.model = evt.model || null;
        run.ms = Number(evt.ms) || 0;
        if (!run.events.length && Array.isArray(evt.activity)) run.events = evt.activity.slice(0, ACTIVITY_LIMIT);
        evt = { ...evt, activity: run.events };
        run.updated_at = nowIso();
        try {
          this.store?.upsertHarnessSubrun?.(this.session_id, run);
        } catch (err) {
          log.warn("persist subrun finish failed:", err?.message || err);
        }
        try {
          if (run.usage && (run.usage.input || run.usage.output)) {
            this.store?.addUsage?.({
              bot_id: "subagent",
              room_id: this.session_id,
              model: `${this.engine?.provider || "provider"}/${run.model || this.model || this.engine?.defaultModelId || ""}`,
              input_tokens: Number(run.usage.input) || 0,
              output_tokens: Number(run.usage.output) || 0,
              cache_read_tokens: Number(run.usage.cacheRead) || 0,
              cache_write_tokens: Number(run.usage.cacheWrite) || 0,
              ms: run.ms || 0,
              ttft_ms: 0,
              tps: 0,
            });
          }
        } catch (err) {
          log.debug("subrun usage record failed", err?.message || err);
        }
      }
    }

    // 2) Live SSE fan-out. Persisted-facing events go out immediately, deltas are batched.
    if (evt.type === "text_delta" || evt.type === "thinking_delta") {
      this._bufferDelta({
        kind: evt.type === "text_delta" ? "text" : "thinking",
        delta: evt.delta || "",
        run_id: null,
        agent: null,
        tool_call_id: null,
        turn_id: turnId,
      });
      return;
    }
    if (evt.type === "subagent_activity" && ["text_delta", "thinking_delta"].includes(evt.event?.type)) {
      this._bufferDelta({
        kind: evt.event.type === "thinking_delta" ? "thinking" : "text",
        delta: evt.event.delta || "",
        run_id: evt.run_id,
        agent: evt.agent || null,
        tool_call_id: evt.tool_call_id || null,
        turn_id: turnId,
      });
      return;
    }
    if (evt.type === "tool_update" || (evt.type === "subagent_activity" && evt.event?.type === "tool_update")) return;
    const { type, ...rest } = evt;
    this._publishEphemeral({ type, ...rest, turn_id: turnId });
  }

  async _runTurn({ instruction, images = [], thinkingLevel, userText = "", userMessageSeq = null, turnReadOnly = null, turnTaskFileWrite = null }) {
    if (this._disposed) return;
    this._turnReadOnly = turnReadOnly;
    this._turnTaskFileWrite = turnTaskFileWrite;
    this._flushDeltas();
    this._deltaBuffer.length = 0;
    this._deltaChars = 0;
    const turnId = `${Date.now().toString(36)}-${crypto.randomBytes(2).toString("hex")}`;
    this._activeTurnId = turnId;
    this._turnTimedOut = false;
    this._persistState("running", null);
    void this._publish("state_changed", { state: "running", turn_id: turnId });
    void this._publish("turn_started", { turn_id: turnId });
    this._notifyAux("onTurnStarted", this);

    const controller = new AbortController();
    this._abortController = controller;
    const startedAt = Date.now();
    const timeline = [];
    this._turnTimeline = timeline;
    const subrunIds = [];
    const watchdogMs = Math.max(1000, Number(this.settings.watchdog_timeout_ms) || 120_000);
    let idleTimer = null;
    const touchWindow = Math.max(50, Math.min(1000, Math.floor(watchdogMs / 4)));
    let lastTouchMs = 0;
    const touch = () => {
      if (this._disposed) return;
      const now = Date.now();
      if (now - lastTouchMs < touchWindow) return;
      lastTouchMs = now;
      if (idleTimer) clearTimeout(idleTimer);
      // 人工等待由提问和审批各自的 TTL 限制。最后一条处理完再重新计算空闲时间。
      if (this._pendingAsks.size || this._waitingApprovals.size) return;
      idleTimer = setTimeout(() => {
        this._turnTimedOut = true;
        try {
          controller.abort(new Error(`执行超时：${Math.round(watchdogMs / 1000)} 秒没有进展，已停止。`));
        } catch {
          /* ignore */
        }
      }, watchdogMs);
      idleTimer.unref?.();
    };
    this._resetWatchdog = () => { lastTouchMs = -Infinity; touch(); };
    this._resetWatchdog();

    let result = null;
    let thrown = null;
    // BUG-11：本回合通过三道判断正式交付的产物版本列表（(artifact_id, version)），
    // 取代原先只看新 file_id 的 filesBefore 启发式（草稿不进、更新 v1→v2 同样可进待验收）。
    const turnDeliveries = [];
    const skillsUsedThisTurn = new Set();
    let runner = null;
    const bindingBeforeTurn = this._resolveProjectBinding();
    let changeTracker = null;
    try {
      runner = this.ensureRunner();
      const effectiveRoot = bindingBeforeTurn.projectDir || (bindingBeforeTurn.projectUnavailable ? null : (runner?.cwd || null));
      changeTracker = new TurnChangeTracker({
        sessionId: this.session_id,
        turnId,
        projectId: this.project_id || null,
        projectRoot: effectiveRoot,
        cwd: bindingBeforeTurn.projectUnavailable ? null : (runner?.cwd || null),
      }).begin();
      if (bindingBeforeTurn.projectUnavailable) {
        changeTracker.captureIncomplete = true;
        changeTracker.warnings.push(`项目目录不可用（${bindingBeforeTurn.projectUnavailable}），无法完整捕获项目改动`);
      }
      if (runner) {
        const scope = this.readOnlyScope();
        runner.setReadOnly?.(scope || false);
        runner.setTaskFileWrite?.(this._effectiveAllowTaskFileWrite());
        runner.hooks = this._effectiveHooks();
      }
      result = await runner.run({
        prompt: instruction,
        images,
        signal: controller.signal,
        thinkingLevel,
        strictThinkingLevel: thinkingLevel !== undefined && thinkingLevel !== "off",
        turnId,
        messageSeq: userMessageSeq,
        changeTracker,
        onWorkspaceMutated: (info) => this._onWorkspaceMutated?.(info),
        onArtifactDelivered: (delivery) => {
          if (delivery?.artifact_id && Number(delivery?.version) >= 1) {
            turnDeliveries.push(delivery);
          }
        },
        onEvent: (evt) => {
          if (this._disposed) return;
          touch();
          if (evt?.type === "subagent_started" && evt.run_id) subrunIds.push(evt.run_id);
          if (evt?.type === "tool_start" && evt?.tool === "skill_invoke" && evt?.args?.name) {
            skillsUsedThisTurn.add(String(evt.args.name));
          }
          this._handleTurnEvent(evt, turnId, timeline);
        },
      });
    } catch (err) {
      thrown = errorMessage(err);
    } finally {
      this._resetWatchdog = null;
      this._waitingApprovals.clear();
      this._settleAsks("本轮已结束，问题未获回答。");
      if (idleTimer) clearTimeout(idleTimer);
      if (this._abortController === controller) {
        this._abortController = null;
        this._turnTimeline = null;
      }
      this._flushDeltas();
      this._turnReadOnly = null;
      this._turnTaskFileWrite = null;
      if (runner && !this._disposed) {
        runner.setReadOnly?.(this.readOnlyScope() || false);
        runner.setTaskFileWrite?.(this._effectiveAllowTaskFileWrite());
        runner.hooks = this._effectiveHooks();
      }
    }

    // BUG-10：删会话后所有迟到回写（模型结果、消息入库、usage、状态回写、SSE 广播、aux 通知）全部丢弃。
    if (this._disposed || (this.store?.getHarnessSession && !this.store.getHarnessSession(this.session_id))) {
      if (this._activeTurnId === turnId) this._activeTurnId = null;
      return;
    }

    const aborted = Boolean(controller.signal.aborted || result?.aborted || this._turnTimedOut);
    const userStopped = aborted && !this._turnTimedOut;
    const rawError = thrown || result?.error || null;
    const failed = Boolean(rawError) && !aborted;
    const content = (Array.isArray(result?.segments) && result.segments.length
      ? result.segments.join("\n\n")
      : String(result?.text || "")).trim();
    if (content && !timeline.some((entry) => entry.type === "text")) {
      timeline.unshift({ type: "text", text: content });
    }
    const errorText = aborted
      ? (result?.error || (this._turnTimedOut ? `执行超时（${Math.round(watchdogMs / 1000)} 秒没有进展）` : "已手动停止"))
      : (failed ? rawError : null);
    // 规划阶段仅把正式交付且未被覆盖的计划送审。普通追问不影响仍然有效的计划。
    const latestDelivery = this._planning()
      ? turnDeliveries.findLast((delivery) => this._currentPlan(delivery))
      : turnDeliveries.at(-1);
    const stateAfter = this._stateAfterTurn({
      latestDelivery,
      userStopped,
      aborted,
      failed,
      turnDeliveries,
      userText,
      skillsUsed: skillsUsedThisTurn,
    });
    // BUG-11：进入待验收时严格绑定本轮最新正式交付的 (artifact_id, version)。
    if (stateAfter === "ready" && latestDelivery) {
      this.settings.workbench = {
        ...(this.settings.workbench || {}),
        pending_review: {
          artifact_id: latestDelivery.artifact_id,
          version: Number(latestDelivery.version),
          file_id: latestDelivery.file_id || null,
          title: latestDelivery.title || "",
          turn_id: turnId,
          deliveries: turnDeliveries.map((d) => ({
            artifact_id: d.artifact_id,
            version: Number(d.version),
            file_id: d.file_id || null,
            title: d.title || "",
          })),
        },
        accepted_review: null,
      };
    } else if (this._planning()) {
      if (stateAfter !== "ready") this.settings.workbench.pending_review = null;
    } else if (turnDeliveries.length > 0 && this.settings.workbench?.pending_review) {
      // 非审阅回合更新了同一产物版本，旧待验收绑定失效。
      const pending = this.settings.workbench.pending_review;
      if (turnDeliveries.some((d) => d.artifact_id === pending.artifact_id)) {
        this.settings.workbench = { ...(this.settings.workbench || {}), pending_review: null };
      }
    }

    // Finalize and persist AF03 turn project changes even on failure, timeout, or manual user stop!
    let turnChangeRecord = null;
    if (changeTracker) {
      try {
        const rawChanges = changeTracker.finalize({
          turnStatus: aborted ? "aborted" : (failed ? "failed" : "completed"),
          aborted,
          error: errorText,
        });
        turnChangeRecord = this.store?.saveHarnessTurnChanges?.(rawChanges) || rawChanges;
        this._latestTurnChanges = turnChangeRecord;
      } catch (err) {
        log.warn("finalize turn changes failed:", err?.message || err);
      }
    }

    // The subagent tool awaits the child handles. Never infer child termination
    // from the parent's AbortSignal alone, including on exceptional exits.
    const childStates = subrunIds.map((id) => this.subruns.get(id)?.status || "unknown");
    let message = null;
    try {
      message = this.store.appendHarnessMessage(this.session_id, {
        speaker: "assistant",
        content,
        kind: "assistant",
        meta: {
          turn_id: turnId,
          steps: result?.steps ?? null,
          preset: this.presetKey,
          model: result?.model || this.model || null,
          ms: Number(result?.ms) || (Date.now() - startedAt),
          usage: result?.usage || null,
          telemetry: result?.telemetry || null,
          ...(result?.task_effort ? { task_effort: result.task_effort } : {}),
          tools_used: Array.isArray(result?.toolsUsed) ? result.toolsUsed : [],
          timeline,
          subrun_ids: subrunIds,
          ...(turnChangeRecord ? {
            turn_changes: {
              turn_id: turnChangeRecord.turn_id,
              capture_status: turnChangeRecord.capture_status,
              summary_state: turnChangeRecord.summary_state,
              controlled_count: turnChangeRecord.controlled_count,
              unattributed_count: turnChangeRecord.unattributed_count,
            },
          } : {}),
          ...(aborted ? { aborted: true, child_states: childStates } : {}),
          ...(errorText ? { error: errorText } : {}),
        },
      });
      this.messages.push(message);
      this.last_message_at = message.ts;
      if (turnChangeRecord && message?.seq != null) {
        turnChangeRecord.message_seq = message.seq;
        try { this.store?.saveHarnessTurnChanges?.(turnChangeRecord); } catch { /* ignore */ }
      }
    } catch (err) {
      log.error("persist assistant message failed:", err?.message || err);
    }

    // usage accounting for the main harness turn
    try {
      const usage = result?.usage;
      if (usage && (usage.input || usage.output)) {
        const telemetry = result?.telemetry || {};
        this.store?.addUsage?.({
          bot_id: "harness",
          room_id: this.session_id,
          model: `${this.engine?.provider || "provider"}/${result?.model || this.model || this.engine?.defaultModelId || ""}`,
          input_tokens: Number(usage.input) || 0,
          output_tokens: Number(usage.output) || 0,
          cache_read_tokens: Number(usage.cacheRead) || 0,
          cache_write_tokens: Number(usage.cacheWrite) || 0,
          ms: Number(result?.ms) || 0,
          ttft_ms: telemetry.ttft_ms || 0,
          tps: telemetry.tps || 0,
        });
      }
    } catch (err) {
      log.debug("addUsage failed", err?.message || err);
    }

    // 主动停止不把会话标成异常：停止原因留在消息 meta（时间轴可见），会话状态干净。
    this._persistState(stateAfter, userStopped ? null : errorText);
    if (turnChangeRecord) {
      void this._publish("changes_recorded", summarizeTurnChangeRecord(turnChangeRecord));
    }
    if (message) void this._publish("message", { message });
    void this._publish("turn_completed", {
      turn_id: turnId,
      state: stateAfter,
      error: userStopped ? null : errorText,
      aborted,
      child_states: childStates,
      usage: result?.usage || null,
      ms: Number(result?.ms) || (Date.now() - startedAt),
      model: result?.model || this.model || null,
    });
    void this._publish("state_changed", { state: stateAfter, error: userStopped ? null : errorText, turn_id: turnId });
    void this._publish("updated", this.summary(), "server");
    if (this._activeTurnId === turnId) this._activeTurnId = null;
    // 03-aux-model：回合结束 → 解除主对话繁忙、为回顾重新武装空闲窗口。
    this._notifyAux("onTurnEnded", this, { state: stateAfter, message });
  }

  /**
   * 回合结束后的会话状态（自然对话化 §03）：
   *   - 用户主动停止 → "idle"（已停止；不记失败）；
   *   - 超时 / 失败 → "attention"（需要处理）；
   *   - 成功的普通问答与多步执行 → "idle"（保留在最近会话，可继续输入；产物附卡片）；
   *   - 正式计划待批准、Plan / Goal 执行结果待验收、明确请求审阅的正式交付 → "ready"。
   * 十次普通问答产生零条待审阅记录；多步执行回到正常会话。
   * @param {{userStopped:boolean, aborted:boolean, failed:boolean, filesBefore:Set<string>, userText:string, skillsUsed:Set<string>}} input
   * @returns {"idle"|"attention"|"ready"}
   */
  _stateAfterTurn({ userStopped, aborted, failed, turnDeliveries = [], latestDelivery, userText }) {
    if (userStopped) return "idle";
    if (aborted) return "attention"; // 超时（或异常中止）：给出失败原因
    if (failed) return "attention";
    if (this._planning()) {
      if (latestDelivery) return "ready";
      // 询问计划细节后仍可批准原版本。若任务文件已被修改，必须重新正式交付。
      return this._currentPlan(this.settings.workbench.pending_review) ? "ready" : "idle";
    }
    // 普通对话只在明确要求审阅时进入 ready，Plan / Goal 的正式交付默认等待用户确认。
    // 草稿、临时文件、纯文字回复及「帮我审查这份资料」均不误入待验收。
    if (!Array.isArray(turnDeliveries) || turnDeliveries.length === 0) return "idle";
    if (this.goalMode || this.planMode || isReviewRequest(userText)) return "ready";
    return "idle";
  }

  /** 用户手动在会话里交付新版本时同步待验收绑定（避免已过期的 v1 绑定被误验收）。 */
  syncArtifactDelivery(delivery) {
    if (this._disposed || !delivery?.artifact_id || !Number(delivery?.version)) return;
    const pending = this.settings.workbench?.pending_review;
    if (pending && pending.artifact_id === delivery.artifact_id && Number(pending.version) !== Number(delivery.version)) {
      this.settings.workbench = {
        ...(this.settings.workbench || {}),
        pending_review: {
          ...pending,
          version: Number(delivery.version),
          title: delivery.title || pending.title,
        },
      };
      this._persistState(this.state, this.error);
      void this._publish("updated", this.summary(), "server");
    }
  }

  /* ---------------------------------------------------------------- operator */

  accept({ artifactId = null, version = null } = {}) {
    if (this._disposed) throw statusError("会话已关闭", 410);
    if (!TERMINAL_OK.has(this.state)) throw statusError("当前任务还未完成执行", 409);
    if (this._planning()) throw statusError("请先批准计划并执行，完成后再验收。", 409);
    const wb = this.settings.workbench || {};
    const pending = wb.pending_review || null;
    const accepted = wb.accepted_review || null;
    const reqArtifactId = artifactId !== null && artifactId !== undefined && String(artifactId).trim() !== ""
      ? String(artifactId).trim()
      : null;
    const reqVersion = version !== null && version !== undefined && version !== ""
      ? Number(version)
      : null;
    if (reqVersion !== null && (!Number.isSafeInteger(reqVersion) || reqVersion < 1)) {
      throw statusError("version 必须是正整数", 400);
    }

    if (this.state === "accepted") {
      if (reqArtifactId !== null && accepted?.artifact_id && reqArtifactId !== accepted.artifact_id) {
        throw statusError("请求的产物与已验收产物不一致", 409);
      }
      if (reqVersion !== null && accepted?.version && reqVersion !== Number(accepted.version)) {
        throw statusError(`已验收版本为 v${accepted.version}，与请求的 v${reqVersion} 不一致`, 409);
      }
      return this.snapshot();
    }

    // 处于 ready：严格校验待验收版本与请求版本、数据库当前正式版一致，绝不拿 v1 验收 v2（BUG-11）。
    if (reqArtifactId !== null && (!pending || reqArtifactId !== String(pending.artifact_id))) {
      throw statusError("待验收产物不匹配，请先查看最新交付物", 409);
    }
    if (reqVersion !== null && (!pending || reqVersion !== Number(pending.version))) {
      throw statusError(
        pending
          ? `当前待验收版本为 v${pending.version}，不能验收旧版本 v${reqVersion}`
          : `当前没有与 v${reqVersion} 绑定的待验收交付物`,
        409,
      );
    }
    if (pending?.artifact_id) {
      const latestArt = this.store?.getArtifact?.(pending.artifact_id);
      if (latestArt && Number(latestArt.current_version) !== Number(pending.version)) {
        throw statusError(
          `产物已更新至 v${latestArt.current_version}，原待验收版本 v${pending.version} 已过期，请查看最新版本`,
          409,
        );
      }
    }

    this.settings.workbench = {
      ...wb,
      pending_review: null,
      accepted_review: pending
        ? { artifact_id: pending.artifact_id, version: Number(pending.version), accepted_at: nowIso() }
        : { accepted_at: nowIso() },
    };
    this._persistState("accepted", null);
    void this._publish("state_changed", { state: "accepted", error: null });
    this._notifyAux("onTaskEnded", this, "completed");
    void this._publish("updated", this.summary(), "server");
    return this.snapshot();
  }

  async setProject(projectId) {
    if (this.busy) throw statusError("会话正在执行中，无法切换项目，请先停止当前回合", 409);
    const id = projectId ? String(projectId) : null;
    if (id && !this.store?.getProject?.(id)) throw statusError("找不到指定的项目", 404);
    this.project_id = id;
    this._lastKnownProjectPath = null;
    this.projectUnavailablePath = null;
    this._runnerProjectSig = null;
    try {
      this.store?.patchHarnessSession?.(this.session_id, { project_id: id, settings: this.settings });
    } catch (err) {
      log.warn("setProject persist failed:", err?.message || err);
    }
    this._runner?.dispose?.();
    this._runner = null;
    void this._publish("updated", this.summary(), "server");
    return this.snapshot();
  }

  async deleteFile(fileId) {
    const rec = this.fileSpace.remove({ fileId, actor: "user" });
    void this._publish("file_removed", { file_id: rec.file_id, path: rec.path });
    return rec;
  }

  dispose() {
    this._disposed = true;
    this._settleAsks("会话已关闭，问题未获回答。");
    this.fileSpace?.retire?.();
    this._flushDeltas();
    if (this._abortController && !this._abortController.signal.aborted) {
      try {
        this._abortController.abort(new Error("session disposed"));
      } catch {
        /* ignore */
      }
    }
    try {
      this._runner?.dispose?.();
    } catch (err) {
      log.warn("runner dispose failed:", err?.message || err);
    }
    this._runner = null;
  }
}

export default HarnessSession;
