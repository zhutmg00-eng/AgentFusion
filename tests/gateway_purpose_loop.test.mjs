/**
 * H-17 — ModelGateway `purpose` tag on requests and usage records.
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import { ModelGateway, normalizePurpose, DEFAULT_PURPOSE } from "../src/kernel/model/gateway.js";
import { STOP_REASONS, emptyUsage, sumUsage } from "../src/kernel/contracts.js";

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

/* ------------------------------------------------------------------- tests */

test("H-17 normalizePurpose：小写 snake_case、空/非字符串 → main、限长", () => {
  assert.equal(normalizePurpose("Summary"), "summary");
  assert.equal(normalizePurpose("  Title Generation "), "title_generation");
  assert.equal(normalizePurpose("skill-select.v2"), "skill_select_v2");
  assert.equal(normalizePurpose(""), DEFAULT_PURPOSE);
  assert.equal(normalizePurpose(undefined), DEFAULT_PURPOSE);
  assert.equal(normalizePurpose(42), DEFAULT_PURPOSE);
  assert.equal(normalizePurpose("x".repeat(100)).length, 40);
});

test("H-17 gateway：带 purpose 的请求 → usage 事件与 finish.message.usage 含 purpose；adapter 收到 purpose", async () => {
  const usage = usageOf(30);
  const finish = { type: "finish", reason: STOP_REASONS.STOP, message: { role: "assistant", content: [{ type: "text", text: "摘要" }], stopReason: "stop", usage } };
  const { adapter, calls } = scriptedAdapter([{ type: "usage", usage: usageOf(28) }, finish]);
  const gateway = new ModelGateway({ adapter, defaultModelId: "m" });

  const events = await collect(gateway.stream({ messages: [{ role: "user", content: "压缩" }], purpose: "summary" }));

  assert.equal(calls[0].purpose, "summary");
  assert.equal(events[0].type, "usage");
  assert.equal(events[0].usage.purpose, "summary");
  assert.equal(events[0].usage.input, 28);
  assert.equal(events[1].message.usage.purpose, "summary");
  assert.equal(events[1].message, finish.message, "finish.message 仍是 adapter 的同一个对象");
  assert.equal(usage.purpose, "summary");
});

test("H-17 gateway：不带 purpose 默认 main；onUsage 收到 { purpose, model, usage }；sink 抛错不影响流", async () => {
  const records = [];
  const finish = { type: "finish", reason: STOP_REASONS.STOP, message: { content: [], stopReason: "stop", usage: usageOf(5) } };
  const { adapter } = scriptedAdapter([finish]);
  const gateway = new ModelGateway({ adapter, defaultModelId: "model-x", onUsage: (r) => { records.push(r); throw new Error("sink boom"); } });

  const events = await collect(gateway.stream({ messages: [{ role: "user", content: "hi" }] }));
  assert.equal(events.length, 1);
  assert.equal(events[0].type, "finish");
  assert.equal(events[0].message.usage.purpose, "main");
  assert.equal(records.length, 1);
  assert.equal(records[0].purpose, "main");
  assert.equal(records[0].model, "model-x");
  assert.equal(records[0].usage.input, 5);
  assert.equal(records[0].request.messages.length, 1);
});

test("H-17 gateway：仅 usage 事件无 finish.usage 时也打标；streamFor 按位置传 purpose；frozen usage 不抛错", async () => {
  const { adapter, calls } = scriptedAdapter([
    { type: "usage", usage: usageOf(7) },
    { type: "finish", reason: STOP_REASONS.STOP, message: { content: [{ type: "text", text: "t" }], stopReason: "stop" } },
  ]);
  const gateway = new ModelGateway({ adapter });
  const events = await collect(gateway.streamFor("title", { messages: [{ role: "user", content: "起标题" }] }));
  assert.equal(calls[0].purpose, "title");
  assert.equal(events[0].usage.purpose, "title");
  assert.equal(events[1].message.usage.purpose, "title", "无 usage 的 finish 消息继承流上的 usage");
  assert.equal(events[1].message.usage.input, 7);

  // An explicit request.purpose wins over the positional one.
  const { adapter: a2, calls: c2 } = scriptedAdapter([{ type: "finish", reason: "stop", message: { content: [], stopReason: "stop" } }]);
  await collect(new ModelGateway({ adapter: a2 }).streamFor("summary", { messages: [], purpose: "Title" }));
  assert.equal(c2[0].purpose, "title");
  assert.throws(() => new ModelGateway({ adapter: a2 }).streamFor("summary", null), TypeError);

  // Frozen usage records are left untouched instead of throwing.
  const frozen = Object.freeze(usageOf(3));
  const { adapter: a3 } = scriptedAdapter([{ type: "usage", usage: frozen }]);
  const frozenEvents = await collect(new ModelGateway({ adapter: a3 }).stream({ messages: [], purpose: "summary" }));
  assert.equal(frozenEvents[0].usage, frozen);
  assert.equal(frozenEvents[0].usage.purpose, undefined);
});

test("H-17 gateway：purpose 不会污染 turn 累计 usage（sumUsage 忽略未知键）；错误流不打 usage 标", async () => {
  const total = sumUsage(null, { ...usageOf(10), purpose: "summary" });
  assert.equal(total.purpose, undefined);
  assert.equal(total.input, 10);

  const { adapter } = scriptedAdapter([{ type: "error", message: "boom", retryable: true }]);
  const events = await collect(new ModelGateway({ adapter }).stream({ messages: [], purpose: "summary" }));
  assert.equal(events[0].type, "error");
  assert.equal(events[0].purpose, undefined);
});
