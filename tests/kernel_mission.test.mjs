/**
 * Kernel P4 — unit tests for the mission / crew ledger (handoff / store / crew).
 *
 * Contract: docs/KERNEL_P4_P5_CONTRACT.md §4 (see "P4 测试最少覆盖").
 * Everything here is offline: a temporary sqlite file under `TEST_DATA_ROOT`
 * (`testPath`), closed via `onCleanup`, plus pure-function checks on the
 * handoff packet normaliser / renderer.
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";

import { onCleanup, testPath } from "./_helpers/env.mjs";
import { HANDOFF_WRITE_BACKS, MISSION_STATUS, RUN_STATUS } from "../src/kernel/contracts.js";
import {
  MissionStore,
  getMissionTimeline,
  handoffText,
  normalizeHandoffPacket,
  refreshMissionStatus,
  registerTask,
  summarizeMarkdown,
  summarizeText,
  syncTaskResult,
  syncTaskStatus,
  taskPromptWithHandoff,
} from "../src/kernel/mission/index.js";
import {
  DEFAULT_HANDOFF_DELIVERABLE,
  DEFAULT_HANDOFF_GOAL,
} from "../src/kernel/mission/handoff.js";

/** `nowIso()` has millisecond resolution: separate ordered writes explicitly. */
const tick = (ms = 12) => new Promise((resolve) => setTimeout(resolve, ms));

let dbCounter = 0;
/** A throw-away ledger on a unique sqlite file, closed by the test harness. */
function openStore(label) {
  dbCounter += 1;
  const store = new MissionStore({ dbPath: testPath("data", `mission-${label}-${dbCounter}.db`) });
  onCleanup(() => store.close());
  return store;
}

/* ------------------------------------------------------------- handoff.js */

test("handoff: summarizeText collapses whitespace and truncates on a boundary", () => {
  assert.equal(summarizeText("  a\n\t b   c  "), "a b c");
  assert.equal(summarizeText(""), "");
  assert.equal(summarizeText(null), "");
  assert.equal(summarizeText("x".repeat(10), 40), "x".repeat(10), "short text is untouched");

  const long = `${"word ".repeat(60)}end`;
  const cut = summarizeText(long, 40);
  assert.ok(cut.endsWith("…"), cut);
  assert.ok(cut.length <= 40, `expected <= 40 chars, got ${cut.length}`);
  assert.ok(!cut.includes("  "), "no double space at the cut");
  assert.ok(cut.startsWith("word word"));
});

test("handoff: summarizeMarkdown keeps blocks but drops CRLF and repeated blank lines", () => {
  const source = "line one  \r\n\r\n\r\n\r\nline two\t\r\n\r\nline three\n\n\n\nline four";
  assert.equal(summarizeMarkdown(source), "line one\n\nline two\n\nline three\n\nline four");
  assert.equal(summarizeMarkdown("   "), "");
  assert.equal(summarizeMarkdown(undefined), "");
});

test("handoff: normalizeHandoffPacket fills every default", () => {
  const packet = normalizeHandoffPacket(null, "", "做点事");
  assert.equal(packet.goal, DEFAULT_HANDOFF_GOAL);
  assert.deepEqual(packet.context, ["做点事"], "context falls back to the prompt excerpt");
  assert.deepEqual(packet.constraints, []);
  assert.equal(packet.deliverable, DEFAULT_HANDOFF_DELIVERABLE);
  assert.deepEqual(packet.acceptanceCriteria, []);
  assert.deepEqual(packet.artifactRefs, []);
  assert.equal(packet.writeBack, "summary");
  assert.equal(packet.harness, undefined, "no harness block unless one was given");

  // garbage input is treated like an empty packet, never thrown on
  for (const junk of [undefined, 42, "text", [], () => {}, { goal: "   " }]) {
    const fallback = normalizeHandoffPacket(junk, "外部目标", "");
    assert.equal(fallback.goal, "外部目标");
    assert.deepEqual(fallback.context, [], "no prompt excerpt → no context entry");
    assert.equal(fallback.writeBack, "summary");
  }
});

test("handoff: stringified JSON arrays are parsed, plain strings become one entry", () => {
  const packet = normalizeHandoffPacket({
    goal: "  列出工作区  ",
    constraints: '["只读"," 不要联网 ",""]',
    acceptanceCriteria: "必须给出文件清单",
    artifactRefs: '{"not":"an array"}',
    context: ["  ", "背景 A"],
  });
  assert.equal(packet.goal, "列出工作区");
  assert.deepEqual(packet.context, ["背景 A"]);
  assert.deepEqual(packet.constraints, ["只读", "不要联网"]);
  assert.deepEqual(packet.acceptanceCriteria, ["必须给出文件清单"]);
  assert.deepEqual(packet.artifactRefs, ['{"not":"an array"}'], "unparseable JSON stays a single entry");
});

test("handoff: writeBack falls back to summary when it is not a legal mode", () => {
  for (const value of ["nonsense", "", "SUMMARY", null, 3]) {
    assert.equal(normalizeHandoffPacket({ writeBack: value }).writeBack, "summary", String(value));
  }
  for (const mode of HANDOFF_WRITE_BACKS) {
    assert.equal(normalizeHandoffPacket({ writeBack: mode }).writeBack, mode);
  }
});

