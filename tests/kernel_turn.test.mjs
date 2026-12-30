import "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";

import { TurnRunner } from "../src/kernel/turn/index.js";
import { announcedNextStep } from "../src/kernel/turn/runner.js";
import { KERNEL_DEFAULTS } from "../src/kernel/contracts.js";
import { ToolExecutor, ToolRegistry } from "../src/kernel/tools/index.js";
import { createKernelGuards } from "../src/kernel/guards/index.js";

/* ------------------------------------------------------------------ fakes */

/** Minimal KernelSession stand-in: append-only message entries. */
function createSession({ id = "ks_test", modelId = "test-model", cwd = "/work" } = {}) {
  const entries = [];
  return {
    id,
    modelId,
    cwd,
    entries,
    appendMessage(message) {
      const entry = {
        seq: entries.length + 1,
        sessionId: id,
        entryId: `e${entries.length + 1}`,
        parentId: entries.length ? entries[entries.length - 1].entryId : null,
        kind: "message",
        payload: { message: JSON.parse(JSON.stringify(message)) },
        createdAt: new Date().toISOString(),
      };
      entries.push(entry);
      return entry;
    },
    messagesForModel() {
      return entries.filter((entry) => entry.kind === "message").map((entry) => entry.payload.message);
    },
    get leafEntryId() {
      return entries.length ? entries[entries.length - 1].entryId : null;
    },
  };
}

/**
 * Scripted ModelGateway stand-in. `scripts[i]` is the event list of the i-th
 * call; a function entry is awaited in place (used to steer / abort mid-stream).
 */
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

/** ToolExecutor stand-in: routes each call to a handler by name. */
function createTools(handlers = {}) {
  const batches = [];
  return {
    batches,
    async executeBatch(calls, options = {}) {
      batches.push({ calls, options });
      const out = [];
      for (const call of calls) {
        const handler = handlers[call.name];
        if (typeof handler === "function") {
          const returned = await handler(call.args, { ...options, call });
          if (typeof returned === "string") {
            out.push({
              toolCallId: call.id,
              toolName: call.name,
              content: [{ type: "text", text: returned }],
              isError: false,
              durationMs: 5,
            });
          } else {
            out.push({
              toolCallId: call.id,
              toolName: call.name,
              content: returned?.content ?? [],
              isError: returned?.isError === true,
              details: returned?.details,
              durationMs: returned?.durationMs ?? 5,
            });
          }
        } else {
          out.push({
            toolCallId: call.id,
            toolName: call.name,
            content: [{ type: "text", text: `未知工具：${call.name}` }],
            isError: true,
            durationMs: 0,
          });
        }
      }
      return out;
    },
  };
}

/* ---------------------------------------------------------------- builders */

const textBlock = (text) => ({ type: "text", text });
const toolCallBlock = (id, name, args = {}) => ({ type: "tool_call", id, name, args });
const assistantMessage = (content, stopReason = "stop", usage) => ({
  role: "assistant",
  content,
  stopReason,
  ...(usage ? { usage } : {}),
});
const finishEvent = (message) => ({ type: "finish", reason: message.stopReason, message });
const errorEvent = (message, retryable) => ({ type: "error", message, retryable });

/** A one-step script that streams `text` and finishes with it. */
function textStep(text, { stopReason = "stop", usage } = {}) {
  return [
    { type: "text_delta", delta: text },
    finishEvent(assistantMessage([textBlock(text)], stopReason, usage)),
  ];
}

/** TurnRunner with a no-op sleep (no real backoff in tests). */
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

/* ------------------------------------------------------------------ tests */

