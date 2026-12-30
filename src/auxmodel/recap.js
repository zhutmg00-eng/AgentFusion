/**
 * AgentFusion aux services — session recap (会话回顾)
 * (docs/product-update/03-aux-model.md §03 长期未打开的会话).
 *
 * Generation and display are two SEPARATE gates:
 *
 *  - **When to generate** (`shouldGenerateRecap`): after the last turn ended
 *    and the session stayed idle for `idleDelayMs` (10 min trial value), and
 *    only when there is something worth resuming — at least 3 rounds of
 *    effective exchange, OR a clear delivery / unresolved problem / execution
 *    interruption. Greeting-only, in-progress and waiting-approval sessions
 *    are skipped. With an existing recap only the OLD SUMMARY plus the
 *    messages after its covered seq (and necessary artifact refs) are
 *    submitted — an incremental update. No new content → no regeneration.
 *
 *  - **When to display** (`shouldAutoShowRecap`): the interval since the
 *    user's last ACTUAL open of the session must be ≥ `displayIntervalHours`
 *    (72h trial value; 71h does not pop), and each recap auto-expands at most
 *    once (switching back does not pop again). Only real UI opens refresh
 *    `lastOpenedAt` — background title writes, recap generation, topic
 *    switches and incoming events must NEVER call `noteSessionOpened`.
 *
 * Cancellation: a new arriving message cancels the not-yet-started task; a
 * task that was already running is NOT killed — its result is stored with the
 * seq range it honestly covers and the display marks it stale ("截至上次整理"),
 * and the next incremental run folds in the newer messages.
 *
 * Recap blocks (§03 区块): 已完成 (assistant results / tool success / real
 * artifacts+versions — mentioned plans do NOT count, items need an evidence
 * ref), 待确认 (undecided options / failure causes / unfinished verification —
 * omitted when empty), 下一步 (user-scheduled first, then clearly marked
 * suggestions; nothing is fabricated when the goal is done). Cards default to
 * three per section; a click locates the original message via its seq;
 * "填入下一步" only fills the composer (never sends).
 *
 * Adapter contracts (integration TODO — store.js/server.js, Wave 2):
 *   getRecapView(sessionId) → {
 *     exists, busy, waitingApproval, lastActivityAt (ms|null), lastMessageSeq,
 *     recap: RecapRecord|null, lastOpenedAt (ms|null), lastAutoShownRecapId,
 *     recapEnabled: boolean,          // live settings read
 *     artifacts: [{id, name, version}],   // lane A artifact table
 *   } | null
 *   saveRecap(sessionId, recap) → recap|null       // null = session vanished → discard
 *   noteSessionOpened(sessionId, atMs)             // ONLY the real UI open event
 *   markRecapAutoShown(sessionId, recapId)
 *   loadTranscript(sessionId) → {
 *     messages: [{ seq, role: "user"|"assistant"|"tool", text, at,
 *                  toolOk?: boolean,      // tool success flag (role "tool")
 *                  delivery?: boolean,    // assistant turn produced a deliverable
 *                  attention?: boolean,   // turn ended in error/attention state
 *                  aborted?: boolean }],  // turn was interrupted
 *     lastSeq: number,
 *   } | null
 *   The recap record is stored SEPARATELY from kernel context compaction and
 *   long-term memory ("可见回顾、内核上下文压缩和长期记忆分别保存").
 */
import { AUX_PURPOSES } from "../kernel/model/gateway.js";
import { isGreetingOnly } from "./title.js";
import { AuxBudget, KEEP } from "./budget.js";
import { AuxScheduler } from "./scheduler.js";

/** Trial values of the recap feature (both times are tunable parameters). */
export const RECAP_DEFAULTS = Object.freeze({
  /** Idle window after the last turn ended before the check runs (10 min). */
  idleDelayMs: 10 * 60 * 1000,
  /** Auto-expand once when the user was away at least this long (72h; 71h must not pop). */
  displayIntervalHours: 72,
  /** Rounds of effective exchange that alone justify a recap. */
  minEffectiveRounds: 3,
  /** Default card cap per section. */
  maxCards: 3,
  /** Per-message truncation of the transcript BEFORE budget clamping. */
  messageChars: 400,
});

