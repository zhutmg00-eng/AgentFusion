/**
 * Kernel P2 — safety guards (loop guard + approval gate + output clamp/spool).
 *
 * Contract: docs/KERNEL_P2_P3_CONTRACT.md §P2-B. The backend injects
 * these hooks for main and delegated turns alike.
 *
 *   guard({ tool, args, callId, signal, context }) → { allow, reason? }
 *   clamp({ tool, args, callId, result })          → KernelToolResult
 *
 * plus `reset()` (called once per user turn by the integrator) and
 * `canonicalizeToolSpecs()` for a stable tool order (KV prefix cache friendly).
 *
 * Pipeline order (fixed by the contract):
 *
 *   guard: loopGuard.check → gate(event, { signal }) → allow        (gate fail-closed)
 *   clamp: loopGuard.recordOutcome + metric → clamp/spool long text  (never loses output)
 *
 * @typedef {import("../contracts.js").KernelToolSpec} KernelToolSpec
 * @typedef {import("../contracts.js").KernelToolResult} KernelToolResult
 */
import { ToolLoopGuard } from "../../engine/tool_accuracy.js";
import { createGuard } from "./loop_guard.js";
import { createOutputClamper } from "./output_clamp.js";

export { createGuard } from "./loop_guard.js";
export { applyOutputClamp, createOutputClamper, resolveThresholdChars, resolveUseLegacy } from "./output_clamp.js";

/** Metric sink isolation: a broken sink must never change a decision. */
function safeMetric(onMetric, metric) {
  if (typeof onMetric !== "function") return;
  try {
    onMetric(metric);
  } catch {
    /* metrics are best-effort */
  }
}

/**
 * Build the kernel guard / clamp pair for a `ToolExecutor`.
 *
 * @param {{
 *   runner?: { fileSpace?: any, sessionId?: string, runnerKey?: string } | null,
 *   gate?: ((event: { toolName: string, input: Record<string, any>, toolCallId?: string }, ctx: { signal?: AbortSignal }) => Promise<{ block?: boolean, reason?: string }|undefined>|{ block?: boolean, reason?: string }|undefined) | null,
 *   thresholdChars?: number,
 *   useLegacy?: boolean,
 *   loopGuard?: { check?: Function, recordOutcome?: Function, reset?: Function } | null,
 *   onMetric?: ((metric: Record<string, any>) => void) | null,
 * }} [options]
 * @returns {{
 *   guard: (info: { tool?: any, args?: Record<string, any>, callId?: string, signal?: AbortSignal, context?: any }) => Promise<{ allow: boolean, reason?: string }>,
 *   clamp: (info: { tool?: any, args?: Record<string, any>, callId?: string, result?: KernelToolResult }) => Promise<KernelToolResult>,
 *   reset: () => void,
 * }}
 */
export function createKernelGuards({ runner = null, gate = null, thresholdChars, useLegacy, loopGuard, onMetric = null } = {}) {
  const activeLoopGuard = loopGuard || new ToolLoopGuard();
  const { clampResult } = createOutputClamper({ thresholdChars, useLegacy, runner });

  const guard = createGuard({ loopGuard: activeLoopGuard, gate: gate || null, onMetric });

  /**
   * `ToolExecutor.clamp`: record the outcome, then clamp/spool oversized text.
   * Any internal failure returns the untouched result.
   *
   * @param {{ tool?: any, args?: Record<string, any>, callId?: string, result?: KernelToolResult }} [info]
   * @returns {Promise<KernelToolResult>}
   */
  const clamp = async function clamp({ tool, args, callId, result } = {}) {
    const toolName = String(tool?.name ?? "");
    const input = args && typeof args === "object" ? args : {};
    const ok = !(result && result.isError === true);

    try {
      activeLoopGuard.recordOutcome?.(toolName, input, ok, callId, result?.content);
    } catch {
      /* loop bookkeeping must never lose a tool result */
    }
    safeMetric(onMetric, { type: "tool_result", tool: toolName, ok });

    try {
      return clampResult({ toolName, callId, result });
    } catch {
      return result;
    }
  };

  /** Reset per-turn loop-guard state (the integrator calls this on turn start). */
  const reset = function reset() {
    try {
      activeLoopGuard.reset?.();
    } catch {
      /* reset is best-effort */
    }
  };

  return { guard, clamp, reset };
}

/**
 * Stable tool ordering for the model request: a fresh array sorted ascending by
 * `name` (UTF-16 code-unit order), ties keep their original relative order.
 * The input array is never modified — a stable order keeps the prompt prefix
 * (and therefore the KV cache) byte-identical across turns.
 *
 * @param {KernelToolSpec[]} specs
 * @returns {KernelToolSpec[]}
 */
export function canonicalizeToolSpecs(specs) {
  if (!Array.isArray(specs)) return [];
  const decorated = specs.map((spec, index) => ({ spec, index, name: String(spec?.name ?? "") }));
  decorated.sort((a, b) => {
    if (a.name < b.name) return -1;
    if (a.name > b.name) return 1;
    return a.index - b.index;
  });
  return decorated.map((item) => item.spec);
}
