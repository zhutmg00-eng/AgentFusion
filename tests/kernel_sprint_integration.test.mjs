/**
 * Kernel P5 (Wave 4b) — sprint harness, end to end through HarnessManager with
 * `FUSION_KERNEL=1` and a mocked OpenAI-style SSE endpoint (same shape as
 * `tests/kernel_mission_integration.test.mjs`).
 *
 * The one thing that is mocked is HTTP: everything else is real code —
 * `kernel_subagent_tool` → `handoff.harness.enabled` branch →
 * `createKernelSprintRunner` → `SprintHarness` → TaskManager/TaskRunner →
 * kernel `write` / `read` tools → the mission ledger and the artifact tree.
 *
 * The mock LLM routes on the requesting role (the parent's system prompt and the
 * three harness lanes' role briefs) and scripts each lane:
 *
 *   planner    write <missionDir>/sprints.json (1 sprint, user + planner criteria)
 *   generator  write hello.txt (relative to the harness workspace cwd)
 *   evaluator  read hello.txt → write <sprintDir>/evaluation-1.json → QA report
 *
 * Asserted afterwards: parent snapshot is ready with a summary, the mission is
 * `completed` / phase `completed` with a passed sprint, a two-criterion contract
 * (user + planner), one passing evaluation graded on both criteria, runs tagged
 * with all three harness roles, correct timeline counters, the artifact tree
 * (`spec.md`, `sprints.json`, contract, generator output, evaluation.json,
 * evaluation-1.json, `summary.md`), the produced `hello.txt`, and a finished
 * subrun on the parent snapshot.
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";

import { TEST_DATA_ROOT, onCleanup } from "./_helpers/env.mjs";
import { DIRS } from "../src/config.js";
import { Store } from "../src/store.js";
import { EventBus } from "../src/events.js";
import { createEngine } from "../src/engine/runtime.js";
import { HarnessManager } from "../src/harness/manager.js";
import { closeKernelStores, kernelDbPath } from "../src/harness/kernel_backend.js";
import { MissionStore } from "../src/kernel/mission/store.js";
import { TaskStore } from "../src/kernel/task/store.js";

const MODEL_ID = "deepseek-flash";
const PARENT_PREAMBLE = "你是 AgentFusion 的主代理（单一 harness）";
/* Role briefs of the three harness lanes (src/harness/kernel_backend.js). */
const PLANNER_BRIEF = "Sprint Harness 的规划者（planner）";
const GENERATOR_BRIEF = "Sprint Harness 的实现者（developer）";
const EVALUATOR_BRIEF = "Sprint Harness 的独立评估者（evaluator）";

/** Flip the kernel switch for one test and restore the previous value after. */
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
  const chunk = { id: "chatcmpl-kernel-p5", object: "chat.completion.chunk", created: 0, model: MODEL_ID };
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

