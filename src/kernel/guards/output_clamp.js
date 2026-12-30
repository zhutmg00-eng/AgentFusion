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
 *   3. A `type: "text"` block is only clamped when `text.length > thresholdChars`,
 *      where the threshold is resolved per tool (H-8): explicit option →
 *      `FUSION_SPOOL_THRESHOLD_CHARS` → per-tool table (shell large, search small)
 *      → `DEFAULT_SPOOL_THRESHOLD_CHARS`.
 *   4. `useLegacy` → `clampToolOutput` (head+tail, `legacy` notice), else
 *      `spoolToolOutput` (`<persisted-output>` stub, default).
 *   5. When at least one block was replaced the result gets
 *      `details = { ...details, is_clamped: true, is_spooled: !useLegacy }`.
 *
 * Any failure inside the clamp path returns the ORIGINAL result untouched: a
 * broken clamp must never swallow a tool's output.
 */
import { clampToolOutput, spoolToolOutput } from "../../engine/clamp.js";

/** Default threshold when neither the caller, the env nor the per-tool table provides one. */
export const DEFAULT_SPOOL_THRESHOLD_CHARS = 8192;

/** Large budget for shell tools: a 20k build log is still useful inline. */
export const SHELL_SPOOL_THRESHOLD_CHARS = 32768;

/** Small budget for search tools: a 6k grep hit list is already noise, spool it. */
export const SEARCH_SPOOL_THRESHOLD_CHARS = 4096;

/**
 * Per-tool output thresholds (H-8). Shell output is routinely long but still
 * worth reading inline; search results grow with the hit count and are best
 * spilled to disk early. Anything not listed falls back to
 * {@link DEFAULT_SPOOL_THRESHOLD_CHARS}.
 *
 * Keys are compared case-insensitively after trimming; MCP-style suffixes
 * (`mcp__server__grep`) are matched on their last `__` / `:` / `.` segment.
 */
export const SPOOL_THRESHOLDS_BY_TOOL = Object.freeze({
  // shell family — large budget
  bash: SHELL_SPOOL_THRESHOLD_CHARS,
  powershell: SHELL_SPOOL_THRESHOLD_CHARS,
  shell: SHELL_SPOOL_THRESHOLD_CHARS,
  sh: SHELL_SPOOL_THRESHOLD_CHARS,
  zsh: SHELL_SPOOL_THRESHOLD_CHARS,
  cmd: SHELL_SPOOL_THRESHOLD_CHARS,
  terminal: SHELL_SPOOL_THRESHOLD_CHARS,
  run_command: SHELL_SPOOL_THRESHOLD_CHARS,
  // search family — small budget
  grep: SEARCH_SPOOL_THRESHOLD_CHARS,
  find: SEARCH_SPOOL_THRESHOLD_CHARS,
  glob: SEARCH_SPOOL_THRESHOLD_CHARS,
  search: SEARCH_SPOOL_THRESHOLD_CHARS,
  ripgrep: SEARCH_SPOOL_THRESHOLD_CHARS,
  rg: SEARCH_SPOOL_THRESHOLD_CHARS,
  ls: SEARCH_SPOOL_THRESHOLD_CHARS,
  dir: SEARCH_SPOOL_THRESHOLD_CHARS,
  web_search: SEARCH_SPOOL_THRESHOLD_CHARS,
});

/** Tools whose paged reads are already size-bounded and must not be re-clamped. */
const PAGED_SKIP_TOOLS = Object.freeze(["task_file_read"]);

/**
 * Normalise a tool name for the per-tool table: trim, lower-case, and take the
 * last `__` / `:` / `.` separated segment so `mcp__srv__grep` → `grep`.
 * @param {unknown} toolName
 * @returns {string} `""` when nothing usable is given.
 */
function toolKey(toolName) {
  if (typeof toolName !== "string") return "";
  const trimmed = toolName.trim().toLowerCase();
  if (!trimmed) return "";
  const segments = trimmed.split(/__|:|\./).filter(Boolean);
  return segments.length ? segments[segments.length - 1] : "";
}

/**
 * Threshold from the per-tool table for `toolName` (case-insensitive), or
 * `null` when the tool is not listed.
 * @param {unknown} toolName
 * @returns {number|null}
 */
