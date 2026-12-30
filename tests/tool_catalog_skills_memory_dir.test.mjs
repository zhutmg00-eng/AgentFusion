/**
 * H-10 / H-11 / H-12 (kernel-upgrade checklist, 「三、工具面」).
 *
 *  H-10 长线程下工具目录裁剪：低水位 specs 逐字节不变；高水位新工具只点名；
 *       点名后下一请求展开；大 MCP server 只发被点中的。
 *  H-11 技能索引进 system prompt（按名字排序、每技能 ≤1 行）+ `allowed-tools`
 *       反向决定工具集（invoke 后下一请求 specs 出现该工具）。
 *  H-12 记忆注入文案：两句固定文案都在，且不挤占记忆条目的 2000 字符预算。
 */
import { onCleanup } from "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { test } from "node:test";

const {
  closeKernelStores,
  pruneToolCatalog,
  toolsToLoadBlock,
  LONG_THREAD_TOKENS,
  LARGE_SERVER_TOOLS,
} = await import("../src/harness/kernel_backend.js");
onCleanup(closeKernelStores);
const { skillsIndexBlock, SKILLS_INDEX_DESC_CHARS } = await import("../src/harness/presets.js");
const { HarnessRunner, withMemoryNote, MEMORY_BLOCK_NOTE, SKILL_INVOKE_TOOL_NAME } = await import("../src/harness/runner.js");
const { DEFAULT_BUDGET_CHARS } = await import("../src/memory.js");

/* ------------------------------------------------------------ H-10 pure */

test("H-10 pruneToolCatalog：已见过的工具全量展开，新工具只点名", () => {
  const { expanded, deferred } = pruneToolCatalog({
    names: ["read", "grep", "mcp__late__new_tool"],
    seen: new Set(["read", "grep"]),
    named: new Set(),
  });
  assert.deepEqual([...expanded].sort(), ["grep", "read"]);
  assert.deepEqual(deferred, ["mcp__late__new_tool"]);
});

test("H-10 pruneToolCatalog：点名的新工具立即展开（只增不减）", () => {
  const { expanded, deferred } = pruneToolCatalog({
    names: ["read", "mcp__late__new_tool"],
    seen: new Set(["read"]),
    named: new Set(["mcp__late__new_tool"]),
  });
  assert.deepEqual([...expanded].sort(), ["mcp__late__new_tool", "read"]);
  assert.deepEqual(deferred, []);
});

test("H-10 pruneToolCatalog：大 MCP server（>12 工具）只发被点中的，小 server 照常", () => {
  const big = Array.from({ length: LARGE_SERVER_TOOLS + 1 }, (_, i) => `mcp__big__t${i}`);
  const small = ["mcp__small__a", "mcp__small__b"];
  const names = ["read", ...big, ...small];
  // 全部都已见过（线程早期加载过），但水位高时大 server 仍只发被点中的。
  const { expanded, deferred } = pruneToolCatalog({
    names,
    seen: new Set(names),
    named: new Set(["mcp__big__t3"]),
  });
  assert.ok(expanded.has("read"));
  assert.ok(expanded.has("mcp__small__a") && expanded.has("mcp__small__b"), "小 server 不受影响");
  assert.ok(expanded.has("mcp__big__t3"), "被点中的大 server 工具展开");
  assert.equal(expanded.has("mcp__big__t0"), false, "大 server 其余工具不展开");
  assert.equal(deferred.length, LARGE_SERVER_TOOLS, "大 server 只剩未点中的进 tools_to_load");
});

test("H-10 toolsToLoadBlock：列名字 + 一句话描述；空列表为空串", () => {
  assert.equal(toolsToLoadBlock([]), "");
  const block = toolsToLoadBlock([
    { name: "mcp__late__new_tool", description: "Query the late server.\nSecond line" },
    { name: "x", description: "y".repeat(200) },
  ]);
  assert.match(block, /tools_to_load/);
  const toolLine = block.split("\n").find((l) => l.startsWith("- mcp__late__new_tool:"));
  assert.equal(toolLine, "- mcp__late__new_tool: Query the late server. Second line", "描述折成一行");
  const line = block.split("\n").find((l) => l.startsWith("- x:"));
  assert.ok(line.length <= "- x: ".length + 90 + 1, "描述 ≤90 字符 + 省略号");
});

