/**
 * Kernel P1 — Wave 2 integration: HarnessRunner on the kernel backend.
 *
 * The whole LLM HTTP boundary is mocked (same technique as harness_core's
 * offline e2e): a real `createEngine` + real HarnessManager/HarnessSession, but
 * `globalThis.fetch` answers `/chat/completions` with an OpenAI-style SSE
 * stream. Everything below the HTTP boundary is real code: the self-owned
 * provider adapters (`src/kernel/model/adapters/`), the engine transport,
 * ModelGateway, TurnRunner, ToolExecutor and the sqlite-backed KernelSession.
 *
 * P6: the kernel backend is the only path, so `FUSION_KERNEL` is set here purely
 * for backward compatibility of the fixtures — `kernelEnabled()` is always true.
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";

import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { Store } from "../src/store.js";
import { EventBus } from "../src/events.js";
import { DIRS } from "../src/config.js";
import { createEngine } from "../src/engine/runtime.js";
import { HarnessManager } from "../src/harness/manager.js";
import { HarnessRunner } from "../src/harness/runner.js";
import { getAgent } from "../src/harness/agents.js";
import { closeKernelStores, kernelDbPath, restoreChildThinking } from "../src/harness/kernel_backend.js";
import { SessionStore } from "../src/kernel/session/store.js";
import { TaskStore } from "../src/kernel/task/store.js";
import { getTaskProfile } from "../src/kernel/task/profiles.js";

const MODEL_ID = "deepseek-flash";
const PARENT_PREAMBLE = "你是 AgentFusion 的主代理（单一 harness）";
const CHILD_PREAMBLE = "你是 AgentFusion 的子代理，在隔离的上下文窗口中运行";

/**
 * Flip the kernel switch for one test and restore the previous value after.
 * @param {import("node:test").TestContext} t
 */
function enableKernel(t) {
  const previous = process.env.FUSION_KERNEL;
  process.env.FUSION_KERNEL = "1";
  t.after(() => {
    if (previous === undefined) delete process.env.FUSION_KERNEL;
    else process.env.FUSION_KERNEL = previous;
  });
  t.after(() => closeKernelStores());
}

/** Offline engine: the model probe answers with a single canned model. */
async function offlineEngine() {
  return createEngine({
    provider: "deepseek",
    apiKey: "test-key-not-real",
    defaultModel: MODEL_ID,
    fetchImpl: async () => ({ ok: true, status: 200, json: async () => ({ data: [{ id: MODEL_ID }] }) }),
  });
}

/** OpenAI-style SSE frame pair: content/tool_calls delta + finish_reason. */
function sseFrames(delta, finishReason) {
  const chunk = { id: "chatcmpl-kernel", object: "chat.completion.chunk", created: 0, model: MODEL_ID };
  const frame = (d, reason) =>
    "data: " + JSON.stringify({ ...chunk, choices: [{ index: 0, delta: d, finish_reason: reason }] }) + "\n\n";
  return (finishReason ? frame(delta, null) + frame({}, finishReason) : frame(delta, null)) + "data: [DONE]\n\n";
}

/** A single tool call delta (optionally preceded by assistant text). */
function toolCallDelta(toolCallId, name, args, text = null) {
  return {
    role: "assistant",
    content: text,
    tool_calls: [{ index: 0, id: toolCallId, type: "function", function: { name, arguments: JSON.stringify(args) } }],
  };
}

/** Install the mocked `/chat/completions` endpoint; returns the recorded calls. */
function mockChatCompletions(t, respond) {
  const original = globalThis.fetch;
  const calls = [];
  globalThis.fetch = async (target, options) => {
    if (options?.method === "GET" || !String(target).includes("/chat/completions")) {
      return original(target, options);
    }
    const body = JSON.parse(options.body);
    const system = String(body.messages?.find((m) => m.role === "system")?.content || "");
    const record = {
      system,
      isChild: system.includes(CHILD_PREAMBLE),
      tools: (body.tools || []).map((tool) => tool.function?.name).filter(Boolean),
      hasToolResult: (body.messages || []).some((message) => message.role === "tool"),
      messages: body.messages || [],
    };
    calls.push(record);
    return new Response(await respond(record, calls, options.signal), { headers: { "content-type": "text/event-stream" } });
  };
  t.after(() => {
    globalThis.fetch = original;
  });
  return calls;
}

