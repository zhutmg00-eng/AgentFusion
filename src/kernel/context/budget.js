/**
 * AgentFusion Kernel — P2 context: token estimation and budget
 * (contract docs/KERNEL_P2_P3_CONTRACT.md §P2-A.1).
 *
 * Pure, dependency-free heuristics: no tokenizer, no provider call. The numbers
 * are deliberately conservative (CJK = 1 token/char, latin = 4 chars/token) so
 * a request that *feels* too big is compacted before the provider rejects it.
 *
 * @typedef {import("../contracts.js").BudgetMeasurement} BudgetMeasurement
 * @typedef {import("../contracts.js").KernelUsage} KernelUsage
 * @typedef {import("../contracts.js").KernelMessage} KernelMessage
 */
import { COMPACTION_DEFAULTS } from "../contracts.js";

/** CJK ideographs, compatibility ideographs and full-width punctuation: 1 token each. */
const CJK_RE = /[\u3400-\u9FFF\uF900-\uFAFF\u3000-\u303F\uFF00-\uFFEF]/g;

/** Every other character costs a quarter of a token (4 chars ≈ 1 token). */
const OTHER_TOKEN_WEIGHT = 0.25;

/** Fixed structural overhead of one message. */
const MESSAGE_OVERHEAD = 4;

/** Fixed structural overhead of one tool call / tool result. */
const TOOL_OVERHEAD = 8;

/**
 * Rough token count of a string (CJK = 1/char, everything else = 0.25/char,
 * rounded up, never negative).
 * @param {unknown} text
 * @returns {number}
 */
export function estimateTokens(text) {
  if (typeof text !== "string" || text.length === 0) return 0;
  const cjk = (text.match(CJK_RE) || []).length;
  const other = text.length - cjk;
  return Math.max(0, Math.ceil(cjk + other * OTHER_TOKEN_WEIGHT));
}

/** Token estimate of one image block (flat, provider-agnostic). */
function imageTokens() {
  return COMPACTION_DEFAULTS.imageTokenEstimate;
}

/** `JSON.stringify` that never throws (circular / exotic args). */
function safeJson(value) {
  try {
    const json = JSON.stringify(value ?? {});
    return typeof json === "string" ? json : "";
  } catch {
    return "";
  }
}

/**
 * Token estimate of a content array (`text` / `image` blocks; unknown block
 * types contribute nothing).
 * @param {any} content
 * @returns {number}
 */
function estimateBlocks(content) {
  if (typeof content === "string") return estimateTokens(content);
  if (!Array.isArray(content)) return 0;
  let total = 0;
  for (const block of content) {
    if (!block || typeof block !== "object") continue;
    if (block.type === "text") total += estimateTokens(String(block.text ?? ""));
    else if (block.type === "image") total += imageTokens();
  }
  return total;
}

/**
 * Token estimate of one tool_call block: `name` + JSON args + 8.
 * @param {any} block
 * @returns {number}
 */
function estimateToolCall(block) {
  return estimateTokens(String(block?.name ?? ""))
    + estimateTokens(safeJson(block?.args ?? {}))
    + TOOL_OVERHEAD;
}

/**
 * Token estimate of one message (contract §P2-A.1):
 *  - base overhead 4;
 *  - `user`: string content, or per-block text / image (800);
 *  - `assistant`: text + thinking (counted as text) + tool_call;
 *  - `tool`: per-block text / image, then +8.
 * Anything that is not a usable message costs the base overhead only.
 *
 * @param {unknown} message
 * @returns {number}
 */
export function estimateMessageTokens(message) {
  if (!message || typeof message !== "object") return MESSAGE_OVERHEAD;
  const source = /** @type {Record<string, any>} */ (message);
  const role = typeof source.role === "string" ? source.role : "";
  const content = source.content;

  if (role === "user") {
    if (typeof content === "string") return MESSAGE_OVERHEAD + estimateTokens(content);
    return MESSAGE_OVERHEAD + estimateBlocks(content);
  }

  if (role === "assistant") {
    if (typeof content === "string") return MESSAGE_OVERHEAD + estimateTokens(content);
    let total = 0;
    for (const block of Array.isArray(content) ? content : []) {
      if (!block || typeof block !== "object") continue;
      if (block.type === "text" || block.type === "thinking") {
        total += estimateTokens(String(block.text ?? ""));
      } else if (block.type === "tool_call") {
        total += estimateToolCall(block);
      }
    }
    return MESSAGE_OVERHEAD + total;
  }

  if (role === "tool") {
    return MESSAGE_OVERHEAD + TOOL_OVERHEAD + estimateBlocks(content);
  }

  // Unknown / invalid shape: structural overhead only.
  return MESSAGE_OVERHEAD;
}

