/**
 * Kernel P2-B — the pre-execution decision stage (loop guard + approval gate).
 *
 * Contract: docs/KERNEL_P2_P3_CONTRACT.md §P2-B. Order is fixed:
 *
 *   1. `loopGuard.check(toolName, args)`   → blocked ⇒ deny (metric `loop_prevented`)
 *   2. `gate({ toolName, input, toolCallId }, { signal })` → `{ block: true }` ⇒ deny
 *   3. allow
 *
 * The gate is fail-closed: a throwing gate denies the call instead of letting
 * it through, because the gate carries approval floors and hooks.json policy.
 *
 * @typedef {import("../contracts.js").KernelToolDef} KernelToolDef
 * @typedef {{ allow: boolean, reason?: string }} GuardDecision
 */

import { classifyToolSafety } from "../../engine/tool_accuracy.js";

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

/**
 * Build the `ToolExecutor.guard` middleware.
 *
 * @param {{
 *   loopGuard?: { check?: (toolName: string, args: Record<string, any>) => { blocked?: boolean, reason?: string, count?: number } } | null,
 *   gate?: ((event: { toolName: string, input: Record<string, any>, toolCallId?: string }, ctx: { signal?: AbortSignal }) => Promise<{ block?: boolean, reason?: string }|undefined>|{ block?: boolean, reason?: string }|undefined) | null,
 *   onMetric?: ((metric: Record<string, any>) => void) | null,
 * }} [options]
 * @returns {(info: { tool?: KernelToolDef|{ name?: string }, args?: Record<string, any>, callId?: string, signal?: AbortSignal, context?: any }) => Promise<GuardDecision>}
 */
export function createGuard({ loopGuard = null, gate = null, onMetric = null } = {}) {
  /**
   * @param {{ tool?: any, args?: Record<string, any>, callId?: string, signal?: AbortSignal, context?: any }} [info]
   * @returns {Promise<GuardDecision>}
   */
  return async function guard({ tool, args, callId, signal } = {}) {
    const toolName = String(tool?.name ?? "");
    const input = args && typeof args === "object" ? args : {};

    /* 1. loop guard ------------------------------------------------- */
    const verdict = loopGuard?.check?.(toolName, input, {
      callId, mutating: tracksMutation(tool, input),
      perCallConsent: typeof gate === "function" && tool?.perCallConsent === true,
    });
    if (verdict?.blocked) {
      safeMetric(onMetric, { type: "loop_prevented", tool: toolName, count: verdict.count, toolCallId: callId });
      return { allow: false, reason: verdict.reason || "检测到重复调用循环，已阻止本次工具调用" };
    }

    /* 2. approval / hooks gate (fail-closed) ------------------------ */
    if (typeof gate === "function") {
      const deny = (reason) => {
        try { loopGuard?.recordOutcome?.(toolName, input, false, callId); } catch { /* still deny */ }
        return { allow: false, reason };
      };
      let gateVerdict;
      try {
        gateVerdict = await gate({ toolName, input, toolCallId: callId }, { signal });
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
  };
}
