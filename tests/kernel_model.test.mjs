import "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";

import { ModelGateway, createPiTransportAdapter } from "../src/kernel/model/index.js";
import { STOP_REASONS, emptyUsage } from "../src/kernel/contracts.js";

/* ------------------------------------------------------------------ helpers */

async function collect(stream) {
  const events = [];
  for await (const event of stream) events.push(event);
  return events;
}

/** A fake transport adapter that yields a fixed list of kernel events. */
function scriptedAdapter(events, { onRequest } = {}) {
  const calls = [];
  return {
    calls,
    adapter: {
      async *stream(request) {
        calls.push(request);
        if (onRequest) await onRequest(request);
        for (const event of events) yield event;
      },
    },
  };
}

function kernelFinishMessage(overrides = {}) {
  return {
    role: "assistant",
    content: [{ type: "text", text: "完成" }],
    stopReason: STOP_REASONS.STOP,
    usage: emptyUsage(),
    model: "model-x",
    ...overrides,
  };
}

const FAKE_MODEL = {
  id: "fake-model",
  name: "Fake Model",
  api: "openai-completions",
  provider: "fake",
  baseUrl: "http://127.0.0.1:1",
  input: ["text"],
  cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
  contextWindow: 128000,
  maxTokens: 4096,
  reasoning: true,
};

/** A fake pi ModelRuntime: records the call and replays pi events. */
function fakeRuntime(eventsOrFactory) {
  const calls = [];
  return {
    calls,
    runtime: {
      streamSimple(model, context, options) {
        calls.push({ model, context, options });
        const events = typeof eventsOrFactory === "function" ? eventsOrFactory(model, context, options) : eventsOrFactory;
        return (async function* replay() {
          for (const event of events) yield event;
        })();
      },
    },
  };
}

function piUsage({ input = 0, output = 0, cacheRead = 0, cacheWrite = 0, totalTokens, costTotal = 0, reasoning } = {}) {
  const usage = {
    input,
    output,
    cacheRead,
    cacheWrite,
    totalTokens: totalTokens ?? input + output + cacheRead + cacheWrite,
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: costTotal },
  };
  if (reasoning !== undefined) usage.reasoning = reasoning;
  return usage;
}

function piAssistantMessage({
  content = [],
  stopReason = "stop",
  usage = piUsage(),
  errorMessage,
  timestamp = 1700000000000,
} = {}) {
  const message = {
    role: "assistant",
    content,
    api: "openai-completions",
    provider: "fake",
    model: "fake-model",
    usage,
    stopReason,
    timestamp,
  };
  if (errorMessage !== undefined) message.errorMessage = errorMessage;
  return message;
}

/** createPiTransportAdapter wired to a fake catalog + fake runtime. */
function makeAdapter(eventsOrFactory, { defaultModel = "fake-model", models = { "fake-model": FAKE_MODEL } } = {}) {
  const { calls, runtime } = fakeRuntime(eventsOrFactory);
  const adapter = createPiTransportAdapter({
    runtime,
    resolveModel: (id) => models[id],
    defaultModel,
  });
  return { adapter, calls, runtime };
}

/* ================================================================ ModelGateway */

test("ModelGateway 按 adapter 原顺序透传事件，finish.message 就是权威消息", async () => {
  const message = kernelFinishMessage();
  const adapterEvents = [
    { type: "start", model: "model-x" },
    { type: "thinking_delta", delta: "想一下" },
    { type: "text_delta", delta: "你" },
    { type: "text_delta", delta: "好" },
    { type: "tool_call_start", id: "call_1", name: "read_file" },
    { type: "tool_call_delta", id: "call_1", delta: '{"path":"a.txt"}' },
    { type: "tool_call_end", id: "call_1", name: "read_file", args: { path: "a.txt" } },
    { type: "usage", usage: emptyUsage() },
    { type: "finish", reason: STOP_REASONS.STOP, message },
  ];
  const { adapter } = scriptedAdapter(adapterEvents);
  const gateway = new ModelGateway({ adapter, defaultModelId: "model-x" });

  const events = await collect(gateway.stream({ system: "s", messages: [{ role: "user", content: "hi" }] }));

  assert.deepEqual(events, adapterEvents);
  assert.equal(events.at(-1).type, "finish");
  assert.equal(events.at(-1).message, message, "finish.message 必须是 adapter 给出的同一个对象（权威消息）");
});

