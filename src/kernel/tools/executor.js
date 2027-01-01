/**
 * Kernel tool executor (P1) — turns a tool call into a {@link KernelToolResult}.
 *
 * Contract: docs/KERNEL.md. The pipeline order is fixed:
 *
 *   1. unknown tool          -> isError, durationMs 0 (never calls guard/execute);
 *                               the message carries a `Did you mean` hint when a
 *                               registered name is close (H-9), otherwise the plain text
 *   2. arguments shape       -> `参数必须是对象`
 *   3. context completion    -> sessionId/cwd/meta + toolCallId + signal
 *   4. read-only policy      -> blocked, `当前会话为只读约束…`
 *   5. guard                 -> blocked, may replace args
 *   6. tool.execute(args, ctx) + normalization (throw -> `工具执行失败：…`)
 *   7. clamp                 -> post-processing hook
 *   8. fill toolCallId / toolName / durationMs
 *
 * `executeBatch` keeps results in input order, runs consecutive `safe` tools
 * with Promise.all and everything else one at a time, and never lets one
 * failing/denied call affect the others.
 *
 * @typedef {import("../contracts.js").KernelToolDef} KernelToolDef
 * @typedef {import("../contracts.js").KernelToolSpec} KernelToolSpec
 * @typedef {import("../contracts.js").KernelToolContext} KernelToolContext
 * @typedef {import("../contracts.js").KernelToolResult} KernelToolResult
 * @typedef {import("../contracts.js").KernelToolReturn} KernelToolReturn
 */
import { TOOL_CONCURRENCY } from "../contracts.js";
import { checkArguments } from "./arguments.js";
import { executionRecovery, recovery } from "./recovery.js";

/** True for `{}`-like objects (arrays, null and class instances are rejected). */
function isPlainObject(value) {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const proto = Object.getPrototypeOf(value);
  return proto === Object.prototype || proto === null;
}

/** JSON.stringify that never throws. */
function stringifySafe(value) {
  try {
    const json = JSON.stringify(value);
    return json === undefined ? String(value) : json;
  } catch {
    return String(value);
  }
}

/** @returns {{ type: 'text', text: string }} */
function textBlock(text) {
  return { type: "text", text: String(text) };
}

/**
 * Normalize anything a tool (or a clamp hook) passes as `content` into a block
 * array: string -> text block, single block -> one-element array, array -> as
 * is, other primitives -> text block.
 *
 * @param {any} content
 * @returns {Array<{type: string} & Record<string, any>>}
 */
function normalizeContent(content) {
  if (content === undefined || content === null) return [];
  if (typeof content === "string") return [textBlock(content)];
  if (Array.isArray(content)) {
    const blocks = [];
    for (const item of content) {
      if (item === undefined || item === null) continue;
      if (typeof item === "string") blocks.push(textBlock(item));
      else if (typeof item === "object" && typeof item.type === "string") blocks.push(item);
      else blocks.push(textBlock(stringifySafe(item)));
    }
    return blocks;
  }
  if (typeof content === "object") {
    if (typeof content.type === "string") return [content];
    return [textBlock(stringifySafe(content))];
  }
  return [textBlock(String(content))];
}

/**
 * Normalize a tool's return value into `{ content, isError, details? }`.
 *
 * @param {any} value
 * @returns {{ content: Array<Record<string, any>>, isError: boolean, details?: any }}
 */
function normalizeReturn(value) {
  if (typeof value === "string") return { content: [textBlock(value)], isError: false };
  if (value === undefined || value === null) return { content: [], isError: false };
  if (Array.isArray(value)) return { content: normalizeContent(value), isError: false };
  if (typeof value === "object") {
    // A bare image block must never be JSON-stringified into the transcript.
    if (value.type === "image" && value.content === undefined) {
      return { content: [value], isError: value.isError === true };
    }
    const hasContent = value.content !== undefined && value.content !== null;
    const looksStructured = hasContent || "isError" in value || "details" in value;
    const out = {
      // A plain payload object is kept visible as text instead of being dropped.
      content: looksStructured
        ? hasContent
          ? normalizeContent(value.content)
          : []
        : [textBlock(stringifySafe(value))],
      isError: value.isError === true,
    };
    if (value.details !== undefined) out.details = value.details;
    return out;
  }
  return { content: [textBlock(String(value))], isError: false };
}

/**
 * Normalize an allow/deny filter argument into a Set of names.
 * @param {Iterable<string>|string|null|undefined} value
 * @returns {Set<string>|null} `null` when the filter was not given.
 */