test("单步纯文本：事件、session 与 TurnResult 字段", async () => {
  const usage1 = {
    input: 10,
    output: 5,
    cacheRead: 0,
    cacheWrite: 0,
    cacheMiss: 10,
    totalPromptTokens: 10,
    total: 15,
    cost: 0.01,
    cacheHitRatePct: 0,
    reasoning: 0,
  };
  const session = createSession();
  const gateway = createGateway([textStep("你好，我是助手。", { usage: usage1 })]);
  const tools = createTools();
  const { runner, sleeps } = createRunner(session, gateway, tools);

  const events = [];
  const result = await runner.run({ input: "你好", onEvent: (event) => events.push(event) });

  assert.equal(result.text, "你好，我是助手。");
  assert.deepEqual(result.segments, ["你好，我是助手。"]);
  assert.equal(result.aborted, false);
  assert.equal(result.error, null);
  assert.equal(result.steps, 1);
  assert.equal(result.model, "test-model");
  assert.equal(result.ms, 0);
  assert.deepEqual(result.telemetry, {});
  assert.deepEqual(result.toolsUsed, []);
  assert.deepEqual(result.toolCalls, []);
  assert.equal(result.usage.input, 10);
  assert.equal(result.usage.output, 5);
  assert.equal(result.usage.total, 15);
  assert.deepEqual(result.usageRaw, usage1);
  assert.deepEqual(sleeps, []);

  assert.deepEqual(events.map((event) => event.type), ["start", "text_delta", "text_segment", "usage_sample"]);
  assert.deepEqual(events[0], { type: "start", model: "test-model" });
  assert.deepEqual(events[1], { type: "text_delta", delta: "你好，我是助手。" });
  assert.equal(events[3].model, "test-model");
  assert.equal(events[3].usage.input, 10);

  assert.equal(session.entries.length, 2);
  assert.equal(session.entries[0].kind, "message");
  assert.deepEqual(session.entries[0].payload.message, { role: "user", content: "你好", timestamp: 1000 });
  assert.equal(session.entries[1].payload.message.role, "assistant");
  assert.deepEqual(session.entries[1].payload.message.content, [textBlock("你好，我是助手。")]);
  assert.equal(session.entries[1].payload.message.stopReason, "stop");
  assert.equal(session.entries[1].payload.message.model, "test-model");

  // toolSpecs / systemPrompt reach the gateway, modelId defaults to session.modelId
  assert.equal(gateway.calls.length, 1);
  assert.equal(gateway.calls[0].modelId, "test-model");
  assert.deepEqual(gateway.calls[0].tools, []);
  assert.deepEqual(gateway.calls[0].messages, [{ role: "user", content: "你好", timestamp: 1000 }]);
  assert.equal(runner.isRunning, false);
});

test("多步：assistant tool_call → tool message → 下一步纯文本", async () => {
  const session = createSession({ cwd: "/repo" });
  const gateway = createGateway([
    [
      { type: "text_delta", delta: "查一下文件。" },
      { type: "tool_call_start", id: "call_1", name: "read_file" },
      { type: "tool_call_end", id: "call_1", name: "read_file", args: { path: "a.txt" } },
      finishEvent(
        assistantMessage(
          [textBlock("查一下文件。"), toolCallBlock("call_1", "read_file", { path: "a.txt" })],
          "tool_calls",
        ),
      ),
    ],
    textStep("文件里有 42。"),
  ]);
  const tools = createTools({ read_file: async (args) => `content of ${args.path}: 42` });
  const { runner } = createRunner(session, gateway, tools, {
    toolSpecs: () => [{ name: "read_file", description: "读取文件", parameters: { type: "object", properties: {} } }],
    systemPrompt: "你是测试助手。",
  });

  const events = [];
  const result = await runner.run({ input: "读一下 a.txt", onEvent: (event) => events.push(event) });

  assert.equal(result.error, null);
  assert.equal(result.aborted, false);
  assert.equal(result.steps, 2);
  assert.equal(result.text, "查一下文件。\n\n文件里有 42。");
  assert.deepEqual(result.segments, ["查一下文件。", "文件里有 42。"]);
  assert.deepEqual(result.toolsUsed, ["read_file"]);

  // tool_update forwarded from tool_call_end
  const updates = record(events, "tool_update");
  assert.ok(updates.some((event) => event.tool === "read_file" && event.toolCallId === "call_1"
    && event.args && event.args.path === "a.txt"));

  // tool_start / tool_end
  const starts = record(events, "tool_start");
  assert.deepEqual(starts, [{ type: "tool_start", tool: "read_file", args: { path: "a.txt" }, toolCallId: "call_1" }]);
  const ends = record(events, "tool_end");
  assert.equal(ends.length, 1);
  assert.equal(ends[0].tool, "read_file");
  assert.equal(ends[0].toolCallId, "call_1");
  assert.equal(ends[0].error, false);
  assert.equal(ends[0].ms, 5);
  assert.equal(ends[0].result, "content of a.txt: 42");

  // TurnToolCallRecord
  assert.equal(result.toolCalls.length, 1);
  const call = result.toolCalls[0];
  assert.equal(call.tool_call_id, "call_1");
  assert.equal(call.name, "read_file");
  assert.deepEqual(call.args, { path: "a.txt" });
  assert.equal(call.args_preview, '{"path":"a.txt"}');
  assert.equal(call.ok, true);
  assert.equal(call.ms, 5);
  assert.equal(call.started_at, 1000);
  assert.equal(call.result_summary, "content of a.txt: 42");

  // session entry sequence: user, assistant, tool, assistant
  const kinds = session.entries.map((entry) => entry.payload.message.role);
  assert.deepEqual(kinds, ["user", "assistant", "tool", "assistant"]);
  const toolMessage = session.entries[2].payload.message;
  assert.equal(toolMessage.toolCallId, "call_1");
  assert.equal(toolMessage.toolName, "read_file");
  assert.equal(toolMessage.isError, false);
  assert.deepEqual(toolMessage.content, [textBlock("content of a.txt: 42")]);
  assert.equal(toolMessage.timestamp, 1000);

  // the tool message is visible to the next model call
  assert.equal(gateway.calls.length, 2);
  assert.equal(gateway.calls[1].messages.length, 3);
  assert.equal(gateway.calls[1].messages[2].role, "tool");
  assert.equal(gateway.calls[0].system, "你是测试助手。");
  assert.equal(gateway.calls[0].tools.length, 1);

  // executor receives the kernel tool context
  assert.equal(tools.batches.length, 1);
  assert.deepEqual(tools.batches[0].calls, [{ id: "call_1", name: "read_file", args: { path: "a.txt" } }]);
  assert.equal(tools.batches[0].options.context.sessionId, "ks_test");
  assert.equal(tools.batches[0].options.context.cwd, "/repo");
  assert.match(tools.batches[0].options.context.turnId, /^turn_/);
  assert.ok(tools.batches[0].options.signal instanceof AbortSignal);
});

