/**
 * H-16 — sub-agent final step: work → warn → report (tools off, structured report).
 */
import "./_helpers/env.mjs";
import { onCleanup, testPath } from "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import { TaskRunner, TaskStore } from "../src/kernel/task/index.js";
import { SessionStore } from "../src/kernel/session/index.js";
import { ToolExecutor, ToolRegistry } from "../src/kernel/tools/index.js";
import { createFinalStepPolicy, buildFinalReport, FINAL_STEP_WARNING, FINAL_STEP_REFUSAL } from "../src/kernel/task/final_step.js";
import { TASK_STATUS, FINAL_REPORT_NUDGE, emptyUsage } from "../src/kernel/contracts.js";

/* ------------------------------------------------------------------ helpers */

let counter = 0;
const openStore = (label) => {
  counter += 1;
  const store = new TaskStore({ dbPath: testPath(`final-step-${label}-${counter}.sqlite`) });
  onCleanup(() => store.close());
  return store;
};
const openSessions = (label) => {
  counter += 1;
  const store = new SessionStore({ dbPath: testPath(`final-step-s-${label}-${counter}.sqlite`) });
  onCleanup(() => store.close());
  return store;
};

const USAGE = { ...emptyUsage(), input: 10, output: 5, totalPromptTokens: 10, total: 15 };

function textStep(text) {
  return [{ type: "finish", reason: "stop", message: { content: [{ type: "text", text }], stopReason: "stop", usage: USAGE } }];
}
function toolStep(calls) {
  const blocks = calls.map((c) => ({ type: "tool_call", id: c.id, name: c.name, args: c.args ?? {} }));
  return [
    ...calls.map((c) => ({ type: "tool_call_start", id: c.id, name: c.name })),
    ...calls.map((c) => ({ type: "tool_call_end", id: c.id, name: c.name, args: c.args ?? {} })),
    { type: "finish", reason: "tool_calls", message: { content: blocks, stopReason: "tool_calls", usage: USAGE } },
  ];
}
function createGateway(scripts) {
  const calls = [];
  let index = 0;
  return {
    calls,
    stream(request) {
      const script = scripts[index];
      index += 1;
      calls.push(request);
      return (async function* () {
        if (!script) throw new Error(`没有第 ${index} 次模型调用的脚本`);
        for (const item of script) yield item;
      })();
    },
  };
}
function createToolRegistry(executed) {
  const registry = new ToolRegistry();
  for (const name of ["read", "grep", "write"]) {
    registry.register({
      name,
      description: `${name} fake`,
      parameters: { type: "object", properties: {} },
      readOnly: name !== "write",
      execute: async (args) => {
        executed.push({ name, args });
        return `${name} 结果`;
      },
    });
  }
  return registry;
}
function makeRunner({ scripts, executed, taskInput = {}, runnerOptions = {} }) {
  const tasks = openStore("tasks");
  const sessions = openSessions("sessions");
  const gateway = createGateway(scripts);
  const runner = new TaskRunner({
    store: tasks,
    sessionStore: sessions,
    gateway,
    toolRegistry: createToolRegistry(executed),
    cwd: "/work",
    turnOptions: { retryDelayMs: 0 },
    ...runnerOptions,
  });
  const task = tasks.createTask({ description: "d", prompt: "做点事", lane: "worker", ...taskInput });
  return { runner, task, gateway, tasks };
}

/* --------------------------------------------------- final_step.js (unit) */

test("H-16 finalStepPolicy：work / warn / report 三段；report 段不暴露工具、prompt 加提醒、执行器拒绝执行", async () => {
  const policy = createFinalStepPolicy({ budget: 3, warnBefore: 1 });
  assert.equal(policy.phase(0), "work");
  assert.equal(policy.phase(1), "work");
  assert.equal(policy.phase(2), "warn");
  assert.equal(policy.phase(3), "report");
  assert.equal(policy.phase(9), "report");
  const specs = [{ name: "read" }];
  assert.deepEqual(policy.toolsFor(specs, 0), specs);
  assert.deepEqual(policy.toolsFor(specs, 2), specs, "warn 段仍有工具");
  assert.deepEqual(policy.toolsFor(specs, 3), []);
  assert.equal(policy.promptFor("系统", 0), "系统");
  assert.equal(policy.promptFor("系统", 2), "系统" + FINAL_STEP_WARNING);
  assert.equal(policy.promptFor("系统", 3), "系统");

  // The wrapped executor counts executed batches and refuses the report step.
  const ran = [];
  const executor = { executeBatch: async (calls) => { ran.push(calls); return calls.map((c) => ({ toolCallId: c.id, toolName: c.name, content: "ok", isError: false, durationMs: 1 })); } };
  const policy2 = createFinalStepPolicy({ budget: 2, warnBefore: 1 });
  const wrapped = policy2.wrapExecutor(executor);
  assert.equal(policy2.nextStep, 0);
  await wrapped.executeBatch([{ id: "1", name: "read" }]);
  await wrapped.executeBatch([{ id: "2", name: "read" }]);
  assert.equal(policy2.nextStep, 2);
  const refused = await wrapped.executeBatch([{ id: "3", name: "write" }, { id: "4", name: "read" }]);
  assert.equal(ran.length, 2, "report 段的调用不会到达真实执行器");
  assert.equal(refused.length, 2);
  assert.ok(refused.every((r) => r.isError === true && r.blocked === true && r.content[0].text === FINAL_STEP_REFUSAL));
  assert.equal(policy2.nextStep, 2, "被拒绝的批次不计步");
});