/** Section keys of the recap blocks (stable, internal). */
export const RECAP_SECTIONS = Object.freeze({ DONE: "done", PENDING: "pending", NEXT: "next" });

/* ------------------------------------------------------- transcript analysis */

/**
 * Content signals of a transcript — the substance gate inputs.
 * @param {Array<any>} messages Normalised transcript (see module doc).
 * @returns {{userMessages: number, effectiveUserMessages: number, effectiveRounds: number,
 *            assistantReplies: number, toolSuccess: number, toolError: number,
 *            deliveries: number, attention: number, interrupted: boolean, greetingOnly: boolean}}
 */
export function analyzeTranscript(messages) {
  const list = Array.isArray(messages) ? messages : [];
  const stats = {
    userMessages: 0,
    effectiveUserMessages: 0,
    effectiveRounds: 0,
    assistantReplies: 0,
    toolSuccess: 0,
    toolError: 0,
    deliveries: 0,
    attention: 0,
    interrupted: false,
    greetingOnly: false,
  };
  let answered = false; // an assistant reply landed since the last effective user message
  for (const message of list) {
    if (!message || typeof message !== "object") continue;
    const text = typeof message.text === "string" ? message.text.trim() : "";
    if (message.aborted) stats.interrupted = true;
    if (message.role === "user") {
      stats.userMessages += 1;
      if (text && !isGreetingOnly(text)) {
        stats.effectiveUserMessages += 1;
        answered = false;
      }
    } else if (message.role === "assistant") {
      if (text) stats.assistantReplies += 1;
      if (message.delivery) stats.deliveries += 1;
      if (message.attention) stats.attention += 1;
      if (stats.effectiveUserMessages > 0 && !answered) {
        answered = true;
        stats.effectiveRounds += 1;
      }
    } else if (message.role === "tool") {
      if (message.toolOk === true) stats.toolSuccess += 1;
      else if (message.toolOk === false) stats.toolError += 1;
    }
  }
  stats.greetingOnly = stats.userMessages > 0 && stats.effectiveUserMessages === 0;
  return stats;
}

/**
 * Generation gate (§03 何时生成) — pure.
 * @param {any} view                       getRecapView result (null = session deleted).
 * @param {{messages: any[], now: number, config?: any}} input
 * @returns {{generate: boolean, reason: string, analysis?: any}}
 *  reason: "missing_session"|"disabled"|"busy"|"waiting_approval"|"not_idle_yet"|
 *          "greeting_only"|"no_substance"|"no_change"|"ok"
 */
export function shouldGenerateRecap(view, { messages, now, config = RECAP_DEFAULTS }) {
  if (!view || view.exists === false) return { generate: false, reason: "missing_session" };
  if (view.recapEnabled === false) return { generate: false, reason: "disabled" };
  if (view.busy) return { generate: false, reason: "busy" };
  if (view.waitingApproval) return { generate: false, reason: "waiting_approval" };
  const last = Number(view.lastActivityAt);
  if (!Number.isFinite(last) || last <= 0) return { generate: false, reason: "not_idle_yet" };
  if (now - last < Number(config.idleDelayMs)) return { generate: false, reason: "not_idle_yet" };
  const analysis = analyzeTranscript(messages);
  if (analysis.greetingOnly) return { generate: false, reason: "greeting_only", analysis };
  // Substance: ≥3 effective rounds, or a clear delivery / unresolved problem /
  // execution interruption.
  const hasDelivery = analysis.deliveries > 0
    || analysis.toolSuccess > 0
    || (Array.isArray(view.artifacts) && view.artifacts.length > 0);
  const hasUnresolved = analysis.toolError > 0 || analysis.attention > 0;
  const enoughRounds = analysis.effectiveRounds >= Number(config.minEffectiveRounds);
  if (!enoughRounds && !hasDelivery && !hasUnresolved && !analysis.interrupted) {
    return { generate: false, reason: "no_substance", analysis };
  }
  // No change since the existing recap's coverage → never regenerate.
  if (view.recap && typeof view.recap === "object") {
    const covered = Number(view.recap.coveredSeq) || 0;
    const lastSeq = Number(view.lastMessageSeq) || 0;
    if (covered >= lastSeq) return { generate: false, reason: "no_change", analysis };
  }
  return { generate: true, reason: "ok", analysis };
}

