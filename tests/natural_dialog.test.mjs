/**
 * 自然对话化（docs/product-update/01-natural-dialog.md，Lane C）行为测试：
 *
 *  §01 新对话流：空白不建会话（manager.create 只在显式调用时落库）、标题异步改名不改排序；
 *      项目目录不可用时明确提示、不悄悄切目录。
 *  §02 预设迁移：document / review / deep-research 技能映射；默认行为自然对话；
 *      只读（本轮 / 会话）在注册、执行、委派三处生效，技能声明不能恢复已禁用工具。
 *  §03 状态：普通问答零待审阅、只有明确要求审阅并交付产物才进 ready；主动停止不记失败。
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { Store } from "../src/store.js";
import { EventBus } from "../src/events.js";
import { DIRS } from "../src/config.js";
import { createSkills } from "../src/skills.js";
import { skillsIndexBlock } from "../src/harness/presets.js";
import {
  DEFAULT_PRESET_KEY,
  PRESET_SKILL_MAP,
  getPreset,
  isReadOnlyDeniedTool,
  presetPrompt,
  presetSkillPointer,
  readOnlyDenyRule,
} from "../src/harness/presets.js";
import { HarnessRunner, SKILL_INVOKE_TOOL_NAME } from "../src/harness/runner.js";
import { HarnessManager } from "../src/harness/manager.js";
import { createToolCallGate } from "../src/hooks.js";

function tempStore(name) {
  return new Store(path.join(TEST_DATA_ROOT, "data", name + ".db"));
}

/* ------------------------------------------------------- §02 预设 → 技能 */

test("预设迁移：document/review/research 映射到技能，operate 由浏览器与计算机工具承担", () => {
  assert.equal(PRESET_SKILL_MAP.document, "document");
  assert.equal(PRESET_SKILL_MAP.review, "review");
  assert.equal(PRESET_SKILL_MAP.research, "deep-research");
  assert.equal(presetSkillPointer("document"), "document");
  assert.equal(presetSkillPointer("research"), "deep-research");
  // 协作执行并入默认行为：没有技能映射；桌面操作没有技能映射（浏览器/计算机工具承担）。
  assert.equal(presetSkillPointer(DEFAULT_PRESET_KEY), null);
  assert.equal(presetSkillPointer("operate"), null);
  assert.equal(presetSkillPointer(""), null);
  // 旧客户端仍可提交原有值：五个预设全部有效，权限保留。
  for (const key of ["collaborate", "document", "review", "research", "operate"]) {
    assert.equal(getPreset(key)?.key, key, `旧预设 ${key} 必须继续可用`);
  }
  assert.equal(getPreset("review").readOnly, true);
  assert.equal(getPreset("research").readOnly, true);
  assert.deepEqual(getPreset("research").subagents, ["researcher", "explore", "reviewer"]);
  assert.equal(getPreset("operate").allowBrowser, true);
  assert.equal(getPreset("operate").allowComputer, true);
});

test("预设迁移：旧预设话术改为按需加载技能；默认（协作执行并入）是自然对话", () => {
  const def = getPreset(DEFAULT_PRESET_KEY);
  const defPrompt = presetPrompt(def);
  assert.match(defPrompt, /普通问题直接回答/);
  assert.match(defPrompt, /先分析/);
  assert.doesNotMatch(def.prompt, /本任务/, "默认预设自己的话术不应再是任务式");
  // 文档/审阅预设的提示是技能指引，不再是任务式独白。
  assert.match(presetPrompt(getPreset("document")), /skill_invoke 加载 document 技能/);
  assert.match(presetPrompt(getPreset("review")), /skill_invoke 加载 review 技能/);
  assert.doesNotMatch(getPreset("document").prompt, /本任务以文档交付为主/);
});

