/**
 * H-11 (b) wiring — 「同轮工具面放宽」.
 *
 * The module side (`HarnessRunner._recordSkillInvoke` → `invokedSkillToolNames`,
 * `kernel_backend._allowedToolNames` honouring it) was already in place; the
 * production path was not: `_runPrompt` computed the canonical tool specs
 * ONCE before `TurnRunner.run()`, so a skill invoked in step N only widened
 * the request of the NEXT prompt, not step N+1 of the same turn.
 *
 * This test drives the real `HarnessRunner + createKernelBackend` and asserts
 * the request sent right after the invoke (same turn) already carries the
 * skill's allowed-tools — while the H-10 identity property (unchanged surface
 * → identical specs array object) still holds.
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { test } from "node:test";

const { HarnessRunner, SKILL_INVOKE_TOOL_NAME } = await import("../src/harness/runner.js");
const { createKernelBackend, LONG_THREAD_TOKENS } = await import("../src/harness/kernel_backend.js");

/**
 * Same fake gateway protocol as tests/tool_catalog_skills_memory_dir.test.mjs
 * (kernel `ModelStreamEvent`s; tool calls are read from `finish.message`).
 * Records the tool names + system of every request and, for the identity
 * check, the exact `tools` array object each request received.
 */
function fakeGateway(script) {
  const requests = [];
  const stream = async function* (request) {
    requests.push({
      tools: (request.tools || []).map((spec) => spec.name),
      toolsArray: request.tools,
      system: String(request.system ?? ""),
    });
    const step = script[requests.length - 1] || { text: "done" };
    const usage = { input: 10, output: 5, totalPromptTokens: 10, total: 15, cost: 0, cacheHitRatePct: 0 };
    const text = String(step.text ?? "");
    const content = [];
    if (step.toolCall) {
      const { id, name, args = {} } = step.toolCall;
      yield { type: "tool_call_start", id, name };
      yield { type: "tool_call_end", id, name, args };
      content.push({ type: "tool_call", id, name, args });
    }
    if (text) {
      yield { type: "text_delta", delta: text };
      content.push({ type: "text", text });
    }
    yield {
      type: "finish",
      reason: step.toolCall ? "tool_calls" : "stop",
      message: { role: "assistant", content, stopReason: step.toolCall ? "tool_calls" : "stop", usage },
    };
  };
  return { stream, requests };
}

/** A skill whose allowed-tools name a tool that is NOT in the active surface. */
function skillFixture() {
  const skills = {
    list: () => [{ name: "deploy", description: "d" }],
    get: (name) => (name === "deploy" ? { name, description: "d", allowed_tools: ["task_file_read"] } : null),
  };
  const taskFileReadCalls = [];
  const taskFileRead = {
    name: "task_file_read",
    description: "read task file",
    parameters: { type: "object", properties: {} },
  };
  // Harness custom-tool convention: execute(toolCallId, params, signal, onUpdate).
  taskFileRead.execute = async (toolCallId, params) => {
    taskFileReadCalls.push({ toolCallId, params });
    return { content: [{ type: "text", text: "file" }] };
  };
  return { skills, taskFileRead, taskFileReadCalls };
}

let harnessSeq = 0;

/** Real HarnessRunner + real kernel backend, wired the way `_createKernelSession` does. */
async function makeHarness(t, script, { contextTokens } = {}) {
  const { skills, taskFileRead, taskFileReadCalls } = skillFixture();
  const gateway = fakeGateway(script);
  harnessSeq += 1;
  const runner = new HarnessRunner({
    sessionId: `h11-wire-${harnessSeq}`,
    skills,
    engine: { modelGateway: gateway, defaultModel: { id: "fake-model", contextWindow: 200_000 } },
    model: "fake-model",
    allowSubagents: false,
    customTools: [],
  });
  // `skill_invoke` comes from the real resolveCustomTools (skillTools(skills));
  // the skill's tool exists in the registry but is kept OUT of the active
  // surface — it can only arrive through the invoked skill's allowed-tools.
  const realResolve = runner.resolveCustomTools.bind(runner);
  runner.resolveCustomTools = () => [...realResolve(), taskFileRead];
  const realActive = runner.activeToolNames.bind(runner);
  runner.activeToolNames = () => realActive().filter((name) => name !== "task_file_read");
  if (contextTokens) runner.contextTokens = contextTokens;
  const backend = await createKernelBackend(runner);
  // Production wiring: `runner.session` is the backend, so `_recordSkillInvoke`
  // can drop its registry cache at `tool_end`.
  runner.session = backend;
  const events = [];
  backend._listeners.add((event) => events.push(event));
  t.after(() => {
    backend.dispose();
    runner.dispose();
  });
  return { runner, backend, gateway, events, taskFileReadCalls };
}

