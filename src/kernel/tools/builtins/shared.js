/**
 * Shared plumbing for the AgentFusion builtin tool set (P6).
 *
 * Contract: docs/KERNEL_P6_CONTRACT.md §M. Native ESM + JSDoc, Node builtins
 * only: no ripgrep, no fd, no third-party dependency. Everything here is
 * synchronous-or-promise plumbing shared by the eight tool definitions.
 *
 * @typedef {import("../../contracts.js").KernelToolContext} KernelToolContext
 * @typedef {import("../../contracts.js").KernelToolReturn} KernelToolReturn
 * @typedef {import("../../contracts.js").TextBlock} TextBlock
 */
import fsp from "node:fs/promises";
import os from "node:os";
import path from "node:path";

/** Directory names the recursive search tools never descend into. */
export const IGNORED_DIRECTORIES = Object.freeze([".git", "node_modules"]);

/** Hard cap on entries one grep/find walk may collect. */
export const MAX_WALK_ENTRIES = 20000;

/** Default caps of the builtin tools, in one place so the docs stay honest. */
export const LIMITS = Object.freeze({
  /** read: max lines returned without an explicit `limit`. */
  readLines: 2000,
  /** read: max bytes returned without an explicit `limit`. */
  readBytes: 100 * 1024,
  /** read: files up to this size are read in one go, larger ones are streamed. */
  smallFileBytes: 4 * 1024 * 1024,
  /** bash/powershell: maximal characters kept from the combined output. */
  shellOutputChars: 50000,
  /** grep: default number of matches. */
  grepMatches: 100,
  /** grep: longest single line kept in the output. */
  grepLineChars: 2000,
  /** grep/find: files larger than this are skipped by grep. */
  grepMaxFileBytes: 8 * 1024 * 1024,
  /** find: default number of results. */
  findResults: 1000,
  /** ls: default number of entries. */
  lsEntries: 500,
});

/* ------------------------------------------------------------ return shapes */

/** @returns {TextBlock} */
export function textBlock(text) {
  return { type: "text", text: String(text) };
}

/**
 * A successful {@link KernelToolReturn}.
 * @param {string} text
 * @param {{ details?: any }} [extra]
 */
export function textResult(text, extra = {}) {
  const out = { content: [textBlock(text)] };
  if (extra.details !== undefined) out.details = extra.details;
  return out;
}

/**
 * A failing {@link KernelToolReturn}. Tool errors never throw — they come back
 * as `{ isError: true, content }`.
 * @param {string} text
 * @param {{ details?: any }} [extra]
 */
export function errorResult(text, extra = {}) {
  const out = { content: [textBlock(text)], isError: true };
  if (extra.details !== undefined) out.details = extra.details;
  return out;
}

/** The canonical "cancelled by the caller" return. */
export function abortedResult() {
  return errorResult("已中止");
}

/** @param {AbortSignal|undefined} signal */
export function isAborted(signal) {
  return Boolean(signal?.aborted);
}

/* ------------------------------------------------------------------- paths */

/** Convert a platform path to posix separators (for display and globs). */
export function toPosix(value) {
  const text = String(value ?? "");
  return path.sep === "\\" ? text.split("\\").join("/") : text;
}

/**
 * Resolve a tool path argument against the working directory.
 * `~` is expanded to the home directory; absolute paths are kept as is.
 *
 * @param {string} defaultCwd
 * @param {KernelToolContext|undefined} ctx
 * @param {string|undefined|null} input
 * @returns {string} absolute path
 */
export function resolveToolPath(defaultCwd, ctx, input) {
  const ctxCwd = typeof ctx?.cwd === "string" && ctx.cwd.trim() ? ctx.cwd : "";
  const base = path.resolve(ctxCwd || defaultCwd || process.cwd());
  const raw = typeof input === "string" ? input : "";
  const expanded =
    raw === "~"
      ? os.homedir()
      : raw.startsWith("~/") || raw.startsWith("~\\")
        ? path.join(os.homedir(), raw.slice(2))
        : raw;
  return path.resolve(base, expanded);
}

/**
 * Path to show in tool output: relative to the working directory when the
 * target lives inside it, absolute otherwise.
 *
 * @param {string} abs
 * @param {string} cwd
 */
export function displayPath(abs, cwd) {
  const base = path.resolve(cwd || process.cwd());
  const rel = path.relative(base, abs);
  if (!rel) return ".";
  if (rel === ".." || rel.startsWith(`..${path.sep}`) || path.isAbsolute(rel)) return abs;
  return toPosix(rel);
}

/* ---------------------------------------------------------------- arguments */