test("统计：usage 跨步累加，usageRaw 取最后一步", async () => {
  const usage1 = {
    input: 10,
    output: 5,
    cacheRead: 0,
    cacheWrite: 0,
    cacheMiss: 10,
    totalPromptTokens: 10,
    total: 15,
    cost: 0.01,
    cacheHitRatePct: 0,
    reasoning: 0,
  };
  const usage2 = {
    input: 20,
    output: 7,
    cacheRead: 0,
    cacheWrite: 0,
    cacheMiss: 20,
    totalPromptTokens: 20,
    total: 27,
    cost: 0.02,
    cacheHitRatePct: 0,
    reasoning: 3,
  };
  const session = createSession();
  const gateway = createGateway([
    [
      finishEvent(assistantMessage([toolCallBlock("call_1", "ping", {})], "tool_calls", usage1)),
    ],
    textStep("完成。", { usage: usage2 }),
  ]);
  const tools = createTools({ ping: async () => "pong" });
  const { runner } = createRunner(session, gateway, tools);

  const events = [];
  const result = await runner.run({ input: "ping 一下", onEvent: (event) => events.push(event) });

  assert.equal(result.usage.input, 30);
  assert.equal(result.usage.output, 12);
  assert.equal(result.usage.totalPromptTokens, 30);
  assert.equal(result.usage.total, 42);
  assert.equal(result.usage.reasoning, 3);
  assert.ok(Math.abs(result.usage.cost - 0.03) < 1e-9);
  assert.deepEqual(result.usageRaw, usage2);

  const samples = record(events, "usage_sample");
  assert.equal(samples.length, 2);
  assert.equal(samples[0].usage.input, 10);
  assert.equal(samples[1].usage.input, 30, "usage_sample reports the running turn total");
  assert.equal(samples[1].model, "test-model");
  assert.deepEqual(result.toolsUsed, ["ping"]);
  assert.deepEqual(result.segments, ["完成。"]);
});

test("finish 没有 usage 时用流里的 usage 事件补", async () => {
  const session = createSession();
  const streamed = { input: 7, output: 2, totalPromptTokens: 7, total: 9, cost: 0, cacheHitRatePct: 0 };
  const gateway = createGateway([[
    { type: "text_delta", delta: "只有流式 usage。" },
    { type: "usage", usage: streamed },
    finishEvent(assistantMessage([textBlock("只有流式 usage。")], "stop")),
  ]]);
  const { runner } = createRunner(session, gateway, createTools());

  const result = await runner.run({ input: "hi" });
  assert.equal(result.usage.input, 7);
  assert.equal(result.usage.output, 2);
  assert.equal(session.entries[1].payload.message.usage.input, 7);
});

test("thinking_delta 事件转发且不进入 text_segment", async () => {
  const session = createSession();
  const gateway = createGateway([[
    { type: "thinking_delta", delta: "先想一想…" },
    { type: "text_delta", delta: "答案。" },
    finishEvent(assistantMessage([{ type: "thinking", text: "先想一想…" }, textBlock("答案。")], "stop")),
  ]]);
  const { runner } = createRunner(session, gateway, createTools());

  const events = [];
  const result = await runner.run({ input: "问题", onEvent: (event) => events.push(event) });

  assert.deepEqual(record(events, "thinking_delta"), [{ type: "thinking_delta", delta: "先想一想…" }]);
  assert.deepEqual(record(events, "text_segment"), [{ type: "text_segment", text: "答案。" }]);
  assert.equal(result.text, "答案。");
  assert.equal(result.error, null);
});

