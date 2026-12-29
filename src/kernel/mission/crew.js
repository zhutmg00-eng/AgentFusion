/**
 * Kernel P4 — the crew ledger service: one function per delegation event.
 *
 * Contract: docs/KERNEL_P4_P5_CONTRACT.md §4.3. These helpers are the only
 * writers the task runtime needs:
 *
 *   registerTask()        a delegated task → mission + run + handoff rows
 *   syncTaskStatus()      a task lifecycle change → run/handoff status
 *   syncTaskResult()      a finished task → output/result summary
 *   refreshMissionStatus() the four-state roll-up (running / failed / completed)
 *   getMissionTimeline()   delegate to `MissionStore.getMissionWithTimeline()`
 *
 * Everything is best-effort by contract: an unknown `taskId` is a no-op, never
 * a throw, so a ledger hiccup can never break a delegation.
 *
 * @typedef {import("./store.js").MissionStore} MissionStore
 */
import { HANDOFF_STATUS, MISSION_STATUS, RUN_STATUS } from "../contracts.js";
import { normalizeHandoffPacket, summarizeMarkdown, summarizeText } from "./handoff.js";

/** Task status → run status (anything unknown is a queued run). */
const TASK_TO_RUN_STATUS = Object.freeze({
  running: RUN_STATUS.RUNNING,
  completed: RUN_STATUS.COMPLETED,
  failed: RUN_STATUS.FAILED,
  cancelled: RUN_STATUS.CANCELLED,
});

/** Task status → handoff status (keys absent here leave the handoff alone). */
const TASK_TO_HANDOFF_STATUS = Object.freeze({
  running: HANDOFF_STATUS.ACCEPTED,
  completed: HANDOFF_STATUS.COMPLETED,
  failed: HANDOFF_STATUS.FAILED,
  cancelled: HANDOFF_STATUS.FAILED,
});

/** Run statuses that still mean "work in flight". */
const ACTIVE_RUN_STATUSES = Object.freeze([RUN_STATUS.QUEUED, RUN_STATUS.RUNNING]);

/** Run statuses that mean "this run will not deliver". */
const FAILED_RUN_STATUSES = Object.freeze([RUN_STATUS.FAILED, RUN_STATUS.CANCELLED]);

/** Trimmed text or `""`. */
function textOf(value) {
  if (value === undefined || value === null) return "";
  return String(value).trim();
}

/**
 * Open (or reopen) the ledger entries for one delegated task.
 *
 * `threadId`/`rootMessageId` identify the mission: every job delegated in the
 * same turn shares one mission, so a parallel batch produces N runs and N
 * handoffs under a single mission. Calling this twice for the same `taskId`
 * refreshes the existing run/handoff instead of inserting duplicates.
 *
 * @param {MissionStore} store
 * @param {Object} input
 * @param {string} input.taskId
 * @param {string} input.threadId
 * @param {string} input.rootMessageId
 * @param {string} input.description
 * @param {string} input.prompt
 * @param {string} input.agentId
 * @param {string} input.agentName
 * @param {string} input.executionMode
 * @param {string|null} [input.model]
 * @param {string|null} [input.parentTaskId]
 * @param {import("../contracts.js").HandoffPacket|Record<string, any>|null} [input.handoff]
 * @returns {{ missionId: string, runId: string, handoffId: string, parentRunId: string|null }}
 */
export function registerTask(store, {
  taskId,
  threadId,
  rootMessageId,
  description,
  prompt,
  agentId,
  agentName,
  executionMode,
  model = null,
  parentTaskId = null,
  handoff = null,
} = {}) {
  // Without a thread + root message there is no mission to attach to (same
  // semantics as Alma's crew service: record nothing, return empty ids).
  if (!textOf(threadId) || !textOf(rootMessageId)) {
    return { missionId: "", runId: "", handoffId: "", parentRunId: null };
  }

  const mission = store.getOrCreateAgentMission({
    threadId,
    rootMessageId,
    title: summarizeText(description, 72) || textOf(agentName),
    objective: summarizeMarkdown(prompt, 480),
  });
  const missionId = mission.id;

  const parentRunId = parentTaskId
    ? store.getAgentRunByTaskId(parentTaskId)?.id || null
    : null;

  const packet = normalizeHandoffPacket(handoff, description, prompt);
  const inputSummary = summarizeMarkdown(prompt, 240);
  const existing = store.getAgentRunByTaskId(taskId);

  if (existing) {
    // The handoff lives in the run's own mission, which is the current one
    // unless the task was re-registered under a different turn.
    const handoffId = existing.spawnedByHandoffId
      || store.listAgentHandoffs(existing.missionId).find((item) => item.toRunId === existing.id)?.id
      || "";
    if (handoffId) {
      store.updateAgentHandoff(handoffId, {
        packet,
        status: HANDOFF_STATUS.ACCEPTED,
        resultSummary: null,
      });
    }
    const run = store.updateAgentRun(existing.id, {
      agentId: textOf(agentId),
      agentName: textOf(agentName),
      parentRunId,
      executionMode: textOf(executionMode),
      model,
      status: RUN_STATUS.QUEUED,
      inputSummary,
      outputSummary: null,
    }) || existing;
    refreshMissionStatus(store, missionId);
    return { missionId, runId: run.id, handoffId, parentRunId };
  }

  const createdHandoff = store.createAgentHandoff({
    missionId,
    fromRunId: parentRunId,
    toAgentId: textOf(agentId),
    toAgentName: textOf(agentName),
    status: HANDOFF_STATUS.CREATED,
    packet,
  });
  const run = store.createAgentRun({
    missionId,
    taskId: textOf(taskId),
    agentId: textOf(agentId),
    agentName: textOf(agentName),
    parentRunId,
    spawnedByHandoffId: createdHandoff.id,
    executionMode: textOf(executionMode),
    model,
    status: RUN_STATUS.QUEUED,
    inputSummary,
  });
  store.updateAgentHandoff(createdHandoff.id, {
    toRunId: run.id,
    status: HANDOFF_STATUS.ACCEPTED,
  });
  refreshMissionStatus(store, missionId);
  return { missionId, runId: run.id, handoffId: createdHandoff.id, parentRunId };
}

