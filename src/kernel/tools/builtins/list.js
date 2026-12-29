/**
 * Builtin `ls` tool (P6) — list a directory, sorted by name with a `/` suffix
 * on directories.
 *
 * Contract: docs/KERNEL_P6_CONTRACT.md §M.
 *
 * @typedef {import("../../contracts.js").KernelToolDef} KernelToolDef
 * @typedef {import("../../contracts.js").KernelToolContext} KernelToolContext
 */
import fsp from "node:fs/promises";
import path from "node:path";

import {
  LIMITS,
  abortedResult,
  argInt,
  argString,
  displayPath,
  errorResult,
  isAborted,
  resolveToolPath,
  textResult,
} from "./shared.js";

/**
 * Case-insensitive alphabetical comparison, locale independent, with a stable
 * tie-break on the raw names.
 * @param {string} a
 * @param {string} b
 */
function compareNames(a, b) {
  const left = a.toLowerCase();
  const right = b.toLowerCase();
  if (left < right) return -1;
  if (left > right) return 1;
  if (a < b) return -1;
  if (a > b) return 1;
  return 0;
}

/**
 * @param {string} cwd
 * @param {{ defaultLimit?: number }} [options]
 * @returns {KernelToolDef}
 */
export function createLsTool(cwd, options = {}) {
  const defaultCwd = cwd || process.cwd();
  const defaultLimit = Math.max(1, Math.trunc(options.defaultLimit ?? LIMITS.lsEntries));

  return {
    name: "ls",
    label: "ls",
    description:
      "List a directory: one entry per line, sorted alphabetically (case-insensitive), directories marked with a " +
      `trailing '/'. Dotfiles are included. Default limit ${defaultLimit} entries.`,
    parameters: {
      type: "object",
      properties: {
        path: { type: "string", description: "Directory to list (default: the working directory)" },
        limit: { type: "number", description: `Maximum number of entries (default ${defaultLimit})` },
      },
    },
    readOnly: true,
    concurrency: "safe",
    source: "builtin",
    async execute(args, ctx) {
      const signal = ctx?.signal;
      if (isAborted(signal)) return abortedResult();
      try {
        return await run(args, ctx, signal);
      } catch (err) {
        return errorResult(`ls 失败：${err?.message || err}`);
      }
    },
  };

  /**
   * @param {Record<string, any>} args
   * @param {KernelToolContext|undefined} ctx
   * @param {AbortSignal|undefined} signal
   */
  async function run(args, ctx, signal) {
    const limit = argInt(args, "limit", defaultLimit, { min: 1, max: 100000 });
    const cwdBase = ctx?.cwd || defaultCwd;
    const dir = resolveToolPath(defaultCwd, ctx, argString(args, "path") || ".");
    const shown = displayPath(dir, cwdBase);

    let stat;
    try {
      stat = await fsp.stat(dir);
    } catch (err) {
      if (err?.code === "ENOENT" || err?.code === "ENOTDIR") return errorResult(`路径不存在：${shown}`);
      return errorResult(`无法访问 ${shown}：${err?.message || err}`);
    }
    if (!stat.isDirectory()) return errorResult(`不是目录：${shown}`);
    if (isAborted(signal)) return abortedResult();

    /** @type {import("node:fs").Dirent[]} */
    let dirents;
    try {
      dirents = await fsp.readdir(dir, { withFileTypes: true });
    } catch (err) {
      return errorResult(`无法读取目录 ${shown}：${err?.message || err}`);
    }
    if (isAborted(signal)) return abortedResult();

    if (dirents.length === 0) return textResult("（空目录）", { details: { path: dir, count: 0 } });

    const names = dirents.map((dirent) => dirent.name).sort(compareNames);
    /** @type {string[]} */
    const lines = [];
    let limitReached = false;
    for (const name of names) {
      if (lines.length >= limit) {
        limitReached = true;
        break;
      }
      if (signal?.aborted) return abortedResult();
      let isDir = false;
      try {
        const entryStat = await fsp.stat(path.join(dir, name));
        isDir = entryStat.isDirectory();
      } catch {
        // A broken link still exists as an entry; list it without a suffix.
        isDir = false;
      }
      lines.push(isDir ? `${name}/` : name);
    }

    let text = lines.join("\n");
    if (limitReached) text += `\n\n[已达上限 ${limit} 条：提高 limit 可查看更多]`;
    return textResult(text, { details: { path: dir, count: lines.length, truncated: limitReached } });
  }
}