/* ------------------------------------------------------------- input build */

/** One transcript line, truncated to `chars`. */
function renderMessage(message, chars) {
  const text = String(message?.text ?? "").trim();
  const clip = (value) => (Array.from(value).length > chars
    ? `${Array.from(value).slice(0, chars).join("")}…`
    : value);
  if (message?.role === "tool") {
    const label = message.toolName ? `:${message.toolName}` : "";
    const status = message.toolOk === false ? "[失败] " : "";
    return text ? `[tool${label}] ${status}${clip(text)}` : "";
  }
  if (!text) return "";
  return `[${message.role}] ${clip(text)}`;
}

/**
 * Build the model input of one recap run — INCREMENTAL when a previous recap
 * exists: old summary + messages after its covered seq + artifact refs
 * (§03: 已有回顾时只提交旧摘要、上次覆盖序号之后的新增内容和必要的产物引用).
 * The caller clamps the result into the purpose budget with keep=tail.
 * @param {{messages: any[], previousRecap?: any|null, artifacts?: any[], config?: any}} input
 * @returns {{userContent: string, coveredFrom: number, coveredSeq: number, newMessages: number}}
 */
export function buildRecapInput({ messages, previousRecap = null, artifacts = [], config = RECAP_DEFAULTS }) {
  const list = (Array.isArray(messages) ? messages : []).filter((message) => message && typeof message === "object");
  const chars = Number(config.messageChars) || RECAP_DEFAULTS.messageChars;
  const parts = [];
  const previous = previousRecap && typeof previousRecap === "object" ? previousRecap : null;
  if (previous) {
    const summary = String(previous.summary ?? "").trim();
    if (summary) parts.push(`[上次回顾（截至消息 ${previous.coveredSeq ?? 0}）]\n${summary}`);
  }
  const fromSeq = previous ? Number(previous.coveredSeq) || 0 : 0;
  const fresh = list.filter((message) => Number(message.seq) > fromSeq);
  const lines = fresh.map((message) => renderMessage(message, chars)).filter(Boolean);
  if (lines.length) parts.push(`[新增对话记录（消息 ${fromSeq + 1} 起）]\n${lines.join("\n")}`);
  const artifactList = Array.isArray(artifacts) ? artifacts : [];
  if (artifactList.length) {
    const rendered = artifactList
      .slice(0, 12)
      .map((artifact) => `- ${artifact?.name ?? artifact?.id ?? "产物"}（${artifact?.id ?? "?"}, 版本 ${artifact?.version ?? "?"}）`)
      .join("\n");
    parts.push(`[会话产物引用]\n${rendered}`);
  }
  const coveredMessages = fresh.length ? fresh : list.filter((message) => Number(message.seq) > 0);
  const lastCovered = coveredMessages.length
    ? Math.max(...coveredMessages.map((message) => Number(message.seq) || 0))
    : (previous ? Number(previous.coveredSeq) || 0 : 0);
  return {
    userContent: parts.join("\n\n") || "（无内容）",
    coveredFrom: previous ? fromSeq + 1 : (coveredMessages.length ? Math.min(...coveredMessages.map((m) => Number(m.seq) || 0)) : 0),
    coveredSeq: lastCovered,
    newMessages: fresh.length,
  };
}