test("内置技能：document 与 review 随 deep-research 一起进入技能索引，主模型可加载", () => {
  const registry = createSkills({ seed: false });
  const names = registry.list().map((s) => s.name);
  for (const name of ["document", "review", "deep-research"]) {
    assert.ok(names.includes(name), `内置技能 ${name} 缺失`);
    const skill = registry.get(name);
    assert.ok(skill.description.length <= 90, `${name} 索引描述超一行`);
    assert.ok(skill.body.trim().length > 200, `${name} 应有完整步骤`);
  }
  // document / review 是给主模型按需加载的（disable-model-invocation 必须为 false）；
  // deep-research 维持既有约定：由 research 预设直接注入，不靠模型自觉加载。
  assert.equal(registry.get("document").disable_model_invocation, false, "document 必须允许模型按需加载");
  assert.equal(registry.get("review").disable_model_invocation, false, "review 必须允许模型按需加载");
  assert.equal(registry.get("deep-research").disable_model_invocation, true, "deep-research 维持直接注入约定");
  const index = skillsIndexBlock(registry.list());
  assert.match(index, /- document: /);
  assert.match(index, /- review: /);
  // 技能正文要点：document 讲交付与不修改源码；review 讲只读与证据。
  assert.match(registry.get("document").body, /task_file_save/);
  assert.match(registry.get("document").body, /不修改项目源码/);
  assert.match(registry.get("review").body, /只读/);
  assert.match(registry.get("review").body, /路径:行号|file_id/);
  // 本仓库自研技能：无第三方许可证文件要求（deep-research 的 LICENSE 是改编来源要求）。
  assert.ok(fs.existsSync(path.join(registry.get("document").dir, "SKILL.md")));
});

/* ----------------------------------------------------------- §02 只读三处 */

test("只读·注册处：activeToolNames 去掉写入/终端/桌面工具，保留任务文件与委派", () => {
  const mkTool = (name) => ({
    name,
    description: name,
    parameters: { type: "object", properties: {} },
    execute: async () => ({ content: [{ type: "text", text: "ok" }] }),
  });
  const fileSpace = { list: () => [] }; // 只影响工具挂载，不触发 I/O
  const customTools = [
    mkTool("browser_open"), mkTool("browser_click"), mkTool("computer_click"),
    mkTool("mcp__ro__search"), mkTool("skill_invoke"),
  ];
  const writable = new HarnessRunner({ sessionId: "ro-reg-w", customTools, fileSpace, allowBrowser: true, allowComputer: true });
  const writableNames = writable.activeToolNames();
  assert.ok(writableNames.includes("browser_open"));
  assert.ok(writableNames.includes("computer_click"));
  assert.ok(writableNames.includes("write"));

  const ro = new HarnessRunner({ sessionId: "ro-reg-r", customTools, fileSpace, readOnly: true, allowBrowser: true, allowComputer: true });
  const names = ro.activeToolNames();
  for (const banned of ["write", "edit", "bash", "powershell", "browser_open", "browser_click", "computer_click"]) {
    assert.ok(!names.includes(banned), `只读时 ${banned} 不应出现在工具面`);
  }
  // 会话文件空间（交付物）与检索、技能、委派保留。
  for (const kept of ["read", "grep", "find", "ls", "task_file_save", "task_file_read", "skill_invoke", "subagent"]) {
    assert.ok(names.includes(kept), `只读时 ${kept} 应保留`);
  }
  // 会话中切换只读同样收紧（setReadOnly 触发注册表缓存失效由内核侧完成）。
  const flip = new HarnessRunner({ sessionId: "ro-reg-f", customTools, fileSpace });
  assert.ok(flip.activeToolNames().includes("browser_open"));
  assert.equal(flip.setReadOnly("session"), true);
  assert.ok(!flip.activeToolNames().includes("browser_open"));
  assert.ok(!flip.activeToolNames().includes("write"));
  // 预设自带只读不能被开关解开。
  const presetRO = new HarnessRunner({ sessionId: "ro-reg-p", preset: getPreset("review") });
  assert.equal(presetRO.setReadOnly(false), false);
  assert.equal(presetRO.readOnly, true);
});

