/**
 * Builtin `read` tool (P6) — read a text file with line numbers, optional
 * `offset` (1-indexed line) and `limit` (line count), bounded by a line and a
 * byte budget so a huge file never floods the context.
 *
 * Contract: docs/KERNEL_P6_CONTRACT.md §M.
 *
 * @typedef {import("../../contracts.js").KernelToolDef} KernelToolDef
 * @typedef {import("../../contracts.js").KernelToolContext} KernelToolContext
 */
import fs from "node:fs";
import fsp from "node:fs/promises";
import readline from "node:readline";

import {
  LIMITS,
  abortedResult,
  argNumber,
  argString,
  displayPath,
  errorResult,
  isAborted,
  looksBinary,
  resolveToolPath,
  splitFileLines,
  textResult,
} from "./shared.js";

/** Raised when the target turns out to be a binary file. */
class BinaryFileError extends Error {}

/**
 * Lazily yield the lines of a file. Small files are read in one go (and
 * checked for binary content); larger files are streamed line by line so a
 * 10 GB log file cannot exhaust memory.
 *
 * @param {string} abs
 * @param {{ signal?: AbortSignal, smallFileBytes?: number }} options
 * @returns {AsyncGenerator<string>}
 */
async function* iterateLines(abs, { signal, smallFileBytes = LIMITS.smallFileBytes } = {}) {
  const stat = await fsp.stat(abs);
  if (stat.size <= smallFileBytes) {
    const buffer = await fsp.readFile(abs);
    if (looksBinary(buffer)) throw new BinaryFileError();
    for (const line of splitFileLines(buffer.toString("utf8"))) {
      if (isAborted(signal)) return;
      yield line;
    }
    return;
  }

  const stream = fs.createReadStream(abs, { encoding: "utf8" });
  const rl = readline.createInterface({ input: stream, crlfDelay: Infinity });
  try {
    let first = true;
    for await (const line of rl) {
      if (first) {
        first = false;
        if (line.includes("\u0000")) throw new BinaryFileError();
      }
      if (isAborted(signal)) return;
      yield line;
    }
  } finally {
    rl.close();
    stream.destroy();
  }
}

/** `    12| the line` — a stable, fixed-width prefix so columns line up. */
function formatNumberedLine(lineNo, text) {
  return `${String(lineNo).padStart(5, " ")}| ${text}`;
}

/**
 * @param {string} cwd
 * @param {{ maxLines?: number, maxBytes?: number, smallFileBytes?: number }} [options]
 * @returns {KernelToolDef}
 */
export function createReadTool(cwd, options = {}) {
  const defaultCwd = cwd || process.cwd();
  const maxLines = Math.max(1, Math.trunc(options.maxLines ?? LIMITS.readLines));
  const maxBytes = Math.max(1024, Math.trunc(options.maxBytes ?? LIMITS.readBytes));
  // Files above this size are streamed instead of read into one buffer.
  const smallFileBytes = Math.max(0, Math.trunc(options.smallFileBytes ?? LIMITS.smallFileBytes));

  return {
    name: "read",
    label: "read",
    description:
      `Read a text file from disk. Every returned line is prefixed with its 1-indexed line number ` +
      `(\`   12| text\`). Output is bounded to ${maxLines} lines / ${Math.round(maxBytes / 1024)}KB; ` +
      `use offset/limit for large files and continue with offset when the output was truncated.`,
    parameters: {
      type: "object",
      properties: {
        path: { type: "string", description: "Path to the file to read (relative to the working directory or absolute)" },
        offset: { type: "number", description: "Line number to start reading from (1-indexed, default 1)" },
        limit: { type: "number", description: `Maximum number of lines to read (default ${maxLines})` },
      },
      required: ["path"],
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
        if (err instanceof BinaryFileError) return errorResult("这是一个二进制文件，无法按文本读取。");
        return errorResult(`read 失败：${err?.message || err}`);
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
    if (!rawPath || !rawPath.trim()) return errorResult("read 需要 path 参数（要读取的文件路径）。");

    const abs = resolveToolPath(defaultCwd, ctx, rawPath);
    const shown = displayPath(abs, ctx?.cwd || defaultCwd);

    let stat;
    try {
      stat = await fsp.stat(abs);
    } catch (err) {
      if (err?.code === "ENOENT" || err?.code === "ENOTDIR") return errorResult(`文件不存在：${shown}`);
      return errorResult(`无法访问 ${shown}：${err?.message || err}`);
    }
    if (stat.isDirectory()) return errorResult(`不是文件（这是一个目录）：${shown}`);
    if (!stat.isFile()) return errorResult(`不是普通文件：${shown}`);
    if (isAborted(signal)) return abortedResult();
    if (stat.size === 0) return textResult("（空文件）", { details: { path: abs, lines: 0, totalLines: 0 } });

    const offsetArg = argNumber(args, "offset");
    const limitArg = argNumber(args, "limit");
    const startLine = offsetArg !== null && offsetArg >= 1 ? Math.trunc(offsetArg) : 1;
    const lineCap = limitArg !== null && limitArg >= 1 ? Math.trunc(limitArg) : maxLines;

    const iterator = iterateLines(abs, { signal, smallFileBytes })[Symbol.asyncIterator]();
    /** @type {string[]} */
    const collected = [];
    let bytes = 0;
    let lineNo = 0;
    /** True when at least one more line exists past what we collected. */
    let hasMore = false;
    let truncatedByBytes = false;

    try {
      let next = await iterator.next();
      while (!next.done) {
        lineNo += 1;
        if (lineNo >= startLine) {
          // Breaking out of the loop means we are holding a line we will not
          // include — so something is left over, by definition.
          if (collected.length >= lineCap) {
            hasMore = true;
            break;
          }
          const formatted = formatNumberedLine(lineNo, next.value);
          const size = Buffer.byteLength(formatted, "utf8") + 1;
          if (collected.length > 0 && bytes + size > maxBytes) {
            hasMore = true;
            truncatedByBytes = true;
            break;
          }
          collected.push(formatted);
          bytes += size;
        }
        if (isAborted(signal)) return abortedResult();
        next = await iterator.next();
      }
    } finally {
      // Closing the async generator releases the underlying stream.
      try {
        await iterator.return?.(undefined);
      } catch {
        /* the stream is already gone */
      }
    }

    if (isAborted(signal)) return abortedResult();

    if (collected.length === 0) {
      if (lineNo === 0) return textResult("（空文件）", { details: { path: abs, lines: 0, totalLines: 0 } });
      return errorResult(`offset ${startLine} 超出文件末尾：文件共 ${lineNo} 行。`, {
        details: { path: abs, totalLines: lineNo },
      });
    }

    const endLine = startLine + collected.length - 1;
    let text = collected.join("\n");
    if (hasMore) {
      const reason = truncatedByBytes ? `已达到 ${Math.round(maxBytes / 1024)}KB 输出上限` : `已达到 ${lineCap} 行上限`;
      text += `\n\n[显示第 ${startLine}-${endLine} 行：${reason}，内容被截断。继续阅读请使用 offset=${endLine + 1}]`;
    }
    return textResult(text, {
      details: {
        path: abs,
        startLine,
        endLine,
        lines: collected.length,
        totalLines: hasMore ? undefined : endLine,
        truncated: hasMore,
      },
    });
  }
}