test("ModelGateway 用 defaultModelId 补全 modelId，且不改写调用方的请求对象", async () => {
  const finish = { type: "finish", reason: STOP_REASONS.STOP, message: kernelFinishMessage() };
  const { adapter, calls } = scriptedAdapter([finish]);
  const gateway = new ModelGateway({ adapter, defaultModelId: "fallback-model" });

  const requestWithoutId = { messages: [{ role: "user", content: "hi" }] };
  await collect(gateway.stream(requestWithoutId));
  assert.equal(calls[0].modelId, "fallback-model");
  assert.equal("modelId" in requestWithoutId, false, "不应改写调用方的 request");

  await collect(gateway.stream({ modelId: "explicit-model", messages: [] }));
  assert.equal(calls[1].modelId, "explicit-model");
  // 其它字段原样透传
  assert.deepEqual(calls[1].messages, []);
});

test("ModelGateway：adapter 结束但没发 finish/error → 补 error（retryable）", async () => {
  const { adapter } = scriptedAdapter([
    { type: "start", model: "model-x" },
    { type: "text_delta", delta: "半截" },
  ]);
  const gateway = new ModelGateway({ adapter });

  const events = await collect(gateway.stream({ messages: [] }));

  assert.deepEqual(events, [
    { type: "start", model: "model-x" },
    { type: "text_delta", delta: "半截" },
    { type: "error", message: "model stream ended without finish", retryable: true },
  ]);
});

test("ModelGateway：adapter 抛异常 → 单个 error 事件，不向外 throw", async () => {
  // 1) 生成器内部第一次 next() 就抛
  const throwsImmediately = {
    async *stream() {
      throw new Error("upstream exploded");
    },
  };
  let events = await collect(new ModelGateway({ adapter: throwsImmediately }).stream({ messages: [] }));
  assert.deepEqual(events, [{ type: "error", message: "upstream exploded", retryable: true }]);

  // 2) 已经产出事件后抛
  const throwsMidStream = {
    async *stream() {
      yield { type: "start", model: "model-x" };
      yield { type: "text_delta", delta: "ab" };
      throw new Error("连接已断开");
    },
  };
  events = await collect(new ModelGateway({ adapter: throwsMidStream }).stream({ messages: [] }));
  assert.deepEqual(events, [
    { type: "start", model: "model-x" },
    { type: "text_delta", delta: "ab" },
    { type: "error", message: "连接已断开", retryable: true },
  ]);

  // 3) stream 是普通函数，同步抛错
  const throwsSync = {
    stream() {
      throw new Error("adapter 崩溃");
    },
  };
  events = await collect(new ModelGateway({ adapter: throwsSync }).stream({ messages: [] }));
  assert.deepEqual(events, [{ type: "error", message: "adapter 崩溃", retryable: true }]);

  // 4) 携带 retryable: false 的错误原样保留
  const nonRetryable = {
    async *stream() {
      const err = new Error("余额不足");
      err.retryable = false;
      throw err;
    },
  };
  events = await collect(new ModelGateway({ adapter: nonRetryable }).stream({ messages: [] }));
  assert.deepEqual(events, [{ type: "error", message: "余额不足", retryable: false }]);
});