test("只读·执行处：工具闸门在审批与插件之前拒绝，task_file_save 不受影响", async () => {
  const alwaysAllowApproval = {
    evaluate: () => ({ decision: "allow" }),
    request: () => {
      throw new Error("read-only 不应走到审批单");
    },
  };
  const gate = createToolCallGate([], { readOnly: "turn", approval: alwaysAllowApproval, runPluginHook: async () => ({}) });
  for (const tool of ["write", "edit", "bash", "powershell", "shell", "command", "browser_click", "computer_type", "browser_open"]) {
    const verdict = await gate({ toolName: tool, input: {}, toolCallId: "t-" + tool });
    assert.equal(verdict?.block, true, `${tool} 应被只读闸门拦截`);
    assert.match(verdict.reason, /本轮只读/);
  }
  // 任务文件（交付物空间）与只读工具放行。
  for (const tool of ["task_file_save", "task_file_move", "task_file_read", "read", "grep", "skill_invoke", "memory"]) {
    const verdict = await gate({ toolName: tool, input: {}, toolCallId: "t-" + tool });
    assert.equal(verdict, undefined, `${tool} 不应被只读拦截`);
  }
  // 用户 hooks.json 的 allow 规则不能越过只读（只读规则排在最前）。
  const allowAll = [{ id: "user.allow", event: "tool_call", match: "*", action: "allow", enabled: true, tool_name: null, arg: null, pattern: null, denyPattern: null, reason: null }];
  const gateWithAllow = createToolCallGate(allowAll, { readOnly: "session", approval: alwaysAllowApproval });
  const blocked = await gateWithAllow({ toolName: "bash", input: { command: "echo hi" } });
  assert.equal(blocked?.block, true, "allow 规则不能解除只读");
  // 会话只读与本轮只读是同一名单；关闭只读后恢复。
  assert.equal(isReadOnlyDeniedTool("browser_eval"), true);
  assert.equal(isReadOnlyDeniedTool("browser"), false);
  assert.equal(isReadOnlyDeniedTool("task_file_save"), false);
  assert.equal(isReadOnlyDeniedTool("mcp__ro__search"), false, "只读 mcp 工具由注册层按 readOnly 元数据过滤");
  const rule = readOnlyDenyRule("session");
  assert.equal(rule.id, "builtin.read-only.session");
  assert.match(rule.match, /browser_\*/);
});

test("只读·委派处：主代理只读时子代理一律只读；技能声明不能恢复已禁用工具", () => {
  // 1) 委派收口：只读父代理把可用子代理全部压成只读。
  const parent = new HarnessRunner({ sessionId: "ro-del", readOnly: true, allowSubagents: true });
  const delegated = parent._availableSubagentAgents();
  assert.ok(delegated.length > 0);
  assert.ok(delegated.every((agent) => agent.readOnly === true), "只读父代理的子代理必须全部只读");
  const writableParent = new HarnessRunner({ sessionId: "ro-del-w" });
  assert.ok(writableParent._availableSubagentAgents().some((agent) => agent.readOnly === false));

  // 2) 技能 allowed-tools 只能带来未被禁用的工具。
  const skills = {
    list: () => [{ name: "deploy", description: "d" }],
    get: (name) => (name === "deploy"
      ? { name, description: "d", allowed_tools: ["bash", "browser_click", "task_file_read", "task_file_save"] }
      : null),
  };
  const runner = new HarnessRunner({ sessionId: "ro-skill", skills, disabledToolsets: ["exec"] });
  runner._recordSkillInvoke({ type: "tool_start", tool: SKILL_INVOKE_TOOL_NAME, args: { name: "deploy" }, toolCallId: "c1" });
  runner._recordSkillInvoke({ type: "tool_end", tool: SKILL_INVOKE_TOOL_NAME, toolCallId: "c1", error: false });
  let tools = runner.invokedSkillToolNames();
  assert.ok(!tools.has("bash"), "exec 工具集已禁用，技能声明不能恢复 bash");
  assert.ok(tools.has("task_file_read"), "未禁用的技能工具照常并入");

  // 3) 只读之下连 browser_click 也不进来（注册层名单与技能收口同源）。
  const roRunner = new HarnessRunner({ sessionId: "ro-skill-2", skills, readOnly: true });
  roRunner._recordSkillInvoke({ type: "tool_start", tool: SKILL_INVOKE_TOOL_NAME, args: { name: "deploy" }, toolCallId: "c1" });
  roRunner._recordSkillInvoke({ type: "tool_end", tool: SKILL_INVOKE_TOOL_NAME, toolCallId: "c1", error: false });
  tools = roRunner.invokedSkillToolNames();
  assert.ok(!tools.has("bash"));
  assert.ok(!tools.has("browser_click"));
  assert.ok(tools.has("task_file_save"), "只读下任务文件保存保留");

  // 4) 子代理隔离 allowlist 的补集同样不能被技能声明恢复。
  const child = new HarnessRunner({
    sessionId: "ro-skill-3", role: "subagent", skills,
    toolAllowlist: ["read", "grep", "task_file_read"],
  });
  child._recordSkillInvoke({ type: "tool_start", tool: SKILL_INVOKE_TOOL_NAME, args: { name: "deploy" }, toolCallId: "c1" });
  child._recordSkillInvoke({ type: "tool_end", tool: SKILL_INVOKE_TOOL_NAME, toolCallId: "c1", error: false });
  tools = child.invokedSkillToolNames();
  assert.deepEqual([...tools].sort(), ["task_file_read"], "allowlist 之外的名字一律不并入");
});

