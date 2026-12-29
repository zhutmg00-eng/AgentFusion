/**
 * SprintHarness — the mission loop: plan → contract → generate → evaluate →
 * (retry) → settle, with a deterministic verdict and a full audit trail.
 *
 * The harness is a *pure* module: it owns no storage. It talks to the mission
 * ledger through an injected `store` (the subset of MissionStore listed in
 * contract §5.4), to the filesystem through an injected `artifacts` store and to
 * the agents through an injected `executeAgent(req)`. That keeps it testable
 * offline and lets the integration layers (Wave 4b) decide where missions, runs
 * and artifacts actually live.
 *
 * Verdict rules (contract §5.4) — none of these may be relaxed:
 *  - a sprint only passes when every criterion passed AND the evaluator did not
 *    explicitly veto it (`settleEvaluation` is deterministic),
 *  - an evaluation run that failed fails the attempt even if a stale
 *    `evaluation-<n>.json` sits on disk (the file is deleted before each attempt),
 *  - on resume, a `passed` sprint without an `overallPassed` evaluation record is
 *    reset to `pending` and re-run,
 *  - a failed sprint halts the mission; untouched sprints are marked `skipped`.
 */
import fs from "node:fs";
import path from "node:path";

import { CONTRACT_STATUS, HARNESS_DEFAULTS, HARNESS_PHASES, SPRINT_STATUS } from "../../contracts.js";
import { settleEvaluation } from "./grading.js";
import { buildEvaluatorPrompt, buildGeneratorPrompt, buildPlannerPrompt, buildSummaryPrompt } from "./prompts.js";

/** Mission ids currently being driven by some harness instance (concurrency lock). */
/** @type {Set<string>} */
const RUNNING_MISSIONS = new Set();

/** Default pass line for a criterion without a numeric threshold. */
const DEFAULT_THRESHOLD = 70;

/** Sprint number of a sprint record or plan item. */
function sprintNumberOf(sprint) {
  const value = sprint?.sprintNumber ?? sprint?.number;
  return value === undefined || value === null ? 0 : Number(value);
}

/** Clamp the per-sprint iteration budget into the contract's 1–20 window. */
function clampIterations(value) {
  const fallback = HARNESS_DEFAULTS.maxIterationsPerSprint;
  const numeric = Number(value);
  const base = Number.isFinite(numeric) ? Math.trunc(numeric) : fallback;
  const min = HARNESS_DEFAULTS.minIterationsPerSprint;
  const max = HARNESS_DEFAULTS.maxIterationsPerSprintMax;
  return Math.min(max, Math.max(min, base));
}

/**
 * Normalise the planner's raw criteria into contract criteria.
 *
 * A sprint with no usable criteria falls back to a single generic criterion
 * (`c1`, threshold 70, weight 2) so a mission can never be graded on an empty
 * contract (an empty contract would pass trivially).
 *
 * @param {any} rawCriteria
 * @param {any} sprint
 * @returns {import("../../contracts.js").SprintCriterion[]}
 */
function normalizeCriteria(rawCriteria, sprint) {
  const sprintNumber = sprintNumberOf(sprint);
  const title = String(sprint?.title ?? "").trim();
  const list = Array.isArray(rawCriteria) ? rawCriteria.filter((c) => c && typeof c === "object") : [];

  if (list.length === 0) {
    return [
      {
        id: "c1",
        description: `Sprint ${sprintNumber} "${title}" is fully implemented and working`,
        threshold: DEFAULT_THRESHOLD,
        weight: 2,
      },
    ];
  }

  return list.map((criterion, index) => {
    const id = typeof criterion.id === "string" && criterion.id.trim() ? criterion.id.trim() : `c${index + 1}`;
    const description = typeof criterion.description === "string" ? criterion.description : String(criterion.description ?? "");
    const threshold =
      typeof criterion.threshold === "number" && Number.isFinite(criterion.threshold)
        ? criterion.threshold
        : DEFAULT_THRESHOLD;
    const weight = typeof criterion.weight === "number" && Number.isFinite(criterion.weight) ? criterion.weight : 1;
    const normalized = { id, description, threshold, weight };
    if (criterion.source === "user" || criterion.source === "planner") normalized.source = criterion.source;
    return normalized;
  });
}