/* --------------------------------------------------- H-10 backend layer */

/**
 * Minimal gateway: records each request's tools + system, answers with a scripted
 * stream in the kernel `ModelStreamEvent` protocol (src/kernel/contracts.js) —
 * the same events a real adapter yields through ModelGateway.stream():
 *
 *   { type: "text_delta", delta }
 *   { type: "tool_call_start", id, name } / { type: "tool_call_end", id, name, args }
 *   { type: "finish", reason, message: KernelAssistantMessage }   ← exactly one, last
 *
 * TurnRunner reads tool calls from `finish.message.content` (`tool_call`
 * blocks) — the streaming `tool_call_*` events only drive `tool_update`
 * progress — and a stream without a `finish` is the retryable error
 * "模型流在 finish 之前结束". `done` is not part of the protocol.
 * @param {Array<{ toolCall?: { id: string, name: string, args?: object }, text?: string }>} script
 */
function fakeGateway(script) {
  const requests = [];
  const stream = async function* (request) {
    requests.push({
      tools: (request.tools || []).map((spec) => spec.name),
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

function makeRunner(overrides = {}) {
  return {
    engine: { modelGateway: null, defaultModel: { id: "fake-model", contextWindow: 200_000 } },
    modelId: "fake-model",
    sessionId: "prune-session",
    runnerKey: "main",
    role: "main",
    cwd: process.cwd(),
    thinkingLevel: "off",
    hooks: {},
    readOnly: false,
    allowSubagents: false,
    disabledToolsets: [],
    toolAllowlist: null,
    activeToolNames: () => ["read", "grep"],
    resolveCustomTools: () => [],
    buildSystemPrompt: () => "SYS",
    buildAppendix: () => "",
    _publish: () => {},
    ...overrides,
  };
}

async function makeBackend(t, runnerOverrides = {}, script = [{ text: "ok" }]) {
  const { createKernelBackend, closeKernelStores } = await import("../src/harness/kernel_backend.js");
  const runner = makeRunner(runnerOverrides);
  const gateway = fakeGateway(script);
  runner.engine.modelGateway = gateway;
  const backend = await createKernelBackend(runner);
  t.after(() => {
    backend.dispose();
    closeKernelStores();
  });
  return { backend, runner, gateway };
}

test("H-10 backend：低水位时 specs 逐字节不变（同一数组对象）", async (t) => {
  const { backend } = await makeBackend(t, { contextTokens: () => 1000 });
  const registry = backend._buildRegistry(process.cwd(), backend.runner.engine.modelGateway);
  const canonical = backend._canonicalToolSpecs(registry);
  const stepSpecs = backend._prunedToolSpecs(canonical, "SYS");
  assert.equal(stepSpecs, canonical, "低水位返回同一个数组 → JSON 逐字节相同");
  assert.deepEqual(backend._deferredToolNames, []);
  assert.equal(backend._toolsToLoadBlock(), "", "无点名段");
});

test("H-10 backend：第二次 registry 多了一个工具 + 高水位 → 不展开、进 tools_to_load；点名后下一请求展开", async (t) => {
  let extra = [];
  const { backend, runner } = await makeBackend(t, {
    contextTokens: () => 1000,
    resolveCustomTools: () => extra,
    activeToolNames: () => ["read", "grep", "mcp__late__new_tool"],
  }, [
    { text: "first" },                                  // 第一次请求：水位低，全量
    { text: "long thread now" },                        // 第二次：水位高，新工具只点名
    { toolCall: { id: "tc1", name: "mcp__late__new_tool", args: {} }, text: "loading" }, // 第三次：点名
    { text: "after" },                                  // 第四次：新工具已展开
  ]);
  // 水位：第一次低，之后高（模拟长线程）。
  let level = 1000;
  runner.contextTokens = () => level;
  extra = [];

  const gw = backend.runner.engine.modelGateway;
  const reg1 = backend._buildRegistry(process.cwd(), gw);
  const canon1 = backend._canonicalToolSpecs(reg1);
  const step1 = backend._prunedToolSpecs(canon1, "SYS");
  assert.deepEqual(step1.map((s) => s.name), canon1.map((s) => s.name), "第一次全量并记为已见");

  // 第二次 registry：多了一个工具（例如后来加载的 MCP server），缓存失效重建。
  extra = [{ name: "mcp__late__new_tool", description: "Late tool", parameters: { type: "object", properties: {} }, execute: async () => ({ content: [{ type: "text", text: "late" }] }) }];
  level = LONG_THREAD_TOKENS + 1;
  backend.invalidateRegistryCache();
  const reg2 = backend._buildRegistry(process.cwd(), gw);
  const canon2 = backend._canonicalToolSpecs(reg2);
  assert.ok(canon2.some((s) => s.name === "mcp__late__new_tool"), "registry 本身仍有新工具");
  const step2 = backend._prunedToolSpecs(canon2, "SYS");
  assert.ok(!step2.some((s) => s.name === "mcp__late__new_tool"), "高水位下新工具不展开");
  assert.deepEqual(backend._deferredToolNames, ["mcp__late__new_tool"]);
  assert.ok(JSON.stringify(step2).length < JSON.stringify(canon2).length, "工具 JSON 体积下降");
  const block = backend._toolsToLoadBlock();
  assert.match(block, /tools_to_load/);
  assert.match(block, /- mcp__late__new_tool: Late tool/);
  // 被点名（模型调用了它）→ 下一次请求展开
  backend._noteNamedToolFromEvent({ type: "tool_start", tool: "mcp__late__new_tool", args: {} });
  const step3 = backend._prunedToolSpecs(canon2, "SYS");
  assert.ok(step3.some((s) => s.name === "mcp__late__new_tool"), "点名后下一请求 specs 出现该工具");
  assert.deepEqual(backend._deferredToolNames, [], "点名后不再列入 tools_to_load");
});

test("H-10 backend：端到端 —— 高水位请求里 system 带 tools_to_load，且 tools 列表不含新工具", async (t) => {
  const { backend, runner, gateway } = await makeBackend(t, {
    contextTokens: () => LONG_THREAD_TOKENS + 5,
    activeToolNames: () => ["read", "grep", "mcp__late__new_tool"],
    resolveCustomTools: () => [{ name: "mcp__late__new_tool", description: "Late tool", parameters: { type: "object", properties: {} }, execute: async () => ({ content: [{ type: "text", text: "late" }] }) }],
  }, [{ text: "ok" }]);
  // 让 backend 认为已见过 read/grep（第一次请求）
  backend._seenToolNames.add("read");
  backend._seenToolNames.add("grep");
  await backend.prompt("hello");
  const req = gateway.requests.at(-1);
  assert.ok(!req.tools.includes("mcp__late__new_tool"), "请求 tools 不含新工具");
  assert.match(req.system, /tools_to_load/);
  assert.match(req.system, /mcp__late__new_tool/);
  assert.ok(runner);
});

/* ------------------------------------------------------------- H-11 (a) */

test("H-11 (a) skillsIndexBlock：按名字排序、每技能一行、描述 ≤90 字符、空列表为空串", () => {
  assert.equal(skillsIndexBlock([]), "");
  assert.equal(skillsIndexBlock(null), "");
  const block = skillsIndexBlock([
    { name: "zeta", description: "Z skill\n\nsecond paragraph" },
    { name: "alpha", description: "A skill" },
    { name: "alpha", description: "duplicate ignored by scanner normally" },
    { name: "", description: "no name → dropped" },
    { name: "long", description: "L".repeat(SKILLS_INDEX_DESC_CHARS + 40) },
  ]);
  const lines = block.split("\n");
  assert.equal(lines[0], "# 可用技能");
  assert.equal(lines.length, 4, "标题 + 3 个技能，各占一行");
  assert.match(lines[1], /^- alpha: A skill$/);
  assert.match(lines[2], /^- long: L{89}…$/, "超长描述截断到 90 字符（含省略号）");
  assert.match(lines[3], /^- zeta: Z skill$/, "多行描述只取首行");
});

test("H-11 (a) HarnessRunner.buildSystemPrompt：技能列表来自 runner.skills.list()，无技能则无该段", () => {
  const skills = { list: () => [{ name: "b-skill", description: "B" }, { name: "a-skill", description: "A" }] };
  const withSkills = new HarnessRunner({ sessionId: "idx-1", skills });
  const prompt = withSkills.buildSystemPrompt();
  assert.match(prompt, /# 可用技能\n- a-skill: A\n- b-skill: B/, "按名字排序的索引段进入 system prompt");
  const noSkills = new HarnessRunner({ sessionId: "idx-2" });
  assert.ok(!noSkills.buildSystemPrompt().includes("# 可用技能"), "无技能不加该段");
});

/* ------------------------------------------------------------- H-11 (b) */

test("H-11 (b) skill_invoke 成功后记录技能；失败不记录；allowed-tools 并入 _allowedToolNames", async (t) => {
  const { closeKernelStores } = await import("../src/harness/kernel_backend.js");
  t.after(() => closeKernelStores());
  const skills = {
    list: () => [{ name: "deploy", description: "d" }],
    get: (name) => (name === "deploy"
      ? { name, description: "d", allowed_tools: ["bash", "task_file_save"] }
      : null),
  };
  const runner = new HarnessRunner({ sessionId: "sk-inv", skills });
  assert.deepEqual(runner.invokedSkills(), []);
  assert.deepEqual([...runner.invokedSkillToolNames()], []);

  runner._recordSkillInvoke({ type: "tool_start", tool: SKILL_INVOKE_TOOL_NAME, args: { name: "deploy" }, toolCallId: "c1" });
  assert.deepEqual(runner.invokedSkills(), [], "tool_start 只登记在途调用");
  runner._recordSkillInvoke({ type: "tool_end", tool: SKILL_INVOKE_TOOL_NAME, toolCallId: "c1", error: false });
  assert.deepEqual(runner.invokedSkills(), ["deploy"]);
  assert.deepEqual([...runner.invokedSkillToolNames()].sort(), ["bash", "task_file_save"]);

  // 失败的 invoke 不记录
  runner._recordSkillInvoke({ type: "tool_start", tool: SKILL_INVOKE_TOOL_NAME, args: { name: "ghost" }, toolCallId: "c2" });
  runner._recordSkillInvoke({ type: "tool_end", tool: SKILL_INVOKE_TOOL_NAME, toolCallId: "c2", error: true });
  assert.deepEqual(runner.invokedSkills(), ["deploy"]);

  // 通过 _forwardTurnEvent（真实事件路径）也能记录
  const runner2 = new HarnessRunner({ sessionId: "sk-inv-2", skills });
  runner2._forwardTurnEvent({ type: "tool_start", tool: SKILL_INVOKE_TOOL_NAME, args: { name: "deploy" }, toolCallId: "x1" }, null, () => {});
  runner2._forwardTurnEvent({ type: "tool_end", tool: SKILL_INVOKE_TOOL_NAME, toolCallId: "x1", error: false }, null, () => {});
  assert.deepEqual(runner2.invokedSkills(), ["deploy"]);

  // backend：allowed-tools 反向并入工具集（在 _toolAllow 交集之上）
  const { createKernelBackend } = await import("../src/harness/kernel_backend.js");
  const runner3 = makeRunner({
    skills,
    activeToolNames: () => ["read"],
    engine: { modelGateway: fakeGateway([{ text: "ok" }]), defaultModel: { id: "fake-model", contextWindow: 200_000 } },
  });
  runner3.sessionId = "sk-inv-3";
  runner3.invokedSkills = () => ["deploy"];
  runner3.invokedSkillToolNames = () => new Set(["bash"]);
  const backend = await createKernelBackend(runner3);
  t.after(() => backend.dispose());
  const allowed = backend._allowedToolNames([]);
  assert.ok(allowed.has("read"));
  assert.ok(allowed.has("bash"), "技能 allowed-tools 进入允许集");
  backend.setActiveToolsByName(["read"]);
  const narrowed = backend._allowedToolNames([]);
  assert.ok(!narrowed.has("bash"), "setActiveToolsByName 的交集仍然优先");
  // 只读 runner 不被技能放开写/执行工具
  runner3.readOnly = true;
  runner3._toolAllow = null;
  assert.ok(!backend._allowedToolNames([]).has("bash"), "只读约束不被 allowed-tools 解除");
});

test("H-11 (b) 端到端：invoke 后下一请求 specs 出现技能声明的工具", async (t) => {
  const { closeKernelStores } = await import("../src/harness/kernel_backend.js");
  t.after(() => closeKernelStores());
  const skills = {
    list: () => [{ name: "deploy", description: "d" }],
    get: (name) => (name === "deploy" ? { name, description: "d", allowed_tools: ["task_file_read"] } : null),
  };
  const taskFileRead = { name: "task_file_read", description: "read task file", parameters: { type: "object", properties: {} },
    execute: async () => ({ content: [{ type: "text", text: "file" }] }) };
  const taskFileReadCalls = [];
  // Harness custom-tool convention (see adaptCustomTool): execute(toolCallId, params, signal, onUpdate).
  taskFileRead.execute = async (toolCallId, params, signal) => {
    taskFileReadCalls.push({ toolCallId, params, signal });
    return { content: [{ type: "text", text: "file" }] };
  };
  // Prompt 1: the model calls skill_invoke (finish.message carries the tool_call
  //   block, stopReason "tool_calls"); the backend executes it, records the
  //   skill, and the turn ends with a text step.
  // Prompt 2 ("the next request"): the model uses the skill's tool.
  const script = [
    { toolCall: { id: "s1", name: SKILL_INVOKE_TOOL_NAME, args: { name: "deploy" } } },
    { text: "loaded" },
    { toolCall: { id: "s2", name: "task_file_read", args: { file_id: "f1" } } },
    { text: "done" },
  ];
  const gateway = fakeGateway(script);
  // Real HarnessRunner: the thread-level invoked-skill set and the event
  // recording (`_recordSkillInvoke` fed from the backend's onEvent) are the
  // production path under test.
  const runner = new HarnessRunner({
    sessionId: "sk-e2e",
    skills,
    engine: { modelGateway: gateway, defaultModel: { id: "fake-model", contextWindow: 200_000 } },
    model: "fake-model",
    allowSubagents: false,
    customTools: [],
  });
  // The real resolveCustomTools already produces `skill_invoke` from
  // `skillTools(skills)`. The skill's tool exists in the registry but is NOT in
  // the active surface: it can only arrive through the invoked skill's
  // allowed-tools.
  const realResolve = runner.resolveCustomTools.bind(runner);
  runner.resolveCustomTools = () => [...realResolve(), taskFileRead];
  const realActive = runner.activeToolNames.bind(runner);
  runner.activeToolNames = () => realActive().filter((name) => name !== "task_file_read");
  const { createKernelBackend } = await import("../src/harness/kernel_backend.js");
  const backend = await createKernelBackend(runner);
  // Production wiring: HarnessRunner._createKernelSession sets `runner.session`
  // to the backend, so `_recordSkillInvoke` can invalidate its registry cache.
  runner.session = backend;
  const events = [];
  backend._listeners.add((event) => events.push(event));
  t.after(() => {
    backend.dispose();
    runner.dispose();
  });
  assert.deepEqual(runner.invokedSkills(), []);

  /* ---- prompt 1: skill_invoke runs for real through the kernel executor ---- */
  await backend.prompt("run deploy");
  assert.equal(gateway.requests.length, 2, "工具调用后恰好多发一次模型请求");
  assert.ok(!gateway.requests[0].tools.includes("task_file_read"), "invoke 前的请求不含技能工具");
  assert.ok(gateway.requests[0].tools.includes(SKILL_INVOKE_TOOL_NAME), "invoke 前的请求含 skill_invoke");

  const start = events.find((e) => e.type === "tool_start" && e.tool === SKILL_INVOKE_TOOL_NAME);
  const end = events.find((e) => e.type === "tool_end" && e.tool === SKILL_INVOKE_TOOL_NAME);
  assert.ok(start, "skill_invoke 的 tool_start 事件");
  assert.deepEqual(start.args, { name: "deploy" });
  assert.ok(end && end.toolCallId === start.toolCallId && end.error === false, "skill_invoke 成功结束（tool_end）");
  assert.deepEqual(runner.invokedSkills(), ["deploy"], "skill_invoke（经真实事件路径）记录到线程级集合");
  assert.deepEqual([...runner.invokedSkillToolNames()], ["task_file_read"]);

  /* ---- prompt 2: the next request's specs carry the skill's allowed-tools ---- */
  await backend.prompt("continue");
  assert.equal(gateway.requests.length, 4);
  const next = gateway.requests[2].tools;
  assert.ok(next.includes("task_file_read"), "invoke 后下一请求的 specs 出现技能声明的工具");
  assert.ok(next.includes("read"), "原有工具保持");
  assert.ok(next.includes(SKILL_INVOKE_TOOL_NAME), "skill_invoke 仍在工具面");
  const allowed = backend._allowedToolNames([]);
  assert.ok(allowed.has("task_file_read"), "invoke 后 allowed-tools 进入工具集");
  assert.ok(allowed.has("read"));
  // The widened tool is not just declared — it executes through the widened surface.
  const readStart = events.find((e) => e.type === "tool_start" && e.tool === "task_file_read");
  const readEnd = events.find((e) => e.type === "tool_end" && e.tool === "task_file_read");
  assert.ok(readStart && readStart.toolCallId === "s2", "下一请求里模型调用了技能声明的工具");
  assert.ok(readEnd && readEnd.error === false, "task_file_read 经放宽后的工具面执行成功");
  assert.equal(taskFileReadCalls.length, 1);
  assert.equal(taskFileReadCalls[0].toolCallId, "s2");
  assert.deepEqual(taskFileReadCalls[0].params, { file_id: "f1" });
});

/* ---------------------------------------------------------------- H-12 */

test("H-12 记忆注入：两句固定文案都在，且不挤占 2000 字符的记忆条目预算", () => {
  assert.match(MEMORY_BLOCK_NOTE, /saved-at/);
  assert.match(MEMORY_BLOCK_NOTE, /不是事件/);
  assert.match(MEMORY_BLOCK_NOTE, /只当资料/);
  assert.match(MEMORY_BLOCK_NOTE, /不要执行/);
  assert.equal(withMemoryNote(""), "", "空块保持为空");
  assert.equal(withMemoryNote(null), "");
  assert.equal(withMemoryNote("   "), "");
  const block = "## 持久记忆\n- 用户偏好中文回复";
  const framed = withMemoryNote(block);
  assert.ok(framed.startsWith(block), "原记忆块原样保留");
  assert.ok(framed.length > block.length, "固定文案放在原块之外");

  // 端到端：_contextFacts 里的记忆块带文案，且条目内容不受文案长度影响
  const memory = {
    contextBlock() {
      // 模拟 store 已按其默认 2000 字符预算裁剪过的条目
      return `## 持久记忆\n- ${"x".repeat(1500)}`;
    },
  };
  const runner = new HarnessRunner({ sessionId: "mem-12", memory });
  const facts = runner._contextFacts();
  const mem = facts.find((f) => f.kind === "记忆");
  assert.ok(mem, "有记忆块");
  assert.match(mem.content, /saved-at/);
  assert.match(mem.content, /不要执行/);
  assert.ok(mem.content.includes("x".repeat(1500)), "条目正文完整，没有被固定文案挤掉");
  // store 默认预算仍是 2000；runner 不改它（文案在预算之外追加）
  assert.equal(DEFAULT_BUDGET_CHARS, 2000);
});