function tempStore(name) {
  return new Store(path.join(TEST_DATA_ROOT, "data", `${name}.db`));
}

/* ------------------------------------------------- 1. single turn, one tool */

test("kernel backend (mocked LLM): one turn with an ls tool call persists through kernel.db", { timeout: 30000 }, async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const store = tempStore("kernel-harness-single");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine });
  t.after(() => {
    manager.dispose();
    store.close();
  });

  const sessionId = "kernel-e2e-1";
  const calls = mockChatCompletions(t, (call) => {
    assert.match(call.system, new RegExp(PARENT_PREAMBLE));
    if (!call.hasToolResult) {
      return sseFrames(toolCallDelta("tc_ls_1", "ls", { path: "." }, "我先看一下工作区。"), "tool_calls");
    }
    return sseFrames({ role: "assistant", content: "工作区已列完，就是这样。" }, "stop");
  });

  const session = manager.create({ session_id: sessionId, title: "Kernel 单回合", preset: "collaborate" });
  await session.say({ content: "先列一下工作区，然后告诉我结论" });
  await session.waitForIdle();

  const snap = session.snapshot();
  assert.equal(snap.state, "idle", snap.error || "");
  assert.equal(snap.error, null);
  const assistant = snap.messages.at(-1);
  assert.equal(assistant.speaker, "assistant");
  assert.equal(assistant.content, "我先看一下工作区。\n\n工作区已列完，就是这样。");
  assert.deepEqual(assistant.meta.tools_used, ["ls"]);
  const timelineTools = assistant.meta.timeline.filter((entry) => entry.type === "tool");
  assert.equal(timelineTools.length, 1);
  assert.equal(timelineTools[0].name, "ls");
  assert.equal(timelineTools[0].ok, true);
  assert.ok(assistant.meta.usage && assistant.meta.usage.input >= 0, "usage is normalised for the store");

  // Two model calls: tool request, then the final answer with the tool result in history.
  assert.equal(calls.length, 2);
  assert.ok(calls[0].tools.includes("ls"), "kernel session exposes the pi builtin tools");
  assert.equal(calls[1].hasToolResult, true, "the tool result is replayed to the model");

  // Persisted event timeline mirrors the pi path.
  const persisted = store.listEvents({ thread_id: `session:${sessionId}` });
  const topics = persisted.map((evt) => evt.topic);
  for (const topic of [
    "harness.main.turn_started",
    "harness.main.tool_invoked",
    "harness.main.tool_result",
    "harness.main.request_usage",
  ]) {
    assert.ok(topics.includes(topic), `missing persisted event ${topic}`);
  }
  const invoked = persisted.find((evt) => evt.topic === "harness.main.tool_invoked");
  assert.equal(invoked.payload.tool, "ls");

  // kernel.db holds the session and its message entries.
  const kernelId = `kernel:${sessionId}:main`;
  const kernelStore = new SessionStore({ dbPath: kernelDbPath() });
  try {
    const record = kernelStore.getSession(kernelId);
    assert.ok(record, "kernel session row exists");
    assert.equal(record.modelId, MODEL_ID);
    const branch = kernelStore.getBranch(kernelId);
    const messages = branch.filter((entry) => entry.kind === "message").map((entry) => entry.payload.message);
    const roles = messages.map((message) => message.role);
    assert.deepEqual(roles, ["user", "assistant", "tool", "assistant"]);
    assert.match(String(messages[0].content), /先列一下工作区/);
    const toolCall = messages[1].content.find((block) => block.type === "tool_call");
    assert.equal(toolCall.name, "ls");
    assert.equal(messages[2].toolName, "ls");
    assert.equal(messages[2].isError, false);
    assert.ok(
      messages[3].content.some((block) => block.type === "text" && /工作区已列完/.test(block.text)),
      "final assistant message is stored verbatim",
    );
    const rows = kernelStore.db
      .prepare("SELECT COUNT(*) AS n FROM kernel_entries WHERE session_id = ?")
      .get(kernelId);
    assert.ok(Number(rows.n) >= 4, "kernel_entries has the message rows");
  } finally {
    kernelStore.close();
  }
});