export function thresholdForTool(toolName) {
  const key = toolKey(toolName);
  return key && Object.prototype.hasOwnProperty.call(SPOOL_THRESHOLDS_BY_TOOL, key)
    ? SPOOL_THRESHOLDS_BY_TOOL[key]
    : null;
}

/**
 * Resolve the output threshold for one tool.
 *
 * Priority (first match wins):
 *   1. explicit positive number (`thresholdChars` option),
 *   2. `FUSION_SPOOL_THRESHOLD_CHARS` env override (positive, finite) — this
 *      deliberately beats the per-tool table so an operator can pin one
 *      number for every tool,
 *   3. per-tool table ({@link SPOOL_THRESHOLDS_BY_TOOL}; shell large, search small),
 *   4. {@link DEFAULT_SPOOL_THRESHOLD_CHARS}.
 *
 * `toolName` is optional: without it (or for an unlisted tool) the result is
 * the historical `explicit → env → default` value.
 *
 * @param {unknown} value
 * @param {string} [toolName]
 * @returns {number}
 */
export function resolveThresholdChars(value, toolName) {
  const explicit = Number(value);
  if (value !== undefined && value !== null && Number.isFinite(explicit) && explicit > 0) return explicit;
  const rawEnv = process.env.FUSION_SPOOL_THRESHOLD_CHARS;
  if (rawEnv !== undefined && rawEnv !== null && String(rawEnv).trim() !== "") {
    const fromEnv = Number(rawEnv);
    if (Number.isFinite(fromEnv) && fromEnv > 0) return fromEnv;
  }
  const perTool = thresholdForTool(toolName);
  if (perTool !== null) return perTool;
  return DEFAULT_SPOOL_THRESHOLD_CHARS;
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
 * @param {{ toolName?: string, callId?: string, threshold?: number, legacy: boolean, runner?: any }} options
 *   `threshold` omitted → resolved through `resolveThresholdChars(undefined, toolName)`.
 * @returns {import("../contracts.js").KernelToolResult}
 */
export function applyOutputClamp(result, { toolName = "", callId, threshold, legacy, runner = null } = {}) {
  if (!result || typeof result !== "object") return result;
  if (result.isError === true) return result;
  if (PAGED_SKIP_TOOLS.includes(toolName) && result.details?.paged === true) return result;
  // `threshold` is optional: a direct caller may rely on env / per-tool / default resolution.
  const limit = threshold === undefined || threshold === null ? resolveThresholdChars(undefined, toolName) : threshold;

  const content = Array.isArray(result.content) ? result.content : [];
  if (content.length === 0) return result;

  let replaced = false;
  const nextContent = content.map((block) => {
    if (!block || block.type !== "text" || typeof block.text !== "string") return block;
    if (block.text.length <= limit) return block;
    const clamped = clampBlockText(block, { toolName, callId, threshold: limit, legacy, runner });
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
 * The threshold is resolved per call with the tool name (H-8): an explicit
 * `thresholdChars` or the `FUSION_SPOOL_THRESHOLD_CHARS` env override still
 * wins for every tool; otherwise the per-tool table applies and unlisted tools
 * keep the default.
 *
 * @param {{
 *   thresholdChars?: number,
 *   useLegacy?: boolean,
 *   runner?: any,
 * }} [options]
 * @returns {{ clampResult: (info: { toolName?: string, callId?: string, result: any }) => any, thresholdChars: number, useLegacy: boolean }}
 */
export function createOutputClamper({ thresholdChars, useLegacy, runner = null } = {}) {
  const legacy = resolveUseLegacy(useLegacy);
  // Threshold for tools outside the per-tool table (also what the caller passed in, when valid).
  const defaultThreshold = resolveThresholdChars(thresholdChars);
  const clampResult = ({ toolName = "", callId, result } = {}) =>
    applyOutputClamp(result, {
      toolName,
      callId,
      threshold: resolveThresholdChars(thresholdChars, toolName),
      legacy,
      runner,
    });
  return { clampResult, thresholdChars: defaultThreshold, useLegacy: legacy };
}