/* ------------------------------------------------------------ output parse */

/** System prompt of the recap call — the block rules of §03. */
export const RECAP_SYSTEM_PROMPT = [
  "你是会话回顾生成器。把（可选的）上次回顾、新增对话记录和产物引用整理成一段可接续工作的回顾。",
  "只依据记录中真实发生的内容，不编造；保留用户的语言、项目名和技术名词。",
  "输出一个 JSON 对象（不要代码围栏、不要额外说明），结构如下：",
  '{"已完成":[{"text":"…","ref":<消息seq>}],"待确认":[…],"下一步":[{"text":"…","ref":<消息seq>,"source":"user"|"suggested"}]}',
  "区块规则：",
  "- 已完成：只列助手已给出的结果、工具成功记录、真实产物及版本；仅提到的计划不算完成；每项必须带 ref（依据消息 seq）。",
  "- 待确认：用户尚未决定的选项、失败原因、未完成验证；没有未决事项就省略该键。",
  "- 下一步：优先引用用户明确安排的后续任务（source 为 user），其次给出清楚标记的建议（source 为 suggested）；目标已经完成时不要编造下一步，省略该键。",
  "- 每个区块最多 3 条；text 为一句简短中文。",
].join("\n");

const SECTION_ALIASES = Object.freeze({
  [RECAP_SECTIONS.DONE]: ["已完成", "完成", "done"],
  [RECAP_SECTIONS.PENDING]: ["待确认", "未决", "pending", "to_confirm"],
  [RECAP_SECTIONS.NEXT]: ["下一步", "后续", "next", "next_steps"],
});

/** First "{…}" JSON blob of a raw model answer (fences and chatter stripped). */
function extractJson(raw) {
  const text = String(raw ?? "").replace(/```[a-zA-Z]*\s*/g, "").replace(/```/g, "");
  const start = text.indexOf("{");
  const end = text.lastIndexOf("}");
  if (start < 0 || end <= start) return null;
  return text.slice(start, end + 1);
}

/** Normalise one item (string or {text, ref, source, artifact}) or null. */
function normalizeItem(value) {
  if (typeof value === "string") {
    const text = value.trim();
    return text ? { text } : null;
  }
  if (!value || typeof value !== "object") return null;
  const text = String(value.text ?? "").trim();
  if (!text) return null;
  const item = { text };
  const ref = Number(value.ref);
  if (Number.isFinite(ref) && ref > 0) item.ref = ref;
  if (value.artifact && typeof value.artifact === "object") {
    item.artifact = { id: String(value.artifact.id ?? ""), name: String(value.artifact.name ?? ""), version: value.artifact.version };
  } else if (typeof value.artifact === "string" && value.artifact.trim()) {
    item.artifact = { id: value.artifact.trim() };
  }
  if (value.source === "user") item.source = "user";
  else if (value.source === "suggested" || value.source === "suggestion" || value.source === "建议") item.source = "suggested";
  return item;
}

/**
 * Parse & clamp the model's recap answer into the block model (§03 区块).
 * Invalid JSON, an empty recap or a recap without ANY evidence-backed
 * completion is rejected — the previous recap stays untouched.
 * @param {string} raw
 * @param {{maxCards?: number}} [options]
 * @returns {{ok: true, sections: {done: any[], pending: any[], next: any[]}, summary: string}
 *          |{ok: false, reason: "not_string"|"invalid_json"|"empty"|"no_evidence"}}
 */