test("handoff: harness is normalised to legal fields and clamped", () => {
  const clamped = normalizeHandoffPacket({
    harness: { enabled: true, maxIterationsPerSprint: 99, resume: "yes", bogus: 1 },
  });
  assert.deepEqual(clamped.harness, { enabled: true, maxIterationsPerSprint: 20 });

  assert.deepEqual(normalizeHandoffPacket({ harness: { maxIterationsPerSprint: 0 } }).harness, {
    maxIterationsPerSprint: 1,
  });
  assert.deepEqual(normalizeHandoffPacket({ harness: { maxIterationsPerSprint: 3 } }).harness, {
    maxIterationsPerSprint: 3,
  });
  assert.equal(normalizeHandoffPacket({ harness: "yes" }).harness, undefined, "non-objects are dropped");
  assert.equal(normalizeHandoffPacket({ harness: {} }).harness, undefined, "nothing legal left");
});

test("handoff: handoffText renders the fixed block, omits empties and hides harness", () => {
  const text = handoffText({
    goal: "列出工作区",
    context: ["背景 A", "背景 B"],
    constraints: ["只读"],
    deliverable: "文件清单",
    acceptanceCriteria: ["必须给出文件清单"],
    artifactRefs: ["README.md"],
    writeBack: "patch",
    harness: { enabled: true, maxIterationsPerSprint: 3 },
  });
  assert.equal(
    text,
    [
      "<handoff>",
      "Goal: 列出工作区",
      "Context:",
      "- 背景 A",
      "- 背景 B",
      "Constraints:",
      "- 只读",
      "Deliverable: 文件清单",
      "Acceptance criteria:",
      "- 必须给出文件清单",
      "Artifacts to inspect:",
      "- README.md",
      "Write back as: patch",
      "</handoff>",
    ].join("\n"),
  );
  assert.ok(!text.includes("harness"), "runner configuration is never prompt text");

  // nothing to say → empty string (not an empty <handoff> shell)
  assert.equal(handoffText({}), "");
  assert.equal(handoffText(null), "");
  assert.equal(
    handoffText({ goal: "只有目标" }),
    ["<handoff>", "Goal: 只有目标", "</handoff>"].join("\n"),
  );
});

test("handoff: taskPromptWithHandoff appends the block (or returns it alone)", () => {
  const withPrompt = taskPromptWithHandoff("排查测试失败", { goal: "找出原因", writeBack: "decision" });
  assert.match(withPrompt, /^排查测试失败\n\n<handoff>\n/);
  assert.match(withPrompt, /Goal: 找出原因/);
  assert.match(withPrompt, /Write back as: decision/);
  assert.match(withPrompt, /<\/handoff>$/);

  const onlyBlock = taskPromptWithHandoff("   ", { goal: "找出原因" });
  assert.match(onlyBlock, /^<handoff>\nGoal: 找出原因/);
  assert.ok(!onlyBlock.startsWith("\n"));

  // no handoff at all still yields the default packet (goal / context / deliverable)
  const noHandoff = taskPromptWithHandoff("看看文档", null);
  assert.match(noHandoff, /^看看文档\n\n<handoff>/);
  assert.match(noHandoff, new RegExp(`Goal: ${DEFAULT_HANDOFF_GOAL}`));
  assert.match(noHandoff, /Context:\n- 看看文档/);
  assert.match(noHandoff, new RegExp(`Deliverable: ${DEFAULT_HANDOFF_DELIVERABLE.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}`));
  assert.match(noHandoff, /Write back as: summary/);

  // an already-normalised packet is stable through a second pass
  const packet = normalizeHandoffPacket({ goal: "复核", constraints: ["不可改动代码"] }, "", "原任务");
  assert.equal(taskPromptWithHandoff("原任务", packet), taskPromptWithHandoff("原任务", packet));
});

/* --------------------------------------------------------------- store.js */

test("store: constructor needs a dbPath or an open handle, and borrows handles it is given", () => {
  assert.throws(() => new MissionStore(), /dbPath/);

  const dbPath = testPath("data", "mission-borrow.db");
  const owned = new MissionStore({ dbPath });
  const borrowed = new MissionStore({ db: owned.db });
  const mission = borrowed.getOrCreateAgentMission({
    threadId: "s-borrow",
    rootMessageId: "turn:1",
    title: "借连接",
    objective: "验证 close 不会关掉别人的连接",
  });
  borrowed.close();
  // The handle is still usable because the borrower does not own it.
  assert.equal(owned.getAgentMission(mission.id).id, mission.id);
  owned.close();
});

