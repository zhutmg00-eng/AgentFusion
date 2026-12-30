/**
 * 千会话扩展性 — task 2: kernel-side cascade delete + one-time orphan purge.
 * Deleting a harness session must clean fusion.db's four tables AND kernel.db's
 * `kernel:<id>:<runnerKey>` sessions/entries AND the thread's event rows
 * (leaving exactly the `session.<id>.deleted` tombstone). The orphan purge
 * removes pre-cascade residue and is idempotent.
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";
import { DatabaseSync } from "node:sqlite";
import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { Store } from "../src/store.js";
import { EventBus } from "../src/events.js";
import { HarnessManager } from "../src/harness/manager.js";
import { kernelDbPath } from "../src/harness/kernel_backend.js";
import { SessionStore } from "../src/kernel/session/store.js";

const delay = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

function tempStore(name) {
  return new Store(path.join(TEST_DATA_ROOT, "data", `${name}.db`));
}

test("manager.delete cascades to kernel.db rows and the thread's events; idempotent", { timeout: 30_000 }, async (t) => {
  const store = tempStore("kernel-cascade");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine: null });
  const kernel = new SessionStore({ dbPath: kernelDbPath() });
  const kdb = new DatabaseSync(kernelDbPath());
  t.after(() => {
    manager.dispose();
    events.stopRetentionSweep();
    kernel.close();
    kdb.close();
    store.close();
  });

  // Fusion side: session + message + file + subrun rows.
  const session = manager.create({ session_id: "casc-1", title: "级联删除", preset: "collaborate" });
  store.appendHarnessMessage("casc-1", { speaker: "user", content: "跑几条消息", kind: "user" });
  store.appendHarnessMessage("casc-1", { speaker: "assistant", content: "好的", kind: "assistant" });
  store.upsertHarnessFile("casc-1", { file_id: "casc00001", path: "out/a.md", description: "产物", tags: [] });
  store.upsertHarnessSubrun("casc-1", { run_id: "sr_casc01", agent: "worker", task: "子任务", status: "done" });

  // Kernel side: two runnerKeys for the session + unrelated rows that must stay.
  for (const [id, cwd] of [["kernel:casc-1:main", "D:/x"], ["kernel:casc-1:sub", "D:/x"]]) {
    kernel.createSession({ id, cwd, modelId: "m1" });
    kernel.appendEntry(id, "user_message", { role: "user", content: "hi" });
    kernel.appendEntry(id, "assistant_message", { role: "assistant", content: [{ type: "text", text: "yo" }] });
    kernel.appendEntry(id, "compaction", { reason: "test" });
  }
  kernel.createSession({ id: "kernel:casc-other:main", cwd: "D:/x" });
  kernel.appendEntry("kernel:casc-other:main", "user_message", { role: "user", content: "keep" });
  kernel.createSession({ id: "task:keep-me", cwd: "D:/x" });
  kernel.appendEntry("task:keep-me", "user_message", { role: "user", content: "task session" });

  // Events for the doomed thread + one event for a live thread.
  for (let i = 0; i < 3; i += 1) {
    await events.publish({ topic: `session.casc-1.message`, sender: "harness", payload: { i }, thread_id: "session:casc-1" });
  }
  await events.publish({ topic: "session.casc-other.message", sender: "harness", payload: {}, thread_id: "session:casc-other" });

  const rows = (sql, ...params) => kdb.prepare(sql).all(...params);
  assert.equal(rows("SELECT session_id FROM kernel_sessions WHERE session_id LIKE 'kernel:casc-1:%'").length, 2);
  assert.equal(rows("SELECT entry_id FROM kernel_entries WHERE session_id LIKE 'kernel:casc-1:%'").length, 6);

  const result = manager.delete("casc-1");
  assert.deepEqual(result, { ok: true, session_id: "casc-1" });

  // kernel.db: no residue for the prefix, unrelated rows untouched.
  assert.equal(rows("SELECT session_id FROM kernel_sessions WHERE session_id LIKE 'kernel:casc-1:%'").length, 0);
  assert.equal(rows("SELECT entry_id FROM kernel_entries WHERE session_id LIKE 'kernel:casc-1:%'").length, 0);
  assert.equal(rows("SELECT session_id FROM kernel_sessions WHERE session_id = 'kernel:casc-other:main'").length, 1);
  assert.equal(rows("SELECT session_id FROM kernel_sessions WHERE session_id = 'task:keep-me'").length, 1);
  assert.equal(rows("SELECT entry_id FROM kernel_entries WHERE session_id = 'task:keep-me'").length, 1);

  // fusion.db: the four harness tables are empty for the session.
  assert.equal(store.getHarnessSession("casc-1"), null);
  assert.deepEqual(store.listHarnessMessages("casc-1"), []);
  assert.deepEqual(store.listHarnessFiles("casc-1"), []);
  assert.deepEqual(store.listHarnessSubruns("casc-1"), []);

  // events: only the tombstone survives for the dead thread; other threads intact.
  const deadThread = store.listEvents({ thread_id: "session:casc-1" });
  assert.equal(deadThread.length, 1);
  assert.ok(deadThread[0].topic.endsWith(".deleted"));
  assert.ok(store.listEvents({ thread_id: "session:casc-other" }).length >= 1);

  // Idempotent: a second delete is a clean no-op. (kernel.db is shared across
  // this file's tests, so count only the rows this test created.)
  assert.deepEqual(manager.delete("casc-1"), { ok: true, session_id: "casc-1" });
  assert.equal(rows("SELECT session_id FROM kernel_sessions WHERE session_id LIKE 'kernel:casc-1:%'").length, 0);
  assert.equal(rows("SELECT session_id FROM kernel_sessions WHERE session_id = 'kernel:casc-other:main'").length, 1);
  assert.equal(rows("SELECT session_id FROM kernel_sessions WHERE session_id = 'task:keep-me'").length, 1);
});

test("purgeOrphanKernelData removes kernel rows / event threads of vanished sessions, keeps the rest; idempotent", { timeout: 30_000 }, async (t) => {
  const store = tempStore("kernel-orphans");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine: null });
  const kernel = new SessionStore({ dbPath: kernelDbPath() });
  const kdb = new DatabaseSync(kernelDbPath());
  t.after(() => {
    manager.dispose();
    events.stopRetentionSweep();
    kernel.close();
    kdb.close();
    store.close();
  });

  manager.create({ session_id: "alive-1", preset: "collaborate" });
  // Orphans (no fusion session): main + another runner key.
  kernel.createSession({ id: "kernel:ghost-1:main", cwd: "D:/x" });
  kernel.appendEntry("kernel:ghost-1:main", "user_message", { role: "user", content: "orphan" });
  kernel.createSession({ id: "kernel:ghost-1:lane", cwd: "D:/x" });
  kernel.appendEntry("kernel:ghost-1:lane", "user_message", { role: "user", content: "orphan" });
  // Live session's kernel row + a task-side session: must both survive.
  kernel.createSession({ id: "kernel:alive-1:main", cwd: "D:/x" });
  kernel.appendEntry("kernel:alive-1:main", "user_message", { role: "user", content: "alive" });
  kernel.createSession({ id: "task:orphan-test-keep", cwd: "D:/x" });
  // Event threads: one dead, one alive.
  await events.publish({ topic: "session.ghost-1.message", sender: "harness", payload: { a: 1 }, thread_id: "session:ghost-1" });
  await events.publish({ topic: "session.ghost-1.message", sender: "harness", payload: { a: 2 }, thread_id: "session:ghost-1" });
  await events.publish({ topic: "session.alive-1.message", sender: "harness", payload: {}, thread_id: "session:alive-1" });

  const report = manager.purgeOrphanKernelData();
  // kernel.db is shared across this file's tests, so earlier tests' leftovers
  // (sessions absent from THIS store) may be purged too — assert at least the
  // two fixtures here, plus exact presence/absence below.
  assert.ok(report.kernel_sessions >= 2, `expected ≥2 purged kernel sessions, got ${report.kernel_sessions}`);
  assert.ok(report.kernel_entries >= 2);
  assert.equal(report.events, 2, "both ghost thread events go in one call");

  const rows = (sql, ...params) => kdb.prepare(sql).all(...params);
  assert.equal(rows("SELECT session_id FROM kernel_sessions WHERE session_id LIKE 'kernel:ghost-1:%'").length, 0);
  assert.equal(rows("SELECT entry_id FROM kernel_entries WHERE session_id LIKE 'kernel:ghost-1:%'").length, 0);
  assert.equal(rows("SELECT session_id FROM kernel_sessions WHERE session_id = 'kernel:alive-1:main'").length, 1);
  assert.equal(rows("SELECT session_id FROM kernel_sessions WHERE session_id = 'task:orphan-test-keep'").length, 1,
    "task:<id> kernel sessions belong to the task runtime and are never purged here");
  assert.deepEqual(store.listEvents({ thread_id: "session:ghost-1" }), []);
  // alive-1 的线程事件完整保留：显式发布的 1 条 + manager.create() 发布的 session.alive-1.created
  assert.equal(store.listEvents({ thread_id: "session:alive-1" }).length, 2);

  // Idempotent.
  const again = manager.purgeOrphanKernelData();
  assert.equal(again.kernel_sessions, 0);
  assert.equal(again.events, 0);
});

test("restore() schedules the deferred one-time purge (short delay wiring)", { timeout: 30_000 }, async (t) => {
  const store = tempStore("kernel-purge-boot");
  // kernel.db already exists (previous tests), so the purge path is live.
  const kernel = new SessionStore({ dbPath: kernelDbPath() });
  const kdb = new DatabaseSync(kernelDbPath());
  const events = new EventBus(store);
  t.after(() => {
    events.stopRetentionSweep();
    kernel.close();
    kdb.close();
    store.close();
  });

  // A session that will be restored (kept) and an orphan left by an older delete.
  store.upsertHarnessSession({ session_id: "purge-boot-1", title: "启动清理", preset: "collaborate" });
  kernel.createSession({ id: "kernel:purge-boot-1:main", cwd: "D:/x" });
  kernel.createSession({ id: "kernel:purge-boot-dead:main", cwd: "D:/x" });
  kernel.appendEntry("kernel:purge-boot-dead:main", "user_message", { role: "user", content: "stale" });
  await events.publish({ topic: "session.purge-boot-dead.message", sender: "harness", payload: {}, thread_id: "session:purge-boot-dead" });

  const manager = new HarnessManager({ store, events, engine: null, orphanPurgeDelayMs: 40 });
  await manager.restore();
  assert.equal(manager.get("purge-boot-1").session_id, "purge-boot-1");
  await delay(300);

  const rows = (sql, ...params) => kdb.prepare(sql).all(...params);
  assert.equal(rows("SELECT session_id FROM kernel_sessions WHERE session_id = 'kernel:purge-boot-dead:main'").length, 0,
    "deferred startup purge removed the orphan");
  assert.equal(rows("SELECT session_id FROM kernel_sessions WHERE session_id = 'kernel:purge-boot-1:main'").length, 1,
    "restored session's kernel row is kept");
  assert.deepEqual(store.listEvents({ thread_id: "session:purge-boot-dead" }), []);
  manager.dispose();
});