test("H-16 buildFinalReport：结构化报告字段", () => {
  const result = {
    text: "报告", segments: ["a", "报告"], steps: 3, ms: 1234, error: null,
    toolsUsed: ["read", "read", "write"],
    toolCalls: [{ name: "read", ok: true }, { name: "write", ok: false }],
    usage: USAGE,
  };
  const report = buildFinalReport({ result, task: { lane: "worker" }, profile: { name: "worker" }, status: TASK_STATUS.COMPLETED, budget: 2, policy: { completed: 2 }, now: () => 42 });
  assert.equal(report.lane, "worker");
  assert.equal(report.status, "completed");
  assert.equal(report.summary, "报告");
  assert.equal(report.incomplete, false);
  assert.equal(report.steps, 3);
  assert.equal(report.workSteps, 2);
  assert.equal(report.maxSteps, 2);
  assert.equal(report.budgetExhausted, true);
  assert.deepEqual(report.toolsUsed, ["read", "write"]);
  assert.equal(report.toolCallCount, 2);
  assert.equal(report.toolFailureCount, 1);
  assert.equal(report.createdAt, 42);
  const failed = buildFinalReport({ result: { ...result, error: "max_steps" }, status: TASK_STATUS.FAILED, budget: 5 });
  assert.equal(failed.incomplete, true);
  assert.equal(failed.error, "max_steps");
});

/* --------------------------------------------------- TaskRunner integration */

test("H-16 TaskRunner：最后一步不暴露工具、带收尾提示；模型给出报告 → completed + 结构化 report（meta.report）", async () => {
  const executed = [];
  const { runner, task, gateway, tasks } = makeRunner({
    executed,
    taskInput: { maxSteps: 2 },
    scripts: [
      toolStep([{ id: "c1", name: "read", args: { path: "a" } }]), // step 0: work
      toolStep([{ id: "c2", name: "grep", args: { q: "x" } }]),   // step 1: warn (last working step)
      textStep("最终报告：完成。"),                                 // step 2: report
    ],
  });
  const { task: final, result, report } = await runner.runTask(task.id);
  assert.equal(final.status, TASK_STATUS.COMPLETED);
  assert.equal(result.error, null);
  assert.equal(result.steps, 3);
  assert.deepEqual(executed.map((c) => c.name), ["read", "grep"]);

  assert.equal(gateway.calls.length, 3);
  assert.ok(gateway.calls[0].tools.length > 0, "work 段有工具");
  assert.ok(gateway.calls[1].tools.length > 0, "warn 段仍有工具");
  assert.match(gateway.calls[1].system, /步数即将用尽/, "warn 段的 system 带提醒");
  assert.deepEqual(gateway.calls[2].tools, [], "最后一步不暴露任何工具");
  assert.doesNotMatch(gateway.calls[2].system, /步数即将用尽/, "最后一步不再需要提前提醒");
  assert.equal(gateway.calls[2].messages.at(-1).content, FINAL_REPORT_NUDGE);

  assert.equal(report.summary, "最终报告：完成。");
  assert.equal(report.incomplete, false);
  assert.equal(report.workSteps, 2);
  assert.deepEqual(report.toolsUsed, ["read", "grep"]);
  assert.deepEqual(final.meta.report, report, "结构化报告持久化到 task.meta.report");
  assert.equal(final.result, "最终报告：完成。", "task.result 仍是纯文本，兼容既有消费者");
});

test("H-16 TaskRunner：最后一步模型仍发起 tool_call → 不执行任何工具，报告已输出文本并标记未完成（max_steps）", async () => {
  const executed = [];
  const { runner, task } = makeRunner({
    executed,
    taskInput: { maxSteps: 1 },
    scripts: [
      toolStep([{ id: "c1", name: "read" }]),               // step 0: work + warn
      toolStep([{ id: "c2", name: "write" }]),               // step 1: report — model violates
    ],
  });
  const { task: final, report } = await runner.runTask(task.id);
  assert.deepEqual(executed.map((c) => c.name), ["read"], "最后一步的 write 未执行");
  assert.equal(final.status, TASK_STATUS.FAILED);
  assert.equal(final.error, "max_steps");
  assert.equal(report.incomplete, true);
  assert.equal(report.error, "max_steps");
  assert.equal(report.budgetExhausted, true);
  assert.equal(report.workSteps, 1);
  assert.equal(final.meta.report.error, "max_steps");
});

test("H-16 TaskRunner：包装执行器在 report 段拒绝执行（防线独立于 TurnRunner）", async () => {
  const policy = createFinalStepPolicy({ budget: 1 });
  const ran = [];
  const inner = { executeBatch: async (calls) => { ran.push(calls); return []; } };
  const wrapped = policy.wrapExecutor(inner);
  await wrapped.executeBatch([{ id: "x", name: "read" }]); // step 0 → allowed (reaches inner)
  assert.equal(ran.length, 1);
  const refused = await wrapped.executeBatch([{ id: "y", name: "write" }]); // step 1 → refused
  assert.equal(ran.length, 1, "report 段的调用不到达真实执行器");
  assert.equal(refused[0].blocked, true);
  assert.match(refused[0].content[0].text, /最后一步/);
});
