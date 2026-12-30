/**
 * Kernel backend (P1, default since P6) — the bridge between {@link HarnessRunner}
 * and the kernel modules in `src/kernel/*`.
 *
 * P6 made this the one and only session backend: pi is gone, the builtin tool
 * surface comes from `src/kernel/tools/builtins/*` (`createBuiltinTools(cwd)`)
 * and the model transport from `engine.modelGateway` (built-in protocol
 * adapters). The backend forwards native TurnEvents and returns the kernel's
 * TurnResult unchanged. HarnessRunner owns public SSE and persisted metrics.
 *
 * Known P1 limits (deliberate, documented in the handoff):
 *  - pi-style `onUpdate` partial tool results are dropped (`() => {}`);
 *  - `thinkingLevel` is honoured per turn but never persisted to kernel.db.
 *
 * P6 (§N.4) adds the legacy session import: a brand-new / still-empty kernel
 * session seeded from a harness session that already has history
 * (`store.listHarnessMessages`) gets the most recent user/assistant texts once,
 * and is flagged `seededFromHarness` so a reopen never duplicates them.
 *
 * Main turns and delegated tasks compact their own session via TurnRunner.
 * A successful main compaction emits compaction_end for the timeline.
 *
 * P2-B adds the tool middleware: every prompt builds a fresh
 * {@link createKernelGuards} pair (loop guard → shared approval gate →
 * output clamp/spool) and the tool specs are canonicalised (`canonicalizeToolSpecs`)
 * so the prompt prefix stays byte-identical across turns. Loop-guard state is
 * reset per turn.
 *
 * P3 adds the task runtime: the parent's `subagent` tool is the
 * TaskManager-backed {@link createKernelSubagentTool}, so every child job is a
 * durable `kernel_tasks` row running on its own `task:<id>` kernel session.
 * Child executors get their own guard/clamp instance (independent loop counters)
 * while sharing the same approval gate and runner.
 *
 * P4 adds the mission / crew ledger: a {@link MissionStore} on the same
 * kernel.db file (its own sqlite connection, opened lazily and released with
 * the task runtime) is handed to the subagent tool, which records one mission
 * per turn plus a run + handoff row per delegated job. The structured handoff
 * packet is rendered into the child's prompt as a `<handoff>…</handoff>` block.
 *
 * @typedef {import("../kernel/contracts.js").KernelToolDef} KernelToolDef
 */
import fs from "node:fs";
import path from "node:path";
import { DIRS } from "../config.js";
import { createLogger } from "../log.js";
import { getPluginManager } from "../plugins/index.js";
import { createToolCallGate } from "../hooks.js";
import { READ_ONLY_TASK_TOOLS, READ_ONLY_TOOLS } from "../toolsets.js";
import { isDesktopForegroundTool, makeForegroundGrants, withDesktopForeground } from "../automation/desktop-consent.js";
import { ENTRY_KINDS, KERNEL_TASK_DEFAULTS } from "../kernel/contracts.js";
import { SessionStore } from "../kernel/session/store.js";
import { KernelSession } from "../kernel/session/session.js";
import { ToolRegistry } from "../kernel/tools/registry.js";
import { ToolExecutor } from "../kernel/tools/executor.js";
import { createBuiltinTools } from "../kernel/tools/builtins/index.js";
import { TurnRunner } from "../kernel/turn/runner.js";
import { buildSystemPrompt } from "../kernel/context/index.js";
import { canonicalizeToolSpecs, createKernelGuards } from "../kernel/guards/index.js";
import { TaskManager } from "../kernel/task/manager.js";
import { TaskStore } from "../kernel/task/store.js";
import { MissionStore } from "../kernel/mission/store.js";
import { agentSystemPrompt, SUBAGENT_PREAMBLE } from "./agents.js";
import { COMMON_GUIDE } from "./presets.js";
import { createKernelSubagentTool } from "./kernel_subagent_tool.js";
import { SUBAGENT_TOOL_NAME } from "./subagent.js";

const log = createLogger("harness.kernel");

/** Thinking levels offered when a model does not report its own catalog. */
const KERNEL_THINKING_LEVELS = Object.freeze(["off", "minimal", "low", "medium", "high", "xhigh", "max"]);

/**
 * How many historical harness messages a brand-new kernel session imports once
 * (contract §N.4). Only user/assistant texts are taken; tool traffic stays in
 * the read-only pi JSONL.
 */
const LEGACY_IMPORT_LIMIT = 40;

/**
 * P5 harness lanes: the three roles `SprintHarness` runs (`planner` →
 * `developer` → `evaluator`). They are task lanes only — the parent's
 * `subagent` tool still offers the agent catalog, so these never appear as
 * delegation targets. Each brief is the short version of the role rules the
 * matching prompt in `src/kernel/mission/sprint/prompts.js` spells out.
 * @type {ReadonlyArray<import("../kernel/contracts.js").TaskProfile>}
 */
