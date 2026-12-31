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
import { DEFAULT_PRESET_KEY, getPreset, readOnlyDenyRule, taskFileWriteDenyRule } from "./presets.js";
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
      preset_label: this.preset.label,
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
    };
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
    const preset = this.settings.promptless === true && this.preset.key === DEFAULT_PRESET_KEY
      ? { ...this.preset, prompt: "" }
      : this.preset;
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
      allowBrowser: this.settings.allow_browser !== undefined ? Boolean(this.settings.allow_browser) : Boolean(preset.allowBrowser),
      allowComputer: this.settings.allow_computer !== undefined ? Boolean(this.settings.allow_computer) : Boolean(preset.allowComputer),
      allowTaskFileWrite: this._effectiveAllowTaskFileWrite(),
      runnerKey: "main",
      approvalContext: { roomId: this.session_id, botId: "main" },
      onApprovalRequested: (request, detail) => {
        void this._publish("approval_requested", {
          id: request?.id,
          status: request?.status,
          tool: detail?.tool || null,
          reason: detail?.verdict?.reason || detail?.reason || null,
        });
      },
      onApprovalResolved: (info) => {
        void this._publish("approval_resolved", info);
      },
    };
    this._runner = this._runnerFactory ? this._runnerFactory(options) : new HarnessRunner(options);
    return this._runner;
  }

  /* ------------------------------------------------------------------ say */

  /**
   * 发送一条消息并排队执行一个回合。
   * @param {object} input
   * @param {"user"|"assistant"} [input.speaker]
   * @param {string} input.content 消息正文
   * @param {string} [input.markdown] 长文本（保存为任务文件后按 file_id 读取）
   * @param {string} [input.thinkingLevel] 本轮思考强度
   * @param {false|"turn"|"session"} [input.readOnly] 只读范围：
   *   "turn" 只约束本回合（回合结束自动失效）、"session" 持久化到会话设置。
   *   应用自身保存这条消息不受只读影响（保存消息与标题和代理写文件分开管理）。
   */
  async say({ speaker = "user", content, markdown, thinkingLevel, readOnly, taskFileWrite } = {}) {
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
    const text = String(content ?? "").trim();
    if (!text && !markdown) throw statusError("content is required", 400);
    if (this.busy) throw statusError("任务正在执行，请等当前回合结束", 409);

    let instruction = text;
    let display = text;
    if (markdown) {
      // Reserve this turn across the asynchronous file_saved notification.
      this._savingMarkdown = true;
      try {
        const file = await this.fileSpace.save({
          name: `inputs/${crypto.randomUUID()}/长文本.md`,
          content: markdown, description: "输入的长文本", tags: ["input"], actor: "user",
        });
        if (this._disposed) throw statusError("会话已关闭", 410);
        display = [text, `长文本.md · ${file.file_id}`].filter(Boolean).join("\n\n");
        const purpose = text ? "这是本轮附带的资料。" : "这是本轮的完整用户输入。";
        instruction = [text, `${purpose}请用 task_file_read 读取长文本.md（file_id: ${file.file_id}），按 next 分页读完再处理。`]
          .filter(Boolean).join("\n\n");
      } finally {
        this._savingMarkdown = false;
      }
    }
    // 校验与长文本落盘全部通过后才落定本轮 / 会话权限，失败绝不泄漏或污染后续回合。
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
    const turnReadOnly = readOnly === "turn" ? "turn" : null;
    const turnTaskFileWrite = taskFileWrite === false ? false : null;
    this._turnReadOnly = turnReadOnly;
    this._turnTaskFileWrite = turnTaskFileWrite;

    const message = this.store.appendHarnessMessage(this.session_id, {
      speaker,
      content: display,
      kind: speaker === "user" ? "user" : speaker,
    });
    this.messages.push(message);
    this.last_message_at = message.ts;
    this.updated_at = message.ts;
    void this._publish("message", { message });
    if (speaker === "user") this._notifyAux("onUserMessageSaved", this, this._titleTurn(message, text, markdown));
    this._enqueueTurn({ instruction, thinkingLevel, userText: text, userMessageSeq: message.seq, turnReadOnly, turnTaskFileWrite });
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

  _enqueueTurn({ instruction, thinkingLevel, userText = "", userMessageSeq = null, turnReadOnly = null, turnTaskFileWrite = null }) {
    if (this._disposed) return this._queue;
    this._persistState("queued", null);
    void this._publish("state_changed", { state: "queued", error: null });
    void this._publish("updated", this.summary(), "server");
    this._queue = this._queue
      .then(() => this._runTurn({ instruction, thinkingLevel, userText, userMessageSeq, turnReadOnly, turnTaskFileWrite }))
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

  async _runTurn({ instruction, thinkingLevel, userText = "", userMessageSeq = null, turnReadOnly = null, turnTaskFileWrite = null }) {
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
    touch();

    let result = null;
    let thrown = null;
    // BUG-11：本回合通过三道判断正式交付的产物版本列表（(artifact_id, version)），
    // 取代原先只看新 file_id 的 filesBefore 启发式（草稿不进、更新 v1→v2 同样可进待验收）。
    const turnDeliveries = [];
    const skillsUsedThisTurn = new Set();
    let runner = null;
    try {
      runner = this.ensureRunner();
      if (runner) {
        const scope = this.readOnlyScope();
        runner.setReadOnly?.(scope || false);
        runner.setTaskFileWrite?.(this._effectiveAllowTaskFileWrite());
        runner.hooks = this._effectiveHooks();
      }
      result = await runner.run({
        prompt: instruction,
        signal: controller.signal,
        thinkingLevel,
        strictThinkingLevel: thinkingLevel !== undefined && thinkingLevel !== "off",
        turnId,
        messageSeq: userMessageSeq,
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
    const stateAfter = this._stateAfterTurn({
      userStopped,
      aborted,
      failed,
      turnDeliveries,
      userText,
      skillsUsed: skillsUsedThisTurn,
    });
    // BUG-11：进入待验收时严格绑定本轮最新正式交付的 (artifact_id, version)。
    if (stateAfter === "ready" && turnDeliveries.length > 0) {
      const latestDelivery = turnDeliveries.at(-1);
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
    } else if (turnDeliveries.length > 0 && this.settings.workbench?.pending_review) {
      // 非审阅回合更新了同一产物版本，旧待验收绑定失效。
      const pending = this.settings.workbench.pending_review;
      if (turnDeliveries.some((d) => d.artifact_id === pending.artifact_id)) {
        this.settings.workbench = { ...(this.settings.workbench || {}), pending_review: null };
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
          ...(aborted ? { aborted: true, child_states: childStates } : {}),
          ...(errorText ? { error: errorText } : {}),
        },
      });
      this.messages.push(message);
      this.last_message_at = message.ts;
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
   *   - 成功且「明确要求审阅」（用户原话命中，或本轮加载了 review 技能）并交付了产物
   *     → "ready"（待验收）：只有这类事项进入审阅队列。
   * 十次普通问答产生零条待审阅记录；多步执行回到正常会话。
   * @param {{userStopped:boolean, aborted:boolean, failed:boolean, filesBefore:Set<string>, userText:string, skillsUsed:Set<string>}} input
   * @returns {"idle"|"attention"|"ready"}
   */
  _stateAfterTurn({ userStopped, aborted, failed, turnDeliveries = [], userText }) {
    if (userStopped) return "idle";
    if (aborted) return "attention"; // 超时（或异常中止）：给出失败原因
    if (failed) return "attention";
    // BUG-11：仅当本轮产生真实正式交付（经三道判断且创建了产物版本）且用户明确要求验收/审阅交付物时进入 ready；
    // 草稿、临时文件、纯文字回复及「帮我审查这份资料」均不误入待验收。
    if (!Array.isArray(turnDeliveries) || turnDeliveries.length === 0) return "idle";
    if (isReviewRequest(userText)) return "ready";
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
