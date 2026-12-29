/**
 * Builtin `write` tool (P6) — create or overwrite a file (UTF-8), creating the
 * parent directories on the way.
 *
 * Contract: docs/KERNEL_P6_CONTRACT.md §M.
 *
 * @typedef {import("../../contracts.js").KernelToolDef} KernelToolDef
 * @typedef {import("../../contracts.js").KernelToolContext} KernelToolContext
 */
import fsp from "node:fs/promises";
import path from "node:path";

import { abortedResult, argString, displayPath, errorResult, isAborted, resolveToolPath, textResult } from "./shared.js";

/**
 * @param {string} cwd
 * @returns {KernelToolDef}
 */
export function createWriteTool(cwd) {
  const defaultCwd = cwd || process.cwd();

  return {
    name: "write",
    label: "write",
    description:
      "Write content to a file. Creates the file when it does not exist, overwrites it when it does, " +
      "and creates missing parent directories automatically. Use it for new files or complete rewrites; " +
      "use edit for targeted changes to an existing file.",
    parameters: {
      type: "object",
      properties: {
        path: { type: "string", description: "Path to the file to write (relative to the working directory or absolute)" },
        content: { type: "string", description: "Complete content to write to the file (UTF-8)" },
      },
      required: ["path", "content"],
    },
    readOnly: false,
    concurrency: "exclusive",
    source: "builtin",
    async execute(args, ctx) {
      const signal = ctx?.signal;
      if (isAborted(signal)) return abortedResult();
      try {
        return await run(args, ctx, signal);
      } catch (err) {
        return errorResult(`write 失败：${err?.message || err}`);
      }
    },
  };

  /**
   * @param {Record<string, any>} args
   * @param {KernelToolContext|undefined} ctx
   * @param {AbortSignal|undefined} signal
   */
  async function run(args, ctx, signal) {
    const rawPath = argString(args, "path");
    if (!rawPath || !rawPath.trim()) return errorResult("write 需要 path 参数（要写入的文件路径）。");
    const content = args?.content;
    if (typeof content !== "string") {
      return errorResult("write 需要 content 参数，且必须是字符串（要写入的完整内容）。");
    }

    const abs = resolveToolPath(defaultCwd, ctx, rawPath);
    const shown = displayPath(abs, ctx?.cwd || defaultCwd);
    if (isAborted(signal)) return abortedResult();

    await fsp.mkdir(path.dirname(abs), { recursive: true });
    if (isAborted(signal)) return abortedResult();
    await fsp.writeFile(abs, content, "utf8");

    const bytes = Buffer.byteLength(content, "utf8");
    return textResult(`已写入 ${shown}（${bytes} 字节）`, { details: { path: abs, bytes } });
  }
}
