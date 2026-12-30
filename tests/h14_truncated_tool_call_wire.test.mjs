/**
 * H-14 wiring — 截断的 tool_call 续跑接入 TurnRunner.
 *
 * The existing repair path (`prepareToolBatch` error → `toolRepairs` budget →
 * synthetic "re-send" prompt) already covers "truncated once → let the model
 * resend". This file verifies what the tracker ADDS on top:
 *   1. a truncated step gets the targeted TRUNCATED_TOOL_CALL_PROMPT (not the
 *      generic one), and a later success costs no extra step / resets the
 *      tracker;
 *   2. two CONSECUTIVE truncations stop the turn with the STOP prompt, even
 *      though the generic repair budget would still allow another attempt.
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import { TurnRunner } from "../src/kernel/turn/index.js";
import { KERNEL_DEFAULTS, STOP_REASONS } from "../src/kernel/contracts.js";
import { ToolExecutor, ToolRegistry } from "../src/kernel/tools/index.js";
import { createKernelGuards } from "../src/kernel/guards/index.js";
import {
  createTruncationTracker,
  detectTruncatedToolCall,
  TRUNCATED_TOOL_CALL_PROMPT,
  TRUNCATED_TOOL_CALL_STOP_PROMPT,
} from "../src/kernel/turn/truncated_tool_call.js";

/* ------------------------------------------------------------------ fakes */

