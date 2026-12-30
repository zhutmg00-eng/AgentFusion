/**
 * AgentFusion aux services — task reflection (任务复盘)
 * (docs/product-update/03-aux-model.md §03/04 复盘).
 *
 * Reflection is DEFAULT OFF and only processes COMPLEX tasks that ended with
 * EVIDENCE: enough tool activity (or steps/deliverables) to be "complex", and
 * at least one tool success / real artifact / recorded verification as proof.
 * "没有证据就跳过" — no evidence, no reflection, no model call.
 *
 * A finished reflection is a CANDIDATE holding exactly three fields — 问题
 * (problem), 证据 (evidence), 改进建议 (improvement) — plus the refs it cites.
 * It becomes a long-term memory or skill proposal ONLY after the user
 * confirms it (`confirmCandidate`); dismissing drops it. Nothing here edits
 * the memory or skill stores directly — that happens through the injected
 * proposals adapter.
 *
 * At most ONE reflection per task ("复杂任务明确结束后至多一次"): a persisted
 * task record blocks re-runs, so retries/restarts never double-bill.
 *
 * Adapter contracts (integration TODO — store.js/server.js, Wave 2):
 *   getTaskReflection(sessionId, taskId) →
 *       { status: "queued"|"running"|"done"|"failed"|"skipped" } | null
 *   saveTaskReflection(sessionId, taskId, patch) → record | null
 *   getReflectionCandidate(candidateId) → candidate | null
 *   saveReflectionCandidate(candidate) → candidate | null     // upsert by id
 *   proposals.submit({ kind: "memory"|"skill", title, content, evidence, sourceTaskId })
 *     → { id } | throws
 */
import { AUX_PURPOSES } from "../kernel/model/gateway.js";
import { AuxBudget } from "./budget.js";
import { AuxScheduler } from "./scheduler.js";

/** Trial values of the reflection feature. */
export const REFLECTION_DEFAULTS = Object.freeze({
  /** Complexity heuristics — a task is complex when ANY holds. */
  minToolCalls: 6,
  minSteps: 5,
  minDeliverables: 2,
  maxCards: 3,
});

/** Lifecycle of a task's once-only reflection attempt. */
export const REFLECTION_STATUS = Object.freeze({
  QUEUED: "queued",
  RUNNING: "running",
  DONE: "done",
  FAILED: "failed",
  SKIPPED: "skipped",
});

/** Status of a reflection candidate (等待用户确认). */
export const CANDIDATE_STATUS = Object.freeze({
  PENDING: "pending_confirmation",
  CONFIRMED: "confirmed",
  DISMISSED: "dismissed",
});

/**
 * Candidate gate — pure. A task qualifies only when it clearly ENDED, was
 * COMPLEX and left EVIDENCE behind.
 * @param {Object} task
 * @param {boolean} task.ended                     True only when the task reached a terminal state.
 * @param {string} [task.status]                   Terminal status ("completed"|"failed"|"cancelled"…).
 * @param {number} [task.toolCalls]                Tool calls executed.
 * @param {number} [task.steps]                    Model steps consumed.
 * @param {number} [task.deliverables]             Deliverables produced.
 * @param {{toolSuccess?: number, artifacts?: number|any[], verifications?: number}} [task.evidence]
 * @param {Partial<typeof REFLECTION_DEFAULTS>} [config]
 * @returns {{candidate: boolean, reason: "not_ended"|"not_complex"|"no_evidence"|"ok", complex?: boolean}}
 */
export function isReflectionCandidate(task, config = REFLECTION_DEFAULTS) {
  if (!task || typeof task !== "object" || !task.ended) return { candidate: false, reason: "not_ended" };
  const toolCalls = Math.max(0, Number(task.toolCalls) || 0);
  const steps = Math.max(0, Number(task.steps) || 0);
  const deliverables = Math.max(0, Number(task.deliverables) || 0);
  const complex = toolCalls >= (Number(config.minToolCalls) || REFLECTION_DEFAULTS.minToolCalls)
    || steps >= (Number(config.minSteps) || REFLECTION_DEFAULTS.minSteps)
    || deliverables >= (Number(config.minDeliverables) || REFLECTION_DEFAULTS.minDeliverables);
  if (!complex) return { candidate: false, reason: "not_complex", complex };
  const artifacts = Array.isArray(task.evidence?.artifacts)
    ? task.evidence.artifacts.length
    : Math.max(0, Number(task.evidence?.artifacts) || 0);
  const evidenceCount = Math.max(0, Number(task.evidence?.toolSuccess) || 0)
    + artifacts
    + Math.max(0, Number(task.evidence?.verifications) || 0);
  if (evidenceCount <= 0) return { candidate: false, reason: "no_evidence", complex };
  return { candidate: true, reason: "ok", complex };
}