function toNameSet(value) {
  if (value === null || value === undefined) return null;
  if (typeof value === "string") return new Set([value]);
  if (value instanceof Set) return value;
  if (Array.isArray(value)) return new Set(value.map(String));
  if (typeof value[Symbol.iterator] === "function") return new Set([...value].map(String));
  throw new Error("allow / deny 必须是名字数组或 Set");
}

/** `callId || ""` as a string. */
function idOf(value) {
  if (typeof value === "string") return value;
  return value === undefined || value === null ? "" : String(value);
}

/* ------------------------------------------------- unavailable-tool hints (H-9) */

/** Max candidates listed in a "Did you mean" hint. */
const MAX_TOOL_SUGGESTIONS = 3;

/**
 * Semantic families used only for suggestions (H-9): a name in the same
 * family as the requested one is a candidate even when the strings are far
 * apart (`shell` → `bash`). Mirrors the shell / search groups of
 * `SPOOL_THRESHOLDS_BY_TOOL` in `guards/output_clamp.js` (H-8).
 */
const TOOL_FAMILIES = Object.freeze([
  Object.freeze(["bash", "powershell", "shell", "sh", "zsh", "cmd", "terminal", "run_command", "execute_command", "run"]),
  Object.freeze(["grep", "find", "glob", "search", "ripgrep", "rg", "ls", "dir", "web_search", "list_files"]),
]);

/** Last `__` / `:` / `.` segment of a lower-cased name, so `mcp__srv__shell` → `shell`. */
function nameKey(name) {
  const trimmed = name.trim().toLowerCase();
  const segments = trimmed.split(/__|:|\./).filter(Boolean);
  return segments.length ? segments[segments.length - 1] : "";
}

/** Index of the family holding `key`, or `-1`. */
function familyOf(key) {
  for (let i = 0; i < TOOL_FAMILIES.length; i += 1) if (TOOL_FAMILIES[i].includes(key)) return i;
  return -1;
}

/**
 * Levenshtein edit distance with a single rolling row (O(min(a,b)) memory).
 * @param {string} a
 * @param {string} b
 * @returns {number}
 */
function editDistance(a, b) {
  if (a === b) return 0;
  if (a.length === 0) return b.length;
  if (b.length === 0) return a.length;
  let shorter = a;
  let longer = b;
  if (shorter.length > longer.length) [shorter, longer] = [longer, shorter];
  let previous = new Array(shorter.length + 1);
  for (let j = 0; j <= shorter.length; j += 1) previous[j] = j;
  for (let i = 1; i <= longer.length; i += 1) {
    const current = [i];
    for (let j = 1; j <= shorter.length; j += 1) {
      const cost = longer[i - 1] === shorter[j - 1] ? 0 : 1;
      current[j] = Math.min(previous[j] + 1, current[j - 1] + 1, previous[j - 1] + cost);
    }
    previous = current;
  }
  return previous[shorter.length];
}

/**
 * Rank how close a registered tool name is to the name the model asked for.
 * Higher is better; `0` means "not a candidate".
 *
 * Rules (case-insensitive, on the last `__`/`:`/`.` segment):
 *   - exact match (ignoring case)  → 1.00
 *   - one contains the other       → 0.60 .. 0.95 (longer overlap wins)
 *   - edit distance ≤ 2            → 0.30 .. 0.80 (only for names ≥ 4 chars, so
 *     short names such as `ls`/`cp` never match unrelated short typos)
 *   - same semantic family         → 0.20 (`shell` → `bash` / `powershell`)
 *
 * @param {string} wanted lower-cased requested name key
 * @param {string} candidate lower-cased registered name key
 * @returns {number}
 */
function nameSimilarity(wanted, candidate) {
  if (wanted === candidate) return 1;
  const shortest = Math.min(wanted.length, candidate.length);
  if (shortest >= 3 && (wanted.includes(candidate) || candidate.includes(wanted))) {
    return 0.6 + (0.35 * shortest) / Math.max(wanted.length, candidate.length);
  }
  if (shortest >= 4) {
    const distance = editDistance(wanted, candidate);
    if (distance <= 2) return 0.8 - 0.25 * distance;
  }
  const family = familyOf(wanted);
  if (family >= 0 && family === familyOf(candidate)) return 0.2;
  return 0;
}

/**
 * Up to {@link MAX_TOOL_SUGGESTIONS} registered names close to `name`,
 * best first. The requested name itself (byte-identical) is never suggested —
 * that case only arises when it is registered but filtered out.
 *
 * @param {string} name the unavailable tool name
 * @param {Iterable<string>} names registered (or allowed) tool names
 * @returns {string[]}
 */
