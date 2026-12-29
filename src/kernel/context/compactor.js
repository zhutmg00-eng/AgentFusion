/**
 * AgentFusion Kernel — P2 context: compaction decision, summarisation and the
 * compaction entry write (contract docs/KERNEL_P2_P3_CONTRACT.md §P2-A.3).
 *
 * Division of labour:
 *   - {@link createGatewaySummarizer} turns a transcript into a summary text by
 *     calling the model gateway (one ordinary model call, tools disabled);
 *   - {@link Compactor} decides *whether* to compact, keeps the trailing
 *     messages verbatim, and appends the `compaction` entry that
 *     `KernelSession.messagesForModel()` later replays.
 *
 * The Compactor holds NO cached state: throttling and "how much is new" are
 * derived from the session branch on every call, so a restarted process with a
 * fresh Compactor over the same session behaves identically.
 *
 * @typedef {import("../contracts.js").CompactionOutcome} CompactionOutcome
 * @typedef {import("../contracts.js").BudgetMeasurement} BudgetMeasurement
 * @typedef {import("../contracts.js").KernelUsage} KernelUsage
 */
import { COMPACTION_DEFAULTS, ENTRY_KINDS } from "../contracts.js";
import { TokenBudget } from "./budget.js";

/** Characters of one tool-call argument preview kept in the transcript. */
const TOOL_ARGS_PREVIEW_CHARS = 200;

/** Characters of one tool result kept in the transcript. */
const TOOL_RESULT_PREVIEW_CHARS = 400;

/** System prompt of the summariser model call (contract §P2-A.3). */
export const COMPACTION_SYSTEM_PROMPT = `你是一个上下文压缩器。你的唯一任务是把下面这段对话压缩成一份可继续工作的摘要，供后续轮次接着完成任务。

摘要必须包含：
1. 目标与约束：用户想达成什么、有哪些硬性限制（范围、风格、禁止事项、环境约定）。
2. 已完成的工作：已经确认的决定、改过的文件与路径、验证方式与结论。
3. 关键工具结果：执行过的命令、测试结论、报错信息与修复结果（保留可定位的关键行、路径、数字）。
4. 未完成事项与下一步：还剩什么、当前卡在哪里、下一步该做什么。

要求：
- 保留用户明确要求的原文要点（例如具体文件名、函数名、参数、断言），不要改写成含糊表述。
- 不编造：对话里没有的信息不要臆想，无法确定的写「未知」。
- 按上面的顺序组织，用简洁的中文短句与列表，不要客套话。
- 只输出摘要正文，不要输出任何解释、前言、代码块围栏或标题之外的附加内容。`;

/** @param {unknown} value @returns {string} */
function asText(value) {
  return typeof value === "string" ? value : value === null || value === undefined ? "" : String(value);
}

/** Truncate to `max` characters, appending an ellipsis when something was cut. */
function clipMiddle(text, max) {
  const value = asText(text);
  if (value.length <= max) return value;
  if (max <= 1) return "…".slice(0, Math.max(0, max));
  return `${value.slice(0, max - 1)}…`;
}

/** Text of a message-like object's content (string or text/image blocks). */
function renderContentBlocks(content) {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  const parts = [];
  for (const block of content) {
    if (!block || typeof block !== "object") continue;
    if (block.type === "text") parts.push(asText(block.text));
    else if (block.type === "image") parts.push("[image]");
  }
  return parts.join("\n");
}

/**
 * Render one message as transcript lines. Thinking blocks are dropped; image
 * blocks become `[image]`; tool calls show `name(args)` with the args clipped.
 * @param {any} message
 * @returns {string}
 */
function renderMessage(message) {
  if (!message || typeof message !== "object") return "";
  const role = asText(message.role) || "unknown";

  if (role === "assistant") {
    const blocks = typeof message.content === "string"
      ? [{ type: "text", text: message.content }]
      : Array.isArray(message.content) ? message.content : [];
    const parts = [];
    for (const block of blocks) {
      if (!block || typeof block !== "object") continue;
      if (block.type === "text") {
        const text = asText(block.text);
        if (text.trim()) parts.push(text);
      } else if (block.type === "tool_call") {
        const name = asText(block.name) || "unknown_tool";
        let args = "";
        try {
          args = JSON.stringify(block.args ?? {});
        } catch {
          args = "";
        }
        parts.push(`${name}(${clipMiddle(args, TOOL_ARGS_PREVIEW_CHARS)})`);
      }
      // thinking blocks are intentionally dropped
    }
    return parts.length ? `[assistant] ${parts.join("\n")}` : "";
  }

  if (role === "tool") {
    const label = asText(message.toolName) || asText(message.toolCallId) || "tool";
    const parts = [];
    const content = message.content;
    const blocks = typeof content === "string"
      ? [{ type: "text", text: content }]
      : Array.isArray(content) ? content : [];
    for (const block of blocks) {
      if (!block || typeof block !== "object") continue;
      if (block.type === "text") {
        parts.push(clipMiddle(asText(block.text), TOOL_RESULT_PREVIEW_CHARS));
      } else if (block.type === "image") {
        parts.push("[image]");
      }
    }
    return parts.length ? `[tool:${label}] ${parts.join("\n")}` : "";
  }

  const text = renderContentBlocks(message.content);
  return text.trim() ? `[${role}] ${text}` : "";
}