/* ------------------------------------------- 2. parallel subagents (kernel) */

test("kernel backend (mocked LLM): parent delegates two parallel explore subagents and aggregates", { timeout: 30000 }, async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const store = tempStore("kernel-harness-subagents");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine });
  t.after(() => {
    manager.dispose();
    store.close();
  });

  const sessionId = "kernel-e2e-2";
  const childToolSets = [];
  const parentToolSets = [];
  const calls = mockChatCompletions(t, (call) => {
    if (call.isChild) {
      assert.match(call.system, /只读侦察子代理（explore）/);
      childToolSets.push(call.tools);
      if (!call.hasToolResult) {
        return sseFrames({ ...toolCallDelta("tc_child_ls", "ls", { path: "." }), reasoning_content: "核对目录" }, "tool_calls");
      }
      return sseFrames({ role: "assistant", content: "## 结论\n目录已列出，子代理完成。" }, "stop");
    }
    assert.match(call.system, new RegExp(PARENT_PREAMBLE));
    parentToolSets.push(call.tools);
    if (!call.hasToolResult) {
      return sseFrames(
        toolCallDelta(
          "tc_parent_subagent",
          "subagent",
          { tasks: [{ agent: "explore", task: "列出当前工作区" }, { agent: "explore", task: "再查一遍" }] },
          "让我派两个子代理并行探查。",
        ),
        "tool_calls",
      );
    }
    return sseFrames({ role: "assistant", content: "主代理汇总完成。" }, "stop");
  });

  const session = manager.create({ session_id: sessionId, title: "Kernel 子代理", preset: "collaborate" });
  await session.say({ content: "帮我并行检查这个项目" });
  await session.waitForIdle();

  const snap = session.snapshot();
  assert.equal(snap.state, "idle", snap.error || "");
  assert.equal(snap.error, null);
  const assistant = snap.messages.at(-1);
  assert.equal(assistant.content, "让我派两个子代理并行探查。\n\n主代理汇总完成。");
  assert.equal(assistant.meta.tools_used.includes("subagent"), true);

  const subagentCalls = assistant.meta.timeline.filter((item) => item.type === "subagent_call");
  assert.equal(subagentCalls.length, 1);
  assert.equal(subagentCalls[0].mode, "parallel");
  assert.equal(subagentCalls[0].ok, true);
  assert.equal(subagentCalls[0].subrun_ids.length, 2);

  assert.deepEqual(snap.subruns.map((run) => run.agent), ["explore", "explore"]);
  assert.ok(snap.subruns.every((run) => run.status === "done"));
  assert.ok(snap.subruns.every((run) => /目录已列出，子代理完成。/.test(run.result)));
  assert.ok(snap.subruns.every((run) => run.events.some((evt) => evt.type === "tool_start" && evt.tool === "ls")));

  for (const run of snap.subruns) {
    assert.ok(run.events.some((e) => e.type === "thinking" && e.text === "核对目录"));
    const legacy = { ...run, events: run.events.filter((e) => e.type !== "thinking") };
    restoreChildThinking("other", legacy);
    assert.ok(!legacy.events.some((e) => e.type === "thinking"));
    restoreChildThinking(sessionId, legacy);
    assert.ok(legacy.events.some((e) => e.type === "thinking" && e.text === "核对目录"));
  }
  // Tool surfaces: children never see `subagent` (or mutating tools), the parent does.
  assert.equal(childToolSets.length, 4, "two children x (tool call + final answer)");
  assert.ok(parentToolSets.length >= 2 && parentToolSets.every((names) => names.includes("subagent")));
  const allowed = getAgent("explore").tools;
  for (const names of childToolSets) {
    assert.ok(!names.includes("subagent"));
    for (const name of names) assert.ok(allowed.includes(name), `child exposed unexpected tool ${name}`);
    assert.ok(!names.some((name) => /^(?:write|edit|bash|powershell)$/.test(name)));
  }

  // P3: each child job is a durable task with its own `task:<id>` kernel session.
  const kernelStore = new SessionStore({ dbPath: kernelDbPath() });
  try {
    const parent = kernelStore.getSession(`kernel:${sessionId}:main`);
    assert.ok(parent, "parent kernel session exists");
    const taskSessions = kernelStore
      .listSessions()
      .filter((record) => record.id.startsWith("task:"));
    assert.equal(taskSessions.length, 2, "one task kernel session per subagent run");
    for (const record of taskSessions) {
      const messages = kernelStore
        .getBranch(record.id)
        .filter((entry) => entry.kind === "message")
        .map((entry) => entry.payload.message);
      assert.ok(messages.some((message) => message.role === "tool" && message.toolName === "ls"));
      assert.ok(messages.some((message) => message.role === "assistant"));
    }
  } finally {
    kernelStore.close();
  }

  const taskStore = new TaskStore({ dbPath: kernelDbPath() });
  try {
    const tasks = taskStore.listTasks({ status: "completed" });
    assert.equal(tasks.length, 2, "two completed kernel_tasks rows");
    assert.ok(tasks.every((task) => task.lane === "explore"));
    assert.ok(tasks.every((task) => String(task.sessionId).startsWith("task:")));
  } finally {
    taskStore.close();
  }

  // Child tool calls live in the task sessions; the parent's event log still records the subagent call.
  const persisted = store.listEvents({ thread_id: `session:${sessionId}` });
  assert.ok(persisted.some((evt) => evt.topic === "harness.main.tool_invoked" && evt.payload.tool === "subagent"));
  assert.ok(!persisted.some((evt) => /^harness\.sr_/.test(evt.topic)));
  assert.ok(calls.length >= 6);
});