export function parseRecapOutput(raw, { maxCards = RECAP_DEFAULTS.maxCards } = {}) {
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
  const cap = Math.max(1, Math.floor(Number(maxCards) || RECAP_DEFAULTS.maxCards));
  const read = (key) => {
    for (const alias of SECTION_ALIASES[key]) {
      const value = parsed[alias];
      if (Array.isArray(value)) return value;
      if (value && typeof value === "object" && !Array.isArray(value)) return Object.values(value);
    }
    return [];
  };
  // 已完成 items need evidence (a seq ref or an artifact) — mentioned plans
  // do not count as completed.
  const rawDone = read(RECAP_SECTIONS.DONE).map(normalizeItem).filter(Boolean);
  const done = rawDone
    .filter((item) => item.ref !== undefined || item.artifact !== undefined)
    .slice(0, cap);
  const pending = read(RECAP_SECTIONS.PENDING).map(normalizeItem).filter(Boolean).slice(0, cap);
  const next = read(RECAP_SECTIONS.NEXT).map(normalizeItem).filter(Boolean)
    .map((item) => ({ ...item, source: item.source === "user" ? "user" : "suggested" }))
    .slice(0, cap);
  if (!done.length && !pending.length && !next.length) {
    // The model claimed completions but none carried evidence → nothing that
    // can be honestly shown; a wholly empty answer is simply empty.
    return { ok: false, reason: rawDone.length ? "no_evidence" : "empty" };
  }
  const summary = [
    done.length ? `已完成：${done.map((item) => item.text).join("；")}` : "",
    pending.length ? `待确认：${pending.map((item) => item.text).join("；")}` : "",
    next.length ? `下一步：${next.map((item) => item.text).join("；")}` : "",
  ].filter(Boolean).join("\n");
  return { ok: true, sections: { done, pending, next }, summary };
}

/* ---------------------------------------------------------- display gate */

/**
 * A recap lags behind the session when messages arrived after its coverage —
 * the UI then shows "截至上次整理" instead of presenting old content as current.
 * @param {any} recap
 * @param {number} lastMessageSeq
 * @returns {boolean}
 */
export function recapIsStale(recap, lastMessageSeq) {
  if (!recap || typeof recap !== "object") return false;
  return (Number(recap.coveredSeq) || 0) < (Number(lastMessageSeq) || 0);
}

/**
 * Display gate (§03 何时展示) — pure. Auto-expand only when the interval since
 * the last ACTUAL open is ≥ displayIntervalHours and this recap version has
 * not been auto-shown yet. Without a usable recap the UI falls back to
 * "查看上次回复" (history positioning), never to the main model.
 * @param {any} view
 * @param {{now: number, config?: any}} input
 * @returns {{show: boolean, reason: string, recap?: any, stale?: boolean, fallback?: string}}
 *  reason: "missing_session"|"no_recap"|"no_open_history"|"interval_not_reached"|
 *          "already_shown"|"ok"
 */
export function shouldAutoShowRecap(view, { now, config = RECAP_DEFAULTS }) {
  if (!view || view.exists === false) return { show: false, reason: "missing_session" };
  if (!view.recap || typeof view.recap !== "object") {
    // 没有有效摘要：直接打开原会话，提供"查看上次回复"。
    return { show: false, reason: "no_recap", fallback: "last_reply" };
  }
  const lastOpened = Number(view.lastOpenedAt);
  if (!Number.isFinite(lastOpened) || lastOpened <= 0) return { show: false, reason: "no_open_history" };
  const intervalMs = Number(config.displayIntervalHours) * 3600 * 1000;
  if (now - lastOpened < intervalMs) return { show: false, reason: "interval_not_reached" };
  if (view.lastAutoShownRecapId && view.lastAutoShownRecapId === view.recap.id) {
    // 切回同一会话不重复弹出。
    return { show: false, reason: "already_shown" };
  }
  return {
    show: true,
    reason: "ok",
    recap: view.recap,
    stale: recapIsStale(view.recap, view.lastMessageSeq),
  };
}

/** The draft text "填入下一步" puts into the composer (never auto-sends). */
export function nextStepDraft(recap) {
  const next = recap?.sections?.next;
  if (!Array.isArray(next) || !next.length) return "";
  const userPlanned = next.find((item) => item?.source === "user") ?? next[0];
  return String(userPlanned?.text ?? "").trim();
}

