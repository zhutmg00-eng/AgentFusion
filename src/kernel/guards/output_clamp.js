/**
 * Kernel P2-B — tool output clamp / spool middleware (the output half of the
 * `ToolExecutor.guard` / `ToolExecutor.clamp` pair).
 *
 * Contract: docs/KERNEL_P2_P3_CONTRACT.md §P2-B. The heavy lifting lives in
 * `src/engine/clamp.js` (`clampToolOutput` / `spoolToolOutput`); this module only
 * decides *which* result blocks to hand over and how to flag the result.
 *
 * Rules (in order):
 *   1. Error results are left untouched (the guard already recorded the outcome).
 *   2. `task_file_read` results with `details.paged === true` are left untouched —
 *      the tool already produced a deliberate page slice.
 *   3. A `type: "text"` block is only clamped when `text.length > thresholdChars`.
 *   4. `useLegacy` → `clampToolOutput` (head+tail, `legacy` notice), else
 *      `spoolToolOutput` (`<persisted-output>` stub, default).
 *   5. When at least one block was replaced the result gets
 *      `details = { ...details, is_clamped: true, is_spooled: !useLegacy }`.
 *
 * Any failure inside the clamp path returns the ORIGINAL result untouched: a
 * broken clamp must never swallow a tool's output.
 */
import { clampToolOutput, spoolToolOutput } from "../../engine/clamp.js";

/** Default threshold when neither the caller nor the env provides one. */
export const DEFAULT_SPOOL_THRESHOLD_CHARS = 8192;

/** Tools whose paged reads are already size-bounded and must not be re-clamped. */
const PAGED_SKIP_TOOLS = Object.freeze(["task_file_read"]);

/**
 * Resolve the output threshold: explicit positive number → env → default.
 * @param {unknown} value
 * @returns {number}
 */
export function resolveThresholdChars(value) {
  const explicit = Number(value);
  if (value !== undefined && value !== null && Number.isFinite(explicit) && explicit > 0) return explicit;
  const fromEnv = Number(process.env.FUSION_SPOOL_THRESHOLD_CHARS || DEFAULT_SPOOL_THRESHOLD_CHARS);
  return Number.isFinite(fromEnv) && fromEnv > 0 ? fromEnv : DEFAULT_SPOOL_THRESHOLD_CHARS;
}

/**
 * Resolve the output format: explicit boolean → `FUSION_SPOOL_FORMAT === "legacy"`.
 * @param {unknown} value
 * @returns {boolean} true when the legacy `clampToolOutput` format is requested.
 */
export function resolveUseLegacy(value) {
  if (value === undefined || value === null) return process.env.FUSION_SPOOL_FORMAT === "legacy";
  return Boolean(value);
}

/**
 * Clamp one text block through the shared engine helpers.
 * @param {{ text: string }} block
 * @param {{ toolName: string, callId: string|undefined, threshold: number, legacy: boolean, runner: any }} ctx
 * @returns {{ text: string }|null} The replacement text, or `null` when nothing changed.
 */
function clampBlockText(block, { toolName, callId, threshold, legacy, runner }) {
  const shared = {
    toolName,
    toolCallId: callId,
    fileSpace: runner?.fileSpace ?? null,
    roomId: runner?.sessionId ?? runner?.runnerKey,
  };
  const out = legacy
    ? clampToolOutput(block.text, { ...shared, maxChars: threshold })
    : spoolToolOutput(block.text, { ...shared, thresholdChars: threshold });
  const next = out && typeof out.text === "string" ? out.text : null;
  if (next === null || next === block.text) return null;
  return { text: next };
}

/**
 * Apply the output clamp to one `KernelToolResult`.
 *
 * Never mutates the input result or its blocks: a new result object is returned
 * only when at least one block was actually replaced.
 *
 * @param {import("../contracts.js").KernelToolResult} result
 * @param {{ toolName?: string, callId?: string, threshold: number, legacy: boolean, runner?: any }} options
 * @returns {import("../contracts.js").KernelToolResult}
 */
export function applyOutputClamp(result, { toolName = "", callId, threshold, legacy, runner = null } = {}) {
  if (!result || typeof result !== "object") return result;
  if (result.isError === true) return result;
  if (PAGED_SKIP_TOOLS.includes(toolName) && result.details?.paged === true) return result;

  const content = Array.isArray(result.content) ? result.content : [];
  if (content.length === 0) return result;

  let replaced = false;
  const nextContent = content.map((block) => {
    if (!block || block.type !== "text" || typeof block.text !== "string") return block;
    if (block.text.length <= threshold) return block;
    const clamped = clampBlockText(block, { toolName, callId, threshold, legacy, runner });
    if (!clamped) return block;
    replaced = true;
    return { ...block, text: clamped.text };
  });
  if (!replaced) return result;

  return {
    ...result,
    content: nextContent,
    details: { ...(result.details && typeof result.details === "object" ? result.details : {}), is_clamped: true, is_spooled: !legacy },
  };
}

/**
 * Build the `ToolExecutor.clamp` output stage.
 *
 * @param {{
 *   thresholdChars?: number,
 *   useLegacy?: boolean,
 *   runner?: any,
 * }} [options]
 * @returns {{ clampResult: (info: { toolName?: string, callId?: string, result: any }) => any, thresholdChars: number, useLegacy: boolean }}
 */
export function createOutputClamper({ thresholdChars, useLegacy, runner = null } = {}) {
  const threshold = resolveThresholdChars(thresholdChars);
  const legacy = resolveUseLegacy(useLegacy);
  const clampResult = ({ toolName = "", callId, result } = {}) =>
    applyOutputClamp(result, { toolName, callId, threshold, legacy, runner });
  return { clampResult, thresholdChars: threshold, useLegacy: legacy };
}
