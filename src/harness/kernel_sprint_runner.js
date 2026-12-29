/**
 * Kernel P5 (Wave 4b) — the bridge between {@link SprintHarness} and the task
 * runtime.
 *
 * `SprintHarness` is a pure module (contract §5.4): it knows nothing about
 * TaskManager, HarnessRunner or MissionStore internals. This module supplies
 * the two things it injects:
 *
 *   executeAgent(req)  one planner / generator / evaluator call → one durable
 *                      `kernel_tasks` row (lane = the agent profile id), run by
 *                      the shared TaskManager and booked in the crew ledger
 *                      with `harness_role` / `sprint_id` / `attempt_number`;
 *   runJob({...})      one `subagent` job with `handoff.harness.enabled` →
 *                      prepare artifacts + mission → `harness.runMission()`
 *                      → `{ success, result, error, missionId }`.
 *
 * Mission ownership: the harness runs against the mission the delegation itself
 * created (one mission per `(thread, turn)`), so a harness mission always has
 * the outer subagent run, the inner planner/generator/evaluator runs and the
 * sprint ledger under the same roof.
 *
 * `handoff.harness.resume === true` looks for the newest `sprint-harness`
 * mission of the thread that is still `running` / `failed` and re-drives it
 * instead of opening a fresh mission: the mission flips back to `running` and
 * its `failed` / `skipped` sprints are reset to `pending` (the harness itself
 * re-verifies every `passed` sprint against the evaluation ledger).
 *
 * Artifacts live under `<dataRoot>/missions/<missionId>/` (`DIRS.dataRoot` by
 * default — the same tree `SprintHarness` documents in §5.2).
 *
 * @typedef {import("../kernel/contracts.js").HandoffPacket} HandoffPacket
 * @typedef {import("../kernel/mission/store.js").MissionStore} MissionStore
 * @typedef {import("../kernel/task/manager.js").TaskManager} TaskManager
 */
import { DIRS } from "../config.js";
import { createLogger } from "../log.js";
import { HARNESS_DEFAULTS, MISSION_STATUS, SPRINT_STATUS } from "../kernel/contracts.js";
import { registerTask, syncTaskResult } from "../kernel/mission/crew.js";
import { createArtifactStore, SprintHarness } from "../kernel/mission/sprint/index.js";
import { getTaskProfile } from "../kernel/task/profiles.js";

const log = createLogger("harness.sprint");

/** `agent_missions.harness_mode` of a sprint-harness mission. */
const HARNESS_MODE = "sprint-harness";

/** Mission statuses a `resume: true` run may pick up. */
const RESUMABLE_MISSION_STATUSES = Object.freeze([MISSION_STATUS.RUNNING, MISSION_STATUS.FAILED]);

/** Sprint statuses reset to `pending` when a resumable mission is re-driven. */
const RESETTABLE_SPRINT_STATUSES = Object.freeze([SPRINT_STATUS.FAILED, SPRINT_STATUS.SKIPPED]);

/** Lane used when the requested agent profile is not a known task profile. */
const ROLE_LANE = Object.freeze({
  planner: "planner",
  generator: "developer",
  evaluator: "evaluator",
});

/** Clamp the per-sprint iteration budget into the contract's 1–20 window. */
function clampIterations(value) {
  const numeric = Number(value);
  const base = Number.isFinite(numeric) ? Math.trunc(numeric) : HARNESS_DEFAULTS.maxIterationsPerSprint;
  return Math.min(HARNESS_DEFAULTS.maxIterationsPerSprintMax, Math.max(HARNESS_DEFAULTS.minIterationsPerSprint, base));
}

/** Turn count of the kernel runner (the mission key of one delegation turn). */
function turnCountOf(runner) {
  const count = Number(runner?.turnCount);
  return Number.isFinite(count) ? Math.floor(count) : 0;
}

/** A 3-80 char `kernel_tasks.description` (TaskStore rejects anything else). */
function clampDescription(text, fallback = "Harness 步骤") {
  const value = String(text ?? "").replace(/\s+/g, " ").trim();
  const base = value || fallback;
  const trimmed = base.length > 80 ? `${base.slice(0, 79)}…` : base;
  return trimmed.length >= 3 ? trimmed : fallback;
}

/**
 * Create the SprintHarness bridge for one backend.
 *
 * @param {{
 *   runner: any,                       HarnessRunner (session id / model / turn count)
 *   taskManager: TaskManager,          Executes planner / generator / evaluator tasks
 *   missionStore?: MissionStore|null,  Crew ledger + sprint tables (required to run)
 *   dataRoot?: string,                 Artifact root; defaults to `DIRS.dataRoot`
 * }} options
 * @returns {{ runJob: (input: {
 *   job: { agent: string, task: string },
 *   packet?: HandoffPacket|null,
 *   toolCallId?: string|null,
 *   missionId?: string,
 *   outerTaskId?: string,
 *   outerRunId?: string|null,
 *   signal?: AbortSignal|null,
 *   onActivity?: ((event: Record<string, any>) => void)|null,
 * }) => Promise<{ success: boolean, result: string, error: string|null, missionId: string }> }}
 */
