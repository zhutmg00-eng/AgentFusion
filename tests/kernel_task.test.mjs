import "./_helpers/env.mjs";
import { onCleanup, testPath } from "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import { DatabaseSync } from "node:sqlite";

import {
  BUILTIN_TASK_PROFILES,
  TaskManager,
  TaskRunner,
  TaskStore,
  getTaskProfile,
  resolveTaskProfile,
  taskProfileSystemPrompt,
} from "../src/kernel/task/index.js";
import { resolveTaskToolNames } from "../src/kernel/task/profiles.js";
import { RESUME_INPUT } from "../src/kernel/task/manager.js";
import { KernelSession, SessionStore } from "../src/kernel/session/index.js";
import { ToolExecutor, ToolRegistry } from "../src/kernel/tools/index.js";
import { FINAL_REPORT_NUDGE, TASK_STATUS } from "../src/kernel/contracts.js";

/* ------------------------------------------------------------------ helpers */

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

let dbCounter = 0;
/** Every test gets its own sqlite files under TEST_DATA_ROOT. */
function tempDbPath(label) {
  dbCounter += 1;
  return testPath(`kernel-task-${label}-${dbCounter}.sqlite`);
}

function openTaskStore(label) {
  const store = new TaskStore({ dbPath: tempDbPath(`${label}-tasks`) });
  onCleanup(() => store.close());
  return store;
}

function openSessionStore(label) {
  const store = new SessionStore({ dbPath: tempDbPath(`${label}-sessions`) });
  onCleanup(() => store.close());
  return store;
}

/** A fixed usage record so tests can assert accumulation. */
const USAGE = { input: 12, output: 8, cacheRead: 0, totalPromptTokens: 12, total: 20, cost: 0 };

/** One model step that only answers with text. */
function textStep(text, { usage = USAGE } = {}) {
  return [
    { type: "text_delta", delta: text },
    { type: "finish", reason: "stop", message: { content: [{ type: "text", text }], stopReason: "stop", usage } },
  ];
}

/** One model step that only calls tools (no text). */
function toolStep(calls, { usage = USAGE } = {}) {
  const blocks = calls.map((call) => ({
    type: "tool_call",
    id: call.id,
    name: call.name,
    args: call.args ?? {},
  }));
  return [
    ...calls.map((call) => ({ type: "tool_call_start", id: call.id, name: call.name })),
    ...calls.map((call) => ({ type: "tool_call_end", id: call.id, name: call.name, args: call.args ?? {} })),
    { type: "finish", reason: "tool_calls", message: { content: blocks, stopReason: "tool_calls", usage } },
  ];
}

/** A script item that just waits (used to make a stream slow). */
const delay = (ms) => async () => {
  await sleep(ms);
};

/**
 * Scripted ModelGateway stand-in: `scripts[i]` is the event list of the i-th
 * model call; a function entry is awaited in place (delay / side effects).
 */
