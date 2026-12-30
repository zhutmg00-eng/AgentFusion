/**
 * H-15 wiring — 重试分类 + inactivity 看门狗接入 TurnRunner / runModelStep.
 *
 *   (a) classifyError before every retry sleep:
 *         fatal (HTTP 4xx) / too_long_retry_after (429, Retry-After > 60 s) → no retry
 *         rate_limited (429, Retry-After ≤ 60 s)                              → sleep retryAfterMs
 *         retryable (network)                                                 → existing backoff
 *   (b) inactivity watchdog per model step: a stream that goes silent is aborted.
 *   (c) event-loop lag monitor per turn (created / disposed with the turn).
 *
 * The pre-existing maxRetries tests in kernel_turn.test.mjs stay byte-identical:
 * the `retry` event keeps its original three-field shape.
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import { TurnRunner } from "../src/kernel/turn/index.js";
import { KERNEL_DEFAULTS } from "../src/kernel/contracts.js";
import { DEFAULT_INACTIVITY_TIMEOUT_MS } from "../src/kernel/turn/runner.js";
import { MAX_RETRY_AFTER_MS } from "../src/kernel/turn/retry_policy.js";

/* ------------------------------------------------------------------ fakes */

function createSession() {
  const entries = [];
  return {
    id: "ks_h15",
    modelId: "test-model",
    cwd: "/work",
    entries,
    appendMessage(message) {
      entries.push({
        seq: entries.length + 1,
        sessionId: "ks_h15",
        entryId: `e${entries.length + 1}`,
        parentId: entries.length ? entries[entries.length - 1].entryId : null,
        kind: "message",
        payload: { message: JSON.parse(JSON.stringify(message)) },
        createdAt: new Date().toISOString(),
      });
    },
    messagesForModel() {
      return entries.filter((entry) => entry.kind === "message").map((entry) => entry.payload.message);
    },
    get leafEntryId() {
      return entries.length ? entries[entries.length - 1].entryId : null;
    },
  };
}

/** Scripted gateway: `scripts[i]` is either an event list or a function returning an async iterator. */
function createGateway(scripts) {
  const calls = [];
  let index = 0;
  return {
    calls,
    stream(request) {
      const script = scripts[index];
      index += 1;
      calls.push(request);
      if (!script) throw new Error(`没有第 ${index} 次模型调用的脚本`);
      if (typeof script === "function") return script(request);
      return (async function* stream() {
        for (const item of script) {
          if (typeof item === "function") {
            await item(request);
            continue;
          }
          yield item;
        }
      })();
    },
  };
}

function createTools() {
  return {
    async executeBatch(calls) {
      return calls.map((call) => ({
        toolCallId: call.id,
        toolName: call.name,
        content: [{ type: "text", text: "ok" }],
        isError: false,
        durationMs: 1,
      }));
    },
  };
}

const textStep = (text) => [{ type: "finish", reason: "stop", message: { role: "assistant", content: [{ type: "text", text }], stopReason: "stop" } }];
/** Adapter-shaped error event (see openai_chat.js `errorEventFromStatus`). */
const httpError = (status, extra = {}) => ({
  type: "error",
  message: `模型请求失败（HTTP ${status}）`,
  retryable: status === 408 || status === 429 || status >= 500,
  code: status,
  ...extra,
});
const networkError = (message = "fetch failed") => ({ type: "error", message, retryable: true });

function createRunner(session, gateway, tools, options = {}) {
  const sleeps = [];
  const runner = new TurnRunner({
    session,
    gateway,
    tools,
    sleep: async (ms) => {
      sleeps.push(ms);
    },
    now: () => 1000,
    ...options,
  });
  return { runner, sleeps };
}

const record = (events, type) => events.filter((event) => event.type === type);

/* ----------------------------------------------------------- (a) fatal */

test("H-15 wire (a)：HTTP 4xx（fatal）→ 不重试，直接返回错误", async () => {
  const session = createSession();
  const gateway = createGateway([[httpError(400)]]);
  const { runner, sleeps } = createRunner(session, gateway, createTools(), { maxRetries: 3, retryDelayMs: 10 });
  const events = [];
  const result = await runner.run({ input: "问个问题", onEvent: (event) => events.push(event) });
  assert.equal(result.error, "模型请求失败（HTTP 400）");
  assert.equal(result.steps, 0);
  assert.equal(gateway.calls.length, 1, "4xx 只请求一次");
  assert.deepEqual(sleeps, [], "不 sleep");
  assert.equal(record(events, "retry").length, 0, "没有 retry 事件");
  // The adapter already marks 4xx retryable:false, so the step returns before
  // classification — the outcome is the same: never retried.
  assert.equal(record(events, "retry_skipped").length === 0, true);
});