const HARNESS_LANE_PROFILES = Object.freeze([
  Object.freeze({
    name: "planner",
    description: "Sprint Harness 规划泳道：把用户简报展开成产品规格与 3-10 个带验收标准的 sprint。",
    systemPrompt: `你是 Sprint Harness 的规划者（planner）。你的产出是计划，不是实现。
- 把用户简报展开成可执行的产品规格，并拆成 3-10 个按依赖排序的 sprint（后面的依赖前面的，不要重叠）。
- 每个 sprint 写 3-10 条以内的验收标准，每条都必须能用工具判定真假（执行 shell 命令、读文件、HTTP 请求）。
- 用户明确给出的验收标准原文保留，不得改写、合并或弱化；不得重新定义成功。
- 计划必须用 Write 工具落盘到提示里给出的 sprints.json 路径（唯一事实来源），然后再给用户一份中文规格摘要。`,
    tools: "all",
    readOnly: false,
  }),
  Object.freeze({
    name: "developer",
    description: "Sprint Harness 实现泳道：按 sprint 验收契约实现并自检。",
    systemPrompt: `你是 Sprint Harness 的实现者（developer）。你只负责一个 sprint。
- 先把验收契约逐条读懂，再读现有代码，然后动手实现；改动最小且只覆盖本 sprint 的范围。
- 实现必须真正写进磁盘（Write/Edit、跑命令），不能只在回答里贴代码。
- 自检：每条验收标准都自己跑一遍验证（命令、读文件、接口），记录实际输出作为证据。
- 结束时用中文说明改了哪些文件、每条标准怎么验证的、还有什么已知缺口。`,
    tools: "all",
    readOnly: false,
  }),
  Object.freeze({
    name: "evaluator",
    description: "Sprint Harness 评估泳道：独立严格的 QA，逐条给出证据与分数。",
    systemPrompt: `你是 Sprint Harness 的独立评估者（evaluator）。你不信任生成者的自述。
- 每条验收标准都必须实际读代码/文件、至少跑一条验证命令，并给出具体证据（路径、行号、命令输出）。
- 空证据 = 0 分并判失败；「看起来没问题」但没有任何命令输出 = 失败；无法验证就记 0 分并说明原因。
- 按完成度给 0-100 分，只有分数达到该标准的 threshold 才可以 passed；不要四舍五入凑阈值。
- 任何一条标准失败，overallPassed 必须为 false。评分要保守。
- 最后按提示要求用 Write 工具把 JSON 报告写到指定路径，再给用户中文 QA 报告。`,
    tools: "all",
    readOnly: false,
  }),
]);

/* ------------------------------------------------------------------ stores */

/** @type {Map<string, SessionStore>} dbPath → shared store */
const stores = new Map();

/** @type {Set<TaskStore>} task stores opened by backends (own sqlite connection) */
const taskStores = new Set();

/** @type {Set<MissionStore>} mission ledgers opened by backends (own sqlite connection) */
const missionStores = new Set();

/** Shared kernel database path (`<DATA>/data/kernel.db`). */
export function kernelDbPath() {
  return path.join(DIRS.data, "kernel.db");
}

/** The shared store for the kernel database (opened + migrated on first use). */
function kernelStore() {
  const dbPath = kernelDbPath();
  let store = stores.get(dbPath);
  if (!store) {
    fs.mkdirSync(path.dirname(dbPath), { recursive: true });
    store = new SessionStore({ dbPath });
    stores.set(dbPath, store);
  }
  return store;
}

/**
 * A TaskStore on the same kernel.db file, on its own sqlite connection. Tracked
 * so `closeKernelStores()` can release it even when a backend was never disposed.
 * @returns {TaskStore}
 */
function kernelTaskStore() {
  const dbPath = kernelDbPath();
  fs.mkdirSync(path.dirname(dbPath), { recursive: true });
  const store = new TaskStore({ dbPath });
  taskStores.add(store);
  return store;
}

/** @param {TaskStore|null} store */
function closeTaskStore(store) {
  if (!store) return;
  taskStores.delete(store);
  try {
    store.close();
  } catch {
    /* teardown must never fail */
  }
}

/**
 * P4: the mission / crew ledger — same kernel.db file, its own sqlite
 * connection. Tracked like the task store so `closeKernelStores()` releases it
 * even when a backend was never disposed.
 * @returns {MissionStore}
 */
function kernelMissionStore() {
  const dbPath = kernelDbPath();
  fs.mkdirSync(path.dirname(dbPath), { recursive: true });
  const store = new MissionStore({ dbPath });
  missionStores.add(store);
  return store;
}

/** @param {MissionStore|null} store */
function closeMissionStore(store) {
  if (!store) return;
  missionStores.delete(store);
  try {
    store.close();
  } catch {
    /* teardown must never fail */
  }
}

/** Close every shared kernel store (tests / shutdown). Idempotent. */
export function closeKernelStores() {
  for (const store of stores.values()) {
    try {
      store.close();
    } catch {
      /* teardown must never fail */
    }
  }
  stores.clear();
  for (const store of [...taskStores]) closeTaskStore(store);
  taskStores.clear();
  for (const store of [...missionStores]) closeMissionStore(store);
  missionStores.clear();
}

/**
 * True when the kernel backend is switched on.
 *
 * P6 turned the kernel into the one and only session backend, so this now always
 * answers `true`; the export and the `FUSION_KERNEL` variable are kept only so
 * existing call sites and tests keep working (the variable is inert).
 * @returns {boolean}
 */
export function kernelEnabled() {
  return true;
}

/* ----------------------------------------------------------------- helpers */

/** @param {unknown} level @returns {string} */
function normalizeThinkingLevel(level) {
  const value = typeof level === "string" ? level.trim().toLowerCase() : "";
  return value || "off";
}

/** A JSON-schema-ish object the kernel ToolRegistry accepts. */
function toolParameters(value) {
  if (value && typeof value === "object" && !Array.isArray(value)) {
    const proto = Object.getPrototypeOf(value);
    if (proto === Object.prototype || proto === null) return value;
  }
  return { type: "object", properties: {} };
}

