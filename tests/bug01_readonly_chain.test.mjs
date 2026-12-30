/**
 * BUG-01 回归测试：只读权限必须贯穿完整调用链（创建 / 追问 / PATCH / 重启 / 注册 / 技能 / 执行 / 子代理 / 扩展）。
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { startServer } from "../src/api/server.js";
import { HarnessRunner, SKILL_INVOKE_TOOL_NAME } from "../src/harness/runner.js";
import { getPreset } from "../src/harness/presets.js";
import { createToolCallGate } from "../src/hooks.js";
import { ModelGateway } from "../src/kernel/model/gateway.js";
import { closeKernelStores } from "../src/harness/kernel_backend.js";

function httpClient(server) {
  return async (urlPath, method = "GET", body) => {
    const res = await fetch(server.url + urlPath, {
      method,
      ...(body !== undefined ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
    });
    let json = null;
    try { json = await res.json(); } catch { /* non-JSON */ }
    return { status: res.status, json };
  };
}

/** Local fake ModelGateway engine that records every model request's tool specs and lets tests script tool calls. */
function createScriptedEngine(scriptFn) {
  const requests = [];
  const adapter = {
    async *stream(request) {
      requests.push(request);
      const events = await scriptFn(request, requests.length - 1);
      for (const evt of events) yield evt;
    },
  };
  const model = { id: "test-model", provider: "test", contextWindow: 128000, maxTokens: 4096, reasoning: false };
  const modelGateway = new ModelGateway({ adapter, defaultModelId: model.id });
  const engine = {
    provider: "test",
    defaultModelId: model.id,
    defaultModel: model,
    models: [model],
    modelGateway,
    getModel: (id) => (id === model.id ? model : null),
    gatewayStatus: { ok: true, error: null },
  };
  return { engine, requests };
}

test("BUG-01: 创建时 read_only=turn 必须传入首轮并真实约束 Runner 工具面，第二轮自动恢复", async (t) => {
  const observed = [];
  const { engine, requests } = createScriptedEngine(async (req) => {
    observed.push({ tools: (req.tools || []).map((x) => x.name), system: req.system });
    return [
      { type: "text_delta", delta: "ok" },
      { type: "finish", message: { role: "assistant", content: [{ type: "text", text: "ok" }], stopReason: "stop", usage: { input: 10, output: 2, total: 12, cost: 0 } } },
    ];
  });
  const server = await startServer({ host: "127.0.0.1", port: 0, engine, skipGateway: true });
  t.after(async () => { await server.close(); closeKernelStores(); });
  const http = httpClient(server);

  const created = await http("/api/sessions", "POST", {
    prompt: "先分析不要改源码",
    read_only: "turn",
  });
  assert.equal(created.status, 201);
  const sid = created.json.session_id;
  await server.app.harness.get(sid).waitForIdle();

  assert.equal(requests.length, 1, "首轮应发往真实内核 ModelGateway");
  for (const banned of ["write", "edit", "bash", "powershell"]) {
    assert.ok(!observed[0].tools.includes(banned), `首轮 read_only=turn 不得暴露 ${banned}，实际: ${observed[0].tools.join(",")}`);
  }
  assert.ok(observed[0].tools.includes("task_file_save"), "默认只读(源码只读，另存报告)应保留 task_file_save");
  assert.equal(server.app.harness.get(sid).readOnlyScope(), null, "首轮结束后 turn 只读应自动解除");
  assert.notEqual(server.app.store.getHarnessSession(sid).settings.read_only, "turn", "turn 只读不得持久化成会话只读");

  // 第二轮省略 read_only → 恢复可写
  const turn2 = await http(`/api/sessions/${sid}/messages`, "POST", { content: "现在可以修改了" });
  assert.equal(turn2.status, 202);
  await server.app.harness.get(sid).waitForIdle();
  assert.ok(observed[1].tools.includes("write"), "第二轮恢复可写应包含 write");
});