/**
 * Cut a transcript to `maxChars`. Both ends are kept (goals live at the top,
 * current state at the bottom) and a truncation notice is inserted.
 * @param {string} transcript
 * @param {number} maxChars
 * @returns {string}
 */
function clipTranscript(transcript, maxChars) {
  if (transcript.length <= maxChars) return transcript;
  const notice = `\n…[记录已截断：原文 ${transcript.length} 字，超过上限 ${maxChars} 字，仅保留开头与结尾]…\n`;
  const keep = maxChars - notice.length;
  if (keep <= 0) return transcript.slice(0, Math.max(0, maxChars));
  const head = Math.ceil(keep * 0.6);
  const tail = keep - head;
  const tailText = tail > 0 ? transcript.slice(transcript.length - tail) : "";
  return `${transcript.slice(0, head)}${notice}${tailText}`;
}

/**
 * Build the summariser: one ordinary model call over the transcript, returning
 * the summary text and the usage of that call.
 *
 * @param {object} options
 * @param {any} options.gateway                                   ModelGateway (needs `stream()`)
 * @param {string} [options.modelId]                              Model used for the summary call
 * @param {string} [options.systemPrompt]                         System prompt of the call
 * @param {string} [options.thinkingLevel]                        Default "off": summarising is not a reasoning task
 * @param {number} [options.maxSummaryChars]                      Soft cap on the summary text
 * @param {number} [options.maxTranscriptChars]                   Soft cap on the transcript handed over
 * @returns {(input?: { messages?: any[], reason?: string, signal?: AbortSignal }) => Promise<{ summary: string, usage: KernelUsage|null }>}
 */
export function createGatewaySummarizer({
  gateway,
  modelId = "",
  systemPrompt = COMPACTION_SYSTEM_PROMPT,
  thinkingLevel = "off",
  maxSummaryChars = COMPACTION_DEFAULTS.maxSummaryChars,
  maxTranscriptChars = COMPACTION_DEFAULTS.maxTranscriptChars,
} = {}) {
  if (!gateway || typeof gateway.stream !== "function") {
    throw new Error("createGatewaySummarizer 需要带 stream() 的 gateway");
  }
  const summaryCap = Number.isFinite(maxSummaryChars) && maxSummaryChars > 0
    ? maxSummaryChars
    : COMPACTION_DEFAULTS.maxSummaryChars;
  const transcriptCap = Number.isFinite(maxTranscriptChars) && maxTranscriptChars > 0
    ? maxTranscriptChars
    : COMPACTION_DEFAULTS.maxTranscriptChars;

  /**
   * @param {{ messages?: any[], reason?: string, signal?: AbortSignal }} [input]
   * @returns {Promise<{ summary: string, usage: KernelUsage|null }>}
   */
  return async function summarize({ messages = [], reason = "", signal } = {}) {
    const list = Array.isArray(messages) ? messages : [];
    const transcript = clipTranscript(
      list.map(renderMessage).filter(Boolean).join("\n\n"),
      transcriptCap,
    );
    const header = [
      reason ? `压缩原因：${reason}` : "",
      "请把下面这段对话记录压缩成可继续工作的摘要。",
    ].filter(Boolean).join("\n");
    const userPrompt = `${header}\n\n<<<对话记录开始>>>\n${transcript}\n<<<对话记录结束>>>`;

    let text = "";
    /** @type {KernelUsage|null} */
    let usage = null;
    /** @type {any} */
    let finishMessage = null;

    const stream = gateway.stream({
      modelId: modelId || undefined,
      system: systemPrompt,
      messages: [{ role: "user", content: userPrompt, timestamp: Date.now() }],
      tools: [],
      thinkingLevel: thinkingLevel || "off",
      ...(signal ? { signal } : {}),
    });

    for await (const event of stream) {
      if (!event || typeof event !== "object") continue;
      if (event.type === "text_delta") {
        text += asText(event.delta);
      } else if (event.type === "usage") {
        if (event.usage) usage = event.usage;
      } else if (event.type === "finish") {
        finishMessage = event.message ?? null;
      } else if (event.type === "error") {
        throw new Error(asText(event.message) || "摘要模型调用失败");
      }
    }

    if (!text.trim() && finishMessage) text = renderContentBlocks(finishMessage.content);
    if (!usage && finishMessage?.usage) usage = finishMessage.usage;

    let summary = text.trim();
    if (summary.length > summaryCap) summary = `${summary.slice(0, summaryCap).trimEnd()}…`;
    return { summary, usage: usage || null };
  };
}