export function suggestToolNames(name, names) {
  if (typeof name !== "string" || !name.trim() || !names || typeof names[Symbol.iterator] !== "function") return [];
  const wanted = nameKey(name);
  if (!wanted) return [];
  const scored = [];
  const seen = new Set();
  for (const raw of names) {
    if (typeof raw !== "string") continue;
    if (raw === name) continue;
    const key = nameKey(raw);
    if (!key || seen.has(key)) continue;
    seen.add(key);
    const score = nameSimilarity(wanted, key);
    if (score > 0) scored.push({ name: raw, score });
  }
  scored.sort((a, b) => b.score - a.score || (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
  return scored.slice(0, MAX_TOOL_SUGGESTIONS).map((item) => item.name);
}

/**
 * Wrap the original error text with a "Did you mean" hint when something in
 * `names` looks close enough; otherwise the original text is returned
 * unchanged (H-9 acceptance: an unrelated name keeps the plain message).
 *
 * The original prefix is kept so downstream matchers (`/未知工具：x/`) still
 * recognise the message.
 *
 * @param {string} original e.g. `未知工具：shell`
 * @param {string} name the unavailable tool name
 * @param {Iterable<string>} names registered (or allowed) tool names
 * @returns {string}
 */
export function unavailableToolMessage(original, name, names) {
  const candidates = suggestToolNames(name, names);
  if (candidates.length === 0) return original;
  return `${original} Tool "${name}" is not available in this session. Did you mean: ${candidates.join(", ")}?`;
}

export class ToolExecutor {
  /**
   * @param {object} options
   * @param {import("./registry.js").ToolRegistry} options.registry
   * @param {(info: { tool: KernelToolDef, args: Record<string, any>, callId?: string, signal: AbortSignal, context: KernelToolContext }) => Promise<{ allow: boolean, reason?: string, args?: Record<string, any> }>|{ allow: boolean, reason?: string, args?: Record<string, any> }} [options.guard]
   * @param {(info: { tool: KernelToolDef, args: Record<string, any>, callId?: string, result: KernelToolResult }) => Promise<KernelToolResult>|KernelToolResult} [options.clamp]
   * @param {{ timeoutMs?: number }} [options.defaults] Reserved; P1 does not enforce per-call timeouts.
   * @param {() => number} [options.now] Injectable clock for `durationMs` (tests).
   */
  constructor({ registry, guard, clamp, hooks = null, defaults = {}, now = () => Date.now() } = {}) {
    if (!registry || typeof registry.get !== "function") {
      throw new Error("ToolExecutor 需要 ToolRegistry 实例");
    }
    if (guard !== undefined && guard !== null && typeof guard !== "function") {
      throw new Error("guard 必须是函数");
    }
    if (clamp !== undefined && clamp !== null && typeof clamp !== "function") {
      throw new Error("clamp 必须是函数");
    }
    if (typeof now !== "function") throw new Error("now 必须是函数");

    this.registry = registry;
    this.guard = guard || null;
    this.clamp = clamp || null;
    this.hooks = hooks || null;
    this.defaults = { ...defaults };
    this.now = now;
  }

  /**
   * Run one tool call through the full pipeline. Never throws for expected
   * failures — they come back as `{ isError: true }` results.
   *
   * @param {{ name: string, args?: Record<string, any>, callId?: string, signal?: AbortSignal, context?: Record<string, any>, suggestNames?: Iterable<string> }} call
   *   `suggestNames` (internal, used by `executeBatch`) restricts "Did you mean"
   *   candidates to names that pass the batch's allow/deny filter.
   * @returns {Promise<KernelToolResult>}
   */
  async execute({ name, args = {}, callId, signal, context = {}, suggestNames } = {}) {
    const toolCallId = idOf(callId);
    const toolName = typeof name === "string" ? name : name === undefined || name === null ? "" : String(name);

    /* 1. unknown tool ------------------------------------------------ */
    const tool = this.registry.get(name);
    if (!tool) {
      // H-9: point the model at the closest registered names (plain text when nothing is close).
      const names = suggestNames ?? (typeof this.registry.names === "function" ? this.registry.names() : []);
      return {
        toolCallId,
        toolName,
        content: [textBlock(unavailableToolMessage(`未知工具：${toolName}`, toolName, names))],
        recovery: recovery("unavailable"),
        isError: true,
        durationMs: 0,
      };
    }

    const started = this.now();

    /* 2. arguments must be a plain object ---------------------------- */
    if (!isPlainObject(args)) {
      return {
        toolCallId,
        toolName,
        content: [textBlock("参数必须是对象")],
        recovery: recovery("arguments"),
        isError: true,
        durationMs: this.#duration(started),
      };
    }

    /* 3. context completion ------------------------------------------ */
    const contextIn = context && typeof context === "object" ? context : {};
    const resolvedHooks = typeof this.hooks === "function" ? this.hooks() : this.hooks;
    /** @type {KernelToolContext} */
    const ctx = {
      sessionId: "",
      cwd: "",
      meta: {},
      ...(resolvedHooks?.onBeforeFileWrite ? { onBeforeFileWrite: resolvedHooks.onBeforeFileWrite } : {}),
      ...(resolvedHooks?.onAfterFileWrite ? { onAfterFileWrite: resolvedHooks.onAfterFileWrite } : {}),
      ...contextIn,
      toolCallId,
      signal: signal || contextIn.signal || new AbortController().signal,
    };

    if (ctx.signal.aborted) return this.#blocked(started, toolCallId, toolName, "已中止");

    /* 4. read-only policy -------------------------------------------- */
    if (ctx.readOnly === true && tool.readOnly !== true) {
      return {
        toolCallId,
        toolName,
        content: [textBlock(`当前会话为只读约束，禁止执行变更类工具 ${toolName}。`)],
        recovery: recovery("permission"),
        isError: true,
        blocked: true,
        durationMs: this.#duration(started),
      };
    }

    /* 5. Validate before asking for approval. Never repair after it. */
    const invalid = ({ error, kind }) => ({
      toolCallId, toolName, content: [textBlock(error)], isError: true,
      recovery: recovery(kind), durationMs: this.#duration(started),
    });
    const checked = checkArguments(tool, args);
    if (checked.error) return invalid(checked);
    let effectiveArgs = checked.args;
    if (this.guard) {
      let decision;
      try {
        decision = await this.guard({ tool, args: effectiveArgs, callId, signal: ctx.signal, context: ctx });
      } catch (err) {
        // A failing policy must fail closed: deny instead of executing.
        return this.#blocked(started, toolCallId, toolName, `工具调用被拒绝：${err?.message || "未获授权"}`);
      }
      if (!decision || decision.allow !== true) {
        const reason = decision && typeof decision.reason === "string" && decision.reason ? decision.reason : "未获授权";
        return this.#blocked(started, toolCallId, toolName, `工具调用被拒绝：${reason}`,
          reason.includes("<tool_recovery_hint>") ? "loop" : "permission");
      }
      if (decision.args !== undefined) effectiveArgs = decision.args;
      if (!isPlainObject(effectiveArgs)) return invalid({ error: "参数必须是对象", kind: "arguments" });
      const approved = checkArguments(tool, effectiveArgs, false);
      if (approved.error) return invalid(approved);
    }

    // An approval may arrive after cancellation. Never start a late write.
    if (ctx.signal.aborted) return this.#blocked(started, toolCallId, toolName, "已中止");

    /* 6. execute + normalize ----------------------------------------- */
    let normalized;
    let cause;
    try {
      normalized = normalizeReturn(await tool.execute(effectiveArgs, ctx));
    } catch (err) {
      cause = err;
      const message = err && err.message !== undefined ? err.message : String(err);
      normalized = { content: [textBlock(`工具执行失败：${message}`)], isError: true };
    }
    try {
      await resolvedHooks?.onToolExecuted?.({ tool, args: effectiveArgs, result: normalized, context: ctx });
    } catch {
      /* observer hook must never fail a completed tool call */
    }

    /** @type {KernelToolResult} */
    let result = {
      toolCallId,
      toolName,
      content: normalized.content,
      isError: normalized.isError === true,
    };
    if (normalized.details !== undefined) result.details = normalized.details;
    if (result.isError) result.recovery = executionRecovery(tool, result, cause);

    /* 7. clamp ------------------------------------------------------- */
    if (this.clamp) {
      try {
        const clamped = await this.clamp({ tool, args: effectiveArgs, callId, result });
        if (clamped && typeof clamped === "object" && !Array.isArray(clamped)) {
          const merged = { ...result, ...clamped };
          merged.content =
            clamped.content === undefined || clamped.content === null
              ? result.content
              : normalizeContent(clamped.content);
          result = merged;
        }
      } catch {
        // A failing clamp hook must not lose the tool's output.
      }
    }

    /* 8. fill the kernel-owned fields -------------------------------- */
    return {
      ...result,
      toolCallId: toolCallId || idOf(result.toolCallId),
      toolName,
      isError: result.isError === true,
      durationMs: this.#duration(started),
    };
  }

  /**
   * Execute a batch of tool calls. Results come back in input order.
   *
   * - `allow` / `deny` filter the batch (same semantics as `registry.list`:
   *   allow keeps only listed names, deny always wins) -> `工具不可用：<name>`
   *   (+ a `Did you mean` hint when an allowed name is close, H-9).
   * - Consecutive `concurrency: "safe"` calls run in parallel (Promise.all);
   *   `exclusive` (and the default) run one at a time.
   * - One failing or denied call never affects the others.
   * - With an already-aborted signal, calls that have not started return
   *   `已中止` instead of running.
   *
   * @param {Array<{ id?: string, name: string, args?: Record<string, any> }>} calls
   * @param {{ signal?: AbortSignal, context?: Record<string, any>, allow?: Iterable<string>|string, deny?: Iterable<string>|string }} [options]
   * @returns {Promise<KernelToolResult[]>}
   */
  async executeBatch(calls, { signal, context = {}, allow, deny } = {}) {
    if (!Array.isArray(calls)) throw new Error("executeBatch 需要 calls 数组");
    const allowSet = toNameSet(allow);
    const denySet = toNameSet(deny);
    const contextIn = context && typeof context === "object" ? context : {};

    // H-9: for calls filtered out by allow/deny, suggest only names that pass the same filter.
    const callableNames = typeof this.registry.names === "function"
      ? this.registry.names().filter((n) => !(denySet && denySet.has(n)) && !(allowSet && !allowSet.has(n)))
      : [];

    /** @type {Array<{ kind: 'unavailable'|'run', name: string, call: any, safe: boolean }>} */
    const plan = calls.map((call) => {
      const raw = call && call.name !== undefined && call.name !== null ? call.name : "";
      const name = typeof raw === "string" ? raw : String(raw);
      const denied = (denySet && denySet.has(name)) || (allowSet && !allowSet.has(name));
      if (denied) return { kind: "unavailable", name, call, safe: false };
      const def = this.registry.get(name);
      return { kind: "run", name, call, safe: def?.concurrency === TOOL_CONCURRENCY.SAFE };
    });

    /** @type {KernelToolResult[]} */
    const results = new Array(plan.length);
    let index = 0;
    while (index < plan.length) {
      const item = plan[index];
      if (item.kind === "unavailable") {
        results[index] = {
          toolCallId: idOf(item.call?.id),
          toolName: item.name,
          content: [textBlock(unavailableToolMessage(`工具不可用：${item.name}`, item.name, callableNames))],
          recovery: recovery("unavailable"),
          isError: true,
          blocked: true,
          durationMs: 0,
        };
        index += 1;
        continue;
      }
      if (item.safe) {
        const run = [index];
        let next = index + 1;
        while (next < plan.length && plan[next].kind === "run" && plan[next].safe) {
          run.push(next);
          next += 1;
        }
        const chunk = await Promise.all(run.map((i) => this.#runCall(plan[i].call, plan[i].name, signal, contextIn, callableNames)));
        run.forEach((i, offset) => {
          results[i] = chunk[offset];
        });
        index = next;
        continue;
      }
      results[index] = await this.#runCall(item.call, item.name, signal, contextIn, callableNames);
      index += 1;
    }
    return results;
  }

  /* ----------------------------------------------------------- internals */

  /**
   * Run one call of a batch, honouring an aborted signal and isolating throws.
   * @private
   * @param {Iterable<string>|undefined} suggestNames names eligible as "Did you mean" candidates
   */
  async #runCall(call, name, signal, context, suggestNames) {
    const toolCallId = idOf(call?.id);
    if (signal?.aborted) {
      return {
        toolCallId,
        toolName: name,
        content: [textBlock("已中止")],
        recovery: recovery("aborted"),
        isError: true,
        durationMs: 0,
      };
    }
    try {
      return await this.execute({ name, args: call?.args, callId: call?.id, signal, context, suggestNames });
    } catch (err) {
      const message = err && err.message !== undefined ? err.message : String(err);
      return {
        toolCallId,
        toolName: name,
        content: [textBlock(`工具执行失败：${message}`)],
        isError: true,
        durationMs: 0,
      };
    }
  }

  /** @private */
  #blocked(started, toolCallId, toolName, text, kind = text === "已中止" ? "aborted" : "permission") {
    return {
      toolCallId,
      toolName,
      content: [textBlock(text)],
      recovery: recovery(kind),
      isError: true,
      blocked: true,
      durationMs: this.#duration(started),
    };
  }

  /** @private */
  #duration(started) {
    const value = this.now() - started;
    return Number.isFinite(value) && value >= 0 ? value : 0;
  }
}