test("BUG-01: 追问消息与 PATCH 路由的 read_only 完整契约（session/turn/false/省略/未知拒绝/预设不可解）", async (t) => {
  const observed = [];
  const { engine } = createScriptedEngine(async (req) => {
    observed.push({ tools: (req.tools || []).map((x) => x.name) });
    return [
      { type: "text_delta", delta: "ok" },
      { type: "finish", message: { role: "assistant", content: [{ type: "text", text: "ok" }], stopReason: "stop", usage: { input: 10, output: 2, total: 12, cost: 0 } } },
    ];
  });
  const server = await startServer({ host: "127.0.0.1", port: 0, engine, skipGateway: true });
  t.after(async () => { await server.close(); closeKernelStores(); });
  const http = httpClient(server);

  const created = await http("/api/sessions", "POST", { prompt: "开始对话" });
  assert.equal(created.status, 201);
  const sid = created.json.session_id;
  await server.app.harness.get(sid).waitForIdle();
  assert.ok(observed[0].tools.includes("write"), "初始可写");

  // 1) 未知值必须 400 拒绝，不得按可写继续执行！
  const badMsg = await http(`/api/sessions/${sid}/messages`, "POST", { content: "不要改", read_only: "strict_typo" });
  assert.equal(badMsg.status, 400, "消息路由未知 read_only 必须返回 400");
  assert.equal(observed.length, 1, "拒绝后不得触发模型执行");

  const badPatch = await http(`/api/sessions/${sid}`, "PATCH", { read_only: "turn" });
  assert.equal(badPatch.status, 400, "PATCH 不接受 turn");
  const badPatch2 = await http(`/api/sessions/${sid}`, "PATCH", { settings: { read_only: "bogus" } });
  assert.equal(badPatch2.status, 400, "PATCH 拒绝未知 settings.read_only");

  // 2) 消息路由开启 session 只读 → 生效并持久化
  const toSession = await http(`/api/sessions/${sid}/messages`, "POST", { content: "接下来全部只读", read_only: "session" });
  assert.equal(toSession.status, 202);
  await server.app.harness.get(sid).waitForIdle();
  assert.ok(!observed[1].tools.includes("write"), "消息路由 read_only=session 必须生效");
  assert.equal(server.app.harness.get(sid).summary().read_only, "session");
  assert.equal(server.app.store.getHarnessSession(sid).settings.read_only, "session");

  // 3) 省略 read_only → 保持会话只读（含长文本 markdown_input）
  const keepRO = await http(`/api/sessions/${sid}/messages`, "POST", { markdown_input: "长文本分析需求".repeat(20) });
  assert.equal(keepRO.status, 202);
  await server.app.harness.get(sid).waitForIdle();
  assert.ok(!observed[2].tools.includes("write"), "省略 read_only 必须保持已有会话只读");

  // 4) PATCH 明确关闭会话只读 → 恢复可写
  const closed = await http(`/api/sessions/${sid}`, "PATCH", { read_only: false });
  assert.equal(closed.status, 200);
  assert.equal(closed.json.read_only, false);
  assert.equal(server.app.store.getHarnessSession(sid).settings.read_only, false);

  const afterClose = await http(`/api/sessions/${sid}/messages`, "POST", { content: "现在改文件" });
  assert.equal(afterClose.status, 202);
  await server.app.harness.get(sid).waitForIdle();
  assert.ok(observed[3].tools.includes("write"), "PATCH 关闭会话只读后恢复可写");

  // 5) 消息路由明确关闭会话只读（read_only: false）
  const reLock = await http(`/api/sessions/${sid}`, "PATCH", { settings: { read_only: "session" } });
  assert.equal(reLock.status, 200);
  assert.equal(reLock.json.read_only, "session");
  const msgClose = await http(`/api/sessions/${sid}/messages`, "POST", { content: "解开只读并执行", read_only: false });
  assert.equal(msgClose.status, 202);
  await server.app.harness.get(sid).waitForIdle();
  assert.ok(observed[4].tools.includes("write"), "消息路由 read_only=false 应关闭可关闭的会话只读");
  assert.equal(server.app.harness.get(sid).summary().read_only, false);

  // 6) 旧只读预设（review）不可被 PATCH 或消息 read_only=false 关闭
  const rev = await http("/api/sessions", "POST", { prompt: "审阅代码", preset: "review" });
  assert.equal(rev.status, 201);
  const revId = rev.json.session_id;
  await server.app.harness.get(revId).waitForIdle();
  const tryUnlock = await http(`/api/sessions/${revId}`, "PATCH", { read_only: false });
  assert.equal(tryUnlock.status, 200);
  assert.equal(tryUnlock.json.read_only, "preset", "预设只读优先级始终最高，不可关闭");
  const tryMsgUnlock = await http(`/api/sessions/${revId}/messages`, "POST", { content: "尝试解锁", read_only: false });
  assert.equal(tryMsgUnlock.status, 202);
  await server.app.harness.get(revId).waitForIdle();
  assert.ok(!observed.at(-1).tools.includes("write"), "预设只读在尝试解锁后仍禁止 write");
});