/**
 * Wrap a pi-style tool (`execute(toolCallId, params, signal, onUpdate)`) into a
 * {@link KernelToolDef} (`execute(args, ctx)`).
 * @param {any} tool pi AgentTool (builtin or custom)
 * @param {{ readOnly: boolean }} options
 * @returns {KernelToolDef}
 */
function adaptCustomTool(tool, { readOnly, perCallConsent }) {
  const name = String(tool.name ?? tool.function?.name ?? "").trim();
  return {
    name,
    label: tool.label ? String(tool.label) : name,
    description: String(tool.description ?? tool.function?.description ?? ""),
    parameters: toolParameters(tool.parameters ?? tool.function?.parameters ?? tool.inputSchema),
    // Set by the kernel only on the wrapper that consumes a fresh, single-use grant.
    perCallConsent,
    // Preserve advisory hints for repetition detection only. Neither hint
    // changes the trusted read-only flag or the concurrency policy.
    metadata: tool.metadata,
    annotations: tool.annotations,
    readOnly,
    // Read-only tools are side-effect free, so consecutive ones may run together.
    concurrency: readOnly ? "safe" : "exclusive",
    // Partial progress (`onUpdate`) has no kernel channel in P1.
    execute: (args, ctx) => tool.execute(ctx.toolCallId, args, ctx.signal, () => {}),
  };
}

/**
 * Mirror the historic pi path's desktop consent: a foreground tool may only run
 * when the approval gate just granted exactly this call.
 * @param {any} tool
 * @param {{ consume: (id: string, tool: string, input: any, signal: AbortSignal) => boolean }} grants
 */
function wrapDesktopForegroundTool(tool, grants) {
  return {
    ...tool,
    execute: (id, input, signal, ...rest) => {
      if (!grants.consume(id, tool.name, input, signal)) {
        throw new Error("本次桌面接管未获授权，或授权已过期");
      }
      return withDesktopForeground({ id, tool: tool.name, input, signal }, () =>
        tool.execute(id, input, signal, ...rest));
    },
  };
}

/* ---------------------------------------------------------------- backend */

/**
 * Persistent session and dependency assembly for native kernel turns.
 */
class KernelBackend {
  /**
   * @param {any} runner HarnessRunner
   * @param {{ store: SessionStore, kernelSession: KernelSession, model: any }} deps
   */
  constructor(runner, { store, kernelSession, model }) {
    this.runner = runner;
    this.store = store;
    this.kernelSession = kernelSession;
    /** The id of the kernel session row (`kernel:<session>:<runner>`). */
    this.sessionId = kernelSession.id;
    /** Current model (read by `HarnessRunner.ensureSession` / `_runTurn`). */
    this.model = model;

    this._thinkingLevel = normalizeThinkingLevel(runner.thinkingLevel);
    /** @type {Set<Function>} */
    this._listeners = new Set();
    /** @type {Promise<any>} serialises prompt() calls */
    this._queue = Promise.resolve();
    /** @type {{ turnRunner: TurnRunner, controller: AbortController } | null} */
    this._activeTurn = null;
    this._lastAssistantText = "";
    this._toolAllow = null;
    this._busy = 0;
    this._disposed = false;
    this._foregroundGrants = makeForegroundGrants();
    /**
     * Cached tool registry + canonical specs for this backend (see
     * `_buildRegistry`). The tool closures inside are runner/session-scoped
     * (file space, memory, skills, automation, MCP/plugin managers), so a
     * registry is never shared across backends — only reused across prompts
     * of the SAME backend until the surface inputs change.
     * @type {{ key: string, registry: any, delegate: boolean, profiles: any[]|null, specs: any[] } | null}
     */
    this._registryCache = null;
    /** @type {any|null} TaskManager, built on demand for the parent's subagent tool. */
    this._taskManager = null;
    /** @type {TaskStore|null} Task store this backend opened (closed on dispose). */
    this._taskStore = null;
    /** @type {MissionStore|null} P4 mission/crew ledger, built on demand (closed on dispose). */
    this._missionStore = null;
    /** A compaction entry appended to the kernel session → `compaction_end`. */
    this._unsubscribeSession = kernelSession.subscribe((event) => {
      if (!event || event.type !== "entry_appended") return;
      const entry = event.entry;
      if (!entry || entry.kind !== ENTRY_KINDS.COMPACTION) return;
      this._emit({ type: "compaction_end", result: true, reason: entry.payload?.reason || null });
    });
    this._resolveModel = (id) => {
      if (id && typeof id === "object" && id.id) return id;
      const wanted = id === undefined || id === null ? "" : String(id);
      const direct = wanted ? runner.engine?.getModel?.(wanted) : null;
      return direct || runner.engine?.defaultModel || null;
    };
  }

  /* ------------------------------------------------------- session API */

  /** Current thinking level (read/written by `scopeTaskEffort`). */
  get thinkingLevel() {
    return this._thinkingLevel;
  }

  set thinkingLevel(level) {
    this._thinkingLevel = normalizeThinkingLevel(level);
  }

  /** Mission keys use turn:N. Reserve N durably before any delegation. */
  nextTurnNumber() {
    const previous = this.kernelSession.record.metadata?.lastHarnessTurn;
    const next = Math.max(Number.isSafeInteger(previous) ? previous : 0, this.runner.turnCount || 0) + 1;
    this.store.updateSession(this.sessionId, { metadata: { lastHarnessTurn: next } });
    return next;
  }

  /** True when no turn is running and none is queued. */
  get isIdle() {
    return this._busy === 0 && !this._activeTurn;
  }