test("length 截断自动续推，达到 maxAutoContinue 后停止", async () => {
  const session = createSession();
  const gateway = createGateway([
    textStep("前半段", { stopReason: "length" }),
    textStep("中段", { stopReason: "length" }),
    textStep("尾段", { stopReason: "length" }),
  ]);
  const { runner } = createRunner(session, gateway, createTools(), { maxAutoContinue: 2 });

  const result = await runner.run({ input: "写长文" });

  assert.match(result.error, /截断.*未完成/);
  assert.equal(result.steps, 3);
  assert.equal(result.text, "前半段\n\n中段\n\n尾段");
  assert.equal(gateway.calls.length, 3);

  const roles = session.entries.map((entry) => entry.payload.message.role);
  assert.deepEqual(roles, ["user", "assistant", "user", "assistant", "user", "assistant"]);
  for (const index of [2, 4]) {
    const message = session.entries[index].payload.message;
    assert.equal(message.content, "请从上次中断处继续。");
    assert.equal(message.synthetic, true);
  }
});

test("announced-next-step nudge 与上限", async () => {
  const session = createSession();
  const gateway = createGateway([
    textStep("我先看一下文件："),
    textStep("我这就去查："),
    textStep("马上开始："),
  ]);
  const { runner } = createRunner(session, gateway, createTools(), { maxAnnouncedContinues: 2 });

  const events = [];
  const result = await runner.run({ input: "帮我查一下", onEvent: (event) => events.push(event) });

  assert.equal(result.error, null);
  assert.equal(result.steps, 3);
  assert.equal(gateway.calls.length, 3);

  const roles = session.entries.map((entry) => entry.payload.message.role);
  assert.deepEqual(roles, ["user", "assistant", "user", "assistant", "user", "assistant"]);
  for (const index of [2, 4]) {
    const message = session.entries[index].payload.message;
    assert.equal(
      message.content,
      "你的消息宣布了下一步，但没有调用工具，所以那一步没有发生。现在用工具把它执行；如果确实没有剩余工作，用一句话说明。",
    );
    assert.equal(message.synthetic, true);
  }
  assert.equal(record(events, "text_segment").length, 3);
});

test("announced nudge 之后调用工具即可正常收尾", async () => {
  const session = createSession();
  const gateway = createGateway([
    textStep("我先看一下目录："),
    [
      finishEvent(assistantMessage([toolCallBlock("call_1", "list_dir", {})], "tool_calls")),
    ],
    textStep("目录里只有 a.txt。"),
  ]);
  const tools = createTools({ list_dir: async () => "a.txt" });
  const { runner } = createRunner(session, gateway, tools, { maxAnnouncedContinues: 3 });

  const result = await runner.run({ input: "看看目录" });

  assert.equal(result.error, null);
  assert.equal(result.steps, 3);
  assert.deepEqual(result.toolsUsed, ["list_dir"]);
  assert.equal(
    session.entries.map((entry) => entry.payload.message.role).join(","),
    "user,assistant,user,assistant,tool,assistant",
  );
});

test("announcedNextStep 判定表", () => {
  // 正向：宣布下一步
  assert.equal(announcedNextStep("我先看一下文件："), true);
  assert.equal(announcedNextStep("我先看一下文件:  "), true);
  assert.equal(announcedNextStep("好的，我这就去查。"), true);
  assert.equal(announcedNextStep("让我检查一下日志。"), true);
  assert.equal(announcedNextStep("正在读取配置。"), true);
  assert.equal(announcedNextStep("稍等。"), true);
  assert.equal(announcedNextStep("Let me check the file."), true);
  assert.equal(announcedNextStep("I'll run the tests now."), true);
  assert.equal(announcedNextStep("好的，我先看看日志。"), true);

  // 反向：条件句 / 问句 / 收尾语 / 普通陈述
  assert.equal(announcedNextStep("如果你愿意的话："), false);
  assert.equal(announcedNextStep("要不要我继续："), false);
  assert.equal(announcedNextStep("Should I continue: "), false);
  assert.equal(announcedNextStep("我先看一下文件？"), false);
  assert.equal(announcedNextStep("我先看一下文件？然后再说。"), false);
  assert.equal(announcedNextStep("让我知道结果。"), false);
  assert.equal(announcedNextStep("我先这样，等你回来。"), false);
  assert.equal(announcedNextStep("先到这。"), false);
  assert.equal(announcedNextStep("我会一直盯着日志。"), false);
  assert.equal(announcedNextStep("全部完成了。"), false);
  // 没有主语（我/让我）的分句不算宣布下一步
  assert.equal(announcedNextStep("好的，先看看日志。"), false);
  assert.equal(announcedNextStep("文件里是 42。"), false);
  assert.equal(announcedNextStep(""), false);
  assert.equal(announcedNextStep(null), false);
});

