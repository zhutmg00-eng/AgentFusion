/**
 * Event bus: persist every event (SQLite) and fan out to live subscribers (SSE).
 *
 * Event shape (contract with the web frontend):
 *   { seq, ts, topic, sender, payload, thread_id }
 *   ts is a float epoch-seconds value (frontend multiplies by 1000).
 */
import { createLogger } from "./log.js";

const log = createLogger("events");

/** First lifecycle sweep delay: after boot settles, before the hourly cadence. */
const RETENTION_FIRST_RUN_MS = 30_000;
/** Repeat cadence for the events lifecycle sweep (Store.pruneEvents). */
const RETENTION_INTERVAL_MS = 60 * 60 * 1000;

export class EventBus {
  /**
   * @param {object} store                       persistence store (owns the events table)
   * @param {{retentionFirstRunMs?: number, retentionIntervalMs?: number,
   *          retention?: boolean}} [options]    sweep wiring (tests shrink the timers;
   *                                            `retention: false` disables the sweep entirely)
   */
  constructor(store, options = {}) {
    this.store = store;
    this.listeners = new Set();
    this.lastSeq = typeof store?.lastEventSeq === "function" ? store.lastEventSeq() : 0;
    this.history = []; // small in-memory ring for fast replay
    this._retentionFirstTimer = null;
    this._retentionTimer = null;
    this._retentionSweeping = false;
    this._retentionStopped = false;
    if (options.retention !== false) this._startRetentionSweep(options);
  }

  /**
   * Schedule the conservative events lifecycle sweep: once shortly after start
   * and then hourly. Both timers are unref'd so they never hold the process
   * open, and the sweep itself is batched inside Store.pruneEvents so it can
   * never block a live turn behind one long transaction.
   */
  _startRetentionSweep({ retentionFirstRunMs = RETENTION_FIRST_RUN_MS, retentionIntervalMs = RETENTION_INTERVAL_MS } = {}) {
    if (!this.store || typeof this.store.pruneEvents !== "function") return;
    const run = () => this._runRetentionSweep();
    this._retentionFirstTimer = setTimeout(run, Math.max(0, Number(retentionFirstRunMs) || 0));
    this._retentionFirstTimer.unref?.();
    this._retentionTimer = setInterval(run, Math.max(1, Number(retentionIntervalMs) || RETENTION_INTERVAL_MS));
    this._retentionTimer.unref?.();
  }

  /** One sweep pass; re-entrant-safe, and stops the cadence on a dead store. */
  _runRetentionSweep() {
    if (this._retentionStopped || this._retentionSweeping) return;
    if (!this.store || typeof this.store.pruneEvents !== "function") {
      this.stopRetentionSweep();
      return;
    }
    this._retentionSweeping = true;
    try {
      const report = this.store.pruneEvents();
      if (report?.deleted > 0) {
        log.info(`events retention pruned ${report.deleted} row(s), ${report.after} remain`);
      }
    } catch (err) {
      // Store closed (tests / shutdown) or transient failure: stop sweeping
      // instead of logging the same error every hour.
      log.debug("events retention sweep failed:", err?.message || err);
      this.stopRetentionSweep();
    } finally {
      this._retentionSweeping = false;
    }
  }

  /** Stop the retention cadence (idempotent). */
  stopRetentionSweep() {
    this._retentionStopped = true;
    if (this._retentionFirstTimer) {
      clearTimeout(this._retentionFirstTimer);
      this._retentionFirstTimer = null;
    }
    if (this._retentionTimer) {
      clearInterval(this._retentionTimer);
      this._retentionTimer = null;
    }
  }

  subscribe(fn) {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  }

  /**
   * @param {{topic:string, sender?:string, payload?:object, thread_id?:string|null}} input
   * @returns {Promise<object>} the persisted event
   */
  async publish(input) {
    const topic = String(input.topic || "").trim();
    if (!topic) throw new Error("event topic is required");
    const evt = {
      seq: ++this.lastSeq,
      ts: Date.now() / 1000,
      topic,
      sender: input.sender || "system",
      payload: input.payload || {},
      thread_id: input.thread_id === undefined ? null : input.thread_id,
    };
    try {
      this.store.appendEvent(evt);
    } catch (err) {
      log.warn("failed to persist event", topic, err?.message || err);
    }
    this.history.push(evt);
    if (this.history.length > 2000) this.history.splice(0, this.history.length - 2000);
    for (const fn of Array.from(this.listeners)) {
      try {
        fn(evt);
      } catch (err) {
        log.warn("listener failed", topic, err?.message || err);
      }
    }
    return evt;
  }

  /** Publish many events in order (awaits each; keeps seq strictly increasing). */
  async publishAll(list) {
    const out = [];
    for (const item of list) out.push(await this.publish(item));
    return out;
  }

  /**
   * Fan out a high-frequency live event (token deltas, subagent activity)
   * without persisting it to SQLite. SSE clients receive it in real time; replay
   * and the events table stay bounded because final states are persisted separately.
   */
  publishEphemeral(input = {}) {
    const topic = String(input.topic || "").trim();
    if (!topic) return null;
    const evt = {
      seq: null,
      ts: Date.now() / 1000,
      topic,
      sender: input.sender || "system",
      payload: input.payload || {},
      thread_id: input.thread_id === undefined ? null : input.thread_id,
      ephemeral: true,
    };
    for (const fn of Array.from(this.listeners)) {
      try {
        fn(evt);
      } catch (err) {
        log.warn("listener failed", topic, err?.message || err);
      }
    }
    return evt;
  }

  list({ thread_id = undefined, after_seq = 0, limit = 2000 } = {}) {
    return this.store.listEvents({ thread_id, after_seq, limit });
  }

  recent(n = 100) {
    return this.history.slice(-n);
  }
}