test("store: schema is idempotent and data survives a reopen", () => {
  const dbPath = testPath("data", "mission-reopen.db");
  const first = new MissionStore({ dbPath });
  const mission = first.getOrCreateAgentMission({
    threadId: "s-reopen",
    rootMessageId: "turn:1",
    title: "重开",
    objective: "建表幂等",
  });
  first.createAgentRun({
    missionId: mission.id,
    taskId: "task-reopen",
    agentId: "explore",
    agentName: "explore",
    executionMode: "explore",
    inputSummary: "看一眼",
  });
  first.close();
  first.close(); // idempotent

  const second = new MissionStore({ dbPath });
  onCleanup(() => second.close());
  assert.equal(second.getAgentMission(mission.id).title, "重开");
  assert.equal(second.getAgentRunByTaskId("task-reopen").inputSummary, "看一眼");
  const tables = second.db
    .prepare("SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name")
    .all()
    .map((row) => row.name)
    .filter((name) => !name.startsWith("sqlite_"));
  assert.deepEqual(tables, [
    "agent_handoffs",
    "agent_missions",
    "agent_runs",
    "mission_sprints",
    "sprint_contracts",
    "sprint_evaluations",
  ]);
});

test("store: getOrCreateAgentMission is idempotent per (threadId, rootMessageId) and never overwrites", () => {
  const store = openStore("mission-idempotent");
  const first = store.getOrCreateAgentMission({
    threadId: "s-1",
    rootMessageId: "turn:1",
    title: "第一版标题",
    objective: "第一版目标",
  });
  assert.equal(first.status, MISSION_STATUS.RUNNING);
  assert.equal(first.sharedSummary, null);
  assert.equal(first.maxIterations, null);

  const second = store.getOrCreateAgentMission({
    threadId: "s-1",
    rootMessageId: "turn:1",
    title: "不该生效的标题",
    objective: "不该生效的目标",
  });
  assert.equal(second.id, first.id);
  assert.equal(second.title, "第一版标题");
  assert.equal(second.objective, "第一版目标");

  // a different root message (next turn) is a different mission
  const nextTurn = store.getOrCreateAgentMission({
    threadId: "s-1",
    rootMessageId: "turn:2",
    title: "下一回合",
    objective: "新目标",
  });
  assert.notEqual(nextTurn.id, first.id);

  const byThreadRoot = store.getMissionByThreadRoot("s-1", "turn:2");
  assert.equal(byThreadRoot.id, nextTurn.id);
  assert.equal(store.getMissionByThreadRoot("s-1", "turn:9"), null);
  assert.equal(store.getAgentMission("mission_nope"), null);
});

test("store: updateAgentMission patches only the listed fields and refreshes updatedAt", async () => {
  const store = openStore("mission-patch");
  const mission = store.getOrCreateAgentMission({
    threadId: "s-patch",
    rootMessageId: "turn:1",
    title: "原标题",
    objective: "原目标",
  });
  await tick();

  const patched = store.updateAgentMission(mission.id, {
    status: MISSION_STATUS.BLOCKED,
    sharedSummary: "  进度摘要  ",
    harnessMode: "sprint-harness",
    specArtifactPath: "spec.md",
    maxIterations: 4,
    currentPhase: "planning",
    currentSprintId: "sprint_1",
    // unknown / read-only fields are ignored
    id: "hacked",
    threadId: "hacked",
    rootMessageId: "hacked",
    createdAt: "1999-01-01T00:00:00.000Z",
    bogus: true,
  });
  assert.equal(patched.id, mission.id);
  assert.equal(patched.threadId, "s-patch");
  assert.equal(patched.rootMessageId, "turn:1");
  assert.equal(patched.createdAt, mission.createdAt);
  assert.equal(patched.title, "原标题", "title was not part of the patch");
  assert.equal(patched.status, MISSION_STATUS.BLOCKED);
  assert.equal(patched.sharedSummary, "进度摘要");
  assert.equal(patched.harnessMode, "sprint-harness");
  assert.equal(patched.specArtifactPath, "spec.md");
  assert.equal(patched.maxIterations, 4);
  assert.equal(patched.currentPhase, "planning");
  assert.equal(patched.currentSprintId, "sprint_1");
  assert.notEqual(patched.updatedAt, mission.updatedAt);
  assert.equal("bogus" in patched, false);

  // clearing an optional column back to null
  assert.equal(store.updateAgentMission(mission.id, { maxIterations: null }).maxIterations, null);
  assert.equal(store.updateAgentMission("mission_nope", { status: "failed" }), null);
});

test("store: listMissions narrows by thread and orders by updatedAt DESC", async () => {
  const store = openStore("mission-list");
  const a = store.getOrCreateAgentMission({ threadId: "s-a", rootMessageId: "turn:1", title: "A", objective: "A" });
  await tick();
  const b = store.getOrCreateAgentMission({ threadId: "s-b", rootMessageId: "turn:1", title: "B", objective: "B" });
  await tick();
  const c = store.getOrCreateAgentMission({ threadId: "s-a", rootMessageId: "turn:2", title: "C", objective: "C" });
  await tick();
  store.updateAgentMission(a.id, { status: MISSION_STATUS.COMPLETED });

  assert.deepEqual(store.listMissions().map((m) => m.id), [a.id, c.id, b.id]);
  assert.deepEqual(store.listMissions({ threadId: "s-a" }).map((m) => m.id), [a.id, c.id]);
});

