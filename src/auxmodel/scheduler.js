/**
 * AgentFusion aux services — background task scheduler
 * (docs/product-update/03-aux-model.md §04 调度).
 *
 * Policy owned here:
 *  - **Priority**: `title` (HIGH) > `session_summary` (NORMAL) > `reflection`
 *    (LOW); FIFO within one priority.
 *  - **Concurrency starts at 1**: one background call at a time by default.
 *  - **Main conversation first**: while the main conversation is busy (global
 *    flag or the task's own session), low-priority work is held. With the
 *    default policy `pause_below_title` the HIGH title tasks still run — the
 *    title is generated right after the first message is saved, while the main
 *    reply is still streaming ("与主模型回复独立"). `pause_all` holds everything.
 *    Running tasks are never preempted; only *starting* new work is paused.
 *  - **Delays & cancellation**: a task may wait `delayMs` before becoming
 *    ready (the recap's 10-minute idle window). Waiting and ready tasks can be
 *    cancelled before they start; a running task is aborted through its
 *    AbortSignal only when the caller asks for it (session deleted / feature
 *    turned off), because "新消息到达后取消尚未开始的任务" must NOT kill a
 *    call that is already in flight.
 *
 * No timers are kept alive on the event loop (every delay timer is unref'd) and
 * no state is persisted — the owning service re-arms after a restart.
 */
import { AUX_PURPOSES } from "../kernel/model/gateway.js";

/** Priority ranks — lower value runs first. */
export const AUX_PRIORITY = Object.freeze({ HIGH: 0, NORMAL: 1, LOW: 2 });

/** Fixed priority of each aux purpose (标题 > 总结 > 复盘). */
export const PURPOSE_PRIORITY = Object.freeze({
  [AUX_PURPOSES.TITLE]: AUX_PRIORITY.HIGH,
  [AUX_PURPOSES.SESSION_SUMMARY]: AUX_PRIORITY.NORMAL,
  [AUX_PURPOSES.REFLECTION]: AUX_PRIORITY.LOW,
});

/**
 * Priority rank of a purpose (normalised); unknown purposes schedule as NORMAL.
 * @param {string} purpose
 * @returns {number}
 */
export function priorityForPurpose(purpose) {
  const key = typeof purpose === "string" ? purpose.trim().toLowerCase().replace(/[\s.-]+/g, "_") : "";
  return PURPOSE_PRIORITY[key] ?? AUX_PRIORITY.NORMAL;
}

/** Pause policies while the main conversation is busy. */
export const MAIN_BUSY_POLICIES = Object.freeze({
  /** Hold everything below HIGH (title keeps running). Default. */
  PAUSE_BELOW_TITLE: "pause_below_title",
  /** Hold every background task. */
  PAUSE_ALL: "pause_all",
});

/** @returns {boolean} true when `err` is an abort from `signal` */
function isAbort(err, signal) {
  return signal?.aborted === true || err?.name === "AbortError";
}

export class AuxScheduler {
  /**
   * @param {Object} [options]
   * @param {number} [options.concurrency]        Max simultaneously RUNNING tasks (default 1, per the doc's trial value).
   * @param {"pause_below_title"|"pause_all"} [options.mainBusyPolicy]
   * @param {(task: any, outcome: any) => void} [options.onSettled]  Settle sink, set later via `onSettled()`.
   */
  constructor({ concurrency = 1, mainBusyPolicy = MAIN_BUSY_POLICIES.PAUSE_BELOW_TITLE } = {}) {
    const n = Math.floor(Number(concurrency));
    this.concurrency = Number.isFinite(n) && n >= 1 ? n : 1;
    this.mainBusyPolicy = Object.values(MAIN_BUSY_POLICIES).includes(mainBusyPolicy)
      ? mainBusyPolicy
      : MAIN_BUSY_POLICIES.PAUSE_BELOW_TITLE;
    /** @type {Array<any>} ready tasks, kept sorted (priority, then enqueue seq) */
    this._ready = [];
    /** @type {Map<string, any>} taskId → waiting (delayed) task */
    this._waiting = new Map();
    /** @type {Set<any>} running tasks */
    this._running = new Set();
    /** @type {Map<string|null, true>} busy flags: null key = global */
    this._mainBusy = new Map();
    /** @type {((task: any, outcome: any) => void)|null} */
    this._onSettled = null;
    this._seq = 0;
    /** @type {Set<() => void>} drain resolvers */
    this._drainWaiters = new Set();
  }

  /**
   * Mark the main conversation busy. `setMainBusy(true)` sets the GLOBAL flag;
   * `setMainBusy(sessionId, true)` marks one session's main turn as busy.
   * @param {boolean|string} busyOrSessionId
   * @param {boolean} [busy]
   */
  setMainBusy(busyOrSessionId, busy) {
    if (typeof busyOrSessionId === "string") {
      if (busy) this._mainBusy.set(busyOrSessionId, true);
      else this._mainBusy.delete(busyOrSessionId);
    } else {
      if (busyOrSessionId) this._mainBusy.set(null, true);
      else this._mainBusy.delete(null);
    }
    this._pump();
  }

