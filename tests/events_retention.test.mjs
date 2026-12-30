/**
 * 千会话扩展性 — task 3: events table lifecycle.
 * Union retention (newest N rows OR younger than D days), batched deletes,
 * kv watermark, idempotency, per-thread deletes, and the EventBus sweep wiring
 * (startup + hourly cadence, unref'd, stoppable).
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";
import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { Store, EVENT_RETENTION } from "../src/store.js";
import { EventBus } from "../src/events.js";

const DAY = 86400;
const now = () => Date.now() / 1000;

function tempStore(name) {
  return new Store(path.join(TEST_DATA_ROOT, "data", `${name}.db`));
}

test("pruneEvents keeps newest-rows ∪ recent-age, deletes older-than-both in batches, idempotent", { timeout: 30_000 }, async (t) => {
  const store = tempStore("events-retention");
  t.after(() => store.close());

  const oldTs = now() - 40 * DAY;
  // 60 old (seq 1-60) → deleted (outside both windows)
  for (let i = 0; i < 60; i += 1) store.appendEvent({ ts: oldTs, topic: "t.old", sender: "s", payload: { i }, thread_id: "session:old" });
  // 20 recent (seq 61-80) → KEPT by the age window even though seq is low
  for (let i = 0; i < 20; i += 1) store.appendEvent({ ts: now(), topic: "t.new", sender: "s", payload: { i }, thread_id: null });
  // 60 old (seq 81-140) → seq 81-90 deleted, 91-140 KEPT by the row window
  for (let i = 0; i < 60; i += 1) store.appendEvent({ ts: oldTs, topic: "t.old2", sender: "s", payload: { i }, thread_id: null });

  const report = store.pruneEvents({ rows: 50, days: 30, batchRows: 30 });
  assert.equal(report.before, 140);
  assert.equal(report.deleted, 70, "60 old low-seq + 10 old below the row anchor");
  assert.equal(report.after, 70);
  assert.ok(report.batches >= 3, `batched (batchRows=30), got ${report.batches} batches`);
  assert.ok(report.cutoff_seq >= 90 && report.cutoff_seq <= 91, "anchor = 50th newest seq (91), delete strictly below it");

  const kept = store.listEvents({ limit: 20000 }).map((evt) => evt.seq);
  assert.deepEqual(kept.slice(0, 20), Array.from({ length: 20 }, (_, i) => 61 + i), "recent low-seq rows survive (age window)");
  assert.deepEqual(kept.slice(20), Array.from({ length: 50 }, (_, i) => 91 + i), "old high-seq rows survive (row window)");
  assert.equal(kept.length, 70);

  // kv watermark + total.
  assert.equal(store.getKV("events_pruned_total", 0), 70);
  assert.equal(store.getKV("events_prune_last", {}).deleted, 70);

  // Idempotent: nothing left outside the windows.
  const again = store.pruneEvents({ rows: 50, days: 30, batchRows: 30 });
  assert.equal(again.deleted, 0);
  assert.equal(again.batches, 0);
  assert.equal(store.getKV("events_pruned_total", 0), 70);

  // Conservative defaults: a small table is never pruned by the default window.
  assert.ok(EVENT_RETENTION.rows >= 50_000 && EVENT_RETENTION.days >= 30, "defaults keep 50k rows / 30 days");
  const defaults = store.pruneEvents();
  assert.equal(defaults.deleted, 0);
  assert.equal(defaults.cutoff_seq, 0, "fewer rows than the default window → nothing to do");
});

test("deleteThreadEvents removes one thread in batches and leaves others intact", { timeout: 30_000 }, async (t) => {
  const store = tempStore("events-threads");
  t.after(() => store.close());
  for (let i = 0; i < 12; i += 1) store.appendEvent({ ts: now(), topic: "t.a", sender: "s", payload: { i }, thread_id: "session:dead" });
  for (let i = 0; i < 5; i += 1) store.appendEvent({ ts: now(), topic: "t.b", sender: "s", payload: { i }, thread_id: "session:live" });
  for (let i = 0; i < 3; i += 1) store.appendEvent({ ts: now(), topic: "t.c", sender: "s", payload: { i }, thread_id: null });

  const deleted = store.deleteThreadEvents("session:dead");
  assert.equal(deleted, 12);
  assert.deepEqual(store.listEvents({ thread_id: "session:dead" }), []);
  assert.equal(store.listEvents({ thread_id: "session:live" }).length, 5);
  assert.equal(store.listEvents({ limit: 100 }).filter((evt) => evt.thread_id === null).length, 3);
  assert.equal(store.deleteThreadEvents("session:dead"), 0, "idempotent");
});

test("EventBus schedules the sweep at startup + hourly and stopRetentionSweep halts it", { timeout: 30_000 }, async (t) => {
  const store = tempStore("events-sweep");
  t.after(() => store.close());
  let calls = 0;
  store.pruneEvents = () => { calls += 1; return { deleted: 0, batches: 0 }; };

  const bus = new EventBus(store, { retentionFirstRunMs: 30, retentionIntervalMs: 100 });
  t.after(() => bus.stopRetentionSweep());
  await new Promise((resolve) => setTimeout(resolve, 350));
  assert.ok(calls >= 2, `startup run + interval ticks, got ${calls}`);

  bus.stopRetentionSweep();
  const settled = calls;
  await new Promise((resolve) => setTimeout(resolve, 250));
  assert.equal(calls, settled, "no sweeps after stopRetentionSweep");

  // retention:false disables the cadence entirely.
  const quiet = new EventBus(store, { retention: false });
  t.after(() => quiet.stopRetentionSweep());
  await new Promise((resolve) => setTimeout(resolve, 150));
  assert.equal(calls, settled, "retention:false never sweeps");
});

test("a dead store stops the sweep instead of throwing every hour", { timeout: 30_000 }, async (t) => {
  const store = tempStore("events-sweep-dead");
  let calls = 0;
  store.pruneEvents = () => { calls += 1; throw new Error("database is closed"); };
  const bus = new EventBus(store, { retentionFirstRunMs: 20, retentionIntervalMs: 50 });
  t.after(() => bus.stopRetentionSweep());
  await new Promise((resolve) => setTimeout(resolve, 200));
  assert.equal(calls, 1, "first failure stops the cadence");
  assert.equal(bus._retentionTimer, null);
});