test("H-11 (b) wire：invoke 技能后，同一轮的下一步请求 tools 含技能声明的工具（不等下一条消息）", async (t) => {
  // Step 1 (same turn): the model invokes the skill. Step 2 (SAME turn, right
  // after skill_invoke's tool_end): the model calls the skill's tool. Both
  // requests belong to ONE backend.prompt() call.
  const script = [
    { toolCall: { id: "s1", name: SKILL_INVOKE_TOOL_NAME, args: { name: "deploy" } } },
    { toolCall: { id: "s2", name: "task_file_read", args: { file_id: "f1" } } },
    { toolCall: { id: "s3", name: "task_file_read", args: { file_id: "f2" } } },
    { text: "done" },
  ];
  const { runner, backend, gateway, events, taskFileReadCalls } = await makeHarness(t, script);

  await backend.prompt("run deploy");

  // Exactly one prompt → one TurnRunner.run(); three model steps inside it.
  assert.equal(gateway.requests.length, 4, "工具调用后每步恰好多发一次模型请求（共 3 次工具调用 + 1 次文本）");

  // Before the invoke: the skill tool is absent, skill_invoke is present.
  assert.ok(!gateway.requests[0].tools.includes("task_file_read"), "invoke 前的请求不含技能工具");
  assert.ok(gateway.requests[0].tools.includes(SKILL_INVOKE_TOOL_NAME), "invoke 前的请求含 skill_invoke");

  // The invoke really ran through the kernel executor and was recorded at the source.
  const end = events.find((e) => e.type === "tool_end" && e.tool === SKILL_INVOKE_TOOL_NAME);
  assert.ok(end && end.error === false, "skill_invoke 经真实事件路径成功结束");
  assert.deepEqual(runner.invokedSkills(), ["deploy"], "线程级已 invoke 技能集合已更新");

  // THE assertion: the next request of the SAME turn carries the skill's tool.
  assert.ok(
    gateway.requests[1].tools.includes("task_file_read"),
    "invoke 后同一轮的下一步请求 tools 含技能声明的工具",
  );
  assert.ok(gateway.requests[1].tools.includes("read"), "原有工具保持");
  assert.ok(gateway.requests[1].tools.includes(SKILL_INVOKE_TOOL_NAME), "skill_invoke 仍在工具面");

  // And the widened tool really executes through the widened surface.
  const readEnd = events.find((e) => e.type === "tool_end" && e.tool === "task_file_read");
  assert.ok(readEnd && readEnd.error === false, "同轮内技能工具经放宽后的工具面执行成功");
  assert.equal(taskFileReadCalls.length, 2);
  assert.deepEqual(taskFileReadCalls[0].params, { file_id: "f1" });
});

test("H-11 (b) wire：工具面未变时每步拿到同一个 specs 数组对象（H-10 低水位性质不被打破）", async (t) => {
  const { backend, gateway } = await makeHarness(
    t,
    [{ text: "a" }, { text: "b" }, { text: "c" }],
    { contextTokens: () => 1000 },
  );
  await backend.prompt("one");
  await backend.prompt("two");
  await backend.prompt("three");
  assert.equal(gateway.requests.length, 3);
  assert.equal(gateway.requests[0].toolsArray, gateway.requests[1].toolsArray, "低水位：两次 prompt 拿到同一个数组对象");
  assert.equal(gateway.requests[1].toolsArray, gateway.requests[2].toolsArray);
  assert.ok(gateway.requests[0].toolsArray.length > 0);
});

test("H-11 (b) wire：高水位时技能工具同样在同轮下一步进入请求（不会因裁剪被 deferred）", async (t) => {
  const script = [
    { toolCall: { id: "s1", name: SKILL_INVOKE_TOOL_NAME, args: { name: "deploy" } } },
    { text: "done" },
  ];
  const { backend, gateway } = await makeHarness(t, script, { contextTokens: () => LONG_THREAD_TOKENS + 1 });
  await backend.prompt("run deploy");
  assert.ok(gateway.requests[0].tools.includes(SKILL_INVOKE_TOOL_NAME));
  assert.ok(gateway.requests[1].tools.includes("task_file_read"), "高水位下技能工具仍进入同轮下一步请求");
  assert.deepEqual(backend._deferredToolNames, [], "技能工具不再 deferred");
});
