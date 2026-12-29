/**
 * Kernel P2/P3 — Wave 3b integration: guards (loop guard / output clamp) and the
 * TaskManager-backed `subagent` tool, driven end-to-end through HarnessManager
 * with `FUSION_KERNEL=1`.
 *
 * Everything below the HTTP boundary is real code (pi provider → kernel pi
 * transport adapter → ModelGateway → TurnRunner → ToolExecutor → KernelSession,
 * plus TaskManager/TaskStore/TaskRunner for delegated jobs); only
 * `globalThis.fetch` is mocked with an OpenAI-style SSE stream, exactly like
 * `tests/kernel_harness_integration.test.mjs`.
 *
 * The last test drives `createKernelSubagentTool` against a real TaskManager
 * with a scripted gateway (no HTTP), covering the modes and error paths that
 * are awkward to reach through a mock LLM: chain `{previous}` interpolation,
 * skipped steps after a failure and the input validation messages.
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";

import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { Store } from "../src/store.js";
import { EventBus } from "../src/events.js";
import { createEngine } from "../src/engine/runtime.js";
import { HarnessManager } from "../src/harness/manager.js";
import { closeKernelStores, kernelDbPath } from "../src/harness/kernel_backend.js";
import { SessionStore } from "../src/kernel/session/store.js";
import { TaskStore } from "../src/kernel/task/store.js";
import { TaskManager } from "../src/kernel/task/manager.js";
import { ToolExecutor } from "../src/kernel/tools/executor.js";
import { ToolRegistry } from "../src/kernel/tools/registry.js";
import { createKernelSubagentTool } from "../src/harness/kernel_subagent_tool.js";

const MODEL_ID = "deepseek-flash";
const PARENT_PREAMBLE = "你是 AgentFusion 的主代理（单一 harness）";
const EXPLORE_PREAMBLE = "只读侦察子代理（explore）";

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
  const chunk = { id: "chatcmpl-kernel-p2p3", object: "chat.completion.chunk", created: 0, model: MODEL_ID };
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

/** Text of an OpenAI chat message (string or block array). */
function messageText(message) {
  const content = message?.content;
  if (typeof content === "string") return content;
  if (Array.isArray(content)) {
    return content.map((block) => (typeof block === "string" ? block : String(block?.text || ""))).join("");
  }
  return "";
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
    const messages = body.messages || [];
    const system = String(messages.find((message) => message.role === "system")?.content || "");
    const record = {
      system,
      isChild: system.includes(EXPLORE_PREAMBLE),
      tools: (body.tools || []).map((tool) => tool.function?.name).filter(Boolean),
      messages,
      toolResults: messages.filter((message) => message.role === "tool").map((message) => messageText(message)),
    };
    calls.push(record);
    return new Response(respond(record, calls), { headers: { "content-type": "text/event-stream" } });
  };
  t.after(() => {
    globalThis.fetch = original;
  });
  return calls;
}

function tempStore(name) {
  return new Store(path.join(TEST_DATA_ROOT, "data", `${name}.db`));
}

/* -------------------------------------------------- 1. loop guard (P2-B) */

