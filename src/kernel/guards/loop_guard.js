/**
 * Kernel P2-B — the pre-execution decision stage (loop guard + approval gate).
 *
 * Contract: docs/KERNEL_P2_P3_CONTRACT.md §P2-B. Order is fixed:
 *
 *   1. loop guards    → `loopGuard.check(toolName, args, ctx)` for the legacy
 *                       single guard, then every entry of `extraGuards`
 *                       (H-13: an *array* of independent guards). The first
 *                       `blocked` verdict denies the call (metric `loop_prevented`,
 *                       carrying `guard: <name>`).
 *   2. `gate({ toolName, input, toolCallId }, { signal })` → `{ block: true }` ⇒ deny
 *   3. allow
 *
 * Isolation (H-13): every guard runs inside its own try/catch. A guard that
 * throws is treated as *allowing* the call and is reported through the
 * `loop_guard_error` metric — one broken guard must never take the others
 * down with it, and never deny a call on its own.
 *
 * The gate is fail-closed: a throwing gate denies the call instead of letting
 * it through, because the gate carries approval floors and hooks.json policy.
 *
 * @typedef {import("../contracts.js").KernelToolDef} KernelToolDef
 * @typedef {{ allow: boolean, reason?: string }} GuardDecision
 * @typedef {{ blocked?: boolean, reason?: string, count?: number, guard?: string }} LoopVerdict
 * @typedef {{ name?: string, check?: (toolName: string, args: Record<string, any>, ctx?: Record<string, any>) => LoopVerdict, recordOutcome?: Function, reset?: Function }} GuardObject
 */

import { classifyToolSafety } from "../../engine/tool_accuracy.js";

/** Name reported for the legacy single loop guard. */
const LEGACY_GUARD_NAME = "loop";

// This hint affects only duplicate suppression, never access or scheduling.
function tracksMutation(tool, input) {
  if (tool?.readOnly === true) return false;
  if (tool?.annotations?.destructiveHint === true) return true;
  if (tool?.name === "memory" && ["search", "list"].includes(input.action)) return false;
  return !classifyToolSafety(tool?.name, tool).readOnly;
}

/** Fallback reason when the gate blocks without explaining itself. */
const DEFAULT_DENY_REASON = "工具调用被拒绝";

/**
 * Run the metric sink in isolation: a broken sink must never change a decision.
 * @param {((metric: Record<string, any>) => void)|null|undefined} onMetric
 * @param {Record<string, any>} metric
 */
function safeMetric(onMetric, metric) {
  if (typeof onMetric !== "function") return;
  try {
    onMetric(metric);
  } catch {
    /* metrics are best-effort */
  }
}