export class SprintHarness {
  /**
   * @param {{
   *   store: any,
   *   artifacts: ReturnType<typeof import("./artifacts.js").createArtifactStore>,
   *   executeAgent: (req: {
   *     description: string,
   *     prompt: string,
   *     subagentType: string,
   *     agentProfileId: string,
   *     harnessRole: "planner"|"generator"|"evaluator",
   *     sprintId?: string,
   *     attemptNumber?: number,
   *     signal?: AbortSignal|null,
   *   }) => Promise<{ success: boolean, result?: string, error?: string, usage?: any }>,
   *   onProgress?: ((event: import("../../contracts.js").HarnessProgressEvent) => void)|null,
   *   maxIterationsPerSprint?: number,
   * }} options
   */
  constructor({ store, artifacts, executeAgent, onProgress = null, maxIterationsPerSprint = HARNESS_DEFAULTS.maxIterationsPerSprint } = {}) {
    if (!store) throw new Error("SprintHarness 需要 store");
    if (!artifacts) throw new Error("SprintHarness 需要 artifacts");
    if (typeof executeAgent !== "function") throw new Error("SprintHarness 需要 executeAgent");
    /** @type {any} */
    this.store = store;
    /** @type {ReturnType<typeof import("./artifacts.js").createArtifactStore>} */
    this.artifacts = artifacts;
    this.executeAgent = executeAgent;
    this.onProgress = typeof onProgress === "function" ? onProgress : null;
    this.maxIterationsPerSprint = maxIterationsPerSprint;
  }

  /**
   * Run (or resume) the sprint harness for one mission.
   *
   * Never throws for expected failures: a failed planner, generator, evaluation
   * or an aborted run all come back as `{ success: false, error }` with the
   * mission marked failed.
   *
   * @param {{ missionId: string, userBrief?: string, signal?: AbortSignal|null, maxIterationsPerSprint?: number }} options
   * @returns {Promise<{ success: boolean, result: string, error?: string }>}
   */
  async runMission({ missionId, userBrief, signal = null, maxIterationsPerSprint } = {}) {
    if (!missionId) throw new Error("runMission 需要 missionId");
    const id = String(missionId);

    if (RUNNING_MISSIONS.has(id)) {
      return { success: false, result: "", error: "Mission harness is already running for this mission" };
    }

    RUNNING_MISSIONS.add(id);
    try {
      return await this._run({
        missionId: id,
        userBrief,
        signal,
        maxIterationsPerSprint,
      });
    } catch (err) {
      // Defensive: `_run` converts expected failures itself, so only a bug or a
      // throwing injected store lands here.
      return { success: false, result: "", error: String(err?.message || err) };
    } finally {
      RUNNING_MISSIONS.delete(id);
    }
  }

  /* ------------------------------------------------------------ internals */

  /**
   * @private
   * @param {{ missionId: string, userBrief?: string, signal?: AbortSignal|null, maxIterationsPerSprint?: number }} params
   */
  async _run({ missionId, userBrief, signal, maxIterationsPerSprint }) {
    const maxIter = clampIterations(
      maxIterationsPerSprint || this.maxIterationsPerSprint || HARNESS_DEFAULTS.maxIterationsPerSprint,
    );

    try {
      if (signal?.aborted) throw new Error("Harness cancelled");
      const missionDir = this.artifacts.missionDir(missionId);
      this._safeUpdateMission(missionId, {
        harnessMode: "sprint-harness",
        maxIterations: maxIter,
        currentPhase: HARNESS_PHASES.PLANNING,
      });

      const existing = this._getExistingSprints(missionId);
      const sprints =
        existing.length > 0
          ? this._resume({ missionId, missionDir, existing })
          : await this._plan({ missionId, missionDir, userBrief, signal });

      if (sprints.length === 0) throw new Error("Planner produced no sprints");

      /** @type {{ sprint: any, passed: boolean, attempts: number }[]} */
      const results = [];
      const handled = new Set();

      let failure = null;
      for (const sprint of sprints) {
        if (signal?.aborted) break;

        if (sprint.status === SPRINT_STATUS.PASSED) {
          handled.add(sprint.id);
          results.push({ sprint, passed: true, attempts: 0 });
          continue;
        }

        handled.add(sprint.id);
        let outcome;
        try {
          outcome = await this._runSprint({ missionId, missionDir, sprint, maxIter, signal });
        } catch (err) {
          this.store.updateMissionSprint(sprint.id, { status: SPRINT_STATUS.FAILED });
          failure = err;
          break;
        }
        results.push({ sprint, passed: outcome.passed, attempts: outcome.attempts });

        if (!outcome.passed) {
          const sprintNumber = sprintNumberOf(sprint);
          this._emit({
            phase: HARNESS_PHASES.FAILED,
            detail: `Sprint ${sprintNumber} failed after ${outcome.attempts} attempts. Halting.`,
            sprintNumber,
          });
          break;
        }
      }

      // Untouched sprints (halted or cancelled) are recorded as skipped.
      for (const sprint of sprints) {
        if (!handled.has(sprint.id) && sprint.status !== SPRINT_STATUS.PASSED) {
          this.store.updateMissionSprint(sprint.id, { status: SPRINT_STATUS.SKIPPED });
        }
      }

      if (signal?.aborted) throw new Error("Harness cancelled");
      if (failure) throw failure;
      const passedCount = results.filter((entry) => entry.passed).length;
      const allPassed = passedCount === sprints.length;

      const summary = buildSummaryPrompt(String(userBrief ?? "").slice(0, 200), results);
      this.artifacts.writeSummaryArtifact(missionId, summary);

      const phase = allPassed ? HARNESS_PHASES.COMPLETED : HARNESS_PHASES.FAILED;
      this._safeUpdateMission(missionId, {
        currentPhase: phase,
        status: allPassed ? "completed" : "failed",
      });

      const resultMsg = `Mission ${allPassed ? "completed" : "partially completed"}: ${passedCount}/${sprints.length} sprints passed.`;
      this._emit({ phase, detail: resultMsg });

      return {
        success: allPassed,
        result: `${resultMsg}\n\n${summary}`,
        error: allPassed ? undefined : `${sprints.length - passedCount} sprint(s) failed`,
      };
    } catch (err) {
      this._safeUpdateMission(missionId, { currentPhase: HARNESS_PHASES.FAILED, status: "failed" });
      return { success: false, result: "", error: String(err?.message || err) };
    }
  }