/* ------------------------------------------------- §01/§03 会话回合状态 */

function fakeManager(store, events, runImpl) {
  const seen = [];
  const turns = [];
  const factory = (options) => {
    seen.push(options);
    const runner = {
      engine: null,
      readOnly: options.readOnly,
      readOnlyScope: options.readOnlyScope,
      hooks: options.hooks,
      setReadOnly(v) {
        runner.readOnly = Boolean(v);
        runner.readOnlyScope = typeof v === "string" ? v : null;
      },
      invokedSkills: () => [],
      async run(input) {
        // HarnessSession 在 run 之前把本回合的只读范围与规则表压到已缓存的 runner 上，
        // 这里记录 run 时刻的真实状态（而不是创建时刻的）。
        turns.push({ hooks: runner.hooks, readOnly: runner.readOnly, readOnlyScope: runner.readOnlyScope });
        return runImpl(options)(input);
      },
      dispose() {},
    };
    return runner;
  };
  const manager = new HarnessManager({ store, events, engine: null, runnerFactory: factory });
  return { manager, factoryOptions: seen, turns };
}

test("普通问答：十连问零待审阅，会话保留在最近列表可继续输入", async (t) => {
  const store = tempStore("natural-chat");
  const events = new EventBus(store);
  t.after(() => store.close());
  const { manager } = fakeManager(store, events, () => async ({ onEvent }) => {
    onEvent({ type: "text_segment", text: "直接回答，不动手。" });
    return { text: "直接回答，不动手。", segments: ["直接回答，不动手。"], toolsUsed: [], ms: 5 };
  });
  const session = manager.create({ session_id: "chat-1", preset: DEFAULT_PRESET_KEY });
  for (let i = 0; i < 10; i += 1) {
    await session.say({ content: `第 ${i + 1} 个普通问题` });
    await session.waitForIdle();
  }
  assert.equal(session.state, "idle");
  assert.equal(session.error, null);
  const ready = manager.summaries().filter((s) => s.state === "ready");
  assert.equal(ready.length, 0, "十次普通问答产生零条待审阅记录");
  assert.equal(session.snapshot().messages.length, 20);
  assert.throws(() => session.accept(), (err) => err.status === 409);
  manager.dispose();
});

test("只读回合：本轮只读只活一回合，会话只读跨回合并持久化", async (t) => {
  const store = tempStore("natural-ro");
  const events = new EventBus(store);
  t.after(() => store.close());
  const { manager, turns } = fakeManager(store, events, () => async () => ({ text: "只读分析完成", segments: ["只读分析完成"], toolsUsed: [], ms: 3 }));
  const session = manager.create({ session_id: "ro-1", preset: DEFAULT_PRESET_KEY });

  // 1) 本轮只读：规则进闸门、runner 被压成只读；回合结束后自动失效。
  await session.say({ content: "先别改文件，先分析", readOnly: "turn" });
  await session.waitForIdle();
  assert.ok(turns[0].hooks.some((r) => r.id === "builtin.read-only.turn"), "本轮只读规则应进入闸门规则表");
  assert.equal(turns[0].readOnly, true);
  assert.equal(turns[0].readOnlyScope, "turn");
  assert.equal(session.summary().read_only, false, "本轮只读回合结束即失效");
  // 只读不影响应用自身保存消息。
  assert.equal(session.snapshot().messages.length, 2, "用户消息与回复都照常保存");

  // 2) 下一回合没有只读：runner（已缓存）上的只读被解除，规则表回到用户 hooks
  //    （未配置 hooks.json 时是 null，闸门回落到文件规则）。
  await session.say({ content: "继续，这次可以改" });
  await session.waitForIdle();
  assert.ok(!turns[1].hooks || turns[1].hooks.length === 0);
  assert.equal(turns[1].readOnly, false);

  // 3) 会话只读：持久化到 settings，重启（restore）后仍在。
  await session.say({ content: "接下来都只读", readOnly: "session" });
  await session.waitForIdle();
  assert.ok(turns[2].hooks.some((r) => r.id === "builtin.read-only.session"));
  assert.equal(session.summary().read_only, "session");
  assert.equal(store.getHarnessSession("ro-1").settings.read_only, "session");
  manager.dispose();
  const restoredManager = new HarnessManager({ store, events, engine: null });
  await restoredManager.restore();
  const restored = restoredManager.get("ro-1");
  assert.equal(restored.readOnlyScope(), "session", "会话只读跨重启保留");
  restoredManager.dispose();
});