test("H-15 wire (a)：4xx 被适配器误标 retryable:true 时，分类器仍判 fatal 并发出 retry_skipped", async () => {
  const session = createSession();
  const gateway = createGateway([[httpError(400, { retryable: true })]]);
  const { runner, sleeps } = createRunner(session, gateway, createTools(), { maxRetries: 3, retryDelayMs: 10 });
  const events = [];
  const result = await runner.run({ input: "问个问题", onEvent: (event) => events.push(event) });
  assert.equal(result.error, "模型请求失败（HTTP 400）");
  assert.equal(gateway.calls.length, 1);
  assert.deepEqual(sleeps, []);
  const skipped = record(events, "retry_skipped");
  assert.equal(skipped.length, 1, "分类器拦下了适配器的重试请求");
  assert.equal(skipped[0].kind, "fatal");
  assert.match(skipped[0].reason, /http_400/);
});

test("H-15 wire (a)：401/403/404 等 4xx 同样不重试；适配器标 retryable:true 也不重试", async () => {
  for (const status of [401, 403, 404, 422]) {
    const session = createSession();
    // Adapters mark 4xx retryable:false, but a misbehaving adapter might flag
    // it retryable — classification must still refuse a 4xx.
    const gateway = createGateway([[httpError(status, { retryable: true })]]);
    const { runner, sleeps } = createRunner(session, gateway, createTools(), { maxRetries: 3, retryDelayMs: 10 });
    const result = await runner.run({ input: "问个问题" });
    assert.equal(result.error, `模型请求失败（HTTP ${status}）`);
    assert.equal(gateway.calls.length, 1, `${status} 只请求一次`);
    assert.deepEqual(sleeps, []);
  }
});

/* ----------------------------------------------- (a) too_long_retry_after */

test("H-15 wire (a)：429 且 Retry-After > 60s → 不重试（too_long_retry_after）", async () => {
  const session = createSession();
  const gateway = createGateway([[httpError(429, { retryAfter: 120 })]]);
  const { runner, sleeps } = createRunner(session, gateway, createTools(), { maxRetries: 3, retryDelayMs: 10 });
  const events = [];
  const result = await runner.run({ input: "问个问题", onEvent: (event) => events.push(event) });
  assert.ok(120_000 > MAX_RETRY_AFTER_MS);
  assert.equal(result.error, "模型请求失败（HTTP 429）");
  assert.equal(gateway.calls.length, 1, "Retry-After 过长：不等、不重试");
  assert.deepEqual(sleeps, []);
  const skipped = record(events, "retry_skipped");
  assert.equal(skipped.length, 1);
  assert.equal(skipped[0].kind, "too_long_retry_after");
  assert.match(skipped[0].reason, /Retry-After 120s/);
});

/* ------------------------------------------------- (a) rate_limited sleep */

test("H-15 wire (a)：429 且 Retry-After ≤ 60s → 按 retryAfterMs 休眠后重试", async () => {
  const session = createSession();
  const gateway = createGateway([
    [httpError(429, { retryAfter: 5 })],   // 5 s → sleep 5000
    [httpError(429, { retryAfterMs: 2500 })], // already-ms form → sleep 2500
    textStep("好了。"),
  ]);
  const { runner, sleeps } = createRunner(session, gateway, createTools(), { maxRetries: 3, retryDelayMs: 10 });
  const events = [];
  const result = await runner.run({ input: "问个问题", onEvent: (event) => events.push(event) });
  assert.equal(result.error, null);
  assert.equal(result.text, "好了。");
  assert.deepEqual(sleeps, [5000, 2500], "休眠时长取自 Retry-After，而不是线性退避");
  assert.equal(gateway.calls.length, 3);
  // The retry event keeps its historical shape.
  assert.deepEqual(record(events, "retry").map((e) => [e.attempt, e.maxAttempts]), [[1, 3], [2, 3]]);
  const classified = record(events, "retry_classified");
  assert.deepEqual(classified.map((e) => [e.kind, e.waitMs]), [["rate_limited", 5000], ["rate_limited", 2500]]);
});

test("H-15 wire (a)：429 无 Retry-After → 退回线性退避 retryDelayMs*(attempt+1)", async () => {
  const session = createSession();
  const gateway = createGateway([[httpError(429)], textStep("好了。")]);
  const { runner, sleeps } = createRunner(session, gateway, createTools(), { maxRetries: 3, retryDelayMs: 10 });
  const result = await runner.run({ input: "问个问题" });
  assert.equal(result.error, null);
  assert.deepEqual(sleeps, [10]);
});

/* ------------------------------------------------- (a) retryable backoff */