test("ModelGateway：AbortSignal 已取消 → 直接产出 aborted error，不调用 adapter", async () => {
  const { adapter, calls } = scriptedAdapter([{ type: "finish", reason: "stop", message: kernelFinishMessage() }]);
  const gateway = new ModelGateway({ adapter });
  const controller = new AbortController();
  controller.abort();

  const events = await collect(gateway.stream({ messages: [], signal: controller.signal }));

  assert.equal(calls.length, 0, "已取消的请求不应进入 adapter");
  assert.deepEqual(events, [{ type: "error", message: "aborted", retryable: false, code: "aborted" }]);
});

test("ModelGateway：流中途 abort → 丢弃后续事件并产出 aborted error", async () => {
  const controller = new AbortController();
  const aborting = {
    async *stream() {
      yield { type: "start", model: "model-x" };
      yield { type: "text_delta", delta: "第一段" };
      controller.abort();
      yield { type: "text_delta", delta: "第二段" };
      yield { type: "finish", reason: "stop", message: kernelFinishMessage() };
    },
  };
  const events = await collect(new ModelGateway({ adapter: aborting }).stream({ messages: [], signal: controller.signal }));

  assert.deepEqual(events, [
    { type: "start", model: "model-x" },
    { type: "text_delta", delta: "第一段" },
    { type: "error", message: "aborted", retryable: false, code: "aborted" },
  ]);
});

test("ModelGateway：finish 之后的多余事件被忽略", async () => {
  const finish = { type: "finish", reason: STOP_REASONS.STOP, message: kernelFinishMessage() };
  let adapterClosed = false;
  const chatty = {
    async *stream() {
      try {
        yield { type: "start", model: "model-x" };
        yield finish;
        yield { type: "text_delta", delta: "多余" };
        yield { type: "tool_call_end", id: "x", name: "y", args: {} };
        yield { type: "error", message: "多余的错误", retryable: true };
        yield { type: "finish", reason: STOP_REASONS.STOP, message: kernelFinishMessage() };
      } finally {
        adapterClosed = true;
      }
    },
  };
  const events = await collect(new ModelGateway({ adapter: chatty }).stream({ messages: [] }));

  assert.deepEqual(events, [{ type: "start", model: "model-x" }, finish]);
  assert.equal(adapterClosed, true, "提前终止时应关闭 adapter 的迭代器");
});

test("ModelGateway：error 之后不再产出任何事件", async () => {
  const errorEvent = { type: "error", message: "限流", retryable: true };
  const adapter = {
    async *stream() {
      yield { type: "start", model: "model-x" };
      yield errorEvent;
      yield { type: "finish", reason: STOP_REASONS.STOP, message: kernelFinishMessage() };
    },
  };
  const events = await collect(new ModelGateway({ adapter }).stream({ messages: [] }));

  assert.deepEqual(events, [{ type: "start", model: "model-x" }, errorEvent]);
});

test("ModelGateway：请求 / adapter 校验属于编程错误（throw）", async () => {
  const gateway = new ModelGateway({ adapter: { async *stream() {} } });

  await assert.rejects(() => collect(gateway.stream({ messages: "not-an-array" })), /request\.messages 必须是数组/);
  await assert.rejects(() => collect(gateway.stream(null)), /ModelRequest 必须是对象/);

  const broken = new ModelGateway({ adapter: {} });
  await assert.rejects(() => collect(broken.stream({ messages: [] })), /adapter\.stream 必须存在/);

  await assert.rejects(() => collect(new ModelGateway().stream({ messages: [] })), /adapter\.stream 必须存在/);
});

/* ==================================================== createPiTransportAdapter */