test("store: run CRUD, taskId lookup, patch and ordering", async () => {
  const store = openStore("runs");
  const mission = store.getOrCreateAgentMission({
    threadId: "s-runs",
    rootMessageId: "turn:1",
    title: "跑批",
    objective: "runs",
  });

  const first = store.createAgentRun({
    missionId: mission.id,
    taskId: "task-1",
    agentId: "explore",
    agentName: "explore",
    executionMode: "explore",
    inputSummary: "看目录",
  });
  assert.equal(first.status, RUN_STATUS.QUEUED);
  assert.equal(first.parentRunId, null);
  assert.equal(first.outputSummary, null);
  assert.equal(first.model, null);

  await tick();
  const second = store.createAgentRun({
    missionId: mission.id,
    taskId: "task-2",
    agentId: "developer",
    agentName: "developer",
    parentRunId: first.id,
    spawnedByHandoffId: "handoff_x",
    executionMode: "parallel",
    model: "deepseek-flash",
    status: RUN_STATUS.RUNNING,
    inputSummary: "写代码",
    harnessRole: "generator",
    sprintId: "sprint_1",
    attemptNumber: 2,
  });
  assert.equal(second.parentRunId, first.id);
  assert.equal(second.harnessRole, "generator");
  assert.equal(second.attemptNumber, 2);
  assert.equal(second.model, "deepseek-flash");

  assert.equal(store.getAgentRunByTaskId("task-1").id, first.id);
  assert.equal(store.getAgentRunByTaskId("task-nope"), null);
  assert.equal(store.getAgentRun("run_nope"), null);
  assert.deepEqual(store.listAgentRuns(mission.id).map((r) => r.taskId), ["task-1", "task-2"]);

  const patched = store.updateAgentRun(first.id, {
    status: RUN_STATUS.COMPLETED,
    outputSummary: "  目录已列出  ",
    harnessRole: "evaluator",
    attemptNumber: "3",
    spawnedByHandoffId: null,
    bogus: "ignored",
    taskId: "hijacked",
    missionId: "hijacked",
  });
  assert.equal(patched.status, RUN_STATUS.COMPLETED);
  assert.equal(patched.outputSummary, "目录已列出");
  assert.equal(patched.harnessRole, "evaluator");
  assert.equal(patched.attemptNumber, 3);
  assert.equal(patched.taskId, "task-1", "identity columns are not patchable");
  assert.equal(patched.missionId, mission.id);
  assert.equal(store.updateAgentRun("run_nope", { status: "failed" }), null);

  // taskId is UNIQUE: a duplicate insert is a programming error, not silent data loss
  assert.throws(() => store.createAgentRun({
    missionId: mission.id,
    taskId: "task-1",
    agentId: "explore",
    agentName: "explore",
    executionMode: "explore",
    inputSummary: "重复",
  }));
});

test("store: handoff CRUD, packet round-trip and ordering", async () => {
  const store = openStore("handoffs");
  const mission = store.getOrCreateAgentMission({
    threadId: "s-handoffs",
    rootMessageId: "turn:1",
    title: "交接",
    objective: "handoffs",
  });
  const packet = normalizeHandoffPacket({ goal: "目标", constraints: ["只读"] }, "", "任务");

  const created = store.createAgentHandoff({
    missionId: mission.id,
    toAgentId: "explore",
    toAgentName: "explore",
    packet,
  });
  assert.equal(created.status, "created");
  assert.equal(created.toRunId, null);
  assert.deepEqual(created.packet, packet, "the packet survives a JSON round-trip");

  await tick();
  const second = store.createAgentHandoff({
    missionId: mission.id,
    fromRunId: "run_parent",
    toAgentId: "developer",
    toAgentName: "developer",
    toRunId: "run_child",
    status: "accepted",
    packet,
  });

  assert.deepEqual(store.listAgentHandoffs(mission.id).map((h) => h.id), [created.id, second.id]);
  assert.equal(store.getAgentHandoff("handoff_nope"), null);

  const patched = store.updateAgentHandoff(created.id, {
    status: "completed",
    resultSummary: "  全绿  ",
    toRunId: "run_1",
    packet: { ...packet, writeBack: "patch" },
    missionId: "hijacked",
    bogus: 1,
  });
  assert.equal(patched.status, "completed");
  assert.equal(patched.resultSummary, "全绿");
  assert.equal(patched.toRunId, "run_1");
  assert.equal(patched.packet.writeBack, "patch");
  assert.equal(patched.missionId, mission.id);
  assert.equal(store.updateAgentHandoff("handoff_nope", { status: "failed" }), null);
});