/**
 * Mirror a task lifecycle change onto its run (and the handoff that spawned
 * it), then re-derive the mission status. Unknown `taskId` → no-op.
 *
 * @param {MissionStore} store
 * @param {string} taskId
 * @param {string} taskStatus
 * @returns {{ run: import("../contracts.js").RunRecord|null, handoff: import("../contracts.js").HandoffRecord|null }}
 */
export function syncTaskStatus(store, taskId, taskStatus) {
  const run = store.getAgentRunByTaskId(taskId);
  if (!run) return { run: null, handoff: null };

  const key = textOf(taskStatus).toLowerCase();
  const runStatus = TASK_TO_RUN_STATUS[key] || RUN_STATUS.QUEUED;
  const updatedRun = store.updateAgentRun(run.id, { status: runStatus }) || run;

  let handoff = null;
  if (updatedRun.spawnedByHandoffId) {
    const patch = {};
    const handoffStatus = TASK_TO_HANDOFF_STATUS[key];
    if (handoffStatus) patch.status = handoffStatus;
    if (Object.keys(patch).length) {
      handoff = store.updateAgentHandoff(updatedRun.spawnedByHandoffId, patch);
    }
  }
  refreshMissionStatus(store, updatedRun.missionId);
  return { run: updatedRun, handoff };
}

/**
 * Record how a finished task ended: `completed` or `failed`, plus the summary
 * the Crew timeline renders. Unknown `taskId` → no-op.
 *
 * @param {MissionStore} store
 * @param {{ taskId: string, success?: boolean, result?: unknown, error?: unknown }} input
 * @returns {{ run: import("../contracts.js").RunRecord|null, handoff: import("../contracts.js").HandoffRecord|null }}
 */
export function syncTaskResult(store, { taskId, success, result, error } = {}) {
  const run = store.getAgentRunByTaskId(taskId);
  if (!run) return { run: null, handoff: null };

  const outputSummary = summarizeMarkdown(textOf(result) || textOf(error), 240) || null;
  const status = success === true ? RUN_STATUS.COMPLETED : RUN_STATUS.FAILED;
  const updatedRun = store.updateAgentRun(run.id, { status, outputSummary }) || run;

  const handoff = updatedRun.spawnedByHandoffId
    ? store.updateAgentHandoff(updatedRun.spawnedByHandoffId, {
      status: status === RUN_STATUS.COMPLETED ? HANDOFF_STATUS.COMPLETED : HANDOFF_STATUS.FAILED,
      resultSummary: outputSummary,
    })
    : null;
  refreshMissionStatus(store, updatedRun.missionId);
  return { run: updatedRun, handoff };
}

/**
 * Re-derive a mission's status from its runs:
 *
 *   any queued/running     → running
 *   else any failed/cancelled → failed
 *   else all completed     → completed
 *   no runs                → unchanged
 *
 * @param {MissionStore} store
 * @param {string} missionId
 * @returns {import("../contracts.js").MissionRecord|null}
 */
export function refreshMissionStatus(store, missionId) {
  const mission = store.getAgentMission(missionId);
  if (!mission) return null;
  const runs = store.listAgentRuns(missionId);
  if (!runs.length) return mission;

  const active = runs.some((run) => ACTIVE_RUN_STATUSES.includes(run.status));
  const failed = runs.some((run) => FAILED_RUN_STATUSES.includes(run.status));
  let status = mission.status;
  if (active) status = MISSION_STATUS.RUNNING;
  else if (failed) status = MISSION_STATUS.FAILED;
  else if (runs.every((run) => run.status === RUN_STATUS.COMPLETED)) status = MISSION_STATUS.COMPLETED;
  return store.updateAgentMission(missionId, { status });
}

/**
 * The Crew timeline of one mission (delegates to the store).
 * @param {MissionStore} store
 * @param {string} missionId
 * @returns {ReturnType<MissionStore["getMissionWithTimeline"]>}
 */
export function getMissionTimeline(store, missionId) {
  return store.getMissionWithTimeline(missionId);
}