  /**
   * Subscribe to native kernel events and compaction notifications.
   * @param {(event: Record<string, any>) => void} listener
   * @returns {() => void} unsubscribe
   */
  subscribe(listener) {
    if (typeof listener !== "function") throw new Error("subscribe 需要 listener 函数");
    this._listeners.add(listener);
    let active = true;
    return () => {
      if (!active) return;
      active = false;
      this._listeners.delete(listener);
    };
  }

  /**
   * Run one prompt through a fresh TurnRunner. Concurrent calls queue up.
   * @param {string} text
   * @returns {Promise<import("../kernel/contracts.js").TurnResult>}
   */
  prompt(text, { signal } = {}) {
    if (this._disposed) return Promise.reject(new Error("内核会话已释放"));
    this._busy += 1;
    const run = () => this._runPrompt(text, signal);
    const pending = this._queue.then(run, run);
    this._queue = pending.then(() => undefined, () => undefined);
    return pending.finally(() => {
      this._busy = Math.max(0, this._busy - 1);
    });
  }

  /**
   * Abort the running turn.
   * @param {any} [reason]
   * @returns {boolean} true when a turn was running
   */
  abort(reason = "turn aborted") {
    const active = this._activeTurn;
    if (!active) return false;
    try {
      active.turnRunner.abort(reason);
    } catch (err) {
      log.warn("kernel abort failed", err?.message || err);
    }
    try {
      if (!active.controller.signal.aborted) active.controller.abort(reason);
    } catch {
      /* already aborted */
    }
    return true;
  }

  /** Release this backend (the shared store and the kernel session row stay). */
  dispose() {
    if (this._disposed) return;
    this._disposed = true;
    try {
      this.abort("session disposed");
    } catch {
      /* ignore */
    }
    this._listeners.clear();
    this._toolAllow = null;
    this._registryCache = null;
    try {
      this._unsubscribeSession?.();
    } catch (err) {
      log.warn("kernel session unsubscribe failed", err?.message || err);
    }
    this._unsubscribeSession = null;
    this._releaseTaskRuntime();
    try {
      this.kernelSession.dispose();
    } catch (err) {
      log.warn("kernel session dispose failed", err?.message || err);
    }
  }

  /**
   * Abort every live task and release the task store and the mission ledger.
   * The sqlite handles are closed only once the in-flight child runs have
   * settled — a task writes its final status (and its crew result) back to
   * those stores, so closing them early would throw.
   */
  _releaseTaskRuntime() {
    const manager = this._taskManager;
    const store = this._taskStore;
    const missionStore = this._missionStore;
    this._taskManager = null;
    this._taskStore = null;
    this._missionStore = null;
    if (!manager && !store && !missionStore) return;
    try {
      manager?.dispose();
    } catch (err) {
      log.warn("kernel task manager dispose failed", err?.message || err);
    }
    const live = manager?.live instanceof Map
      ? [...manager.live.values()].map((entry) => entry?.promise).filter(Boolean)
      : [];
    const release = () => {
      closeTaskStore(store);
      closeMissionStore(missionStore);
    };
    if (!live.length) {
      release();
      return;
    }
    Promise.allSettled(live).then(release, release);
  }

  /**
   * The P4 mission / crew ledger, opened on demand (only when the parent can
   * actually delegate). Reused for the life of this backend.
   * @returns {MissionStore}
   */
  _ensureMissionStore() {
    if (!this._missionStore) this._missionStore = kernelMissionStore();
    return this._missionStore;
  }

  /** Text of the last completed assistant turn (fallback for `_runTurn`). */
  getLastAssistantText() {
    return this._lastAssistantText;
  }

  /**
   * Narrow the tool surface (mirrors pi `AgentSession.setActiveToolsByName`).
   * @param {string[]} names
   */
  setActiveToolsByName(names) {
    if (!Array.isArray(names)) return;
    this._toolAllow = new Set(names.map((name) => String(name)));
    // The allowed set shapes the registry's contents: drop the cache so the
    // next prompt recomposes the (narrower) surface instead of reusing it.
    this.invalidateRegistryCache();
  }

  /**
   * Drop the cached tool registry (and its canonical specs). Call after the
   * external tool surface changed without this backend noticing — MCP server
   * (re)connects, plugin (re)loads, any out-of-band toolset edit. The next
   * prompt then rebuilds the registry from scratch. (`setActiveToolsByName`
   * and `dispose` already invalidate from the inside; a settings PATCH
   * disposes the whole runner, which takes the backend — and this cache —
   * with it.)
   */
  invalidateRegistryCache() {
    this._registryCache = null;
  }

  /**
   * Hot-swap the model (mirrors pi `AgentSession.setModel`).
   * @param {any} model pi model object
   */
  async setModel(model) {
    if (!model || typeof model !== "object") return false;
    this.model = model;
    try {
      this.kernelSession.setModelId(String(model.id || ""));
    } catch (err) {
      log.warn("kernel setModelId failed", err?.message || err);
    }
    return true;
  }

  /**
   * @param {string} level
   * @param {{ persist?: boolean }} [_opts] accepted for pi parity; P1 never persists
   */
  setThinkingLevel(level, _opts) {
    this._thinkingLevel = normalizeThinkingLevel(level);
    return this._thinkingLevel;
  }