test("store: sprint / contract / evaluation CRUD, ordering and active contract selection", async () => {
  const store = openStore("harness-data");
  const mission = store.getOrCreateAgentMission({
    threadId: "s-sprints",
    rootMessageId: "turn:1",
    title: "Sprint",
    objective: "harness data",
  });

  const sprint2 = store.createMissionSprint({
    missionId: mission.id,
    sprintNumber: 2,
    title: "第二个",
    description: "描述 2",
  });
  const sprint1 = store.createMissionSprint({
    missionId: mission.id,
    sprintNumber: 1,
    title: "第一个",
    description: "描述 1",
    agentId: "developer",
  });
  assert.equal(sprint1.status, "pending");
  assert.equal(store.getMissionSprint(sprint1.id).sprintNumber, 1);
  assert.equal(store.getMissionSprint("sprint_nope"), null);

  // ordered by sprint_number, not insertion order
  assert.deepEqual(store.getSprintsByMissionId(mission.id).map((s) => s.sprintNumber), [1, 2]);

  const patched = store.updateMissionSprint(sprint1.id, {
    status: "passed",
    title: "改过的标题",
    description: "改过的描述",
    agentId: "evaluator",
    missionId: "hijacked",
    bogus: 1,
  });
  assert.equal(patched.status, "passed");
  assert.equal(patched.title, "改过的标题");
  assert.equal(patched.description, "改过的描述");
  assert.equal(patched.agentId, "evaluator");
  assert.equal(patched.missionId, mission.id);
  assert.equal(store.updateMissionSprint("sprint_nope", { status: "failed" }), null);

  const criteria = [{ id: "c1", description: "功能可用", threshold: 70, weight: 2, source: "user" }];
  const v1 = store.createSprintContract({ sprintId: sprint1.id, version: 1, criteria });
  await tick();
  const v2 = store.createSprintContract({ sprintId: sprint1.id, version: 2, criteria, negotiationLog: { note: "收紧" } });
  await tick();
  const draftV3 = store.createSprintContract({ sprintId: sprint1.id, version: 3, criteria, status: "draft" });
  await tick();
  const superseded = store.createSprintContract({ sprintId: sprint1.id, version: 4, criteria, status: "superseded" });

  assert.equal(v1.status, "agreed", "contracts default to agreed");
  assert.deepEqual(v1.criteria, criteria);
  assert.equal(v1.negotiationLog, null);
  assert.deepEqual(v2.negotiationLog, { note: "收紧" });
  assert.equal(draftV3.version, 3);
  assert.equal(superseded.status, "superseded");

  // highest version among the *agreed* ones
  assert.equal(store.getActiveContractForSprint(sprint1.id).id, v2.id);
  assert.equal(store.getActiveContractForSprint(sprint2.id), null);
  assert.deepEqual(
    store.listContractsBySprintId(sprint1.id).map((c) => c.version),
    [1, 2, 3, 4],
  );

  const grades = [{ criterionId: "c1", passed: false, score: 55, feedback: "功能缺失" }];
  const attempt1 = store.createSprintEvaluation({
    sprintId: sprint1.id,
    contractId: v2.id,
    attemptNumber: 1,
    grades,
  });
  await tick();
  const attempt2 = store.createSprintEvaluation({
    sprintId: sprint1.id,
    contractId: v2.id,
    attemptNumber: 2,
    generatorRunId: "run_g",
    evaluatorRunId: "run_e",
    grades: [{ criterionId: "c1", passed: true, score: 88, feedback: "可以" }],
    overallPassed: true,
    feedbackSummary: "全部通过",
  });
  assert.equal(attempt1.overallPassed, false, "overallPassed defaults to false");
  assert.equal(attempt1.feedbackSummary, null);
  assert.deepEqual(attempt1.grades, grades);
  assert.equal(attempt2.overallPassed, true);
  assert.equal(attempt2.generatorRunId, "run_g");
  assert.equal(attempt2.evaluatorRunId, "run_e");
  assert.equal(attempt2.feedbackSummary, "全部通过");
  assert.deepEqual(
    store.getEvaluationsBySprintId(sprint1.id).map((e) => e.attemptNumber),
    [1, 2],
  );
  assert.deepEqual(store.getEvaluationsBySprintId(sprint2.id), []);

  // the aggregate view spans every sprint of the mission
  store.createMissionSprint({
    missionId: mission.id,
    sprintNumber: 3,
    title: "第三个",
    description: "描述 3",
  });
  const sprint3 = store.getSprintsByMissionId(mission.id).at(-1);
  store.createSprintContract({ sprintId: sprint3.id, version: 1, criteria });
  store.createSprintEvaluation({ sprintId: sprint3.id, contractId: "contract_x", grades });

  const data = store.getHarnessDataByMissionId(mission.id);
  assert.equal(data.sprints.length, 3);
  assert.equal(data.contracts.length, 5);
  assert.equal(data.evaluations.length, 3);
  assert.deepEqual(store.getHarnessDataByMissionId("mission_nope"), {
    sprints: [],
    contracts: [],
    evaluations: [],
  });
});