/** Index of the LAST compaction entry on a branch, or -1. */
function lastCompactionIndex(branch) {
  for (let i = branch.length - 1; i >= 0; i -= 1) {
    if (branch[i]?.kind === ENTRY_KINDS.COMPACTION) return i;
  }
  return -1;
}

/**
 * Decides whether to compact, summarises, and writes the `compaction` entry.
 *
 * Decision order (contract §P2-A.3, asserted by tests):
 *   too_short → throttled → below_threshold → summary_failed / empty_summary → compacted.
 */
export class Compactor {
  /**
   * @param {object} options
   * @param {any} options.session                          KernelSession (getBranch / append / messagesForModel)
   * @param {(input: { messages: any[], reason: string }) => Promise<{ summary?: string, usage?: KernelUsage|null }>|{ summary?: string, usage?: KernelUsage|null }>} options.summarize
   * @param {number} [options.keepRecentMessages]          Trailing message entries kept verbatim (>= 1)
   * @param {number} [options.threshold]                   Compaction trigger ratio
   * @param {number} options.contextWindow                 Provider context window (must be > 0)
   * @param {number} [options.maxOutputTokens]             Reply tokens reserved by the budget
   * @param {number} [options.reserveTokens]               Extra budget headroom
   * @param {number} [options.minStepsBetweenCompactions]  New message entries required between auto compactions
   */
  constructor({
    session,
    summarize,
    keepRecentMessages = COMPACTION_DEFAULTS.keepRecentMessages,
    threshold = COMPACTION_DEFAULTS.threshold,
    contextWindow,
    maxOutputTokens = 0,
    reserveTokens = 0,
    minStepsBetweenCompactions = COMPACTION_DEFAULTS.minStepsBetweenCompactions,
  } = {}) {
    if (
      !session
      || typeof session.getBranch !== "function"
      || typeof session.append !== "function"
      || typeof session.messagesForModel !== "function"
    ) {
      throw new Error("Compactor 需要带 getBranch()/append()/messagesForModel() 的 session");
    }
    if (typeof summarize !== "function") throw new Error("Compactor 需要 summarize 函数");
    const window = Number(contextWindow);
    if (!Number.isFinite(window) || window <= 0) throw new Error("Compactor 需要正数 contextWindow");
    const keep = Number(keepRecentMessages);
    if (!Number.isFinite(keep) || keep < 1) throw new Error("keepRecentMessages 至少为 1");
    const throttleSteps = Number(minStepsBetweenCompactions);
    const ratio = Number(threshold);

    this.session = session;
    this.summarize = summarize;
    this.keepRecentMessages = Math.floor(keep);
    this.threshold = Number.isFinite(ratio) ? ratio : COMPACTION_DEFAULTS.threshold;
    this.contextWindow = window;
    this.maxOutputTokens = Number.isFinite(Number(maxOutputTokens)) ? Number(maxOutputTokens) : 0;
    this.reserveTokens = Number.isFinite(Number(reserveTokens)) ? Number(reserveTokens) : 0;
    this.minStepsBetweenCompactions = Number.isFinite(throttleSteps) && throttleSteps >= 0
      ? Math.floor(throttleSteps)
      : COMPACTION_DEFAULTS.minStepsBetweenCompactions;
    /** Transient re-entrancy guard (no persisted state): a concurrent caller is throttled. */
    this._running = false;
  }

  /**
   * Compact the session if the contract's policy says so.
   *
   * @param {object} [options]
   * @param {any[]|null} [options.messages]   Messages of the current request (defaults to `session.messagesForModel()`)
   * @param {string} [options.system]         System prompt of the current request
   * @param {any[]} [options.tools]           Tool specs of the current request
   * @param {Partial<KernelUsage>|null} [options.lastUsage]  Provider-reported usage of the previous call
   * @param {number} [options.step]           Informational turn step number
   * @param {boolean} [options.force]         Skip the throttle and the threshold check
   * @param {string} [options.reason]         Compaction reason recorded on the entry
   * @returns {Promise<CompactionOutcome>}
   */
  async maybeCompact({
    messages = null,
    snapshot,
    signal,
    system = "",
    tools = [],
    lastUsage = null,
    step = 0,
    force = false,
    reason = "auto",
  } = {}) {
    if (this._running) return { compacted: false, reason: "throttled" };
    this._running = true;
    try {
      return await this._maybeCompact({ messages, snapshot, signal, system, tools, lastUsage, step, force, reason });
    } finally {
      this._running = false;
    }
  }

