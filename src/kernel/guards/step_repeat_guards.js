/**
 * Kernel P2-B (H-13) — step-level repetition guards.
 *
 * Two cheap counterparts of Alma's loopGuard that look at the *step* rather
 * than at one tool call. Both follow the `check(toolName, args, ctx)` contract
 * so they can sit in the same guard array as `ToolLoopGuard`; the step they
 * judge is `ctx.step` (the finished assistant step: `{ text, thinking, toolCalls }`),
 * which `createGuard()` forwards from `info.step`.
 *
 *   reasoningRepeatGuard — the model re-emits the *same* long verbatim
 *       reasoning (or text) block ≥ `repeatThreshold` times in a row, each
 *       longer than `minChars` (default 4 KiB × 4). That is the signature of a
 *       model stuck in a "think the same thing again" loop; the next tool call
 *       of that loop is refused so the step becomes a text-only reply.
 *
 *   announceGuard — the model keeps *announcing* its next step in text and
 *       calling no tool, OR announces and calls exactly the same tool as the
 *       previous step with no new information, `maxAnnouncements` times
 *       (default 4). The guard then refuses the announced call with a
 *       "do it differently or stop" hint.
 *
 * Both are pure in-memory counters with no I/O.
 */

const DEFAULT_REASONING_MIN_CHARS = 4 * 1024;
const DEFAULT_REASONING_REPEATS = 4;
const DEFAULT_ANNOUNCE_REPEATS = 4;

/** @param {any} value */
function textOf(value) {
  if (typeof value === "string") return value;
  if (Array.isArray(value)) return value.map((block) => (typeof block?.text === "string" ? block.text : "")).join("");
  return "";
}

/** 32-bit FNV-1a over a string; cheap and good enough for loop detection. @param {string} text */
function fnv1a(text) {
  let hash = 0x811c9dc5;
  for (let i = 0; i < text.length; i += 1) {
    hash ^= text.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193) >>> 0;
  }
  return hash.toString(16).padStart(8, "0");
}

/** Collapse whitespace so a re-emitted block with cosmetic changes still counts as verbatim. @param {string} text */
function normalizeBlock(text) {
  return String(text ?? "").replace(/\s+/g, " ").trim();
}

/**
 * Build the reasoning-repeat guard.
 *
 * @param {{ minChars?: number, repeats?: number }} [options]
 * @returns {{ name: string, check(toolName: string, args: Record<string, any>, ctx?: { step?: any }) => { blocked: boolean, reason?: string, count?: number, guard?: string }, observe(step: any): { blocked: boolean, count?: number }, reset(): void }}
 */
export function createReasoningRepeatGuard({ minChars = DEFAULT_REASONING_MIN_CHARS, repeats = DEFAULT_REASONING_REPEATS } = {}) {
  const minimum = Number.isFinite(minChars) && minChars >= 0 ? Math.floor(minChars) : DEFAULT_REASONING_MIN_CHARS;
  const needed = Number.isFinite(repeats) && repeats >= 2 ? Math.floor(repeats) : DEFAULT_REASONING_REPEATS;
  let lastKey = null;
  let count = 0;
  /** The last step object fed to `check` via `ctx.step` (batches re-check the same step). */
  let lastObserved;

  /**
   * Feed a finished step. Returns whether the *next* call must be refused.
   * The step's reasoning is `thinking` blocks (preferred) or, failing that,
   * its text. A short block resets the counter.
   * @param {any} step
   */
  function observe(step) {
    const thinking = normalizeBlock(textOf(step?.thinking));
    const source = thinking.length >= minimum ? thinking : normalizeBlock(textOf(step?.text));
    if (source.length < minimum) {
      lastKey = null;
      count = 0;
      return { blocked: false };
    }
    const key = fnv1a(source);
    count = key === lastKey ? count + 1 : 1;
    lastKey = key;
    return { blocked: count >= needed, count };
  }

  return {
    name: "reasoning_repeat",
    check(toolName, _args, ctx = {}) {
      // The step is observed once per step; repeated checks within the same step
      // (a batch of parallel calls) must not inflate the counter.
      if (ctx.step !== undefined && ctx.step !== null && ctx.step !== lastObserved) {
        lastObserved = ctx.step;
        observe(ctx.step);
      }
      if (count >= needed) {
        return {
          blocked: true,
          guard: "reasoning_repeat",
          count,
          reason:
            `<tool_recovery_hint>检测到推理循环：同一段超过 ${Math.round(minimum / 1024)} KB 的推理内容已逐字重复 ${count} 次，` +
            `本次不执行 ${toolName}。请基于已有结论直接给出结果，或换一种全新的方法。</tool_recovery_hint>`,
        };
      }
      return { blocked: false };
    },
    observe,
    reset() {
      lastKey = null;
      count = 0;
      lastObserved = undefined;
    },
  };
}