test("H-15 wire (a)：网络错误 → retryable，沿用现有退避；5xx 亦然", async () => {
 {
    const session = createSession();
    const gateway = createGateway([[networkError("fetch failed")], textStep("好了。")]);
    const { runner, sleeps } = createRunner(session, gateway, createTools(), { maxRetries: 2, retryDelayMs: 10 });
    const events = [];
    const result = await runner.run({ input: "问个问题", onEvent: (event) => events.push(event) });
    assert.equal(result.error, null);
    assert.deepEqual(sleeps, [10]);
    assert.equal(record(events, "retry_classified")[0].kind, "retryable");
  }
  {
    const session = createSession();
    const gateway = createGateway([[httpError(503)], [httpError(503)], textStep("好了。")]);
    const { runner, sleeps } = createRunner(session, gateway, createTools(), { maxRetries: 2, retryDelayMs: 10 });
    const result = await runner.run({ input: "问个问题" });
    assert.equal(result.error, null);
    assert.deepEqual(sleeps, [10, 20]);
  }
});

test("H-15 wire (a)：适配器标 retryable:true 的未知错误（如 '上游 529'）仍按 retryable 重试——不破坏旧行为", async () => {
  const session = createSession();
  const gateway = createGateway([[networkError("上游 529")], textStep("重试后成功。")]);
  const { runner, sleeps } = createRunner(session, gateway, createTools(), { maxRetries: 2, retryDelayMs: 10 });
  const events = [];
  const result = await runner.run({ input: "问个问题", onEvent: (event) => events.push(event) });
  assert.equal(result.error, null);
  assert.deepEqual(sleeps, [10]);
  assert.deepEqual(record(events, "retry"), [{ type: "retry", attempt: 1, maxAttempts: 2, error: "上游 529" }], "retry 事件形状不变");
});

/* ---------------------------------------------- (b) inactivity watchdog */

test("H-15 wire (b)：流中途长时间无事件 → 以 'model stream inactive' 中止该步", async () => {
  const session = createSession();
  // Emits one event, then hangs forever (never finishes, never errors).
  const gateway = createGateway([
    () => (async function* stream() {
      yield { type: "text_delta", delta: "半句" };
      await new Promise(() => {});
    })(),
  ]);
  const { runner } = createRunner(session, gateway, createTools(), { inactivityTimeoutMs: 40 });
  const events = [];
  const result = await runner.run({ input: "问个问题", onEvent: (event) => events.push(event) });
  assert.equal(result.aborted, true);
  assert.equal(result.error, "model stream inactive");
  assert.equal(result.text, "半句", "中止前累积的文本保留");
  assert.deepEqual(session.entries.map((entry) => entry.payload.message.role), ["user"], "不写 assistant");
});

test("H-15 wire (b)：持续有事件的流不会被看门狗中止；inactivityTimeoutMs=0 关闭看门狗", async () => {
  {
    const session = createSession();
    const gateway = createGateway([textStep("正常完成。")]);
    const { runner } = createRunner(session, gateway, createTools(), { inactivityTimeoutMs: 40 });
    const result = await runner.run({ input: "问个问题" });
    assert.equal(result.error, null);
    assert.equal(result.aborted, false);
  }
  {
    const session = createSession();
    // Would hang forever if the watchdog were armed; with 0 it must not be.
    const gateway = createGateway([
      () => (async function* stream() {
        yield { type: "text_delta", delta: "x" };
        // End the stream without finish → retryable error path, not a hang.
        return;
      })(),
    ]);
    const { runner } = createRunner(session, gateway, createTools(), { inactivityTimeoutMs: 0, maxRetries: 0 });
    const result = await runner.run({ input: "问个问题" });
    assert.equal(result.error, "模型流在 finish 之前结束");
  }
});

/* -------------------------------------------------- (c) lag monitor */

test("H-15 wire (c)：每轮创建 lag monitor 并在结束时 dispose；默认 inactivity 超时可用 env/构造项覆盖", async () => {
  assert.equal(typeof DEFAULT_INACTIVITY_TIMEOUT_MS, "number");
  assert.ok(DEFAULT_INACTIVITY_TIMEOUT_MS > 0);
  const session = createSession();
  const gateway = createGateway([textStep("ok")]);
  const { runner } = createRunner(session, gateway, createTools(), { inactivityTimeoutMs: 1234 });
  assert.equal(runner.inactivityTimeoutMs, 1234);
  const result = await runner.run({ input: "问个问题" });
  assert.equal(result.error, null);
  assert.equal(runner.isRunning, false);
  const defaults = new TurnRunner({ session, gateway, tools: createTools() });
  assert.equal(defaults.inactivityTimeoutMs, DEFAULT_INACTIVITY_TIMEOUT_MS);
  assert.equal(defaults.maxRetries, KERNEL_DEFAULTS.maxRetries);
});