test("kernel guards (mocked LLM): the third identical tool call is blocked by the loop guard", { timeout: 30000 }, async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const store = tempStore("kernel-p2p3-loop-guard");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine });
  t.after(() => {
    manager.dispose();
    store.close();
  });

  const sessionId = "kernel-p2p3-loop";
  const calls = mockChatCompletions(t, (call) => {
    assert.match(call.system, new RegExp(PARENT_PREAMBLE));
    // The model loops on `ls { path: "." }` until it is handed the recovery hint.
    if (call.toolResults.some((text) => text.includes("<tool_recovery_hint>"))) {
      return sseFrames({ role: "assistant", content: "收到重复调用提示，我先停下来汇报。" }, "stop");
    }
    return sseFrames(
      toolCallDelta(`tc_ls_${call.toolResults.length + 1}`, "ls", { path: "." }),
      "tool_calls",
    );
  });

  const session = manager.create({ session_id: sessionId, title: "Kernel 循环拦截", preset: "collaborate" });
  await session.say({ content: "列一下工作区" });
  await session.waitForIdle();

  const snap = session.snapshot();
  assert.equal(snap.state, "ready", snap.error || "");
  assert.equal(snap.error, null);
  const assistant = snap.messages.at(-1);
  assert.equal(assistant.content, "收到重复调用提示，我先停下来汇报。");

  // Three `ls` calls reached the executor: two ran, the third was intercepted.
  const timelineTools = assistant.meta.timeline.filter((entry) => entry.type === "tool");
  assert.equal(timelineTools.length, 3, "all three tool calls are recorded");
  assert.deepEqual(timelineTools.map((entry) => entry.ok), [true, true, false]);
  assert.ok(timelineTools.every((entry) => entry.name === "ls"));

  // The live gate ran for the first two calls (they were executed), the model saw
  // the guarded result of the third.
  assert.equal(calls.length, 4, "three tool-call rounds + the final answer");
  assert.equal(calls[3].toolResults.length, 3);
  assert.ok(!calls[2].toolResults.some((text) => text.includes("<tool_recovery_hint>")));
  assert.match(calls[3].toolResults[2], /<tool_recovery_hint>/);
  assert.match(calls[3].toolResults[2], /检测到重复调用循环/);

  // kernel.db mirrors the same sequence: ls, ls, then a blocked (isError) ls.
  const kernelStore = new SessionStore({ dbPath: kernelDbPath() });
  try {
    const messages = kernelStore
      .getBranch(`kernel:${sessionId}:main`)
      .filter((entry) => entry.kind === "message")
      .map((entry) => entry.payload.message)
      .filter((message) => message.role === "tool");
    assert.equal(messages.length, 3);
    assert.deepEqual(messages.map((message) => message.isError), [false, false, true]);
    assert.ok(messages.slice(0, 2).every((message) => message.toolName === "ls"));
  } finally {
    kernelStore.close();
  }
});

/* ------------------------------------------------- 2. output clamp (P2-B) */

test("kernel guards (mocked LLM): an oversized tool result is spooled instead of flooding the context", { timeout: 30000 }, async (t) => {
  enableKernel(t);
  const previous = process.env.FUSION_SPOOL_THRESHOLD_CHARS;
  process.env.FUSION_SPOOL_THRESHOLD_CHARS = "600";
  t.after(() => {
    if (previous === undefined) delete process.env.FUSION_SPOOL_THRESHOLD_CHARS;
    else process.env.FUSION_SPOOL_THRESHOLD_CHARS = previous;
  });

  const engine = await offlineEngine();
  const store = tempStore("kernel-p2p3-clamp");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine });
  t.after(() => {
    manager.dispose();
    store.close();
  });

  const sessionId = "kernel-p2p3-clamp";
  const calls = mockChatCompletions(t, (call) =>
    call.toolResults.length
      ? sseFrames({ role: "assistant", content: "读到的是被截断的预览。" }, "stop")
      : sseFrames(toolCallDelta("tc_read_big", "read", { path: "big.txt" }), "tool_calls"));

  const session = manager.create({ session_id: sessionId, title: "Kernel 输出截断", preset: "collaborate" });
  // `read` resolves relative to the session workspace (`DIRS.workspace/harness/<session>`).
  const workspace = path.join(TEST_DATA_ROOT, "workspace", "harness", sessionId);
  fs.mkdirSync(workspace, { recursive: true });
  fs.writeFileSync(path.join(workspace, "big.txt"), `${"A".repeat(4000)}\n${"B".repeat(4000)}\n`, "utf8");

  await session.say({ content: "读一下 big.txt" });
  await session.waitForIdle();

  const snap = session.snapshot();
  assert.equal(snap.state, "ready", snap.error || "");
  assert.equal(snap.messages.at(-1).content, "读到的是被截断的预览。");

  // The model receives the spool stub, not the 8 KB body.
  const toolResult = calls[1].toolResults[0];
  assert.match(toolResult, /<persisted-output/);
  assert.match(toolResult, /Output too large/);
  assert.ok(toolResult.length < 8000, "the clamped result is much smaller than the raw output");

  const kernelStore = new SessionStore({ dbPath: kernelDbPath() });
  try {
    const toolMessage = kernelStore
      .getBranch(`kernel:${sessionId}:main`)
      .filter((entry) => entry.kind === "message")
      .map((entry) => entry.payload.message)
      .find((message) => message.role === "tool");
    assert.equal(toolMessage.toolName, "read");
    assert.equal(toolMessage.isError, false, "clamping is not an error");
    assert.equal(toolMessage.details?.is_clamped, true);
    assert.equal(toolMessage.details?.is_spooled, true);
  } finally {
    kernelStore.close();
  }
});