  /** A failed ledger read must never cause a second plan to replace the first. */
  _getExistingSprints(missionId) {
    return this.store.getSprintsByMissionId(missionId);
  }

  /**
   * Resume phase: reuse the recorded sprints, but only trust a `passed` sprint
   * that can point at an `overallPassed` evaluation on the ledger.
   * @private
   */
  _resume({ missionId, missionDir, existing }) {
    const planList = this.artifacts.readJsonArtifact(path.join(missionDir, "sprints.json"));
    const criteriaByNumber = new Map(
      (Array.isArray(planList) ? planList : [])
        .filter((item) => item && typeof item === "object")
        .map((item, index) => [Number(item.number ?? index + 1), item.criteria]),
    );

    let passedCount = 0;
    let resumeFrom = null;

    const sprints = existing.map((sprint) => {
      let status = sprint.status;

      if (status === SPRINT_STATUS.PASSED) {
        const evaluations = this._getEvaluations(sprint.id);
        const latest = evaluations.at(-1);
        const active = this.store.getActiveContractForSprint(sprint.id);
        const hasPassingEvaluation = latest?.overallPassed === true && (!active || latest.contractId === active.id);
        if (!hasPassingEvaluation) {
          // Claimed pass with no evidence on the ledger → re-run it.
          this.store.updateMissionSprint(sprint.id, { status: SPRINT_STATUS.PENDING });
          status = SPRINT_STATUS.PENDING;
        }
      }

      const resolved = { ...sprint, status, rawCriteria: criteriaByNumber.get(Number(sprint.sprintNumber)) };
      if (status === SPRINT_STATUS.PASSED) passedCount += 1;
      else if (!resumeFrom) resumeFrom = resolved;
      return resolved;
    });

    this._emit({
      phase: HARNESS_PHASES.PLANNING,
      detail: `Resuming mission — ${passedCount}/${sprints.length} sprints already passed${resumeFrom ? `, continuing from sprint ${resumeFrom.sprintNumber}` : ""}`,
    });
    this._safeUpdateMission(missionId, { currentPhase: HARNESS_PHASES.GENERATING });

    return sprints;
  }

  /** Attempt numbers are durable. Never infer an empty history from a read error. */
  _getEvaluations(sprintId) {
    return this.store.getEvaluationsBySprintId(sprintId);
  }

