/**
 * AgentFusion aux services — automatic session titles
 * (docs/product-update/03-aux-model.md §02 标题生成).
 *
 * Trigger policy (pure, offline-testable):
 *  - The title task starts when the FIRST text-bearing user message is
 *    successfully saved — queued asynchronously, independent of the main
 *    model's reply, and at most ONCE per session (a persisted task record
 *    blocks re-triggers, so resend/restart never double-bills).
 *  - Attachment-only rounds make ZERO model calls and show a local placeholder
 *    ("已添加 N 份资料"); the first effective text then triggers once, unless
 *    the user named the session manually in between.
 *  - Greeting-only / emoji-only input gets a local short title and does NOT
 *    consume the once-per-session attempt; the first concrete goal does.
 *  - A pasted long text is named from a limited excerpt of the ORIGINAL text,
 *    never from the temp file name ("长文本.md").
 *
 * Writing rules: the model prompt keeps the user's language, project names and
 * technical terms ("对象＋动作", 中文 8～18 字, no greetings/quotes/prefixes);
 * `maskTitleInput()` strips credentials, full private paths and account
 * identifiers BEFORE anything is sent; `sanitizeGeneratedTitle()` rejects
 * empty/too-long/non-compliant output so the local title survives.
 *
 * Late-result protection: the session records the title source, a revision
 * counter and the trigger message seq. Manual/API naming locks immediately;
 * a write-back requires the session to exist, the revision to be unchanged
 * and the source to still be the automatic placeholder.
 *
 * Store adapter contract (integration TODO — store.js/server.js, Wave 2):
 *   getTitleState(sessionId) → {
 *     exists: boolean,                       // false / null-return = session deleted
 *     title: string,
 *     titleSource: "auto"|"manual"|"api",
 *     titleRevision: number,
 *     titleTask: null | { status: "queued"|"running"|"done"|"failed"|"skipped",
 *                         triggerSeq: number, baseRevision: number,
 *                         excerpt: string, reason?: string, updatedAt: number },
 *   } | null
 *   compareAndSaveTitle(sessionId, { expectRevision, title?, titleSource?, titleTask? }) →
 *       { ok: true, state } | { ok: false, reason: "missing_session"|"revision_mismatch" }
 *   Title writes must NOT touch last_message_at/updated_at ordering fields.
 */
import { AUX_PURPOSES } from "../kernel/model/gateway.js";
import { AuxBudget } from "./budget.js";
import { AuxScheduler } from "./scheduler.js";

/** Where a session title came from. Manual/API/Legacy are LOCKED — auto results never overwrite them. */
export const TITLE_SOURCE = Object.freeze({ AUTO: "auto", MANUAL: "manual", API: "api", LEGACY: "legacy" });

/** Lifecycle of the once-per-session title attempt. */
export const TITLE_TASK_STATUS = Object.freeze({
  QUEUED: "queued",
  RUNNING: "running",
  DONE: "done",
  FAILED: "failed",
  SKIPPED: "skipped",
});

/** Hard limits of the title pipeline. */
export const TITLE_LIMITS = Object.freeze({
  /** Cap of the local short title (aligned with server's first-sentence fallback). */
  localChars: 44,
  /** Hard cap on the excerpt of the original text before token clamping. */
  inputExcerptChars: 480,
  /** Hard cap of an ACCEPTED generated title (beyond the 8~18 字 guideline). */
  maxTitleChars: 32,
  /** Cap of a manual/API title (server's body.title cap). */
  maxNameChars: 80,
});

/** Mask markers used for credentials / paths / accounts. */
export const MASK = Object.freeze({
  SECRET: "[已屏蔽]",
  PATH: "[路径]",
  ACCOUNT: "[账号]",
});

/* ------------------------------------------------------------- greetings */

const GREETING_PATTERN = /^(?:你好|您好|你们好|大家好|嗨|哈喽|hello|hi|hey|yo|在吗|在么|早|早上好|上午好|中午好|下午好|晚上好|晚安|good\s*(?:morning|afternoon|evening)|greetings|thanks|thank\s*you|谢谢|多谢|ok|okay|好的|嗯|哦|test|测试一下)[~～!！.。?？，,\s]*$/i;

