/**
 * Kernel P4 — mission / crew ledger, end to end through HarnessManager with
 * `FUSION_KERNEL=1` and a mocked OpenAI-style SSE endpoint (same shape as
 * `tests/kernel_p2p3_integration.test.mjs`).
 *
 * What is asserted:
 *  - the delegated child's request messages carry the rendered `<handoff>` block
 *    including the parent's custom constraints / acceptance criteria;
 *  - kernel.db holds the ledger: one mission per turn (a parallel batch shares
 *    it), one completed run + one completed handoff per job, the normalised
 *    packet on every handoff (defaults filled in when none was given);
 *  - the mission status rolls up to `completed` and `getMissionWithTimeline()`
 *    reports the right counters;
 *  - the ledger ids land on the `kernel_tasks` row meta;
 *  - a failed child marks its run / handoff / mission `failed`.
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";

import { TEST_DATA_ROOT, onCleanup } from "./_helpers/env.mjs";
import { Store } from "../src/store.js";
import { EventBus } from "../src/events.js";
import { createEngine } from "../src/engine/runtime.js";
import { HarnessManager } from "../src/harness/manager.js";
import { closeKernelStores, kernelDbPath } from "../src/harness/kernel_backend.js";
import { createKernelSubagentTool } from "../src/harness/kernel_subagent_tool.js";
import { MissionStore } from "../src/kernel/mission/store.js";
import { DEFAULT_HANDOFF_DELIVERABLE } from "../src/kernel/mission/handoff.js";
import { TaskStore } from "../src/kernel/task/store.js";

const MODEL_ID = "deepseek-flash";
const PARENT_PREAMBLE = "你是 AgentFusion 的主代理（单一 harness）";
const EXPLORE_PREAMBLE = "只读侦察子代理（explore）";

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
  const chunk = { id: "chatcmpl-kernel-p4", object: "chat.completion.chunk", created: 0, model: MODEL_ID };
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
      // Every user/assistant text the child was given, concatenated.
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

/* -------------------------------------------------- 1. handoff → prompt + ledger */