/** System prompt of the reflection call — only 问题/证据/改进建议. */
export const REFLECTION_SYSTEM_PROMPT = [
  "你是任务复盘助手。根据任务记录提炼一条可复用的经验，只处理有证据的内容。",
  "输出一个 JSON 对象（不要代码围栏、不要额外说明），结构如下：",
  '{"问题":"一句描述遇到的关键问题或有效做法","证据":"记录中支撑该结论的事实（工具结果/产物/验证结论，带消息 seq 或产物名）","改进建议":"一句可执行的改进建议"}',
  "规则：",
  "- 只依据记录中真实发生的内容，不编造；无法核实的内容不要写入证据。",
  "- 保留用户的语言与关键名词；三个字段都必须非空，缺一不可。",
  "- 记录中没有可用的证据时，输出空对象 {}。",
].join("\n");

/** First "{…}" JSON blob of a raw answer. */
function extractJson(raw) {
  const text = String(raw ?? "").replace(/```[a-zA-Z]*\s*/g, "").replace(/```/g, "");
  const start = text.indexOf("{");
  const end = text.lastIndexOf("}");
  if (start < 0 || end <= start) return null;
  return text.slice(start, end + 1);
}

/**
 * Parse & validate the reflection output: exactly 问题/证据/改进建议, all
 * three non-empty. An empty object or missing evidence means "skip" — the
 * previous state stands and nothing is stored.
 * @param {string} raw
 * @returns {{ok: true, problem: string, evidence: string, improvement: string}
 *          |{ok: false, reason: "not_string"|"invalid_json"|"empty"|"missing_evidence"}}
 */
export function parseReflectionOutput(raw) {
  if (typeof raw !== "string") return { ok: false, reason: "not_string" };
  const json = extractJson(raw);
  if (!json) return { ok: false, reason: "invalid_json" };
  let parsed;
  try {
    parsed = JSON.parse(json);
  } catch {
    return { ok: false, reason: "invalid_json" };
  }
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return { ok: false, reason: "invalid_json" };
  const keys = Object.keys(parsed);
  if (!keys.length) return { ok: false, reason: "empty" };
  const pick = (...names) => {
    for (const name of names) {
      const value = parsed[name];
      if (typeof value === "string" && value.trim()) return value.trim();
    }
    return "";
  };
  const problem = pick("问题", "problem");
  const evidence = pick("证据", "evidence");
  const improvement = pick("改进建议", "建议", "improvement", "suggestion");
  if (!problem || !improvement) return { ok: false, reason: "empty" };
  if (!evidence) return { ok: false, reason: "missing_evidence" };
  return { ok: true, problem, evidence, improvement };
}

/* -------------------------------------------------------------- service */

/**
 * Orchestrates task reflections. `enabled` is read LIVE (a function) so
 * turning the feature off mid-run stops new tasks; the write-back guards
 * reject the results of anything that still finishes.
 */
export class ReflectionService {
  /**
   * @param {Object} options
   * @param {Object} options.store               Task/candidate persistence (module doc).
   * @param {Object} [options.proposals]         { submit({kind, title, content, evidence, sourceTaskId}) } — required for confirm.
   * @param {Function|null} [options.generate]   Aux generate adapter — null = 未配置辅助模型.
   * @param {Function} [options.enabled]         Live setting read; DEFAULT OFF.
   * @param {AuxScheduler} [options.scheduler]
   * @param {AuxBudget} [options.budget]
   * @param {() => number} [options.now]
   * @param {Partial<typeof REFLECTION_DEFAULTS>} [options.config]
   */
  constructor({
    store,
    proposals = null,
    generate = null,
    enabled = () => false,
    scheduler = null,
    budget = null,
    now = () => Date.now(),
    config = {},
  } = {}) {
    if (
      !store
      || typeof store.getTaskReflection !== "function"
      || typeof store.saveTaskReflection !== "function"
      || typeof store.getReflectionCandidate !== "function"
      || typeof store.saveReflectionCandidate !== "function"
    ) {
      throw new TypeError("ReflectionService 需要 getTaskReflection/saveTaskReflection/getReflectionCandidate/saveReflectionCandidate 的 store 适配器");
    }
    this.store = store;
    this.proposals = proposals && typeof proposals.submit === "function" ? proposals : null;
    this.generate = typeof generate === "function" ? generate : null;
    this.enabled = typeof enabled === "function" ? enabled : () => Boolean(enabled);
    this.scheduler = scheduler ?? new AuxScheduler();
    this.budget = budget ?? new AuxBudget();
    this.now = typeof now === "function" ? now : () => Date.now();
    this.config = { ...REFLECTION_DEFAULTS, ...config };
  }

