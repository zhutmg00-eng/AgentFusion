/**
 * 03-aux-model — ModelGateway purpose 扩展：
 *   - AUX_PURPOSES / isAuxPurpose 的规范化
 *   - 辅助 purpose（title / session_summary / reflection）的请求一律不带工具面
 *   - generateOnce() 一次性调用的结果契约
 * 既有 purpose 行为（tests/gateway_purpose_loop.test.mjs）不受影响。
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import {
  AUX_PURPOSES,
  DEFAULT_PURPOSE,
  ModelGateway,
  isAuxPurpose,
  normalizePurpose,
} from "../src/kernel/model/gateway.js";
import { STOP_REASONS, emptyUsage } from "../src/kernel/contracts.js";
import { createAuxGenerate } from "../src/auxmodel/generate.js";

/* ------------------------------------------------------------------ helpers */

async function collect(stream) {
  const events = [];
  for await (const event of stream) events.push(event);
  return events;
}

function scriptedAdapter(events) {
  const calls = [];
  return {
    calls,
    adapter: {
      async *stream(request) {
        calls.push(request);
        for (const event of events) yield event;
      },
    },
  };
}

const usageOf = (input) => ({ ...emptyUsage(), input, output: 2, totalPromptTokens: input, total: input + 2 });

const finishOf = (text, usage) => ({
  type: "finish",
  reason: STOP_REASONS.STOP,
  message: { role: "assistant", content: [{ type: "text", text }], stopReason: "stop", usage },
});

/* --------------------------------------------------------------- constants */

test("aux purpose 常量与 isAuxPurpose 规范化", () => {
  assert.deepEqual({ ...AUX_PURPOSES }, { TITLE: "title", SESSION_SUMMARY: "session_summary", REFLECTION: "reflection" });
  assert.equal(isAuxPurpose("title"), true);
  assert.equal(isAuxPurpose("Title"), true);
  assert.equal(isAuxPurpose("SESSION-Summary"), true); // 规范化后命中
  assert.equal(isAuxPurpose("reflection"), true);
  // 压缩的 summary 是内核上下文压缩用途，不是辅助 purpose。
  assert.equal(isAuxPurpose("summary"), false);
  assert.equal(isAuxPurpose("main"), false);
  assert.equal(isAuxPurpose(DEFAULT_PURPOSE), false);
  assert.equal(isAuxPurpose(""), false);
  assert.equal(isAuxPurpose(null), false);
  assert.equal(isAuxPurpose(42), false);
  assert.equal(normalizePurpose("Session Summary"), AUX_PURPOSES.SESSION_SUMMARY);
});

/* ------------------------------------------------------------ tool surface */

test("辅助 purpose 的请求转发时剥离工具面；main/summary 不受影响", async () => {
  const tools = [{ name: "bash", description: "", parameters: {} }];

  for (const purpose of Object.values(AUX_PURPOSES)) {
    const { adapter, calls } = scriptedAdapter([finishOf("t", usageOf(3))]);
    await collect(new ModelGateway({ adapter }).stream({ messages: [], purpose, tools }));
    assert.deepEqual(calls[0].tools, [], `${purpose} 请求不得携带工具面`);
    assert.ok(Array.isArray(calls[0].tools), "以空数组显式表达无工具");
  }

  // main 与 compaction 的 summary 保持原有行为：工具面原样转发。
  for (const purpose of [undefined, "main", "summary"]) {
    const { adapter, calls } = scriptedAdapter([finishOf("t", usageOf(3))]);
    await collect(new ModelGateway({ adapter }).stream({ messages: [], purpose, tools }));
    assert.equal(calls[0].tools, tools, `${purpose ?? "默认"} 的工具面原样转发`);
    assert.equal(calls[0].purpose, purpose === undefined ? "main" : purpose);
  }

  // 调用方的 request 对象本身不被修改。
  const caller = { messages: [], purpose: "title", tools };
  const { adapter } = scriptedAdapter([finishOf("t", usageOf(3))]);
  await collect(new ModelGateway({ adapter }).stream(caller));
  assert.equal(caller.tools, tools, "调用方请求保持不变");
  assert.equal(caller.purpose, "title");
});

/* ------------------------------------------------------------- generateOnce */

test("generateOnce：累积 text_delta、返回 finish 的文本/stopReason/usage（带 purpose 标）", async () => {
  const usage = usageOf(21);
  const { adapter } = scriptedAdapter([
    { type: "start", model: "aux-model" },
    { type: "text_delta", delta: "重连后" },
    { type: "text_delta", delta: "重复通知排查" },
    { type: "usage", usage: usageOf(20) },
    finishOf("重连后重复通知排查", usage),
  ]);
  const gateway = new ModelGateway({ adapter, defaultModelId: "aux-model" });
  const result = await gateway.generateOnce({ messages: [{ role: "user", content: "起标题" }], purpose: "title" });
  assert.equal(result.ok, true);
  assert.equal(result.text, "重连后重复通知排查");
  assert.equal(result.stopReason, "stop");
  assert.equal(result.usage.purpose, "title");
  assert.equal(result.usage.input, 21);
  assert.equal(result.model, "aux-model");
});