test("瞬时错误重试成功：不写半截 assistant，sleep 用注入值", async () => {
  const session = createSession();
  const gateway = createGateway([
    [errorEvent("上游 529", true)],
    textStep("重试后成功。"),
  ]);
  const tools = createTools();
  const { runner, sleeps } = createRunner(session, gateway, tools, { maxRetries: 2, retryDelayMs: 10 });

  const events = [];
  const result = await runner.run({ input: "问个问题", onEvent: (event) => events.push(event) });

  assert.equal(result.error, null);
  assert.equal(result.steps, 1);
  assert.equal(result.text, "重试后成功。");
  assert.deepEqual(sleeps, [10]);
  assert.deepEqual(record(events, "retry"), [{ type: "retry", attempt: 1, maxAttempts: 2, error: "上游 529" }]);
  assert.deepEqual(session.entries.map((entry) => entry.payload.message.role), ["user", "assistant"]);
  assert.equal(gateway.calls.length, 2);
});

test("超过 maxRetries 失败：返回 error、steps 归零、不写 assistant", async () => {
  const session = createSession();
  const gateway = createGateway([
    [errorEvent("上游 529", true)],
    [errorEvent("上游 529", true)],
    [errorEvent("上游 529", true)],
  ]);
  const { runner, sleeps } = createRunner(session, gateway, createTools(), { maxRetries: 2, retryDelayMs: 10 });

  const events = [];
  const result = await runner.run({ input: "问个问题", onEvent: (event) => events.push(event) });

  assert.equal(result.error, "上游 529");
  assert.equal(result.steps, 0);
  assert.equal(result.aborted, false);
  assert.equal(result.text, "");
  assert.deepEqual(sleeps, [10, 20]);
  assert.equal(record(events, "retry").length, 2);
  assert.deepEqual(record(events, "retry").map((event) => event.attempt), [1, 2]);
  assert.equal(gateway.calls.length, 3);
  assert.deepEqual(session.entries.map((entry) => entry.payload.message.role), ["user"]);
});

test("已产出内容后遇到错误不重试", async () => {
  const session = createSession();
  const gateway = createGateway([
    [
      { type: "text_delta", delta: "半句" },
      errorEvent("连接中断", true),
    ],
  ]);
  const { runner, sleeps } = createRunner(session, gateway, createTools(), { maxRetries: 2, retryDelayMs: 10 });

  const events = [];
  const result = await runner.run({ input: "说话", onEvent: (event) => events.push(event) });

  assert.equal(result.error, "连接中断");
  assert.deepEqual(sleeps, []);
  assert.equal(record(events, "retry").length, 0);
  assert.equal(result.text, "半句", "text falls back to the streamed deltas");
  assert.deepEqual(session.entries.map((entry) => entry.payload.message.role), ["user"]);
});

test("中止（流中）：abort() 停止流，保留已累积文本，不写 assistant", async () => {
  const session = createSession();
  let runner;
  const gateway = createGateway([[
    { type: "text_delta", delta: "前半" },
    () => {
      assert.equal(runner.isRunning, true);
      assert.equal(runner.abort("用户取消"), true);
      assert.equal(runner.isRunning, true, "still unwinding until the turn returns");
    },
    { type: "text_delta", delta: "后半" },
    finishEvent(assistantMessage([textBlock("前半后半")], "stop")),
  ]]);
  const tools = createTools();
  const created = createRunner(session, gateway, tools);
  runner = created.runner;

  const events = [];
  const result = await runner.run({ input: "开始", onEvent: (event) => events.push(event) });

  assert.equal(result.aborted, true);
  assert.equal(result.error, "用户取消");
  assert.equal(result.steps, 0);
  assert.equal(result.text, "前半");
  assert.deepEqual(result.segments, []);
  assert.deepEqual(session.entries.map((entry) => entry.payload.message.role), ["user"]);
  assert.equal(gateway.calls.length, 1);
  assert.equal(runner.isRunning, false);
  // the delta yielded after the abort is never processed
  assert.deepEqual(record(events, "text_delta"), [{ type: "text_delta", delta: "前半" }]);
});

test("中止（外部 signal）：aborted 为 true 且 error 记录中止原因", async () => {
  const session = createSession();
  const ac = new AbortController();
  const gateway = createGateway([[
    { type: "text_delta", delta: "开头" },
    () => ac.abort("外部取消"),
    { type: "text_delta", delta: "不该出现" },
  ]]);
  const { runner } = createRunner(session, gateway, createTools());

  const result = await runner.run({ input: "开始", signal: ac.signal });

  assert.equal(result.aborted, true);
  assert.equal(result.error, "外部取消");
  assert.equal(result.text, "开头");
  assert.deepEqual(session.entries.map((entry) => entry.payload.message.role), ["user"]);
});