  /** Scheduler task id of a task's reflection. */
  taskIdOf(sessionId, taskId) {
    return `reflection:${sessionId}:${taskId}`;
  }

  /**
   * A task clearly ended. Queues the at-most-once reflection when the feature
   * is on, the task is complex and evidence exists.
   * @param {{sessionId: string, taskId: string, task: Object, transcript?: string}} input
   * @returns {Promise<{action: "skipped"|"queued", reason: string}>}
   */
  async onTaskEnded({ sessionId, taskId, task, transcript = "" }) {
    if (!this.enabled()) return { action: "skipped", reason: "disabled" };
    const gate = isReflectionCandidate(task, this.config);
    if (!gate.candidate) return { action: "skipped", reason: gate.reason };
    const existing = this.store.getTaskReflection(sessionId, taskId);
    if (existing) {
      // At most once per task — ANY record (queued/running/done/failed/skipped)
      // blocks reruns, so a replayed end-event or a restart never double-bills.
      return { action: "skipped", reason: "already_attempted" };
    }
    const saved = this.store.saveTaskReflection(sessionId, taskId, {
      status: REFLECTION_STATUS.QUEUED,
      queuedAt: this.now(),
    });
    if (!saved) return { action: "skipped", reason: "missing_session" };
    if (!this.generate) {
      this.store.saveTaskReflection(sessionId, taskId, { status: REFLECTION_STATUS.FAILED, reason: "aux_model_not_configured" });
      return { action: "skipped", reason: "aux_model_not_configured" };
    }
    this.scheduler.enqueue({
      taskId: this.taskIdOf(sessionId, taskId),
      sessionId,
      purpose: AUX_PURPOSES.REFLECTION,
      run: ({ signal }) => this._runReflection({ sessionId, taskId, task, transcript, signal }),
    });
    return { action: "queued", reason: "ok" };
  }

  /**
   * The one reflection call of a task. Consume-on-start like the title: the
   * task record is RUNNING before the model is called.
   */
  async _runReflection({ sessionId, taskId, task, transcript, signal }) {
    const record = this.store.getTaskReflection(sessionId, taskId);
    if (!record || record.status !== REFLECTION_STATUS.QUEUED) return { ok: false, reason: "not_queued" };
    const running = this.store.saveTaskReflection(sessionId, taskId, { status: REFLECTION_STATUS.RUNNING, startedAt: this.now() });
    if (!running) return { ok: false, reason: "missing_session" };
    const fail = (reason) => {
      const current = this.store.getTaskReflection(sessionId, taskId);
      if (current && current.status === REFLECTION_STATUS.RUNNING) {
        this.store.saveTaskReflection(sessionId, taskId, { status: REFLECTION_STATUS.FAILED, reason, failedAt: this.now() });
      }
      return { ok: false, reason };
    };
    if (!this.enabled()) return fail("disabled");
    if (!this.generate) return fail("aux_model_not_configured");

    const userContent = this._renderTaskRecord(task, transcript);
    const planned = this.budget.planRequest(AUX_PURPOSES.REFLECTION, { system: REFLECTION_SYSTEM_PROMPT, userContent });
    if (!planned.fits) return fail("budget");
    const estimate = { estimatedInput: planned.estimatedInputTokens };
    const reservation = typeof this.budget.reserve === "function"
      ? this.budget.reserve(AUX_PURPOSES.REFLECTION, estimate)
      : (this.budget.canAfford(AUX_PURPOSES.REFLECTION, estimate).ok
        ? { ok: true, settle: (u) => this.budget.record(AUX_PURPOSES.REFLECTION, u), release: () => {} }
        : { ok: false, reason: "budget" });
    if (!reservation.ok) return fail("budget");

    /** @type {{ok: boolean, text?: string, stopReason?: string|null, usage?: any}} */
    let result;
    try {
      result = await this.generate({
        purpose: AUX_PURPOSES.REFLECTION,
        system: planned.system,
        userContent: planned.userContent,
        maxOutputTokens: planned.maxOutputTokens,
        ...(signal ? { signal } : {}),
      });
    } catch (err) {
      reservation.settle(null);
      return fail(signal?.aborted ? "aborted" : `model_error:${String(err?.message || err)}`);
    }
    reservation.settle(result?.usage ?? null);
    if (signal?.aborted) return fail("aborted");
    if (!result?.ok) return fail(`model_error:${result?.error || "unknown"}`);
    if (result.stopReason && result.stopReason !== "stop") return fail(`incomplete:${result.stopReason}`);
    const parsed = parseReflectionOutput(result.text);
    if (!parsed.ok) {
      // "没有证据就跳过" — nothing is stored, the attempt is consumed.
      return fail(`reflection_${parsed.reason}`);
    }

    // Write-back guards: session & feature still there.
    const latest = this.store.getTaskReflection(sessionId, taskId);
    if (!latest) return { ok: false, reason: "missing_session" };
    if (!this.enabled()) return fail("disabled");
    const candidate = {
      id: `reflection_${sessionId}_${taskId}`,
      sessionId,
      taskId,
      status: CANDIDATE_STATUS.PENDING,
      problem: parsed.problem,
      evidence: parsed.evidence,
      improvement: parsed.improvement,
      createdAt: this.now(),
    };
    const savedCandidate = this.store.saveReflectionCandidate(candidate);
    if (!savedCandidate) return { ok: false, reason: "missing_session" };
    this.store.saveTaskReflection(sessionId, taskId, { status: REFLECTION_STATUS.DONE, candidateId: candidate.id, doneAt: this.now() });
    return { ok: true, candidate };
  }