/* -------------------------------------------------------------- service */

/**
 * Orchestrates one session's recap: idle timer arming, generation and the
 * display decision. All decisions are the pure functions above; the model
 * call sits behind the injected `generate` adapter (null → disabled, zero
 * calls, display falls back to history positioning).
 */
export class RecapService {
  /**
   * @param {Object} options
   * @param {Object} options.store             getRecapView / saveRecap / noteSessionOpened /
   *                                           markRecapAutoShown / loadTranscript (module doc).
   * @param {Function|null} [options.generate] Aux generate adapter — null = 未配置辅助模型.
   * @param {AuxScheduler} [options.scheduler]
   * @param {AuxBudget} [options.budget]
   * @param {() => number} [options.now]
   * @param {Partial<typeof RECAP_DEFAULTS>} [options.config]
   */
  constructor({ store, generate = null, scheduler = null, budget = null, now = () => Date.now(), config = {} } = {}) {
    if (
      !store
      || typeof store.getRecapView !== "function"
      || typeof store.saveRecap !== "function"
      || typeof store.noteSessionOpened !== "function"
      || typeof store.markRecapAutoShown !== "function"
      || typeof store.loadTranscript !== "function"
    ) {
      throw new TypeError("RecapService 需要 getRecapView/saveRecap/noteSessionOpened/markRecapAutoShown/loadTranscript 的 store 适配器");
    }
    this.store = store;
    this.generate = typeof generate === "function" ? generate : null;
    this.scheduler = scheduler ?? new AuxScheduler();
    this.budget = budget ?? new AuxBudget();
    this.now = typeof now === "function" ? now : () => Date.now();
    this.config = { ...RECAP_DEFAULTS, ...config };
  }

  /** Scheduler task id of a session's recap check. */
  taskIdOf(sessionId) {
    return `recap:${sessionId}`;
  }

  /**
   * The last turn ended — (re)arm the idle check. Each new turn restarts the
   * idle window, so only the LAST quiet period produces a check.
   * @param {{sessionId: string}} input
   * @returns {{taskId: string, idleDelayMs: number}}
   */
  onTurnEnded({ sessionId }) {
    const taskId = this.taskIdOf(sessionId);
    this.scheduler.enqueue({
      taskId,
      sessionId,
      purpose: AUX_PURPOSES.SESSION_SUMMARY,
      delayMs: this.config.idleDelayMs,
      replace: true, // a newer turn always re-arms the window
      run: ({ signal }) => this._runCheck({ sessionId, signal }),
    });
    return { taskId, idleDelayMs: this.config.idleDelayMs };
  }

  /**
   * A new user message arrived — cancel the recap task IF it has not started
   * yet (a running call is left alone; its result only ever claims the seq
   * range it captured). The next `onTurnEnded` re-arms.
   * @param {{sessionId: string}} input
   * @returns {{cancelled: boolean}}
   */
  onUserMessageArrived({ sessionId }) {
    const cancelled = this.scheduler.cancel(this.taskIdOf(sessionId), { abortRunning: false });
    return { cancelled };
  }

  /**
   * The session was deleted / the feature turned off — drop every pending
   * task of the session and abort a running one (its write-back is rejected
   * by the existence/enabled guards anyway).
   * @param {{sessionId: string}} input
   */
  onSessionGone({ sessionId }) {
    this.scheduler.cancelSession(sessionId, { abortRunning: true });
  }