test("createPiTransportAdapter：pi 事件映射为 kernel 事件（text/thinking/toolcall/done）", async () => {
  const usage = piUsage({ input: 100, output: 20, cacheRead: 50, cacheWrite: 10, totalTokens: 180, costTotal: 0.012, reasoning: 4 });
  const partial = piAssistantMessage({ content: [] });
  const partialTool = piAssistantMessage({
    content: [
      { type: "text", text: "Hello" },
      { type: "thinking", thinking: "先看文件" },
      { type: "toolCall", id: "call_1", name: "read_file", arguments: {} },
    ],
  });
  const finalMessage = piAssistantMessage({
    content: [
      { type: "text", text: "Hello" },
      { type: "thinking", thinking: "先看文件" },
      { type: "toolCall", id: "call_1", name: "read_file", arguments: { path: "a.txt" } },
    ],
    stopReason: "toolUse",
    usage,
  });

  const piEvents = [
    { type: "start", partial },
    { type: "text_start", contentIndex: 0, partial },
    { type: "text_delta", contentIndex: 0, delta: "Hel", partial },
    { type: "text_delta", contentIndex: 0, delta: "lo", partial },
    { type: "text_end", contentIndex: 0, content: "Hello", partial },
    { type: "thinking_start", contentIndex: 1, partial },
    { type: "thinking_delta", contentIndex: 1, delta: "先看文件", partial },
    { type: "thinking_end", contentIndex: 1, content: "先看文件", partial },
    { type: "toolcall_start", contentIndex: 2, partial: partialTool },
    { type: "toolcall_delta", contentIndex: 2, delta: '{"path":"a.txt"}', partial: partialTool },
    {
      type: "toolcall_end",
      contentIndex: 2,
      toolCall: { type: "toolCall", id: "call_1", name: "read_file", arguments: { path: "a.txt" } },
      partial: partialTool,
    },
    { type: "done", reason: "toolUse", message: finalMessage },
  ];

  const { adapter, calls } = makeAdapter(piEvents);
  const events = await collect(adapter.stream({ modelId: "fake-model", messages: [{ role: "user", content: "读一下 a.txt" }] }));

  assert.equal(calls.length, 1);
  assert.equal(calls[0].model, FAKE_MODEL);

  assert.deepEqual(events, [
    { type: "start", model: "fake-model" },
    { type: "text_delta", delta: "Hel" },
    { type: "text_delta", delta: "lo" },
    { type: "thinking_delta", delta: "先看文件" },
    { type: "tool_call_start", id: "call_1", name: "read_file" },
    { type: "tool_call_delta", id: "call_1", delta: '{"path":"a.txt"}' },
    { type: "tool_call_end", id: "call_1", name: "read_file", args: { path: "a.txt" } },
    {
      type: "usage",
      usage: {
        input: 100,
        output: 20,
        cacheRead: 50,
        cacheMiss: 100,
        cacheWrite: 10,
        totalPromptTokens: 160,
        total: 180,
        cost: 0.012,
        cacheHitRatePct: 31.25,
        reasoning: 4,
      },
    },
    {
      type: "finish",
      reason: STOP_REASONS.TOOL_CALLS,
      message: {
        role: "assistant",
        content: [
          { type: "text", text: "Hello" },
          { type: "thinking", text: "先看文件" },
          { type: "tool_call", id: "call_1", name: "read_file", args: { path: "a.txt" } },
        ],
        stopReason: STOP_REASONS.TOOL_CALLS,
        usage: {
          input: 100,
          output: 20,
          cacheRead: 50,
          cacheMiss: 100,
          cacheWrite: 10,
          totalPromptTokens: 160,
          total: 180,
          cost: 0.012,
          cacheHitRatePct: 31.25,
          reasoning: 4,
        },
        model: "fake-model",
        timestamp: 1700000000000,
      },
    },
  ]);
});

test("createPiTransportAdapter：usage 换算（totalTokens 缺失时回退求和，无 cache 时命中率 0）", async () => {
  const noTotal = piUsage({ input: 10, output: 5, cacheRead: 0, cacheWrite: 0, totalTokens: 0 });
  const { adapter } = makeAdapter([
    { type: "start", partial: piAssistantMessage({ content: [] }) },
    {
      type: "done",
      reason: "stop",
      message: piAssistantMessage({ content: [{ type: "text", text: "ok" }], stopReason: "stop", usage: noTotal }),
    },
  ]);

  const events = await collect(adapter.stream({ modelId: "fake-model", messages: [] }));
  const usageEvent = events.find((event) => event.type === "usage");

  assert.deepEqual(usageEvent.usage, {
    input: 10,
    output: 5,
    cacheRead: 0,
    cacheMiss: 10,
    cacheWrite: 0,
    totalPromptTokens: 10,
    total: 15,
    cost: 0,
    cacheHitRatePct: 0,
    reasoning: 0,
  });
  assert.deepEqual(events.at(-1).message.usage, usageEvent.usage, "finish.message.usage 与 usage 事件一致");
});