test("kernel mission ledger (mocked LLM): a handoff reaches the child prompt and lands in kernel.db", { timeout: 60000 }, async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const store = tempStore("kernel-p4-handoff");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine });
  t.after(() => {
    manager.dispose();
    store.close();
  });

  const sessionId = "kernel-p4-handoff";
  const childCalls = [];
  const calls = mockChatCompletions(t, (call) => {
    const last = call.messages.at(-1) || {};
    if (call.isChild) {
      assert.match(call.system, new RegExp(EXPLORE_PREAMBLE));
      childCalls.push(call);
      return last.role === "tool"
        ? sseFrames({ role: "assistant", content: "## 结论\n目录已列出，子代理完成。" }, "stop")
        : sseFrames(toolCallDelta("tc_child_ls", "ls", { path: "." }), "tool_calls");
    }
    assert.match(call.system, new RegExp(PARENT_PREAMBLE));
    if (last.role === "tool") return sseFrames({ role: "assistant", content: "主代理汇总完成。" }, "stop");
    const secondTurn = String(last.content || "").includes("第二轮");
    return sseFrames(
      toolCallDelta(
        secondTurn ? "tc_parent_single" : "tc_parent_parallel",
        "subagent",
        secondTurn
          ? {
              agent: "explore",
              task: "单任务再看一眼",
              handoff: { goal: "复核目录结构", writeBack: "decision" },
            }
          : {
              tasks: [
                {
                  agent: "explore",
                  task: "列出当前工作区",
                  handoff: {
                    goal: "审计只读目录",
                    context: ["父对话：用户想确认仓库结构是否完整"],
                    constraints: ["禁止修改任何文件", "只读浏览"],
                    acceptanceCriteria: ["给出文件清单与一句话结论"],
                    artifactRefs: ["README.md"],
                    writeBack: "artifact",
                  },
                },
                { agent: "explore", task: "再查一遍" },
              ],
            },
        secondTurn ? "再派一个子代理复查。" : "让我派两个子代理并行探查。",
      ),
      "tool_calls",
    );
  });

  const missionStore = readMissions();
  const taskStore = readTasks();

  const session = manager.create({ session_id: sessionId, title: "Kernel 任务账本", preset: "collaborate" });
  await session.say({ content: "帮我并行检查这个项目" });
  await session.waitForIdle();

  const snap = session.snapshot();
  assert.equal(snap.state, "ready", snap.error || "");
  assert.equal(snap.messages.at(-1).content, "让我派两个子代理并行探查。\n\n主代理汇总完成。");
  assert.equal(snap.subruns.length, 2);
  assert.ok(snap.subruns.every((run) => run.status === "done"));

  /* 1. the child's prompt carries the rendered handoff block */
  const childPrompts = childCalls.flatMap((call) => call.prompts);
  assert.ok(childPrompts.length >= 4, "two children x two model calls");
  const withHandoff = childPrompts.find((text) => text.includes("审计只读目录"));
  assert.ok(withHandoff, "the child received the custom goal");
  assert.match(withHandoff, /<handoff>\n/);
  assert.match(withHandoff, /Goal: 审计只读目录/);
  assert.match(withHandoff, /Context:\n- 父对话：用户想确认仓库结构是否完整/);
  assert.match(withHandoff, /Constraints:\n- 禁止修改任何文件\n- 只读浏览/);
  assert.match(withHandoff, /Acceptance criteria:\n- 给出文件清单与一句话结论/);
  assert.match(withHandoff, /Artifacts to inspect:\n- README\.md/);
  assert.match(withHandoff, /Write back as: artifact/);
  assert.match(withHandoff, /<\/handoff>/);
  assert.match(withHandoff, /^列出当前工作区\n\n<handoff>/, "the task text stays in front of the block");

  // the job without an explicit handoff still gets the default packet
  const defaulted = childPrompts.find((text) => text.startsWith("再查一遍"));
  assert.ok(defaulted, "the second child ran with its own task text");
  assert.match(defaulted, /<handoff>/);
  assert.match(defaulted, /Goal: 子代理 explore #2：再查一遍/, "goal falls back to the task description");
  assert.match(defaulted, /Context:\n- 再查一遍/);
  assert.match(
    defaulted,
    new RegExp(`Deliverable: ${DEFAULT_HANDOFF_DELIVERABLE.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}`),
  );
  assert.match(defaulted, /Write back as: summary/);

  /* 2. one mission for the turn, one run + one handoff per job */
  const missions = missionStore.listMissions({ threadId: sessionId });
  assert.equal(missions.length, 1, "both parallel jobs share the turn's mission");
  const mission = missions[0];
  assert.equal(mission.rootMessageId, "turn:1");
  assert.equal(mission.threadId, sessionId);
  assert.equal(mission.title, "子代理 explore #1：列出当前工作区");
  assert.match(mission.objective, /列出当前工作区/);
  assert.equal(mission.status, "completed");

  const runs = missionStore.listAgentRuns(mission.id);
  assert.equal(runs.length, 2);
  for (const run of runs) {
    assert.equal(run.status, "completed", run.taskId);
    assert.equal(run.agentId, "explore");
    assert.equal(run.agentName, "explore");
    assert.equal(run.executionMode, "explore");
    assert.equal(run.outputSummary, "## 结论\n目录已列出，子代理完成。");
  }

  const handoffs = missionStore.listAgentHandoffs(mission.id);
  assert.equal(handoffs.length, 2);
  assert.ok(handoffs.every((handoff) => handoff.status === "completed"));
  assert.ok(handoffs.every((handoff) => handoff.resultSummary === "## 结论\n目录已列出，子代理完成。"));
  const audited = handoffs.find((handoff) => handoff.packet.goal === "审计只读目录");
  assert.ok(audited, "the custom packet is stored verbatim (normalised)");
  assert.deepEqual(audited.packet.context, ["父对话：用户想确认仓库结构是否完整"]);
  assert.deepEqual(audited.packet.constraints, ["禁止修改任何文件", "只读浏览"]);
  assert.deepEqual(audited.packet.acceptanceCriteria, ["给出文件清单与一句话结论"]);
  assert.deepEqual(audited.packet.artifactRefs, ["README.md"]);
  assert.equal(audited.packet.writeBack, "artifact");
  assert.equal(audited.packet.deliverable, DEFAULT_HANDOFF_DELIVERABLE);
  assert.equal(audited.packet.harness, undefined, "no harness block unless asked for");

  const defaultedHandoff = handoffs.find((handoff) => handoff.packet.goal === "子代理 explore #2：再查一遍");
  assert.ok(defaultedHandoff);
  assert.equal(defaultedHandoff.packet.writeBack, "summary");
  assert.deepEqual(defaultedHandoff.packet.constraints, []);
  assert.deepEqual(defaultedHandoff.packet.context, ["再查一遍"]);
  assert.equal(defaultedHandoff.packet.deliverable, DEFAULT_HANDOFF_DELIVERABLE);

  // every handoff points at its run, and every run at its handoff
  for (const handoff of handoffs) {
    const run = missionStore.getAgentRun(handoff.toRunId);
    assert.ok(run, "toRunId resolves");
    assert.equal(run.spawnedByHandoffId, handoff.id);
    assert.equal(run.missionId, mission.id);
  }

  /* 3. the timeline roll-up */
  const timeline = missionStore.getMissionWithTimeline(mission.id);
  assert.equal(timeline.mission.id, mission.id);
  assert.deepEqual(timeline.summary, {
    totalRuns: 2,
    completedRuns: 2,
    failedRuns: 0,
    activeRuns: 0,
  });
  assert.equal(timeline.runs.length, 2);
  assert.equal(timeline.handoffs.length, 2);
  assert.deepEqual(timeline.sprints, []);
  assert.deepEqual(timeline.contracts, []);
  assert.deepEqual(timeline.evaluations, []);

  /* 4. the ledger ids ride along on the kernel_tasks rows */
  const tasks = taskStore.listTasks().filter((task) => task.lane === "explore");
  assert.equal(tasks.length, 2);
  const ledTask = tasks.find((task) => task.description.includes("列出当前工作区"));
  const plainTask = tasks.find((task) => task.description.includes("再查一遍"));
  assert.equal(ledTask.meta.missionId, mission.id);
  assert.equal(ledTask.meta.runId, audited.toRunId);
  assert.equal(ledTask.meta.handoffId, audited.id);
  assert.equal(ledTask.meta.rootMessageId, "turn:1");
  assert.equal(plainTask.meta.missionId, mission.id, "both jobs share the mission");
  assert.equal(plainTask.meta.runId, defaultedHandoff.toRunId);
  assert.equal(missionStore.getAgentRunByTaskId(ledTask.id).id, ledTask.meta.runId);

  /* 5. Rebuild the runner between turns. Its counter must not reuse turn:1. */
  await session.setProject(null);
  await session.say({ content: "第二轮：再派一个子代理复查" });
  await session.waitForIdle();

  const snap2 = session.snapshot();
  assert.equal(snap2.state, "ready", snap2.error || "");
  assert.equal(snap2.messages.at(-1).content, "再派一个子代理复查。\n\n主代理汇总完成。");
  const singlePrompts = childCalls.flatMap((call) => call.prompts).filter((text) => text.startsWith("单任务再看一眼"));
  assert.ok(singlePrompts.length, "the single-mode job reached the child");
  assert.match(singlePrompts[0], /Goal: 复核目录结构/);
  assert.match(singlePrompts[0], /Write back as: decision/);

  const allMissions = missionStore.listMissions({ threadId: sessionId });
  assert.equal(allMissions.length, 2, "a new turn opens a new mission");
  const secondMission = allMissions.find((item) => item.id !== mission.id);
  assert.equal(secondMission.rootMessageId, "turn:2");
  assert.equal(secondMission.status, "completed");
  const secondRuns = missionStore.listAgentRuns(secondMission.id);
  assert.equal(secondRuns.length, 1);
  assert.equal(secondRuns[0].status, "completed");
  const secondHandoffs = missionStore.listAgentHandoffs(secondMission.id);
  assert.equal(secondHandoffs.length, 1);
  assert.equal(secondHandoffs[0].packet.goal, "复核目录结构");
  assert.equal(secondHandoffs[0].packet.writeBack, "decision");
  assert.equal(secondHandoffs[0].status, "completed");
  // the first mission is untouched by the second turn
  assert.equal(missionStore.listAgentRuns(mission.id).length, 2);
  assert.ok(calls.length >= 8);
});

