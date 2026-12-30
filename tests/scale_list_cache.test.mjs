/**
 * 千会话扩展性 — task 1: manager-level summary cache.
 * 200 sessions × 50 messages; asserts the cached summaries() payload is
 * deep-equal to the always-fresh computation, that a warm list refresh costs
 * ZERO SQL statements (vs. one file-list query per session before), and that
 * event-driven invalidation (title / state / real turn flow) rebuilds exactly
 * the touched session.
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";
import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { Store } from "../src/store.js";
import { EventBus } from "../src/events.js";
import { HarnessManager } from "../src/harness/manager.js";

const SESSIONS = 200;
const MESSAGES = 50;

function summaryOrder(a, b) {
  return String(b.last_message_at || b.updated_at || b.created_at || "")
    .localeCompare(String(a.last_message_at || a.updated_at || a.created_at || ""));
}

/** Wrap Store.prepare so every executed statement (.all/.get/.run) is counted. */
function countSql(store) {
  const original = store.prepare.bind(store);
  let calls = 0;
  store.prepare = (sql) => {
    const stmt = original(sql);
    const counted = (fn) => (...args) => {
      calls += 1;
      return fn(...args);
    };
    return { all: counted(stmt.all.bind(stmt)), get: counted(stmt.get.bind(stmt)), run: counted(stmt.run.bind(stmt)) };
  };
  return {
    get count() { return calls; },
    reset() { calls = 0; },
    restore() { store.prepare = original; },
  };
}

function fakeRunnerFactory() {
  return {
    engine: null,
    run: async () => ({
      text: "答复内容",
      segments: ["答复内容"],
      usage: { input: 10, output: 5, cacheRead: 2, cacheWrite: 0 },
      ms: 12,
      model: "deepseek-flash",
      toolsUsed: [],
      toolCalls: [],
    }),
    dispose() {},
  };
}

test("summaries() cache: identical payload, 0 SQL on warm refresh, dirty-only rebuilds", { timeout: 60_000 }, async (t) => {
  const store = new Store(path.join(TEST_DATA_ROOT, "data", "scale-list-cache.db"));
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine: null, runnerFactory: fakeRunnerFactory });
  t.after(() => { manager.dispose(); events.stopRetentionSweep(); store.close(); });

  // 200 sessions × 50 messages (bulk path mirrors say(): DB append + in-memory push).
  for (let i = 0; i < SESSIONS; i += 1) {
    const session = manager.create({ session_id: `scale-${i}`, title: `会话 ${i}`, preset: "collaborate" });
    for (let m = 0; m < MESSAGES; m += 1) {
      const message = store.appendHarnessMessage(session.session_id, {
        speaker: m % 2 ? "assistant" : "user",
        content: m % 2 ? `答复 ${i}-${m}` : `提问 ${i}-${m}`,
        kind: m % 2 ? "assistant" : "user",
        meta: m % 2 ? { usage: { input: 3, output: 2 }, ms: 5 } : null,
      });
      session.messages.push(message);
      session.last_message_at = message.ts;
      session.updated_at = message.ts;
    }
  }
  assert.equal(manager.list().length, SESSIONS);

  const counter = countSql(store);
  // ---- BEFORE (the uncached per-session computation) ----
  const freshStart = Date.now();
  const fresh = manager.list().map((session) => session.summary()).sort(summaryOrder);
  const freshMs = Date.now() - freshStart;
  const sqlBefore = counter.count;
  assert.ok(sqlBefore >= SESSIONS, `baseline must run ≥1 SQL per session, got ${sqlBefore}`);

  // ---- AFTER (cached path) ----
  counter.reset();
  const warm1Start = Date.now();
  let cached = manager.summaries();
  const warm1Ms = Date.now() - warm1Start;
  assert.ok(counter.count >= SESSIONS, "first summaries() builds the cache (one file-list SQL per session)");
  const buildSql = counter.count;

  counter.reset();
  const warm2Start = Date.now();
  cached = manager.summaries();
  const warm2Ms = Date.now() - warm2Start;
  assert.equal(counter.count, 0, `warm refresh must run ZERO SQL, got ${counter.count}`);

  // Payload shape + ordering identical to the fresh path; objects frozen.
  assert.deepEqual(cached, fresh);
  assert.ok(Object.isFrozen(cached[0]));
  assert.ok(Object.isFrozen(cached[0].usage));
  assert.ok(Object.isFrozen(cached[0].usage.subagents));
  console.log(`[scale] sessions=${SESSIONS} msgs=${SESSIONS * MESSAGES} sql before=${sqlBefore} ` +
    `first-build=${buildSql} warm=0 | fresh=${freshMs}ms first=${warm1Ms}ms warm=${warm2Ms}ms`);

  // ---- dirty-only invalidation (count only the summaries() call, not the
  // mutator's own persistence SQL) ----
  manager.get("scale-7").setTitle("改名之后");
  counter.reset();
  cached = manager.summaries();
  assert.equal(counter.count, 1, "exactly the touched session is rebuilt (1 file-list SQL)");
  assert.equal(cached.find((item) => item.session_id === "scale-7").title, "改名之后");
  assert.deepEqual(cached, manager.list().map((session) => session.summary()).sort(summaryOrder));

  manager.get("scale-8")._setState("attention", "出错了");
  counter.reset();
  cached = manager.summaries();
  assert.equal(counter.count, 1);
  const touched = cached.find((item) => item.session_id === "scale-8");
  assert.equal(touched.state, "attention");
  assert.equal(touched.error, "出错了");
  assert.equal(touched.busy, false);

  // ---- real turn flow through the event bus (fake runner) ----
  const session = manager.get("scale-9");
  await session.say({ content: "再来一轮" });
  await session.waitForIdle();
  cached = manager.summaries();
  const after = cached.find((item) => item.session_id === "scale-9");
  assert.equal(after.message_count, MESSAGES + 2);
  assert.equal(after.last_speaker, "assistant");
  assert.equal(after.last_preview, "答复内容");
  assert.equal(after.usage.turns, Math.floor(MESSAGES / 2) + 1);
  assert.equal(after.state, "ready");

  // ---- delete drops the cache entry ----
  manager.delete("scale-9");
  cached = manager.summaries();
  assert.ok(!cached.some((item) => item.session_id === "scale-9"));
  counter.restore();
});

test("summaries() without an event bus keeps the always-fresh (uncached) behaviour", { timeout: 30_000 }, async (t) => {
  const store = new Store(path.join(TEST_DATA_ROOT, "data", "scale-list-nocache.db"));
  const manager = new HarnessManager({ store, events: null, engine: null });
  t.after(() => { manager.dispose(); store.close(); });
  manager.create({ session_id: "nocache-1", preset: "collaborate" });
  manager.create({ session_id: "nocache-2", preset: "collaborate" });
  const counter = countSql(store);
  const list = manager.summaries();
  assert.equal(list.length, 2);
  assert.ok(counter.count >= 2, "uncached path still computes per session");
  assert.equal(list[0].session_id, list[0].id);
  counter.restore();
});
