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

/** Fixed structural overhead of one message. */
const MESSAGE_OVERHEAD = 4;

/** Fixed structural overhead of one tool call / tool result. */
const TOOL_OVERHEAD = 8;

/**
 * Count non-ASCII code units separately (including emoji surrogate pairs).
 * Avoid allocating one regex match per character for large tool responses.
 * @param {unknown} text
 * @returns {number}
 */
export function estimateTokens(text) {
  if (typeof text !== "string" || text.length === 0) return 0;
  let quarters = text.length;
  for (let i = 0; i < text.length; i++) {
    if (text.charCodeAt(i) > 127) quarters += 3;
  }
  return Math.ceil(quarters / 4);
}

/** Browser and desktop screenshots normally carry only base64 PNG data.
 * Read just the signature + IHDR, never allocate the entire decoded image. */
function imageTokens(block) {
  let pixels = Number(block.width) * Number(block.height);
  if (!(pixels > 0) && typeof block.data === "string" && block.data.startsWith("iVBORw0KGgo")) {
    const header = Buffer.from(block.data.slice(0, 32), "base64");
    if (header.length >= 24 && header.toString("ascii", 12, 16) === "IHDR") {
      pixels = header.readUInt32BE(16) * header.readUInt32BE(20);
    }
  }
  return Math.max(COMPACTION_DEFAULTS.imageTokenEstimate,
    Number.isFinite(pixels) && pixels > 0 ? Math.ceil(pixels / 750) : 0);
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
    else if (block.type === "image") total += imageTokens(block);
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
    + Math.max(0, estimateTokens(block?.id) - TOOL_OVERHEAD)
    + TOOL_OVERHEAD;
}

/**
 * Token cost of a tools array (`JSON.stringify` estimate + 8 per tool),
 * memoised by array identity. The kernel hands the model the SAME canonical
 * specs array for every step of a turn (kernel_backend caches it with the
 * tool registry), so a 30-step turn serialises the tool list once instead of
 * 30 times. Identity is the key: a different array is simply re-measured, and
 * no kernel path mutates `request.tools` in place (adapters copy), so a hit is
 * always the same surface the full scan would see.
 *
 * @type {WeakMap<any[], number>}
 */
const TOOL_LIST_TOKENS = new WeakMap();

/**
 * @param {any[]} toolList
 * @returns {number}
 */
function toolListTokens(toolList) {
  const cached = TOOL_LIST_TOKENS.get(toolList);
  if (cached !== undefined) return cached;
  const tokens = estimateTokens(safeJson(toolList)) + TOOL_OVERHEAD * toolList.length;
  TOOL_LIST_TOKENS.set(toolList, tokens);
  return tokens;
}

/**
 * Token estimate of one message (contract §P2-A.1):
 *  - base overhead 4;
 *  - `user` / `system`: string content, or per-block text / image (800 minimum);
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

  if (role === "user" || role === "system") {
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
        if (block.type === "thinking") total += estimateTokens(block.signature);
      } else if (block.type === "tool_call") {
        total += estimateToolCall(block);
      }
    }
    return MESSAGE_OVERHEAD + total;
  }

  if (role === "tool") {
    return MESSAGE_OVERHEAD + Math.max(TOOL_OVERHEAD, estimateTokens(source.toolCallId)) + estimateBlocks(content);
  }

  // Unknown / invalid shape: structural overhead only.
  return MESSAGE_OVERHEAD;
}

/**
 * Token estimate of a whole model request:
 * `system + Σ messages + tools JSON + 8 per tool` (no tools ⇒ no tool cost).
 *
 * Two pure accelerators (same inputs ⇒ same total, only the work differs):
 *  - the tools cost is memoised by array identity ({@link toolListTokens});
 *  - an optional `messagesTokens` lets a caller that already knows the exact
 *    `Σ estimateMessageTokens(messages)` for this very `messages` value skip
 *    the per-message rescan. The Compactor supplies it from its validated
 *    incremental memo; anything else should simply omit it.
 *
 * @param {{ system?: string, messages?: any[], tools?: any[], messagesTokens?: number }} [request]
 * @returns {number}
 */
export function estimateRequestTokens({ system = "", messages = [], tools = [], messagesTokens } = {}) {
  let total = estimateTokens(typeof system === "string" ? system : String(system ?? ""));
  if (typeof messagesTokens === "number" && Number.isFinite(messagesTokens) && messagesTokens >= 0) {
    total += messagesTokens;
  } else {
    for (const message of Array.isArray(messages) ? messages : []) {
      total += estimateMessageTokens(message);
    }
  }
  const toolList = Array.isArray(tools) ? tools : [];
  if (toolList.length > 0) {
    total += toolListTokens(toolList);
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
   * @param {{ system?: string, messages?: any[], tools?: any[], lastUsage?: Partial<KernelUsage>|null, messagesTokens?: number }} [request]
   *   `messagesTokens` (optional) is a caller-guaranteed exact
   *   `Σ estimateMessageTokens(messages)` for the very same `messages` value;
   *   when present the per-message scan is skipped.
   * @returns {BudgetMeasurement}
   */
  measure({ system = "", messages = [], tools = [], lastUsage = null, messagesTokens } = {}) {
    const estimatedTokens = estimateRequestTokens({ system, messages, tools, messagesTokens });
    const measuredTokens = measuredPromptTokens(lastUsage);
    // On the same branch/model, account for additions since the measured
    // prompt (including tool results), and for images/tools no longer sent.
    const previous = lastUsage?.promptEstimate;
    const adjustment = previous > 0 && measuredTokens > 0 ? estimatedTokens - previous : 0;
    const effectiveTokens = Math.max(estimatedTokens, measuredTokens + adjustment);
    const contextWindow = this.contextWindow;
    const ratio = contextWindow > 0 ? effectiveTokens / contextWindow : 0;
    const available = this.availableInputTokens;
    const overBudget = contextWindow > 0 && (available === 0 || effectiveTokens > available);
    const inputRatio = available > 0 ? effectiveTokens / available : Number(overBudget);
    const shouldCompact = overBudget || (contextWindow > 0 && inputRatio >= this.threshold);
    return {
      estimatedTokens,
      measuredTokens,
      effectiveTokens,
      contextWindow,
      availableInputTokens: this.availableInputTokens,
      ratio,
      inputRatio,
      overBudget,
      shouldCompact,
    };
  }
}

export default TokenBudget;
