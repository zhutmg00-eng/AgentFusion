/**
 * Builtin `grep` and `find` tools (P6) — pure JavaScript, no ripgrep / fd
 * binary required, so the behaviour is identical on Windows and POSIX.
 *
 * Both walk the tree with {@link walkTree} (skipping `.git` and
 * `node_modules`), filter by a glob or regex and never throw: every failure
 * comes back as `{ isError: true, content }`.
 *
 * Contract: docs/KERNEL_P6_CONTRACT.md §M.
 *
 * @typedef {import("../../contracts.js").KernelToolDef} KernelToolDef
 * @typedef {import("../../contracts.js").KernelToolContext} KernelToolContext
 */
import fsp from "node:fs/promises";
import path from "node:path";

import {
  IGNORED_DIRECTORIES,
  LIMITS,
  MAX_WALK_ENTRIES,
  abortedResult,
  argInt,
  argString,
  displayPath,
  errorResult,
  escapeRegExp,
  globToRegExp,
  isAborted,
  looksBinary,
  resolveToolPath,
  textResult,
  toPosix,
  walkTree,
} from "./shared.js";

/** Longest single line echoed back by grep. */
const MAX_LINE_CHARS = LIMITS.grepLineChars;

/** Cut an over-long line so one minified file cannot blow the context. */
function clampLine(text) {
  if (text.length <= MAX_LINE_CHARS) return text;
  return `${text.slice(0, MAX_LINE_CHARS)}…`;
}

/* ------------------------------------------------------------------- grep */

/**
 * @param {string} cwd
 * @param {{ maxWalkEntries?: number, maxFileBytes?: number, ignore?: readonly string[] }} [options]
 * @returns {KernelToolDef}
 */