/**
 * @param {Record<string, any>|undefined|null} args
 * @param {string} key
 * @returns {string|null} the string value, or null when absent / not a string.
 */
export function argString(args, key) {
  const value = args?.[key];
  return typeof value === "string" ? value : null;
}

/**
 * @param {Record<string, any>|undefined|null} args
 * @param {string} key
 * @returns {number|null} the finite number, or null when absent / not a number.
 */
export function argNumber(args, key) {
  const value = args?.[key];
  if (typeof value === "number" && Number.isFinite(value)) return value;
  if (typeof value === "string" && value.trim() !== "" && Number.isFinite(Number(value))) return Number(value);
  return null;
}

/**
 * Clamp an optional positive integer argument to `[min, max]`, falling back to
 * `fallback` when it is missing or not a number.
 *
 * @param {Record<string, any>|undefined|null} args
 * @param {string} key
 * @param {number} fallback
 * @param {{ min?: number, max?: number }} [bounds]
 */
export function argInt(args, key, fallback, { min = 1, max = 1_000_000 } = {}) {
  const value = argNumber(args, key);
  if (value === null) return fallback;
  return Math.min(max, Math.max(min, Math.trunc(value)));
}

/* ------------------------------------------------------------------- text */

/** Escape a literal string for `new RegExp`. */
export function escapeRegExp(value) {
  return String(value).replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/**
 * Truncate to at most `maxChars` characters, appending nothing (the caller
 * usually adds its own notice). Returns the pair so callers can tell whether
 * truncation happened.
 *
 * @param {string} text
 * @param {number} maxChars
 * @returns {{ text: string, truncated: boolean }}
 */
export function truncateText(text, maxChars) {
  const value = String(text ?? "");
  if (value.length <= maxChars) return { text: value, truncated: false };
  return { text: value.slice(0, maxChars), truncated: true };
}

/** True when a byte buffer looks like a binary file (NUL byte in the head). */
export function looksBinary(buffer) {
  if (!buffer || typeof buffer.length !== "number") return false;
  const head = buffer.subarray(0, Math.min(buffer.length, 4096));
  for (let i = 0; i < head.length; i += 1) {
    if (head[i] === 0) return true;
  }
  return false;
}

/**
 * Split file text into lines without inventing a trailing empty line for a
 * file that ends with a newline.
 *
 * @param {string} text
 * @returns {string[]}
 */
export function splitFileLines(text) {
  const value = String(text ?? "");
  if (value === "") return [];
  const lines = value.split(/\r\n|\n|\r/);
  if (lines.length > 0 && lines[lines.length - 1] === "") lines.pop();
  return lines;
}

/* ------------------------------------------------------------------- globs */

/** Escape one character for use inside a RegExp (outside a character class). */
function escapeRegExpChar(char) {
  return /[.*+?^${}()|[\]\\]/.test(char) ? `\\${char}` : char;
}

/**
 * Convert a glob pattern body (already posix-normalized) to a RegExp source.
 * Supports `*`, `**`, `?` and `[abc]` / `[!abc]` character classes.
 *
 * @param {string} pattern
 * @returns {string}
 */
function globBody(pattern) {
  let out = "";
  let i = 0;
  while (i < pattern.length) {
    const char = pattern[i];
    if (char === "*") {
      let j = i;
      while (pattern[j] === "*") j += 1;
      const isGlobstar = j - i >= 2;
      if (!isGlobstar) {
        out += "[^/]*";
        i = j;
      } else if (pattern[j] === "/") {
        // `**/` matches zero or more whole path segments.
        out += "(?:[^/]+/)*";
        i = j + 1;
      } else {
        out += ".*";
        i = j;
      }
      continue;
    }
    if (char === "?") {
      out += "[^/]";
      i += 1;
      continue;
    }
    if (char === "[") {
      const close = pattern.indexOf("]", i + 1);
      if (close > i + 1) {
        let inner = pattern.slice(i + 1, close);
        if (inner.startsWith("!")) inner = `^${inner.slice(1)}`;
        out += `[${inner}]`;
        i = close + 1;
        continue;
      }
      out += "\\[";
      i += 1;
      continue;
    }
    out += escapeRegExpChar(char);
    i += 1;
  }
  return out;
}

/** Cap on brace expansion so `{a,b}{c,d}…` can never explode. */
const MAX_BRACE_VARIANTS = 64;

/**
 * Expand `{a,b,c}` alternatives (the shell-glob form models keep emitting, e.g.
 * `**\/*.{md,pdf,docx}`) into concrete patterns. Nested braces are expanded
 * recursively; an expansion that would exceed {@link MAX_BRACE_VARIANTS} is left
 * as-is (a literal `{` in the pattern).
 *
 * @param {string} pattern
 * @returns {string[]}
 */
function expandBraces(pattern) {
  const open = pattern.indexOf("{");
  if (open < 0) return [pattern];
  const close = pattern.indexOf("}", open + 1);
  if (close < 0) return [pattern];
  const inner = pattern.slice(open + 1, close);
  if (!inner || /[{}]/.test(inner)) return [pattern];
  const parts = inner.split(",");
  if (parts.length < 2) return [pattern];
  const head = pattern.slice(0, open);
  const tail = pattern.slice(close + 1);
  /** @type {string[]} */
  const out = [];
  for (const part of parts) {
    for (const variant of expandBraces(`${head}${part}${tail}`)) {
      if (out.length >= MAX_BRACE_VARIANTS) return [pattern];
      out.push(variant);
    }
  }
  return out;
}

/** One (brace-free) glob pattern → an anchored RegExp source. */
function globSource(pattern) {
  const anchoredAtRoot = pattern.startsWith("/");
  const normalized = pattern.replace(/^\/+/, "");
  const body = globBody(normalized);
  if (anchoredAtRoot) return `^/${body}$`;
  if (normalized.includes("/")) return `^${body}$`;
  return `^(?:.*/)?${body}$`;
}

/**
 * Compile a glob pattern into a RegExp tested against a posix-style path that
 * is relative to the search root.
 *
 * - `*.ts` (no slash) matches the basename at any depth.
 * - `src/**\/*.ts`, `**\/*.json`, `a/**\/b` are anchored at the search root.
 * - `{a,b}` alternatives are expanded (`**\/*.{md,pdf,docx}` matches all three).
 *
 * @param {string} pattern
 * @returns {RegExp|null} `null` for an empty pattern.
 */
export function globToRegExp(pattern) {
  const raw = String(pattern ?? "")
    .trim()
    .replace(/\\/g, "/")
    .replace(/^\.\//, "");
  if (!raw) return null;
  const variants = expandBraces(raw);
  if (variants.length === 1) return new RegExp(globSource(variants[0]));
  return new RegExp(variants.map((variant) => `(?:${globSource(variant)})`).join("|"));
}

/* ------------------------------------------------------------------- walks */

/**
 * Depth-first recursive walk of a directory tree using only `node:fs`.
 *
 * Ignores {@link IGNORED_DIRECTORIES}; never descends into a symlinked
 * directory (cycle safety) but exposes symlinked files; stops at `maxEntries`
 * and reports `truncated`.
 *
 * @param {string} root Absolute directory path.
 * @param {{ signal?: AbortSignal, ignore?: readonly string[], maxEntries?: number, includeDirs?: boolean }} [options]
 * @returns {Promise<{ entries: Array<{ abs: string, rel: string, isDir: boolean }>, truncated: boolean, aborted: boolean }>}
 */
export async function walkTree(root, { signal, ignore = IGNORED_DIRECTORIES, maxEntries = MAX_WALK_ENTRIES, includeDirs = false } = {}) {
  const ignoreSet = new Set(ignore);
  /** @type {Array<{ abs: string, rel: string, isDir: boolean }>} */
  const entries = [];
  const stack = [root];
  let truncated = false;

  const push = (entry) => {
    if (entries.length >= maxEntries) {
      truncated = true;
      return false;
    }
    entries.push(entry);
    return true;
  };

  while (stack.length > 0) {
    if (isAborted(signal)) return { entries, truncated, aborted: true };
    const dir = stack.pop();
    /** @type {import("node:fs").Dirent[]} */
    let dirents;
    try {
      dirents = await fsp.readdir(dir, { withFileTypes: true });
    } catch {
      continue; // unreadable directory: skip, never fail the whole search
    }
    for (const dirent of dirents) {
      const abs = path.join(dir, dirent.name);
      const rel = path.relative(root, abs);
      if (dirent.isDirectory()) {
        if (ignoreSet.has(dirent.name)) continue;
        if (includeDirs && !push({ abs, rel, isDir: true })) break;
        stack.push(abs);
        continue;
      }
      if (dirent.isFile()) {
        if (!push({ abs, rel, isDir: false })) break;
        continue;
      }
      if (dirent.isSymbolicLink()) {
        let stat = null;
        try {
          stat = await fsp.stat(abs);
        } catch {
          continue; // broken link
        }
        if (stat.isFile() && !push({ abs, rel, isDir: false })) break;
      }
    }
    if (truncated) break;
  }
  return { entries, truncated, aborted: false };
}