  /**
   * Planning phase: ask the planner for `sprints.json`, persist the spec and the
   * sprint rows.
   * @private
   */
  async _plan({ missionId, missionDir, userBrief, signal }) {
    this._safeUpdateMission(missionId, { currentPhase: HARNESS_PHASES.PLANNING });
    this._emit({ phase: HARNESS_PHASES.PLANNING, detail: "Running planner agent to produce product specification" });

    const plannerPrompt = buildPlannerPrompt(userBrief ?? "", missionDir, null);
    const run = await this.executeAgent({
      description: "Plan product specification",
      prompt: plannerPrompt,
      subagentType: "Plan",
      agentProfileId: "planner",
      harnessRole: "planner",
      signal,
    });

    if (signal?.aborted) throw new Error("Harness cancelled");
    if (!run?.success) throw new Error(`Planner failed: ${run?.error || "Unknown error"}`);

    const sprintsFile = path.join(missionDir, "sprints.json");
    const sprintList = this.artifacts.readJsonArtifact(sprintsFile);
    if (!Array.isArray(sprintList) || sprintList.length === 0) {
      if (fs.existsSync(sprintsFile)) {
        throw new Error(
          `Planner wrote ${sprintsFile} but it could not be parsed as a non-empty sprint array of sprint objects`,
        );
      }
      throw new Error(`Planner did not write sprints.json to ${missionDir}`);
    }

    // Validate the full plan before creating rows or assigning artifact paths.
    const numbers = new Set();
    for (const [index, item] of sprintList.entries()) {
      const number = Number(item?.number ?? index + 1);
      if (!item || typeof item !== "object" || Array.isArray(item) ||
          !Number.isSafeInteger(number) || number < 1 || numbers.has(number)) {
        throw new Error("Invalid or duplicate sprint number at position " + (index + 1));
      }
      numbers.add(number);
      const criteria = normalizeCriteria(item.criteria, item);
      if (new Set(criteria.map((c) => c.id)).size !== criteria.length) {
        throw new Error("Duplicate criterion ID in sprint " + number);
      }
    }

    const specPath = this.artifacts.writeSpecArtifact(missionId, run.result || "");

    const created = [];
    sprintList.forEach((item, index) => {
      const sprintNumber = Number(item.number ?? index + 1);
      const record = this.store.createMissionSprint({
        missionId,
        sprintNumber,
        title: String(item.title ?? `Sprint ${sprintNumber}`),
        description: String(item.description ?? ""),
        agentId: item.agent_id || null,
      });
      created.push({
        ...record,
        status: record?.status || SPRINT_STATUS.PENDING,
        rawCriteria: item.criteria,
      });
    });

    this._safeUpdateMission(missionId, { specArtifactPath: specPath });
    this._emit({ phase: HARNESS_PHASES.PLANNING, detail: `Planner produced ${created.length} sprints` });

    return created;
  }