  /**
   * The user ACTUALLY opened the session (UI event only — never a background
   * operation). Evaluates the display gate against the PREVIOUS open.
   *
   * BUG-05：支持 `commit: false`（由客户端在成功解码并实际展示后再调 `ackSessionOpen` 确认消耗），
   * 避免请求失败、解码失败或快速切走会话时提前消耗 72h 自动展示资格；
   * `manual: true` 用于用户手动点击「查看上次整理」，不消耗自动展示状态。
   *
   * @param {{sessionId: string, commit?: boolean, manual?: boolean}} input
   * @returns {Promise<{show: boolean, reason: string, recap?: any, stale?: boolean,
   *                    fallback?: string, nextStepDraft?: string}>}
   */
  async onSessionOpened({ sessionId, commit = true, manual = false }) {
    const view = this.store.getRecapView(sessionId);
    if (!view || view.exists === false) return { show: false, reason: "missing_session" };
    if (manual) {
      if (!view.recap || typeof view.recap !== "object") {
        return { show: false, reason: "no_recap", fallback: "last_reply" };
      }
      return {
        show: true,
        reason: "manual",
        recap: view.recap,
        stale: recapIsStale(view.recap, view.lastMessageSeq),
        nextStepDraft: nextStepDraft(view.recap),
      };
    }
    const at = this.now();
    const decision = shouldAutoShowRecap(view, { now: at, config: this.config });
    if (commit) {
      // Legacy immediate-commit path (when caller does not use defer_ack + ackSessionOpen).
      this.store.noteSessionOpened(sessionId, at);
      if (decision.show) this.store.markRecapAutoShown(sessionId, view.recap.id);
    }
    return {
      ...decision,
      ...(decision.show ? { nextStepDraft: nextStepDraft(decision.recap) } : {}),
    };
  }

  /**
   * 幂等确认展示（BUG-05）：客户端真正解码并把回顾渲染到当前会话后再调用，
   * 刷新 `lastOpenedAt` 并（在 `shown === true` 时）将 `(sessionId, recapId)` 记为已自动展示。
   * @param {{sessionId: string, recapId?: string|null, shown?: boolean, openedAt?: number|null}} input
   */
  ackSessionOpen({ sessionId, recapId = null, shown = false, openedAt = null } = {}) {
    const view = this.store.getRecapView(sessionId);
    if (!view || view.exists === false) return { ok: false, reason: "missing_session" };
    const at = Number.isFinite(Number(openedAt)) && Number(openedAt) > 0 ? Math.trunc(Number(openedAt)) : this.now();
    this.store.noteSessionOpened(sessionId, at);
    const id = typeof recapId === "string" && recapId.trim() ? recapId.trim() : null;
    if (shown && id) {
      this.store.markRecapAutoShown(sessionId, id);
    }
    return { ok: true, sessionId, lastOpenedAt: at, lastAutoShownRecapId: shown && id ? id : view.lastAutoShownRecapId };
  }

  /**
   * The idle-window check task: decide, then (maybe) generate. Runs on the
   * scheduler at NORMAL priority, so a busy main conversation holds it.
   * @param {{sessionId: string, signal?: AbortSignal}} input
   * @returns {Promise<{generated: boolean, reason: string, recap?: any}>}
   */
  async _runCheck({ sessionId, signal }) {
    const view = this.store.getRecapView(sessionId);
    if (!view || view.exists === false) return { generated: false, reason: "missing_session" };
    const transcript = this.store.loadTranscript(sessionId);
    const messages = Array.isArray(transcript?.messages) ? transcript.messages : [];
    const decision = shouldGenerateRecap(view, { messages, now: this.now(), config: this.config });
    if (!decision.generate) return { generated: false, reason: decision.reason };
    if (!this.generate || view.recapEnabled === false) return { generated: false, reason: "disabled" };
    return this._generate({ sessionId, view, messages, signal });
  }

