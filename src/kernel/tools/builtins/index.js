/**
 * AgentFusion Kernel builtin tool set (P6) — the self-owned replacement for
 * pi's `create*Tool` factories.
 *
 * Contract: docs/KERNEL_P6_CONTRACT.md §M. Zero third-party dependencies: the
 * search tools are pure JavaScript, the shell tools use `node:child_process`.
 *
 * ```js
 * import { createBuiltinTools } from "./tools/builtins/index.js";
 * const tools = createBuiltinTools(workspaceDir); // 8 KernelToolDef
 * registry.registerMany(tools, { source: "builtin" });
 * ```
 *
 * @typedef {import("../../contracts.js").KernelToolDef} KernelToolDef
 * @typedef {import("../../contracts.js").KernelToolContext} KernelToolContext
 */
import { createEditTool } from "./edit.js";
import { createLsTool } from "./list.js";
import { createReadTool } from "./read.js";
import { createFindTool, createGrepTool } from "./search.js";
import { createBashTool, createPowerShellTool } from "./shell.js";
import { createWriteTool } from "./write.js";

/** The eight builtin tool names, in registration order. */
export const BUILTIN_TOOL_NAMES = Object.freeze([
  "read",
  "write",
  "edit",
  "bash",
  "powershell",
  "grep",
  "find",
  "ls",
]);

/** Builtin tools without side effects (safe to run in parallel). */
export const READ_ONLY_BUILTIN_TOOL_NAMES = Object.freeze(["read", "grep", "find", "ls"]);

/**
 * Build the eight builtin {@link KernelToolDef} objects for one working
 * directory. Path arguments are resolved against `cwd` (absolute paths are
 * allowed as is); a `ctx.cwd` handed to `execute()` wins over it.
 *
 * @param {string} [cwd] Working directory; empty -> `process.cwd()`.
 * @param {{
 *   maxLines?: number,          // read: default line budget
 *   maxBytes?: number,          // read: default byte budget
 *   defaultTimeoutSeconds?: number, // bash/powershell: timeout when none is given (0 = none)
 *   maxOutputChars?: number,    // bash/powershell: output cap
 *   maxWalkEntries?: number,    // grep/find: walk cap
 *   maxFileBytes?: number,      // grep: skip bigger files
 *   lsEntries?: number,         // ls: default limit
 *   ignore?: readonly string[], // grep/find: directory names to skip
 *   bashPath?: string,          // bash: explicit shell executable
 *   powershellPath?: string,    // powershell: explicit powershell.exe
 * }} [options]
 * @returns {KernelToolDef[]}
 */
export function createBuiltinTools(cwd, options = {}) {
  const root = typeof cwd === "string" && cwd.trim() ? cwd : process.cwd();
  const opts = options && typeof options === "object" ? options : {};

  return [
    createReadTool(root, opts),
    createWriteTool(root),
    createEditTool(root),
    createBashTool(root, opts),
    createPowerShellTool(root, opts),
    createGrepTool(root, opts),
    createFindTool(root, opts),
    createLsTool(root, opts.lsEntries ? { defaultLimit: opts.lsEntries } : {}),
  ];
}

export { createEditTool, createFindTool, createGrepTool, createLsTool, createReadTool, createWriteTool };
export { createBashTool, createPowerShellTool };
export { IGNORED_DIRECTORIES, LIMITS } from "./shared.js";
export { findExecutable, resolveBashShell, resolvePowerShell, resetResolvedShells } from "./shell.js";