test("createPiTransportAdapter：解析不到模型 → error 事件，且不调用 streamSimple", async () => {
  const { adapter, calls } = makeAdapter([{ type: "done", reason: "stop", message: piAssistantMessage() }]);

  const events = await collect(adapter.stream({ modelId: "nope-model", messages: [] }));

  assert.equal(calls.length, 0);
  assert.deepEqual(events, [{ type: "error", message: "no model available: nope-model", retryable: false }]);
});

test("createPiTransportAdapter：request 没有 modelId 时用 defaultModel 解析", async () => {
  const { adapter, calls } = makeAdapter(
    [{ type: "done", reason: "stop", message: piAssistantMessage({ content: [{ type: "text", text: "ok" }] }) }],
    { defaultModel: "fake-model" },
  );

  const events = await collect(adapter.stream({ messages: [] }));

  assert.equal(calls[0].model, FAKE_MODEL, "缺省模型应被解析并传给 streamSimple");
  assert.equal(events.at(-1).type, "finish");
});

test("createPiTransportAdapter：没有 defaultModel 也没有 modelId → no model available", async () => {
  const { adapter } = makeAdapter([], { defaultModel: "" });
  const events = await collect(adapter.stream({ messages: [] }));
  assert.deepEqual(events, [{ type: "error", message: "no model available: ", retryable: false }]);
});

test("createPiTransportAdapter：streamSimple 同步抛错被捕获为 error 事件", async () => {
  const runtime = {
    streamSimple() {
      throw new Error("缺少 API key：fake");
    },
  };
  const adapter = createPiTransportAdapter({ runtime, resolveModel: () => FAKE_MODEL, defaultModel: "fake-model" });

  const events = await collect(adapter.stream({ messages: [] }));

  assert.deepEqual(events, [{ type: "error", message: "缺少 API key：fake", retryable: false }]);
});

test("createPiTransportAdapter：pi error 事件 → error 事件（aborted 不可重试）", async () => {
  const aborted = makeAdapter([
    { type: "start", partial: piAssistantMessage({ content: [] }) },
    { type: "error", reason: "aborted", error: piAssistantMessage({ stopReason: "aborted" }) },
  ]);
  let events = await collect(aborted.adapter.stream({ modelId: "fake-model", messages: [] }));
  assert.deepEqual(events, [
    { type: "start", model: "fake-model" },
    { type: "error", message: "aborted", retryable: false },
  ]);

  const failed = makeAdapter([
    { type: "start", partial: piAssistantMessage({ content: [] }) },
    {
      type: "error",
      reason: "error",
      error: piAssistantMessage({ stopReason: "error", errorMessage: "upstream 500" }),
    },
  ]);
  events = await collect(failed.adapter.stream({ modelId: "fake-model", messages: [] }));
  assert.deepEqual(events, [
    { type: "start", model: "fake-model" },
    { type: "error", message: "upstream 500", retryable: true },
  ]);
});

test("createPiTransportAdapter：pi 流自身抛错 → error 事件", async () => {
  const runtime = {
    streamSimple() {
      return (async function* broken() {
        yield { type: "start", partial: piAssistantMessage({ content: [] }) };
        throw new Error("socket hang up");
      })();
    },
  };
  const adapter = createPiTransportAdapter({ runtime, resolveModel: () => FAKE_MODEL, defaultModel: "fake-model" });

  const events = await collect(adapter.stream({ messages: [] }));

  assert.deepEqual(events, [
    { type: "start", model: "fake-model" },
    { type: "error", message: "socket hang up", retryable: true },
  ]);
});