/** Strip emoji / whitespace / punctuation — what is left is the "real" content. */
function stripDecorations(text) {
  return String(text ?? "")
    .replace(/[\p{Extended_Pictographic}\p{Emoji_Component}]/gu, "")
    .replace(/[\s\p{P}\p{S}]/gu, "");
}

/**
 * True when the whole message is a greeting / pleasantries / emoji-only
 * ("你好"、纯表情、寒暄) — such input never triggers a model naming.
 * @param {string} text
 * @returns {boolean}
 */
export function isGreetingOnly(text) {
  const raw = String(text ?? "").trim();
  if (!raw) return true;
  const bare = stripDecorations(raw);
  if (!bare) return true; // emoji / punctuation only
  return GREETING_PATTERN.test(raw) || GREETING_PATTERN.test(bare);
}

/* ------------------------------------------------------- turn normalisation */

/**
 * A saved user turn, normalised by the integration layer (server.js):
 * @typedef {Object} TitleTurn
 * @property {number} seq                       Message sequence number of the saved user message.
 * @property {string} [text]                    The typed text ("" when attachment-only).
 * @property {string} [pastedText]              The ORIGINAL pasted long text when the paste was
 *                                              converted into a temp markdown file — naming must
 *                                              use this, never the file name.
 * @property {string[]} [attachmentNames]       Attached file names (temp paste files excluded).
 */

/**
 * The text a title may be derived from. A typed, concrete text always wins
 * ("附带文件并写了『找出预算超支项』→ 使用用户文字命名，忽略附件正文");
 * without one, a pasted long text IS the user input and is used directly
 * ("若长文自身为用户输入，从原始文本提取有限片段" — never the temp file name);
 * a bare greeting falls through as greeting.
 * @param {TitleTurn} turn
 * @returns {string}
 */
export function titleTextOf(turn) {
  const typed = typeof turn?.text === "string" ? turn.text.trim() : "";
  if (typed && !isGreetingOnly(typed)) return typed;
  const pasted = typeof turn?.pastedText === "string" ? turn.pastedText.trim() : "";
  if (pasted) return pasted;
  return typed;
}

/**
 * The effective (concrete) naming text of a turn, "" when the turn carries no
 * naming signal (empty, greeting-only or emoji-only).
 * @param {TitleTurn} turn
 * @returns {string}
 */
export function effectiveTitleText(turn) {
  const text = titleTextOf(turn);
  if (!text) return "";
  return isGreetingOnly(text) ? "" : text;
}

/** First sentence / line of a text, collapsed to one line. */
function firstSentence(text) {
  const raw = String(text ?? "");
  const line = raw.split(/\r?\n/, 1)[0] ?? "";
  const sentence = line.split(/[。！？!?]|\.(?=\s|$)/, 1)[0] ?? "";
  return (sentence || line).replace(/\s+/g, " ").trim();
}

/**
 * The local short title of a turn (zero model calls):
 * attachment-only → "已添加 N 份资料"; otherwise the first sentence of the
 * naming text capped at TITLE_LIMITS.localChars. Returns "" when nothing
 * usable is in the turn.
 * @param {TitleTurn} turn
 * @returns {string}
 */
export function localTitleForTurn(turn) {
  const names = Array.isArray(turn?.attachmentNames) ? turn.attachmentNames.filter(Boolean) : [];
  const text = titleTextOf(turn);
  if (!text) {
    return names.length ? `已添加 ${names.length} 份资料` : "";
  }
  const head = firstSentence(text);
  if (!head) return "";
  return Array.from(head).slice(0, TITLE_LIMITS.localChars).join("");
}

/* ------------------------------------------------------------- masking */