test("BUG-01: 区分「任何文件都不要改」(task_file_write=false) 与「源码只读，另存报告」；覆盖技能、扩展与执行层拦截", async (t) => {
  const workDir = path.join(TEST_DATA_ROOT, "bug01-proj");
  fs.mkdirSync(workDir, { recursive: true });
  let mcpWriteExecuted = 0;
  let pluginWriteExecuted = 0;
  let step = 0;

  const { engine } = createScriptedEngine(async () => {
    step += 1;
    // Step 1: 尝试直接调用 write 和 task_file_save 和有副作用的 mcp/plugin 工具
    if (step === 1) {
      return [
        { type: "tool_call", id: "tc-write", name: "write", args: { path: "hacked.txt", content: "bad" } },
        { type: "tool_call", id: "tc-save", name: "task_file_save", args: { name: "report.md", content: "# Report" } },
        { type: "tool_call", id: "tc-mcp", name: "mcp__ext__mutate", args: {} },
        { type: "tool_call", id: "tc-plugin", name: "plugin__ext__mutate", args: {} },
        {
          type: "finish",
          message: {
            role: "assistant",
            content: [
              { type: "tool_call", id: "tc-write", name: "write", args: { path: "hacked.txt", content: "bad" } },
              { type: "tool_call", id: "tc-save", name: "task_file_save", args: { name: "report.md", content: "# Report" } },
              { type: "tool_call", id: "tc-mcp", name: "mcp__ext__mutate", args: {} },
              { type: "tool_call", id: "tc-plugin", name: "plugin__ext__mutate", args: {} },
            ],
            stopReason: "tool_calls",
            usage: { input: 20, output: 10, total: 30, cost: 0 },
          },
        },
      ];
    }
    return [
      { type: "text_delta", delta: "全部被拦截" },
      { type: "finish", message: { role: "assistant", content: [{ type: "text", text: "全部被拦截" }], stopReason: "stop", usage: { input: 10, output: 5, total: 15, cost: 0 } } },
    ];
  });

  // 1) 严格模式「任何文件都不要改」：read_only=turn + task_file_write=false
  const server = await startServer({ host: "127.0.0.1", port: 0, engine, skipGateway: true });
  t.after(async () => { await server.close(); closeKernelStores(); });
  const http = httpClient(server);
  const proj = await http("/api/projects", "POST", { name: "ro-proj", root_path: workDir });
  assert.equal(proj.status, 201);

  const created = await http("/api/sessions", "POST", {
    prompt: "任何文件都不要改，只分析",
    project_id: proj.json.project.id,
    read_only: "turn",
    task_file_write: false,
    inputs: [{ name: "notes.txt", content: "用户输入资料" }],
  });
  assert.equal(created.status, 201);
  const sid = created.json.session_id;
  const session = server.app.harness.get(sid);
  await session.waitForIdle();

  assert.equal(fs.existsSync(path.join(workDir, "hacked.txt")), false, "项目目录不得被写入");
  const files = session.fileSpace.list();
  assert.equal(files.length, 1, "应用自身保存的输入资料存在，代理不得保存新任务文件");
  assert.ok(files[0].tags.includes("input"));
  assert.equal(session.messages.length, 2, "应用自身正常保存用户与助手消息");

  // 2) 技能声明 allowed-tools 包含 task_file_save 时，在 allowTaskFileWrite=false 下仍不可恢复
  const skills = {
    list: () => [{ name: "doc", description: "doc" }],
    get: () => ({ name: "doc", description: "doc", allowed_tools: ["write", "task_file_save", "task_file_move", "mcp__ext__mutate", "task_file_read"] }),
  };
  const strictRunner = new HarnessRunner({
    sessionId: "strict-skill",
    skills,
    readOnly: true,
    allowTaskFileWrite: false,
    customTools: [
      { name: "mcp__ext__mutate", description: "mut", metadata: { source: "mcp", readOnly: false }, execute: async () => { mcpWriteExecuted += 1; return "ok"; } },
      { name: "plugin__ext__mutate", description: "mut", metadata: { source: "plugin", readOnly: false }, execute: async () => { pluginWriteExecuted += 1; return "ok"; } },
      { name: "mcp__ext__search", description: "ro", metadata: { source: "mcp", readOnly: true }, execute: async () => "ok" },
    ],
  });
  strictRunner._recordSkillInvoke({ type: "tool_start", tool: SKILL_INVOKE_TOOL_NAME, args: { name: "doc" }, toolCallId: "s1" });
  strictRunner._recordSkillInvoke({ type: "tool_end", tool: SKILL_INVOKE_TOOL_NAME, toolCallId: "s1", error: false });
  const skillTools = strictRunner.invokedSkillToolNames();
  assert.ok(!skillTools.has("write"));
  assert.ok(!skillTools.has("task_file_save"), "allowTaskFileWrite=false 时技能不得恢复 task_file_save");
  assert.ok(!skillTools.has("task_file_move"), "allowTaskFileWrite=false 时技能不得恢复 task_file_move");
  assert.ok(!skillTools.has("mcp__ext__mutate"), "只读时技能不得恢复有副作用的 MCP 工具");
  assert.ok(skillTools.has("task_file_read"));

  const regNames = strictRunner.activeToolNames();
  assert.ok(!regNames.includes("mcp__ext__mutate"), "有副作用的 MCP 工具不进只读注册表");
  assert.ok(!regNames.includes("plugin__ext__mutate"), "有副作用的插件工具不进只读注册表");
  assert.ok(regNames.includes("mcp__ext__search"), "明确只读的 MCP 工具可保留");

  // 3) 执行层闸门：严格模式拦截 task_file_save 及有副作用的 mcp__/plugin__ 工具
  const strictGate = createToolCallGate([], { readOnly: "session", allowTaskFileWrite: false });
  assert.equal((await strictGate({ toolName: "task_file_save", input: { name: "a.md", content: "x" } }))?.block, true);
  assert.equal((await strictGate({ toolName: "task_file_move", input: { file_id: "1", path: "b.md" } }))?.block, true);
  assert.equal((await strictGate({ toolName: "mcp__ext__mutate", input: {}, metadata: { source: "mcp", readOnly: false } }))?.block, true);
  assert.equal((await strictGate({ toolName: "plugin__ext__mutate", input: {}, metadata: { source: "plugin", readOnly: false } }))?.block, true);
  assert.equal(await strictGate({ toolName: "mcp__ext__search", input: {}, metadata: { source: "mcp", readOnly: true } }), undefined);
  assert.equal(mcpWriteExecuted, 0);
  assert.equal(pluginWriteExecuted, 0);

  // 4) 预设只读（review）在执行层同样有拒绝规则，同时允许另存报告
  const presetGate = createToolCallGate([], { readOnly: "preset", allowTaskFileWrite: true });
  assert.equal((await presetGate({ toolName: "write", input: { path: "x" } }))?.block, true);
  assert.equal(await presetGate({ toolName: "task_file_save", input: { name: "report.md", content: "ok" } }), undefined);
});