/* ------------------------------------------- 2. a failed child marks the ledger */

test("kernel mission ledger (mocked LLM): a failed child marks run, handoff and mission failed", { timeout: 60000 }, async (t) => {
  enableKernel(t);
  const engine = await offlineEngine();
  const store = tempStore("kernel-p4-failed");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine });
  t.after(() => {
    manager.dispose();
    store.close();
  });

  const sessionId = "kernel-p4-failed";
  const calls = mockChatCompletions(t, (call) => {
    const last = call.messages.at(-1) || {};
    if (call.isChild) {
      // An empty stream: the child's model call fails, so the task fails.
      return "data: [DONE]\n\n";
    }
    if (last.role === "tool") return sseFrames({ role: "assistant", content: "子代理失败了，我如实汇报。" }, "stop");
    return sseFrames(
      toolCallDelta("tc_parent_fail", "subagent", {
        agent: "explore",
        task: "去查一个会失败的东西",
        handoff: { goal: "必须失败", constraints: ["不许重试"] },
      }),
      "tool_calls",
    );
  });

  const missionStore = readMissions();
  const session = manager.create({ session_id: sessionId, title: "Kernel 任务失败账本", preset: "collaborate" });
  await session.say({ content: "让子代理去查" });
  await session.waitForIdle();

  const snap = session.snapshot();
  assert.equal(snap.state, "ready", snap.error || "");
  assert.equal(snap.messages.at(-1).content, "子代理失败了，我如实汇报。");
  const subrun = snap.subruns.at(-1);
  assert.notEqual(subrun.status, "done", "the child did not succeed");

  const missions = missionStore.listMissions({ threadId: sessionId });
  assert.equal(missions.length, 1);
  const mission = missions[0];
  const runs = missionStore.listAgentRuns(mission.id);
  assert.equal(runs.length, 1);
  assert.equal(runs[0].status, "failed");
  assert.ok(runs[0].outputSummary, "the failure reason is recorded as the summary");
  const handoffs = missionStore.listAgentHandoffs(mission.id);
  assert.equal(handoffs.length, 1);
  assert.equal(handoffs[0].status, "failed");
  assert.equal(handoffs[0].resultSummary, runs[0].outputSummary);
  assert.deepEqual(handoffs[0].packet.constraints, ["不许重试"]);
  assert.equal(mission.status, "failed");
  assert.deepEqual(missionStore.getMissionWithTimeline(mission.id).summary, {
    totalRuns: 1,
    completedRuns: 0,
    failedRuns: 1,
    activeRuns: 0,
  });
  assert.ok(calls.length >= 3);
});

