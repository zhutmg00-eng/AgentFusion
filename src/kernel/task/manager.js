/**
 * Kernel P3 — TaskManager: the scheduling and control plane of the task runtime.
 *
 * Contract: docs/KERNEL_P2_P3_CONTRACT.md §P3 I4. One manager owns:
 *
 *   - the task cap (`maxTasks`, counting `created` + `running`),
 *   - the concurrency queue (`maxConcurrency`; queued tasks stay `created`),
 *   - foreground waits that get promoted to the background (`promoteAfterMs`)
 *     without cancelling the running task,
 *   - the control surface: `taskOutput` / `send` (steer) / `stop` / `resume`,
 *   - lifecycle notifications: `task_started` / `task_promoted` / `task_finished`.
 *
 * Live runs are kept in `live: Map<taskId, entry>`; the entry holds the abort
 * controller and a deferred promise that always resolves to
 * `{ task, result, profile }` — the same shape `TaskRunner.runTask()` returns.
 */
import { KERNEL_TASK_DEFAULTS, TASK_STATUS, emptyUsage } from "../contracts.js";
import { TaskRunner } from "./runner.js";
import { resolveTaskProfile } from "./profiles.js";

/** User input used by `resume()` when no explicit prompt is given. */
export const RESUME_INPUT = "继续完成该任务，基于当前进度继续。";

/** Statuses that count as "active" for the `maxTasks` cap and as "resumable" for `resume()`. */
const ACTIVE_STATUSES = Object.freeze([TASK_STATUS.CREATED, TASK_STATUS.RUNNING]);
const TERMINAL_STATUSES = Object.freeze([TASK_STATUS.COMPLETED, TASK_STATUS.FAILED, TASK_STATUS.CANCELLED]);

/** A TurnResult-shaped object for a task that was cancelled before it ever started. */
function cancelledTurnResult(error) {
  return {
    text: "",
    segments: [],
    usage: emptyUsage(),
    usageRaw: null,
    ms: 0,
    telemetry: {},
    toolsUsed: [],
    toolCalls: [],
    aborted: true,
    error,
    model: null,
    steps: 0,
  };
}

/**
 * Forward an external abort signal to a local controller.
 * @param {AbortController} controller
 * @param {AbortSignal|undefined} signal
 * @returns {() => void} unlink
 */
function linkSignal(controller, signal) {
  if (!signal) return () => {};
  if (signal.aborted) {
    try {
      controller.abort(signal.reason);
    } catch {
      /* ignore */
    }
    return () => {};
  }
  const onAbort = () => {
    try {
      controller.abort(signal.reason);
    } catch {
      /* ignore */
    }
  };
  signal.addEventListener("abort", onAbort, { once: true });
  return () => signal.removeEventListener("abort", onAbort);
}

export class TaskManager {
  /**
   * @param {Object} options
   * @param {import("./store.js").TaskStore} options.store
   * @param {import("../session/store.js").SessionStore} options.sessionStore
   * @param {any} options.gateway
   * @param {import("../tools/registry.js").ToolRegistry} options.toolRegistry
   * @param {Function} [options.makeToolExecutor]
   * @param {string} [options.cwd]
   * @param {string} [options.thinkingLevel]
   * @param {Array<import("../contracts.js").TaskProfile>} [options.profiles]
   * @param {string} [options.threadId] Restrict task lookup, control and creation to this harness session.
   * @param {number} [options.maxConcurrency]
   * @param {number} [options.maxTasks]
   * @param {number} [options.promoteAfterMs]
   * @param {(kind: "task_started"|"task_promoted"|"task_finished", payload: Record<string, any>) => void} [options.onLifecycle]
   * @param {Record<string, any>} [options.runnerOptions]  Passed through to TaskRunner.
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
      maxConcurrency = KERNEL_TASK_DEFAULTS.maxConcurrency,
      maxTasks = KERNEL_TASK_DEFAULTS.maxTasks,
      promoteAfterMs = KERNEL_TASK_DEFAULTS.promoteAfterMs,
      onLifecycle = null,
      runnerOptions = {},
    } = options || {};

    if (!store || typeof store.getTask !== "function") throw new Error("TaskManager 需要 TaskStore");

    this.store = store;
    this.threadId = options.threadId ?? null;
    this.sessionStore = sessionStore;
    this.gateway = gateway;
    this.toolRegistry = toolRegistry;
    this.profiles = Array.isArray(profiles) ? profiles : [];
    this.cwd = String(cwd ?? "");
    this.thinkingLevel = thinkingLevel;
    this.maxConcurrency = Number.isFinite(maxConcurrency) && maxConcurrency > 0
      ? Math.floor(maxConcurrency)
      : KERNEL_TASK_DEFAULTS.maxConcurrency;
    this.maxTasks = Number.isFinite(maxTasks) && maxTasks > 0 ? Math.floor(maxTasks) : KERNEL_TASK_DEFAULTS.maxTasks;
    this.promoteAfterMs = Number.isFinite(promoteAfterMs) ? promoteAfterMs : KERNEL_TASK_DEFAULTS.promoteAfterMs;
    this.onLifecycle = typeof onLifecycle === "function" ? onLifecycle : null;
    this.now = () => Date.now();

    /** @type {TaskRunner} */
    this.taskRunner = new TaskRunner({
      store,
      sessionStore,
      gateway,
      toolRegistry,
      makeToolExecutor,
      cwd: this.cwd,
      thinkingLevel: this.thinkingLevel,
      profiles: this.profiles,
      ...(runnerOptions && typeof runnerOptions === "object" ? runnerOptions : {}),
    });