  /** True when the main conversation (globally, or in `sessionId`) is busy. */
  isMainBusy(sessionId = null) {
    return this._mainBusy.has(null) || (sessionId != null && this._mainBusy.has(String(sessionId)));
  }

  /**
   * Whether a READY task may start now (pause policy applied). Running tasks
   * are never preempted — only starts are gated.
   * @param {any} task
   * @returns {boolean}
   */
  _heldByMainBusy(task) {
    if (!this.isMainBusy(task.sessionId ?? null)) return false;
    if (this.mainBusyPolicy === MAIN_BUSY_POLICIES.PAUSE_ALL) return true;
    // pause_below_title: everything below HIGH waits; titles keep flowing.
    return task.priority > AUX_PRIORITY.HIGH;
  }

  /**
   * Enqueue a background task.
   * @param {Object} input
   * @param {string} input.taskId                  Stable id (`title:<sid>`, `recap:<sid>` …); a task replaces a waiting/ready task with the same id when `replace` is set (running tasks are left alone).
   * @param {string} [input.sessionId]             Owning session (per-session busy gating).
   * @param {string} [input.purpose]               Aux purpose → default priority.
   * @param {number} [input.priority]              Explicit rank (wins over the purpose default).
   * @param {number} [input.delayMs]               Wait this long before becoming ready (recap idle window).
   * @param {boolean} [input.replace]              Cancel a waiting/ready task with the same id first (re-arm).
   * @param {(ctx: {signal: AbortSignal}) => Promise<any>|any} input.run
   * @returns {{taskId: string, cancel: (options?: {abortRunning?: boolean}) => boolean, started: () => boolean}}
   */
  enqueue({ taskId, sessionId = null, purpose = "", priority, delayMs = 0, replace = false, run }) {
    const id = String(taskId ?? "").trim();
    if (!id) throw new TypeError("AuxScheduler.enqueue 需要 taskId");
    if (typeof run !== "function") throw new TypeError("AuxScheduler.enqueue 需要 run 函数");
    if (replace) this.cancel(id, { abortRunning: false });
    const task = {
      taskId: id,
      sessionId: sessionId == null ? null : String(sessionId),
      purpose: String(purpose ?? ""),
      priority: Number.isFinite(Number(priority)) ? Number(priority) : priorityForPurpose(purpose),
      seq: ++this._seq,
      state: "waiting",
      controller: new AbortController(),
      run,
    };
    const delay = Math.max(0, Number(delayMs) || 0);
    if (delay > 0) {
      task.timer = setTimeout(() => {
        task.timer = null;
        if (task.state !== "waiting") return;
        task.state = "ready";
        this._waiting.delete(id);
        this._ready.push(task);
        this._sortReady();
        this._pump();
      }, delay);
      // A pending delay must never keep the process (or a test run) alive.
      task.timer.unref?.();
      this._waiting.set(id, task);
    } else {
      task.state = "ready";
      this._ready.push(task);
      this._sortReady();
      this._pump();
    }
    return {
      taskId: id,
      cancel: (options) => this.cancel(id, options),
      started: () => task.state === "running" || task.state === "settled",
    };
  }

  /** Keep the ready list ordered by (priority, enqueue seq). */
  _sortReady() {
    this._ready.sort((a, b) => (a.priority - b.priority) || (a.seq - b.seq));
  }

  /**
   * Cancel a task. Waiting/ready tasks are dropped and never run. A RUNNING
   * task is aborted through its signal only when `abortRunning` is true (the
   * recap's "cancel not-yet-started" rule passes false); the run's own
   * completion settles it.
   * @param {string} taskId
   * @param {{abortRunning?: boolean}} [options]
   * @returns {boolean} true when something was cancelled or aborted
   */
  cancel(taskId, { abortRunning = true } = {}) {
    const id = String(taskId ?? "");
    const waiting = this._waiting.get(id);
    if (waiting) {
      if (waiting.timer) clearTimeout(waiting.timer);
      this._waiting.delete(id);
      this._settle(waiting, { status: "cancelled" });
      this._pump();
      return true;
    }
    const index = this._ready.findIndex((task) => task.taskId === id);
    if (index >= 0) {
      const [task] = this._ready.splice(index, 1);
      this._settle(task, { status: "cancelled" });
      this._pump();
      return true;
    }
    const running = [...this._running].find((task) => task.taskId === id);
    if (running) {
      if (!abortRunning) return false;
      running.controller.abort();
      return true;
    }
    return false;
  }

