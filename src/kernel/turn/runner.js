/**
 * AgentFusion Kernel v1 — TurnRunner (P1).
 *
 * A turn is: model stream → assistant message → (tool calls | auto-continue) →
 * next step, repeated until the model stops, the step budget is exhausted, an
 * error happens or the turn is aborted. All persistence goes through
 * `KernelSession.appendMessage()`; all model traffic through
 * `ModelGateway.stream()`; all tool calls through `ToolExecutor.executeBatch()`.
 *
 * Contract: docs/KERNEL_P1_CONTRACT.md §D. Shared shapes: src/kernel/contracts.js.
 */
import {
  KERNEL_DEFAULTS,
  STOP_REASONS,
  emptyUsage,
  newId,
  previewText,
  sumUsage,
} from "../contracts.js";
import { createTurnBudget, createTurnCompactor } from "../context/compactor.js";
import { createImageFilter, hasImage, historicalToolMessage, inputMessages } from "../model/tool_images.js";
import { setTimeout as delay } from "node:timers/promises";
import { runModelStep } from "./model_step.js";
import { createFailureTracker, prepareToolBatch } from "./tool_batch.js";
import { recoveryText } from "../tools/recovery.js";
import { createTruncationTracker, detectTruncatedToolCall, TRUNCATED_TOOL_CALL_PROMPT, TRUNCATED_TOOL_CALL_STOP_PROMPT } from "./truncated_tool_call.js";
import { createEventLoopLagMonitor } from "./retry_policy.js";

/** Synthetic user message appended after a length-truncated reply. */
const AUTO_CONTINUE_PROMPT = "请从上次中断处继续。";

/** Synthetic user message appended when the model announced a step but called no tool. */
const ANNOUNCE_NUDGE_PROMPT =
  "你的消息宣布了下一步，但没有调用工具，所以那一步没有发生。现在用工具把它执行；如果确实没有剩余工作，用一句话说明。";

/** Max characters kept in TurnToolCallRecord.args_preview. */
const ARGS_PREVIEW_CHARS = 800;

/**
 * H-15: default inactivity timeout — a model stream that emits no event for
 * this long is aborted (ms). Overridable per runner (`inactivityTimeoutMs`)
 * or through `FUSION_KERNEL_INACTIVITY_TIMEOUT_MS`. Lives here rather than
 * in `contracts.KERNEL_DEFAULTS` because the constant belongs to the turn
 * loop's stream handling, which is the only consumer.
 */
export const DEFAULT_INACTIVITY_TIMEOUT_MS = (() => {
  const raw = Number(process.env.FUSION_KERNEL_INACTIVITY_TIMEOUT_MS);
  return Number.isFinite(raw) && raw > 0 ? Math.floor(raw) : 120_000;
})();

/* ------------------------------------------------------------------ helpers */

