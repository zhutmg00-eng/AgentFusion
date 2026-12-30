/**
 * Turn (H-14) — truncated tool-call detection and retry bookkeeping.
 *
 * Counterpart of Alma's `runaway-tool-input` / `cut-off-tool-input`: when a
 * model runs out of output budget *in the middle* of a tool call's JSON
 * arguments, the step arrives with `stopReason === "length"`, a `tool_call`
 * block whose arguments carry `argumentsError` (the adapter could not parse
 * them), or — worst case — a block whose arguments parsed into `{}` only
 * because the adapter substituted a placeholder.
 *
 * TurnRunner already refuses such a batch (`prepareToolBatch` →
 * "工具调用被截断" / "参数必须是完整的 JSON 对象") and spends one of its
 * `maxToolRepairs` repair steps on it. What it lacks is the *distinction*
 * between "truncated, one more attempt is worth it" and "structurally broken /
 * repeatedly truncated, stop". This module provides that distinction as pure
 * functions; the runner decides what to do with it.
 *
 *   detectTruncatedToolCall(step)      → `{ truncated, reason?, toolName?, index?, evidence? }`
 *   shouldRetryTruncated(history, opts)→ `{ retry, consecutive, maxConsecutive, reason? }`
 *   createTruncationTracker(opts)      → stateful helper `{ record(step), reset(), consecutive }`
 *
 * Nothing here touches the session, the gateway or the executor.
 */

/** Evidence that the *arguments* of one tool call were cut off. @param {any} block */
function blockTruncationEvidence(block) {
  if (!block || typeof block !== "object" || block.type !== "tool_call") return null;
  const raw = typeof block.argumentsRaw === "string"
    ? block.argumentsRaw
    : typeof block.rawArguments === "string"
      ? block.rawArguments
      : "";
  if (raw) {
    if (looksOpenEnded(raw)) return { kind: "unbalanced_json", detail: describeOpenJson(raw) };
    return null;
  }
  // No raw text: rely on the adapter's parse verdict. A JSON *syntax* error
  // (as opposed to "not an object") is the signature of a cut-off payload.
  const err = String(block.argumentsError ?? "");
  if (/JSON|Unexpected end|unterminated|Unterminated|unexpected token|Expected/i.test(err) && !/不是 JSON 对象/.test(err)) {
    return { kind: "arguments_error", detail: err };
  }
  return null;
}

/**
 * Bracket/string-aware scan of a JSON document. Returns null when every
 * opener is closed, otherwise a description of what is left open.
 * @param {string} text
 * @returns {{ kind: "unbalanced_json", detail: string }|null}
 */
function looksOpenEnded(text) {
  const open = [];
  let inString = false;
  let escaped = false;
  for (let i = 0; i < text.length; i += 1) {
    const ch = text[i];
    if (inString) {
      if (escaped) escaped = false;
      else if (ch === "\\") escaped = true;
      else if (ch === '"') inString = false;
      continue;
    }
    if (ch === '"') {
      inString = true;
      continue;
    }
    if (ch === "{" || ch === "[" || ch === "(") open.push({ ch, at: i });
    else if (ch === "}" || ch === "]" || ch === ")") {
      const last = open[open.length - 1];
      if (last && ((last.ch === "{" && ch === "}") || (last.ch === "[" && ch === "]") || (last.ch === "(" && ch === ")"))) open.pop();
      else return { kind: "unbalanced_json", detail: `意外的 "${ch}"（位置 ${i}）` };
    }
  }
  if (inString) return { kind: "unbalanced_json", detail: "字符串未闭合" };
  if (open.length) return { kind: "unbalanced_json", detail: `"${open[open.length - 1].ch}" 未闭合（位置 ${open[open.length - 1].at}）` };
  return null;
}

/** Human-readable summary of what a cut-off JSON document ends with. @param {string} raw */
function describeOpenJson(raw) {
  const tail = raw.length > 60 ? `…${raw.slice(-60)}` : raw;
  return `参数 JSON 未闭合，结尾为 ${JSON.stringify(tail)}`;
}

/**
 * Does this assistant step end in a tool call whose arguments were truncated?
 *
 * A step counts as truncated when ANY of:
 *   - `stopReason` is `length` AND the step carries at least one tool call
 *     (the output budget ran out while writing the call);
 *   - a tool call block carries `argumentsError` that is a JSON *syntax*
 *     error (adapter saw broken JSON), regardless of stop reason;
 *   - a tool call block carries raw argument text (`argumentsRaw` /
 *     `rawArguments`) whose brackets or strings are left open.
 *
 * Steps with no tool call, with a complete call, or with a non-syntax
 * arguments error ("not an object") are NOT truncated — retrying them would
 * burn a step for nothing.
 *
 * @param {{ stopReason?: string, message?: { stopReason?: string, content?: any[] }, content?: any[] }|any} step
 * @returns {{ truncated: boolean, reason?: string, toolName?: string, index?: number, evidence?: string }}
 */