function createGateway(scripts = []) {
  const calls = [];
  let index = 0;
  return {
    calls,
    get callCount() {
      return index;
    },
    stream(request) {
      const script = scripts[index];
      index += 1;
      calls.push(request);
      return (async function* stream() {
        if (!script) throw new Error(`没有第 ${index} 次模型调用的脚本`);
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

/**
 * Real ToolRegistry with fake tools: four read-only tools plus write / bash and
 * the two delegation tools a leaf task must never see.
 */
function createToolRegistry({ calls = [] } = {}) {
  const registry = new ToolRegistry();
  const add = (name, { readOnly = false } = {}) => {
    registry.register({
      name,
      description: `${name} fake tool`,
      parameters: { type: "object", properties: {} },
      readOnly,
      execute: async (args, ctx) => {
        calls.push({ name, args, ctx });
        return `${name} 结果`;
      },
    });
  };
  add("read", { readOnly: true });
  add("grep", { readOnly: true });
  add("ls", { readOnly: true });
  add("task_file_read", { readOnly: true });
  add("write");
  add("bash");
  add("subagent");
  add("task");
  return registry;
}

/** TaskStore + SessionStore pair for one test. */
function makeStores(label) {
  return { tasks: openTaskStore(label), sessions: openSessionStore(label) };
}

/** A TaskRunner wired to fake gateway / fake tools and one created task. */
function makeRunner({ scripts = [], lane = "worker", taskInput = {}, registry, profiles, turnOptions } = {}) {
  const { tasks, sessions } = makeStores("runner");
  const gateway = createGateway(scripts);
  const toolRegistry = registry || createToolRegistry();
  /** @type {ToolRegistry[]} */
  const executorRegistries = [];
  const runner = new TaskRunner({
    store: tasks,
    sessionStore: sessions,
    gateway,
    toolRegistry,
    profiles,
    cwd: "/work",
    turnOptions: turnOptions || { retryDelayMs: 0 },
    makeToolExecutor: ({ registry: sub }) => {
      executorRegistries.push(sub);
      return new ToolExecutor({ registry: sub });
    },
  });
  const task = tasks.createTask({ description: "测试任务", prompt: "做点事", lane, ...taskInput });
  return { tasks, sessions, gateway, toolRegistry, runner, task, executorRegistries };
}

/** A TaskManager wired to fake gateway / fake tools + a lifecycle recorder. */
function makeManager({
  scripts = [],
  maxConcurrency,
  maxTasks,
  promoteAfterMs,
  profiles,
  registry,
} = {}) {
  const { tasks, sessions } = makeStores("manager");
  const gateway = createGateway(scripts);
  const toolRegistry = registry || createToolRegistry();
  const lifecycle = [];
  const manager = new TaskManager({
    store: tasks,
    sessionStore: sessions,
    gateway,
    toolRegistry,
    cwd: "/work",
    profiles,
    maxConcurrency,
    maxTasks,
    promoteAfterMs,
    onLifecycle: (kind, payload) => lifecycle.push({ kind, ...payload }),
    runnerOptions: { turnOptions: { retryDelayMs: 0 } },
  });
  onCleanup(() => manager.dispose());
  return { tasks, sessions, gateway, toolRegistry, manager, lifecycle };
}

/* ============================================================== TaskStore */

test("kernel-task: TaskStore 建表、落盘、重开可见与 close 幂等", () => {
  const dbPath = tempDbPath("store-schema");
  const store = new TaskStore({ dbPath });
  assert.equal(store.dbPath, dbPath);
  assert.ok(fs.existsSync(dbPath), "sqlite 文件应真实落盘");

  const tables = store.db
    .prepare("SELECT name FROM sqlite_master WHERE type = 'table'")
    .all()
    .map((row) => row.name);
  assert.ok(tables.includes("kernel_tasks"));

  const columns = store.db
    .prepare("PRAGMA table_info(kernel_tasks)")
    .all()
    .map((row) => row.name);
  for (const column of [
    "id",
    "parent_task_id",
    "thread_id",
    "session_id",
    "description",
    "prompt",
    "lane",
    "agent_id",
    "model_id",
    "thinking_level",
    "max_steps",
    "status",
    "result",
    "error",
    "usage_json",
    "meta_json",
    "allowed_tools_json",
    "created_at",
    "updated_at",
  ]) {
    assert.ok(columns.includes(column), `kernel_tasks 缺少列 ${column}`);
  }

  const indexSql = store.db
    .prepare("SELECT name, sql FROM sqlite_master WHERE type = 'index' AND tbl_name = 'kernel_tasks'")
    .all()
    .map((row) => row.sql || "")
    .join("\n");
  assert.match(indexSql, /kernel_tasks\(thread_id\)/);
  assert.match(indexSql, /kernel_tasks\(status\)/);
  assert.match(indexSql, /kernel_tasks\(parent_task_id\)/);

  const task = store.createTask({ description: "落盘任务", prompt: "跑一下", threadId: "th-1" });
  assert.equal(task.status, TASK_STATUS.CREATED);
  assert.deepEqual(task.meta, {});
  assert.equal(task.usage, null);
  assert.equal(task.allowedTools, null);
  assert.equal(task.parentTaskId, null);

  store.close();
  store.close(); // 幂等

  const reopened = new TaskStore({ dbPath });
  onCleanup(() => reopened.close());
  const loaded = reopened.getTask(task.id);
  assert.equal(loaded.id, task.id);
  assert.equal(loaded.description, "落盘任务");
  assert.equal(loaded.threadId, "th-1");
  assert.equal(loaded.createdAt, task.createdAt);

  // 借来的 DatabaseSync 不会被 close() 关掉
  const borrowedDb = new DatabaseSync(tempDbPath("store-borrowed"));
  const borrowed = new TaskStore({ db: borrowedDb });
  borrowed.createTask({ description: "借用连接", prompt: "跑" });
  borrowed.close();
  const still = borrowedDb.prepare("SELECT COUNT(*) AS n FROM kernel_tasks").get();
  assert.equal(Number(still.n), 1);
  borrowedDb.close();

  assert.throws(() => new TaskStore({}), /dbPath|DatabaseSync/);
});

test("kernel-task: TaskStore create/get/update（meta 合并、usage 往返）与 list 过滤", () => {
  const store = openTaskStore("store-crud");

  const root = store.createTask({
    description: "根任务",
    prompt: "根 prompt",
    threadId: "th-1",
    meta: { cwd: "/work" },
    allowedTools: ["read", "grep", "read"],
    modelId: "test-model",
    maxSteps: 3,
  });
  assert.deepEqual(root.allowedTools, ["read", "grep"], "allowedTools 去重后落库");
  assert.equal(root.modelId, "test-model");
  assert.equal(root.maxSteps, 3);

  const child = store.createTask({
    description: "子任务",
    prompt: "子 prompt",
    threadId: "th-2",
    parentTaskId: root.id,
    lane: "explore",
  });
  const done = store.createTask({
    description: "已完成任务",
    prompt: "另一个 prompt",
    threadId: "th-1",
    status: TASK_STATUS.COMPLETED,
  });

  assert.equal(store.getTask("不存在的任务"), null);
  assert.throws(() => store.createTask({ description: "", prompt: "x" }), /description/);
  assert.throws(() => store.createTask({ description: "有描述", prompt: "   " }), /prompt/);

  const patched = store.updateTask(root.id, {
    status: TASK_STATUS.RUNNING,
    meta: { runId: "r1" },
    usage: { input: 10, output: 5, total: 15 },
    result: "部分结果",
    error: "上次的错误",
    sessionId: "task:abc",
    allowedTools: ["read"],
  });
  assert.equal(patched.status, TASK_STATUS.RUNNING);
  assert.deepEqual(patched.meta, { cwd: "/work", runId: "r1" }, "meta 是浅合并");
  assert.equal(patched.usage.input, 10);
  assert.equal(patched.usage.total, 15);
  assert.equal(patched.result, "部分结果");
  assert.equal(patched.error, "上次的错误");
  assert.equal(patched.sessionId, "task:abc");
  assert.deepEqual(patched.allowedTools, ["read"]);
  assert.ok(patched.updatedAt >= root.updatedAt, "updateTask 刷新 updatedAt");

  const cleared = store.updateTask(root.id, { error: null, result: null, usage: null });
  assert.equal(cleared.error, null);
  assert.equal(cleared.result, null);
  assert.equal(cleared.usage, null);
  assert.equal(store.updateTask("不存在的任务", { status: TASK_STATUS.FAILED }), null);

  assert.deepEqual(store.listTasks().map((task) => task.id), [root.id, child.id, done.id]);
  assert.deepEqual(store.listTasks({ threadId: "th-1" }).map((task) => task.id), [root.id, done.id]);
  assert.deepEqual(store.listTasks({ parentTaskId: root.id }).map((task) => task.id), [child.id]);
  assert.deepEqual(
    store.listTasks({ parentTaskId: null }).map((task) => task.id),
    [root.id, done.id],
  );
  assert.deepEqual(store.listTasks({ status: TASK_STATUS.COMPLETED }).map((task) => task.id), [done.id]);
  assert.deepEqual(
    store.listTasks({ threadId: "th-1", status: TASK_STATUS.RUNNING }).map((task) => task.id),
    [root.id],
  );
  assert.deepEqual(store.listTasks({ status: [TASK_STATUS.CREATED, TASK_STATUS.RUNNING] }).length, 2);
});

/* =============================================================== profiles */

test("kernel-task: 内置泳道、大小写不敏感、未知回退与 extra 覆盖", () => {
  for (const name of ["worker", "explore", "reviewer", "researcher"]) {
    const profile = getTaskProfile(name);
    assert.ok(profile, `内置泳道 ${name} 必须存在`);
    assert.equal(profile.name, name);
    assert.ok(profile.systemPrompt.length > 20, `${name} 应有中文角色说明`);
  }
  assert.ok(BUILTIN_TASK_PROFILES.length >= 4);
  assert.deepEqual(
    BUILTIN_TASK_PROFILES.map((profile) => profile.name).sort(),
    ["explore", "researcher", "reviewer", "worker"],
  );

  assert.equal(getTaskProfile("Worker").name, "worker");
  assert.equal(getTaskProfile("  EXPLORE  ").name, "explore");
  assert.equal(getTaskProfile("不存在的泳道"), null);
  assert.equal(getTaskProfile(""), null);

  assert.equal(getTaskProfile("worker").readOnly, false);
  assert.equal(getTaskProfile("worker").tools, "all");
  for (const readOnlyLane of ["explore", "reviewer", "researcher"]) {
    assert.equal(getTaskProfile(readOnlyLane).readOnly, true);
    assert.ok(getTaskProfile(readOnlyLane).tools.includes("read"));
  }

  assert.equal(resolveTaskProfile("不存在的泳道").name, "worker");
  assert.equal(resolveTaskProfile("researcher").name, "researcher");
  assert.equal(resolveTaskProfile(undefined).name, "worker");

  const extras = [
    { name: "worker", description: "自定义 worker", systemPrompt: "自定义角色说明", tools: ["read"], readOnly: true },
    { name: "auditor", systemPrompt: "审计角色" },
  ];
  const custom = getTaskProfile("WORKER", extras);
  assert.deepEqual(custom.tools, ["read"], "extra 覆盖 builtin");
  assert.equal(custom.systemPrompt, "自定义角色说明");
  assert.equal(custom.readOnly, true);
  assert.equal(getTaskProfile("auditor", extras).name, "auditor");
  assert.equal(getTaskProfile("auditor"), null, "extra 不传时未知泳道不存在");
  assert.equal(resolveTaskProfile("worker", extras).readOnly, true);
});

test("kernel-task: taskProfileSystemPrompt 含只读声明", () => {
  for (const lane of ["explore", "reviewer", "researcher"]) {
    const prompt = taskProfileSystemPrompt(getTaskProfile(lane));
    assert.match(prompt, /只读约束：只能使用只读工具/);
    assert.ok(prompt.includes(getTaskProfile(lane).systemPrompt));
  }
  const workerPrompt = taskProfileSystemPrompt(getTaskProfile("worker"));
  assert.doesNotMatch(workerPrompt, /只读约束/);
  assert.ok(workerPrompt.includes(getTaskProfile("worker").systemPrompt));
  assert.equal(taskProfileSystemPrompt(null), "");
});

test("kernel-task: 工具裁剪 —— 叶子约束、只读档案、档案 tools 与 allowedTools 交集", () => {
  const registry = createToolRegistry();
  const names = (lane, allowedTools) =>
    resolveTaskToolNames({ profile: resolveTaskProfile(lane), allowedTools, registry });

  const worker = names("worker");
  assert.ok(worker.includes("write") && worker.includes("bash"), "worker 可用变更类工具");
  assert.ok(!worker.includes("subagent") && !worker.includes("task"), "叶子约束：永不下发委派工具");

  const explore = names("explore");
  for (const banned of ["write", "bash", "subagent", "task"]) {
    assert.ok(!explore.includes(banned), `explore 不应包含 ${banned}`);
  }
  assert.deepEqual(explore, ["read", "grep", "ls", "task_file_read"]);
  assert.deepEqual(names("reviewer"), explore);
  assert.ok(!names("researcher").includes("write"));

  // 只读档案即使声明 tools:"all" 也只剩 readOnly 工具
  assert.deepEqual(
    resolveTaskToolNames({ profile: { name: "custom", tools: "all", readOnly: true }, registry }),
    ["read", "grep", "ls", "task_file_read"],
  );
  // 档案 tools 白名单（"subagent" 即使写在白名单里也会被叶子约束剔除）
  assert.deepEqual(
    resolveTaskToolNames({ profile: { name: "custom", tools: ["read", "write", "subagent"] }, registry }),
    ["read", "write"],
  );
  // allowedTools 取交集
  assert.deepEqual(names("explore", ["read", "write", "ls"]), ["read", "ls"]);
  // 空数组不算约束
  assert.deepEqual(names("explore", []), explore);
  assert.throws(() => resolveTaskToolNames({ profile: resolveTaskProfile("worker") }), /ToolRegistry/);
});

/* ============================================================== TaskRunner */

test("kernel-task: TaskRunner 单步纯文本完成 —— 状态、结果、usage 与消息落库", async () => {
  const rig = makeRunner({ scripts: [textStep("任务完成，结论如下")] });
  const { task, result, profile } = await rig.runner.runTask(rig.task.id);

  assert.equal(task.status, TASK_STATUS.COMPLETED);
  assert.equal(task.result, "任务完成，结论如下");
  assert.equal(task.error, null);
  assert.equal(task.sessionId, `task:${rig.task.id}`);
  assert.equal(profile.name, "worker");
  assert.equal(result.steps, 1);
  assert.equal(result.aborted, false);
  assert.equal(result.error, null);
  assert.equal(rig.gateway.callCount, 1);

  assert.equal(task.usage.input, USAGE.input);
  assert.equal(task.usage.output, USAGE.output);
  assert.equal(task.usage.total, USAGE.total);

  const session = new KernelSession({ store: rig.sessions, id: task.sessionId });
  const messages = session.messagesForModel();
  assert.equal(messages.length, 2);
  assert.equal(messages[0].role, "user");
  assert.equal(messages[0].content, "做点事");
  assert.equal(messages[1].role, "assistant");
  assert.equal(messages[1].content[0].text, "任务完成，结论如下");

  // 系统提示来自泳道
  assert.match(rig.gateway.calls[0].system, /通用执行任务/);
  // 模型看到的工具是裁剪后的子集
  const subRegistry = rig.executorRegistries[0];
  assert.deepEqual(rig.gateway.calls[0].tools.map((spec) => spec.name), subRegistry.names());
  assert.ok(!subRegistry.names().includes("subagent"));

  // 运行结束后不留 live 句柄
  assert.equal(rig.runner.activeRun(rig.task.id), null);
});

test("kernel-task: TaskRunner 多步工具调用", async () => {
  const toolCalls = [];
  const rig = makeRunner({
    registry: createToolRegistry({ calls: toolCalls }),
    scripts: [
      toolStep([{ id: "c1", name: "read", args: { path: "a.txt" } }]),
      textStep("读完了，结论 OK"),
    ],
  });

  const { task, result } = await rig.runner.runTask(rig.task.id);

  assert.equal(rig.gateway.callCount, 2);
  assert.equal(task.status, TASK_STATUS.COMPLETED);
  assert.equal(task.result, "读完了，结论 OK");
  assert.equal(result.steps, 2);
  assert.deepEqual(result.toolsUsed, ["read"]);
  assert.equal(toolCalls.length, 1);
  assert.deepEqual(toolCalls[0].args, { path: "a.txt" });
  assert.equal(task.usage.input, USAGE.input * 2, "两步的 usage 累加");

  // 第二次请求里带着工具结果
  const secondMessages = rig.gateway.calls[1].messages;
  const toolMessage = secondMessages.find((message) => message.role === "tool");
  assert.ok(toolMessage, "工具结果应写入会话并出现在下一次请求中");
  assert.equal(toolMessage.toolName, "read");
  assert.equal(toolMessage.isError, false);
  assert.equal(toolMessage.content[0].text, "read 结果");
});

test("kernel-task: maxSteps 预算 —— budget 步后追加 FINAL_REPORT_NUDGE 并留一步产出最终答复", async () => {
  const rig = makeRunner({
    taskInput: { maxSteps: 2 },
    scripts: [
      toolStep([{ id: "c1", name: "read", args: {} }]),
      toolStep([{ id: "c2", name: "read", args: {} }]),
      textStep("最终报告：已完成"),
    ],
  });

  const { task, result } = await rig.runner.runTask(rig.task.id);

  assert.equal(rig.gateway.callCount, 3, "budget=2 → 最多 budget+1 步");
  assert.equal(task.status, TASK_STATUS.COMPLETED);
  assert.equal(task.result, "最终报告：已完成");
  assert.equal(task.error, null);
  assert.equal(result.steps, 3);

  // 第 2 步（budget 步）结束时追加 nudge：第 3 次请求里有，第 2 次请求里没有
  assert.ok(
    !rig.gateway.calls[1].messages.some((message) => message.content === FINAL_REPORT_NUDGE),
    "预算未用完前不应注入 nudge",
  );
  const lastRequest = rig.gateway.calls[2].messages;
  assert.deepEqual(lastRequest.slice(-3).map((m) => m.role), ["assistant", "tool", "user"]);
  assert.deepEqual(rig.gateway.calls[2].tools, []);
  assert.ok(
    lastRequest.some((message) => message.role === "user" && message.content === FINAL_REPORT_NUDGE),
    "预算用尽后必须注入最终报告提醒",
  );
  const nudgeMessage = lastRequest.find((message) => message.content === FINAL_REPORT_NUDGE);
  assert.equal(nudgeMessage.synthetic, true);

  const session = new KernelSession({ store: rig.sessions, id: task.sessionId });
  const nudges = session
    .messagesForModel()
    .filter((message) => message.content === FINAL_REPORT_NUDGE);
  assert.equal(nudges.length, 1, "nudge 只追加一次");
});

test("kernel-task: maxSteps 用尽且无最终文本 → failed / max_steps", async () => {
  const rig = makeRunner({
    taskInput: { maxSteps: 2 },
    scripts: [
      toolStep([{ id: "c1", name: "read", args: {} }]),
      toolStep([{ id: "c2", name: "read", args: {} }]),
      toolStep([{ id: "c3", name: "read", args: {} }]),
    ],
  });

  const { task, result } = await rig.runner.runTask(rig.task.id);

  assert.equal(rig.gateway.callCount, 3);
  assert.equal(task.status, TASK_STATUS.FAILED);
  assert.equal(task.error, "max_steps");
  assert.equal(task.result, null);
  assert.equal(result.error, "max_steps");
  assert.equal(result.steps, 3);
  assert.equal(result.aborted, false);
});

test("kernel-task: 中止 → cancelled", async () => {
  const controller = new AbortController();
  const rig = makeRunner({
    scripts: [
      [
        { type: "text_delta", delta: "开始处理" },
        () => controller.abort("已手动停止"),
        { type: "text_delta", delta: "不该出现" },
      ],
    ],
  });

  const { task, result } = await rig.runner.runTask(rig.task.id, { signal: controller.signal });

  assert.equal(task.status, TASK_STATUS.CANCELLED);
  assert.equal(task.error, "已手动停止");
  assert.equal(result.aborted, true);
  assert.ok(!String(task.result ?? "").includes("不该出现"));
});

test("kernel-task: 模型 error → failed", async () => {
  const rig = makeRunner({
    scripts: [[{ type: "error", message: "模型服务不可用", retryable: false }]],
  });

  const { task, result } = await rig.runner.runTask(rig.task.id);

  assert.equal(task.status, TASK_STATUS.FAILED);
  assert.match(task.error, /模型服务不可用/);
  assert.equal(task.result, null);
  assert.equal(result.aborted, false);
  assert.match(result.error, /模型服务不可用/);
});

test("kernel-task: resume 沿用同一 session 并追加历史与 usage", async () => {
  const rig = makeRunner({ scripts: [textStep("第一次结论"), textStep("第二次结论")] });

  const first = await rig.runner.runTask(rig.task.id);
  assert.equal(first.task.status, TASK_STATUS.COMPLETED);
  const sessionId = first.task.sessionId;

  const second = await rig.runner.runTask(rig.task.id, { input: RESUME_INPUT });
  assert.equal(second.task.sessionId, sessionId, "resume 复用同一 session");
  assert.equal(second.task.status, TASK_STATUS.COMPLETED);
  assert.equal(second.task.result, "第二次结论");
  assert.equal(second.task.usage.input, USAGE.input * 2, "usage 跨 run 累加");
  assert.equal(second.task.usage.output, USAGE.output * 2);

  const resumeRequest = rig.gateway.calls[1].messages;
  assert.equal(resumeRequest.length, 3);
  assert.equal(resumeRequest[0].content, "做点事");
  assert.equal(resumeRequest[1].role, "assistant");
  assert.equal(resumeRequest[2].content, RESUME_INPUT);

  const session = new KernelSession({ store: rig.sessions, id: sessionId });
  assert.equal(session.messagesForModel().length, 4);
});

test("kernel-task: 工具面 —— 叶子约束、只读档案与 allowedTools 交集作用于 makeToolExecutor", async () => {
  // worker：有写工具，但永远没有 subagent / task
  const workerRig = makeRunner({ scripts: [textStep("ok")], lane: "worker" });
  await workerRig.runner.runTask(workerRig.task.id);
  const workerRegistry = workerRig.executorRegistries[0];
  assert.ok(workerRegistry.names().includes("write"));
  assert.ok(workerRegistry.names().includes("bash"));
  assert.ok(!workerRegistry.names().includes("subagent"));
  assert.ok(!workerRegistry.names().includes("task"));

  // explore + allowedTools：只读工具 ∩ allowedTools
  const exploreRig = makeRunner({
    lane: "explore",
    taskInput: { allowedTools: ["read", "write", "ls"] },
    scripts: [toolStep([{ id: "c1", name: "write", args: {} }]), textStep("写不了，只能读")],
  });
  const { task } = await exploreRig.runner.runTask(exploreRig.task.id);
  const exploreRegistry = exploreRig.executorRegistries[0];
  assert.deepEqual(exploreRegistry.names(), ["read", "ls"]);
  assert.deepEqual(
    exploreRig.gateway.calls[0].tools.map((spec) => spec.name),
    ["read", "ls"],
    "模型只看到交集后的工具",
  );
  assert.equal(task.status, TASK_STATUS.COMPLETED);

  // 被裁掉的工具对模型来说就是「未知工具」
  const session = new KernelSession({ store: exploreRig.sessions, id: task.sessionId });
  const toolMessage = session.messagesForModel().find((message) => message.role === "tool");
  assert.equal(toolMessage.isError, true);
  assert.match(toolMessage.content[0].text, /未知工具：write/);
  // 只读泳道的系统提示带只读声明
  assert.match(exploreRig.gateway.calls[0].system, /只读约束：只能使用只读工具/);
});

/* ============================================================= TaskManager */

test("kernel-task: TaskManager run 前台等待完成", async () => {
  const rig = makeManager({ scripts: [textStep("前台任务完成")] });

  const out = await rig.manager.run({ description: "前台任务", prompt: "做点事", lane: "worker" });

  assert.equal(out.status, TASK_STATUS.COMPLETED);
  assert.equal(out.task.status, TASK_STATUS.COMPLETED);
  assert.equal(out.task.result, "前台任务完成");
  assert.equal(out.promoted, undefined);
  assert.deepEqual(rig.lifecycle.map((event) => event.kind), ["task_started", "task_finished"]);
  assert.equal(rig.lifecycle[0].lane, "worker");
  assert.equal(rig.lifecycle[1].status, TASK_STATUS.COMPLETED);
  assert.equal(rig.lifecycle[1].error, null);
  assert.equal(rig.manager.isRunning(out.task.id), false);
  assert.deepEqual(rig.manager.getTask(out.task.id).result, "前台任务完成");
  assert.equal(rig.manager.list().length, 1);
});

test("kernel-task: 前台等待超时提升后台（不取消任务，之后仍能等到完成）", async () => {
  const rig = makeManager({
    promoteAfterMs: 20,
    scripts: [[delay(120), ...textStep("慢任务完成")]],
  });

  const out = await rig.manager.run({ description: "慢任务", prompt: "慢慢做" });
  assert.equal(out.status, "running");
  assert.equal(out.promoted, true);
  const id = out.task.id;
  assert.ok(rig.manager.isRunning(id), "提升后任务仍在后台运行");
  assert.ok(rig.manager.promoted.has(id));
  assert.equal(rig.tasks.getTask(id).status, TASK_STATUS.RUNNING);

  const final = await rig.manager.taskOutput(id, { block: true, timeoutMs: 5000 });
  assert.equal(final.status, TASK_STATUS.COMPLETED);
  assert.equal(final.task.result, "慢任务完成");

  const kinds = rig.lifecycle.map((event) => event.kind);
  assert.deepEqual(kinds, ["task_started", "task_promoted", "task_finished"]);
  assert.equal(rig.lifecycle[1].taskId, id);
  assert.equal(rig.lifecycle[2].status, TASK_STATUS.COMPLETED);
  assert.equal(rig.manager.isRunning(id), false);
});

test("kernel-task: 后台 run 与 taskOutput 的 block / timeout 语义", async () => {
  const rig = makeManager({ scripts: [[delay(60), ...textStep("后台完成")]] });

  const out = await rig.manager.run({ description: "后台任务", prompt: "后台做" }, { wait: false });
  assert.equal(out.status, "running");
  assert.equal(out.promoted, undefined);
  const id = out.task.id;

  const snapshot = await rig.manager.taskOutput(id, { block: false });
  assert.equal(snapshot.running, true);
  assert.equal(snapshot.status, TASK_STATUS.RUNNING);
  assert.equal(snapshot.timedOut, undefined);

  const timedOut = await rig.manager.taskOutput(id, { block: true, timeoutMs: 10 });
  assert.equal(timedOut.timedOut, true);
  assert.equal(timedOut.status, "running");

  const final = await rig.manager.taskOutput(id, { block: true, timeoutMs: 5000 });
  assert.equal(final.status, TASK_STATUS.COMPLETED);
  assert.equal(final.task.result, "后台完成");

  // 已结束的任务立即返回
  const again = await rig.manager.taskOutput(id, { block: true, timeoutMs: 10 });
  assert.equal(again.status, TASK_STATUS.COMPLETED);
  assert.equal(again.timedOut, undefined);

  assert.deepEqual(await rig.manager.taskOutput("不存在的任务"), { task: null, status: "not_found" });
});

test("kernel-task: send 在运行中把插话折进下一次模型请求", async () => {
  const rig = makeManager({
    scripts: [
      [delay(30), ...toolStep([{ id: "c1", name: "read", args: { path: "a.txt" } }])],
      textStep("收到插话，已完成"),
    ],
  });
  const task = rig.manager.createTask({ description: "插话任务", prompt: "先读文件" });
  const handle = rig.manager.start(task.id);

  await sleep(5);
  assert.equal(rig.manager.isRunning(task.id), true);
  assert.equal(rig.manager.send(task.id, "顺便看一下 README"), true);

  const out = await handle.promise;
  assert.equal(out.task.status, TASK_STATUS.COMPLETED);
  assert.equal(out.task.result, "收到插话，已完成");

  const secondRequest = rig.gateway.calls[1].messages;
  const steerMessage = secondRequest.find((message) => message.content === "顺便看一下 README");
  assert.ok(steerMessage, "插话必须出现在后续模型请求里");
  assert.equal(steerMessage.role, "user");
  assert.equal(steerMessage.synthetic, true);

  // 运行结束（或任务不存在）时 send 返回 false
  assert.equal(rig.manager.send(task.id, "太晚了"), false);
  assert.equal(rig.manager.send("不存在的任务", "喂"), false);
  assert.equal(rig.manager.stop(task.id), false);
});

test("kernel-task: stop 中止 → cancelled；resume 的 not_found / invalid_status / running 与成功续跑", async () => {
  const rig = makeManager({
    scripts: [
      [delay(40), ...textStep("不该完成")],
      textStep("续跑完成"),
      textStep("自定义续跑完成"),
      [delay(60), ...textStep("慢任务完成")],
    ],
  });

  /* 1. stop → cancelled */
  const task = rig.manager.createTask({ description: "可续跑任务", prompt: "第一步" });
  const handle = rig.manager.start(task.id);
  await sleep(5);
  assert.equal(rig.manager.stop(task.id), true);
  const stopped = await handle.promise;
  assert.equal(stopped.task.status, TASK_STATUS.CANCELLED);
  assert.match(stopped.task.error, /已手动停止/);
  assert.equal(rig.manager.isRunning(task.id), false);
  const sessionId = stopped.task.sessionId;
  assert.ok(sessionId);

  /* 2. resume 默认 input */
  const resumed = await rig.manager.resume(task.id, { wait: true, promoteAfterMs: 5000 });
  assert.equal(resumed.ok, true);
  assert.equal(resumed.status, TASK_STATUS.COMPLETED);
  assert.equal(resumed.task.sessionId, sessionId, "resume 沿用同一 session");
  assert.equal(resumed.task.result, "续跑完成");
  const resumeRequest = rig.gateway.calls[1].messages;
  assert.ok(resumeRequest.some((message) => message.content === "第一步"), "同一 session 的历史仍在");
  assert.ok(
    resumeRequest.some((message) => message.role === "user" && message.content === RESUME_INPUT),
    "默认续跑 input",
  );

  /* 3. resume 自定义 prompt */
  const custom = await rig.manager.resume(task.id, { prompt: "看 b.txt 就好", wait: true, promoteAfterMs: 5000 });
  assert.equal(custom.ok, true);
  assert.equal(custom.task.result, "自定义续跑完成");
  assert.ok(rig.gateway.calls[2].messages.some((message) => message.content === "看 b.txt 就好"));

  /* 4. not_found / invalid_status / running */
  assert.deepEqual(await rig.manager.resume("不存在的任务"), { ok: false, reason: "not_found" });
  const fresh = rig.manager.createTask({ description: "还没开始的任务", prompt: "等会儿" });
  assert.deepEqual(await rig.manager.resume(fresh.id), { ok: false, reason: "invalid_status" });

  const slow = rig.manager.createTask({ description: "慢任务", prompt: "慢" });
  const slowHandle = rig.manager.start(slow.id);
  const busy = await rig.manager.resume(slow.id);
  assert.equal(busy.ok, false);
  assert.equal(busy.reason, "running");
  assert.match(busy.message, /仍在运行/);
  rig.manager.stop(slow.id);
  await slowHandle.promise;
});

test("kernel-task: 并发上限 maxConcurrency=1 时任务串行执行", async () => {
  const rig = makeManager({
    maxConcurrency: 1,
    scripts: [[delay(30), ...textStep("A 完成")], textStep("B 完成")],
  });

  const a = rig.manager.createTask({ description: "任务 A", prompt: "A" });
  const b = rig.manager.createTask({ description: "任务 B", prompt: "B" });
  const handleA = rig.manager.start(a.id);
  const handleB = rig.manager.start(b.id);
  await sleep(5); // 让 A 的第一次模型调用真正发出去

  assert.equal(rig.manager.isExecuting(a.id), true);
  assert.equal(rig.manager.isExecuting(b.id), false, "B 还在排队");
  assert.equal(rig.manager.isRunning(b.id), true);
  assert.equal(rig.tasks.getTask(b.id).status, TASK_STATUS.CREATED, "排队中的任务保持 created");
  assert.equal(rig.gateway.callCount, 1, "B 尚未发起模型调用");

  const [resultA, resultB] = await Promise.all([handleA.promise, handleB.promise]);
  assert.equal(resultA.task.status, TASK_STATUS.COMPLETED);
  assert.equal(resultB.task.status, TASK_STATUS.COMPLETED);
  assert.deepEqual(
    rig.lifecycle.map((event) => `${event.kind}:${event.taskId === a.id ? "A" : "B"}`),
    ["task_started:A", "task_finished:A", "task_started:B", "task_finished:B"],
    "任务严格串行",
  );
  assert.equal(rig.gateway.calls[0].messages[0].content, "A");
  assert.equal(rig.gateway.calls[1].messages[0].content, "B");
  assert.deepEqual(rig.manager.list().map((task) => task.id), [a.id, b.id]);
});

test("kernel-task: maxTasks 上限与 createTask 校验", () => {
  const rig = makeManager({ maxTasks: 1, scripts: [] });

  const first = rig.manager.createTask({ description: "第一个任务", prompt: "p1" });
  assert.ok(first.id);
  assert.equal(first.status, TASK_STATUS.CREATED);
  assert.throws(() => rig.manager.createTask({ description: "第二个任务", prompt: "p2" }), /上限/);

  const invalid = makeManager({ scripts: [] });
  assert.throws(() => invalid.manager.createTask({ description: "ab", prompt: "p" }), /3-80/);
  assert.throws(() => invalid.manager.createTask({ description: "合格的描述", prompt: "  " }), /prompt/);
  assert.throws(() => invalid.manager.createTask({}), /3-80/);
});

test("kernel-task: dispose 中止全部 live 与排队任务", async () => {
  const rig = makeManager({
    maxConcurrency: 1,
    scripts: [[delay(40), ...textStep("不该完成")], textStep("不该开始")],
  });

  const running = rig.manager.createTask({ description: "运行中任务", prompt: "A" });
  const queued = rig.manager.createTask({ description: "排队任务", prompt: "B" });
  const handleRunning = rig.manager.start(running.id);
  const handleQueued = rig.manager.start(queued.id);
  await sleep(5);

  rig.manager.dispose();

  const [stoppedRunning, stoppedQueued] = await Promise.all([handleRunning.promise, handleQueued.promise]);
  assert.equal(stoppedRunning.task.status, TASK_STATUS.CANCELLED);
  assert.equal(stoppedQueued.task.status, TASK_STATUS.CANCELLED);
  assert.equal(rig.manager.isRunning(running.id), false);
  assert.equal(rig.manager.isRunning(queued.id), false);
  assert.equal(rig.gateway.callCount, 1, "排队任务不应发起模型调用");
  assert.equal(rig.lifecycle.filter((event) => event.kind === "task_finished").length, 2);
  assert.equal(rig.tasks.listTasks({ status: TASK_STATUS.CANCELLED }).length, 2);
});

test("子任务独立压缩，不向摘要模型提供工具", async () => {
  const rig = makeRunner({ taskInput: { prompt: "资料".repeat(310) }, scripts: [
    toolStep([{ id: "c1", name: "read" }]),
    toolStep([{ id: "c2", name: "read", args: { path: "文件".repeat(240) } }]),
    textStep("工作摘要"),
    textStep("结束。"),
  ] });
  rig.runner.resolveModel = () => ({ id: "tiny", contextWindow: 2048 });
  const { task } = await rig.runner.runTask(rig.task.id);
  assert.equal(task.status, TASK_STATUS.COMPLETED);
  assert.equal(task.result, "结束。");
  assert.deepEqual(rig.gateway.calls[2].tools, []);
  assert.equal(rig.gateway.calls[3].messages[0].synthetic, true);
  assert.equal(rig.sessions.getBranch(task.sessionId).filter((e) => e.kind === "compaction").length, 1);
});

test("子任务连续截断后保留部分输出并标记未完成", async () => {
  const truncated = (text) => {
    const script = textStep(text);
    script.at(-1).reason = "length";
    script.at(-1).message.stopReason = "length";
    return script;
  };
  const rig = makeRunner({
    scripts: [truncated("开头"), truncated("中间")], turnOptions: { maxAutoContinue: 1 },
  });
  const { task } = await rig.runner.runTask(rig.task.id);
  assert.equal(task.status, TASK_STATUS.FAILED);
  assert.match(task.error, /截断/);
  assert.equal(task.result, "开头\n\n中间");
  assert.equal(rig.gateway.calls.length, 2);
});

test("到达步数上限后仅允许生成报告，已输出进度也不能冒充完成", async () => {
  const calls = [];
  const step = toolStep([{ id: "c1", name: "read" }]);
  step.at(-1).message.content.unshift({ type: "text", text: "阶段进展。" });
  const rig = makeRunner({
    taskInput: { maxSteps: 1 }, registry: createToolRegistry({ calls }),
    scripts: [step, toolStep([{ id: "c2", name: "write" }])],
  });
  const { task } = await rig.runner.runTask(rig.task.id);
  assert.equal(task.status, TASK_STATUS.FAILED);
  assert.equal(task.error, "max_steps");
  assert.equal(task.result, "阶段进展。");
  assert.deepEqual(calls.map((call) => call.name), ["read"]);
});

test("队列取消立即结算，不必等占用并发位的任务完成", async () => {
  let release;
  const blocked = new Promise((resolve) => { release = resolve; });
  const rig = makeManager({ maxConcurrency: 1, scripts: [[() => blocked, ...textStep("结束。")]] });
  const first = rig.manager.createTask({ description: "正在执行", prompt: "A" });
  const second = rig.manager.createTask({ description: "等待执行", prompt: "B" });
  const active = rig.manager.start(first.id);
  const controller = new AbortController();
  const pending = rig.manager.start(second.id, { signal: controller.signal });
  controller.abort("终止等待");
  try {
    assert.equal(rig.manager.isRunning(second.id), false);
    assert.equal((await pending.promise).task.status, TASK_STATUS.CANCELLED);
  } finally {
    release();
    await active.promise;
  }
  assert.equal(rig.gateway.callCount, 1);
});

test("共享数据库时各调度器独立计算容量，已遗留的运行记录不占新名额", () => {
  const rig = makeManager({ maxTasks: 1 });
  rig.tasks.createTask({ description: "另一会话", prompt: "p", status: TASK_STATUS.RUNNING });
  const task = rig.manager.createTask({ description: "当前会话", prompt: "q" });
  assert.equal(task.status, TASK_STATUS.CREATED);
  assert.throws(() => rig.manager.createTask({ description: "本会话超限", prompt: "x" }), /上限/);
});

test("任务存储写入故障会结算失败并释放并发位", { timeout: 2000 }, async () => {
  const rig = makeManager({ maxConcurrency: 1 });
  const task = rig.manager.createTask({ description: "状态写入失败", prompt: "运行" });
  rig.tasks.updateTask = () => { throw new Error("模拟磁盘已满"); };
  const outcome = await rig.manager.start(task.id).promise;
  assert.match(outcome.task.error, /磁盘已满/);
  assert.equal(outcome.task.status, "failed");
  assert.equal(outcome.result.aborted, false);
  assert.equal(rig.manager.isRunning(task.id), false);
});

test("绑定会话的调度器无法读取、启动或恢复另一会话的任务", async () => {
  const rig = makeManager();
  const manager = new TaskManager({
    store: rig.tasks, sessionStore: rig.sessions, gateway: rig.gateway,
    toolRegistry: rig.toolRegistry, threadId: "local",
  });
  const foreign = rig.tasks.createTask({ threadId: "other", description: "外部任务", prompt: "远端" });
  const local = manager.createTask({ threadId: "other", description: "本地任务", prompt: "本地" });
  assert.equal(local.threadId, "local");
  assert.deepEqual(manager.list({ threadId: "other" }).map((t) => t.id), [local.id]);
  assert.equal(manager.getTask(foreign.id), null);
  assert.equal((await manager.taskOutput(foreign.id)).status, "not_found");
  assert.equal((await manager.resume(foreign.id)).reason, "not_found");
  assert.throws(() => manager.start(foreign.id), /不存在/);
  assert.equal(rig.gateway.callCount, 0);
});