test("generateOnce：非流式 adapter（finish.message 内嵌文本）也能取到文本与 usage", async () => {
  const { adapter } = scriptedAdapter([finishOf("  会话回顾  ", usageOf(9))]);
  const gateway = new ModelGateway({ adapter });
  const result = await gateway.generateOnce({ messages: [], purpose: AUX_PURPOSES.SESSION_SUMMARY });
  assert.equal(result.ok, true);
  assert.equal(result.text, "会话回顾", "文本取自 finish.message 且已 trim");
  assert.equal(result.usage.purpose, AUX_PURPOSES.SESSION_SUMMARY);
});

test("generateOnce：错误流 → { ok:false, error, retryable }；流提前结束也有兜底", async () => {
  const { adapter } = scriptedAdapter([{ type: "error", message: "boom", retryable: true }]);
  const failed = await new ModelGateway({ adapter }).generateOnce({ messages: [], purpose: "reflection" });
  assert.equal(failed.ok, false);
  assert.equal(failed.error, "boom");
  assert.equal(failed.retryable, true);

  // 没有 finish/error 的异常流：stream() 的兜底错误事件透传给一次性调用方。
  const broken = {
    adapter: {
      async *stream() {
        yield { type: "text_delta", delta: "x" };
      },
    },
  };
  const ended = await new ModelGateway(broken).generateOnce({ messages: [] });
  assert.equal(ended.ok, false);
  assert.equal(ended.error, "model stream ended without finish");
  assert.equal(ended.retryable, true);

  // 编程错误仍然抛出（与 stream() 的输入校验一致）。
  await assert.rejects(new ModelGateway({ adapter: broken.adapter }).generateOnce({ messages: "no" }), TypeError);
  await assert.rejects(new ModelGateway({ adapter: broken.adapter }).generateOnce(null), TypeError);
});

test("generateOnce：abort 信号 → ok:false 且 code=aborted", async () => {
  const controller = new AbortController();
  const slow = {
    adapter: {
      async *stream() {
        yield { type: "text_delta", delta: "t" };
        await new Promise(() => {}); // 永不结束，靠中断释放
      },
    },
  };
  const gateway = new ModelGateway({ adapter: slow.adapter });
  const pending = gateway.generateOnce({ messages: [], purpose: "title", signal: controller.signal });
  controller.abort();
  const result = await pending;
  assert.equal(result.ok, false);
  assert.equal(result.code, "aborted");
});

/* ------------------------------------------------------- aux generate 适配 */

test("createAuxGenerate：未配置辅助模型 → 返回 null（零模型调用）；配置后请求带显式 modelId 与空工具", async () => {
  const { adapter, calls } = scriptedAdapter([finishOf("标题", usageOf(5))]);
  const gateway = new ModelGateway({ adapter, defaultModelId: "main-model" });

  // 未配置：null —— 调用方走本地回退，绝不静默用主模型。
  assert.equal(createAuxGenerate({ gateway, modelId: "" }), null);
  assert.equal(createAuxGenerate({ gateway, modelId: null }), null);
  assert.equal(createAuxGenerate({ gateway, modelId: "   " }), null);
  assert.equal(calls.length, 0);

  const generate = createAuxGenerate({ gateway, modelId: "aux-small" });
  assert.equal(typeof generate, "function");
  const result = await generate({
    purpose: AUX_PURPOSES.TITLE,
    system: "s",
    userContent: "帮我排查断线重连后重复通知",
    maxOutputTokens: 32,
  });
  assert.equal(result.ok, true);
  assert.equal(result.text, "标题");
  assert.equal(calls.length, 1);
  assert.equal(calls[0].modelId, "aux-small", "显式辅助模型，绝不用 gateway 默认主模型");
  assert.equal(calls[0].purpose, "title");
  assert.deepEqual(calls[0].tools, []);
  assert.equal(calls[0].messages.length, 1);
  assert.equal(calls[0].messages[0].content, "帮我排查断线重连后重复通知");
  assert.equal(calls[0].maxOutputTokens, 32);
  assert.equal(result.usage.purpose, "title");
  assert.throws(() => createAuxGenerate({ gateway: null, modelId: "x" }), TypeError);
  assert.throws(() => createAuxGenerate({ gateway: {}, modelId: "x" }), TypeError);
});