  /**
   * Thinking levels the current model accepts: `["off"]` when reasoning is
   * explicitly off, otherwise the fixed ladder minus the levels the model maps
   * to `null` (explicitly unsupported).
   * @returns {string[]}
   */
  getAvailableThinkingLevels() {
    let model = null;
    try {
      model = this._currentModel();
    } catch {
      model = null;
    }
    if (!model) return ["off"];
    if (model.reasoning === false) return ["off"];
    const map = model.thinkingLevelMap && typeof model.thinkingLevelMap === "object"
      ? model.thinkingLevelMap
      : null;
    if (!map) return [...KERNEL_THINKING_LEVELS];
    return KERNEL_THINKING_LEVELS.filter((level) => map[level] !== null);
  }

  /* ------------------------------------------------------------- internals */

  /**
   * The model gateway of the current engine generation (P6: the engine publishes
   * one `ModelGateway` over the built-in protocol adapters and replaces it on
   * every catalog/credential change). Without it there is no transport at all —
   * fail loudly instead of silently answering with an empty turn.
   * @returns {import("../kernel/model/gateway.js").ModelGateway}
   */
  _gateway() {
    const gateway = this.runner.engine?.modelGateway;
    if (!gateway || typeof gateway.stream !== "function") {
      throw new Error("no model gateway: engine has no modelGateway (P6 requires the kernel transport)");
    }
    return gateway;
  }

  /** The current model for this backend, or throw when nothing resolves. */
  _currentModel() {
    const wanted = this.model?.id || this.runner.modelId || "";
    const model = this._resolveModel(wanted) || this.model || null;
    if (!model) throw new Error(`no model available: ${wanted || "(default)"}`);
    return model;
  }

  /** @param {Record<string, any>} event */
  _emit(event) {
    for (const listener of [...this._listeners]) {
      try {
        listener(event);
      } catch {
        /* a broken listener must never break a turn */
      }
    }
  }

  /** Tool names this backend may expose right now. */
  _allowedToolNames(custom) {
    const names = new Set();
    try {
      for (const name of this.runner.activeToolNames?.(custom) || []) names.add(String(name));
    } catch (err) {
      log.warn("kernel backend: activeToolNames failed", err?.message || err);
    }
    if (this._toolAllow) {
      for (const name of [...names]) {
        if (!this._toolAllow.has(name)) names.delete(name);
      }
    }
    return names;
  }

  /**
   * Build the kernel tool surface for one prompt.
   *
   * Order matters (P3): every non-`subagent` tool first, then the TaskManager
   * (the task runtime reuses this very registry, minus the leaf-excluded
   * `subagent` / `task` tools), then the kernel `subagent` tool itself — so the
   * manager can never delegate to itself.
   *
   * P6: the eight builtin tools are the self-owned kernel tools
   * (`createBuiltinTools(cwd)`), no longer pi's `create*Tool` factories. Their
   * names, JSON schemas and `readOnly`/`concurrency` marks match what the pi
   * path exposed, so the tool surface is unchanged.
   *
   * @param {string} cwd
   * @param {any} gateway model gateway of the current prompt
   */
  _buildRegistry(cwd, gateway) {
    // P6 perf: composing a registry re-resolves every custom tool (MCP,
    // plugins, browser/computer, memory/skill/task-file factories) — all
    // runner-scoped and unchanged between prompts. Cache the composed
    // registry keyed by the mutable surface inputs; see `_registryCacheKey`
    // for what can invalidate it within a backend's lifetime.
    const key = this._registryCacheKey(cwd);
    const cached = this._registryCache;
    if (cached && cached.key === key) {
      // Same surface: reuse the registry (its closures are per-session, so
      // this stays inside one backend) and keep the task runtime pointed at
      // the CURRENT transport — gateway / cwd / thinking level move, the
      // tool surface does not.
      if (cached.delegate) this._refreshTaskRuntime(cached.registry, gateway, cwd, cached.profiles);
      return cached.registry;
    }
    const composed = this._composeRegistry(cwd, gateway);
    if (!composed.delegateOk) {
      // The subagent/task runtime failed to build: retry on the next prompt
      // (the uncached path rebuilt every prompt, keep that healing).
      return composed.registry;
    }
    this._registryCache = {
      key,
      registry: composed.registry,
      delegate: composed.delegate,
      profiles: composed.delegate ? (this._taskManager?.profiles ?? null) : null,
      // One canonical specs array per surface: every step of every prompt on
      // this backend sees the identical array object, which is exactly what
      // the budget's tools-JSON memo (budget.js) keys on.
      specs: canonicalizeToolSpecs(composed.registry.specs()),
    };
    return composed.registry;
  }

  /**
   * Cache key of the registry's mutable inputs. Everything else a registry is
   * built from is fixed for the backend's lifetime (runner construction
   * freezes preset / readOnly / subagent flags; the runner memoises the agent
   * catalog); these are the fields a live session can change without
   * recreating the runner.
   * @param {string} cwd
   * @returns {string}
   */
  _registryCacheKey(cwd) {
    const runner = this.runner;
    return JSON.stringify({
      cwd: String(cwd ?? ""),
      disabledToolsets: Array.isArray(runner.disabledToolsets) ? [...runner.disabledToolsets] : [],
      readOnly: runner.readOnly === true,
      allowSubagents: runner.allowSubagents === true,
      toolAllow: this._toolAllow ? [...this._toolAllow].sort().join(",") : "",
      toolAllowlist: Array.isArray(runner.toolAllowlist) ? [...runner.toolAllowlist].sort().join(",") : "",
    });
  }

