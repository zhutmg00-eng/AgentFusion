/**
 * AgentFusion aux services — public surface (docs/product-update/03-aux-model.md).
 *
 * Three features over one shared foundation:
 *   - title.js       自动标题 (AutoSessionTitle)
 *   - recap.js       会话回顾 (Session Recap)
 *   - reflection.js  任务复盘 (Task Reflection, default OFF)
 *   - budget.js      调用预算 (per-call caps + daily envelope)
 *   - scheduler.js   后台调度 (priority title > summary > reflection, concurrency 1)
 *   - generate.js    辅助模型适配 (explicitly chosen aux model, tool-less, or null)
 *
 * Translation is intentionally deferred (明确暂缓): this package exposes no
 * translation entry point, task or cache.
 *
 * Integration wiring (Wave 2, see the module docs for the full contracts):
 *   server.js — trigger points: user message saved → TitleService.onUserMessageSaved;
 *     turn ended → RecapService.onTurnEnded; user message arrived →
 *     RecapService.onUserMessageArrived; REAL UI session open →
 *     RecapService.onSessionOpened; task end events → ReflectionService.onTaskEnded;
 *     turn start/end → AuxScheduler.setMainBusy; session delete → cancel + guards;
 *     startup → TitleService.resumePending / settleInterrupted.
 *   store.js — aux state persistence: title source/revision/task, recap record,
 *     last_opened_at / last_auto_shown_recap_id, reflection task & candidate records
 *     (stored separately from kernel compaction and long-term memory; title writes
 *     must not change session ordering fields).
 *   settings — aux model selection (validated), feature toggles (recap on,
 *     reflection OFF by default), budgets (trial values), idle delay / display
 *     interval as tunable parameters.
 */
export {
  AUX_BUDGET_DEFAULTS,
  AUX_DAILY_COUNTS,
  AuxBudget,
  KEEP,
} from "./budget.js";

export {
  AUX_PRIORITY,
  MAIN_BUSY_POLICIES,
  PURPOSE_PRIORITY,
  AuxScheduler,
  priorityForPurpose,
} from "./scheduler.js";

export { AUX_MANAGED_REQUEST, createAuxGenerate } from "./generate.js";

export {
  MASK,
  TITLE_LIMITS,
  TITLE_SOURCE,
  TITLE_SYSTEM_PROMPT,
  TITLE_TASK_STATUS,
  TitleService,
  buildTitleRequest,
  canApplyAutoTitle,
  effectiveTitleText,
  isGreetingOnly,
  isTitleTaskResumable,
  localTitleForTurn,
  maskTitleInput,
  planTitleTrigger,
  sanitizeGeneratedTitle,
  titleLeaksSensitive,
  titleTextOf,
} from "./title.js";

export {
  RECAP_DEFAULTS,
  RECAP_SECTIONS,
  RECAP_SYSTEM_PROMPT,
  RecapService,
  analyzeTranscript,
  buildRecapInput,
  nextStepDraft,
  parseRecapOutput,
  recapIsStale,
  shouldAutoShowRecap,
  shouldGenerateRecap,
} from "./recap.js";

export {
  CANDIDATE_STATUS,
  REFLECTION_DEFAULTS,
  REFLECTION_STATUS,
  REFLECTION_SYSTEM_PROMPT,
  ReflectionService,
  isReflectionCandidate,
  parseReflectionOutput,
} from "./reflection.js";