test("store: getMissionWithTimeline counts runs into four summary buckets", () => {
  const store = openStore("timeline");
  const mission = store.getOrCreateAgentMission({
    threadId: "s-timeline",
    rootMessageId: "turn:1",
    title: "时间线",
    objective: "summary",
  });
  const statuses = ["queued", "running", "completed", "failed", "cancelled", "completed"];
  statuses.forEach((status, index) => {
    store.createAgentRun({
      missionId: mission.id,
      taskId: `task-${index}`,
      agentId: "explore",
      agentName: "explore",
      executionMode: "explore",
      status,
      inputSummary: `任务 ${index}`,
    });
  });
  store.createAgentHandoff({ missionId: mission.id, toAgentId: "explore", toAgentName: "explore", packet: {} });
  const sprint = store.createMissionSprint({
    missionId: mission.id,
    sprintNumber: 1,
    title: "S1",
    description: "d",
  });
  store.createSprintContract({ sprintId: sprint.id, version: 1, criteria: [] });
  store.createSprintEvaluation({ sprintId: sprint.id, contractId: "c", grades: [] });

  const timeline = store.getMissionWithTimeline(mission.id);
  assert.equal(timeline.mission.id, mission.id);
  assert.equal(timeline.runs.length, statuses.length);
  assert.equal(timeline.handoffs.length, 1);
  assert.equal(timeline.sprints.length, 1);
  assert.equal(timeline.contracts.length, 1);
  assert.equal(timeline.evaluations.length, 1);
  assert.deepEqual(timeline.summary, {
    totalRuns: 6,
    completedRuns: 2,
    failedRuns: 2, // failed + cancelled
    activeRuns: 2, // queued + running
  });
  assert.equal(getMissionTimeline(store, mission.id).summary.totalRuns, 6);

  const empty = store.getOrCreateAgentMission({
    threadId: "s-timeline",
    rootMessageId: "turn:2",
    title: "空任务",
    objective: "没有 run",
  });
  assert.deepEqual(store.getMissionWithTimeline(empty.id).summary, {
    totalRuns: 0,
    completedRuns: 0,
    failedRuns: 0,
    activeRuns: 0,
  });
  assert.equal(store.getMissionWithTimeline("mission_nope"), null);
});

/* ---------------------------------------------------------------- crew.js */

test("crew: registerTask writes mission + run + handoff, all sharing one mission per turn", () => {
  const store = openStore("crew-register");
  const first = registerTask(store, {
    taskId: "task-a",
    threadId: "s-crew",
    rootMessageId: "turn:7",
    description: "子代理 explore：列出当前工作区",
    prompt: "列出当前工作区",
    agentId: "explore",
    agentName: "explore",
    executionMode: "explore",
  });
  assert.ok(first.missionId && first.runId && first.handoffId);
  assert.equal(first.parentRunId, null);

  const second = registerTask(store, {
    taskId: "task-b",
    threadId: "s-crew",
    rootMessageId: "turn:7",
    description: "子代理 developer：改一行",
    prompt: "改一行",
    agentId: "developer",
    agentName: "developer",
    executionMode: "parallel",
    model: "deepseek-flash",
  });
  assert.equal(second.missionId, first.missionId, "same thread + turn → one mission");

  const mission = store.getAgentMission(first.missionId);
  assert.equal(mission.title, "子代理 explore：列出当前工作区");
  assert.match(mission.objective, /列出当前工作区/);
  assert.equal(mission.status, MISSION_STATUS.RUNNING);

  const run = store.getAgentRun(first.runId);
  assert.equal(run.taskId, "task-a");
  assert.equal(run.agentId, "explore");
  assert.equal(run.agentName, "explore");
  assert.equal(run.executionMode, "explore");
  assert.equal(run.status, RUN_STATUS.QUEUED);
  assert.equal(run.spawnedByHandoffId, first.handoffId);
  assert.equal(run.inputSummary, "列出当前工作区");
  assert.equal(run.outputSummary, null);
  assert.equal(store.getAgentRun(second.runId).model, "deepseek-flash");

  const handoff = store.getAgentHandoff(first.handoffId);
  assert.equal(handoff.status, "accepted");
  assert.equal(handoff.toRunId, first.runId);
  assert.equal(handoff.toAgentId, "explore");
  assert.equal(handoff.fromRunId, null);
  // no handoff given → the default packet is still complete
  assert.equal(handoff.packet.goal, "子代理 explore：列出当前工作区");
  assert.deepEqual(handoff.packet.context, ["列出当前工作区"]);
  assert.equal(handoff.packet.deliverable, DEFAULT_HANDOFF_DELIVERABLE);
  assert.equal(handoff.packet.writeBack, "summary");

  assert.equal(store.listAgentRuns(first.missionId).length, 2);
  assert.equal(store.listAgentHandoffs(first.missionId).length, 2);
});

test("crew: registerTask without thread/rootMessage is a no-op returning empty ids", () => {
  const store = openStore("crew-noop");
  for (const input of [
    { taskId: "t", description: "d", prompt: "p" },
    { taskId: "t", threadId: "  ", rootMessageId: "turn:1", description: "d", prompt: "p" },
    { taskId: "t", threadId: "s", rootMessageId: "", description: "d", prompt: "p" },
  ]) {
    assert.deepEqual(registerTask(store, input), {
      missionId: "",
      runId: "",
      handoffId: "",
      parentRunId: null,
    });
  }
  assert.equal(store.listMissions().length, 0);
  assert.equal(store.getAgentRunByTaskId("t"), null);
});