  /** Bounded text rendering of a task record for the model. */
  _renderTaskRecord(task, transcript) {
    const lines = [
      `[任务] ${String(task?.description ?? task?.prompt ?? "").slice(0, 200)}`,
      `[状态] ${String(task?.status ?? "completed")}`,
      `[工具调用] ${Math.max(0, Number(task?.toolCalls) || 0)} 次，成功 ${Math.max(0, Number(task?.evidence?.toolSuccess) || 0)} 次`,
      `[步骤] ${Math.max(0, Number(task?.steps) || 0)}`,
      Array.isArray(task?.evidence?.artifacts) && task.evidence.artifacts.length
        ? `[产物] ${task.evidence.artifacts.map((artifact) => `${artifact?.name ?? artifact?.id ?? "?"}(${artifact?.version ?? "?"})`).join("、")}`
        : "",
      Math.max(0, Number(task?.evidence?.verifications) || 0) > 0 ? `[验证记录] ${task.evidence.verifications} 条` : "",
    ].filter(Boolean);
    const clip = String(transcript ?? "").slice(0, 4000);
    if (clip.trim()) lines.push(`[关键记录]\n${clip}`);
    return lines.join("\n");
  }

  /**
   * The user confirmed a candidate: it becomes a memory or skill PROPOSAL
   * through the injected proposals adapter — never silently.
   * @param {{candidateId: string, as?: "memory"|"skill"}} input
   * @returns {Promise<{ok: boolean, reason?: string, proposalId?: any}>}
   */
  async confirmCandidate({ candidateId, as = "memory" }) {
    const candidate = this.store.getReflectionCandidate(candidateId);
    if (!candidate) return { ok: false, reason: "missing_candidate" };
    if (candidate.status === CANDIDATE_STATUS.DISMISSED) return { ok: false, reason: "dismissed" };
    if (candidate.status === CANDIDATE_STATUS.CONFIRMED) return { ok: false, reason: "already_confirmed" };
    if (!this.proposals) return { ok: false, reason: "no_proposals_adapter" };
    const kind = as === "skill" ? "skill" : "memory";
    let proposalId;
    try {
      const submitted = await this.proposals.submit({
        kind,
        title: candidate.problem.slice(0, 80),
        content: `${candidate.improvement}（证据：${candidate.evidence}）`,
        evidence: candidate.evidence,
        sourceTaskId: candidate.taskId,
        sessionId: candidate.sessionId,
      });
      proposalId = submitted?.id ?? null;
    } catch (err) {
      return { ok: false, reason: `submit_failed:${String(err?.message || err)}` };
    }
    this.store.saveReflectionCandidate({ ...candidate, status: CANDIDATE_STATUS.CONFIRMED, confirmedAs: kind, confirmedAt: this.now() });
    return { ok: true, proposalId };
  }

  /**
   * The user dismissed a candidate — it is dropped without ever reaching the
   * memory/skill stores.
   */
  dismissCandidate({ candidateId }) {
    const candidate = this.store.getReflectionCandidate(candidateId);
    if (!candidate) return { ok: false, reason: "missing_candidate" };
    this.store.saveReflectionCandidate({ ...candidate, status: CANDIDATE_STATUS.DISMISSED, dismissedAt: this.now() });
    return { ok: true };
  }
}