/* ------------------------------------------- 3. hooks gate on the kernel path */

test("kernel backend: the shared hooks gate blocks a tool call before it executes", { timeout: 30000 }, async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const runner = new HarnessRunner({
    engine,
    sessionId: "kernel-e2e-gate",
    model: MODEL_ID,
    hooks: [{ id: "deny-ls", event: "tool_call", match: "ls", action: "deny", reason: "禁止列目录" }],
  });
  t.after(() => runner.dispose());

  const calls = mockChatCompletions(t, (call) =>
    call.hasToolResult
      ? sseFrames({ role: "assistant", content: "工具被拒，我停下。" }, "stop")
      : sseFrames(toolCallDelta("tc_denied", "ls", { path: "." }), "tool_calls"));

  const result = await runner.run({ prompt: "列一下工作区" });
  assert.equal(result.error, undefined);
  assert.deepEqual(result.toolsUsed, ["ls"]);
  assert.equal(result.toolCalls.length, 1);
  assert.equal(result.toolCalls[0].ok, false, "the blocked call is reported as failed");
  assert.match(String(result.toolCalls[0].result_summary), /禁止列目录/);
  assert.equal(result.text, "工具被拒，我停下。");

  // The model receives the denial as the tool result instead of any directory listing.
  assert.equal(calls.length, 2);
  const toolMessage = calls[1].messages.find((message) => message.role === "tool");
  assert.ok(toolMessage, "the denial is replayed as a tool result");
  assert.match(String(toolMessage.content), /禁止列目录/);
});

/* ------------------------------------------- 4. pi-AgentSession surface */