/** Which agent is calling: the parent, or one of the three harness lanes. */
function roleOf(system) {
  if (system.includes(PARENT_PREAMBLE)) return "parent";
  if (system.includes(PLANNER_BRIEF)) return "planner";
  if (system.includes(GENERATOR_BRIEF)) return "generator";
  if (system.includes(EVALUATOR_BRIEF)) return "evaluator";
  return "unknown";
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
      role: roleOf(system),
      tools: (body.tools || []).map((tool) => tool.function?.name).filter(Boolean),
      messages,
      prompts: messages.filter((message) => message.role === "user").map(messageText),
      toolResults: messages.filter((message) => message.role === "tool").map(messageText),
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

/** Open the mission ledger for assertions (own connection, closed on cleanup). */
function readMissions() {
  const store = new MissionStore({ dbPath: kernelDbPath() });
  onCleanup(() => store.close());
  return store;
}

/** Open the task store for assertions (own connection, closed on cleanup). */
function readTasks() {
  const store = new TaskStore({ dbPath: kernelDbPath() });
  onCleanup(() => store.close());
  return store;
}

/** The planner's plan: one sprint, one user criterion + one planner criterion. */
const SPRINT_PLAN = [
  {
    number: 1,
    title: "Hello 应用地基",
    description: "在工作区创建 hello.txt，内容包含 hello",
    agent_id: "developer",
    criteria: [
      { id: "c1", description: "hello.txt 存在且包含 hello", threshold: 70, weight: 2, source: "user" },
      { id: "c2", description: "hello.txt 是可读的文本文件，内容非空", threshold: 70, weight: 1, source: "planner" },
    ],
  },
];

/** The evaluator's report: both criteria pass with real evidence. */
const EVALUATION_REPORT = {
  grades: [
    { criterionId: "c1", passed: true, score: 90, feedback: "Evidence: read hello.txt — 文件存在且内容包含 hello。" },
    { criterionId: "c2", passed: true, score: 85, feedback: "Evidence: read hello.txt — 可读文本文件，内容 hello from sprint 1。" },
  ],
  overallPassed: true,
  feedbackSummary: "通过：hello.txt 存在且包含 hello。",
};

/* ------------------------------------------ the full mission, through the tool */

test("kernel sprint harness (mocked LLM): subagent harness.enabled runs the whole mission", { timeout: 90000 }, async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const store = tempStore("kernel-p5-sprint");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine });
  t.after(() => {
    manager.dispose();
    store.close();
  });

  const sessionId = "kernel-p5-sprint";
  const calls = mockChatCompletions(t, (call) => {
    const last = call.messages.at(-1) || {};

    if (call.role === "parent") {
      if (last.role === "tool") {
        return sseFrames(
          { role: "assistant", content: "计划式构建已完成：hello 应用已交付，规格、契约与验收记录都已归档。" },
          "stop",
        );
      }
      return sseFrames(
        toolCallDelta(
          "tc_parent_harness",
          "subagent",
          {
            task: "构建一个 hello 应用",
            handoff: {
              goal: "构建 hello 应用",
              acceptanceCriteria: ["hello.txt 存在且包含 hello"],
              harness: { enabled: true, maxIterationsPerSprint: 2 },
            },
          },
          "这次按计划推进：先规划，再实现，最后验收。",
        ),
        "tool_calls",
      );
    }

    if (call.role === "planner") {
      if (call.toolResults.length === 0) {
        const prompt = call.prompts.join("\n");
        const match = prompt.match(/`([^`]*sprints\.json)`/);
        assert.ok(match, "the planner prompt carries the absolute sprints.json path");
        return sseFrames(
          toolCallDelta("tc_planner_write", "write", {
            path: match[1],
            content: `${JSON.stringify(SPRINT_PLAN, null, 2)}\n`,
          }),
          "tool_calls",
        );
      }
      return sseFrames(
        { role: "assistant", content: "## 产品规格\n\n标题：Hello 应用\n\n- 概述：交付一个最小的 hello 应用\n- 计划：Sprint 1 创建 hello.txt" },
        "stop",
      );
    }

    if (call.role === "generator") {
      if (call.toolResults.length === 0) {
        return sseFrames(
          toolCallDelta("tc_generator_write", "write", { path: "hello.txt", content: "hello from sprint 1\n" }),
          "tool_calls",
        );
      }
      return sseFrames(
        { role: "assistant", content: "已完成 Sprint 1：写入 hello.txt（内容 hello from sprint 1），并读回核对内容。" },
        "stop",
      );
    }

    if (call.role === "evaluator") {
      if (call.toolResults.length === 0) {
        return sseFrames(toolCallDelta("tc_evaluator_read", "read", { path: "hello.txt" }), "tool_calls");
      }
      if (call.toolResults.length === 1) {
        const prompt = call.prompts.join("\n");
        const match = prompt.match(/`([^`]*evaluation-1\.json)`/);
        assert.ok(match, "the evaluator prompt carries the absolute evaluation.json path");
        return sseFrames(
          toolCallDelta("tc_evaluator_write", "write", {
            path: match[1],
            content: `${JSON.stringify(EVALUATION_REPORT, null, 2)}\n`,
          }),
          "tool_calls",
        );
      }
      return sseFrames(
        { role: "assistant", content: "## QA 报告\n\n- c1：90 分（Evidence: read hello.txt）\n- c2：85 分（Evidence: read hello.txt）\n\n结论：通过。" },
        "stop",
      );
    }

    throw new Error(`unexpected model call: role=${call.role}`);
  });

  const missionStore = readMissions();
  const taskStore = readTasks();

  const session = manager.create({ session_id: sessionId, title: "Kernel Sprint Harness", preset: "collaborate" });
  await session.say({ content: "用计划式构建给我做一个 hello 应用（先规划，再分阶段实现，最后正式验收）" });
  await session.waitForIdle();

  /* 1. the parent turn finished and reports a summary */
  const snap = session.snapshot();
  assert.equal(snap.state, "ready", snap.error || "");
  const finalText = snap.messages.at(-1).content;
  assert.ok(finalText && finalText.trim().length > 0, "the parent produced a final answer");
  assert.match(finalText, /计划式构建已完成/);
  assert.match(finalText, /已完成|交付|归档/);
  const subrun = snap.subruns.find((run) => run.status === "done");
  assert.ok(subrun, "the outer subagent run is recorded as done");
  assert.equal(subrun.agent, "worker");

  /* 2. every agent actually ran: parent + planner + generator + evaluator */
  const roles = calls.map((call) => call.role);
  assert.ok(roles.includes("parent"));
  assert.ok(roles.includes("planner"), "the planner lane ran");
  assert.ok(roles.includes("generator"), "the generator lane ran");
  assert.ok(roles.includes("evaluator"), "the evaluator lane ran");
  assert.ok(calls.every((call) => call.role !== "unknown"), "every request hit a known lane");

  /* 3. the ledger: one harness mission, completed, with a passed sprint */
  const missions = missionStore.listMissions({ threadId: sessionId });
  assert.equal(missions.length, 1, "the harness drove the mission the delegation opened");
  const mission = missions[0];
  assert.equal(mission.harnessMode, "sprint-harness");
  assert.equal(mission.status, "completed");
  assert.equal(mission.currentPhase, "completed");
  assert.equal(mission.maxIterations, 2, "handoff.harness.maxIterationsPerSprint reaches the harness");
  assert.ok(mission.specArtifactPath, "the spec artifact path is recorded");

  const sprints = missionStore.getSprintsByMissionId(mission.id);
  assert.equal(sprints.length, 1);
  const sprint = sprints[0];
  assert.equal(sprint.sprintNumber, 1);
  assert.equal(sprint.title, "Hello 应用地基");
  assert.equal(sprint.status, "passed");

  const contract = missionStore.getActiveContractForSprint(sprint.id);
  assert.ok(contract, "an agreed contract exists");
  assert.equal(contract.criteria.length, 2);
  assert.deepEqual(contract.criteria.map((criterion) => criterion.source), ["user", "planner"]);
  assert.equal(contract.criteria[0].description, "hello.txt 存在且包含 hello");
  assert.equal(contract.criteria[0].id, "c1");

  const evaluations = missionStore.getEvaluationsBySprintId(sprint.id);
  assert.equal(evaluations.length, 1);
  assert.equal(evaluations[0].overallPassed, true);
  assert.equal(evaluations[0].grades.length, 2);
  assert.ok(evaluations[0].grades.every((grade) => grade.passed));
  assert.match(evaluations[0].grades[0].feedback, /Evidence: read hello\.txt/);

  /* 4. every harness role is on the ledger, plus the outer delegation run */
  const runs = missionStore.listAgentRuns(mission.id);
  const harnessRoles = runs.map((run) => run.harnessRole).filter(Boolean);
  for (const role of ["planner", "generator", "evaluator"]) {
    assert.ok(harnessRoles.includes(role), `a run is tagged harnessRole=${role}`);
  }
  assert.equal(runs.length, 4, "outer delegation + planner + generator + evaluator");
  assert.ok(runs.every((run) => run.status === "completed"), "every run completed");

  const timeline = missionStore.getMissionWithTimeline(mission.id);
  assert.deepEqual(timeline.summary, { totalRuns: 4, completedRuns: 4, failedRuns: 0, activeRuns: 0 });
  assert.equal(timeline.sprints.length, 1);
  assert.equal(timeline.contracts.length, 1);
  assert.equal(timeline.evaluations.length, 1);

  /* 5. the artifact tree on disk */
  const missionDir = path.join(DIRS.dataRoot, "missions", mission.id);
  const expected = [
    "spec.md",
    "sprints.json",
    "sprints/sprint-1/contract-v1.json",
    "sprints/sprint-1/attempt-1/generator-output.md",
    "sprints/sprint-1/attempt-1/evaluation.json",
    "sprints/sprint-1/evaluation-1.json",
    "summary.md",
  ];
  for (const relative of expected) {
    const file = path.join(missionDir, ...relative.split("/"));
    assert.ok(fs.existsSync(file), `missing artifact ${relative}`);
    assert.ok(fs.readFileSync(file, "utf8").trim().length > 0, `empty artifact ${relative}`);
  }
  const written = JSON.parse(fs.readFileSync(path.join(missionDir, "sprints", "sprint-1", "evaluation-1.json"), "utf8"));
  assert.equal(written.overallPassed, true);

  /* 6. the generator really wrote the deliverable into the harness workspace */
  const workspaceFile = path.join(DIRS.workspace, "harness", sessionId, "hello.txt");
  assert.ok(fs.existsSync(workspaceFile), "hello.txt landed in the session workspace");
  assert.match(fs.readFileSync(workspaceFile, "utf8"), /hello/);

  /* 7. the outer task row and the inner harness tasks are durable rows */
  const tasks = taskStore.listTasks({ threadId: sessionId });
  const outerTask = tasks.find((item) => item.lane === "worker");
  assert.ok(outerTask, "the outer delegation task exists");
  assert.equal(outerTask.status, "completed");
  assert.match(outerTask.result || "", /Mission completed: 1\/1 sprints passed\./);
  const lanes = tasks.map((item) => item.lane).sort();
  // The generator's lane is the sprint's `agent_id` ("developer"); the planner
  // and the evaluator run on their own harness lanes.
  for (const lane of ["planner", "developer", "evaluator"]) {
    assert.ok(lanes.includes(lane), `a kernel_tasks row ran on the ${lane} lane`);
  }
  assert.ok(
    tasks.filter((item) => ["planner", "developer", "evaluator"].includes(item.lane)).every((item) => item.status === "completed"),
    "every harness task completed",
  );
});