test("createPiTransportAdapter：toolcall id 未生成时用稳定占位 id，并在 toolcall_end 补齐最终 id", async () => {
  const partialNoId = piAssistantMessage({
    content: [{ type: "toolCall", id: "", name: "write_file", arguments: {} }],
  });
  const { adapter } = makeAdapter([
    { type: "start", partial: piAssistantMessage({ content: [] }) },
    { type: "toolcall_start", contentIndex: 0, partial: partialNoId },
    { type: "toolcall_delta", contentIndex: 0, delta: '{"path":', partial: partialNoId },
    { type: "toolcall_delta", contentIndex: 0, delta: '"a.txt"}', partial: partialNoId },
    {
      type: "toolcall_end",
      contentIndex: 0,
      toolCall: { type: "toolCall", id: "call_real", name: "write_file", arguments: { path: "a.txt" } },
      partial: partialNoId,
    },
    {
      type: "done",
      reason: "toolUse",
      message: piAssistantMessage({
        content: [{ type: "toolCall", id: "call_real", name: "write_file", arguments: { path: "a.txt" } }],
        stopReason: "toolUse",
      }),
    },
  ]);

  const events = await collect(adapter.stream({ modelId: "fake-model", messages: [] }));

  const start = events.find((event) => event.type === "tool_call_start");
  const deltas = events.filter((event) => event.type === "tool_call_delta");
  const ends = events.filter((event) => event.type === "tool_call_end");

  assert.equal(typeof start.id, "string");
  assert.ok(start.id.length > 0, "占位 id 不能为空");
  assert.equal(start.name, "write_file");
  assert.equal(deltas.length, 2);
  assert.deepEqual(deltas.map((event) => event.id), [start.id, start.id], "delta 必须沿用 start 的 id");

  assert.equal(ends.length, 2, "id 发生变化时要再发一次 tool_call_end");
  assert.equal(ends[0].id, start.id, "先用流式阶段的 id 收口");
  assert.equal(ends[1].id, "call_real", "最后一个 tool_call_end 携带最终 id");
  assert.deepEqual(ends.map((event) => event.args), [
    { path: "a.txt" },
    { path: "a.txt" },
  ]);
  assert.equal(events.at(-1).message.content[0].id, "call_real", "权威消息里的 id 是最终 id");
});

test("createPiTransportAdapter：toolcall_start 已给出 id 时只发一次 tool_call_end", async () => {
  const partialWithId = piAssistantMessage({
    content: [{ type: "toolCall", id: "call_7", name: "list_dir", arguments: {} }],
  });
  const { adapter } = makeAdapter([
    { type: "toolcall_start", contentIndex: 0, partial: partialWithId },
    {
      type: "toolcall_end",
      contentIndex: 0,
      toolCall: { type: "toolCall", id: "call_7", name: "list_dir", arguments: { path: "." } },
      partial: partialWithId,
    },
    {
      type: "done",
      reason: "toolUse",
      message: piAssistantMessage({
        content: [{ type: "toolCall", id: "call_7", name: "list_dir", arguments: { path: "." } }],
        stopReason: "toolUse",
      }),
    },
  ]);

  const events = await collect(adapter.stream({ modelId: "fake-model", messages: [] }));

  assert.deepEqual(
    events.filter((event) => event.type.startsWith("tool_call")),
    [
      { type: "tool_call_start", id: "call_7", name: "list_dir" },
      { type: "tool_call_end", id: "call_7", name: "list_dir", args: { path: "." } },
    ],
  );
});