/** @param {any} value */
function isPlainObject(value) {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

/**
 * Normalise one guard entry into `{ name, check }`.
 * Accepted shapes: an object with `check()` (ToolLoopGuard, H-13 guards) or a
 * bare `check` function. `null` / non-function entries are skipped.
 * @param {GuardObject|((toolName: string, args: Record<string, any>, ctx?: Record<string, any>) => LoopVerdict)|null|undefined} entry
 * @param {number} index
 * @returns {{ name: string, check: Function }|null}
 */
function normalizeGuardEntry(entry, index) {
  if (typeof entry === "function") return { name: `guard_${index}`, check: entry };
  if (!isPlainObject(entry) || typeof entry.check !== "function") return null;
  const name = typeof entry.name === "string" && entry.name ? entry.name : `guard_${index}`;
  return { name, check: entry.check.bind(entry) };
}

/**
 * Run ONE guard in isolation.
 * @returns {{ verdict: LoopVerdict, error?: any }}
 */
function runGuardIsolated(guard, toolName, input, ctx) {
  try {
    const verdict = guard.check(toolName, input, ctx);
    return { verdict: isPlainObject(verdict) ? verdict : {} };
  } catch (error) {
    return { verdict: {}, error };
  }
}

/**
 * Build the `ToolExecutor.guard` middleware.
 *
 * @param {{
 *   loopGuard?: GuardObject | null,
 *   guards?: Array<GuardObject|Function|null|undefined>|null,
 *   gate?: ((event: { toolName: string, input: Record<string, any>, toolCallId?: string }, ctx: { signal?: AbortSignal }) => Promise<{ block?: boolean, reason?: string }|undefined>|{ block?: boolean, reason?: string }|undefined) | null,
 *   onMetric?: ((metric: Record<string, any>) => void) | null,
 * }} [options]
 *   loopGuard  The legacy single guard (ToolLoopGuard). Kept first so the
 *              existing three checks keep their priority.
 *   guards     H-13: additional independent guards, run after `loopGuard`.
 * @returns {(info: { tool?: KernelToolDef|{ name?: string }, args?: Record<string, any>, callId?: string, signal?: AbortSignal, context?: any, step?: any }) => Promise<GuardDecision> & { recordOutcome: Function, reset: Function, guards: Array<{ name: string }> }}
 */
export function createGuard({ loopGuard = null, guards = null, gate = null, onMetric = null } = {}) {
  /** @type {Array<{ name: string, check: Function, recordOutcome?: Function, reset?: Function }>} */
  const entries = [];
  const legacy = normalizeGuardEntry(loopGuard, 0);
  if (legacy) {
    entries.push({
      ...legacy,
      name: LEGACY_GUARD_NAME,
      recordOutcome: typeof loopGuard.recordOutcome === "function" ? loopGuard.recordOutcome.bind(loopGuard) : undefined,
      reset: typeof loopGuard.reset === "function" ? loopGuard.reset.bind(loopGuard) : undefined,
    });
  }
  for (const extra of Array.isArray(guards) ? guards : []) {
    const normalised = normalizeGuardEntry(extra, entries.length);
    if (!normalised) continue;
    entries.push({
      ...normalised,
      recordOutcome: typeof extra?.recordOutcome === "function" ? extra.recordOutcome.bind(extra) : undefined,
      reset: typeof extra?.reset === "function" ? extra.reset.bind(extra) : undefined,
    });
  }

  /**
   * @param {{ tool?: any, args?: Record<string, any>, callId?: string, signal?: AbortSignal, context?: any, step?: any }} [info]
   * @returns {Promise<GuardDecision>}
   */
  async function guard({ tool, args, callId, signal, step } = {}) {
    const toolName = String(tool?.name ?? "");
    const input = args && typeof args === "object" ? args : {};

    /* 1. loop guards (array; each isolated) --------------------------- */
    if (entries.length) {
      const ctx = {
        callId,
        mutating: tracksMutation(tool, input),
        perCallConsent: typeof gate === "function" && tool?.perCallConsent === true,
        ...(step !== undefined ? { step } : {}),
      };
      for (const entry of entries) {
        const { verdict, error } = runGuardIsolated(entry, toolName, input, ctx);
        if (error) {
          // A broken guard allows the call; the others still get their say.
          safeMetric(onMetric, {
            type: "loop_guard_error",
            guard: entry.name,
            tool: toolName,
            toolCallId: callId,
            error: String(error?.message ?? error),
          });
          continue;
        }
        if (verdict?.blocked) {
          safeMetric(onMetric, {
            type: "loop_prevented",
            guard: entry.name,
            tool: toolName,
            count: verdict.count,
            toolCallId: callId,
          });
          return { allow: false, reason: verdict.reason || "检测到重复调用循环，已阻止本次工具调用" };
        }
      }
    }

    /* 2. approval / hooks gate (fail-closed) ------------------------ */
    if (typeof gate === "function") {
      const deny = (reason) => {
        try { recordOutcome(toolName, input, false, callId); } catch { /* still deny */ }
        return { allow: false, reason };
      };
      let gateVerdict;
      try {
        gateVerdict = await gate(
          {
            toolName,
            input,
            toolCallId: callId,
          },
          {
            signal,
            tool,
            readOnly: tool?.readOnly === true,
            ...(tool?.metadata !== undefined ? { metadata: tool.metadata } : {}),
            ...(tool?.annotations !== undefined ? { annotations: tool.annotations } : {}),
          },
        );
      } catch (err) {
        const message = err && err.message !== undefined ? err.message : String(err);
        return deny(`工具调用被拒绝：${message}`);
      }
      if (gateVerdict?.block) {
        return deny(gateVerdict.reason || DEFAULT_DENY_REASON);
      }
    }

    /* 3. allowed ---------------------------------------------------- */
    return { allow: true };
  }

  /** Forward an outcome to every guard that records one (isolated). */
  function recordOutcome(toolName, args, ok, callId, content) {
    for (const entry of entries) {
      if (typeof entry.recordOutcome !== "function") continue;
      try {
        entry.recordOutcome(toolName, args, ok, callId, content);
      } catch (error) {
        safeMetric(onMetric, { type: "loop_guard_error", guard: entry.name, tool: String(toolName ?? ""), stage: "recordOutcome", error: String(error?.message ?? error) });
      }
    }
  }

  /** Reset every guard (per user turn). A broken guard is reported, not propagated. */
  function reset() {
    for (const entry of entries) {
      if (typeof entry.reset !== "function") continue;
      try {
        entry.reset();
      } catch (error) {
        safeMetric(onMetric, { type: "loop_guard_error", guard: entry.name, stage: "reset", error: String(error?.message ?? error) });
      }
    }
  }

  guard.recordOutcome = recordOutcome;
  guard.reset = reset;
  guard.guards = entries.map(({ name }) => ({ name }));
  return guard;
}
