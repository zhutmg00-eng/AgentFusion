/**
 * Kernel P3 — TaskRunner: runs one task (one lane profile) for one turn.
 *
 * Contract: docs/KERNEL_P2_P3_CONTRACT.md §P3 I3. The runner owns everything a
 * task needs to become a self-contained kernel turn:
 *
 *   task record  ->  KernelSession (created on first run, reused on resume)
 *                ->  tool surface restricted to the lane (leaf + read-only + allow-lists)
 *                ->  TurnRunner with a `budget + 1` step budget and a final-report nudge
 *                ->  durable status/result/usage written back to the TaskStore
 *
 * `runTask()` never throws for runtime outcomes: an aborted run becomes
 * `cancelled`, a model/transport error becomes `failed`, and both come back as
 * `{ task, result, profile }`. Only programming errors (unknown task id, a
 * missing store or a `makeToolExecutor` that does not return an executor) throw.
 *
 * For steering/stopping a live task, two hooks are offered:
 *   - `runTask(taskId, { onRunner })` calls back with the TurnRunner as soon as it exists,
 *   - `activeRun(taskId)` returns `{ taskId, turnRunner, startedAt }` while the run is live.
 * `TaskManager` uses `activeRun()`.
 *
 * Final step (H-16, Alma `subagent.go:1014-1030` three-phase tail): the task
 * runner tracks its own work-step counter through the executor and ends every
 * run with  work → warn → report. On the report step the model sees no tools
 * (TurnRunner's `finalReportPrompt` step), and a `tool_call` emitted there is
 * refused without execution by the wrapped executor. Every run yields a
 * structured report (`task.meta.report`, returned as `report`).
 */
import { FINAL_REPORT_NUDGE, KERNEL_DEFAULTS, TASK_STATUS, emptyUsage, sumUsage } from "../contracts.js";
import { KernelSession } from "../session/index.js";
import { ToolRegistry, ToolExecutor } from "../tools/index.js";
import { TurnRunner } from "../turn/index.js";
import { buildFinalReport, createFinalStepPolicy } from "./final_step.js";
import { resolveTaskProfile, resolveTaskToolNames, taskProfileSystemPrompt } from "./profiles.js";

/**
 * A TurnResult-shaped object for runs that never reached the model (cancelled
 * before launch, or a thrown programming error inside the run).
 * @param {{ aborted?: boolean, error?: string|null, model?: string|null }} [overrides]
 * @returns {import("../contracts.js").TurnResult}
 */
export function emptyTurnResult({ aborted = false, error = null, model = null } = {}) {
  return {
    text: "",
    segments: [],
    usage: emptyUsage(),
    usageRaw: null,
    ms: 0,
    telemetry: {},
    toolsUsed: [],
    toolCalls: [],
    aborted,
    error,
    model,
    steps: 0,
  };
}

export class TaskRunner {
  /**
   * @param {Object} options
   * @param {import("./store.js").TaskStore} options.store
   * @param {import("../session/store.js").SessionStore} options.sessionStore
   * @param {any} options.gateway                  ModelGateway (needs `stream()`)
   * @param {import("../tools/registry.js").ToolRegistry} options.toolRegistry
   * @param {(info: { registry: ToolRegistry, task: import("../contracts.js").TaskRecord, profile: import("../contracts.js").TaskProfile }) => any} [options.makeToolExecutor]
   * @param {(id?: string) => any} [options.resolveModel] Context limits for this task.
   * @param {string} [options.cwd]
   * @param {string} [options.thinkingLevel]
   * @param {Array<import("../contracts.js").TaskProfile>} [options.profiles]  Extra lanes.
   * @param {(task: import("../contracts.js").TaskRecord, profile: import("../contracts.js").TaskProfile) => string} [options.systemPrompt]
   * @param {(event: any) => void} [options.onEvent]  Fallback event listener (events carry `taskId`).
   * @param {() => number} [options.now]
   * @param {Record<string, any>} [options.turnOptions]  Extra TurnRunner options (hooks are merged).
   * @param {number} [options.finalStepWarnBefore]  H-16: working steps that carry the "last step ahead" banner (default 1).
   */
  constructor(options = {}) {
    const {
      store,
      sessionStore,
      gateway,
      toolRegistry,
      makeToolExecutor,
      cwd = "",
      thinkingLevel = "off",
      profiles = [],
      systemPrompt = (task, profile) => taskProfileSystemPrompt(profile),
      onEvent = null,
      now = () => Date.now(),
      turnOptions = {},
      resolveModel,
      finalStepWarnBefore = 1,
    } = options || {};

    if (!store || typeof store.getTask !== "function") throw new Error("TaskRunner 需要 TaskStore");
    if (!sessionStore || typeof sessionStore.getSession !== "function") {
      throw new Error("TaskRunner 需要 SessionStore");
    }
    if (!gateway || typeof gateway.stream !== "function") {
      throw new Error("TaskRunner 需要带 stream() 的 gateway");
    }
    if (!toolRegistry || typeof toolRegistry.names !== "function") {
      throw new Error("TaskRunner 需要 ToolRegistry");
    }

    this.store = store;
    this.sessionStore = sessionStore;
    this.gateway = gateway;
    this.toolRegistry = toolRegistry;
    this.makeToolExecutor =
      typeof makeToolExecutor === "function" ? makeToolExecutor : ({ registry }) => new ToolExecutor({ registry });
    this.cwd = String(cwd ?? "");
    this.thinkingLevel = thinkingLevel;
    this.profiles = Array.isArray(profiles) ? profiles : [];
    this.systemPrompt = typeof systemPrompt === "function" ? systemPrompt : () => String(systemPrompt ?? "");
    this.onEvent = typeof onEvent === "function" ? onEvent : null;
    this.now = typeof now === "function" ? now : () => Date.now();
    this.resolveModel = resolveModel;
    this.turnOptions = turnOptions && typeof turnOptions === "object" ? turnOptions : {};
    this.finalStepWarnBefore = Number.isFinite(finalStepWarnBefore) && finalStepWarnBefore >= 0 ? Math.floor(finalStepWarnBefore) : 1;

    /** @type {Map<string, { taskId: string, startedAt: number, turnRunner: any, promise: Promise<any>|null }>} */
    this._runs = new Map();
  }