test("中止（工具中）：工具结果写回后停止，不再进入下一步", async () => {
  const session = createSession();
  let runner;
  const gateway = createGateway([[
    finishEvent(assistantMessage([toolCallBlock("call_1", "slow", {})], "tool_calls")),
  ]]);
  const tools = createTools({
    slow: async () => {
      assert.equal(runner.abort("工具期间取消"), true);
      return "做完了一半";
    },
  });
  const created = createRunner(session, gateway, tools);
  runner = created.runner;

  const result = await runner.run({ input: "跑个慢工具" });

  assert.equal(result.aborted, true);
  assert.equal(result.error, "工具期间取消");
  assert.equal(result.steps, 1);
  assert.equal(gateway.calls.length, 1, "no further model call after the abort");
  assert.deepEqual(session.entries.map((entry) => entry.payload.message.role), ["user", "assistant", "tool"]);
  assert.equal(session.entries[2].payload.message.isError, false);
  assert.deepEqual(result.toolsUsed, ["slow"]);
});

test("abort() 与 steer() 在未运行时返回 false", () => {
  const session = createSession();
  const { runner } = createRunner(session, createGateway([textStep("x")]), createTools());
  assert.equal(runner.isRunning, false);
  assert.equal(runner.abort(), false);
  assert.equal(runner.steer("插一句"), false);
});

test("maxSteps 用尽：error === \"max_steps\"", async () => {
  const session = createSession();
  const gateway = createGateway([
    [finishEvent(assistantMessage([toolCallBlock("call_1", "step", { n: 1 })], "tool_calls"))],
    [finishEvent(assistantMessage([toolCallBlock("call_2", "step", { n: 2 })], "tool_calls"))],
  ]);
  const tools = createTools({ step: async (args) => `step ${args.n} ok` });
  const { runner } = createRunner(session, gateway, tools, { maxSteps: 2 });

  const result = await runner.run({ input: "一直做" });

  assert.equal(result.error, "max_steps");
  assert.equal(result.aborted, false);
  assert.equal(result.steps, 2);
  assert.equal(gateway.calls.length, 2);
  assert.deepEqual(
    session.entries.map((entry) => entry.payload.message.role),
    ["user", "assistant", "tool", "assistant", "tool"],
  );
});

test("steer：在工具结果写回后、下一次模型调用前折入", async () => {
  const session = createSession();
  let runner;
  const gateway = createGateway([
    [finishEvent(assistantMessage([toolCallBlock("call_1", "work", {})], "tool_calls"))],
    textStep("按补充要求做完了。"),
  ]);
  const tools = createTools({
    work: async () => {
      assert.equal(runner.steer("顺便看看 B"), true);
      assert.equal(runner.steer("还有 C"), true);
      return "A 完成";
    },
  });
  const created = createRunner(session, gateway, tools);
  runner = created.runner;

  const events = [];
  const result = await runner.run({ input: "做 A", onEvent: (event) => events.push(event) });

  assert.equal(result.error, null);
  assert.equal(result.steps, 2);
  assert.deepEqual(
    session.entries.map((entry) => entry.payload.message.role),
    ["user", "assistant", "tool", "user", "user", "assistant"],
  );
  assert.equal(session.entries[3].payload.message.content, "顺便看看 B");
  assert.equal(session.entries[3].payload.message.synthetic, true);
  assert.equal(session.entries[4].payload.message.content, "还有 C");
  assert.equal(session.entries[4].payload.message.synthetic, true);

  assert.deepEqual(record(events, "steered"), [
    { type: "steered", text: "顺便看看 B" },
    { type: "steered", text: "还有 C" },
  ]);
  // events order: tool_end → steered → next step's text_delta
  const types = events.map((event) => event.type);
  const toolEndIndex = types.indexOf("tool_end");
  const steeredIndex = types.indexOf("steered");
  const lastDeltaIndex = types.lastIndexOf("text_delta");
  assert.ok(toolEndIndex < steeredIndex && steeredIndex < lastDeltaIndex, `unexpected order: ${types.join(",")}`);

  // steering is in the history handed to the next model call
  const secondCall = gateway.calls[1].messages;
  assert.equal(secondCall.length, 5);
  assert.equal(secondCall[3].content, "顺便看看 B");
  assert.equal(secondCall[4].content, "还有 C");
  assert.equal(session.entries.filter((entry) => entry.kind === "message").length, 6, "no extra steering entries");
});

test("未知 stopReason：正常结束，不触发续推", async () => {
  const session = createSession();
  const gateway = createGateway([textStep("我先看一下文件：", { stopReason: "unknown" })]);
  const { runner } = createRunner(session, gateway, createTools(), { maxAnnouncedContinues: 4 });

  const result = await runner.run({ input: "开始" });

  assert.equal(result.error, null);
  assert.equal(result.steps, 1);
  assert.equal(gateway.calls.length, 1);
  assert.equal(result.text, "我先看一下文件：");
  assert.deepEqual(session.entries.map((entry) => entry.payload.message.role), ["user", "assistant"]);
});

