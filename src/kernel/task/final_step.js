/**
 * Task (H-16) — final-step policy for sub-agents (three-phase tail).
 *
 * Alma (`subagent.go:1014-1030`) ends every delegated run with a three-phase
 * tail: work → warn ("the next step is your last") → report (tools off,
 * `toolChoice: none`). AgentFusion's TurnRunner already reserves its last
 * step for text only (`finalReportPrompt`, tools `[]`), but the task runner
 * had no notion of *when* that is relative to the task's own step budget, and
 * no structured report.
 *
 * This module holds the pure pieces so `task/runner.js` stays thin:
 *
 *   createFinalStepPolicy({ budget, warnBefore, warnPrompt, reportPrompt })
 *     → `{ phase(stepIndex), toolsFor(specs, stepIndex), promptFor(prompt, stepIndex),
 *         wrapExecutor(executor), complete(), ... }`
 *
 * Step indices are 0-based *work steps*, counted by the executor wrapper (one
 * per batch actually executed). `budget` is the task's `maxSteps`:
 *   stepIndex <  budget - warnBefore  → "work"   (tools on)
 *   stepIndex <  budget               → "warn"   (tools on, warning banner in prompt)
 *   stepIndex == budget               → "report" (tools off — nothing is executed)
 *
 * The wrapper is defence in depth: TurnRunner never dispatches the report
 * step's calls, but a model that still emits a `tool_call` block there must
 * not get it executed by any other path either. It answers such a batch with
 * one structured *error* result per call, so the transcript stays coherent
 * (every call has a result) and nothing runs.
 *
 * `buildFinalReport()` turns a TurnResult into the structured report stored on
 * `task.meta.report` and returned from `TaskRunner.runTask()` as `report`.
 */

/** Banner appended to the system prompt for the last working step(s). @type {string} */
export const FINAL_STEP_WARNING =
  "\n\n【步数提醒】本任务的步数即将用尽，下一步将是最后一步且不能再调用工具。现在请完成手头操作并准备好最终报告：你做了什么、发现了什么、还有什么未完成。";

/** Text returned for a tool call attempted on the report step. @type {string} */
export const FINAL_STEP_REFUSAL =
  "已到本任务的最后一步，禁止再调用工具，本次调用未执行。请直接写出最终报告：你做了什么、发现了什么、还有什么未完成。";

/** Default number of working steps that carry the warning banner. @type {number} */
export const DEFAULT_WARN_BEFORE = 1;

/** @param {any} value */
function isPlainObject(value) {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

/**
 * Build the policy.
 *
 * @param {{
 *   budget: number,
 *   warnBefore?: number,
 *   warnPrompt?: string,
 *   refusalText?: string,
 *   now?: () => number,
 * }} options
 */
export function createFinalStepPolicy({ budget, warnBefore = DEFAULT_WARN_BEFORE, warnPrompt = FINAL_STEP_WARNING, refusalText = FINAL_STEP_REFUSAL, now = () => Date.now() } = {}) {
  const steps = Number.isFinite(budget) && budget > 0 ? Math.floor(budget) : 1;
  const warn = Number.isFinite(warnBefore) && warnBefore >= 0 ? Math.floor(warnBefore) : DEFAULT_WARN_BEFORE;
  /** Work steps that have actually executed a tool batch so far. */
  let completed = 0;

  /**
   * Phase of a 0-based work step.
   * @param {number} stepIndex
   * @returns {"work"|"warn"|"report"}
   */
  function phase(stepIndex) {
    const index = Number(stepIndex) || 0;
    if (index >= steps) return "report";
    if (index >= steps - warn) return "warn";
    return "work";
  }

  /** Tools the model may see on this step: none on the report step. @param {any[]} specs @param {number} stepIndex */
  function toolsFor(specs, stepIndex) {
    return phase(stepIndex) === "report" ? [] : specs;
  }

  /** System prompt for this step: the warning banner on "warn" steps. @param {string} prompt @param {number} stepIndex */
  function promptFor(prompt, stepIndex) {
    const base = typeof prompt === "string" ? prompt : String(prompt ?? "");
    if (phase(stepIndex) !== "warn" || !warnPrompt) return base;
    return base + warnPrompt;
  }

  /**
   * Wrap a ToolExecutor so the report step can never execute anything.
   * @param {{ executeBatch: Function }} executor
   */
  function wrapExecutor(executor) {
    return {
      ...executor,
      async executeBatch(calls, opts) {
        const batch = Array.isArray(calls) ? calls : [];
        if (phase(completed) === "report") {
          return batch.map((call) => ({
            toolCallId: call?.id,
            toolName: call?.name,
            content: [{ type: "text", text: refusalText }],
            isError: true,
            blocked: true,
            durationMs: 0,
            recovery: { kind: "final_step", executed: false, hint: refusalText },
          }));
        }
        const results = await executor.executeBatch(batch, opts);
        completed += 1;
        return results;
      },
    };
  }

  return {
    budget: steps,
    warnBefore: warn,
    phase,
    toolsFor,
    promptFor,
    wrapExecutor,
    /** Number of work steps that executed a tool batch. */
    get completed() {
      return completed;
    },
    /** The index of the step that will run next (= completed work steps). */
    get nextStep() {
      return completed;
    },
    now,
  };
}

/**
 * Structured final report of a delegated run.
 *
 * @param {{
 *   result: import("../contracts.js").TurnResult,
 *   task: import("../contracts.js").TaskRecord,
 *   profile: import("../contracts.js").TaskProfile,
 *   status: string,
 *   budget: number,
 *   policy?: { completed?: number },
 *   now?: () => number,
 * }} input
 */
export function buildFinalReport({ result, task, profile, status, budget, policy, now = Date.now } = {}) {
  const text = typeof result?.text === "string" ? result.text : "";
  const segments = Array.isArray(result?.segments) ? result.segments.length : 0;
  const toolCalls = Array.isArray(result?.toolCalls) ? result.toolCalls : [];
  const failedCalls = toolCalls.filter((call) => call?.ok === false).length;
  const error = result?.error ?? null;
  const maxSteps = Number(budget) || 0;
  const workSteps = Number(policy?.completed ?? result?.steps ?? 0);
  return {
    /** Lane the report was produced under. */
    lane: String(profile?.name ?? task?.lane ?? ""),
    /** Terminal task status (completed / failed / cancelled). */
    status,
    /** Final report text (may be empty when the model never produced one). */
    summary: text,
    /** True when the run ended without a completion: budget, error or abort. */
    incomplete: Boolean(error) || status !== "completed",
    /** Why the run stopped, when it did not complete. */
    error,
    /** Model steps spent (TurnRunner count, includes the report step). */
    steps: Number(result?.steps ?? 0),
    /** Work steps that executed tools. */
    workSteps,
    /** Step budget the task was given. */
    maxSteps,
    budgetExhausted: error === "max_steps" || Number(result?.steps ?? 0) >= maxSteps + 1,
    /** Distinct tools used, in first-use order. */
    toolsUsed: Array.isArray(result?.toolsUsed) ? [...new Set(result.toolsUsed)] : [],
    toolCallCount: toolCalls.length,
    toolFailureCount: failedCalls,
    textSegments: segments,
    usage: result?.usage ?? null,
    durationMs: Number(result?.ms ?? 0),
    /** Milliseconds since epoch when the report was built. */
    createdAt: typeof now === "function" ? now() : Date.now(),
  };
}

export default { createFinalStepPolicy, buildFinalReport, FINAL_STEP_WARNING, FINAL_STEP_REFUSAL, DEFAULT_WARN_BEFORE };