function createSession({ id = "ks_h14", modelId = "test-model", cwd = "/work" } = {}) {
  const entries = [];
  return {
    id,
    modelId,
    cwd,
    entries,
    appendMessage(message) {
      entries.push({
        seq: entries.length + 1,
        sessionId: id,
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
      return (async function* stream() {
        for (const item of script) yield item;
      })();
    },
  };
}

function createTools(handlers = {}) {
  const batches = [];
  return {
    batches,
    async executeBatch(calls, options = {}) {
      batches.push({ calls, options });
      return calls.map((call) => ({
        toolCallId: call.id,
        toolName: call.name,
        content: [{ type: "text", text: typeof handlers[call.name] === "function" ? handlers[call.name](call.args) : "ok" }],
        isError: false,
        durationMs: 5,
      }));
    },
  };
}

const textBlock = (text) => ({ type: "text", text });
const toolCallBlock = (id, name, args = {}, extra = {}) => ({ type: "tool_call", id, name, args, ...extra });
const assistantMessage = (content, stopReason = "stop") => ({ role: "assistant", content, stopReason });
const finishEvent = (message) => ({ type: "finish", reason: message.stopReason, message });
const textStep = (text) => [finishEvent(assistantMessage([textBlock(text)], "stop"))];
/** A step whose last tool call was cut off: `stopReason: "length"` + a tool_call block. */
const truncatedStep = (id, name) => [finishEvent(assistantMessage([toolCallBlock(id, name, {})], STOP_REASONS.LENGTH))];
/** A step whose arguments failed to parse as JSON (adapter syntax error). */
const brokenJsonStep = (id, name) => [
  finishEvent(assistantMessage([toolCallBlock(id, name, {}, { argumentsError: "Unexpected end of JSON input" })], "tool_calls")),
];
const goodToolStep = (id, name, args = { chunk: "a" }) => [finishEvent(assistantMessage([toolCallBlock(id, name, args)], "tool_calls"))];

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
const syntheticPrompts = (session) => session.entries
  .filter((entry) => entry.payload.message.synthetic)
  .map((entry) => entry.payload.message.content);

/* ------------------------------------------------------- module sanity */

test("H-14 wire precondition：detect 把 length+tool_call 与 JSON 语法错误都判为截断，完整调用不截断", () => {
  assert.equal(detectTruncatedToolCall({ message: assistantMessage([toolCallBlock("a", "write")], "length") }).truncated, true);
  assert.equal(detectTruncatedToolCall({ message: assistantMessage([toolCallBlock("a", "write", {}, { argumentsError: "Unexpected end of JSON input" })], "tool_calls") }).truncated, true);
  assert.equal(detectTruncatedToolCall({ message: assistantMessage([toolCallBlock("a", "write", { x: 1 })], "tool_calls") }).truncated, false);
  const tracker = createTruncationTracker();
  assert.equal(tracker.record({ message: assistantMessage([toolCallBlock("a", "write")], "length") }).retry, true);
  assert.equal(tracker.record({ message: assistantMessage([toolCallBlock("a", "write")], "length") }).retry, false, "连续第二次 → 停");
  assert.equal(tracker.consecutive, 2);
});

/* ------------------------------------------------------------ scenario 1 */

test("H-14 wire：第一次截断 → 用 TRUNCATED 提示让模型重发；第二次成功后 step 不多耗、tracker 清零", async () => {
  const session = createSession();
  const gateway = createGateway([
    truncatedStep("t1", "write"),        // step 1: cut off → repair prompt (targeted)
    goodToolStep("t2", "write", { chunk: "small" }), // step 2: success
    textStep("完成。"),                  // step 3: final text
  ]);
  const tools = createTools();
  const { runner } = createRunner(session, gateway, tools);

  const events = [];
  const result = await runner.run({ input: "写文件", onEvent: (event) => events.push(event) });

  assert.equal(result.error, null);
  assert.equal(result.steps, 3, "截断 1 步 + 成功工具 1 步 + 文本 1 步；截断不额外多耗 step");
  assert.equal(gateway.calls.length, 3);
  assert.equal(tools.batches.length, 1, "只有完整的那次调用被执行");
  assert.deepEqual(tools.batches[0].calls.map((c) => c.id), ["t2"]);

  // The repair prompt is the targeted one, not the generic batch-shrink text.
  const prompts = syntheticPrompts(session);
  assert.equal(prompts.length, 1, "恰有一条修复提示");
  assert.match(prompts[0], /工具调用被截断/);
  assert.ok(prompts[0].includes(TRUNCATED_TOOL_CALL_PROMPT), "截断修复提示使用 TRUNCATED_TOOL_CALL_PROMPT");
  assert.ok(!prompts[0].includes("请缩小批次并重新发出完整调用"), "不再用通用修复文案");
  assert.deepEqual(record(events, "retry").map((e) => e.attempt), [1], "沿用现有 toolRepairs 预算，记一次 retry");
  assert.equal(record(events, "truncated_tool_call_stop").length, 0, "没有连续截断 → 不停");

  // Tracker state: the success recorded `false` and cleared the run.
  assert.equal(runner._active, null, "turn 已结束");
  const trackerProbe = createTruncationTracker();
  trackerProbe.record({ message: assistantMessage([toolCallBlock("x", "write")], "length") });
  trackerProbe.record({ message: assistantMessage([toolCallBlock("x", "write", { ok: 1 })], "tool_calls") });
  assert.equal(trackerProbe.consecutive, 0, "成功一步后 consecutive 归零");
  assert.equal(trackerProbe.record({ message: assistantMessage([toolCallBlock("x", "write")], "length") }).retry, true, "归零后下一次截断又可重试一次");
});

/* ------------------------------------------------------------ scenario 2 */

test("H-14 wire：连续两次截断 → 停止，带 STOP 提示，不再消耗第三次重发", async () => {
  const session = createSession();
  const gateway = createGateway([
    truncatedStep("t1", "write"),        // step 1: cut off → repair prompt
    truncatedStep("t2", "write"),        // step 2: cut off AGAIN → STOP
    textStep("不应到达"),                // must not be requested
  ]);
  const tools = createTools();
  const { runner } = createRunner(session, gateway, tools);

  const events = [];
  const result = await runner.run({ input: "写文件", onEvent: (event) => events.push(event) });

  assert.equal(result.error, "工具调用被截断", "以截断错误结束");
  assert.equal(result.aborted, false);
  assert.equal(result.steps, 2);
  assert.equal(gateway.calls.length, 2, "第二次截断后不再发第三次请求");
  assert.equal(tools.batches.length, 0, "截断的调用从未执行");
  // The generic budget (maxToolRepairs = 2) would have allowed one more attempt;
  // the consecutive-truncation rule stops first.
  assert.ok(KERNEL_DEFAULTS.maxToolRepairs >= 2);
  assert.equal(record(events, "retry").length, 1, "只有第一次截断触发重发");
  const stops = record(events, "truncated_tool_call_stop");
  assert.equal(stops.length, 1, "发出一次 truncated_tool_call_stop");
  assert.equal(stops[0].consecutive, 2);
  const prompts = syntheticPrompts(session);
  assert.equal(prompts.length, 2);
  assert.ok(prompts[0].includes(TRUNCATED_TOOL_CALL_PROMPT), "第一次：重发提示");
  assert.ok(prompts[1].includes(TRUNCATED_TOOL_CALL_STOP_PROMPT), "第二次：STOP 提示");
  assert.ok(!prompts[1].includes(TRUNCATED_TOOL_CALL_PROMPT), "STOP 提示不与重发提示混用");
});

/* ------------------------------------------------------------ scenario 3 */

test("H-14 wire：截断、成功、截断 不算连续——成功后计数归零，第二次截断仍可重发一次", async () => {
  const session = createSession();
  const gateway = createGateway([
    truncatedStep("t1", "write"),          // 截断（consecutive=1）→ 重发
    goodToolStep("t2", "write", { a: 1 }), // 成功 → reset
    truncatedStep("t3", "write"),          // 截断（consecutive=1，不是 2）→ 重发
    goodToolStep("t4", "write", { b: 2 }), // 成功
    textStep("完成。"),
  ]);
  const tools = createTools();
  const { runner } = createRunner(session, gateway, tools);
  const events = [];
  const result = await runner.run({ input: "写文件", onEvent: (event) => events.push(event) });
  assert.equal(result.error, null, "成功重置后，截断-成功-截断 不触发停止");
  assert.equal(result.steps, 5);
  assert.equal(record(events, "truncated_tool_call_stop").length, 0, "没有连续两次截断 → 不停");
  assert.equal(record(events, "retry").length, 2, "两次独立的截断各重发一次");
  assert.equal(tools.batches.length, 2, "两次完整调用都执行");
  assert.equal(gateway.calls.length, 5);
});

test("H-14 wire：adapter 的 arguments_error（非 length）走通用修复路径，不触发连续截断停止", async () => {
  // `argumentsError` can be a structurally broken payload rather than a
  // cut-off one; it must stay on the generic repair path (and reset the
  // consecutive run) so "two different malformed batches → repaired" keeps
  // working (see kernel_turn.test.mjs 「不完整工具批次整体拒绝…」).
  const session = createSession();
  const gateway = createGateway([
    brokenJsonStep("t1", "write"),       // arguments_error → generic repair
    brokenJsonStep("t2", "write"),       // again → generic repair (budget 2)
    goodToolStep("t3", "write", { ok: 1 }),
    textStep("完成。"),
  ]);
  const tools = createTools();
  const { runner } = createRunner(session, gateway, tools);
  const events = [];
  const result = await runner.run({ input: "写文件", onEvent: (event) => events.push(event) });
  assert.equal(result.error, null);
  assert.equal(record(events, "truncated_tool_call_stop").length, 0, "arguments_error 不算连续截断");
  const prompts = syntheticPrompts(session);
  assert.equal(prompts.length, 2);
  assert.ok(prompts.every((p) => p.includes("请缩小批次并重新发出完整调用")), "两次都是通用修复文案");
});

/* ------------------------------------------------------------ scenario 4 */

test("H-14 wire：非截断的坏批次（缺工具名）仍走通用修复文案，不计入截断计数", async () => {
  const session = createSession();
  const gateway = createGateway([
    [finishEvent(assistantMessage([toolCallBlock("x", "", {})], "tool_calls"))], // 缺少工具名
    truncatedStep("t2", "write"),
    goodToolStep("t3", "write", { ok: 1 }),
    textStep("完成。"),
  ]);
  const tools = createTools();
  const { runner } = createRunner(session, gateway, tools);
  const events = [];
  const result = await runner.run({ input: "写文件", onEvent: (event) => events.push(event) });
  assert.equal(result.error, null);
  const prompts = syntheticPrompts(session);
  assert.equal(prompts.length, 2);
  assert.ok(prompts[0].includes("请缩小批次并重新发出完整调用"), "缺工具名 → 通用修复文案");
  assert.ok(prompts[1].includes(TRUNCATED_TOOL_CALL_PROMPT), "随后真正的截断 → 专用文案");
  assert.equal(record(events, "truncated_tool_call_stop").length, 0);
});