test("crew: registerTask keeps one run per taskId and rewrites its handoff packet", () => {
  const store = openStore("crew-upsert");
  const base = {
    taskId: "task-dup",
    threadId: "s-upsert",
    rootMessageId: "turn:1",
    description: "原描述",
    prompt: "原任务",
    agentId: "explore",
    agentName: "explore",
    executionMode: "explore",
  };
  const first = registerTask(store, base);
  syncTaskResult(store, { taskId: "task-dup", success: true, result: "第一次跑完了" });
  assert.equal(store.getAgentRun(first.runId).status, RUN_STATUS.COMPLETED);

  const again = registerTask(store, {
    ...base,
    description: "新描述",
    prompt: "新任务",
    agentId: "developer",
    agentName: "developer",
    executionMode: "parallel",
    handoff: { goal: "新的目标", constraints: ["不要改公共 API"] },
  });
  assert.equal(again.missionId, first.missionId);
  assert.equal(again.runId, first.runId, "same taskId → same run row");
  assert.equal(again.handoffId, first.handoffId);
  assert.equal(store.listAgentRuns(first.missionId).length, 1, "no duplicate run");
  assert.equal(store.listAgentHandoffs(first.missionId).length, 1, "no duplicate handoff");

  const run = store.getAgentRun(first.runId);
  assert.equal(run.agentId, "developer");
  assert.equal(run.executionMode, "parallel");
  assert.equal(run.status, RUN_STATUS.QUEUED, "re-registering re-queues the run");
  assert.equal(run.inputSummary, "新任务");
  assert.equal(run.outputSummary, null);

  const handoff = store.getAgentHandoff(first.handoffId);
  assert.equal(handoff.status, "accepted");
  assert.equal(handoff.resultSummary, null);
  assert.equal(handoff.packet.goal, "新的目标");
  assert.deepEqual(handoff.packet.constraints, ["不要改公共 API"]);
  assert.equal(store.getAgentMission(first.missionId).title, "原描述", "mission title is not overwritten");

  // plus: a fresh run with an explicit handoff records it verbatim (normalised)
  const explicit = registerTask(store, {
    ...base,
    taskId: "task-explicit",
    handoff: {
      goal: "只读审计",
      context: ["父对话背景"],
      constraints: ["禁止写入"],
      acceptanceCriteria: ["给出问题清单"],
      artifactRefs: ["src/app.js"],
      writeBack: "artifact",
    },
  });
  const packet = store.getAgentHandoff(explicit.handoffId).packet;
  assert.equal(packet.goal, "只读审计");
  assert.deepEqual(packet.context, ["父对话背景"]);
  assert.deepEqual(packet.constraints, ["禁止写入"]);
  assert.deepEqual(packet.acceptanceCriteria, ["给出问题清单"]);
  assert.deepEqual(packet.artifactRefs, ["src/app.js"]);
  assert.equal(packet.writeBack, "artifact");
});

test("crew: parentTaskId links a child run to its parent run", () => {
  const store = openStore("crew-parent");
  const parent = registerTask(store, {
    taskId: "task-parent",
    threadId: "s-parent",
    rootMessageId: "turn:1",
    description: "父任务",
    prompt: "父任务",
    agentId: "developer",
    agentName: "developer",
    executionMode: "single",
  });
  const child = registerTask(store, {
    taskId: "task-child",
    threadId: "s-parent",
    rootMessageId: "turn:1",
    description: "子任务",
    prompt: "子任务",
    agentId: "explore",
    agentName: "explore",
    executionMode: "single",
    parentTaskId: "task-parent",
  });
  assert.equal(child.parentRunId, parent.runId);
  assert.equal(store.getAgentRun(child.runId).parentRunId, parent.runId);
  assert.equal(store.getAgentHandoff(child.handoffId).fromRunId, parent.runId);

  // an unknown parent task degrades to "no parent", never a throw
  const orphan = registerTask(store, {
    taskId: "task-orphan",
    threadId: "s-parent",
    rootMessageId: "turn:1",
    description: "孤儿任务",
    prompt: "孤儿任务",
    agentId: "explore",
    agentName: "explore",
    executionMode: "single",
    parentTaskId: "task-missing",
  });
  assert.equal(orphan.parentRunId, null);
});

test("crew: syncTaskStatus maps task states onto run + handoff statuses", () => {
  const store = openStore("crew-status");
  const cases = [
    ["running", RUN_STATUS.RUNNING, "accepted"],
    ["completed", RUN_STATUS.COMPLETED, "completed"],
    ["failed", RUN_STATUS.FAILED, "failed"],
    ["cancelled", RUN_STATUS.CANCELLED, "failed"],
    ["weird-unknown-state", RUN_STATUS.QUEUED, "accepted"],
  ];
  cases.forEach(([taskStatus, runStatus, handoffStatus], index) => {
    const taskId = `task-status-${index}`;
    const crew = registerTask(store, {
      taskId,
      threadId: "s-status",
      rootMessageId: "turn:1",
      description: `任务 ${index}`,
      prompt: `任务 ${index}`,
      agentId: "explore",
      agentName: "explore",
      executionMode: "parallel",
    });
    syncTaskStatus(store, taskId, taskStatus);
    assert.equal(store.getAgentRun(crew.runId).status, runStatus, taskStatus);
    assert.equal(store.getAgentHandoff(crew.handoffId).status, handoffStatus, taskStatus);
  });

  // an unknown task id is a no-op, not a throw
  assert.deepEqual(syncTaskStatus(store, "task-missing", "completed"), { run: null, handoff: null });
});