/**
 * Token estimate of a whole model request:
 * `system + Σ messages + tools JSON + 8 per tool` (no tools ⇒ no tool cost).
 *
 * @param {{ system?: string, messages?: any[], tools?: any[] }} [request]
 * @returns {number}
 */
export function estimateRequestTokens({ system = "", messages = [], tools = [] } = {}) {
  let total = estimateTokens(typeof system === "string" ? system : String(system ?? ""));
  for (const message of Array.isArray(messages) ? messages : []) {
    total += estimateMessageTokens(message);
  }
  const toolList = Array.isArray(tools) ? tools : [];
  if (toolList.length > 0) {
    total += estimateTokens(safeJson(toolList));
    total += TOOL_OVERHEAD * toolList.length;
  }
  return Math.max(0, total);
}

/**
 * Prompt tokens a provider actually reported for the previous call: the
 * explicit `totalPromptTokens` when known, otherwise `input + cacheRead +
 * cacheWrite` (all-zero stays zero).
 * @param {Partial<KernelUsage>|null|undefined} lastUsage
 * @returns {number}
 */
function measuredPromptTokens(lastUsage) {
  if (!lastUsage || typeof lastUsage !== "object") return 0;
  const total = Number(lastUsage.totalPromptTokens);
  if (Number.isFinite(total) && total > 0) return total;
  const input = Number(lastUsage.input) || 0;
  const cacheRead = Number(lastUsage.cacheRead) || 0;
  const cacheWrite = Number(lastUsage.cacheWrite) || 0;
  const sum = input + cacheRead + cacheWrite;
  return Number.isFinite(sum) && sum > 0 ? sum : 0;
}

/**
 * Token budget of one model + window (contract §P2-A.1).
 */
export class TokenBudget {
  /**
   * @param {object} [options]
   * @param {number} [options.contextWindow]    Provider context window in tokens.
   * @param {number} [options.maxOutputTokens]  Tokens reserved for the reply.
   * @param {number} [options.reserveTokens]    Extra headroom kept free.
   * @param {number} [options.threshold]        Compaction trigger ratio.
   */
  constructor({
    contextWindow = 0,
    maxOutputTokens = 0,
    reserveTokens = 0,
    threshold = COMPACTION_DEFAULTS.threshold,
  } = {}) {
    const window = Number(contextWindow);
    const output = Number(maxOutputTokens);
    const reserve = Number(reserveTokens);
    const ratio = Number(threshold);
    this.contextWindow = Number.isFinite(window) ? window : 0;
    this.maxOutputTokens = Number.isFinite(output) ? output : 0;
    this.reserveTokens = Number.isFinite(reserve) ? reserve : 0;
    this.threshold = Number.isFinite(ratio) ? ratio : COMPACTION_DEFAULTS.threshold;
  }

  /** Input tokens left once the reply and the reserve are set aside. */
  get availableInputTokens() {
    return Math.max(
      0,
      this.contextWindow - Math.max(this.maxOutputTokens, 0) - Math.max(this.reserveTokens, 0),
    );
  }

  /**
   * Measure a request. The heuristic estimate and the provider-reported prompt
   * token count are combined with `max()`, so an under-estimating heuristic can
   * never hide real usage.
   *
   * @param {{ system?: string, messages?: any[], tools?: any[], lastUsage?: Partial<KernelUsage>|null }} [request]
   * @returns {BudgetMeasurement}
   */
  measure({ system = "", messages = [], tools = [], lastUsage = null } = {}) {
    const estimatedTokens = estimateRequestTokens({ system, messages, tools });
    const measuredTokens = measuredPromptTokens(lastUsage);
    const effectiveTokens = Math.max(estimatedTokens, measuredTokens);
    const contextWindow = this.contextWindow;
    const ratio = contextWindow > 0 ? effectiveTokens / contextWindow : 0;
    const shouldCompact = contextWindow > 0 && ratio >= this.threshold;
    return {
      estimatedTokens,
      measuredTokens,
      effectiveTokens,
      contextWindow,
      availableInputTokens: this.availableInputTokens,
      ratio,
      shouldCompact,
    };
  }
}

export default TokenBudget;
