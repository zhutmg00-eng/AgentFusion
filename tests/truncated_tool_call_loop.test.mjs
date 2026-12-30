/**
 * H-14 — truncated tool-call detection + retry bookkeeping (pure functions).
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import {
  detectTruncatedToolCall,
  shouldRetryTruncated,
  createTruncationTracker,
  TRUNCATED_TOOL_CALL_PROMPT,
  TRUNCATED_TOOL_CALL_STOP_PROMPT,
} from "../src/kernel/turn/truncated_tool_call.js";

/* ------------------------------------------------------------------ helpers */

/** A step as TurnRunner sees it after runModelStep(): `{ message, usageRaw }`. */
function stepWith(blocks, stopReason = "tool_calls") {
  return { message: { role: "assistant", content: blocks, stopReason } };
}

const call = (name, extra = {}) => ({ type: "tool_call", id: `c_${name}`, name, args: {}, ...extra });

const CUT_JSON = '{"path":"notes.md","content":"# 标题\\n\\n第一章……';
const WHOLE_JSON = '{"path":"notes.md","content":"# 标题"}';

/* ------------------------------------------------------------ detect */

test("H-14 detect：finish_reason=length 且以 tool_call 结尾 → 截断", () => {
  const verdict = detectTruncatedToolCall(stepWith([call("write")], "length"));
  assert.equal(verdict.truncated, true);
  assert.equal(verdict.reason, "stop_reason_length");
  assert.equal(verdict.toolName, "write");
});

test("H-14 detect：argumentsError 为 JSON 语法错误 → 截断；'不是 JSON 对象' 不算", () => {
  const syntax = detectTruncatedToolCall(stepWith([call("write", { argumentsError: "工具参数不是合法 JSON：Unexpected end of JSON input" })]));
  assert.equal(syntax.truncated, true);
  assert.equal(syntax.reason, "arguments_error");

  const notObject = detectTruncatedToolCall(stepWith([call("write", { argumentsError: "工具参数不是 JSON 对象" })]));
  assert.equal(notObject.truncated, false);
});

test("H-14 detect：原始参数文本括号/字符串未闭合 → 截断（即使 stop_reason 不是 length）", () => {
  const verdict = detectTruncatedToolCall(stepWith([call("write", { argumentsRaw: CUT_JSON })], "tool_calls"));
  assert.equal(verdict.truncated, true);
  assert.equal(verdict.reason, "unbalanced_json");
  assert.match(verdict.evidence, /未闭合/);

  const closed = detectTruncatedToolCall(stepWith([call("write", { argumentsRaw: WHOLE_JSON })]));
  assert.equal(closed.truncated, false);

  const openString = detectTruncatedToolCall(stepWith([call("write", { argumentsRaw: '{"path":"a","content":"never ends' })]));
  assert.equal(openString.truncated, true);

  const balanced = detectTruncatedToolCall(stepWith([call("bash", { argumentsRaw: '{"cmd":"echo \\"{\\""}' })]));
  assert.equal(balanced.truncated, false, "字符串里的括号不应误判");
});

test("H-14 detect：完整调用、无工具调用、空步 → 不截断（避免白白重试）", () => {
  assert.equal(detectTruncatedToolCall(stepWith([call("read", { args: { path: "a" } })])).truncated, false);
  assert.equal(detectTruncatedToolCall(stepWith([{ type: "text", text: "完成" }], "stop")).truncated, false);
  assert.equal(detectTruncatedToolCall(stepWith([], "stop")).truncated, false);
  assert.equal(detectTruncatedToolCall(null).truncated, false);
  // length with only text is the auto-continue path, not a truncated tool call.
  assert.equal(detectTruncatedToolCall(stepWith([{ type: "text", text: "半句" }], "length")).truncated, false);
  // Accepts a bare assistant message too.
  assert.equal(detectTruncatedToolCall({ content: [call("write")], stopReason: "length" }).truncated, true);
});

/* -------------------------------------------------------- shouldRetry */

test("H-14 shouldRetryTruncated：首次截断 → 重试一次；连续 2 次仍截断 → 停止", () => {
  assert.deepEqual(shouldRetryTruncated([true]), { retry: true, consecutive: 1, maxConsecutive: 2 });
  assert.deepEqual(shouldRetryTruncated([false, true]), { retry: true, consecutive: 1, maxConsecutive: 2 });
  const stop = shouldRetryTruncated([true, true]);
  assert.equal(stop.retry, false);
  assert.equal(stop.reason, "max_consecutive");
  assert.equal(stop.consecutive, 2);
});

test("H-14 shouldRetryTruncated：成功后清零——截断、成功、截断 仍只算连续 1 次（第二次成功后不多耗 step）", () => {
  // The sequence the acceptance criterion describes: truncated → (retry) success → no retry requested.
  assert.deepEqual(shouldRetryTruncated([true, false]), { retry: false, consecutive: 0, maxConsecutive: 2 });
  // A later truncation starts from a clean slate, so it gets its full allowance again.
  assert.deepEqual(shouldRetryTruncated([true, false, true]), { retry: true, consecutive: 1, maxConsecutive: 2 });
  // Three truncations separated by successes never hit the stop rule.
  assert.equal(shouldRetryTruncated([true, false, true, false, true]).retry, true);
  // Step objects are accepted as well as booleans; empty history never retries.
  assert.equal(shouldRetryTruncated([{ truncated: true }, { truncated: true }]).retry, false);
  assert.deepEqual(shouldRetryTruncated([]), { retry: false, consecutive: 0, maxConsecutive: 2 });
  // Configurable ceiling.
  assert.equal(shouldRetryTruncated([true, true], { maxConsecutive: 3 }).retry, true);
});

test("H-14 createTruncationTracker：按步记录、返回重试判定、reset 清零；提示词常量可用", () => {
  const tracker = createTruncationTracker({ maxConsecutive: 2 });
  const cut = stepWith([call("write", { argumentsRaw: CUT_JSON })], "length");
  const ok = stepWith([call("write", { args: { path: "a" } })]);

  assert.equal(tracker.record(cut).retry, true);
  assert.equal(tracker.consecutive, 1);
  assert.equal(tracker.record(ok).retry, false, "成功后不再要求重试");
  assert.equal(tracker.consecutive, 0);
  assert.equal(tracker.record(cut).retry, true, "再次截断重新获得一次机会");
  assert.equal(tracker.record(cut).retry, false, "连续第二次截断则停");
  assert.deepEqual(tracker.history, [true, false, true, true]);

  tracker.reset();
  assert.equal(tracker.consecutive, 0);
  assert.equal(tracker.record(cut).retry, true);

  assert.match(TRUNCATED_TOOL_CALL_PROMPT, /截断/);
  assert.match(TRUNCATED_TOOL_CALL_STOP_PROMPT, /连续两次/);
});