  /**
   * Re-point the (already built) task runtime at the current prompt's
   * transport without recomposing the registry. Same assignments the
   * `_ensureTaskManager` re-point branch makes, minus the (cached, stable)
   * lane profiles.
   * @param {any} registry
   * @param {any} gateway
   * @param {string} cwd
   * @param {any[]|null} profiles
   */
  _refreshTaskRuntime(registry, gateway, cwd, profiles) {
    const manager = this._taskManager;
    if (!manager) return;
    manager.toolRegistry = registry;
    manager.gateway = gateway;
    if (profiles) manager.profiles = profiles;
    manager.cwd = cwd || "";
    manager.thinkingLevel = this._thinkingLevel;
    const taskRunner = manager.taskRunner;
    if (taskRunner) {
      taskRunner.toolRegistry = registry;
      taskRunner.gateway = gateway;
      if (profiles) taskRunner.profiles = profiles;
      taskRunner.cwd = cwd || "";
      taskRunner.thinkingLevel = this._thinkingLevel;
    }
  }

  /**
   * Canonical model-facing tool specs, memoised with the registry: one
   * identity-stable array per tool surface (byte-identical content to
   * canonicalizing fresh specs every step, without the per-step rebuild).
   * @param {any} registry
   * @returns {any[]}
   */
  _canonicalToolSpecs(registry) {
    const cached = this._registryCache;
    if (cached && cached.registry === registry) return cached.specs;
    return canonicalizeToolSpecs(registry.specs());
  }

  _composeRegistry(cwd, gateway) {
    const registry = new ToolRegistry();
    let custom = [];
    try {
      custom = this.runner.resolveCustomTools?.() || [];
    } catch (err) {
      log.warn("kernel backend: resolveCustomTools failed", err?.message || err);
      custom = [];
    }
    const allowed = this._allowedToolNames(custom);
    const delegate = this.runner.role === "main"
      && Boolean(this.runner.allowSubagents)
      && allowed.has(SUBAGENT_TOOL_NAME);

    let builtins = [];
    try {
      builtins = createBuiltinTools(cwd);
    } catch (err) {
      log.warn("kernel backend: createBuiltinTools failed", err?.message || err);
      builtins = [];
    }
    for (const tool of builtins) {
      const name = String(tool?.name ?? "");
      if (!name || !allowed.has(name)) continue;
      const readOnly = READ_ONLY_TOOLS.includes(name) || tool.readOnly === true;
      try {
        registry.register({
          ...tool,
          name,
          label: tool.label ? String(tool.label) : name,
          description: String(tool.description ?? ""),
          parameters: toolParameters(tool.parameters),
          readOnly,
          // Read-only tools are side-effect free, so consecutive ones may run together.
          concurrency: readOnly ? "safe" : "exclusive",
        }, { source: "builtin" });
      } catch (err) {
        log.warn(`kernel backend: 内置工具 ${name} 注册失败`, err?.message || err);
      }
    }

    for (const raw of custom) {
      const name = String(raw?.name || raw?.function?.name || "").trim();
      if (!name || !allowed.has(name) || typeof raw?.execute !== "function") continue;
      // Reserved for the TaskManager-backed tool below.
      if (name === SUBAGENT_TOOL_NAME) continue;
      const tool = isDesktopForegroundTool(name)
        ? wrapDesktopForegroundTool(raw, this._foregroundGrants)
        : raw;
      try {
        // A matching name alone cannot vouch for an injected replacement tool.
        const readOnly = READ_ONLY_TASK_TOOLS.includes(name) && tool.readOnly === true;
        registry.register(adaptCustomTool(tool, { readOnly, perCallConsent: tool !== raw }));
      } catch (err) {
        log.warn(`kernel backend: 自定义工具 ${name} 注册失败`, err?.message || err);
      }
    }

    let delegateOk = true;
    if (delegate) {
      try {
        const taskManager = this._ensureTaskManager({ registry, gateway, cwd });
        // P4: the Crew ledger is opened only when the parent can delegate. A
        // ledger that fails to open must not cost us the delegation tool.
        let missionStore = null;
        try {
          missionStore = this._ensureMissionStore();
        } catch (err) {
          log.warn("kernel backend: mission ledger unavailable", err?.message || err);
        }
        registry.register(createKernelSubagentTool({
          runner: this.runner,
          taskManager,
          missionStore,
          profiles: taskManager.profiles,
          availableAgents: this._availableAgents(),
        }), { source: "kernel" });
      } catch (err) {
        delegateOk = false;
        log.warn("kernel backend: 内核 subagent 工具注册失败", err?.message || err);
      }
    }
    return { registry, delegate, delegateOk };
  }

  /** Agent profiles the parent may delegate to right now. */
  _availableAgents() {
    try {
      const agents = this.runner._availableSubagentAgents?.() || [];
      return agents.filter((agent) => agent && agent.name);
    } catch (err) {
      log.warn("kernel backend: _availableSubagentAgents failed", err?.message || err);
      return [];
    }
  }