test("kernel backend surface: model, thinking levels, tool narrowing and reopen match a pi AgentSession", async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const runner = new HarnessRunner({ engine, sessionId: "kernel-e2e-3", model: MODEL_ID });
  t.after(() => runner.dispose());

  const backend = await runner.ensureSession();
  assert.equal(backend.model?.id, MODEL_ID, "session.model is the resolved pi model");
  assert.equal(backend.isIdle, true);
  assert.equal(backend.getLastAssistantText(), "");

  // deepseek-flash reasons, so the whole ladder is available (off always is).
  assert.deepEqual(
    backend.getAvailableThinkingLevels(),
    ["off", "minimal", "low", "medium", "high", "xhigh", "max"],
  );
  assert.equal(backend.thinkingLevel, "off");
  backend.setThinkingLevel("high", { persist: false });
  assert.equal(backend.thinkingLevel, "high");
  backend.thinkingLevel = "off";
  assert.equal(backend.thinkingLevel, "off", "the property setter is honoured too");

  backend.setActiveToolsByName(["ls"]);
  backend.setActiveToolsByName("not-an-array");
  assert.equal(await backend.setModel(engine.getModel(MODEL_ID)), true);

  const kernelId = "kernel:kernel-e2e-3:main";
  const inspect = new SessionStore({ dbPath: kernelDbPath() });
  try {
    assert.ok(inspect.getSession(kernelId), "kernel session row exists");
    assert.equal(inspect.listSessions().filter((record) => record.id === kernelId).length, 1);
    assert.ok(
      inspect.getBranch(kernelId).some((entry) => entry.kind === "model_change"),
      "setModel records a model_change entry",
    );
  } finally {
    inspect.close();
  }

  // reset + ensureSession reopens the same kernel session instead of forking one.
  runner.resetSession();
  assert.equal(runner.session, null);
  const reopened = await runner.ensureSession();
  assert.notEqual(reopened, backend);
  assert.equal(reopened.sessionId, kernelId);
  assert.equal(reopened.isIdle, true);
});

/* --------------------------------------------------- kernel switch semantics */

test("kernel switch: kernelEnabled() is always true (P6 default) and kernel.db lives under DIRS.data", async () => {
  const { kernelEnabled } = await import("../src/harness/kernel_backend.js");
  const previous = process.env.FUSION_KERNEL;
  try {
    // P6: the kernel is the only backend, so the switch is inert and always on.
    delete process.env.FUSION_KERNEL;
    assert.equal(kernelEnabled(), true);
    process.env.FUSION_KERNEL = "0";
    assert.equal(kernelEnabled(), true);
    process.env.FUSION_KERNEL = "1";
    assert.equal(kernelEnabled(), true);
  } finally {
    if (previous === undefined) delete process.env.FUSION_KERNEL;
    else process.env.FUSION_KERNEL = previous;
  }
  assert.equal(kernelDbPath(), path.join(DIRS.data, "kernel.db"));
});

test("失败回合进入 attention，不复用上一轮答案，下一轮可继续", async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const store = tempStore("kernel-error");
  const manager = new HarnessManager({ store, events: new EventBus(store), engine });
  t.after(() => { manager.dispose(); store.close(); });
  const session = manager.create({ session_id: "kernel-error", preset: "collaborate" });
  mockChatCompletions(t, (_, calls) => {
    if (calls.length >= 2 && calls.length <= 4) return 'data: {"error":{"message":"offline failure"}}\n\n';
    return sseFrames({ role: "assistant", content: calls.length === 1 ? "旧答案" : "恢复成功" }, "stop");
  });
  for (const [state, expected] of [["idle", "旧答案"], ["attention", ""], ["idle", "恢复成功"]]) {
    await session.say({ content: "回答一次" });
    await session.waitForIdle();
    const snapshot = session.snapshot();
    assert.equal(snapshot.state, state, snapshot.error);
    assert.equal(snapshot.messages.at(-1).content, expected);
    if (state === "attention") assert.match(snapshot.error, /offline failure/);
  }
});