test("createPiTransportAdapter：工具参数解析错误透传到 tool_call_end 与 finish.message", async () => {
  const brokenToolCall = {
    type: "toolCall",
    id: "call_bad",
    name: "run",
    arguments: {},
    argumentsError: "工具参数不是合法 JSON：Unexpected end of input",
  };
  const partial = piAssistantMessage({ content: [brokenToolCall] });
  const { adapter } = makeAdapter([
    { type: "toolcall_start", contentIndex: 0, partial },
    { type: "toolcall_end", contentIndex: 0, toolCall: brokenToolCall, partial },
    { type: "done", reason: "toolUse", message: piAssistantMessage({ content: [brokenToolCall], stopReason: "toolUse" }) },
  ]);

  const events = await collect(adapter.stream({ modelId: "fake-model", messages: [] }));

  const end = events.find((event) => event.type === "tool_call_end");
  assert.equal(end.id, "call_bad");
  assert.deepEqual(end.args, {});
  assert.equal(end.argumentsError, "工具参数不是合法 JSON：Unexpected end of input");

  const finish = events.at(-1);
  assert.equal(finish.type, "finish");
  assert.deepEqual(finish.message.content[0], {
    type: "tool_call",
    id: "call_bad",
    name: "run",
    args: {},
    argumentsError: "工具参数不是合法 JSON：Unexpected end of input",
  });
});

test("createPiTransportAdapter：未知 stopReason 映射为 unknown", async () => {
  const { adapter } = makeAdapter([
    {
      type: "done",
      reason: "deferred",
      message: piAssistantMessage({ content: [{ type: "text", text: "稍后继续" }], stopReason: "deferred" }),
    },
  ]);

  const events = await collect(adapter.stream({ modelId: "fake-model", messages: [] }));
  const finish = events.at(-1);
  assert.equal(finish.type, "finish");
  assert.equal(finish.reason, STOP_REASONS.UNKNOWN);
  assert.equal(finish.message.stopReason, STOP_REASONS.UNKNOWN);
});

test("createPiTransportAdapter：context 与 options 组装（含 history 三种消息 + 工具声明）", async () => {
  const controller = new AbortController();
  const { adapter, calls } = makeAdapter(
    [{ type: "done", reason: "stop", message: piAssistantMessage({ content: [{ type: "text", text: "ok" }] }) }],
  );

  const request = {
    modelId: "fake-model",
    system: "你是 AgentFusion",
    messages: [
      { role: "user", content: "读一下 a.txt", timestamp: 1000 },
      {
        role: "assistant",
        content: [
          { type: "thinking", text: "先看文件" },
          { type: "text", text: "我来读" },
          { type: "tool_call", id: "call_1", name: "read_file", args: { path: "a.txt" } },
        ],
        stopReason: STOP_REASONS.TOOL_CALLS,
        usage: {
          input: 100,
          output: 20,
          cacheRead: 50,
          cacheWrite: 10,
          totalPromptTokens: 160,
          total: 180,
          cost: 0.012,
          cacheHitRatePct: 31.25,
          reasoning: 4,
        },
        timestamp: 2000,
      },
      {
        role: "tool",
        toolCallId: "call_1",
        toolName: "read_file",
        content: [{ type: "text", text: "文件内容" }],
        isError: false,
        details: { lines: 3 },
        timestamp: 3000,
      },
    ],
    tools: [
      {
        name: "read_file",
        description: "读取文件",
        parameters: { type: "object", properties: { path: { type: "string" } }, required: ["path"] },
      },
    ],
    thinkingLevel: "high",
    maxOutputTokens: 512,
    sessionKey: "sess-1",
    signal: controller.signal,
  };

  await collect(adapter.stream(request));

  const { context, options } = calls[0];
  assert.equal(context.systemPrompt, "你是 AgentFusion");
  assert.deepEqual(context.tools, [request.tools[0]]);
  assert.deepEqual(context.messages[0], { role: "user", content: "读一下 a.txt", timestamp: 1000 });

  // assistant 占位字段来自解析出的 pi 模型
  const piAssistant = context.messages[1];
  assert.equal(piAssistant.role, "assistant");
  assert.equal(piAssistant.api, FAKE_MODEL.api);
  assert.equal(piAssistant.provider, FAKE_MODEL.provider);
  assert.equal(piAssistant.model, FAKE_MODEL.id);
  assert.equal(piAssistant.stopReason, "toolUse");
  assert.equal(piAssistant.timestamp, 2000);
  assert.deepEqual(piAssistant.content, [
    { type: "thinking", thinking: "先看文件" },
    { type: "text", text: "我来读" },
    { type: "toolCall", id: "call_1", name: "read_file", arguments: { path: "a.txt" } },
  ]);
  assert.deepEqual(piAssistant.usage, {
    input: 100,
    output: 20,
    cacheRead: 50,
    cacheWrite: 10,
    totalTokens: 180,
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0.012 },
    reasoning: 4,
  });

  const piToolResult = context.messages[2];
  assert.equal(piToolResult.role, "toolResult");
  assert.equal(piToolResult.toolCallId, "call_1");
  assert.equal(piToolResult.toolName, "read_file");
  assert.equal(piToolResult.isError, false);
  assert.deepEqual(piToolResult.content, [{ type: "text", text: "文件内容" }]);
  assert.deepEqual(piToolResult.details, { lines: 3 });
  assert.equal(piToolResult.timestamp, 3000);

  assert.deepEqual(options, {
    reasoning: "high",
    signal: controller.signal,
    maxTokens: 512,
    sessionId: "sess-1",
  });
});