export function detectTruncatedToolCall(step) {
  const message = step?.message && typeof step.message === "object" ? step.message : step;
  const content = Array.isArray(message?.content) ? message.content : Array.isArray(step?.content) ? step.content : [];
  const stopReason = String(message?.stopReason ?? step?.stopReason ?? "");
  const calls = [];
  content.forEach((block, index) => {
    if (block?.type === "tool_call") calls.push({ block, index });
  });
  if (!calls.length) return { truncated: false };

  // The LAST call is the one the output budget would have hit.
  const last = calls[calls.length - 1];
  const evidence = blockTruncationEvidence(last.block);
  if (evidence) {
    return {
      truncated: true,
      reason: evidence.kind,
      toolName: String(last.block.name ?? ""),
      index: last.index,
      evidence: evidence.detail,
    };
  }
  if (stopReason === "length") {
    return {
      truncated: true,
      reason: "stop_reason_length",
      toolName: String(last.block.name ?? ""),
      index: last.index,
      evidence: "finish_reason=length 且该步以工具调用结尾",
    };
  }
  // An earlier call with broken arguments also means the batch was cut.
  for (const { block, index } of calls.slice(0, -1)) {
    const earlier = blockTruncationEvidence(block);
    if (earlier) {
      return { truncated: true, reason: earlier.kind, toolName: String(block.name ?? ""), index, evidence: earlier.detail };
    }
  }
  return { truncated: false };
}

/**
 * Decide whether a truncated step should be re-sent.
 *
 * `history` is the sequence of per-step truncation *booleans* (or step
 * objects) observed so far in this turn, oldest first; the last entry is the
 * step just finished. Rules:
 *   - last step not truncated        → `{ retry: false }` (a success resets the
 *                                      counter: the next truncation gets its
 *                                      full allowance again, no step is wasted);
 *   - last step truncated, fewer than `maxConsecutive` (default 2) consecutive
 *     truncations  → `{ retry: true, consecutive }`;
 *   - `maxConsecutive` consecutive truncations → `{ retry: false, reason: "max_consecutive" }`.
 *
 * @param {Array<boolean|{ truncated?: boolean }>} history
 * @param {{ maxConsecutive?: number }} [options]
 * @returns {{ retry: boolean, consecutive: number, maxConsecutive: number, reason?: string }}
 */
export function shouldRetryTruncated(history, { maxConsecutive = 2 } = {}) {
  const limit = Number.isFinite(maxConsecutive) && maxConsecutive >= 1 ? Math.floor(maxConsecutive) : 2;
  const items = Array.isArray(history) ? history : [];
  const last = items[items.length - 1];
  const lastTruncated = typeof last === "boolean" ? last : Boolean(last?.truncated);
  let consecutive = 0;
  for (let i = items.length - 1; i >= 0; i -= 1) {
    const item = items[i];
    const truncated = typeof item === "boolean" ? item : Boolean(item?.truncated);
    if (!truncated) break;
    consecutive += 1;
  }
  if (!lastTruncated) return { retry: false, consecutive: 0, maxConsecutive: limit };
  if (consecutive >= limit) {
    return { retry: false, consecutive, maxConsecutive: limit, reason: "max_consecutive" };
  }
  return { retry: true, consecutive, maxConsecutive: limit };
}

/**
 * Stateful convenience wrapper around `shouldRetryTruncated` for the runner.
 *
 * @param {{ maxConsecutive?: number }} [options]
 * @returns {{ record(step: any): ReturnType<typeof shouldRetryTruncated>, reset(): void, consecutive: number, history: boolean[] }}
 */
export function createTruncationTracker({ maxConsecutive = 2 } = {}) {
  /** @type {boolean[]} */
  const history = [];
  return {
    history,
    get consecutive() {
      let count = 0;
      for (let i = history.length - 1; i >= 0 && history[i]; i -= 1) count += 1;
      return count;
    },
    /** Record a finished step; returns the retry decision for it. */
    record(step) {
      history.push(detectTruncatedToolCall(step).truncated);
      if (history.length > 64) history.splice(0, history.length - 64);
      return shouldRetryTruncated(history, { maxConsecutive });
    },
    reset() {
      history.length = 0;
    },
  };
}

/** Prompt asking the model to re-send the cut-off call in full (or split it). */
export const TRUNCATED_TOOL_CALL_PROMPT =
  "上一个工具调用的参数在输出中途被截断，未执行。请重新发出完整的调用；若参数过大，请拆成多次较小的调用（例如分段写入）。";

/** Prompt telling the model to stop retrying the same oversized call. */
export const TRUNCATED_TOOL_CALL_STOP_PROMPT =
  "工具调用参数连续两次被截断，已停止重试。请不要再发送该大参数调用：改用分段 / 引用文件的方式，或直接说明未能完成的步骤。";

export default { detectTruncatedToolCall, shouldRetryTruncated, createTruncationTracker, TRUNCATED_TOOL_CALL_PROMPT, TRUNCATED_TOOL_CALL_STOP_PROMPT };