const SECRET_PATTERNS = [
  /\b(?:sk|rk|pk|gsk)-[A-Za-z0-9_-]{16,}\b/g,          // OpenAI/Anthropic-style keys
  /\bAKIA[0-9A-Z]{16}\b/g,                             // AWS access keys
  /\bgh[pousr]_[A-Za-z0-9]{20,}\b/g,                   // GitHub tokens
  /\bxox[baprs]-[A-Za-z0-9-]{10,}\b/g,                 // Slack tokens
  /\bBearer\s+[A-Za-z0-9._-]{16,}/gi,                  // bearer headers
  /\b[A-Fa-f0-9]{32,}\b/g,                             // long hex secrets/hashes
  /\b[A-Za-z0-9+/]{40,}={0,2}\b/g,                     // base64 blobs
];
const LABELED_SECRET = /((?:api[_-]?key|apikey|secret|token|password|passwd|access[_-]?key|密钥|密码|口令|凭证)\s*[:：=]\s*)(\S+)/gi;
const PRIVATE_PATH = /(?:[A-Za-z]:[\\/](?:Users|Documents and Settings)[\\/][^\s"'，。；]+|\/(?:home|Users)\/[^\s"'，。；]+)/g;
const EMAIL = /\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b/g;
const PHONE = /(?:\+?\d{1,3}[-\s]?)?1[3-9]\d{9}(?!\d)/g;

/**
 * Mask credentials, complete private paths and account identifiers in text
 * that is about to be sent to the aux model ("发送前屏蔽").
 * @param {string} text
 * @returns {string}
 */
export function maskTitleInput(text) {
  let out = String(text ?? "");
  for (const pattern of SECRET_PATTERNS) out = out.replace(pattern, MASK.SECRET);
  out = out.replace(LABELED_SECRET, (_all, label) => `${label}${MASK.SECRET}`);
  out = out.replace(PRIVATE_PATH, MASK.PATH);
  out = out.replace(EMAIL, MASK.ACCOUNT);
  out = out.replace(PHONE, MASK.ACCOUNT);
  return out;
}

/**
 * True when a (generated) title still carries material that must never be
 * displayed: secrets, private paths, account identifiers.
 * @param {string} title
 * @returns {boolean}
 */
export function titleLeaksSensitive(title) {
  const text = String(title ?? "");
  if (!text) return false;
  const leaks = (pattern) => {
    pattern.lastIndex = 0; // /g/ regexes are stateful across .test() calls
    return pattern.test(text);
  };
  return SECRET_PATTERNS.some(leaks) || leaks(PRIVATE_PATH) || leaks(EMAIL) || /\b1[3-9]\d{9}\b/.test(text);
}

/* ------------------------------------------------------- prompt & sanitize */

/** System prompt of the title call — the writing rules of §02. */
export const TITLE_SYSTEM_PROMPT = [
  "你是会话标题生成器。根据用户消息为这段对话起一个简短标题。",
  "规则：",
  "- 保留用户使用的语言、项目名和技术名词，不要翻译。",
  "- 用「对象＋动作」表达，中文通常 8～18 字，英文不超过 6 个单词。",
  "- 去除寒暄、引号和解释性前缀（如「标题：」「这是一个关于…的请求」）。",
  "- 屏蔽输出中可能出现的密钥、完整路径和账号信息。",
  "- 只输出标题本身，一行，不要任何解释、前缀、引号或结尾标点。",
].join("\n");

/**
 * Build the (unclamped) title request from a turn: a limited excerpt of the
 * ORIGINAL naming text, masked before sending. File names are never used.
 * @param {TitleTurn} turn
 * @returns {{system: string, userContent: string}}
 */
export function buildTitleRequest(turn) {
  const text = titleTextOf(turn);
  const excerpt = Array.from(text).slice(0, TITLE_LIMITS.inputExcerptChars).join("");
  return { system: TITLE_SYSTEM_PROMPT, userContent: maskTitleInput(excerpt) };
}

/**
 * Code-side guard for a generated title (§02: 输出过长、为空或不合规时保留本地标题).
 * Takes the first line, strips wrapping quotes and "标题：" style labels and
 * decorative punctuation, then validates. NEVER invents a replacement.
 * @param {string} raw
 * @returns {{ok: true, title: string}|{ok: false, reason: "not_string"|"empty"|"too_long"|"no_words"|"sensitive"}}
 */
export function sanitizeGeneratedTitle(raw) {
  if (typeof raw !== "string") return { ok: false, reason: "not_string" };
  let text = raw.trim();
  text = (text.split(/\r?\n/, 1)[0] ?? "").trim();
  text = text.replace(/^(?:标题|题目|title|subject)\s*[:：]\s*/i, "");
  text = text.replace(/^[\s「『"'“”‘’]+/, "").replace(/[\s」』"'“”‘’]+$/, "");
  text = text.replace(/^[\s·—\-–:：、，。！？!?…]+/, "").replace(/[\s·—\-–:：、，。！？!?…]+$/, "");
  if (!text) return { ok: false, reason: "empty" };
  if (Array.from(text).length > TITLE_LIMITS.maxTitleChars) return { ok: false, reason: "too_long" };
  if (!/[\p{L}\p{N}]/u.test(text)) return { ok: false, reason: "no_words" };
  if (titleLeaksSensitive(text)) return { ok: false, reason: "sensitive" };
  return { ok: true, title: text };
}

/* ------------------------------------------------------------ write-back */

/**
 * Guard of an automatic write-back (§02 防止迟到的结果覆盖用户操作):
 * the session must exist, the revision must be unchanged and the source must
 * still be the automatic placeholder.
 * @param {any} state                    Current title state (getTitleState result).
 * @param {{baseRevision: number}} attempt
 * @returns {{ok: boolean, reason?: "missing_session"|"locked"|"revision_mismatch"}}
 */
export function canApplyAutoTitle(state, { baseRevision }) {
  if (!state || state.exists === false) return { ok: false, reason: "missing_session" };
  if (state.titleSource !== TITLE_SOURCE.AUTO) return { ok: false, reason: "locked" };
  if (Number(state.titleRevision) !== Number(baseRevision)) return { ok: false, reason: "revision_mismatch" };
  return { ok: true };
}

const ATTACHMENT_PLACEHOLDER_PATTERN = /^\s*已添加\s+\d+\s+份资料\s*$/;

function isAttachmentPlaceholder(title) {
  return ATTACHMENT_PLACEHOLDER_PATTERN.test(String(title ?? ""));
}

/**
 * Trigger decision for a saved user turn — the pure core of the service.
 * @param {any} state          Current title state (null = session deleted).
 * @param {TitleTurn} turn
 * @returns {{action: "none", reason: string}
 *          |{action: "local_only", localTitle: string, reason?: string}
 *          |{action: "generate", localTitle: string, triggerSeq: number, baseRevision: number}}
 */
export function planTitleTrigger(state, turn) {
  if (!state || state.exists === false) return { action: "none", reason: "missing_session" };
  if (state.titleSource !== TITLE_SOURCE.AUTO) {
    return { action: "none", reason: "locked" };
  }
  // Once per session, restart-safe: ANY task record blocks further attempts,
  // so a resend or a restart never triggers (or bills) a second naming.
  if (state.titleTask) return { action: "none", reason: "already_attempted" };
  const effective = effectiveTitleText(turn);
  const localTitle = localTitleForTurn(turn);
  // BUG-08 兜底保护：已错误迁移成 title_source='auto'、无 titleTask 的历史会话，若已有早于本轮的消息
  // 且非空标题不是问候/纯附件占位也不是本轮首句占位，则视为来源不明的历史标题，禁止自动覆盖。
  const existingTitle = String(state.title ?? "").trim();
  const turnSeq = Number(turn?.seq) || 0;
  const firstSeq = state.firstMessageSeq === null || state.firstMessageSeq === undefined ? null : Number(state.firstMessageSeq);
  if (
    existingTitle
    && !isAttachmentPlaceholder(existingTitle)
    && !isGreetingOnly(existingTitle)
    && Number.isFinite(firstSeq) && firstSeq > 0 && turnSeq > firstSeq
    && existingTitle !== localTitle
  ) {
    return { action: "none", reason: "legacy_title_protected" };
  }
  if (!effective) {
    if (!localTitle) return { action: "none", reason: "no_text" };
    // Attachment-only ("已添加 N 份资料") or greeting-only round: local
    // placeholder, ZERO model calls, the attempt is NOT consumed.
    return {
      action: "local_only",
      localTitle,
      reason: titleTextOf(turn) ? "greeting_only" : "attachment_only",
    };
  }
  return {
    action: "generate",
    localTitle: localTitle || effective.slice(0, TITLE_LIMITS.localChars),
    triggerSeq: turnSeq,
    baseRevision: Number(state.titleRevision) || 0,
  };
}

/**
 * True when a persisted task may be re-enqueued after a restart:
 * - Only QUEUED tasks that were explicitly authorized when an aux model WAS
 *   configured (`authorized === true`) may resume; legacy/unconfigured queued
 *   records without `authorized === true` are refused (BUG-03).
 * - When `currentAuth` is supplied, modelId / provider / gatewayUrl recorded on
 *   the task must still match the active aux configuration.
 * - A RUNNING task was already in flight when the process died — re-running it
 *   would bill twice.
 * @param {any} task
 * @param {{modelId?: string, provider?: string, gatewayUrl?: string}|null} [currentAuth]
 * @returns {boolean}
 */
export function isTitleTaskResumable(task, currentAuth = null) {
  if (!task || task.status !== TITLE_TASK_STATUS.QUEUED) return false;
  if (task.authorized !== true) return false;
  if (currentAuth && typeof currentAuth === "object") {
    if (task.modelId && currentAuth.modelId !== undefined && task.modelId !== currentAuth.modelId) return false;
    if (task.provider && currentAuth.provider !== undefined && task.provider !== currentAuth.provider) return false;
    if (task.gatewayUrl && currentAuth.gatewayUrl !== undefined && task.gatewayUrl !== currentAuth.gatewayUrl) return false;
  }
  return true;
}

/* -------------------------------------------------------------- service */

/**
 * Orchestrates one session's title: local placeholders, the once-per-session
 * model attempt, and the guarded write-back. All model traffic goes through
 * the injected `generate` adapter (null → local fallback, zero calls); the
 * store adapter is synchronous so every read-check-write step is atomic on
 * the event loop.
 */
export class TitleService {
  /**
   * @param {Object} options
   * @param {Object} options.store                 getTitleState / compareAndSaveTitle (see module doc).
   * @param {Function|null} [options.generate]     Aux generate adapter (createAuxGenerate) — null = 未配置辅助模型.
   * @param {AuxScheduler} [options.scheduler]     Defaults to a fresh 1-slot scheduler.
   * @param {AuxBudget} [options.budget]           Defaults to a fresh trial budget.
   * @param {() => number} [options.now]
   */
  constructor({ store, generate = null, scheduler = null, budget = null, now = () => Date.now(), getAuth = null } = {}) {
    if (!store || typeof store.getTitleState !== "function" || typeof store.compareAndSaveTitle !== "function") {
      throw new TypeError("TitleService 需要 getTitleState()/compareAndSaveTitle() 的 store 适配器");
    }
    this.store = store;
    this.generate = typeof generate === "function" ? generate : null;
    this.scheduler = scheduler ?? new AuxScheduler();
    this.budget = budget ?? new AuxBudget();
    this.now = typeof now === "function" ? now : () => Date.now();
    this.getAuth = typeof getAuth === "function" ? getAuth : null;
  }

  _currentAuth() {
    if (!this.getAuth) return null;
    try {
      const a = this.getAuth();
      return a && typeof a === "object" ? a : null;
    } catch {
      return null;
    }
  }

  /** Scheduler task id of a session's title attempt. */
  taskIdOf(sessionId) {
    return `title:${sessionId}`;
  }

  /**
   * A user message was successfully saved. Applies the trigger policy, writes
   * the local placeholder and (when warranted) queues the one model call.
   * @param {{sessionId: string, turn: TitleTurn}} input
   * @returns {Promise<{action: "none"|"local_only"|"generate", localTitle?: string, taskId?: string, reason?: string}>}
   */
  async onUserMessageSaved({ sessionId, turn }) {
    const state = this.store.getTitleState(sessionId);
    const plan = planTitleTrigger(state, turn);
    if (plan.action === "none") return { action: "none", reason: plan.reason };
    if (plan.action === "local_only") {
      const written = this._writeLocalTitle(sessionId, state, plan.localTitle);
      return written
        ? { action: "local_only", localTitle: plan.localTitle, reason: plan.reason }
        : { action: "none", reason: "write_failed" };
    }
    // action === "generate": local placeholder first (shown immediately), then
    // the attempt record, then (ONLY when aux model is configured) the queued model call.
    const revised = this._writeLocalTitle(sessionId, state, plan.localTitle);
    const baseRevision = revised ? revised.titleRevision : Number(state.titleRevision) || 0;
    if (!this.generate) {
      // BUG-03：未配置辅助模型时绝不落库 status=queued，改为 skipped 防止后续配置/重启批量补跑历史会话。
      const skippedTask = {
        status: TITLE_TASK_STATUS.SKIPPED,
        triggerSeq: plan.triggerSeq,
        baseRevision,
        reason: "aux_model_not_configured",
        updatedAt: this.now(),
      };
      const saved = this._compareAndSave(sessionId, baseRevision, { titleTask: skippedTask });
      if (!saved.ok) return { action: "none", reason: saved.reason };
      return { action: "local_only", localTitle: plan.localTitle, reason: "aux_model_not_configured" };
    }
    const request = buildTitleRequest(turn);
    const planned = this.budget.planRequest(AUX_PURPOSES.TITLE, { system: request.system, userContent: request.userContent });
    const auth = this._currentAuth();
    const task = {
      status: planned.fits ? TITLE_TASK_STATUS.QUEUED : TITLE_TASK_STATUS.FAILED,
      authorized: planned.fits ? true : false,
      ...(auth?.modelId ? { modelId: String(auth.modelId) } : {}),
      ...(auth?.provider ? { provider: String(auth.provider) } : {}),
      ...(auth?.gatewayUrl ? { gatewayUrl: String(auth.gatewayUrl) } : {}),
      triggerSeq: plan.triggerSeq,
      baseRevision,
      excerpt: planned.userContent,
      reason: planned.fits ? undefined : planned.reason,
      updatedAt: this.now(),
    };
    const saved = this._compareAndSave(sessionId, baseRevision, { titleTask: task });
    if (!saved.ok) return { action: "none", reason: saved.reason };
    if (!planned.fits) return { action: "local_only", localTitle: plan.localTitle, reason: planned.reason };
    const taskId = this.taskIdOf(sessionId);
    this.scheduler.enqueue({
      taskId,
      sessionId,
      purpose: AUX_PURPOSES.TITLE,
      run: ({ signal }) => this._runGeneration({ sessionId, signal }),
    });
    return { action: "generate", localTitle: plan.localTitle, taskId };
  }

  /**
   * Write the local short title placeholder (source stays "auto"). Skipped
   * when the title is already exactly this placeholder — no revision noise.
   * @returns {any|null} the new state, or null when the CAS write failed
   */
  _writeLocalTitle(sessionId, state, localTitle) {
    if (!localTitle) return state ?? null;
    if (state && state.title === localTitle && state.titleSource === TITLE_SOURCE.AUTO) return state;
    const revision = Number(state?.titleRevision) || 0;
    const outcome = this._compareAndSave(sessionId, revision, {
      title: localTitle,
      titleSource: TITLE_SOURCE.AUTO,
    });
    return outcome.ok ? outcome.state : null;
  }

  /** Thin CAS wrapper normalising the store answer. */
  _compareAndSave(sessionId, expectRevision, patch) {
    try {
      const outcome = this.store.compareAndSaveTitle(sessionId, { expectRevision, ...patch });
      if (outcome && outcome.ok === true) return { ok: true, state: outcome.state };
      return { ok: false, reason: outcome?.reason || "cas_failed" };
    } catch {
      return { ok: false, reason: "cas_failed" };
    }
  }

  /**
   * Manual naming ("会话菜单 → 重命名") or an API-specified title: locks the
   * title IMMEDIATELY and cancels the pending attempt (queued and running —
   * the write-back guard would reject the late result anyway).
   * @param {{sessionId: string, title: string, source?: "manual"|"api"}} input
   * @returns {Promise<{ok: boolean, locked?: boolean, reason?: string, title?: string, revision?: number}>}
   */
  async setName({ sessionId, title, source = TITLE_SOURCE.MANUAL }) {
    const clean = String(title ?? "").trim();
    if (!clean) return { ok: false, reason: "empty_title" };
    if (Array.from(clean).length > TITLE_LIMITS.maxNameChars) return { ok: false, reason: "too_long" };
    const kind = source === TITLE_SOURCE.API ? TITLE_SOURCE.API : TITLE_SOURCE.MANUAL;
    const state = this.store.getTitleState(sessionId);
    if (!state || state.exists === false) return { ok: false, reason: "missing_session" };
    const task = state.titleTask && state.titleTask.status !== TITLE_TASK_STATUS.DONE
      ? { ...state.titleTask, status: TITLE_TASK_STATUS.SKIPPED, reason: "locked", updatedAt: this.now() }
      : state.titleTask;
    const saved = this._compareAndSave(sessionId, Number(state.titleRevision) || 0, {
      title: clean,
      titleSource: kind,
      ...(task !== state.titleTask ? { titleTask: task } : {}),
    });
    // Cancel the in-flight attempt even when the CAS write failed on a race —
    // a lock request always wins over pending automation.
    this.scheduler.cancel(this.taskIdOf(sessionId), { abortRunning: true });
    if (!saved.ok) return { ok: false, reason: saved.reason };
    return { ok: true, locked: true, title: clean, revision: saved.state.titleRevision };
  }

  /**
   * Re-enqueue a persisted QUEUED task after a restart (it never started, so
   * resuming it cannot double-bill). RUNNING tasks of the previous process are
   * settled as failed ("interrupted") by {@link settleInterrupted}.
   * @param {string} sessionId
   * @returns {{resumed: boolean, reason?: string}}
   */
  resumePending(sessionId) {
    const state = this.store.getTitleState(sessionId);
    if (!state || state.exists === false) return { resumed: false, reason: "missing_session" };
    if (!state.titleTask) return { resumed: false, reason: "no_task" };
    if (state.titleSource !== TITLE_SOURCE.AUTO) return { resumed: false, reason: "locked" };
    if (!this.generate) return { resumed: false, reason: "aux_model_not_configured" };
    const auth = this._currentAuth();
    if (!isTitleTaskResumable(state.titleTask, auth)) {
      if (state.titleTask.status === TITLE_TASK_STATUS.QUEUED) {
        // 旧库未授权积压队列或模型/服务商已变更：标记为 skipped，绝不静默补跑。
        this._compareAndSave(sessionId, Number(state.titleRevision) || 0, {
          titleTask: {
            ...state.titleTask,
            status: TITLE_TASK_STATUS.SKIPPED,
            reason: state.titleTask.authorized === true ? "aux_config_changed" : "legacy_unconfigured_backlog",
            updatedAt: this.now(),
          },
        });
        return { resumed: false, reason: state.titleTask.authorized === true ? "aux_config_changed" : "unauthorized" };
      }
      return { resumed: false, reason: state.titleTask.status };
    }
    this.scheduler.enqueue({
      taskId: this.taskIdOf(sessionId),
      sessionId,
      purpose: AUX_PURPOSES.TITLE,
      run: ({ signal }) => this._runGeneration({ sessionId, signal }),
    });
    return { resumed: true };
  }

  /**
   * 禁用辅助模型、切换辅助模型或切换服务商时，取消所有待执行/在途标题任务，
   * 并将持久化表中不再匹配当前配置的 queued 任务结算为 skipped。
   */
  invalidatePending({ reason = "aux_config_changed", sessionIds = [] } = {}) {
    this.scheduler.cancelByPurpose?.(AUX_PURPOSES.TITLE, { abortRunning: true });
    const auth = this._currentAuth();
    for (const sid of sessionIds || []) {
      const state = this.store.getTitleState(sid);
      const task = state?.titleTask;
      if (!state?.exists || !task || task.status !== TITLE_TASK_STATUS.QUEUED) continue;
      if (this.generate && isTitleTaskResumable(task, auth)) continue;
      this._compareAndSave(sid, Number(state.titleRevision) || 0, {
        titleTask: { ...task, status: TITLE_TASK_STATUS.SKIPPED, reason, updatedAt: this.now() },
      });
    }
  }

  /**
   * Mark a persisted RUNNING task as failed — called at startup for attempts
   * that were in flight when the previous process died (re-running them would
   * bill twice; the local title stays).
   * @param {string} sessionId
   * @returns {boolean} true when a task was settled
   */
  settleInterrupted(sessionId) {
    const state = this.store.getTitleState(sessionId);
    if (!state?.titleTask || state.titleTask.status !== TITLE_TASK_STATUS.RUNNING) return false;
    const saved = this._compareAndSave(sessionId, Number(state.titleRevision) || 0, {
      titleTask: { ...state.titleTask, status: TITLE_TASK_STATUS.FAILED, reason: "interrupted", updatedAt: this.now() },
    });
    return saved.ok;
  }

  /**
   * The one model call of a session. Consume-on-start semantics: the task is
   * marked RUNNING (persistently) BEFORE the call, so a crash in between can
   * never cause a second billed attempt.
   * @param {{sessionId: string, signal?: AbortSignal}} input
   * @returns {Promise<{applied: boolean, title?: string, reason?: string}>}
   */
  async _runGeneration({ sessionId, signal }) {
    const state0 = this.store.getTitleState(sessionId);
    if (!state0 || state0.exists === false) return { applied: false, reason: "missing_session" };
    if (state0.titleSource !== TITLE_SOURCE.AUTO) return { applied: false, reason: "locked" };
    const task = state0.titleTask;
    if (!task || task.status !== TITLE_TASK_STATUS.QUEUED) return { applied: false, reason: "not_queued" };
    const auth = this._currentAuth();
    if (!this.generate || !isTitleTaskResumable(task, auth)) {
      const reason = !this.generate ? "aux_model_not_configured" : "aux_config_changed";
      this._compareAndSave(sessionId, Number(state0.titleRevision) || 0, {
        titleTask: { ...task, status: TITLE_TASK_STATUS.SKIPPED, reason, updatedAt: this.now() },
      });
      return { applied: false, reason };
    }
    // Consume the attempt: queued → running is the billing commitment point.
    const running = this._compareAndSave(sessionId, Number(state0.titleRevision) || 0, {
      titleTask: { ...task, status: TITLE_TASK_STATUS.RUNNING, updatedAt: this.now() },
    });
    if (!running.ok) return { applied: false, reason: running.reason };

    /** Mark the attempt failed (never over a SKIPPED lock record). */
    const fail = (reason) => {
      const latest = this.store.getTitleState(sessionId);
      const currentTask = latest?.titleTask;
      if (latest && currentTask && currentTask.status === TITLE_TASK_STATUS.RUNNING) {
        this._compareAndSave(sessionId, Number(latest.titleRevision) || 0, {
          titleTask: { ...currentTask, status: TITLE_TASK_STATUS.FAILED, reason, updatedAt: this.now() },
        });
      }
      return { applied: false, reason };
    };

    if (!this.generate) return fail("aux_model_not_configured");
    const reservation = typeof this.budget.reserve === "function"
      ? this.budget.reserve(AUX_PURPOSES.TITLE)
      : (this.budget.canAfford(AUX_PURPOSES.TITLE).ok
        ? { ok: true, settle: (u) => this.budget.record(AUX_PURPOSES.TITLE, u), release: () => {} }
        : { ok: false, reason: "budget" });
    if (!reservation.ok) return fail("budget");

    /** @type {{ok: boolean, text?: string, stopReason?: string|null, usage?: any}} */
    let result;
    try {
      result = await this.generate({
        purpose: AUX_PURPOSES.TITLE,
        system: TITLE_SYSTEM_PROMPT,
        userContent: task.excerpt,
        maxOutputTokens: this.budget.purposeCaps(AUX_PURPOSES.TITLE)?.output,
        ...(signal ? { signal } : {}),
      });
    } catch (err) {
      reservation.settle(null);
      return fail(signal?.aborted ? "aborted" : `model_error:${String(err?.message || err)}`);
    }
    reservation.settle(result?.usage ?? null);

    // Late-result protection FIRST (§02 防止迟到的结果覆盖用户操作): a manual
    // rename / API title / revision move that landed while the call was in
    // flight wins over whatever the model produced — including over an abort
    // that was only triggered BY that rename.
    const current = this.store.getTitleState(sessionId);
    const guard = canApplyAutoTitle(current, { baseRevision: task.baseRevision });
    if (!guard.ok) return fail(guard.reason);
    if (signal?.aborted) return fail("aborted");
    if (!result?.ok) return fail(`model_error:${result?.error || "unknown"}`);
    if (result.stopReason && result.stopReason !== "stop") return fail(`incomplete:${result.stopReason}`);
    const clean = sanitizeGeneratedTitle(result.text);
    if (!clean.ok) return fail(`title_${clean.reason}`);

    const applied = this._compareAndSave(sessionId, Number(current.titleRevision) || 0, {
      title: clean.title,
      titleSource: TITLE_SOURCE.AUTO,
      titleTask: { ...task, status: TITLE_TASK_STATUS.DONE, updatedAt: this.now() },
    });
    if (!applied.ok) return { applied: false, reason: applied.reason };
    return { applied: true, title: clean.title };
  }
}
