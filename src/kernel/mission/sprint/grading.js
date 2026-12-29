/**
 * Sprint grading — deterministic judgement over an evaluator's report.
 *
 * The evaluator is an LLM: its report is *evidence*, never the verdict. Every
 * criterion is re-scored here against its own threshold, and the report's
 * `overallPassed` field is only honoured as a **negative** vote (a `false` can
 * fail the sprint, a `true` never passes it). Contract: docs/KERNEL_P4_P5_CONTRACT.md §5.1.
 *
 * Pure functions, no I/O, no side effects.
 */

/** Default pass line when a criterion does not carry a numeric threshold. */
const DEFAULT_THRESHOLD = 70;

/**
 * Coerce a value into a finite number or `null`.
 * @param {any} value
 * @returns {number|null}
 */
function finiteNumber(value) {
  return typeof value === "number" && Number.isFinite(value) ? value : null;
}

/**
 * Threshold of a criterion: a finite number, else the default 70.
 * @param {import("../../contracts.js").SprintCriterion|any} criterion
 * @returns {number}
 */
function thresholdOf(criterion) {
  const value = finiteNumber(criterion?.threshold);
  return value === null ? DEFAULT_THRESHOLD : value;
}

/**
 * Id of a criterion, kept as-is (grading echoes it back in every grade and
 * matches the report's `criterionId` strictly against it).
 * @param {any} criterion
 * @returns {any}
 */
function idOf(criterion) {
  return criterion?.id;
}

/**
 * Score an evaluator report against the sprint criteria.
 *
 * - criterion with no matching grade → failed (0),
 * - criterion graded more than once → failed (0), the duplicates are not trusted,
 * - malformed grade (non-boolean `passed`, non-finite `score`) → failed,
 * - otherwise `passed = Boolean(g.passed) && score >= threshold`.
 *
 * `overallPassed` is true only when every criterion passed AND the report did not
 * explicitly say `overallPassed: false` — a report's `true` is never trusted.
 *
 * @param {import("../../contracts.js").SprintCriterion[]} criteria
 * @param {any} report Parsed evaluator report (`{ grades, overallPassed, feedbackSummary }`).
 * @returns {{ grades: import("../../contracts.js").SprintGrade[], overallPassed: boolean }}
 */
export function gradeEvaluation(criteria, report) {
  const list = Array.isArray(criteria) ? criteria : [];
  const entries = Array.isArray(report?.grades) ? report.grades.filter((g) => g && typeof g === "object") : [];

  const grades = list.map((criterion) => {
    const criterionId = idOf(criterion);
    const threshold = thresholdOf(criterion);
    const matches = entries.filter((g) => g.criterionId === criterionId);

    if (matches.length === 0) {
      return {
        criterionId,
        passed: false,
        score: 0,
        feedback: "The evaluator did not grade this criterion.",
      };
    }
    if (matches.length > 1) {
      return {
        criterionId,
        passed: false,
        score: 0,
        feedback: "The evaluator graded this criterion more than once.",
      };
    }

    const g = matches[0];
    const score = finiteNumber(g.score);
    const feedback = typeof g.feedback === "string" && g.feedback ? g.feedback : "No feedback provided";

    if (typeof g.passed !== "boolean" || score === null) {
      return {
        criterionId,
        passed: false,
        score: score === null ? 0 : score,
        feedback: `The evaluator's grade is malformed (passed must be a boolean, score a number). ${feedback}`,
      };
    }

    if (score < 0 || score > 100 || threshold < 0 || threshold > 100) {
      return { criterionId, passed: false, score: 0, feedback: "Score and threshold must be in [0, 100]. " + feedback };
    }
    return {
      criterionId,
      passed: g.passed && score >= threshold,
      score,
      feedback,
    };
  });

  const overallPassed = grades.length > 0 && grades.every((g) => g.passed) && report?.overallPassed !== false;
  return { grades, overallPassed };
}

/**
 * Build the "everything failed" grade list for a criterion set.
 * @param {any[]} criteria
 * @param {string} feedback
 * @returns {import("../../contracts.js").SprintGrade[]}
 */
function allFailed(criteria, feedback) {
  return criteria.map((criterion) => ({
    criterionId: idOf(criterion),
    passed: false,
    score: 0,
    feedback,
  }));
}

/**
 * Settle one evaluation attempt: turn a run result + whatever the evaluator left
 * on disk into grades, a verdict and a feedback summary.
 *
 * - the evaluator run itself failed → everything fails, **regardless of any
 *   report file that happens to exist on disk** (stale files must never pass a sprint),
 * - the run succeeded but no usable report was written → everything fails,
 * - otherwise the report is graded deterministically.
 *
 * @param {import("../../contracts.js").SprintCriterion[]} criteria
 * @param {{ success?: boolean, result?: string, error?: string }|null} run Evaluator run result.
 * @param {any} report Parsed report JSON, or null when the evaluator wrote nothing usable.
 * @param {string} reportPath Absolute path the evaluator was supposed to write.
 * @returns {{ grades: import("../../contracts.js").SprintGrade[], overallPassed: boolean, feedbackSummary: string|null }}
 */
export function settleEvaluation(criteria, run, report, reportPath) {
  const list = Array.isArray(criteria) ? criteria : [];

  if (run?.success !== true) {
    return {
      grades: allFailed(list, "The evaluator run failed."),
      overallPassed: false,
      feedbackSummary: `The evaluator run failed${run?.error ? `: ${run.error}` : ""}`,
    };
  }

  if (!Array.isArray(report?.grades)) {
    return {
      grades: allFailed(list, "Evaluator did not write evaluation file."),
      overallPassed: false,
      feedbackSummary: `Evaluator did not write ${reportPath}. Ensure the evaluator uses the Write tool.`,
    };
  }

  const { grades, overallPassed } = gradeEvaluation(list, report);
  const feedbackSummary =
    typeof report.feedbackSummary === "string" && report.feedbackSummary ? report.feedbackSummary : null;
  return { grades, overallPassed, feedbackSummary };
}