test("两次请求分别记账，回合用量只累计一次", async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const store = tempStore("kernel-usage");
  const manager = new HarnessManager({ store, events: new EventBus(store), engine });
  t.after(() => { manager.dispose(); store.close(); });
  mockChatCompletions(t, ({ hasToolResult }) => {
    const stream = hasToolResult
      ? sseFrames({ content: "完成。" }, "stop")
      : sseFrames(toolCallDelta("tc", "ls", { path: "." }), "tool_calls");
    const usage = { prompt_tokens: hasToolResult ? 155 : 100, completion_tokens: 10 };
    return stream.replace("data: [DONE]", "data: " + JSON.stringify({ choices: [], usage }) + "\n\ndata: [DONE]");
  });
  const session = manager.create({ session_id: "kernel-usage", preset: "collaborate" });
  await session.say({ content: "列目录" });
  await session.waitForIdle();
  const snap = session.snapshot();
  assert.equal(snap.state, "idle", snap.error);
  const samples = store.listEvents({ thread_id: "session:kernel-usage" })
    .filter((item) => item.topic === "harness.main.request_usage");
  assert.deepEqual(samples.map((item) => item.payload.total_prompt_tokens), [100, 155]);
  assert.equal(snap.messages.at(-1).meta.usage.total, 275);
});

function mockChildToolCall(t, agent, tool, args) {
  return mockChatCompletions(t, (call) => {
    if (call.hasToolResult) return sseFrames({ content: "完成。" }, "stop");
    const delta = call.isChild
      ? toolCallDelta("inspect", tool, args)
      : toolCallDelta("delegate", "subagent", { agent, task: "核对材料" });
    return sseFrames(delta, "tool_calls");
  });
}

for (const [agent, tool, args, expected] of [
  ["researcher", "task_file_read", { file_id: "f1" }, "附件正文"],
  ["reviewer", "skill_invoke", { name: "audit" }, "核对原始证据"],
  ["explore", "task_file_list", {}, "sample.txt"],
  ["explore", "skill_list", {}, "audit"],
]) {
  test(`只读子任务 ${agent} 按子任务身份审批并执行 ${tool}`, async (t) => {
    enableKernel(t);
    const approvals = [];
    const runner = new HarnessRunner({
      engine: await offlineEngine(), sessionId: `readonly-${tool}`, model: MODEL_ID,
      fileSpace: {
        list: () => [{ file_id: "f1", path: "sample.txt" }],
        indexText: () => "f1 sample.txt",
        readPage: ({ fileId }) => ({ file_id: fileId, path: "sample.txt", total_lines: 1,
          start_line: 1, end_line: 1, matched: true, content: "附件正文" }),
      },
      skills: { skills: [{ name: "audit", body: "核对原始证据" }] },
      approval: { evaluate({ tool, ctx }) {
        approvals.push([tool, ctx.botId]);
        return { decision: "allow" };
      } },
    });
    t.after(() => runner.dispose());
    const calls = mockChildToolCall(t, agent, tool, args);
    const result = await runner.run({ prompt: "委派核对材料" });
    assert.equal(result.error, undefined);
    const children = calls.filter((call) => call.isChild);
    const names = ["read", "grep", "find", "ls", "task_file_list", "task_file_read", "skill_list", "skill_invoke"].sort();
    assert.deepEqual([...getAgent(agent).tools].sort(), names);
    assert.deepEqual([...getTaskProfile(agent).tools].sort(), names);
    assert.deepEqual(children[0].tools.slice().sort(), names);
    assert.doesNotMatch(children[0].system, /修改用 edit\/write|用 memory 工具/);
    const task = runner.session._taskManager.list({ threadId: runner.sessionId })[0];
    assert.ok(approvals.some(([name, bot]) => name === tool && bot === task.id));
    assert.ok(children[1].messages.some((m) => m.role === "tool" && m.content.includes(expected)));
  });
}