  /**
   * Drive one sprint: agree the contract, then generate/evaluate up to `maxIter`
   * times. Returns `{ passed, attempts }`; throws on generator failure or abort.
   * @private
   */
  async _runSprint({ missionId, missionDir, sprint, maxIter, signal }) {
    const sprintNumber = sprintNumberOf(sprint);

    this.store.updateMissionSprint(sprint.id, { status: SPRINT_STATUS.ACTIVE });

    // An agreed contract survives a restart, even if sprints.json changed.
    const contract = this.store.getActiveContractForSprint(sprint.id) || this.store.createSprintContract({
      sprintId: sprint.id,
      version: 1,
      criteria: normalizeCriteria(sprint.rawCriteria, sprint),
      status: CONTRACT_STATUS.AGREED,
    });
    const { id: contractId, criteria, version } = contract;
    const contractPath = this.artifacts.writeContractArtifact(missionId, sprintNumber, version, criteria);
    const sprintDir = path.join(missionDir, "sprints", `sprint-${sprintNumber}`);
    const specPath = path.join(missionDir, "spec.md");

    const latest = this._getEvaluations(sprint.id).at(-1);
    const offset = latest?.attemptNumber || 0;
    let priorFeedback = latest?.contractId === contractId ? latest : null;

    for (let iteration = 1; iteration <= maxIter; iteration += 1) {
      const attempt = offset + iteration;
      if (signal?.aborted) throw new Error("Harness cancelled");

      /* ------------------------------------------------------------ generate */
      this._safeUpdateMission(missionId, {
        currentPhase: HARNESS_PHASES.GENERATING,
        currentSprintId: sprint.id,
      });
      this._emit({
        phase: HARNESS_PHASES.GENERATING,
        detail: `Sprint ${sprintNumber} attempt ${attempt}`,
        sprintNumber,
        attemptNumber: attempt,
      });

      const prevEvalPath = priorFeedback
        ? path.join(sprintDir, `evaluation-${priorFeedback.attemptNumber}.json`)
        : undefined;
      const generatorPrompt = buildGeneratorPrompt(
        sprint,
        criteria,
        { specPath, contractPath, prevEvalPath },
        priorFeedback,
      );
      const gen = await this.executeAgent({
        description: `Build Sprint ${sprintNumber} (attempt ${attempt})`,
        prompt: generatorPrompt,
        subagentType: "coder",
        agentProfileId: sprint.agentId || "developer",
        harnessRole: "generator",
        sprintId: sprint.id,
        attemptNumber: attempt,
        signal,
      });
      this.artifacts.writeGeneratorArtifact(
        missionId,
        sprintNumber,
        attempt,
        gen?.result || gen?.error || "",
      );
      if (signal?.aborted) throw new Error("Harness cancelled");
      if (!gen?.success) {
        throw new Error(
          `Generator failed on Sprint ${sprintNumber} (attempt ${attempt}): ${gen?.error || "Unknown error"}`,
        );
      }

      /* ------------------------------------------------------------ evaluate */
      this._safeUpdateMission(missionId, {
        currentPhase: HARNESS_PHASES.EVALUATING,
        currentSprintId: sprint.id,
      });
      this._emit({
        phase: HARNESS_PHASES.EVALUATING,
        detail: `Evaluating Sprint ${sprintNumber} attempt ${attempt}`,
        sprintNumber,
        attemptNumber: attempt,
      });

      const evalFilePath = path.join(sprintDir, `evaluation-${attempt}.json`);
      // A stale report from an earlier run must never be read back as this attempt's result.
      fs.rmSync(evalFilePath, { force: true });

      const evaluatorPrompt = buildEvaluatorPrompt(sprint, criteria, { specPath }, evalFilePath);
      const ev = await this.executeAgent({
        description: `Evaluate Sprint ${sprintNumber} (attempt ${attempt})`,
        prompt: evaluatorPrompt,
        subagentType: "general-purpose",
        agentProfileId: "evaluator",
        harnessRole: "evaluator",
        sprintId: sprint.id,
        attemptNumber: attempt,
        signal,
      });

      if (signal?.aborted) throw new Error("Harness cancelled");
      const report = ev?.success ? this.artifacts.readJsonArtifact(evalFilePath) : null;
      const settled = settleEvaluation(criteria, ev, report, evalFilePath);

      this.artifacts.writeEvaluationArtifact(
        missionId,
        sprintNumber,
        attempt,
        settled.grades,
        settled.overallPassed,
        settled.feedbackSummary,
      );
      this.store.createSprintEvaluation({
        sprintId: sprint.id,
        contractId,
        generatorRunId: gen.runId ?? null,
        evaluatorRunId: ev?.runId ?? null,
        attemptNumber: attempt,
        grades: settled.grades,
        overallPassed: settled.overallPassed,
        feedbackSummary: settled.feedbackSummary,
      });

      const passedCriteria = settled.grades.filter((grade) => grade.passed).length;
      this._emit({
        phase: HARNESS_PHASES.EVALUATING,
        detail: `Sprint ${sprintNumber} attempt ${attempt}: ${passedCriteria}/${settled.grades.length} criteria passed ${settled.overallPassed ? "✓" : "✗"}`,
        sprintNumber,
        attemptNumber: attempt,
      });

      if (settled.overallPassed) {
        this.store.updateMissionSprint(sprint.id, { status: SPRINT_STATUS.PASSED });
        return { passed: true, attempts: iteration };
      }

      if (iteration === maxIter) break;
      priorFeedback = {
        grades: settled.grades,
        feedbackSummary: settled.feedbackSummary,
        attemptNumber: attempt,
      };
      this._emit({
        phase: HARNESS_PHASES.GENERATING,
        detail: `Sprint ${sprintNumber} attempt ${attempt} failed, retrying...`,
        sprintNumber,
        attemptNumber: attempt,
      });
    }

    this.store.updateMissionSprint(sprint.id, { status: SPRINT_STATUS.FAILED });
    return { passed: false, attempts: maxIter };
  }

  /* ------------------------------------------------------------- plumbing */

  /**
   * Emit a progress event; a throwing listener must never break a mission run.
   * @private
   * @param {import("../../contracts.js").HarnessProgressEvent} event
   */
  _emit(event) {
    if (!this.onProgress) return;
    try {
      this.onProgress(event);
    } catch {
      /* progress listeners are observers only */
    }
  }

  /**
   * Best-effort mission update: a ledger hiccup is logged, never fatal.
   * @private
   */
  _safeUpdateMission(missionId, patch) {
    try {
      this.store.updateAgentMission(missionId, patch);
    } catch (err) {
      this._warn(`updateAgentMission failed for ${missionId}: ${err?.message || err}`);
    }
  }

  /**
   * @private
   * @param {string} message
   */
  _warn(message) {
    console.warn(`[sprint-harness] ${message}`);
  }
}