export function createGrepTool(cwd, options = {}) {
  const defaultCwd = cwd || process.cwd();
  const ignore = options.ignore ?? IGNORED_DIRECTORIES;
  const maxWalkEntries = options.maxWalkEntries ?? MAX_WALK_ENTRIES;
  const maxFileBytes = options.maxFileBytes ?? LIMITS.grepMaxFileBytes;

  return {
    name: "grep",
    label: "grep",
    description:
      "Search file contents for a pattern and return matching lines as `path:line: text` (context lines as " +
      "`path-line: text`, groups separated by `--`). Pure JS implementation: `.git` and `node_modules` are " +
      `skipped, binary files are ignored. Defaults: limit ${LIMITS.grepMatches} matches, 0 context lines.`,
    parameters: {
      type: "object",
      properties: {
        pattern: { type: "string", description: "Search pattern (regular expression, or a literal string with literal:true)" },
        path: { type: "string", description: "File or directory to search (default: the working directory)" },
        glob: { type: "string", description: "Only search files whose relative path matches this glob, e.g. '*.ts' or '**/*.json'" },
        ignoreCase: { type: "boolean", description: "Case-insensitive search (default false)" },
        literal: { type: "boolean", description: "Treat pattern as a literal string instead of a regex (default false)" },
        context: { type: "number", description: "Number of lines to show before and after each match (default 0)" },
        limit: { type: "number", description: `Maximum number of matches to return (default ${LIMITS.grepMatches})` },
      },
      required: ["pattern"],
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
        return errorResult(`grep 失败：${err?.message || err}`);
      }
    },
  };

  /**
   * @param {Record<string, any>} args
   * @param {KernelToolContext|undefined} ctx
   * @param {AbortSignal|undefined} signal
   */
  async function run(args, ctx, signal) {
    const pattern = argString(args, "pattern");
    if (pattern === null || pattern === "") return errorResult("grep 需要 pattern 参数（搜索模式）。");

    const literal = args?.literal === true;
    const ignoreCase = args?.ignoreCase === true;
    const context = argInt(args, "context", 0, { min: 0, max: 50 });
    const limit = argInt(args, "limit", LIMITS.grepMatches, { min: 1, max: 100000 });

    const globRaw = argString(args, "glob");
    const globRe = globRaw && globRaw.trim() ? globToRegExp(globRaw) : null;

    /** @type {RegExp} */
    let matcher;
    try {
      matcher = new RegExp(literal ? escapeRegExp(pattern) : pattern, ignoreCase ? "i" : "");
    } catch (err) {
      return errorResult(`正则表达式无效：${pattern}（${err?.message || err}）。可将 literal 设为 true 按字面匹配。`);
    }

    const cwdBase = ctx?.cwd || defaultCwd;
    const searchPath = resolveToolPath(defaultCwd, ctx, argString(args, "path") || ".");
    let stat;
    try {
      stat = await fsp.stat(searchPath);
    } catch (err) {
      if (err?.code === "ENOENT" || err?.code === "ENOTDIR") return errorResult(`路径不存在：${displayPath(searchPath, cwdBase)}`);
      return errorResult(`无法访问 ${displayPath(searchPath, cwdBase)}：${err?.message || err}`);
    }

    /** @type {Array<{ abs: string, rel: string }>} */
    let files;
    let walkTruncated = false;
    const root = stat.isDirectory() ? searchPath : undefined;
    if (root) {
      const walk = await walkTree(root, { signal, ignore, maxEntries: maxWalkEntries });
      if (walk.aborted || isAborted(signal)) return abortedResult();
      walkTruncated = walk.truncated;
      files = walk.entries
        .filter((entry) => !entry.isDir)
        .map((entry) => ({ abs: entry.abs, rel: toPosix(entry.rel) }));
    } else {
      // A single file: its parent is the search root, so the glob sees the basename.
      files = [{ abs: searchPath, rel: path.basename(searchPath) }];
    }
    if (globRe) files = files.filter((file) => globRe.test(file.rel));

    /** @type {string[]} */
    const output = [];
    let matchCount = 0;
    let limitReached = false;
    let filesSearched = 0;
    /** @type {{ rel: string, line: number }|null} */
    let lastEmitted = null;
    let skippedBinary = 0;

    for (const file of files) {
      if (isAborted(signal)) return abortedResult();
      if (limitReached) break;

      let buffer;
      try {
        const fileStat = await fsp.stat(file.abs);
        if (!fileStat.isFile() || fileStat.size > maxFileBytes) continue;
        buffer = await fsp.readFile(file.abs);
      } catch {
        continue; // unreadable / vanished: skip
      }
      if (looksBinary(buffer)) {
        skippedBinary += 1;
        continue;
      }
      filesSearched += 1;

      const lines = buffer.toString("utf8").split(/\r\n|\n|\r/);
      /** @type {number[]} 0-based indexes of matching lines */
      const matchIdx = [];
      for (let i = 0; i < lines.length; i += 1) {
        if (matcher.test(lines[i])) matchIdx.push(i);
      }
      if (matchIdx.length === 0) continue;

      const shown = displayPath(file.abs, cwdBase);
      // Build the line window (match + context) for at most the remaining budget.
      /** @type {Map<number, boolean>} line index -> true when it is a match */
      const include = new Map();
      for (const index of matchIdx) {
        if (matchCount >= limit) {
          limitReached = true;
          break;
        }
        matchCount += 1;
        if (context > 0) {
          const from = Math.max(0, index - context);
          const to = Math.min(lines.length - 1, index + context);
          for (let j = from; j <= to; j += 1) {
            const isMatch = j === index;
            if (isMatch || !include.has(j)) include.set(j, isMatch);
          }
        } else {
          include.set(index, true);
        }
      }

      const ordered = [...include.keys()].sort((a, b) => a - b);
      for (const index of ordered) {
        const isMatch = include.get(index) === true;
        const lineNo = index + 1;
        // A `--` separator whenever we jump to another file or skip lines.
        if (context > 0 && output.length > 0) {
          const contiguous = lastEmitted && lastEmitted.rel === shown && lineNo === lastEmitted.line + 1;
          if (!contiguous) output.push("--");
        }
        output.push(`${shown}${isMatch ? ":" : "-"}${lineNo}: ${clampLine(lines[index])}`);
        lastEmitted = { rel: shown, line: lineNo };
      }
      if (isAborted(signal)) return abortedResult();
    }

    const details = {
      pattern,
      matches: matchCount,
      filesSearched,
      truncated: limitReached || walkTruncated,
      skippedBinary,
    };

    if (matchCount === 0) {
      return textResult(`未找到匹配：${pattern}`, { details });
    }

    let text = output.join("\n");
    if (limitReached) text += `\n\n[已返回前 ${limit} 条匹配，结果被截断：可提高 limit 或缩小 path/glob]`;
    if (walkTruncated) text += `\n\n[目录过大：仅扫描了前 ${maxWalkEntries} 个文件]`;
    return textResult(text, { details });
  }
}