  /**
   * The agent catalog as kernel {@link TaskProfile} lanes: same name, same
   * system prompt, same tool allow-list, same read-only flag.
   *
   * P5 appends the three sprint-harness lanes (`planner` / `developer` /
   * `evaluator`) so the TaskRunner can resolve the lanes the harness asks for.
   * They are additive and never shadow a catalog agent of the same name.
   * @returns {Array<import("../kernel/contracts.js").TaskProfile>}
   */
  _taskProfiles() {
    const lanes = this._availableAgents().map((agent) => {
      // Same prompt scaffold as HarnessRunner.buildSystemPrompt() for a subagent:
      // preamble + role body + shared guide + runtime block. Without it the task
      // lanes drift from the pi subagent prompt (and lose the "you are a subagent"
      // contract the model relies on).
      let runtimeBlock = "";
      try {
        runtimeBlock = this.runner._runtimeBlock?.() || "";
      } catch {
        runtimeBlock = "";
      }
      if (agent.readOnly === true && !this.runner.readOnly) {
        runtimeBlock = runtimeBlock
          ? `${runtimeBlock}\n- 只读约束：禁止使用 write / edit / bash / powershell 等变更类工具。`
          : "- 只读约束：禁止使用 write / edit / bash / powershell 等变更类工具。";
      }
      return {
        name: agent.name,
        description: agent.description || "",
        systemPrompt: buildSystemPrompt([SUBAGENT_PREAMBLE, agentSystemPrompt(agent), agent.readOnly ? "" : COMMON_GUIDE, runtimeBlock]),
        tools: agent.tools === "all" ? "all" : [...(agent.tools || [])],
        readOnly: agent.readOnly === true,
      };
    });
    const seen = new Set(lanes.map((lane) => String(lane.name || "").toLowerCase()));
    for (const lane of HARNESS_LANE_PROFILES) {
      if (seen.has(lane.name)) continue;
      lanes.push({ ...lane, systemPrompt: buildSystemPrompt([lane.systemPrompt]) });
      seen.add(lane.name);
    }
    return lanes;
  }

  /**
   * The TaskManager is built once per backend and re-pointed at the current
   * prompt's registry / gateway / lanes (they change when the tool surface does).
   */
  _ensureTaskManager({ registry, gateway, cwd }) {
    const profiles = this._taskProfiles();
    if (!this._taskManager) {
      this._taskStore = kernelTaskStore();
      this._taskManager = new TaskManager({
        store: this._taskStore,
        threadId: this.runner.sessionId,
        sessionStore: this.store,
        gateway,
        toolRegistry: registry,
        makeToolExecutor: (info) => this._makeToolExecutor(info),
        cwd: cwd || "",
        thinkingLevel: this._thinkingLevel,
        profiles,
        runnerOptions: { resolveModel: this._resolveModel },
        maxConcurrency: KERNEL_TASK_DEFAULTS.maxConcurrency,
        maxTasks: KERNEL_TASK_DEFAULTS.maxTasks,
      });
      return this._taskManager;
    }
    const manager = this._taskManager;
    manager.toolRegistry = registry;
    manager.gateway = gateway;
    manager.profiles = profiles;
    manager.cwd = cwd || "";
    manager.thinkingLevel = this._thinkingLevel;
    const taskRunner = manager.taskRunner;
    if (taskRunner) {
      taskRunner.toolRegistry = registry;
      taskRunner.gateway = gateway;
      taskRunner.profiles = profiles;
      taskRunner.cwd = cwd || "";
      taskRunner.thinkingLevel = this._thinkingLevel;
    }
    return manager;
  }

  /** Each turn has fresh loop state. Approval cache identity follows the task. */
  _makeToolExecutor({ registry, task }) {
    const runnerKey = task?.id || this.runner.runnerKey;
    const guards = createKernelGuards({
      runner: this.runner,
      gate: this._gate(task?.id),
      onMetric: (metric) => this._publishToolMetric({ ...metric, runner: runnerKey }),
    });
    return new ToolExecutor({ registry, guard: guards.guard, clamp: guards.clamp });
  }

  /** Tool-accuracy metric sink (same topic the pi path publishes). */
  _publishToolMetric(metric) {
    const runner = this.runner;
    try {
      void runner._publish?.("tool_accuracy", {
        runner: runner.runnerKey,
        session_id: runner.sessionId,
        ...metric,
      });
    } catch {
      /* metrics must never break a tool call */
    }
  }

  /** The shared policy gate (hooks.json + approval floor + human approval). */
  _gate(taskId) {
    const runner = this.runner;
    let pluginManager = runner.pluginManager || null;
    if (!pluginManager) {
      try {
        pluginManager = getPluginManager();
      } catch {
        pluginManager = null;
      }
    }
    return createToolCallGate(runner.hooks, {
      approval: runner.approval,
      approvalContext: taskId ? { ...runner.approvalContext, botId: taskId } : runner.approvalContext,
      approvalTimeoutMs: runner.approvalTimeoutMs,
      pluginManager,
      onForegroundApproved: this._foregroundGrants.grant,
      onViolation: (info) => {
        void runner._publish?.("tool_blocked", { ...info, turn: runner.turnCount });
      },
      onApprovalRequested: (request, detail) => {
        void runner._publish?.("approval_requested", {
          id: request?.id,
          status: request?.status,
          tool: detail?.tool,
          reason: detail?.verdict?.reason || detail?.reason || null,
          session_id: runner.sessionId,
          runner: taskId || runner.runnerKey,
        });
        try {
          runner.onApprovalRequested?.(request, detail);
        } catch {
          /* listener errors must not break the gate */
        }
      },
      onApprovalResolved: (info) => {
        void runner._publish?.("approval_resolved", {
          ...info,
          session_id: runner.sessionId,
          runner: taskId || runner.runnerKey,
        });
        try {
          runner.onApprovalResolved?.(info);
        } catch {
          /* ignore */
        }
      },
    });
  }