/** @param {any} value @returns {boolean} */
function isPlainObject(value) {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

/** @param {unknown} reason @param {string} fallback @returns {string} */
function abortReasonText(reason, fallback) {
  if (reason === undefined || reason === null) return fallback;
  if (typeof reason === "string") return reason.trim() ? reason : fallback;
  if (typeof reason === "object") {
    const name = String(/** @type {any} */ (reason).name || "");
    const message = String(/** @type {any} */ (reason).message || "");
    // `AbortController.abort()` without a reason yields a DOMException named
    // AbortError whose message is an implementation detail; use the documented
    // default instead of leaking "This operation was aborted".
    if (name === "AbortError") return message && message !== "This operation was aborted" ? message : fallback;
    if (message) return message;
  }
  const text = String(reason);
  return text.trim() ? text : fallback;
}

/**
 * Text of a message content value: string, or the concatenation of its
 * `text` blocks (thinking / tool_call / image blocks contribute nothing).
 * @param {any} content
 * @returns {string}
 */
function contentText(content) {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  return content
    .filter((block) => block && block.type === "text")
    .map((block) => String(block.text ?? ""))
    .join("");
}

/**
 * Normalise a tool result's `content` into a block array.
 * @param {any} content
 * @returns {Array<Record<string, any>>}
 */
function normalizeContentBlocks(content) {
  if (typeof content === "string") return content ? [{ type: "text", text: content }] : [];
  if (Array.isArray(content)) return content.filter((block) => block && typeof block === "object");
  if (isPlainObject(content)) return [content];
  return [];
}

/**
 * Normalise the `input` argument of `run()` into a user message (or null when empty).
 * @param {string | Record<string, any> | null | undefined} input
 * @param {() => number} now
 * @returns {Record<string, any> | null}
 */
function normalizeInput(input, now) {
  if (input === null || input === undefined) return null;
  if (typeof input === "string") {
    if (!input.trim()) return null;
    return { role: "user", content: input, timestamp: now() };
  }
  if (!isPlainObject(input)) return null;
  const message = { ...input };
  if (!message.role) message.role = "user";
  const content = message.content;
  const empty = content === null || content === undefined
    || (typeof content === "string" && !content.trim())
    || (Array.isArray(content) && content.length === 0);
  return empty ? null : message;
}

/** `JSON.stringify(args)` truncated to ARGS_PREVIEW_CHARS. @param {any} args @returns {string} */
function previewArgs(args) {
  try {
    const text = JSON.stringify(args ?? {});
    return text.length > ARGS_PREVIEW_CHARS ? `${text.slice(0, ARGS_PREVIEW_CHARS)}…` : text;
  } catch {
    return "";
  }
}

/* ----------------------------------------------------- announced-next-step */

const ANNOUNCE_ZH_RE = /^(我|让我)(这就|马上|立刻|立即|现在|先|来|去|开始|接着|继续)|^让我|^正在|^稍等/;
const ANNOUNCE_EN_RE = /^(let me|let's|i'll|i will|i'm going to|i am going to|going to)/i;
const ANNOUNCE_EXCLUDE_RE =
  /如果|要是|的话|是否|要不要|\bif\s|whether|would you|should i|want me|先到这|先这样|先停|盯着|关注|留意|等你|让我知道/i;

/**
 * True when an assistant reply *announces* a next step it never actually took
 * (because it stopped without a tool call). See docs/KERNEL_P1_CONTRACT.md §D 2d.
 *
 * @param {string} text
 * @returns {boolean}
 */
export function announcedNextStep(text) {
  const raw = String(text ?? "").trim();
  if (!raw) return false;

  // Last sentence, punctuation kept (so a trailing "?" still disqualifies it).
  const chunks = raw
    .split(/(?<=[。！？!?\n])|(?<=\.)(?=\s|$)/)
    .map((chunk) => chunk.trim())
    .filter(Boolean);
  const lastSentence = chunks.length ? chunks[chunks.length - 1] : raw;

  if (/[?？]$/.test(lastSentence.replace(/[\s*`]+$/g, ""))) return false;
  if (ANNOUNCE_EXCLUDE_RE.test(lastSentence)) return false;

  if (/[:：]$/.test(raw.replace(/[\s*`]+$/g, ""))) return true;

  const clauses = lastSentence.split(/[，,；;：:]\s*/).map((part) => part.trim()).filter(Boolean);
  const lastClause = clauses.length ? clauses[clauses.length - 1] : lastSentence;
  return ANNOUNCE_ZH_RE.test(lastClause) || ANNOUNCE_EN_RE.test(lastClause);
}

/* ------------------------------------------------------------------- runner */

export class TurnRunner {
  /**
   * @param {object} options
   * @param {any} options.session              KernelSession
   * @param {any} options.gateway              ModelGateway (needs `stream(request)`)
   * @param {any} options.tools                ToolExecutor (needs `executeBatch(calls, opts)`)
   * @param {string | (() => string)} [options.systemPrompt]
   * @param {any[] | (() => any[])} [options.toolSpecs]
   * @param {string} [options.modelId]
   * @param {string} [options.thinkingLevel]
   * @param {object} [options.contextModel] Enables automatic compaction on this session.
   * @param {string} [options.finalReportPrompt] Reserve the last step for text only.
   * @param {number} [options.maxSteps]
   * @param {number} [options.maxAutoContinue]
   * @param {number} [options.maxAnnouncedContinues]
   * @param {number} [options.maxRetries]
   * @param {number} [options.retryDelayMs]
   * @param {number} [options.inactivityTimeoutMs] H-15: abort a model step whose stream stays silent this long (0 disables).
   * @param {() => number} [options.now]
   * @param {(ms: number) => Promise<void>} [options.sleep]
   * @param {{ onBeforeModel?: Function, onStepEnd?: Function }} [options.hooks]
   */
  constructor(options = {}) {
    const {
      session,
      gateway,
      tools,
      systemPrompt = "",
      toolSpecs = () => [],
      modelId = "",
      thinkingLevel = null,
      maxSteps = KERNEL_DEFAULTS.maxSteps,
      maxAutoContinue = KERNEL_DEFAULTS.maxAutoContinue,
      maxAnnouncedContinues = KERNEL_DEFAULTS.maxAnnouncedContinues,
      maxRetries = KERNEL_DEFAULTS.maxRetries,
      retryDelayMs = KERNEL_DEFAULTS.retryDelayMs,
      inactivityTimeoutMs = DEFAULT_INACTIVITY_TIMEOUT_MS,
      now = () => Date.now(),
      sleep = (ms, signal) => delay(ms, undefined, { signal }).catch((err) => {
        if (!signal.aborted) throw err;
      }),
      hooks = {},
    } = options;

    if (!session) throw new Error("TurnRunner 需要 session");
    if (!gateway || typeof gateway.stream !== "function") throw new Error("TurnRunner 需要带 stream() 的 gateway");
    if (!tools || typeof tools.executeBatch !== "function") throw new Error("TurnRunner 需要带 executeBatch() 的 tools");

    this.contextModel = options.contextModel;
    this.budget = this.contextModel ? createTurnBudget(this.contextModel) : null;
    this.compact = this.contextModel
      ? createTurnCompactor({ session, gateway, model: this.contextModel, budget: this.budget })
      : null;
    this.finalReportPrompt = options.finalReportPrompt || "";
    this.session = session;
    this.gateway = gateway;
    this.tools = tools;
    this.systemPrompt = systemPrompt;
    this.toolSpecs = toolSpecs;
    this.modelId = modelId;
    this.thinkingLevel = thinkingLevel;
    this.maxSteps = Number.isFinite(maxSteps) ? maxSteps : KERNEL_DEFAULTS.maxSteps;
    this.maxAutoContinue = Number.isFinite(maxAutoContinue) ? maxAutoContinue : KERNEL_DEFAULTS.maxAutoContinue;
    this.maxAnnouncedContinues = Number.isFinite(maxAnnouncedContinues)
      ? maxAnnouncedContinues
      : KERNEL_DEFAULTS.maxAnnouncedContinues;
    this.maxRetries = Number.isFinite(maxRetries) ? maxRetries : KERNEL_DEFAULTS.maxRetries;
    this.retryDelayMs = Number.isFinite(retryDelayMs) ? retryDelayMs : KERNEL_DEFAULTS.retryDelayMs;
    this.inactivityTimeoutMs = Number.isFinite(inactivityTimeoutMs) ? Math.max(0, inactivityTimeoutMs) : DEFAULT_INACTIVITY_TIMEOUT_MS;
    this.now = typeof now === "function" ? now : () => Date.now();
    this.sleep = typeof sleep === "function" ? sleep : async () => {};
    this.hooks = isPlainObject(hooks) ? hooks : {};

    /** @type {{ steering: string[], abort: (reason?: any) => void } | null} */
    this._active = null;
    /** Serialises concurrent run() calls on one instance. @type {Promise<any>} */
    this._tail = Promise.resolve();
  }

  /** True while a turn is executing. */
  get isRunning() {
    return Boolean(this._active);
  }

  /**
   * Queue a steering message. Folded into the history as a synthetic user
   * message after the current step's tool results and before the next model
   * call. Returns false when no turn is running.
   * @param {string} text
   * @returns {boolean}
   */
  steer(text) {
    const turn = this._active;
    if (!turn) return false;
    turn.steering.push(String(text ?? ""));
    return true;
  }

  /**
   * Abort the running turn (stream + remaining steps).
   * @param {any} [reason]
   * @returns {boolean}
   */
  abort(reason = "turn aborted") {
    const turn = this._active;
    if (!turn) return false;
    turn.abort(reason);
    return true;
  }

  /**
   * Run one turn. Concurrent calls on the same instance are queued.
   * @param {{ input?: string | Record<string, any>, signal?: AbortSignal, onEvent?: (event: any) => void, onUpdate?: (update: any) => void }} [options]
   * @returns {Promise<import("../contracts.js").TurnResult>}
   */
  async run({ input, signal, onEvent, onUpdate } = {}) {
    const previous = this._tail;
    let release;
    const gate = new Promise((resolve) => {
      release = resolve;
    });
    this._tail = previous.then(() => gate);
    await previous;
    try {
      return await this._runTurn({ input, signal, onEvent, onUpdate });
    } finally {
      release();
    }
  }

  /**
   * @param {{ input?: any, signal?: AbortSignal, onEvent?: (event: any) => void, onUpdate?: (update: any) => void }} args
   * @returns {Promise<import("../contracts.js").TurnResult>}
   */
  async _runTurn({ input, signal, onEvent } = {}) {
    const session = this.session;
    const now = () => this.now();
    const startedAt = now();
    const turnId = newId("turn");
    const model = this.modelId || session.modelId || null;

    const emit = (event) => {
      if (typeof onEvent !== "function") return;
      try {
        onEvent(event);
      } catch {
        /* a throwing listener must never break the turn */
      }
    };

    const controller = new AbortController();
    /** @type {string|null} */
    let abortReason = null;
    const abortWith = (reason) => {
      const text = abortReasonText(reason, "turn aborted");
      if (abortReason === null) abortReason = text;
      if (!controller.signal.aborted) {
        try {
          controller.abort(text);
        } catch {
          /* ignore */
        }
      }
    };
    const isAborted = () => controller.signal.aborted || signal?.aborted === true;

    const turn = { steering: [], abort: (reason) => abortWith(reason) };
    this._active = turn;
    // H-15 (c): local event-loop lag for the whole turn; sampled when a model
    // step fails so a local stall is not blamed on the provider.
    const lagMonitor = createEventLoopLagMonitor();

    const onExternalAbort = () => abortWith(signal?.reason);
    if (signal) {
      if (signal.aborted) abortWith(signal.reason);
      else signal.addEventListener("abort", onExternalAbort, { once: true });
    }

    /* ----------------------------------------------------- turn accumulators */
    /** @type {string[]} */
    const segments = [];
    /** @type {string[]} */
    const textDeltas = [];
    /** @type {string[]} */
    const toolsUsed = [];
    /** @type {import("../contracts.js").TurnToolCallRecord[]} */
    const toolCalls = [];
    let usage = emptyUsage();
    /** @type {any} */
    let usageRaw = null;
    /** @type {string|null} */
    let error = null;
    let aborted = false;
    let steps = 0;
    let autoContinueCount = 0;
    let announcedContinues = 0;
    let toolRepairs = 0;
    // H-14: consecutive-truncation bookkeeping (reset by steering and by any
    // non-truncated step). Distinct from `toolRepairs`, which is the generic
    // per-turn budget for malformed batches.
    const truncationTracker = createTruncationTracker();
    let repeatedFailure = false;
    let trackFailures = createFailureTracker();
    /** @type {"completed"|"max_steps"|"error"|"aborted"|null} */
    let exit = null;

    const flushSteering = () => {
      while (turn.steering.length) {
        const text = turn.steering.shift();
        if (!text.trim()) continue;
        repeatedFailure = false;
        trackFailures = createFailureTracker();
        // A user steer breaks the run of truncated calls too.
        truncationTracker.reset();
        session.appendMessage({ role: "user", content: text, synthetic: true, timestamp: now() });
        emit({ type: "steered", text });
      }
    };

    const callHook = async (name, payload) => {
      const hook = this.hooks?.[name];
      if (typeof hook !== "function") return;
      try {
        await hook(payload);
      } catch {
        /* hooks are advisory; a failure must not break the turn */
      }
    };

    /**
     * Snapshot memo (per turn): leafEntryId → messagesForModel() result.
     * Entries are append-only and immutable, so the message list derivable at
     * a given leaf never changes; every append moves the leaf, so a cache hit
     * is provably the same derivation the row-at-a-time walk would rebuild.
     * Used for session facades without modelSnapshot(), including hooks that
     * request another derivation without advancing the branch.
     * @type {Map<string|null, any[]>}
     */
    const leafMemo = new Map();
    // Keep pixels only through the next model step (including transport retries).
    // Persist text and artifact links, so snapshots/branches never copy the base64.
    const pendingImages = new Map();
    const withImages = (messages) => {
      if (!pendingImages.size) return messages;
      const out = messages.slice();
      for (let i = out.length - 1; i >= 0; i--) {
        const message = out[i];
        if (message.role === "assistant") break; // call IDs can repeat across steps
        if (message.role !== "tool") continue;
        const pending = pendingImages.get(message.toolCallId);
        if (pending && pending.toolName === message.toolName && pending.timestamp === message.timestamp) {
          out[i] = { ...message, content: pending.content };
        }
      }
      return out;
    };
    const deriveMessages = () => {
      const leaf = session.leafEntryId ?? null;
      const cached = leafMemo.get(leaf);
      if (cached) return cached;
      const derived = session.messagesForModel();
      if (leafMemo.size >= 64) leafMemo.clear();
      leafMemo.set(leaf, derived);
      return derived;
    };

    try {
      /* 1. announce the turn */
      emit({ type: "start", model });

      const userMessage = normalizeInput(input, now);
      if (userMessage && !isAborted()) {
        // An input that cannot fit even on its own must not poison subsequent
        // turns. Never summarize away the user's current request.
        const incoming = this.budget?.measure({
          messages: [...inputMessages({ messages: [userMessage] }, this.contextModel)],
        });
        if (incoming?.overBudget) {
          error = `输入超出上下文预算（${incoming.estimatedTokens}/${incoming.availableInputTokens} tokens），请缩短输入或减少附件。`;
          exit = "error";
        } else {
          session.appendMessage(userMessage);
        }
      }

      /* 2. step loop */
      while (!exit && steps < this.maxSteps) {
        if (isAborted()) {
          exit = "aborted";
          break;
        }
        // Steering queued during the previous step lands here: after that step's
        // tool results are persisted, before this step's model call.
        if (steps > 0) flushSteering();

        const reporting = repeatedFailure || Boolean(this.finalReportPrompt && steps === this.maxSteps - 1);
        if (reporting) {
          const content = repeatedFailure
            ? "相同工具调用已连续失败。停止调用，简述已完成操作、未解决的原因和下一步所需信息。"
            : this.finalReportPrompt;
          session.appendMessage({ role: "user", content, synthetic: true, timestamp: now() });
        }
        const specs = reporting ? [] : (typeof this.toolSpecs === "function" ? this.toolSpecs() : this.toolSpecs) ?? [];
        const systemPrompt = typeof this.systemPrompt === "function" ? this.systemPrompt() ?? "" : this.systemPrompt ?? "";
        let snapshot = session.modelSnapshot?.();
        let messages = snapshot?.messages ?? deriveMessages();
        const request = { system: systemPrompt, tools: specs, signal: controller.signal };
        // A hook may add messages or compact the session. Budget the resulting
        // request, including ephemeral images, immediately before dispatch.
        if (this.hooks.onBeforeModel) {
          await callHook("onBeforeModel", {
            turnId, step: steps + 1, modelId: model, ...request, messages,
          });
          if (!snapshot || session.leafEntryId !== snapshot.leafEntryId) {
            snapshot = session.modelSnapshot?.();
            messages = snapshot?.messages ?? deriveMessages();
          } else if (this.compact) {
            // A hook can edit its view in place. It no longer qualifies for
            // the immutable branch / tool-spec estimate caches.
            messages = messages.slice();
            request.tools = specs.slice();
          }
        }
        let promptEstimate;
        if (this.compact) {
          const outcome = await this.compact({ snapshot, messages, ...request, withImages });
          if (isAborted()) {
            exit = "aborted";
            break;
          }
          if (outcome.usage) {
            usage = sumUsage(usage, outcome.usage);
            emit({ type: "usage_sample", usage, stepUsage: outcome.usage, model });
          }
          if (["summary_failed", "empty_summary"].includes(outcome.reason)) {
            emit({ type: "compaction_failed", error: outcome.error || "摘要为空" });
          }
          const measured = outcome.finalMeasurement;
          if (measured.overBudget) {
            error = `上下文超出输入预算（${measured.effectiveTokens}/${measured.availableInputTokens} tokens），请缩短输入或减少附件、工具。`;
            if (outcome.error) error += ` 压缩失败：${outcome.error}`;
            exit = "error";
            break;
          }
          promptEstimate = measured.estimatedTokens;
          request.maxOutputTokens = outcome.maxOutputTokens;
          messages = outcome.messages;
        } else {
          messages = withImages(messages);
        }

        textDeltas.length = 0;
        const step = await runModelStep({
          gateway: this.gateway,
          request: {
            ...request, messages, sessionKey: session.id,
            modelId: model || undefined,
            ...(this.thinkingLevel ? { thinkingLevel: this.thinkingLevel } : {}),
          },
          maxRetries: this.maxRetries, retryDelayMs: this.retryDelayMs,
          sleep: this.sleep, now, emit, textDeltas,
          // H-15 (b): a stream that goes silent is aborted like a user abort.
          inactivityTimeoutMs: this.inactivityTimeoutMs, lagMonitor,
          onInactivity: () => abortWith("model stream inactive"),
        });
        pendingImages.clear();
        if (isAborted() || step.aborted) {
          exit = "aborted";
          break;
        }
        if (step.error) {
          error = step.error;
          exit = "error";
          break;
        }
        const { message: assistantMessage, usageRaw: stepUsageRaw } = step;
        const stepUsage = assistantMessage.usage;
        const reason = assistantMessage.stopReason;
        if (reason === STOP_REASONS.ERROR || reason === STOP_REASONS.ABORTED) {
          exit = reason;
          error = assistantMessage.errorMessage || (exit === "aborted" ? "turn aborted" : "模型请求失败");
          break;
        }
        const prepared = prepareToolBatch(assistantMessage);
        if (!prepared.error && !prepared.calls.length && !contentText(prepared.content).trim()) {
          error = reason === STOP_REASONS.LENGTH ? "模型输出被截断，未返回有效内容" : "模型返回了空响应";
          exit = "error";
          break;
        }
        // H-14: is this a tool call cut off mid-arguments (output budget ran
        // out: finish_reason=length, or argument JSON left open)? The existing
        // repair path below already re-sends a malformed batch once; the
        // tracker adds the *distinction* the generic path lacks — a confident
        // truncation gets the targeted prompt, and the SAME cut-off call
        // twice in a row stops the turn instead of burning more steps.
        //
        // Only the confident signals count towards "consecutive": an
        // adapter `argumentsError` can be a structurally broken payload the
        // generic repair handles fine, so it stays on the generic path and
        // does not trip the stop rule (keeps "two different malformed batches
        // → repaired → success" working).
        const detection = detectTruncatedToolCall({ message: assistantMessage });
        const truncated = detection.truncated && detection.reason !== "arguments_error";
        // Non-truncated / non-confident steps reset the consecutive run.
        const trunc = truncated
          ? truncationTracker.record({ message: assistantMessage })
          : (truncationTracker.reset(), { retry: false, consecutive: 0 });

        usageRaw = stepUsageRaw;
        usage = sumUsage(usage, stepUsage);
        steps += 1;
        if (prepared.error || (reporting && prepared.calls.length)) {
          emit({ type: "usage_sample", usage, stepUsage, model });
          if (truncated && !trunc.retry) {
            // H-14: the SAME oversized call was cut off twice in a row —
            // re-sending it again cannot succeed. Stop, and tell the model to
            // stop re-sending it.
            error = prepared.error;
            exit = "error";
            session.appendMessage({
              role: "user", synthetic: true, timestamp: now(),
              content: `${prepared.error}。${TRUNCATED_TOOL_CALL_STOP_PROMPT}`,
            });
            emit({ type: "truncated_tool_call_stop", consecutive: trunc.consecutive, error: prepared.error });
            break;
          }
          if (reporting || steps >= this.maxSteps || toolRepairs >= KERNEL_DEFAULTS.maxToolRepairs) {
            error = repeatedFailure ? "相同工具调用连续失败" : reporting ? "max_steps" : prepared.error;
            exit = "error";
            break;
          }
          toolRepairs += 1;
          emit({ type: "retry", attempt: toolRepairs, maxAttempts: KERNEL_DEFAULTS.maxToolRepairs, error: prepared.error });
          session.appendMessage({
            role: "user", synthetic: true, timestamp: now(),
            content: truncated
              ? `${prepared.error}。本批工具均未执行。${TRUNCATED_TOOL_CALL_PROMPT}`
              : prepared.error + "。本批工具均未执行，请缩小批次并重新发出完整调用。",
          });
          continue;
        }

        toolRepairs = 0;
        const { content, calls: toolCallBlocks } = prepared;
        assistantMessage.content = content;
        if (promptEstimate !== undefined) assistantMessage.promptEstimate = promptEstimate;
        textDeltas.length = 0;
        session.appendMessage(assistantMessage);

        const stepText = contentText(content);
        if (stepText.trim()) {
          segments.push(stepText);
          emit({ type: "text_segment", text: stepText });
        }

        emit({ type: "usage_sample", usage, stepUsage, model });
        const finishStep = () => callHook("onStepEnd", {
          turnId, step: steps, message: assistantMessage, text: stepText, toolCalls: toolCallBlocks,
        });

        /* 2d. no tool calls → auto-continue / announced nudge / done */
        if (toolCallBlocks.length === 0) {
          await finishStep();
          if (isAborted()) {
            exit = "aborted";
            break;
          }
          if (turn.steering.length) continue;
          const stopReason = assistantMessage.stopReason;
          if (stopReason === STOP_REASONS.LENGTH) {
            if (autoContinueCount >= this.maxAutoContinue || steps >= this.maxSteps) {
              error = "模型输出被截断，已达自动续写或步数上限，任务未完成";
              exit = "error";
              break;
            }
            autoContinueCount += 1;
            session.appendMessage({
              role: "user",
              content: AUTO_CONTINUE_PROMPT,
              synthetic: true,
              timestamp: now(),
            });
            continue;
          }
          if (
            !reporting && stopReason === STOP_REASONS.STOP
            && announcedContinues < this.maxAnnouncedContinues
            && announcedNextStep(stepText)
          ) {
            announcedContinues += 1;
            session.appendMessage({
              role: "user",
              content: ANNOUNCE_NUDGE_PROMPT,
              synthetic: true,
              timestamp: now(),
            });
            continue;
          }
          exit = "completed";
          break;
        }

        /* 2e. tool calls → execute the batch, persist one tool message per result */
        const batch = [];
        const records = [];
        for (const block of toolCallBlocks) {
          const { id, name, args } = block;
          emit({ type: "tool_start", tool: name, args, toolCallId: id });
          const record = {
            tool_call_id: id,
            name,
            args,
            args_preview: previewArgs(args),
            started_at: now(),
            ok: null,
            ms: null,
          };
          records.push(record);
          toolCalls.push(record);
          batch.push({ id, name, args });
        }

        let results;
        try {
          results = await this.tools.executeBatch(batch, {
            signal: controller.signal,
            context: { sessionId: session.id, turnId, cwd: session.cwd },
          });
        } catch (err) {
          error = `工具批量执行失败：${err?.message || err}`;
          exit = "error";
        }

        const resultList = Array.isArray(results) ? results : [];
        /**
         * Build the whole tool-message batch first, then persist it in ONE
         * transaction (session.appendMessages), then report per result. The
         * per-channel event order is unchanged: one tool_end per call in call
         * order, one entry_appended per message in append order.
         * @type {Array<{ record: any, toolName: string, toolCallId: string, isError: boolean, durationMs: number, summary: string, message: any }>}
         */
        const toolResults = [];
        for (let index = 0; index < batch.length; index += 1) {
          const call = batch[index];
          const record = records[index];
          const result = isPlainObject(resultList[index])
            ? resultList[index]
            : {
              toolCallId: call.id,
              toolName: call.name,
              content: [{ type: "text", text: (error || "工具未返回结果") + "。执行状态未知，先核实结果，勿重复写入。" }],
              isError: true,
              durationMs: 0,
            };
          const blocks = normalizeContentBlocks(result.content);
          const isError = result.isError === true;
          if (isError && result.recovery) {
            const hint = recoveryText(result.recovery);
            if (blocks[0]?.type === "text") blocks[0] = { ...blocks[0], text: hint + "\n" + blocks[0].text };
            else blocks.unshift({ type: "text", text: hint });
          }
          const { name: toolName, id: toolCallId } = call;
          const reported = Number(result.durationMs);
          const durationMs = Number.isFinite(reported) && reported >= 0
            ? reported
            : Math.max(0, now() - record.started_at);
          toolResults.push({
            record,
            toolName,
            toolCallId,
            isError,
            durationMs,
            summary: previewText(contentText(blocks)),
            message: {
              role: "tool",
              toolCallId,
              toolName,
              content: blocks,
              isError,
              ...(result.details !== undefined ? { details: result.details } : {}),
              timestamp: now(),
            },
          });
        }
        if (toolResults.length) {
          repeatedFailure = trackFailures(batch, toolResults);
          const failed = toolResults.find((item) => item.isError);
          if (failed && toolResults.some((item) => !item.isError)) {
            failed.message.content.push({ type: "text", text: "本批部分成功，仅修正失败项，勿重放成功操作。" });
          }
          const filterImages = createImageFilter(null, { staging: true });
          const messages = toolResults.map((item) => {
            const message = filterImages(item.message);
            if (!hasImage(message.content)) return message;
            pendingImages.set(message.toolCallId, message);
            return historicalToolMessage(message);
          });
          if (typeof session.appendMessages === "function") {
            session.appendMessages(messages);
          } else {
            // Facade without the batch API: keep the per-message path.
            for (const message of messages) session.appendMessage(message);
          }
        }
        for (const item of toolResults) {
          emit({
            type: "tool_end",
            tool: item.toolName,
            toolCallId: item.toolCallId,
            error: item.isError,
            ms: item.durationMs,
            result: item.summary,
          });
          item.record.ok = !item.isError;
          item.record.ms = item.durationMs;
          item.record.result_summary = item.summary;
          toolsUsed.push(item.toolName);
        }
        await finishStep();
        if (exit) break;

        if (isAborted()) {
          exit = "aborted";
          break;
        }
      }

      /* 3. budget / abort epilogue */
      if (!exit) exit = isAborted() ? "aborted" : "max_steps";
      if (exit === "aborted") {
        aborted = true;
        if (!error) error = abortReason ?? "turn aborted";
      } else if (exit === "max_steps" && !error) {
        error = "max_steps";
      }

      /* 5. result */
      const partialText = (exit === "error" || aborted) ? textDeltas.join("").trim() : "";
      const text = [...segments, partialText].filter(Boolean).join("\n\n").trim();
      return {
        text,
        ...(partialText ? { partialText } : {}),
        segments,
        usage,
        usageRaw,
        ms: Math.max(0, now() - startedAt),
        telemetry: {},
        toolsUsed,
        toolCalls,
        aborted,
        error,
        model,
        steps,
      };
    } finally {
      if (signal) signal.removeEventListener("abort", onExternalAbort);
      lagMonitor.dispose();
      if (this._active === turn) this._active = null;
    }
  }
}

export default TurnRunner;