/* ------------------------------------------------------------------- find */

/**
 * @param {string} cwd
 * @param {{ maxWalkEntries?: number, ignore?: readonly string[] }} [options]
 * @returns {KernelToolDef}
 */
export function createFindTool(cwd, options = {}) {
  const defaultCwd = cwd || process.cwd();
  const ignore = options.ignore ?? IGNORED_DIRECTORIES;
  const maxWalkEntries = options.maxWalkEntries ?? MAX_WALK_ENTRIES;

  return {
    name: "find",
    label: "find",
    description:
      "Find files by glob pattern and return their paths relative to the working directory (directories end " +
      "with '/'). Pure JS implementation: `.git` and `node_modules` are skipped. `*.ts` matches the basename at " +
      "any depth; `**/*.json` and `src/**/*.spec.ts` match deeper trees. " +
      `Default limit ${LIMITS.findResults} results.`,
    parameters: {
      type: "object",
      properties: {
        pattern: { type: "string", description: "Glob pattern, e.g. '*.ts', '**/*.json' or 'src/**/*.spec.ts'" },
        path: { type: "string", description: "Directory to search in (default: the working directory)" },
        limit: { type: "number", description: `Maximum number of results (default ${LIMITS.findResults})` },
      },
      required: ["pattern"],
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
        return errorResult(`find 失败：${err?.message || err}`);
      }
    },
  };

  /**
   * @param {Record<string, any>} args
   * @param {KernelToolContext|undefined} ctx
   * @param {AbortSignal|undefined} signal
   */
  async function run(args, ctx, signal) {
    const pattern = argString(args, "pattern");
    if (pattern === null || !pattern.trim()) return errorResult("find 需要 pattern 参数（glob 模式，例如 '*.ts'）。");
    const limit = argInt(args, "limit", LIMITS.findResults, { min: 1, max: 100000 });
    const matcher = globToRegExp(pattern);
    if (!matcher) return errorResult("find 的 pattern 不能为空。");

    const cwdBase = ctx?.cwd || defaultCwd;
    const searchPath = resolveToolPath(defaultCwd, ctx, argString(args, "path") || ".");
    let stat;
    try {
      stat = await fsp.stat(searchPath);
    } catch (err) {
      if (err?.code === "ENOENT" || err?.code === "ENOTDIR") return errorResult(`路径不存在：${displayPath(searchPath, cwdBase)}`);
      return errorResult(`无法访问 ${displayPath(searchPath, cwdBase)}：${err?.message || err}`);
    }

    /** @type {string[]} */
    let results = [];
    let walkTruncated = false;

    if (stat.isDirectory()) {
      const walk = await walkTree(searchPath, { signal, ignore, maxEntries: maxWalkEntries, includeDirs: true });
      if (walk.aborted || isAborted(signal)) return abortedResult();
      walkTruncated = walk.truncated;
      for (const entry of walk.entries) {
        const relPosix = toPosix(entry.rel);
        if (!matcher.test(relPosix)) continue;
        const shown = displayPath(entry.abs, cwdBase);
        results.push(entry.isDir ? `${shown}/` : shown);
      }
    } else {
      // A single file: match its basename / relative path like a one-entry tree.
      const relPosix = toPosix(displayPath(searchPath, cwdBase));
      if (matcher.test(relPosix)) results.push(relPosix);
    }

    results = results.sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
    const truncated = results.length > limit;
    if (truncated) results = results.slice(0, limit);

    const details = { pattern, count: results.length, truncated: truncated || walkTruncated };
    if (results.length === 0) return textResult(`未找到匹配的文件：${pattern}`, { details });

    let text = results.join("\n");
    if (truncated) text += `\n\n[已达上限 ${limit} 条结果，输出被截断：可提高 limit 或缩小 path]`;
    if (walkTruncated) text += `\n\n[目录过大：仅扫描了前 ${maxWalkEntries} 个条目]`;
    return textResult(text, { details });
  }
}