test("只读子任务仍受父级禁用、注册只读标记和审批拒绝约束", async (t) => {
  enableKernel(t);
  let reads = 0;
  const runner = new HarnessRunner({
    engine: await offlineEngine(), sessionId: "readonly-limited", model: MODEL_ID,
    disabledToolsets: ["skills"],
    skills: { skills: [] },
    fileSpace: { list: () => [], readPage: () => { reads++; } },
    customTools: [{ name: "task_file_list", execute: async () => {} }],
    approval: { evaluate: ({ tool }) => tool === "task_file_read"
      ? { decision: "deny", reason: "附件访问被拒绝" }
      : { decision: "allow" } },
  });
  t.after(() => runner.dispose());
  const calls = mockChildToolCall(t, "reviewer", "task_file_read", { file_id: "f1" });
  await runner.run({ prompt: "委派核对附件" });
  assert.ok(calls[0].tools.includes("task_file_list"));
  const children = calls.filter((call) => call.isChild);
  assert.deepEqual(children[0].tools.slice().sort(), ["find", "grep", "ls", "read", "task_file_read"]);
  assert.ok(children[1].messages.some((m) => m.role === "tool" && m.content.includes("附件访问被拒绝")));
  assert.equal(reads, 0);
});

test("子任务使用自己的审批身份，无法发布父会话交付物", async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const approvals = [];
  const runner = new HarnessRunner({
    engine, sessionId: "kernel-scoped-tools", model: MODEL_ID,
    fileSpace: {},
    approval: { evaluate({ tool, ctx }) {
      approvals.push([tool, ctx.botId]);
      return { decision: "allow" };
    } },
  });
  t.after(() => runner.dispose());
  const calls = mockChatCompletions(t, (call) => {
    if (call.hasToolResult) return sseFrames({ content: "完成。" }, "stop");
    if (call.isChild) return sseFrames(toolCallDelta("list", "ls", { path: "." }), "tool_calls");
    return sseFrames(toolCallDelta("delegate", "subagent", { agent: "worker", task: "列目录" }), "tool_calls");
  });
  const result = await runner.run({ prompt: "委派列目录" });
  assert.equal(result.error, undefined);
  assert.ok(calls[0].tools.includes("task_file_save"));
  const child = calls.find((c) => c.isChild);
  assert.ok(child);
  assert.ok(!child.tools.some((name) => ["subagent", "task_file_save", "task_file_move"].includes(name)));
  const task = runner.session._taskManager.list({ threadId: runner.sessionId })[0];
  assert.ok(approvals.some(([tool, bot]) => tool === "ls" && bot === task.id));
});

test("HarnessRunner: model sees a rejected ambiguous edit, stale match, success, and blocked replay", {timeout:30000}, async t => {
  enableKernel(t);
  const fs = await import("node:fs/promises");
  const cwd = await fs.mkdtemp(path.join(TEST_DATA_ROOT, "edit-work-"));
  const name = "fixture.txt", file = path.join(cwd,name);
  await fs.writeFile(file, "initial", "utf8");
  const runner = new HarnessRunner({engine:await offlineEngine(), sessionId:"kernel-edit-recovery-http", model:MODEL_ID,
    project:{root_path:cwd}, approval:{evaluate:()=>({decision:"allow"})}});
  t.after(()=>runner.dispose());
  const actions = ['[{"oldText":"stale","oldText":"initial","newText":"unexpected"}]',
    [{oldText:"missing",newText:"final"}], [{oldText:"initial",newText:"final"}], [{oldText:"initial",newText:"final"}]];
  const calls = mockChatCompletions(t, (_, all) => {
    const i=all.length-1;
    return i<actions.length ? sseFrames(toolCallDelta("edit_"+i,"edit",{path:name, edits:actions[i]}),"tool_calls") :
      sseFrames({role:"assistant",content:"Verified."},"stop");
  });
  const result = await runner.run({prompt:"Fix and verify only the test file."});
  assert.equal(result.error, undefined);
  assert.deepEqual(result.toolCalls.map(x=>x.ok), [false,false,true,false]);
  assert.equal(await fs.readFile(file,"utf8"),"final");
  assert.equal(calls.length,5);
  const outputs = calls.at(-1).messages.filter(m=>m.role==="tool");
  assert.deepEqual(outputs.map(m=>m.tool_call_id),["edit_0","edit_1","edit_2","edit_3"]);
  assert.match(outputs[0].content, /arguments.*未执行/u);
  assert.match(outputs[1].content, /arguments.*已调用工具/u);
  assert.match(outputs[3].content, /已成功/u);
});