  async _runPrompt(text, signal) {
    this._lastAssistantText = "";
    signal?.throwIfAborted();
    if (this._disposed) throw new Error("内核会话已释放");
    const model = this._currentModel();
    this.model = model;
    const gateway = this._gateway();
    const cwd = this.runner.cwd;
    const registry = this._buildRegistry(cwd, gateway);
    // One specs array per prompt (per surface, thanks to the registry cache):
    // the budget's tools-JSON memo and the KV prefix both win on identity.
    const toolSpecs = this._canonicalToolSpecs(registry);
    const tools = this._makeToolExecutor({ registry });
    const systemPrompt = buildSystemPrompt([this.runner.buildSystemPrompt?.(), this.runner.buildAppendix?.()]);

    /* Context budget + compaction for this prompt (contract §P2-A.4). */
    const turnRunner = new TurnRunner({
      session: this.kernelSession,
      gateway,
      tools,
      systemPrompt,
      toolSpecs: () => toolSpecs,
      modelId: String(model.id || ""),
      thinkingLevel: this._thinkingLevel,
      contextModel: model,
    });
    const controller = new AbortController();
    this._activeTurn = { turnRunner, controller };
    try {
      const result = await turnRunner.run({
        input: String(text ?? ""),
        signal: signal ? AbortSignal.any([signal, controller.signal]) : controller.signal,
        onEvent: (event) => this._emit(event),
      });
      this._lastAssistantText = result.text;
      return result;
    } finally {
      this._activeTurn = null;
    }
  }
}

/**
 * Import the harness history of a legacy (pi-era / pre-P6) session into a still
 * empty kernel session — once (contract §N.4).
 *
 * Only `user` / `assistant` texts are taken (tool traffic stays in the read-only
 * pi JSONL), empty texts are skipped, and at most the last {@link LEGACY_IMPORT_LIMIT}
 * messages are replayed. A trailing unanswered `user` message is dropped: it is
 * either the prompt that triggered this very session (`HarnessSession.say()`
 * persists the user message *before* the turn runs) or a turn that never ran, and
 * the TurnRunner re-appends it as the turn input.
 *
 * The session is flagged `seededFromHarness: true` so a reopen never duplicates
 * history; a session that already has message entries is left alone.
 *
 * @param {any} runner HarnessRunner
 * @param {SessionStore} store kernel session store
 * @param {KernelSession} kernelSession
 * @returns {number} how many messages were imported
 */
function importLegacyHarnessMessages(runner, store, kernelSession) {
  // Children share the parent's harness session id: never seed a task session
  // with the parent's conversation.
  if (runner.role !== "main") return 0;
  let history = [];
  try {
    history = runner.store?.listHarnessMessages?.(runner.sessionId) || [];
  } catch (err) {
    log.warn("kernel backend: legacy history unavailable", err?.message || err);
    return 0;
  }
  if (!Array.isArray(history) || !history.length) return 0;

  const record = store.getSession(kernelSession.id);
  if (!record) return 0;
  if (record.metadata?.seededFromHarness === true) return 0;
  try {
    if (store.getBranch(kernelSession.id).some((entry) => entry.kind === ENTRY_KINDS.MESSAGE)) return 0;
  } catch {
    return 0;
  }

  const replay = history
    .filter((message) => {
      const speaker = String(message?.speaker ?? "");
      if (speaker !== "user" && speaker !== "assistant") return false;
      return String(message?.content ?? "").trim().length > 0;
    })
    .slice(-LEGACY_IMPORT_LIMIT)
    .map((message) => ({ ...message }));
  while (replay.length && String(replay[replay.length - 1].speaker) === "user") replay.pop();
  if (!replay.length) return 0;

  let imported = 0;
  for (const message of replay) {
    const text = String(message.content ?? "");
    const parsed = Date.parse(String(message.ts ?? ""));
    const timestamp = Number.isFinite(parsed) ? parsed : Date.now();
    try {
      if (message.speaker === "user") {
        kernelSession.appendMessage({ role: "user", content: text, timestamp });
      } else {
        kernelSession.appendMessage({
          role: "assistant",
          content: [{ type: "text", text }],
          stopReason: "stop",
          timestamp,
        });
      }
      imported += 1;
    } catch (err) {
      log.warn("kernel backend: legacy message import failed", err?.message || err);
    }
  }
  if (!imported) return 0;
  store.updateSession(kernelSession.id, {
    metadata: { ...(record.metadata || {}), seededFromHarness: true },
  });
  return imported;
}

/**
 * Create the kernel-backed session for one HarnessRunner.
 *
 * @param {any} runner HarnessRunner
 * @returns {Promise<KernelBackend>} the native session backend
 */
export async function createKernelBackend(runner) {
  if (!runner) throw new Error("createKernelBackend 需要 HarnessRunner");
  const engine = runner.engine || null;
  const model = (runner.modelId && engine?.getModel?.(runner.modelId)) || engine?.defaultModel || null;
  if (!model) throw new Error("no model available: engine has no resolvable default model");

  const store = kernelStore();
  const id = `kernel:${runner.sessionId}:${runner.runnerKey}`;
  const cwd = runner.cwd || "";
  if (cwd) fs.mkdirSync(cwd, { recursive: true });
  const kernelSession = store.getSession(id)
    ? new KernelSession({ store, id })
    : KernelSession.create(store, { id, cwd, modelId: String(model.id || "") });

  if (cwd && kernelSession.cwd !== cwd) store.updateSession(id, { cwd });
  const imported = importLegacyHarnessMessages(runner, store, kernelSession);
  if (imported > 0) {
    log.info(`kernel session ${id} seeded with ${imported} legacy harness messages`);
  }

  const backend = new KernelBackend(runner, { store, kernelSession, model });
  log.info(`kernel session ready for ${runner.runnerKey}@${runner.sessionId} role=${runner.role} model=${model.provider}/${model.id}`);
  return backend;
}

export default createKernelBackend;