  /**
   * The live run handle of a task (null when the task is not running here).
   * @param {string} taskId
   * @returns {{ taskId: string, startedAt: number, turnRunner: any, promise: Promise<any>|null }|null}
   */
  activeRun(taskId) {
    const id = String(taskId ?? "");
    return this._runs.get(id) || null;
  }

  /** Ids of the tasks currently executing in this runner. */
  activeTaskIds() {
    return [...this._runs.keys()];
  }

  /**
   * Run (or resume) a task.
   *
   * @param {string} taskId
   * @param {Object} [opts]
   * @param {string} [opts.input]        User text for this run; defaults to `task.prompt`.
   * @param {AbortSignal} [opts.signal]
   * @param {(event: any) => void} [opts.onEvent]
   * @param {(turnRunner: TurnRunner) => void} [opts.onRunner]  Called once the TurnRunner exists.
   * @returns {Promise<{ task: import("../contracts.js").TaskRecord, result: import("../contracts.js").TurnResult, profile: import("../contracts.js").TaskProfile, report?: Record<string, any> }>}
   */
  async runTask(taskId, opts = {}) {
    const id = String(taskId ?? "");
    const existing = this._runs.get(id);
    if (existing && existing.promise) return existing.promise;

    /** @type {{ taskId: string, startedAt: number, turnRunner: any, promise: Promise<any>|null }} */
    const entry = { taskId: id, startedAt: this.now(), turnRunner: null, promise: null };
    this._runs.set(id, entry);
    try {
      entry.promise = this._runTask(id, { ...(opts || {}), entry });
      return await entry.promise;
    } finally {
      if (this._runs.get(id) === entry) this._runs.delete(id);
    }
  }

  /* ----------------------------------------------------------- internals */