    /** @type {Map<string, any>} live (queued or running) tasks */
    this.live = new Map();
    // Created but not launched here, including outer sprint bookkeeping rows.
    this.reserved = new Set();
    /** @type {any[]} entries waiting for a concurrency slot (FIFO) */
    this.queue = [];
    /** @type {Set<string>} tasks whose foreground wait was promoted to the background */
    this.promoted = new Set();
  }

  /* --------------------------------------------------------------- create */

  /**
   * Create a task record. Throws on invalid input or when the active-task cap
   * is reached (both are caller mistakes, not runtime outcomes).
   *
   * @param {Object} input  Same shape as `TaskStore.createTask()`, plus `meta`.
   * @returns {import("../contracts.js").TaskRecord}
   */
  createTask(input = {}) {
    const { description, prompt, lane = "worker", meta = {}, threadId, id } = input || {};

    const desc = typeof description === "string" ? description.trim() : "";
    if (desc.length < 3 || desc.length > 80) {
      throw new Error("任务描述需为 3-80 个字符的文本");
    }
    const promptText = typeof prompt === "string" ? prompt.trim() : "";
    if (!promptText) throw new Error("任务 prompt 不能为空");

    if (this._activeCount() >= this.maxTasks) {
      throw new Error("任务数已达上限（maxTasks）");
    }

    const task = this.store.createTask({
      ...input,
      ...(id ? { id } : {}),
      description: desc,
      prompt: promptText,
      lane: typeof lane === "string" && lane.trim() ? lane.trim() : "worker",
      threadId: this.threadId ?? threadId ?? meta?.threadId ?? "",
      status: TASK_STATUS.CREATED,
      meta,
    });
    this.reserved.add(task.id);
    return task;
  }

  /* -------------------------------------------------------------- start */

  /**
   * Start (or resume) a task. When every concurrency slot is busy the task is
   * queued and keeps the `created` status until it gets a slot.
   *
   * @param {string} taskId
   * @param {Object} [opts]
   * @param {string} [opts.input]
   * @param {AbortSignal} [opts.signal]
   * @param {(event: any) => void} [opts.onEvent]
   * @returns {{ taskId: string, promise: Promise<{ task: any, result: any, profile: any }>, task: any, status: string }}
   */
  start(taskId, { input, signal, onEvent } = {}) {
    const id = String(taskId ?? "");
    const existing = this.live.get(id);
    if (existing) {
      return { taskId: id, promise: existing.promise, task: this.getTask(id), status: existing.state };
    }

    const task = this.getTask(id);
    if (!task) throw new Error(`任务不存在：${id}`);

    if (!this.reserved.has(id) && this._activeCount() >= this.maxTasks) {
      throw new Error("任务数已达上限（maxTasks）");
    }
    const queued = this._runningCount() >= this.maxConcurrency;
    if (queued && task.status !== TASK_STATUS.CREATED) {
      this.store.updateTask(id, { status: TASK_STATUS.CREATED, error: null });
    }
    this.reserved.delete(id);
    const controller = new AbortController();
    const unlink = linkSignal(controller, signal);

    let resolveOuter;
    const promise = new Promise((resolve) => {
      resolveOuter = resolve;
    });
    // A live entry's promise may never be awaited by anyone (`run({ wait: false })`);
    // the no-op handler keeps a rejected run from becoming an unhandled rejection.
    promise.catch(() => {});

    /** @type {any} */
    const entry = {
      taskId: id,
      lane: task.lane,
      task,
      controller,
      unlink,
      promise,
      resolve: resolveOuter,
      state: "queued",
      startedAt: null,
      input,
      onEvent,
    };
    this.live.set(id, entry);

    const cancelWaiting = () => {
      if (entry.state === "queued") this._cancelQueued(entry, String(controller.signal.reason || "已取消"));
    };
    if (controller.signal.aborted) cancelWaiting();
    else if (!queued) this._launch(entry);
    else {
      this.queue.push(entry);
      controller.signal.addEventListener("abort", cancelWaiting, { once: true });
      entry.unlink = () => {
        controller.signal.removeEventListener("abort", cancelWaiting);
        unlink();
      };
    }

    return { taskId: id, promise, task: this.getTask(id), status: entry.state };
  }

  /**
   * Create a task and start it.
   *
   * @param {Object} input  `createTask()` input.
   * @param {Object} [opts]
   * @param {boolean} [opts.wait]              Default true: wait for completion (or promotion).
   * @param {number} [opts.promoteAfterMs]
   * @param {AbortSignal} [opts.signal]
   * @param {(event: any) => void} [opts.onEvent]
   * @returns {Promise<import("../contracts.js").TaskRunResult>}
   */
  async run(input, { wait = true, promoteAfterMs, signal, onEvent } = {}) {
    const task = this.createTask(input);
    const handle = this.start(task.id, { signal, onEvent });
    if (wait === false) {
      return { task: this.getTask(task.id) ?? task, status: "running" };
    }
    return this._waitFor(task.id, handle.promise, { promoteAfterMs });
  }

  /**
   * Resume a finished task on its own session.
   *
   * @param {string} taskId
   * @param {Object} [opts]
   * @param {string} [opts.prompt]  User text; defaults to `RESUME_INPUT`.
   * @param {boolean} [opts.wait]   Default false.
   * @param {number} [opts.promoteAfterMs]
   * @param {(event: any) => void} [opts.onEvent]
   * @returns {Promise<{ ok: boolean, reason?: string, message?: string } & Record<string, any>>}
   */
  async resume(taskId, { prompt, wait = false, promoteAfterMs, onEvent } = {}) {
    const id = String(taskId ?? "");
    const record = this.getTask(id);
    if (!record) return { ok: false, reason: "not_found" };
    if (this.live.has(id)) {
      return { ok: false, reason: "running", message: "任务仍在运行，不能 resume；可先 stop 或 send。" };
    }
    if (!TERMINAL_STATUSES.includes(record.status)) return { ok: false, reason: "invalid_status" };

    const input = typeof prompt === "string" && prompt.trim() ? prompt : RESUME_INPUT;
    const handle = this.start(id, { input, onEvent });
    if (wait === false) {
      return { ok: true, task: this.getTask(id), status: "running" };
    }
    const result = await this._waitFor(id, handle.promise, { promoteAfterMs });
    return { ok: true, ...result };
  }

  /* ------------------------------------------------------------- control */

  /**
   * Read a task's current output state.
   *
   * @param {string} taskId
   * @param {{ block?: boolean, timeoutMs?: number }} [opts]
   * @returns {Promise<{ task: any, status: string, running?: boolean, timedOut?: boolean }>}
   */
  async taskOutput(taskId, { block = true, timeoutMs = KERNEL_TASK_DEFAULTS.outputTimeoutMs } = {}) {
    const id = String(taskId ?? "");
    const record = this.getTask(id);
    if (!record) return { task: null, status: "not_found" };
    if (!ACTIVE_STATUSES.includes(record.status)) return { task: record, status: record.status };

    const entry = this.live.get(id);
    if (!block) return { task: record, status: record.status, running: Boolean(entry) };
    if (!entry) return { task: record, status: record.status, running: false };

    const settled = entry.promise.then(
      () => true,
      () => true,
    );
    const timedOut = await this._raceTimeout(settled, timeoutMs);
    const after = this.getTask(id) ?? record;
    if (timedOut) return { task: after, status: "running", running: true, timedOut: true };
    return { task: after, status: after.status };
  }

  /**
   * Fold a steering message into a running task's next model request.
   * @param {string} taskId
   * @param {string} text
   * @returns {boolean} false when the task is not running (or the text is empty)
   */
  send(taskId, text) {
    const id = String(taskId ?? "");
    const value = String(text ?? "");
    if (!value.trim()) return false;
    const entry = this.live.get(id);
    if (!entry || entry.state !== "running") return false;
    const turnRunner = this.taskRunner.activeRun?.(id)?.turnRunner;
    if (!turnRunner || typeof turnRunner.steer !== "function") return false;
    return turnRunner.steer(value) === true;
  }

  /**
   * Abort a live task (running or queued).
   * @param {string} taskId
   * @returns {boolean} false when the task is not live
   */
  stop(taskId) {
    const id = String(taskId ?? "");
    const entry = this.live.get(id);
    if (!entry) return false;
    if (entry.state === "queued") {
      this._cancelQueued(entry, "已手动停止");
      return true;
    }
    try {
      entry.controller.abort("已手动停止");
    } catch {
      /* ignore */
    }
    return true;
  }

  /** True while the manager holds a live run for this task (queued or running). */
  isRunning(taskId) {
    return this.live.has(String(taskId ?? ""));
  }

  /** True while the task has a concurrency slot and is executing. */
  isExecuting(taskId) {
    return this.live.get(String(taskId ?? ""))?.state === "running";
  }

  /** Abort every live run and every queued task; the manager becomes idle. */
  dispose() {
    for (const entry of [...this.queue]) this._cancelQueued(entry, "任务管理器已释放");
    this.queue.length = 0;
    for (const entry of [...this.live.values()]) {
      try {
        entry.controller.abort("任务管理器已释放");
      } catch {
        /* ignore */
      }
    }
  }

  /* ------------------------------------------------------------ passthrough */

  /** @param {string} id */
  getTask(id) {
    const task = this.store.getTask(id);
    return this.threadId === null || task?.threadId === this.threadId ? task : null;
  }

  /** @param {{ threadId?: string, parentTaskId?: string|null, status?: string|string[] }} [filter] */
  list(filter = {}) {
    return this.store.listTasks(this.threadId === null ? filter : { ...filter, threadId: this.threadId });
  }

  /* ----------------------------------------------------------- internals */

  /** @param {string} kind @param {Record<string, any>} payload */
  _emitLifecycle(kind, payload) {
    if (!this.onLifecycle) return;
    try {
      this.onLifecycle(kind, payload);
    } catch {
      /* a throwing listener must never break scheduling */
    }
  }

  /** Capacity belongs to this scheduler, even when sessions share kernel.db. */
  _activeCount() {
    for (const id of this.reserved) {
      if (!ACTIVE_STATUSES.includes(this.getTask(id)?.status)) this.reserved.delete(id);
    }
    return this.live.size + this.reserved.size;
  }

  /** Live tasks that currently hold a concurrency slot. */
  _runningCount() {
    let count = 0;
    for (const entry of this.live.values()) if (entry.state === "running") count += 1;
    return count;
  }

  /** Run one entry and settle its deferred promise. */
  async _launch(entry) {
    entry.state = "running";
    entry.startedAt = this.now();
    let outcome;
    try {
      this.store.updateTask(entry.taskId, { status: TASK_STATUS.RUNNING, error: null });
      this._emitLifecycle("task_started", { taskId: entry.taskId, lane: entry.lane });
      outcome = await this.taskRunner.runTask(entry.taskId, {
        input: entry.input,
        signal: entry.controller.signal,
        onEvent: entry.onEvent,
      });
    } catch (err) {
      const message = err?.message ? String(err.message) : String(err);
      const task = this._terminalRecord(entry, TASK_STATUS.FAILED, message);
      outcome = {
        task,
        result: { ...cancelledTurnResult(task.error), aborted: false },
        profile: resolveTaskProfile(entry.lane, this.profiles),
      };
    }

    if (this.live.get(entry.taskId) === entry) this.live.delete(entry.taskId);
    entry.unlink();
    this.promoted.delete(entry.taskId);
    const task = outcome?.task;
    this._emitLifecycle("task_finished", {
      taskId: entry.taskId,
      status: task?.status ?? TASK_STATUS.FAILED,
      error: task?.error ?? null,
    });
    entry.resolve(outcome);
    this._drain();
    return outcome;
  }

  /** Give free slots to queued tasks, oldest first. */
  _drain() {
    while (this.queue.length && this._runningCount() < this.maxConcurrency) {
      const next = this.queue.shift();
      if (!next || next.state !== "queued") continue;
      this._launch(next);
    }
  }

  // Always settle the in-memory handle, even if a ledger write failed.
  _terminalRecord(entry, status, error) {
    const patch = { status, error, result: null };
    try {
      const saved = this.store.updateTask(entry.taskId, patch);
      if (saved) return saved;
    } catch {
      // Report the missing write on the returned record.
    }
    return { ...entry.task, ...patch, error: error + "（任务状态未能写入）" };
  }

  /** Cancel a queued (never-started) task and settle its promise. */
  _cancelQueued(entry, reason) {
    entry.state = "cancelled";
    const index = this.queue.indexOf(entry);
    if (index >= 0) this.queue.splice(index, 1);
    if (this.live.get(entry.taskId) === entry) this.live.delete(entry.taskId);
    entry.unlink();
    this.promoted.delete(entry.taskId);
    const task = this._terminalRecord(entry, TASK_STATUS.CANCELLED, reason);
    this._emitLifecycle("task_finished", { taskId: entry.taskId, status: TASK_STATUS.CANCELLED, error: reason });
    entry.resolve({
      task,
      result: cancelledTurnResult(reason),
      profile: resolveTaskProfile(task?.lane ?? entry.lane, this.profiles),
    });
  }

  /**
   * Race a promise against a timeout. `Infinity`/NaN waits forever.
   * @returns {Promise<boolean>} true when the timeout won
   */
  async _raceTimeout(promise, timeoutMs) {
    const limit = Number.isFinite(timeoutMs) && timeoutMs >= 0 ? timeoutMs : null;
    if (limit === null) {
      await promise;
      return false;
    }
    let timer;
    const timeout = new Promise((resolve) => {
      timer = setTimeout(() => resolve("timeout"), limit);
    });
    try {
      const winner = await Promise.race([promise.then(() => "done"), timeout]);
      return winner === "timeout";
    } finally {
      clearTimeout(timer);
    }
  }

  /**
   * Wait for a run: either it finishes, or after `promoteAfterMs` it is promoted
   * to the background (the task keeps running — nothing is cancelled).
   * @returns {Promise<import("../contracts.js").TaskRunResult>}
   */
  async _waitFor(taskId, promise, { promoteAfterMs } = {}) {
    const limit = promoteAfterMs === undefined || promoteAfterMs === null ? this.promoteAfterMs : promoteAfterMs;
    const settled = promise.then(
      (value) => ({ done: true, value }),
      (error) => ({ done: true, error }),
    );
    const timedOut = await this._raceTimeout(settled, limit);
    if (timedOut) {
      this.promoted.add(taskId);
      this._emitLifecycle("task_promoted", { taskId });
      return { task: this.getTask(taskId), status: "running", promoted: true };
    }
    const outcome = await settled;
    const task = outcome?.value?.task ?? this.getTask(taskId);
    if (outcome?.error) {
      const message = outcome.error?.message ? String(outcome.error.message) : String(outcome.error);
      return { task, status: TASK_STATUS.FAILED, error: message };
    }
    const status = task?.status && statusIsReportable(task.status) ? task.status : TASK_STATUS.RUNNING;
    return {
      task,
      status,
      ...(task?.result ? { result: task.result } : {}),
      ...(task?.error ? { error: task.error } : {}),
    };
  }
}

/** TaskRunResult.status is limited to running|completed|failed|cancelled. */
function statusIsReportable(status) {
  return status === TASK_STATUS.RUNNING
    || status === TASK_STATUS.COMPLETED
    || status === TASK_STATUS.FAILED
    || status === TASK_STATUS.CANCELLED;
}

export default TaskManager;