/* -------------------------------------- 3. TaskManager subagent (P3, Wave 3b) */

test("kernel task subagent (mocked LLM): two parallel explore children become kernel_tasks rows", { timeout: 60000 }, async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const store = tempStore("kernel-p2p3-subagent");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine });
  t.after(() => {
    manager.dispose();
    store.close();
  });

  const sessionId = "kernel-p2p3-subagent";
  const childCalls = [];
  const parentCalls = [];
  const calls = mockChatCompletions(t, (call) => {
    const last = call.messages.at(-1) || {};
    if (call.isChild) {
      assert.match(call.system, new RegExp(EXPLORE_PREAMBLE));
      childCalls.push(call);
      // One `ls` call, then the final report.
      return last.role === "tool"
        ? sseFrames({ role: "assistant", content: "## 结论\n目录已列出，子代理完成。" }, "stop")
        : sseFrames(toolCallDelta("tc_child_ls", "ls", { path: "." }), "tool_calls");
    }
    assert.match(call.system, new RegExp(PARENT_PREAMBLE));
    parentCalls.push(call);
    if (last.role === "tool") {
      return sseFrames({ role: "assistant", content: "主代理汇总完成。" }, "stop");
    }
    // Turn 2 asks for a single job; turn 1 delegates two in parallel.
    const secondTurn = String(last.content || "").includes("第二轮");
    return sseFrames(
      toolCallDelta(
        secondTurn ? "tc_parent_subagent_single" : "tc_parent_subagent",
        "subagent",
        secondTurn
          ? { agent: "explore", task: "单任务再看一眼" }
          : { tasks: [{ agent: "explore", task: "列出当前工作区" }, { agent: "explore", task: "再查一遍" }] },
        secondTurn ? "再派一个子代理复查。" : "让我派两个子代理并行探查。",
      ),
      "tool_calls",
    );
  });

  const session = manager.create({ session_id: sessionId, title: "Kernel Task 子代理", preset: "collaborate" });
  await session.say({ content: "帮我并行检查这个项目" });
  await session.waitForIdle();

  const snap = session.snapshot();
  assert.equal(snap.state, "ready", snap.error || "");
  assert.equal(snap.error, null);
  const assistant = snap.messages.at(-1);
  assert.equal(assistant.content, "让我派两个子代理并行探查。\n\n主代理汇总完成。");
  assert.ok(assistant.meta.tools_used.includes("subagent"));

  // HarnessSession compatibility: one subagent_call timeline entry, two subruns.
  const subagentCalls = assistant.meta.timeline.filter((item) => item.type === "subagent_call");
  assert.equal(subagentCalls.length, 1);
  assert.equal(subagentCalls[0].mode, "parallel");
  assert.equal(subagentCalls[0].ok, true);
  assert.equal(subagentCalls[0].subrun_ids.length, 2);

  assert.deepEqual(snap.subruns.map((run) => run.agent), ["explore", "explore"]);
  for (const run of snap.subruns) {
    assert.equal(run.status, "done");
    assert.match(String(run.result), /目录已列出，子代理完成。/);
    assert.equal(typeof run.usage?.input, "number", "subrun usage is reported in the pi shape");
    assert.equal(typeof run.usage?.output, "number");
    assert.ok(run.events.some((evt) => evt.type === "tool_start" && evt.tool === "ls"), "child tool activity is bridged");
    assert.ok(run.events.some((evt) => evt.type === "tool_end" && evt.tool === "ls"));
  }

  // Tool surfaces: children never see `subagent`; the parent always does.
  assert.equal(childCalls.length, 4, "two children x (ls call + final answer)");
  assert.ok(parentCalls.length >= 2 && parentCalls.every((call) => call.tools.includes("subagent")));
  for (const call of childCalls) {
    assert.ok(!call.tools.includes("subagent"), "a task is a leaf and cannot delegate");
    assert.ok(!call.tools.includes("task"));
    assert.ok(!call.tools.some((name) => /^(?:write|edit|bash|powershell)$/.test(name)), "explore is read-only");
  }
  assert.ok(calls.length >= 6);

  // kernel_tasks: one durable row per delegated job, on its own `task:` session.
  const taskStore = new TaskStore({ dbPath: kernelDbPath() });
  const kernelStore = new SessionStore({ dbPath: kernelDbPath() });
  try {
    const tasks = taskStore.listTasks().filter((task) => task.lane === "explore");
    assert.equal(tasks.length, 2, "one kernel_tasks row per delegated job");
    for (const task of tasks) {
      assert.equal(task.status, "completed", task.error || "");
      assert.match(String(task.sessionId), /^task:/, "task sessions live in the `task:` namespace");
      assert.match(task.description, /^子代理 explore/);
      assert.equal(task.error, null);
      assert.equal(task.threadId, sessionId);
      assert.match(String(task.result), /目录已列出，子代理完成。/);
      assert.equal(task.meta.toolCallId, "tc_parent_subagent");
      // The task ran on a real kernel session with its own `ls` tool message.
      const messages = kernelStore
        .getBranch(task.sessionId)
        .filter((entry) => entry.kind === "message")
        .map((entry) => entry.payload.message);
      assert.deepEqual(messages.map((message) => message.role), ["user", "assistant", "tool", "assistant"]);
      const toolMessage = messages.find((message) => message.role === "tool");
      assert.equal(toolMessage.toolName, "ls");
      assert.equal(toolMessage.isError, false);
    }
    // The subrun ids the UI saw are the same ids the TaskStore persisted.
    assert.deepEqual(
      [...snap.subruns.map((run) => run.run_id)].sort(),
      tasks.map((task) => task.id).sort(),
    );

    /* turn 2 — single mode, reusing the same TaskManager/backend */
    await session.say({ content: "第二轮：再派一个子代理复查" });
    await session.waitForIdle();

    const snap2 = session.snapshot();
    assert.equal(snap2.state, "ready", snap2.error || "");
    assert.equal(snap2.messages.at(-1).content, "再派一个子代理复查。\n\n主代理汇总完成。");
    assert.equal(snap2.subruns.length, 3, "the second turn added one more subrun");
    const lastRun = snap2.subruns.at(-1);
    assert.equal(lastRun.status, "done");
    assert.equal(lastRun.agent, "explore");
    assert.match(String(lastRun.result), /目录已列出，子代理完成。/);
    const singleCall = snap2.messages.at(-1).meta.timeline.find((item) => item.type === "subagent_call");
    assert.equal(singleCall.mode, "single");
    assert.equal(singleCall.ok, true);
    assert.equal(singleCall.subrun_ids.length, 1);

    const allTasks = taskStore.listTasks().filter((task) => task.lane === "explore");
    assert.equal(allTasks.length, 3, "the second turn persisted its own task row");
    const single = allTasks.at(-1);
    assert.equal(single.status, "completed");
    assert.match(String(single.sessionId), /^task:/);
    assert.match(single.description, /^子代理 explore：单任务再看一眼/);
    assert.equal(single.meta.toolCallId, "tc_parent_subagent_single");
    assert.equal(childCalls.length, 6, "one more child ran in the second turn");
  } finally {
    taskStore.close();
    kernelStore.close();
  }
});