  /**
   * Cancel every task of one session (feature turned off / session deleted).
   * @param {string} sessionId
   * @param {{abortRunning?: boolean}} [options]
   * @returns {number} number of affected tasks
   */
  cancelSession(sessionId, { abortRunning = true } = {}) {
    const id = String(sessionId ?? "");
    let count = 0;
    for (const task of [...this._waiting.values()]) {
      if (task.sessionId === id) {
        this.cancel(task.taskId, { abortRunning: false });
        count += 1;
      }
    }
    for (const task of [...this._ready]) {
      if (task.sessionId === id) {
        this.cancel(task.taskId, { abortRunning: false });
        count += 1;
      }
    }
    if (abortRunning) {
      for (const task of [...this._running]) {
        if (task.sessionId === id) {
          task.controller.abort();
          count += 1;
        }
      }
    }
    return count;
  }

  /**
   * Cancel every waiting/ready (and optionally running) task matching `purpose`
   * (e.g. aux model disabled, switched, or provider changed).
   * @param {string} purpose
   * @param {{abortRunning?: boolean}} [options]
   * @returns {number}
   */
  cancelByPurpose(purpose, { abortRunning = true } = {}) {
    const target = String(purpose ?? "");
    let count = 0;
    for (const task of [...this._waiting.values()]) {
      if (task.purpose === target) {
        this.cancel(task.taskId, { abortRunning: false });
        count += 1;
      }
    }
    for (const task of [...this._ready]) {
      if (task.purpose === target) {
        this.cancel(task.taskId, { abortRunning: false });
        count += 1;
      }
    }
    if (abortRunning) {
      for (const task of [...this._running]) {
        if (task.purpose === target) {
          task.controller.abort();
          count += 1;
        }
      }
    }
    return count;
  }

  /**
   * Register the settle sink: `(task, { status, result?, error? })` with status
   * "completed" | "failed" | "cancelled" | "aborted". Sink errors are swallowed.
   * @param {(task: any, outcome: any) => void} callback
   */
  onSettled(callback) {
    this._onSettled = typeof callback === "function" ? callback : null;
  }

  /** Move ready tasks into running while slots and the pause policy allow. */
  _pump() {
    while (this._running.size < this.concurrency && this._ready.length > 0) {
      const index = this._ready.findIndex((task) => !this._heldByMainBusy(task));
      if (index < 0) break;
      const [task] = this._ready.splice(index, 1);
      task.state = "running";
      this._running.add(task);
      this._start(task);
    }
    this._checkDrain();
  }

  /** Run one task; settle with completed/failed/aborted. */
  _start(task) {
    Promise.resolve()
      .then(() => task.run({ signal: task.controller.signal }))
      .then((result) => {
        if (task.controller.signal.aborted) this._settle(task, { status: "aborted", result });
        else this._settle(task, { status: "completed", result });
      })
      .catch((err) => {
        if (isAbort(err, task.controller.signal)) this._settle(task, { status: "aborted", error: err });
        else this._settle(task, { status: "failed", error: err });
      });
  }

  /** Finalise a task, notify the sink, pump again. */
  _settle(task, outcome) {
    if (task.state === "settled") return;
    task.state = "settled";
    if (task.timer) {
      clearTimeout(task.timer);
      task.timer = null;
    }
    this._waiting.delete(task.taskId);
    const readyIndex = this._ready.indexOf(task);
    if (readyIndex >= 0) this._ready.splice(readyIndex, 1);
    this._running.delete(task);
    if (this._onSettled) {
      try {
        this._onSettled(task, outcome);
      } catch {
        /* settle sinks are best-effort */
      }
    }
    this._pump();
  }

  /** Number of not-yet-started tasks (waiting + ready). */
  pending() {
    return this._waiting.size + this._ready.length;
  }

  /** Snapshots of the running tasks. */
  running() {
    return [...this._running].map((task) => ({ taskId: task.taskId, sessionId: task.sessionId, purpose: task.purpose, priority: task.priority }));
  }

  /**
   * Resolve when nothing is waiting, ready or running. Test/helper helper —
   * the app never needs to await the queue.
   * @returns {Promise<void>}
   */
  async drain() {
    if (this.pending() === 0 && this._running.size === 0) return;
    await new Promise((resolve) => {
      this._drainWaiters.add(resolve);
    });
  }

  /** Wake drain waiters when the queue went idle. */
  _checkDrain() {
    if (this.pending() > 0 || this._running.size > 0) return;
    for (const resolve of this._drainWaiters) resolve();
    this._drainWaiters.clear();
  }

  /**
   * Drop every queued task and (optionally) abort running ones; resolves when
   * everything settled.
   * @param {{abortRunning?: boolean}} [options]
   */
  async stop({ abortRunning = true } = {}) {
    for (const id of [...this._waiting.keys()]) this.cancel(id, { abortRunning: false });
    for (const task of [...this._ready]) this.cancel(task.taskId, { abortRunning: false });
    if (abortRunning) for (const task of [...this._running]) task.controller.abort();
    await this.drain();
  }
}