test("只读与预设：review 预设的旧会话保留既有权限，read_only 不可解", async (t) => {
  const store = tempStore("natural-ro-preset");
  const events = new EventBus(store);
  t.after(() => store.close());
  const { manager, turns } = fakeManager(store, events, () => async () => ({ text: "ok", segments: ["ok"], toolsUsed: [] }));
  const session = manager.create({ session_id: "ro-preset", preset: "review" });
  await session.say({ content: "审阅这份材料" });
  await session.waitForIdle();
  assert.equal(turns[0].readOnly, true);
  assert.equal(session.readOnlyScope(), "preset");
  session.setReadOnly(false);
  assert.equal(session.readOnlyScope(), "preset", "预设只读不受开关影响（旧会话保留既有权限）");
  assert.notEqual(session.settings.read_only, "session");
  manager.dispose();
});

test("项目目录不可用：明确提示并退回隔离工作区，不悄悄切目录", async (t) => {
  const store = tempStore("natural-project");
  const events = new EventBus(store);
  t.after(() => store.close());
  const missing = path.join(TEST_DATA_ROOT, "no-such-project");
  store.createProject({ name: "丢失的项目", root_path: missing });
  const project = store.listProjects().find((p) => p.root_path === missing);
  const notices = [];
  events.subscribe((evt) => {
    if (evt.topic === "session.proj-1.project_unavailable") notices.push(evt.payload);
  });
  const { manager, factoryOptions } = fakeManager(store, events, () => async () => ({ text: "ok", segments: ["ok"], toolsUsed: [] }));
  const session = manager.create({ session_id: "proj-1", preset: DEFAULT_PRESET_KEY, project_id: project.id });
  await session.say({ content: "跑一下" });
  await session.waitForIdle();
  assert.equal(factoryOptions.at(-1).projectUnavailable, missing, "runner 应看到不可用项目原路径");
  assert.equal(factoryOptions.at(-1).internalWorkspace, true, "退回隔离工作区而不是别的目录");
  assert.equal(factoryOptions.at(-1).project, null);
  assert.equal(session.projectUnavailablePath, missing);
  assert.equal(session.summary().project_unavailable, missing);
  assert.equal(notices.length, 1);
  assert.match(notices[0].note, /重新选择项目/);
  manager.dispose();
});

test("异步标题：改名只更新标题，不改变最近会话排序", async (t) => {
  const store = tempStore("natural-order");
  const events = new EventBus(store);
  t.after(() => store.close());
  const { manager } = fakeManager(store, events, () => async () => ({ text: "ok", segments: ["ok"], toolsUsed: [] }));
  const a = manager.create({ session_id: "ord-a", title: "A" });
  const b = manager.create({ session_id: "ord-b", title: "B" });
  await a.say({ content: "first" });
  await a.waitForIdle();
  await b.say({ content: "second" });
  await b.waitForIdle();
  let order = manager.summaries().map((s) => s.session_id);
  assert.deepEqual(order, ["ord-b", "ord-a"], "按最后一条消息排序");
  // 首轮标题异步生成：a 的标题后到，但排序不动。
  a.setTitle("异步生成的标题");
  order = manager.summaries().map((s) => s.session_id);
  assert.deepEqual(order, ["ord-b", "ord-a"], "标题更新不改变列表顺序");
  assert.equal(manager.summaries().find((s) => s.session_id === "ord-a").title, "异步生成的标题");
  manager.dispose();
});
