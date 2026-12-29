/**
 * Kernel P6 — legacy session import (contract §N.4).
 *
 * A harness session that already has history (from the pi era, or from any run
 * before the kernel session row existed) is seeded into its kernel session once:
 * the most recent user/assistant texts become kernel `message` entries and the
 * session is flagged `seededFromHarness`. Reopening the session must not duplicate
 * anything, an empty session must not grow fake messages, and the harness store
 * (the pi JSONL-era source of truth) is only read, never written.
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";

import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { Store } from "../src/store.js";
import { createEngine } from "../src/engine/runtime.js";
import { HarnessRunner } from "../src/harness/runner.js";
import { closeKernelStores, createKernelBackend, kernelDbPath } from "../src/harness/kernel_backend.js";
import { SessionStore } from "../src/kernel/session/store.js";
import { KernelSession } from "../src/kernel/session/session.js";

const MODEL_ID = "deepseek-flash";

/** Offline engine: the model probe answers with a single canned model. */
async function offlineEngine() {
  return createEngine({
    provider: "deepseek",
    apiKey: "test-key-not-real",
    defaultModel: MODEL_ID,
    fetchImpl: async () => ({ ok: true, status: 200, json: async () => ({ data: [{ id: MODEL_ID }] }) }),
  });
}

function tempStore(name) {
  return new Store(path.join(TEST_DATA_ROOT, "data", `${name}.db`));
}

/** Message entries of a kernel session, in branch order. */
function kernelMessages(kernelId) {
  const inspect = new SessionStore({ dbPath: kernelDbPath() });
  try {
    return inspect
      .getBranch(kernelId)
      .filter((entry) => entry.kind === "message")
      .map((entry) => entry.payload.message);
  } finally {
    inspect.close();
  }
}

function kernelRecord(kernelId) {
  const inspect = new SessionStore({ dbPath: kernelDbPath() });
  try {
    return inspect.getSession(kernelId);
  } finally {
    inspect.close();
  }
}

test("legacy import: an existing harness session is seeded into the kernel session exactly once", async (t) => {
  t.after(() => closeKernelStores());
  const engine = await offlineEngine();
  const store = tempStore("kernel-legacy-first");
  t.after(() => store.close());

  const sessionId = "legacy-first";
  const before = [
    store.appendHarnessMessage(sessionId, { speaker: "user", content: "第一句", kind: "user", ts: "2026-01-02T03:04:05.000Z" }),
    store.appendHarnessMessage(sessionId, { speaker: "assistant", content: "第一句的回答", kind: "assistant" }),
    store.appendHarnessMessage(sessionId, { speaker: "system", content: "系统提示不入内核历史", kind: "system" }),
    store.appendHarnessMessage(sessionId, { speaker: "user", content: "第二句", kind: "user" }),
    store.appendHarnessMessage(sessionId, { speaker: "assistant", content: "第二句的回答", kind: "assistant" }),
  ];

  const runner = new HarnessRunner({ engine, store, sessionId, model: MODEL_ID });
  t.after(() => runner.dispose());
  const backend = await runner.ensureSession();

  const kernelId = `kernel:${sessionId}:main`;
  assert.equal(backend.sessionId, kernelId);

  const messages = kernelMessages(kernelId);
  assert.deepEqual(messages.map((m) => m.role), ["user", "assistant", "user", "assistant"]);
  assert.equal(messages[0].content, "第一句");
  // The first user message keeps the timestamp it had in the harness store.
  assert.equal(messages[0].timestamp, Date.parse("2026-01-02T03:04:05.000Z"));
  assert.deepEqual(messages[1].content, [{ type: "text", text: "第一句的回答" }]);
  assert.equal(messages[1].stopReason, "stop");
  assert.equal(typeof messages[1].timestamp, "number");
  assert.equal(messages[2].content, "第二句");
  assert.deepEqual(messages[3].content, [{ type: "text", text: "第二句的回答" }]);
  assert.ok(messages.every((m) => !/系统提示/.test(JSON.stringify(m.content))), "non user/assistant speakers are skipped");

  assert.equal(kernelRecord(kernelId).metadata.seededFromHarness, true, "the session is flagged as seeded");

  // The pi-era harness store is only read: nothing was appended to it.
  assert.equal(store.listHarnessMessages(sessionId).length, before.length);

  // Reopening the session must not import the history a second time.
  runner.dispose();
  const reopened = new HarnessRunner({ engine, store, sessionId, model: MODEL_ID });
  t.after(() => reopened.dispose());
  await reopened.ensureSession();
  const again = kernelMessages(kernelId);
  assert.deepEqual(again.map((m) => m.role), ["user", "assistant", "user", "assistant"]);
  assert.equal(again.length, 4, "no duplicated message entries after a reopen");
});