/* ---------------------------------- 3. the schema advertises handoff on the items */

test("kernel subagent tool: the item schema advertises handoff and keeps additionalProperties:false", () => {
  const tool = createKernelSubagentTool({
    runner: { sessionId: "schema-session", turnCount: 1, modelId: MODEL_ID },
    taskManager: { createTask() {}, start() {}, profiles: [] },
    availableAgents: [{ name: "explore", description: "只读侦察", tools: "all", readOnly: true }],
  });

  assert.equal(tool.parameters.type, "object");
  assert.equal(tool.parameters.additionalProperties, false);
  for (const key of ["tasks", "chain"]) {
    const item = tool.parameters.properties[key].items;
    assert.equal(item.type, "object");
    assert.equal(item.additionalProperties, false, `${key}[] items stay closed`);
    assert.equal(item.properties.handoff.type, "object");
    const fields = Object.keys(item.properties.handoff.properties).sort();
    assert.deepEqual(fields, [
      "acceptanceCriteria",
      "artifactRefs",
      "constraints",
      "context",
      "deliverable",
      "goal",
      "harness",
      "writeBack",
    ]);
    assert.equal(item.properties.handoff.additionalProperties, false);
    assert.deepEqual(
      Object.keys(item.properties.handoff.properties.harness.properties).sort(),
      ["enabled", "maxIterationsPerSprint", "resume"],
    );
    assert.deepEqual(item.properties.handoff.properties.writeBack.enum, ["summary", "artifact", "decision", "patch"]);
  }
  // P5 (Wave 4b): single-mode handoff is advertised on the top level too, so the
  // model can see handoff.harness when it delegates one job.
  assert.deepEqual(Object.keys(tool.parameters.properties).sort(), ["agent", "chain", "handoff", "task", "tasks"]);
  assert.match(tool.description, /handoff/);
  assert.match(tool.description, /<handoff>/);
});