/* ------------------------------------------- resume: re-drive a failed mission */

test("kernel sprint harness (mocked LLM): handoff.harness.resume re-drives the failed mission", { timeout: 90000 }, async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const store = tempStore("kernel-p5-sprint-resume");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine });
  t.after(() => {
    manager.dispose();
    store.close();
  });

  const sessionId = "kernel-p5-resume";
  let delegations = 0;
  let evaluationPasses = false;

  const calls = mockChatCompletions(t, (call) => {
    const last = call.messages.at(-1) || {};

    if (call.role === "parent") {
      // NB: the final texts must not read like an announced next step
      // ("我先…"), or the kernel turn runner nudges the parent into another
      // model call (announcedNextStep).
      if (last.role === "tool") {
        return sseFrames(
          {
            role: "assistant",
            content: delegations === 1 ? "第一次验收没通过：hello.txt 不满足验收标准，结果已如实记录。" : "续跑完成：hello 应用已通过验收。",
          },
          "stop",
        );
      }
      delegations += 1;
      const resume = delegations > 1;
      return sseFrames(
        toolCallDelta(
          `tc_parent_${delegations}`,
          "subagent",
          {
            task: "构建一个 hello 应用",
            handoff: {
              goal: "构建 hello 应用",
              acceptanceCriteria: ["hello.txt 存在且包含 hello"],
              harness: { enabled: true, maxIterationsPerSprint: 1, resume },
            },
          },
          resume ? "按上次的记录继续推进。" : "先按计划推进。",
        ),
        "tool_calls",
      );
    }

    if (call.role === "planner") {
      if (call.toolResults.length === 0) {
        const match = call.prompts.join("\n").match(/`([^`]*sprints\.json)`/);
        assert.ok(match, "the planner prompt carries the absolute sprints.json path");
        return sseFrames(
          toolCallDelta("tc_planner_write", "write", {
            path: match[1],
            content: `${JSON.stringify(SPRINT_PLAN, null, 2)}\n`,
          }),
          "tool_calls",
        );
      }
      return sseFrames({ role: "assistant", content: "## 产品规格\n\n标题：Hello 应用\n\n- Sprint 1 创建 hello.txt" }, "stop");
    }

    if (call.role === "generator") {
      if (call.toolResults.length === 0) {
        return sseFrames(
          toolCallDelta("tc_generator_write", "write", {
            path: "hello.txt",
            content: evaluationPasses ? "hello from sprint 1 (fixed)\n" : "placeholder\n",
          }),
          "tool_calls",
        );
      }
      return sseFrames({ role: "assistant", content: "已完成 Sprint 1：写入 hello.txt。" }, "stop");
    }

    if (call.role === "evaluator") {
      if (call.toolResults.length === 0) {
        return sseFrames(toolCallDelta("tc_evaluator_read", "read", { path: "hello.txt" }), "tool_calls");
      }
      if (call.toolResults.length === 1) {
        const match = call.prompts.join("\n").match(/`([^`]*evaluation-\d+\.json)`/);
        assert.ok(match, "the evaluator prompt carries the absolute evaluation.json path");
        const report = evaluationPasses
          ? EVALUATION_REPORT
          : {
              grades: [
                { criterionId: "c1", passed: false, score: 30, feedback: "Evidence: read hello.txt — 内容不含 hello。" },
                { criterionId: "c2", passed: true, score: 80, feedback: "Evidence: read hello.txt — 文本文件可读。" },
              ],
              overallPassed: false,
              feedbackSummary: "不通过：hello.txt 内容不满足要求。",
            };
        return sseFrames(
          toolCallDelta("tc_evaluator_write", "write", {
            path: match[1],
            content: `${JSON.stringify(report, null, 2)}\n`,
          }),
          "tool_calls",
        );
      }
      return sseFrames({ role: "assistant", content: "## QA 报告\n\n结论已在报告中写明。" }, "stop");
    }

    throw new Error(`unexpected model call: role=${call.role}`);
  });

  const missionStore = readMissions();
  const session = manager.create({ session_id: sessionId, title: "Kernel Sprint Harness Resume", preset: "collaborate" });

  /* turn 1: the evaluation fails, so the mission ends `failed` */
  await session.say({ content: "用计划式构建做一个 hello 应用" });
  await session.waitForIdle();

  const snap1 = session.snapshot();
  assert.equal(snap1.state, "ready", snap1.error || "");
  const failedSubrun = snap1.subruns.at(-1);
  assert.notEqual(failedSubrun.status, "done", "the harness mission did not pass");

  const afterFirst = missionStore.listMissions({ threadId: sessionId });
  assert.equal(afterFirst.length, 1);
  const mission = afterFirst[0];
  assert.equal(mission.harnessMode, "sprint-harness");
  assert.equal(mission.status, "failed");
  assert.equal(mission.currentPhase, "failed");
  const failedSprint = missionStore.getSprintsByMissionId(mission.id)[0];
  assert.equal(failedSprint.status, "failed");
  assert.equal(missionStore.getEvaluationsBySprintId(failedSprint.id).length, 1);

  const plannerCallsAfterTurnOne = calls.filter((call) => call.role === "planner").length;
  assert.equal(plannerCallsAfterTurnOne, 2, "the planner ran once (write + summary)");

  /* turn 2: `resume: true` picks the failed mission up instead of planning again */
  evaluationPasses = true;
  await session.say({ content: "接着上次的进度继续做完" });
  await session.waitForIdle();

  const snap2 = session.snapshot();
  assert.equal(snap2.state, "ready", snap2.error || "");
  assert.equal(snap2.subruns.length, 2, "one subrun per delegation");
  assert.equal(snap2.subruns.at(-1).status, "done");
  assert.match(snap2.messages.at(-1).content, /续跑完成/);

  assert.equal(
    calls.filter((call) => call.role === "planner").length,
    plannerCallsAfterTurnOne,
    "a resumed mission never re-runs the planner",
  );

  const resumed = missionStore.getAgentMission(mission.id);
  assert.equal(resumed.id, afterFirst[0].id, "the failed mission was resumed, not replaced");
  assert.equal(resumed.status, "completed");
  assert.equal(resumed.currentPhase, "completed");

  const passedSprint = missionStore.getSprintsByMissionId(mission.id)[0];
  assert.equal(passedSprint.id, failedSprint.id);
  assert.equal(passedSprint.status, "passed");

  const evaluations = missionStore.getEvaluationsBySprintId(passedSprint.id);
  assert.equal(evaluations.length, 2, "attempt 1 failed, then the resumed attempt passed");
  assert.deepEqual(evaluations.map((item) => item.attemptNumber), [1, 2]);
  assert.equal(evaluations[0].contractId, evaluations[1].contractId);
  assert.equal(missionStore.listContractsBySprintId(passedSprint.id).length, 1);
  const sprintDir = path.join(DIRS.dataRoot, "missions", mission.id, "sprints", "sprint-1");
  for (const [i, evaluation] of evaluations.entries()) {
    const report = JSON.parse(fs.readFileSync(path.join(sprintDir, "attempt-" + (i + 1), "evaluation.json"), "utf8"));
    assert.equal(report.overallPassed, i === 1);
    assert.ok(evaluation.generatorRunId && evaluation.evaluatorRunId);
  }
  assert.equal(evaluations.at(-1).overallPassed, true);
  const contract = missionStore.getActiveContractForSprint(passedSprint.id);
  assert.equal(contract.criteria.length, 2);
  assert.deepEqual(contract.criteria.map((criterion) => criterion.source), ["user", "planner"]);

  /* the resumed turn's generator/evaluator runs land in the mission being driven */
  const runs = missionStore.listAgentRuns(mission.id);
  const generatorRuns = runs.filter((run) => run.harnessRole === "generator");
  const evaluatorRuns = runs.filter((run) => run.harnessRole === "evaluator");
  assert.equal(generatorRuns.length, 2, "one generator run per turn, both under the resumed mission");
  assert.equal(evaluatorRuns.length, 2, "one evaluator run per turn, both under the resumed mission");
  assert.equal(runs.filter((run) => run.harnessRole === "planner").length, 1);
  assert.equal(runs.filter((run) => !run.harnessRole).length, 1, "only turn 1's outer delegation run is role-less here");
});