test("legacy import: a brand-new empty session produces no fake messages", async (t) => {
  t.after(() => closeKernelStores());
  const engine = await offlineEngine();
  const store = tempStore("kernel-legacy-empty");
  t.after(() => store.close());

  const sessionId = "legacy-empty";
  const runner = new HarnessRunner({ engine, store, sessionId, model: MODEL_ID });
  t.after(() => runner.dispose());
  const backend = await runner.ensureSession();

  const kernelId = `kernel:${sessionId}:main`;
  assert.equal(backend.sessionId, kernelId);
  assert.deepEqual(kernelMessages(kernelId), [], "an empty harness session seeds nothing");
  assert.notEqual(kernelRecord(kernelId).metadata.seededFromHarness, true, "nothing was imported, so no flag");

  // A session whose only harness message is the pending user prompt (persisted by
  // HarnessSession.say() before the turn runs) must not be seeded either: the
  // TurnRunner appends that message itself.
  store.appendHarnessMessage(sessionId, { speaker: "user", content: "正在提问", kind: "user" });
  const second = await createKernelBackend(new HarnessRunner({ engine, store, sessionId, model: MODEL_ID }));
  t.after(() => second.dispose());
  assert.deepEqual(kernelMessages(kernelId), [], "a trailing unanswered user message is never seeded");
});

test("legacy import: only the most recent 40 messages are replayed and empty texts are skipped", async (t) => {
  t.after(() => closeKernelStores());
  const engine = await offlineEngine();
  const store = tempStore("kernel-legacy-cap");
  t.after(() => store.close());

  const sessionId = "legacy-cap";
  // 60 numbered exchanges (user + assistant), plus empty texts and a system line.
  for (let i = 1; i <= 60; i += 1) {
    store.appendHarnessMessage(sessionId, { speaker: "user", content: `问题 ${i}`, kind: "user" });
    store.appendHarnessMessage(sessionId, { speaker: "assistant", content: `回答 ${i}`, kind: "assistant" });
  }
  store.appendHarnessMessage(sessionId, { speaker: "assistant", content: "   ", kind: "assistant" });
  store.appendHarnessMessage(sessionId, { speaker: "system", content: "系统消息", kind: "system" });

  const runner = new HarnessRunner({ engine, store, sessionId, model: MODEL_ID });
  t.after(() => runner.dispose());
  await runner.ensureSession();

  const messages = kernelMessages(`kernel:${sessionId}:main`);
  assert.ok(messages.length > 0 && messages.length <= 40, `imported ${messages.length} messages (cap 40)`);
  assert.equal(messages.length, 40, "the cap takes exactly the last 40 eligible messages");
  assert.equal(messages[0].role, "user");
  assert.equal(messages[0].content, "问题 41");
  assert.deepEqual(messages.at(-1).content, [{ type: "text", text: "回答 60" }]);
  assert.ok(messages.every((m) => JSON.stringify(m.content).trim() !== ""), "blank texts are skipped");
});

test("legacy import: a kernel session that already has messages is never touched", async (t) => {
  t.after(() => closeKernelStores());
  const engine = await offlineEngine();
  const store = tempStore("kernel-legacy-existing");
  t.after(() => store.close());

  const sessionId = "legacy-existing";
  // Pre-existing harness history that must be ignored…
  store.appendHarnessMessage(sessionId, { speaker: "user", content: "旧问题", kind: "user" });
  store.appendHarnessMessage(sessionId, { speaker: "assistant", content: "旧回答", kind: "assistant" });

  // …because the kernel session already owns the conversation.
  const kernelId = `kernel:${sessionId}:main`;
  const seed = new SessionStore({ dbPath: kernelDbPath() });
  try {
    const session = KernelSession.create(seed, { id: kernelId, cwd: "", modelId: MODEL_ID });
    session.appendMessage({ role: "user", content: [{ type: "text", text: "内核自己的问题" }], timestamp: Date.now() });
  } finally {
    seed.close();
  }

  const backend = await createKernelBackend(new HarnessRunner({ engine, store, sessionId, model: MODEL_ID }));
  t.after(() => backend.dispose());

  const messages = kernelMessages(kernelId);
  assert.equal(messages.length, 1, "no legacy message was appended to a non-empty kernel session");
  assert.deepEqual(messages[0].content, [{ type: "text", text: "内核自己的问题" }]);
  assert.notEqual(kernelRecord(kernelId).metadata.seededFromHarness, true);
});

test("legacy import: a subagent runner never inherits the parent's harness history", async (t) => {
  t.after(() => closeKernelStores());
  const engine = await offlineEngine();
  const store = tempStore("kernel-legacy-child");
  t.after(() => store.close());

  const sessionId = "legacy-child";
  store.appendHarnessMessage(sessionId, { speaker: "user", content: "父会话的消息", kind: "user" });
  store.appendHarnessMessage(sessionId, { speaker: "assistant", content: "父会话的回答", kind: "assistant" });

  const child = new HarnessRunner({
    engine,
    store,
    sessionId,
    role: "subagent",
    runnerKey: "sr_deadbeef",
    model: MODEL_ID,
    allowSubagents: false,
  });
  t.after(() => child.dispose());
  const backend = await child.ensureSession();

  assert.equal(backend.sessionId, `kernel:${sessionId}:sr_deadbeef`);
  assert.deepEqual(kernelMessages(backend.sessionId), [], "task sessions start empty");
});