/**
 * Build the announce guard.
 *
 * "Announce" = the step text ends with a first-person "I'll now …" sentence
 * (same heuristic family as TurnRunner's `announcedNextStep`), and the step's
 * tool calls are either empty or byte-identical to the previous step's.
 *
 * @param {{ maxAnnouncements?: number }} [options]
 * @returns {{ name: string, check(toolName: string, args: Record<string, any>, ctx?: { step?: any }) => { blocked: boolean, reason?: string, count?: number, guard?: string }, observe(step: any): { announced: boolean, count: number }, reset(): void }}
 */
export function createAnnounceGuard({ maxAnnouncements = DEFAULT_ANNOUNCE_REPEATS } = {}) {
  const needed = Number.isFinite(maxAnnouncements) && maxAnnouncements >= 2 ? Math.floor(maxAnnouncements) : DEFAULT_ANNOUNCE_REPEATS;
  let count = 0;
  let lastCallsKey = null;
  let lastObserved;

  const ANNOUNCE_RE = /(我(这就|马上|立刻|立即|现在|接下来|先|再)|让我|接下来|下一步|稍等|let me|let's|i'll|i will|i'm going to|next, i|going to)\s*[\p{Script=Han}A-Za-z]/iu;
  const CALLS_KEY = (calls) => {
    if (!Array.isArray(calls) || !calls.length) return "";
    return calls.map((call) => `${call?.name ?? ""}:${call?.args ? JSON.stringify(call.args) : ""}`).join("|");
  };

  /**
   * @param {any} step
   * @returns {{ announced: boolean, count: number }}
   */
  function observe(step) {
    const text = normalizeBlock(textOf(step?.text));
    const tail = text.length > 200 ? text.slice(-200) : text;
    const announced = ANNOUNCE_RE.test(tail);
    const callsKey = CALLS_KEY(step?.toolCalls);
    const sameCalls = callsKey !== "" && callsKey === lastCallsKey;
    const noCalls = callsKey === "";
    if (announced && (noCalls || sameCalls)) count += 1;
    else count = 0;
    lastCallsKey = callsKey || lastCallsKey;
    return { announced: announced && (noCalls || sameCalls), count };
  }

  return {
    name: "announce",
    check(toolName, _args, ctx = {}) {
      if (ctx.step !== undefined && ctx.step !== null && ctx.step !== lastObserved) {
        lastObserved = ctx.step;
        observe(ctx.step);
      }
      if (count >= needed) {
        return {
          blocked: true,
          guard: "announce",
          count,
          reason:
            `<tool_recovery_hint>检测到"宣告下一步"循环：已连续 ${count} 次宣布下一步却没有产生新的结果，本次不执行 ${toolName}。` +
            "请换一种不同的做法，或直接说明阻塞点并结束。</tool_recovery_hint>",
        };
      }
      return { blocked: false };
    },
    observe,
    reset() {
      count = 0;
      lastCallsKey = null;
      lastObserved = undefined;
    },
  };
}

export default { createReasoningRepeatGuard, createAnnounceGuard };