test("createPiTransportAdapter：thinkingLevel=off 与未给的字段不进 options", async () => {
  const { adapter, calls } = makeAdapter([
    { type: "done", reason: "stop", message: piAssistantMessage({ content: [{ type: "text", text: "ok" }] }) },
  ]);

  await collect(
    adapter.stream({
      modelId: "fake-model",
      messages: [{ role: "user", content: "hi" }],
      tools: [],
      thinkingLevel: "off",
    }),
  );

  assert.deepEqual(calls[0].options, {});
  assert.deepEqual(calls[0].context.tools, []);
  assert.equal(calls[0].context.systemPrompt, "");

  await collect(adapter.stream({ modelId: "fake-model", messages: [{ role: "user", content: "hi" }] }));
  assert.deepEqual(calls[1].options, {});
});

test("ModelGateway + pi adapter：pi 流没有 done/error 时由网关补 error", async () => {
  const { adapter } = makeAdapter([
    { type: "start", partial: piAssistantMessage({ content: [] }) },
    { type: "text_delta", contentIndex: 0, delta: "半截", partial: piAssistantMessage({ content: [] }) },
  ]);
  const gateway = new ModelGateway({ adapter, defaultModelId: "fake-model" });

  const events = await collect(gateway.stream({ messages: [{ role: "user", content: "hi" }] }));

  assert.deepEqual(events, [
    { type: "start", model: "fake-model" },
    { type: "text_delta", delta: "半截" },
    { type: "error", message: "model stream ended without finish", retryable: true },
  ]);
});

test("ModelGateway + pi adapter：无模型报错原样透出，retryable=false", async () => {
  const { adapter } = makeAdapter([]);
  const gateway = new ModelGateway({ adapter, defaultModelId: "missing-model" });

  const events = await collect(gateway.stream({ messages: [] }));

  assert.deepEqual(events, [{ type: "error", message: "no model available: missing-model", retryable: false }]);
});

test("取消可打断不响应 signal 的流读取和清理", { timeout: 1500 }, async () => {
  const controller = new AbortController();
  let closed = false;
  const gateway = new ModelGateway({ adapter: {
    stream() {
      return {
        [Symbol.asyncIterator]() { return this; },
        next() {
          queueMicrotask(() => controller.abort());
          return new Promise(() => {});
        },
        return() {
          closed = true;
          return new Promise(() => {});
        },
      };
    },
  } });
  const events = await collect(gateway.stream({ messages: [], signal: controller.signal }));
  assert.equal(closed, true);
  assert.deepEqual(events.map((e) => e.code), ["aborted"]);
});