test("空响应：error 非空且不写入空 assistant 消息", async () => {
  const session = createSession();
  const gateway = createGateway([
    [finishEvent(assistantMessage([], "stop"))],
  ]);
  const { runner } = createRunner(session, gateway, createTools());

  const result = await runner.run({ input: "说点什么" });

  assert.equal(result.error, "模型返回了空响应");
  assert.equal(result.steps, 0);
  assert.equal(result.aborted, false);
  assert.equal(result.text, "");
  assert.deepEqual(session.entries.map((entry) => entry.payload.message.role), ["user"]);
});

test("空白文本同样视为空响应", async () => {
  const session = createSession();
  const gateway = createGateway([[finishEvent(assistantMessage([textBlock("   ")], "stop"))]]);
  const { runner } = createRunner(session, gateway, createTools());

  const result = await runner.run({ input: "说点什么" });
  assert.equal(result.error, "模型返回了空响应");
  assert.equal(result.steps, 0);
});

test("onEvent 抛错被吞掉，不影响回合", async () => {
  const session = createSession();
  const gateway = createGateway([textStep("照常完成。")]);
  const { runner } = createRunner(session, gateway, createTools());

  const result = await runner.run({
    input: "hi",
    onEvent: () => {
      throw new Error("监听器炸了");
    },
  });

  assert.equal(result.error, null);
  assert.equal(result.text, "照常完成。");
  assert.equal(result.steps, 1);
});

test("连续两次 run 串行执行", async () => {
  const session = createSession();
  let active = 0;
  let maxActive = 0;
  const seen = [];
  const gateway = {
    stream() {
      return (async function* stream() {
        active += 1;
        maxActive = Math.max(maxActive, active);
        seen.push("enter");
        try {
          await new Promise((resolve) => setTimeout(resolve, 15));
          yield { type: "text_delta", delta: "ok" };
          yield finishEvent(assistantMessage([textBlock("ok")], "stop"));
        } finally {
          active -= 1;
        }
      })();
    },
  };
  const { runner } = createRunner(session, gateway, createTools());

  const first = runner.run({ input: "第一次" });
  const second = runner.run({ input: "第二次" });
  const [firstResult, secondResult] = await Promise.all([first, second]);

  assert.equal(maxActive, 1, "runs must not overlap");
  assert.deepEqual(seen, ["enter", "enter"]);
  assert.equal(firstResult.text, "ok");
  assert.equal(secondResult.text, "ok");
  assert.equal(firstResult.error, null);
  assert.equal(secondResult.error, null);
  assert.deepEqual(
    session.entries.map((entry) => entry.payload.message.role),
    ["user", "assistant", "user", "assistant"],
  );
  assert.equal(session.entries[0].payload.message.content, "第一次");
  assert.equal(session.entries[2].payload.message.content, "第二次");
});

test("input 支持 KernelMessage 对象，空输入不写 user 消息", async () => {
  const session = createSession();
  const gateway = createGateway([textStep("好。")]);
  const { runner } = createRunner(session, gateway, createTools());

  await runner.run({ input: { role: "user", content: "整条消息", synthetic: false } });
  assert.equal(session.entries.length, 2);
  assert.deepEqual(session.entries[0].payload.message, { role: "user", content: "整条消息", synthetic: false });

  const second = createSession();
  const secondGateway = createGateway([textStep("继续。")]);
  const created = createRunner(second, secondGateway, createTools());
  await created.runner.run({ input: "   " });
  assert.deepEqual(second.entries.map((entry) => entry.payload.message.role), ["assistant"]);
});

test("默认值来自 KERNEL_DEFAULTS", () => {
  const session = createSession();
  const { runner } = createRunner(session, createGateway([textStep("x")]), createTools());
  assert.equal(runner.maxSteps, KERNEL_DEFAULTS.maxSteps);
  assert.equal(runner.maxAutoContinue, KERNEL_DEFAULTS.maxAutoContinue);
  assert.equal(runner.maxAnnouncedContinues, KERNEL_DEFAULTS.maxAnnouncedContinues);
  assert.equal(runner.maxRetries, KERNEL_DEFAULTS.maxRetries);
  assert.equal(runner.retryDelayMs, KERNEL_DEFAULTS.retryDelayMs);
});

test("不完整工具批次整体拒绝，修复后只执行一次，缺省 ID 在历史里配对", async () => {
  const session = createSession();
  const invalid = { ...toolCallBlock("bad", "write"), argumentsError: "broken JSON" };
  const gateway = createGateway([
    [finishEvent(assistantMessage([toolCallBlock("ok", "write"), invalid], "tool_calls"))],
    [finishEvent(assistantMessage([toolCallBlock("", "write")], "length"))],
    [finishEvent(assistantMessage([toolCallBlock("", "write")], "tool_calls"))],
    textStep("完成。"),
  ]);
  const tools = createTools({ write: () => "ok" });
  const { runner } = createRunner(session, gateway, tools);
  const result = await runner.run({ input: "写文件" });
  assert.equal(result.error, null);
  assert.equal(tools.batches.length, 1);
  const id = tools.batches[0].calls[0].id;
  assert.ok(id);
  assert.equal(result.toolCalls[0].tool_call_id, id);
  const tail = gateway.calls.at(-1).messages.slice(-2);
  assert.equal(tail[0].content[0].id, id);
  assert.equal(tail[1].toolCallId, id);
});