/* ------------------------- 4. kernel subagent tool: chain, failure, validation */

/** One scripted model step that only answers with text. */
function textStep(text) {
  const usage = { input: 12, output: 8, cacheRead: 0, totalPromptTokens: 12, total: 20, cost: 0 };
  return [
    { type: "text_delta", delta: text },
    { type: "finish", reason: "stop", message: { content: [{ type: "text", text }], stopReason: "stop", usage } },
  ];
}

/** Scripted ModelGateway stand-in: `scripts[i]` is the event list of the i-th call. */
function scriptedGateway(scripts) {
  const requests = [];
  let index = 0;
  return {
    requests,
    stream(request) {
      const script = scripts[index];
      index += 1;
      requests.push(request);
      return (async function* stream() {
        if (!script) throw new Error(`没有第 ${index} 次模型调用的脚本`);
        for (const item of script) yield item;
      })();
    },
  };
}

/**
 * A `createKernelSubagentTool` wired to a real TaskManager over private stores.
 * @param {import("node:test").TestContext} t
 */
function taskToolHarness(t, scripts) {
  const suffix = Math.random().toString(16).slice(2, 8);
  const taskStore = new TaskStore({ dbPath: path.join(TEST_DATA_ROOT, "data", `kernel-p2p3-tool-${suffix}-tasks.db`) });
  const sessionStore = new SessionStore({ dbPath: path.join(TEST_DATA_ROOT, "data", `kernel-p2p3-tool-${suffix}-sessions.db`) });
  t.after(() => {
    taskStore.close();
    sessionStore.close();
  });

  const registry = new ToolRegistry();
  registry.register({
    name: "ls",
    description: "ls fake tool",
    parameters: { type: "object", properties: {} },
    readOnly: true,
    execute: async () => "ls 结果",
  });
  // A leaf task must never receive the delegation tools, even though the shared
  // registry carries them (TaskRunner filters them out).
  for (const name of ["subagent", "task"]) {
    registry.register({
      name,
      description: `${name} fake tool`,
      parameters: { type: "object", properties: {} },
      execute: async () => `${name} 不应可达`,
    });
  }

  const gateway = scriptedGateway(scripts);
  const taskManager = new TaskManager({
    store: taskStore,
    sessionStore,
    gateway,
    toolRegistry: registry,
    makeToolExecutor: ({ registry: sub }) => new ToolExecutor({ registry: sub }),
    cwd: "",
    profiles: [{ name: "explore", description: "", systemPrompt: "你是 explore。", tools: "all", readOnly: false }],
    maxConcurrency: 2,
    maxTasks: 8,
  });
  t.after(() => taskManager.dispose());

  const lifecycle = [];
  const runner = {
    sessionId: "kernel-p2p3-tool-session",
    runnerKey: "main",
    modelId: MODEL_ID,
    _handleSubagentLifecycle: (kind, payload) => lifecycle.push({ kind, payload }),
    // The tool must never touch the pi path.
    _spawnChild: () => {
      throw new Error("the kernel subagent tool must not spawn pi children");
    },
  };
  const tool = createKernelSubagentTool({
    runner,
    taskManager,
    profiles: taskManager.profiles,
    availableAgents: [{ name: "explore", description: "只读侦察", tools: "all", readOnly: false }],
  });
  return { tool, taskManager, taskStore, lifecycle, gateway };
}