export function createKernelSprintRunner({ runner, taskManager, missionStore = null, dataRoot } = {}) {
  if (!runner) throw new Error("createKernelSprintRunner 需要 runner");
  if (!taskManager || typeof taskManager.createTask !== "function" || typeof taskManager.start !== "function") {
    throw new Error("createKernelSprintRunner 需要 TaskManager");
  }
  const ledger = missionStore && typeof missionStore.getSprintsByMissionId === "function" ? missionStore : null;
  const artifacts = createArtifactStore({ dataRoot: dataRoot || DIRS.dataRoot });
  const profiles = () => (Array.isArray(taskManager.profiles) ? taskManager.profiles : []);

  /**
   * Pick the lane of one harness step: the planner/generator/evaluator agent
   * profile id when it names a known task profile (agent catalog lane or one of
   * the harness lanes), otherwise the harness role's own lane.
   * @param {{ agentProfileId?: string, harnessRole?: string }} req
   * @returns {string}
   */
  function resolveLane(req) {
    const wanted = String(req?.agentProfileId ?? "").trim();
    if (wanted && getTaskProfile(wanted, profiles())) return wanted;
    const role = String(req?.harnessRole ?? "").trim().toLowerCase();
    const fallback = ROLE_LANE[role] || "";
    if (fallback && getTaskProfile(fallback, profiles())) return fallback;
    return fallback || wanted || "worker";
  }

  /**
   * Book one internal run in the crew ledger: a mission row exists already (the
   * delegation created it), so this only adds the run + handoff and tags them
   * with the harness role so the mission timeline shows who did what.
   * @param {{ taskId: string, description: string, prompt: string, lane: string,
   *   executionMode: string, parentTaskId: string|null, section: {
   *   turnKey: string, harnessRole: string|null, sprintId: string|null, attemptNumber: number|null } }} info
   */
  function bookRun(info) {
    if (!ledger) return null;
    const { taskId, description, prompt, lane, executionMode, parentTaskId, section } = info;
    try {
      const crew = registerTask(ledger, {
        taskId,
        threadId: runner.sessionId || "",
        rootMessageId: section.turnKey,
        description,
        prompt,
        agentId: lane,
        agentName: lane,
        executionMode,
        model: runner.modelId || null,
        parentTaskId,
        handoff: null,
      });
      if (crew?.runId) {
        ledger.updateAgentRun(crew.runId, {
          harnessRole: section.harnessRole || null,
          sprintId: section.sprintId || null,
          attemptNumber: section.attemptNumber ?? null,
        });
      }
      return crew;
    } catch (err) {
      log.warn("bookRun failed", err?.message || err);
      return null;
    }
  }

  /**
   * Execute one planner / generator / evaluator call as a kernel task.
   *
   * The task is created, started and awaited here; its final record (status /
   * result / error) is what the harness sees. A cancelled task (parent abort)
   * is a failed step, never a silent success.
   *
   * @param {string} turnKey
   * @param {string|null} parentTaskId
   */
  function makeExecuteAgent(turnKey, parentTaskId) {
    return async function executeAgent(req = {}) {
      const harnessRole = req?.harnessRole ? String(req.harnessRole) : null;
      const lane = resolveLane(req);
      const description = clampDescription(req?.description, `Harness ${harnessRole || "step"}`);
      const prompt = String(req?.prompt ?? "");
      const section = {
        turnKey,
        harnessRole,
        sprintId: req?.sprintId ? String(req.sprintId) : null,
        attemptNumber: Number.isFinite(Number(req?.attemptNumber)) && req?.attemptNumber !== null && req?.attemptNumber !== undefined
          ? Math.trunc(Number(req.attemptNumber))
          : null,
      };

      let task;
      try {
        task = taskManager.createTask({
          description,
          prompt,
          lane,
          ...(runner.modelId ? { modelId: runner.modelId } : {}),
          meta: {
            threadId: runner.sessionId || "",
            rootMessageId: turnKey,
            parentTaskId: parentTaskId || null,
            harnessRole,
            sprintId: section.sprintId,
            attemptNumber: section.attemptNumber,
          },
        });
      } catch (err) {
        return { success: false, result: "", error: String(err?.message || err) };
      }

      const crew = bookRun({
        taskId: String(task.id),
        description,
        prompt,
        lane,
        executionMode: req?.subagentType ? String(req.subagentType) : lane,
        parentTaskId: parentTaskId || null,
        section,
      });

      let final = task;
      try {
        const handle = taskManager.start(task.id, { signal: req?.signal || undefined });
        const outcome = await handle.promise;
        final = outcome?.task || taskManager.getTask?.(task.id) || task;
      } catch (err) {
        const message = String(err?.message || err);
        try {
          final = taskManager.store?.updateTask?.(task.id, { status: "failed", error: message }) || final;
        } catch {
          /* the failure message below is what matters */
        }
        const failure = String(final?.error || message);
        if (ledger) {
          try {
            syncTaskResult(ledger, { taskId: String(task.id), success: false, result: "", error: failure });
          } catch {
            /* the ledger must never break a harness step */
          }
        }
        return { success: false, result: "", error: failure };
      }

      const success = final?.status === "completed";
      const result = String(final?.result ?? "");
      const error = success ? null : String(final?.error || "agent failed");

      if (ledger) {
        try {
          syncTaskResult(ledger, { taskId: String(task.id), success, result, error });
        } catch {
          /* the ledger must never break a harness step */
        }
      }

      return { success, result, error, ...(crew?.runId ? { runId: crew.runId } : {}) };
    };
  }

  /**
   * Newest `sprint-harness` mission of this thread that can be resumed
   * (`running` / `failed`), or `null` when there is nothing to resume.
   */
  function findResumableMission() {
    if (!ledger) return null;
    try {
      const missions = ledger.listMissions({ threadId: runner.sessionId || "" });
      if (!Array.isArray(missions)) return null;
      return missions.find(
        (mission) => mission
          && mission.harnessMode === HARNESS_MODE
          && RESUMABLE_MISSION_STATUSES.includes(mission.status),
      ) || null;
    } catch (err) {
      log.warn("resume lookup failed", err?.message || err);
      return null;
    }
  }

  /**
   * Prepare a resumable mission: flip it back to `running` and reset the
   * sprints that did not pass so the harness re-runs them.
   * @param {string} missionId
   */
  function prepareResume(missionId) {
    try {
      ledger.updateAgentMission(missionId, { status: MISSION_STATUS.RUNNING });
      const sprints = ledger.getSprintsByMissionId(missionId) || [];
      for (const sprint of sprints) {
        if (RESETTABLE_SPRINT_STATUSES.includes(sprint?.status)) {
          ledger.updateMissionSprint(sprint.id, { status: SPRINT_STATUS.PENDING });
        }
      }
    } catch (err) {
      log.warn("resume preparation failed", err?.message || err);
    }
  }

  /**
   * Run one delegated job through the sprint harness.
   * Never throws for runtime outcomes: a failed planner, generator, evaluation
   * or an aborted run comes back as `{ success: false, error }`.
   */
  async function runJob({
    job,
    packet = null,
    toolCallId = null,
    missionId = "",
    outerTaskId = "",
    outerRunId = null,
    signal = null,
    onActivity = null,
  } = {}) {
    if (!ledger) {
      return { success: false, result: "", error: "Sprint harness 需要 mission 账本（MissionStore 不可用）", missionId: String(missionId || "") };
    }

    let resolvedMissionId = String(missionId || "");
    const harnessConfig = packet && typeof packet === "object" ? packet.harness : null;

    if (harnessConfig?.resume === true) {
      const resumable = findResumableMission();
      if (resumable) {
        resolvedMissionId = resumable.id;
        prepareResume(resolvedMissionId);
      }
    }

    if (!resolvedMissionId) {
      return { success: false, result: "", error: "Sprint harness 缺少 missionId", missionId: "" };
    }

    /* The inner planner/generator/evaluator runs must land in the mission the
     * harness is driving — on a `resume: true` run that is an earlier turn's
     * mission, so the mission's own key wins over this turn's. */
    let turnKey = `turn:${turnCountOf(runner)}`;
    try {
      const driving = ledger.getAgentMission?.(resolvedMissionId);
      if (driving?.rootMessageId) turnKey = String(driving.rootMessageId);
    } catch (err) {
      log.warn("mission key lookup failed", err?.message || err);
    }

    const harness = new SprintHarness({
      store: ledger,
      artifacts,
      executeAgent: makeExecuteAgent(turnKey, outerTaskId ? String(outerTaskId) : null),
      onProgress: (event) => {
        try {
          onActivity?.({ type: "mission_progress", ...event, ...(outerRunId ? { outer_run_id: outerRunId } : {}), ...(toolCallId ? { tool_call_id: toolCallId } : {}) });
        } catch {
          /* progress listeners are observers only */
        }
      },
      maxIterationsPerSprint: clampIterations(harnessConfig?.maxIterationsPerSprint ?? HARNESS_DEFAULTS.maxIterationsPerSprint),
    });

    const res = await harness.runMission({
      missionId: resolvedMissionId,
      userBrief: String(job?.task ?? ""),
      signal: signal || null,
    });

    return {
      success: res?.success === true,
      result: String(res?.result || ""),
      error: res?.success === true ? null : String(res?.error || "harness failed"),
      missionId: resolvedMissionId,
    };
  }

  return { runJob };
}

export default createKernelSprintRunner;
