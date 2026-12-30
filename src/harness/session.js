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
import { HarnessRunner } from "./runner.js";
import { FileSpace } from "./files.js";
import { DEFAULT_PRESET_KEY, getPreset, readOnlyDenyRule } from "./presets.js";
import { SUBAGENT_TOOL_NAME } from "./subagent.js";

const log = createLogger("harness.session");

const DELTA_FLUSH_MS = 110;
const DELTA_FLUSH_CHARS = 600;
const ACTIVITY_LIMIT = 200;
const TERMINAL_OK = new Set(["ready", "accepted"]);
const BUSY_STATES = new Set(["queued", "running"]);

/**
 * 用户明确要求审阅的措辞（保守匹配：命中才算「明确要求审阅」，只有这类回合进入待验收）。
 * docs/product-update/01-natural-dialog.md §03：只有「明确要求审阅」的事项进入审阅队列。
 */
const REVIEW_REQUEST_RE = /审阅|审查|审读|复核|复查|验收|评审|给我把好关|帮我把?关|cross[- ]?check|\breview\b/i;

/** 会话/本轮只读的范围取值（false = 关闭）。 */
const READ_ONLY_SCOPES = new Set(["turn", "session"]);

/** 是否是「明确要求审阅」的用户原话。 */
export function isReviewRequest(text) {
  return REVIEW_REQUEST_RE.test(String(text ?? ""));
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
    // 只读范围（自然对话化 §02「用户对权限有最终控制」）：会话只读持久化在 settings，
    // 本轮只读只活到下一个回合结束；预设自带只读（review / research）的旧会话保留既有权限。
    if (this.settings.read_only !== undefined && !READ_ONLY_SCOPES.has(this.settings.read_only)) {
      this.settings.read_only = Boolean(this.settings.read_only) ? "session" : false;
    }
    this._turnReadOnly = null;
    // 已绑定项目目录不可用时的原路径（null = 可用 / 未绑定）。禁止悄悄切换目录：
    // 不可用时本轮在隔离工作区执行并明确提示重新选择（自然对话化 §01）。
    this.projectUnavailablePath = null;
    const state = BUSY_STATES.has(record.state) ? record.state : (record.state || "idle");
    this.settings.workbench = {
      preset: this.presetKey,
      state,
      error: record.error || null,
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
    this.fileSpace = options.fileSpace || new FileSpace({ sessionId: this.session_id, store: this.store, events: this.events });

    this._runner = null;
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
    this._persistState(state, error);
    void this._publish("state_changed", { state, error: error || null });
    void this._publish("updated", this.summary(), "server");
  }

  setTitle(title) {
    this.title = String(title || "").trim().slice(0, 120);
    try {
      this.store?.patchHarnessSession?.(this.session_id, { title: this.title, settings: this.settings });
      // 手动命名锁定标题来源（辅助服务存在时由 TitleService.setName 走 CAS 并取消排队中的任务）。
      this.store?.compareAndSaveTitle?.(this.session_id, {
        expectRevision: this.store.getTitleState?.(this.session_id)?.titleRevision ?? 0,
        title: this.title,
        titleSource: "manual",
      });
    } catch (err) {
      log.warn("setTitle failed:", err?.message || err);
    }
    void this._publish("updated", this.summary(), "server");
    return this.title;
  }

  /* ----------------------------------------------------------------- events */

  async _publish(kind, payload = {}, sender = "harness") {
    if (!this.events?.publish) return null;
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
      this._publishEphemeral({
        type: "stream",
        kind: item.kind,
        delta: item.delta,
        ...(item.run_id ? { run_id: item.run_id, tool_call_id: item.tool_call_id || null, agent: item.agent || null } : {}),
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
      // 自然对话化：只读范围与项目目录可用性随 summary 广播（Go 侧尚未消费，见集成 TODO）。
      read_only: this.readOnlyScope() || false,
      project_unavailable: this.projectUnavailablePath || null,
    };
  }

  /**
   * 当前生效的只读范围（"turn" | "session" | "preset" | null）。
   * 预设自带只读 > 会话只读 > 本轮只读；都未启用时返回 null。
   */
  readOnlyScope() {
    if (this.preset.readOnly) return "preset";
    if (this.settings.read_only) return "session";
    if (this._turnReadOnly) return "turn";
    return null;
  }

  /** 只读是否在本回合生效（供 runner 与工具闸门收口）。 */
  _effectiveReadOnly() {
    return this.readOnlyScope() !== null;
  }

  /**
   * 工具闸门的规则表：用户 hooks.json 规则 + 只读拒绝规则（排最前，deny 优先于 allow）。
   * 只读关闭时原样传回，避免每次回合都新建数组。
   */
  _effectiveHooks() {
    const scope = this.readOnlyScope();
    if (!scope || scope === "preset") {
      // preset 自带只读由 runner 注册层保证（工具面本来就没有写入类工具），
      // 规则层不再叠加（保留 review / research 旧会话在任务文件保存上的既有行为）。
      return this.hooks ?? null;
    }
    const base = Array.isArray(this.hooks) ? this.hooks : this.hooks ? [this.hooks] : [];
    const ro = normalizeRule(readOnlyDenyRule(scope), 0, "tool_call");
    return [ro, ...base.filter((r) => r?.id !== ro.id)];
  }

  /** 会话级只读开关（用户在输入框菜单切换；persist 到 settings）。 */
  setReadOnly(scope) {
    const next = READ_ONLY_SCOPES.has(scope) ? scope : false;
    if (this.preset.readOnly && !next) return this.snapshot(); // 预设只读不可解
    this.settings.read_only = next === "session" ? "session" : false;
    this._turnReadOnly = null;
    try {
      this.store?.patchHarnessSession?.(this.session_id, { settings: this.settings });
    } catch (err) {
      log.warn("setReadOnly persist failed:", err?.message || err);
    }
    void this._publish("updated", this.summary(), "server");
    return this.snapshot();
  }

  snapshot() {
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

  ensureRunner() {
    if (this._runner && this._runner.engine === this.engine) return this._runner;
    try {
      this._runner?.dispose?.();
    } catch {
      /* ignore */
    }
    const project = this.resolveProject();
    let projectDir = null;
    let projectUnavailable = null;
    if (project?.root_path) {
      try {
        if (fs.existsSync(project.root_path)) projectDir = project.root_path;
        else projectUnavailable = project.root_path;
      } catch {
        projectUnavailable = project.root_path;
      }
    }
    // 项目目录不可用：不悄悄换目录执行——本轮退回隔离工作区并记录原路径，
    // summary 与系统提示都会明确提示重新选择（禁止声称已读取/修改项目文件）。
    if (projectUnavailable && this.projectUnavailablePath !== projectUnavailable) {
      this.projectUnavailablePath = projectUnavailable;
      void this._publish("project_unavailable", {
        project_id: this.project_id,
        path: projectUnavailable,
        note: "项目目录不可用，请重新选择项目或解绑；在此之前代理只在隔离工作区执行。",
      });
    } else if (!projectUnavailable) {
      this.projectUnavailablePath = null;
    }
    const projectObj = projectDir
      ? { name: project.name || "", root_path: projectDir, git_branch: detectGitBranch(projectDir) }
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
      allowTaskFileWrite: preset.allowTaskFileWrite !== false && this.settings.task_file_write !== false,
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
  async say({ speaker = "user", content, markdown, thinkingLevel, readOnly } = {}) {
    if (this._disposed) throw statusError("会话已关闭", 410);
    const text = String(content ?? "").trim();
    if (!text && !markdown) throw statusError("content is required", 400);
    if (this.busy) throw statusError("任务正在执行，请等当前回合结束", 409);
    // 只读范围先落定，再排队回合：明确的禁写要在本回合第一次工具执行前生效。
    if (readOnly === "session") {
      this.settings.read_only = "session";
      try {
        this.store?.patchHarnessSession?.(this.session_id, { settings: this.settings });
      } catch (err) {
        log.warn("persist read_only failed:", err?.message || err);
      }
    }
    this._turnReadOnly = readOnly === "turn" ? "turn" : null;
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
    this._enqueueTurn({ instruction, thinkingLevel, userText: text });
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
    const attachmentNames = this.fileSpace.list()
      .filter((f) => Array.isArray(f.tags) && f.tags.includes("input"))
      .map((f) => path.posix.basename(f.path))
      .filter((name) => name !== "长文本.md");
    return { seq: message.seq, text: String(text ?? ""), ...(pasted ? { pastedText: pasted } : {}), attachmentNames };
  }

  _enqueueTurn({ instruction, thinkingLevel, userText = "" }) {
    this._persistState("queued", null);
    void this._publish("state_changed", { state: "queued", error: null });
    void this._publish("updated", this.summary(), "server");
    this._queue = this._queue
      .then(() => this._runTurn({ instruction, thinkingLevel, userText }))
      .catch((err) => {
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
    if (!evt || !evt.type) return;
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
        if (run.events.length < ACTIVITY_LIMIT) run.events.push(inner);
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
        run.events = Array.isArray(evt.activity) ? evt.activity.slice(0, ACTIVITY_LIMIT) : run.events;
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
    if (evt.type === "subagent_activity" && evt.event?.type === "text_delta") {
      this._bufferDelta({
        kind: "text",
        delta: evt.event.delta || "",
        run_id: evt.run_id,
        agent: evt.agent || null,
        tool_call_id: evt.tool_call_id || null,
        turn_id: turnId,
      });
      return;
    }
    if (evt.type === "tool_update") return;
    const { type, ...rest } = evt;
    this._publishEphemeral({ type, ...rest, turn_id: turnId });
  }

  async _runTurn({ instruction, thinkingLevel, userText = "" }) {
    if (this._disposed) return;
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
    const subrunIds = [];
    const watchdogMs = Math.max(1000, Number(this.settings.watchdog_timeout_ms) || 120_000);
    let idleTimer = null;
    // Token-level progress events fire 50+/s while streaming; re-arming the
    // watchdog timer (clearTimeout+setTimeout) on every one is pure churn.
    // Skip when the last re-arm is younger than `touchWindow` (1s, shrunk for
    // very small watchdogs so the throttle can never eat the idle window).
    const touchWindow = Math.max(50, Math.min(1000, Math.floor(watchdogMs / 4)));
    let lastTouchMs = 0;
    const touch = () => {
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
    // 回合开始前的任务文件快照：回合结束时对比得出「本轮是否交付了产物」。
    const filesBefore = new Set(this.fileSpace.list().map((f) => f.file_id));
    // 本回合加载过的技能（skill_invoke 的 tool_start 原生事件）：只按本回合判定
    // 「明确要求审阅」，不用会话级累计（那会把早前的审阅误算到之后的普通交付上）。
    const skillsUsedThisTurn = new Set();
    try {
      const runner = this.ensureRunner();
      // 只读（本轮 / 会话）在第一次工具执行前应用到已缓存的 runner：
      // 注册层（activeToolNames 重算 + 注册表缓存失效）、执行层（hooks 规则表）、
      // 委派层（_availableSubagentAgents 压只读）三处同时收口。
      if (runner && typeof runner.setReadOnly === "function") {
        const scope = this.readOnlyScope();
        runner.setReadOnly(scope || false);
        runner.hooks = this._effectiveHooks();
      }
      result = await runner.run({
        prompt: instruction,
        signal: controller.signal,
        thinkingLevel,
        // A level the user explicitly picked for this turn must be honoured or rejected clearly;
        // omitted / "off" falls back to the session default. Subagents get the clamp (strict=false).
        strictThinkingLevel: thinkingLevel !== undefined && thinkingLevel !== "off",
        onEvent: (evt) => {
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
      if (this._abortController === controller) this._abortController = null;
      this._flushDeltas();
      // 「本轮只读」只活到这个回合结束；「会话只读」留在 settings。
      this._turnReadOnly = null;
    }

    const aborted = Boolean(result?.aborted || this._turnTimedOut);
    // 主动停止不记失败（自然对话化 §03）：用户停止是 idle（已停止），只有超时/异常进 attention。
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
      filesBefore,
      userText,
      skillsUsed: skillsUsedThisTurn,
    });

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
          ...(aborted ? { aborted: true } : {}),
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
  _stateAfterTurn({ userStopped, aborted, failed, filesBefore, userText, skillsUsed }) {
    if (userStopped) return "idle";
    if (aborted) return "attention"; // 超时（或异常中止）：给出失败原因
    if (failed) return "attention";
    const delivered = this.fileSpace.list().some((f) => !filesBefore.has(f.file_id));
    if (!delivered) return "idle";
    if (isReviewRequest(userText) || (skillsUsed && skillsUsed.has("review"))) return "ready";
    return "idle";
  }

  /* ---------------------------------------------------------------- operator */

  accept() {
    if (!TERMINAL_OK.has(this.state)) throw statusError("当前任务还未完成执行", 409);
    if (this.state === "accepted") return this.snapshot();
    this._persistState("accepted", null);
    void this._publish("state_changed", { state: "accepted", error: null });
    this._notifyAux("onTaskEnded", this, "completed");
    void this._publish("updated", this.summary(), "server");
    return this.snapshot();
  }

  async setProject(projectId) {
    const id = projectId ? String(projectId) : null;
    if (id && !this.store?.getProject?.(id)) throw statusError("找不到指定的项目", 404);
    this.project_id = id;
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