  /**
   * @param {string} taskId
   * @param {{ input?: string, signal?: AbortSignal, onEvent?: Function, onRunner?: Function, entry: any }} opts
   */
  async _runTask(taskId, { input, signal, onEvent, onRunner, entry } = {}) {
    const store = this.store;
    const task = store.getTask(taskId);
    if (!task) throw new Error(`任务不存在：${taskId}`);

    const profile = resolveTaskProfile(task.lane, this.profiles);
    const now = () => this.now();
    const listener = typeof onEvent === "function" ? onEvent : this.onEvent;
    const emit = (event) => {
      if (typeof listener !== "function") return;
      try {
        listener({ ...event, taskId });
      } catch {
        /* a throwing listener must never break a task run */
      }
    };

    store.updateTask(taskId, { status: TASK_STATUS.RUNNING, error: null });

    /* session: one KernelSession per task, reused on resume */
    const sessionId = task.sessionId || `task:${task.id}`;
    let session;
    if (this.sessionStore.getSession(sessionId)) {
      session = new KernelSession({ store: this.sessionStore, id: sessionId });
    } else {
      session = KernelSession.create(this.sessionStore, {
        id: sessionId,
        cwd: typeof task.meta?.cwd === "string" && task.meta.cwd ? task.meta.cwd : this.cwd,
        modelId: task.modelId || "",
      });
    }
    if (task.sessionId !== sessionId) store.updateTask(taskId, { sessionId });

    /* tool surface: leaf constraint + profile裁剪 + allowedTools 交集 */
    const registry = this._buildToolRegistry(task, profile);
    const executor = this.makeToolExecutor({ registry, task, profile });
    if (!executor || typeof executor.executeBatch !== "function") {
      throw new Error("makeToolExecutor 必须返回带 executeBatch() 的 ToolExecutor");
    }

    const budget = this._stepBudget(task);
    const model = this.resolveModel?.(task.modelId);
    let specs = null;

    /* H-16: work → warn → report. The policy counts work steps through the
     * executor (one per batch actually executed), so it knows which step the
     * next model request is for even though TurnRunner owns the loop. */
    const finalStep = createFinalStepPolicy({ budget, warnBefore: this.finalStepWarnBefore, now });
    const guardedExecutor = finalStep.wrapExecutor(executor);

    /** @type {TurnRunner} */
    const turnRunner = new TurnRunner({
      ...this.turnOptions,
      session,
      gateway: this.gateway,
      tools: guardedExecutor,
      systemPrompt: () => {
        const value = this.systemPrompt(task, profile);
        return finalStep.promptFor(typeof value === "string" ? value : String(value ?? ""), finalStep.nextStep);
      },
      // 与 harness/_runPrompt 相同的 memo 策略：同一 registry 只取一次 specs 数组，
      // 让 budget 的 toolsJson identity memo 在委派任务的每一步都能命中。
      // 最后一步（report）不暴露任何工具：模型无法在该步发起工具调用。
      toolSpecs: () => finalStep.toolsFor((specs ||= registry.specs()), finalStep.nextStep),
      modelId: model?.id || task.modelId || undefined,
      contextModel: model,
      thinkingLevel: task.thinkingLevel || this.thinkingLevel || null,
      maxSteps: budget + 1,
      now,
      finalReportPrompt: FINAL_REPORT_NUDGE,
    });

    entry.turnRunner = turnRunner;
    if (typeof onRunner === "function") {
      try {
        onRunner(turnRunner);
      } catch {
        /* an observer must never break a task run */
      }
    }

    let result;
    try {
      result = await turnRunner.run({ input: input ?? task.prompt, signal, onEvent: emit });
    } catch (err) {
      const message = err?.message ? String(err.message) : String(err);
      store.updateTask(taskId, { status: TASK_STATUS.FAILED, error: message, result: null });
      return {
        task: store.getTask(taskId),
        result: emptyTurnResult({ error: message, model: task.modelId || null }),
        profile,
      };
    }

    const text = typeof result?.text === "string" ? result.text : "";
    const hasText = text.trim().length > 0;

    /** @type {string} */
    let status;
    /** @type {string|null} */
    let error = null;
    if (result?.aborted === true) {
      status = TASK_STATUS.CANCELLED;
      error = result.error || "已取消";
    } else if (result?.error) {
      status = TASK_STATUS.FAILED;
      error = String(result.error);
    } else {
      status = TASK_STATUS.COMPLETED;
      error = null;
    }

    const usage = sumUsage(store.getTask(taskId)?.usage, result?.usage);
    /* H-16: structured final report (persisted on task.meta, returned as `report`).
     * `task.result` stays the plain report text for existing consumers. */
    const report = buildFinalReport({ result, task, profile, status, budget, policy: finalStep, now });
    store.updateTask(taskId, { status, result: hasText ? text : null, error, usage, meta: { report } });

    return { task: store.getTask(taskId), result, profile, report };
  }

  /** Step budget of a task (`task.maxSteps` or the kernel default). */
  _stepBudget(task) {
    const declared = Number(task?.maxSteps);
    if (Number.isFinite(declared) && declared > 0) return Math.floor(declared);
    return KERNEL_DEFAULTS.maxSteps;
  }

  /**
   * Build the sub-registry the task actually sees.
   * @param {import("../contracts.js").TaskRecord} task
   * @param {import("../contracts.js").TaskProfile} profile
   * @returns {ToolRegistry}
   */
  _buildToolRegistry(task, profile) {
    const names = resolveTaskToolNames({
      profile,
      allowedTools: task.allowedTools,
      registry: this.toolRegistry,
    });
    const registry = new ToolRegistry();
    for (const name of names) {
      const def = this.toolRegistry.get(name);
      if (def) registry.register(def);
    }
    return registry;
  }
}

export default TaskRunner;