test("重复 ID 和超大批次都不能触发写入，修复次数有上限", async () => {
  const call = toolCallBlock("same", "write");
  const duplicate = [finishEvent(assistantMessage([call, call], "tool_calls"))];
  const oversized = Array.from({ length: 33 }, (_, i) => toolCallBlock(String(i), "write"));
  const gateway = createGateway([duplicate, [finishEvent(assistantMessage(oversized, "tool_calls"))], duplicate]);
  const tools = createTools();
  const { runner } = createRunner(createSession(), gateway, tools);
  const result = await runner.run({ input: "写入" });
  assert.match(result.error, /重复/);
  assert.equal(gateway.calls.length, 3);
  assert.equal(tools.batches.length, 0);
});

test("混合批次保留逐项结果，连续同参失败后仅请求总结", async () => {
  const session = createSession();
  const registry = new ToolRegistry();
  let writes = 0;
  registry.register({
    name: "write", readOnly: false, description: "write",
    parameters: { type: "object", required: ["path", "content"], properties: { path: { type: "string" }, content: { type: "string" } } },
    execute() { writes++; return "完成"; },
  });
  const bad = (id) => toolCallBlock(id, "write", { path: "missing" });
  const step = (...calls) => [finishEvent(assistantMessage(calls, "tool_calls"))];
  const gateway = createGateway([
    step(toolCallBlock("ok", "write", { path: "a", content: "x" }), bad("bad")),
    step(bad("1")), step(bad("2")), step(bad("3")), textStep("缺少 content。"),
  ]);
  const tools = new ToolExecutor({ registry, ...createKernelGuards() });
  const { runner } = createRunner(session, gateway, tools, { toolSpecs: registry.specs() });
  const result = await runner.run({ input: "写文件" });
  assert.equal(result.error, null);
  assert.equal(writes, 1);
  const messages = gateway.calls[1].messages.slice(-2);
  assert.deepEqual(messages.map((m) => [m.toolCallId, m.isError]), [["ok", false], ["bad", true]]);
  assert.match(messages[1].content.map((b) => b.text).join(" "), /未执行[\s\S]*content[\s\S]*勿重放/);
  assert.equal(gateway.calls[3].tools.length, 1);
  assert.deepEqual(gateway.calls[4].tools, []);
  assert.match(gateway.calls[4].messages.at(-1).content, /连续失败/);
});

test("批执行器异常也为每个调用补齐错误结果，保持历史可继续", async () => {
  const session = createSession();
  const calls = [toolCallBlock("1", "read"), toolCallBlock("2", "read")];
  const gateway = createGateway([[finishEvent(assistantMessage(calls, "tool_calls"))]]);
  const { runner } = createRunner(session, gateway, { executeBatch() { throw new Error("batch failed"); } });
  const result = await runner.run({ input: "读取" });
  assert.match(result.error, /batch failed/);
  assert.deepEqual(session.messagesForModel().slice(-2).map((m) => [m.toolCallId, m.isError]), [["1", true], ["2", true]]);
  assert.deepEqual(result.toolCalls.map((c) => c.ok), [false, false]);
});

test("纯文本步骤期间已经接收的插话也会触发下一步", async () => {
  const gateway = createGateway([[() => runner.steer("补充"), ...textStep("初稿。")], textStep("更新。")]);
  const { runner } = createRunner(createSession(), gateway, createTools());
  const result = await runner.run({ input: "任务" });
  assert.equal(gateway.calls[1].messages.at(-1).content, "补充");
  assert.deepEqual(result.segments, ["初稿。", "更新。"]);
});

test("工具后的流中断保留当前步骤部分文本，不重复前一步", async () => {
  const gateway = createGateway([
    [{ type: "text_delta", delta: "开始。" }, finishEvent(assistantMessage([textBlock("开始。"), toolCallBlock("a", "read")], "tool_calls"))],
    [{ type: "text_delta", delta: "结果是" }, errorEvent("断线", true)],
  ]);
  const session = createSession();
  const { runner } = createRunner(session, gateway, createTools());
  const result = await runner.run({ input: "读取" });
  assert.equal(result.error, "断线");
  assert.equal(result.text, "开始。\n\n结果是");
  assert.equal(session.messagesForModel().at(-1).role, "tool");
});