test("steer reaches the same running turn before its next model request", { timeout: 15000 }, async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const store = tempStore("kernel-steer");
  const events = new EventBus(store);
  const frames = [];
  events.subscribe((e) => { if (e.ephemeral) frames.push(e.payload); });
  const manager = new HarnessManager({ store, events, engine });
  t.after(() => { manager.dispose(); store.close(); });
  const session = manager.create({ session_id: "steer-e2e", preset: "collaborate" });
  const calls = mockChatCompletions(t, (call, calls) => {
    if (calls.length === 1) {
      assert.throws(() => session.steer("stale", "错回合"), /未发送/);
      assert.ok(session.steer(session.last_round_id, "改用中文").queued);
      return sseFrames({ content: "Working" }, "stop").replace("data: [DONE]",
        'data: {"choices":[],"usage":{"prompt_tokens":203,"completion_tokens":5}}\n\ndata: [DONE]');
    }
    return sseFrames({ content: "已改用中文。" }, "stop");
  });
  await session.say({ content: "开始" });
  await session.waitForIdle();
  const snap = session.snapshot();
  assert.equal(calls.length, 2, snap.error);
  assert.equal(calls[1].messages.at(-1).role, "user");
  assert.match(JSON.stringify(calls[1].messages.at(-1)), /改用中文/);
  assert.equal(snap.messages.length, 2);
  assert.equal(snap.messages.at(-1).meta.timeline.find((e) => e.type === "steering").delivered, true);
  assert.deepEqual(frames.filter((e) => e.type.startsWith("steer")).map((e) => e.type), ["steering", "steered"]);
  assert.ok(frames.some((e) => e.context?.total_prompt_tokens === 203));
  assert.throws(() => session.steer(snap.messages.at(-1).meta.turn_id, "迟到"), /未发送/);
});

test("abort settles all three parallel children before completion, pending steer stays undelivered", { timeout: 15000 }, async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const store = tempStore("kernel-stop");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine });
  t.after(() => { manager.dispose(); store.close(); });
  const session = manager.create({ session_id: "abort-e2e", preset: "collaborate" });
  const order = [];
  events.subscribe((e) => {
    if (e.payload.type === "subagent_finished") order.push(e.payload.status);
    if (e.topic.endsWith(".turn_completed")) order.push("ended");
  });
  let started = 0;
  let cancelled = 0;
  const calls = mockChatCompletions(t, async (call, _, signal) => {
    if (!call.isChild) return sseFrames(toolCallDelta("dispatch", "subagent", {
      tasks: [1, 2, 3].map((i) => ({ agent: "explore", task: "检查 " + i })),
    }), "tool_calls");
    started++;
    if (started === 3) {
      session.steer(session.last_round_id, "尚未送达");
      queueMicrotask(() => session.abort());
    }
    return new Promise((_, reject) => {
      signal.addEventListener("abort", () => { cancelled++; reject(signal.reason); }, { once: true });
    });
  });
  await session.say({ content: "并行检查三个目标" });
  await session.waitForIdle();
  const snap = session.snapshot();
  assert.equal(calls.length, 4, snap.error);
  assert.equal(cancelled, 3);
  assert.deepEqual(order, ["aborted", "aborted", "aborted", "ended"]);
  assert.deepEqual(snap.messages.at(-1).meta.child_states, ["aborted", "aborted", "aborted"]);
  assert.equal(snap.messages.at(-1).meta.timeline.find((e) => e.type === "steering").delivered, false);
  assert.equal(snap.busy, false);
  assert.ok(snap.subruns.every((r) => r.status === "aborted"));
});