  /**
   * One recap generation run (incremental when a previous recap exists).
   * @param {{sessionId: string, view: any, messages: any[], signal?: AbortSignal}} input
   */
  async _generate({ sessionId, view, messages, signal }) {
    const plannedInput = buildRecapInput({
      messages,
      previousRecap: view.recap ?? null,
      artifacts: view.artifacts,
      config: this.config,
    });
    const planned = this.budget.planRequest(AUX_PURPOSES.SESSION_SUMMARY, {
      system: RECAP_SYSTEM_PROMPT,
      userContent: plannedInput.userContent,
      keep: KEEP.TAIL, // when the input busts the cap, the most recent state wins
    });
    if (!planned.fits) return { generated: false, reason: "budget" };
    const estimate = { estimatedInput: planned.estimatedInputTokens };
    const reservation = typeof this.budget.reserve === "function"
      ? this.budget.reserve(AUX_PURPOSES.SESSION_SUMMARY, estimate)
      : (this.budget.canAfford(AUX_PURPOSES.SESSION_SUMMARY, estimate).ok
        ? { ok: true, settle: (u) => this.budget.record(AUX_PURPOSES.SESSION_SUMMARY, u), release: () => {} }
        : { ok: false, reason: "budget" });
    if (!reservation.ok) return { generated: false, reason: "budget" };
    // Keep-tail compression may have dropped the OLDEST new messages; the
    // record then honestly covers from the last seq still present.
    const coveredSeq = planned.compressed ? this._coveredSeqAfterCompression(messages, plannedInput.coveredSeq, planned.userContent)
      : plannedInput.coveredSeq;
    const startedAt = this.now();

    /** @type {{ok: boolean, text?: string, stopReason?: string|null, usage?: any}} */
    let result;
    try {
      result = await this.generate({
        purpose: AUX_PURPOSES.SESSION_SUMMARY,
        system: planned.system,
        userContent: planned.userContent,
        maxOutputTokens: planned.maxOutputTokens,
        ...(signal ? { signal } : {}),
      });
    } catch (err) {
      reservation.settle(null);
      return { generated: false, reason: signal?.aborted ? "aborted" : `model_error:${String(err?.message || err)}` };
    }
    reservation.settle(result?.usage ?? null);
    if (signal?.aborted) return { generated: false, reason: "aborted" };
    if (!result?.ok) return { generated: false, reason: `model_error:${result?.error || "unknown"}` };
    if (result.stopReason && result.stopReason !== "stop") return { generated: false, reason: `incomplete:${result.stopReason}` };
    const parsed = parseRecapOutput(result.text, { maxCards: this.config.maxCards });
    if (!parsed.ok) return { generated: false, reason: `invalid_output:${parsed.reason}` };

    // Write-back guards: session still exists, feature still on, and the
    // record only ever claims the seq range the INPUT actually covered.
    const latest = this.store.getRecapView(sessionId);
    if (!latest || latest.exists === false) return { generated: false, reason: "missing_session" };
    if (latest.recapEnabled === false) return { generated: false, reason: "disabled" };
    const covered = Number.isFinite(coveredSeq) && coveredSeq > 0 ? coveredSeq : plannedInput.coveredSeq;
    const record = {
      id: `recap_${startedAt}_${covered}`,
      sessionId,
      coveredFrom: plannedInput.coveredFrom,
      coveredSeq: Math.min(covered, Number(latest.lastMessageSeq) || covered),
      generatedAt: startedAt,
      sections: parsed.sections,
      summary: parsed.summary,
      usage: result.usage ?? null,
    };
    const saved = this.store.saveRecap(sessionId, record);
    if (!saved) return { generated: false, reason: "missing_session" };
    return { generated: true, reason: "ok", recap: record };
  }

  /**
   * After keep-tail compression the oldest new messages may be gone from the
   * input; recompute the covered seq from what actually survived: the largest
   * message seq whose rendered line still appears in the clamped content.
   * @param {any[]} messages
   * @param {number} fallback
   * @param {string} clampedContent
   */
  _coveredSeqAfterCompression(messages, fallback, clampedContent) {
    for (let i = messages.length - 1; i >= 0; i -= 1) {
      const seq = Number(messages[i]?.seq) || 0;
      if (seq <= 0) continue;
      const line = renderMessage(messages[i], this.config.messageChars);
      if (line && clampedContent.includes(line)) return seq;
    }
    return fallback;
  }
}