  /**
   * @param {object} input
   * @returns {Promise<CompactionOutcome>}
   */
  async _maybeCompact({ messages, snapshot, signal, system, tools, lastUsage, force, reason }) {
    const session = this.session;
    if (signal?.aborted) return { compacted: false, reason: "aborted" };
    snapshot ??= session.modelSnapshot?.();
    const branch = snapshot?.branch ?? session.getBranch();
    const originalLeaf = snapshot?.leafEntryId ?? session.leafEntryId;
    const messageEntries = branch.filter((entry) => entry?.kind === ENTRY_KINDS.MESSAGE);

    /* 2. throttle: enough brand-new message entries since the last compaction? */
    const lastCompaction = lastCompactionIndex(branch);
    if (!force && lastCompaction >= 0) {
      const newSince = branch
        .slice(lastCompaction + 1)
        .filter((entry) => entry?.kind === ENTRY_KINDS.MESSAGE).length;
      if (newSince < this.minStepsBetweenCompactions) {
        return { compacted: false, reason: "throttled" };
      }
    }

    if (messageEntries.length <= this.keepRecentMessages) {
      return { compacted: false, reason: "too_short" };
    }

    /* 3. budget: is the request actually close to the window? */
    const currentMessages = messages ?? snapshot?.messages ?? session.messagesForModel();
    const budget = new TokenBudget({
      contextWindow: this.contextWindow,
      maxOutputTokens: this.maxOutputTokens,
      reserveTokens: this.reserveTokens,
      threshold: this.threshold,
    });
    const measured = budget.measure({ system, messages: currentMessages, tools, lastUsage });
    if (!force && !measured.shouldCompact) {
      return { compacted: false, reason: "below_threshold", measured };
    }

    /* 4. the tail stays verbatim: keepFromEntryId is the first kept message entry */
    let first = messageEntries.length - this.keepRecentMessages;
    // An assistant tool call and every reply in its batch form one wire unit.
    while (first > 0 && messageEntries[first].payload?.message?.role === "tool") first--;
    if (first === 0) return { compacted: false, reason: "too_short", measured };
    const keepFromEntryId = messageEntries[first]?.entryId ?? null;
    if (!keepFromEntryId) return { compacted: false, reason: "too_short" };

    /* 5. summarise */
    const effectiveReason = force ? "manual" : String(reason || "auto");
    /** @type {any} */
    let summaryResult;
    try {
      summaryResult = await this.summarize({ messages: currentMessages, reason: effectiveReason, signal });
    } catch (err) {
      return {
        compacted: false,
        reason: "summary_failed",
        error: String(err?.message || err),
        measured,
      };
    }
    if (signal?.aborted) return { compacted: false, reason: "aborted", measured };
    if (session.leafEntryId !== originalLeaf) return { compacted: false, reason: "stale", measured };
    const summary = typeof summaryResult?.summary === "string" ? summaryResult.summary.trim() : "";
    /** @type {KernelUsage|null} */
    const usage = summaryResult?.usage && typeof summaryResult.usage === "object" ? summaryResult.usage : null;
    if (!summary) return { compacted: false, reason: "empty_summary", measured };

    /* 6. persist the compaction entry (replaces the older history on replay) */
    const entry = session.append(ENTRY_KINDS.COMPACTION, {
      summary,
      keepFromEntryId,
      reason: effectiveReason,
      ...(usage ? { usage } : {}),
    });

    return {
      compacted: true,
      reason: force ? "force" : String(reason || "auto"),
      entry,
      summary,
      keepFromEntryId,
      measured,
      ...(usage ? { usage } : {}),
    };
  }
}

/** Build one compactor per run. Usage belongs to the latest request on
 * this branch and model, never a running turn total or the parent task. */
export function createTurnCompactor({ session, gateway, model }) {
  const compactor = new Compactor({
    session,
    summarize: createGatewaySummarizer({ gateway, modelId: model.id }),
    contextWindow: Number(model.contextWindow) > 0 ? Number(model.contextWindow) : 128000,
    maxOutputTokens: Number(model.maxTokens) || 0,
  });
  return async ({ snapshot, system, tools, signal }) => {
    const previous = snapshot.branch.findLast((entry) =>
      entry.kind === ENTRY_KINDS.COMPACTION || entry.kind === ENTRY_KINDS.MODEL_CHANGE ||
      entry.payload?.message?.role === "assistant");
    const message = previous?.payload?.message;
    return compactor.maybeCompact({
      snapshot, system, tools, signal,
      lastUsage: message?.model === model.id ? message?.usage : null,
    });
  };
}

export default Compactor;
