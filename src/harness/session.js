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
import { detectGitBranch } from "../projects.js";
import { HarnessRunner } from "./runner.js";
import { FileSpace } from "./files.js";
import { DEFAULT_PRESET_KEY, getPreset } from "./presets.js";
import { SUBAGENT_TOOL_NAME } from "./subagent.js";

const log = createLogger("harness.session");

const DELTA_FLUSH_MS = 110;
const DELTA_FLUSH_CHARS = 600;
const ACTIVITY_LIMIT = 200;
const TERMINAL_OK = new Set(["ready", "accepted"]);
const BUSY_STATES = new Set(["queued", "running"]);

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
    };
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
    if (project?.root_path) {
      try {
        if (fs.existsSync(project.root_path)) projectDir = project.root_path;
      } catch {
        projectDir = null;
      }
    }
    const projectObj = projectDir
      ? { name: project.name || "", root_path: projectDir, git_branch: detectGitBranch(projectDir) }
      : null;
    const preset = this.preset;
    const options = {
      engine: this.engine,
      store: this.store,
      events: this.events,
      hooks: this.hooks,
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
      readOnly: Boolean(preset.readOnly),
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

  async say({ speaker = "user", content, markdown, thinkingLevel } = {}) {
    if (this._disposed) throw statusError("会话已关闭", 410);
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
    const message = this.store.appendHarnessMessage(this.session_id, {
      speaker,
      content: display,
      kind: speaker === "user" ? "user" : speaker,
    });
    this.messages.push(message);
    this.last_message_at = message.ts;
    this.updated_at = message.ts;
    void this._publish("message", { message });
    this._enqueueTurn({ instruction, thinkingLevel });
    return { status: "accepted", session_id: this.session_id, message };
  }

  _enqueueTurn({ instruction, thinkingLevel }) {
    this._persistState("queued", null);
    void this._publish("state_changed", { state: "queued", error: null });
    void this._publish("updated", this.summary(), "server");
    this._queue = this._queue
      .then(() => this._runTurn({ instruction, thinkingLevel }))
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

  async _runTurn({ instruction, thinkingLevel }) {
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
    try {
      const runner = this.ensureRunner();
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
          this._handleTurnEvent(evt, turnId, timeline);
        },
      });
    } catch (err) {
      thrown = errorMessage(err);
    } finally {
      if (idleTimer) clearTimeout(idleTimer);
      if (this._abortController === controller) this._abortController = null;
      this._flushDeltas();
    }

    const aborted = Boolean(result?.aborted || this._turnTimedOut);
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
    const stateAfter = aborted ? "interrupted" : failed ? "attention" : "ready";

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

    this._persistState(stateAfter, errorText);
    if (message) void this._publish("message", { message });
    void this._publish("turn_completed", {
      turn_id: turnId,
      state: stateAfter,
      error: errorText,
      aborted,
      usage: result?.usage || null,
      ms: Number(result?.ms) || (Date.now() - startedAt),
      model: result?.model || this.model || null,
    });
    void this._publish("state_changed", { state: stateAfter, error: errorText, turn_id: turnId });
    void this._publish("updated", this.summary(), "server");
    if (this._activeTurnId === turnId) this._activeTurnId = null;
  }

  /* ---------------------------------------------------------------- operator */

  accept() {
    if (!TERMINAL_OK.has(this.state)) throw statusError("当前任务还未完成执行", 409);
    if (this.state === "accepted") return this.snapshot();
    this._persistState("accepted", null);
    void this._publish("state_changed", { state: "accepted", error: null });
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