test("kernel subagent tool: validation, chain interpolation, skipped steps and lifecycle bridging", { timeout: 30000 }, async (t) => {
  const { tool, taskManager, lifecycle, gateway } = taskToolHarness(t, [
    textStep("第一步结果"),
    textStep("第二步结果"),
    [], // empty stream → "模型返回了空响应" → the first chain step fails
  ]);

  /* pi-tool compatible surface */
  assert.equal(tool.name, "subagent");
  assert.ok(tool.label && tool.description.includes("子代理"));
  assert.equal(tool.parameters.type, "object");
  assert.deepEqual(Object.keys(tool.parameters.properties).sort(), ["agent", "chain", "handoff", "task", "tasks"]);

  /* validation messages are the pi tool's */
  await assert.rejects(() => tool.execute({}, {}), /subagent 需要提供 task（单任务）、tasks（并行）或 chain（顺序链）之一。/);
  await assert.rejects(() => tool.execute({ task: "x", tasks: [{ task: "y" }] }, {}), /只能提供一种模式/);
  await assert.rejects(() => tool.execute({ tasks: [{ agent: "explore", task: "   " }] }, {}), /task 不能为空/);
  await assert.rejects(() => tool.execute({ task: "x".repeat(12001) }, {}), /task 过长/);
  await assert.rejects(
    () => tool.execute({ tasks: Array.from({ length: 9 }, () => ({ task: "y" })) }, {}),
    /并行子任务最多 8 个/,
  );
  await assert.rejects(
    () => tool.execute({ agent: "nope", task: "看看" }, {}),
    /未知或不可用的子代理类型「nope」。可用：explore。/,
  );

  /* chain: `{previous}` interpolation, one task per step, run_id === task id */
  const chained = await tool.execute({
    chain: [{ agent: "explore", task: "先做 A" }, { agent: "explore", task: "基于 {previous} 做 B" }],
  }, { toolCallId: "tc_chain" });
  assert.equal(chained.isError, undefined, "a fully successful chain is not an error");
  assert.equal(chained.details.mode, "chain");
  assert.equal(chained.details.runs.length, 2);
  assert.ok(chained.details.runs.every((run) => run.status === "done"));
  assert.equal(chained.details.runs[0].result, "第一步结果");
  assert.equal(chained.details.runs[1].result, "第二步结果");
  assert.match(chained.details.runs[1].task, /基于 第一步结果 做 B/, "the second step saw the previous result");
  assert.match(chained.content[0].text, /## 子任务 1\/2 · explore/);
  assert.match(chained.content[0].text, /## 子任务 2\/2 · explore/);
  assert.equal(typeof chained.usage?.input, "number", "the summed pi usage rides along");
  assert.equal(chained.usage.input, 24);

  const tasks = taskManager.list();
  assert.equal(tasks.length, 2);
  assert.ok(tasks.every((task) => task.lane === "explore" && task.status === "completed"));
  assert.match(tasks[1].prompt, /基于 第一步结果 做 B/);
  assert.deepEqual(
    chained.details.runs.map((run) => run.run_id),
    tasks.map((task) => task.id),
    "run_id is the durable task id",
  );
  assert.equal(tasks[0].meta.threadId, "kernel-p2p3-tool-session");
  assert.equal(tasks[0].meta.toolCallId, "tc_chain");

  /* lifecycle bridge: started → activity → finished, in the pi payload shape */
  const kinds = lifecycle.map((item) => item.kind);
  assert.deepEqual(kinds.filter((kind) => kind === "started").length, 2);
  assert.deepEqual(kinds.filter((kind) => kind === "finished").length, 2);
  const started = lifecycle.find((item) => item.kind === "started");
  assert.equal(started.payload.mode, "chain");
  assert.equal(started.payload.tool_call_id, "tc_chain");
  assert.equal(started.payload.run_id, tasks[0].id);
  const finished = lifecycle.find((item) => item.kind === "finished" && item.payload.run_id === tasks[0].id);
  assert.equal(finished.payload.status, "done");
  assert.equal(finished.payload.result, "第一步结果");
  assert.equal(typeof finished.payload.usage.input, "number");
  assert.equal(finished.payload.usage.cost.total, 0);
  assert.ok(Array.isArray(finished.payload.activity));

  /* a failed step skips the rest and marks the tool result as an error */
  const broken = await tool.execute({
    chain: [{ agent: "explore", task: "会失败的一步" }, { agent: "explore", task: "永远不会执行" }],
  }, { toolCallId: "tc_chain_fail" });
  assert.equal(broken.isError, true);
  assert.deepEqual(broken.details.runs.map((run) => run.status), ["error", "skipped"]);
  assert.equal(broken.details.runs[0].failed_step, 1);
  assert.equal(broken.details.runs[1].run_id, null, "a skipped step never opens a task record");
  assert.match(broken.content[0].text, /状态：失败/);
  assert.match(broken.content[0].text, /前一步子任务未成功，未执行/);
  assert.equal(taskManager.list().length, 3, "only the executed step got a kernel_tasks row");
  const failedTask = taskManager.list().at(-1);
  assert.equal(failedTask.status, "failed");
  assert.match(String(failedTask.error), /空响应|脚本/, "the model never produced a report");

  /* single mode failure is an error too */
  const singleFail = await tool.execute({ agent: "explore", task: "再失败一次" }, { toolCallId: "tc_single_fail" });
  assert.equal(singleFail.isError, true);
  assert.equal(singleFail.details.mode, "single");
  assert.equal(singleFail.details.runs[0].status, "error");
  assert.match(singleFail.content[0].text, /## 子代理 explore/);

  assert.ok(gateway.requests.length >= 4, "every model call went through the scripted gateway");
});