test("crew: syncTaskResult records the summary on both run and handoff", () => {
  const store = openStore("crew-result");
  const ok = registerTask(store, {
    taskId: "task-ok",
    threadId: "s-result",
    rootMessageId: "turn:1",
    description: "成功的任务",
    prompt: "成功的任务",
    agentId: "explore",
    agentName: "explore",
    executionMode: "parallel",
  });
  syncTaskResult(store, { taskId: "task-ok", success: true, result: "## 结论\n\n目录已列出。" });
  const okRun = store.getAgentRun(ok.runId);
  assert.equal(okRun.status, RUN_STATUS.COMPLETED);
  assert.equal(okRun.outputSummary, "## 结论\n\n目录已列出。");
  const okHandoff = store.getAgentHandoff(ok.handoffId);
  assert.equal(okHandoff.status, "completed");
  assert.equal(okHandoff.resultSummary, "## 结论\n\n目录已列出。");

  const bad = registerTask(store, {
    taskId: "task-bad",
    threadId: "s-result",
    rootMessageId: "turn:1",
    description: "失败的任务",
    prompt: "失败的任务",
    agentId: "explore",
    agentName: "explore",
    executionMode: "parallel",
  });
  syncTaskResult(store, { taskId: "task-bad", success: false, result: "", error: "模型返回了空响 应" });
  const badRun = store.getAgentRun(bad.runId);
  assert.equal(badRun.status, RUN_STATUS.FAILED);
  assert.equal(badRun.outputSummary, "模型返回了空响 应", "the error doubles as the summary");
  const badHandoff = store.getAgentHandoff(bad.handoffId);
  assert.equal(badHandoff.status, "failed");
  assert.equal(badHandoff.resultSummary, "模型返回了空响 应");

  // empty result + empty error → summary is null (not an empty string)
  syncTaskResult(store, { taskId: "task-bad", success: false, result: "", error: "" });
  assert.equal(store.getAgentRun(bad.runId).outputSummary, null);
  assert.deepEqual(syncTaskResult(store, { taskId: "task-missing", success: true, result: "x" }), {
    run: null,
    handoff: null,
  });
});

test("crew: refreshMissionStatus covers the four states and leaves empty missions alone", () => {
  const store = openStore("crew-refresh");
  const mission = store.getOrCreateAgentMission({
    threadId: "s-refresh",
    rootMessageId: "turn:1",
    title: "四态",
    objective: "refreshMissionStatus",
  });
  assert.equal(refreshMissionStatus(store, mission.id).status, MISSION_STATUS.RUNNING, "no runs → unchanged");
  assert.equal(refreshMissionStatus(store, "mission_nope"), null);

  const addRun = (taskId, status) => store.createAgentRun({
    missionId: mission.id,
    taskId,
    agentId: "explore",
    agentName: "explore",
    executionMode: "parallel",
    status,
    inputSummary: taskId,
  });

  // queued/running → running
  const queued = addRun("r-1", RUN_STATUS.QUEUED);
  assert.equal(refreshMissionStatus(store, mission.id).status, MISSION_STATUS.RUNNING);
  store.updateAgentRun(queued.id, { status: RUN_STATUS.RUNNING });
  assert.equal(refreshMissionStatus(store, mission.id).status, MISSION_STATUS.RUNNING);

  // a failure alongside an active run still reads as running
  const failed = addRun("r-2", RUN_STATUS.FAILED);
  assert.equal(refreshMissionStatus(store, mission.id).status, MISSION_STATUS.RUNNING);

  // all settled, one failed → failed
  store.updateAgentRun(queued.id, { status: RUN_STATUS.COMPLETED });
  assert.equal(refreshMissionStatus(store, mission.id).status, MISSION_STATUS.FAILED);

  // a cancelled run counts as a failure too
  store.updateAgentRun(failed.id, { status: RUN_STATUS.CANCELLED });
  assert.equal(refreshMissionStatus(store, mission.id).status, MISSION_STATUS.FAILED);

  // everything completed → completed
  store.updateAgentRun(failed.id, { status: RUN_STATUS.COMPLETED });
  assert.equal(refreshMissionStatus(store, mission.id).status, MISSION_STATUS.COMPLETED);

  // the roll-up happens through the sync helpers as well
  const crew = registerTask(store, {
    taskId: "r-3",
    threadId: "s-refresh",
    rootMessageId: "turn:1",
    description: "第三个",
    prompt: "第三个",
    agentId: "explore",
    agentName: "explore",
    executionMode: "parallel",
  });
  assert.equal(store.getAgentMission(mission.id).status, MISSION_STATUS.RUNNING, "a fresh queued run revives it");
  syncTaskResult(store, { taskId: "r-3", success: true, result: "完成" });
  assert.equal(store.getAgentMission(mission.id).status, MISSION_STATUS.COMPLETED);
  assert.equal(store.listAgentRuns(crew.missionId).length, 3);
});
