/**
 * Builtin `edit` tool (P6) — exact-text replacements in one file.
 *
 * Semantics (docs/KERNEL.md):
 *  - every `edits[].oldText` is matched against the ORIGINAL file content
 *    (not incrementally), so independent edits in one call cannot interfere;
 *  - each `oldText` must occur exactly once (0 -> "未找到匹配", >1 -> "不唯一");
 *  - edit ranges must not overlap;
 *  - if any edit fails, NOTHING is written.
 *
 * Line endings are normalized to LF for matching and restored (with the file's
 * own ending) on write, so a CRLF file stays CRLF.
 *
 * @typedef {import("../../contracts.js").KernelToolDef} KernelToolDef
 * @typedef {import("../../contracts.js").KernelToolContext} KernelToolContext
 */
import fsp from "node:fs/promises";

import { abortedResult, argString, displayPath, errorResult, isAborted, resolveToolPath, textResult } from "./shared.js";

/** Split a leading BOM off the text so it never breaks matching. */
function splitBom(text) {
  return text.startsWith("\uFEFF") ? { bom: "\uFEFF", text: text.slice(1) } : { bom: "", text };
}

/** The dominant line ending of a text ("\r\n" or "\n"). */
function detectLineEnding(text) {
  const crlf = text.indexOf("\r\n");
  const lf = text.indexOf("\n");
  if (lf === -1 || crlf === -1) return "\n";
  return crlf < lf ? "\r\n" : "\n";
}

function normalizeToLF(text) {
  return text.replace(/\r\n/g, "\n").replace(/\r/g, "\n");
}

function restoreLineEndings(text, ending) {
  return ending === "\r\n" ? text.replace(/\n/g, "\r\n") : text;
}

/**
 * All (possibly overlapping) occurrence offsets of `needle` in `haystack`.
 * @param {string} haystack
 * @param {string} needle
 * @returns {number[]}
 */
function findOccurrences(haystack, needle) {
  /** @type {number[]} */
  const positions = [];
  let from = 0;
  for (;;) {
    const index = haystack.indexOf(needle, from);
    if (index === -1) return positions;
    positions.push(index);
    from = index + 1;
  }
}

/**
 * Accept the pi-compatible argument shapes: `{ edits: [...] }`, `edits` as a
 * JSON string, a single edit object as `edits`, or the legacy flat
 * `{ path, oldText, newText }`.
 *
 * @param {Record<string, any>} args
 * @returns {{ edits: Array<{ oldText: string, newText: string }> } | { error: string }}
 */
function normalizeEdits(args) {
  /** @type {any} */
  let raw = args?.edits;

  if (typeof raw === "string") {
    try {
      raw = JSON.parse(raw);
    } catch {
      return { error: "edit 的 edits 参数不是合法 JSON 数组。" };
    }
  }
  if (raw && typeof raw === "object" && !Array.isArray(raw)) raw = [raw];

  /** @type {Array<{ oldText: string, newText: string }>} */
  const edits = [];
  if (Array.isArray(raw)) {
    for (const item of raw) {
      if (!item || typeof item !== "object" || Array.isArray(item)) {
        return { error: "edit 的 edits 每一项都必须是 { oldText, newText } 对象。" };
      }
      if (typeof item.oldText !== "string" || typeof item.newText !== "string") {
        return { error: "edit 的 edits 每一项都需要字符串类型的 oldText 与 newText。" };
      }
      edits.push({ oldText: item.oldText, newText: item.newText });
    }
  }

  const legacyOld = argString(args, "oldText");
  const legacyNew = argString(args, "newText");
  if (legacyOld !== null && legacyNew !== null) edits.push({ oldText: legacyOld, newText: legacyNew });

  if (edits.length === 0) {
    return { error: "edit 需要至少一条替换：edits=[{ oldText, newText }]（或 { oldText, newText }）。" };
  }
  return { edits };
}

/**
 * Apply all edits to the LF-normalized original content.
 * @param {string} base
 * @param {Array<{ oldText: string, newText: string }>} edits
 * @param {string} shown
 * @returns {string} the new content
 * @throws {Error} when any edit cannot be applied (nothing is written then)
 */
function applyEdits(base, edits, shown) {
  const label = (index) => (edits.length === 1 ? "oldText" : `edits[${index}].oldText`);

  /** @type {Array<{ index: number, start: number, end: number, newText: string }>} */
  const spans = [];
  edits.forEach((edit, index) => {
    if (edit.oldText === "") throw new Error(`${label(index)} 不能为空（${shown}）。`);
    const positions = findOccurrences(base, edit.oldText);
    if (positions.length === 0) {
      throw new Error(`未找到匹配：${label(index)} 在 ${shown} 中不存在（必须逐字符精确匹配，包括空白与换行）。`);
    }
    if (positions.length > 1) {
      throw new Error(
        `匹配不唯一：${label(index)} 在 ${shown} 中出现 ${positions.length} 次；请补充上下文使其唯一。`,
      );
    }
    if (edit.oldText === edit.newText) {
      throw new Error(`${label(index)} 与 newText 相同，没有可应用的改动（${shown}）。`);
    }
    spans.push({ index, start: positions[0], end: positions[0] + edit.oldText.length, newText: edit.newText });
  });

  spans.sort((a, b) => a.start - b.start);
  for (let i = 1; i < spans.length; i += 1) {
    if (spans[i].start < spans[i - 1].end) {
      throw new Error(
        `edits[${spans[i - 1].index}] 与 edits[${spans[i].index}] 的匹配范围重叠；请合并为一条 edit。`,
      );
    }
  }

  let out = "";
  let cursor = 0;
  for (const span of spans) {
    out += base.slice(cursor, span.start) + span.newText;
    cursor = span.end;
  }
  out += base.slice(cursor);
  return out;
}

/**
 * @param {string} cwd
 * @returns {KernelToolDef}
 */
export function createEditTool(cwd) {
  const defaultCwd = cwd || process.cwd();

  return {
    name: "edit",
    label: "edit",
    description: "Read first. Apply non-overlapping exact replacements against the original file. If any match fails, nothing is written.",
    parameters: {
      type: "object",
      additionalProperties: false,
      properties: {
        path: { type: "string", pattern: "\\S", description: "Absolute or working-directory-relative file path" },
        edits: {
          type: "array",
          minItems: 1,
          items: {
            type: "object",
            additionalProperties: false,
            properties: {
              oldText: { type: "string", minLength: 1, description: "Exact text to replace; must occur exactly once in the original file." },
              newText: { type: "string", description: "Replacement text. Empty string deletes the match." },
            },
            required: ["oldText", "newText"],
          },
        },
      },
      required: ["path", "edits"],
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
        return errorResult(`edit 失败：${err?.message || err}`);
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
    if (!rawPath || !rawPath.trim()) return errorResult("edit 需要 path 参数（要编辑的文件路径）。");

    const normalized = normalizeEdits(args);
    if ("error" in normalized) return errorResult(normalized.error);
    const { edits } = normalized;

    const abs = resolveToolPath(defaultCwd, ctx, rawPath);
    const shown = displayPath(abs, ctx?.cwd || defaultCwd);
    if (isAborted(signal)) return abortedResult();

    let raw;
    try {
      raw = await fsp.readFile(abs, "utf8");
    } catch (err) {
      if (err?.code === "ENOENT" || err?.code === "ENOTDIR") return errorResult(`文件不存在：${shown}`);
      if (err?.code === "EISDIR") return errorResult(`不是文件（这是一个目录）：${shown}`);
      return errorResult(`无法读取 ${shown}：${err?.message || err}`);
    }
    if (isAborted(signal)) return abortedResult();

    const { bom, text } = splitBom(raw);
    const ending = detectLineEnding(text);
    const base = normalizeToLF(text);

    // A failing edit throws before anything is written: all-or-nothing.
    let updated;
    try {
      updated = applyEdits(base, edits, shown);
    } catch (err) {
      return errorResult(`edit 失败：${err?.message || err}`, { details: { code: "EDIT_MATCH_FAILED" } });
    }
    if (isAborted(signal)) return abortedResult();

    await ctx?.onBeforeFileWrite?.({ tool: "edit", path: abs });
    await fsp.writeFile(abs, bom + restoreLineEndings(updated, ending), "utf8");
    await ctx?.onAfterFileWrite?.({ tool: "edit", path: abs, ok: true });

    return textResult(`已替换 ${edits.length} 处内容：${shown}`, {
      details: { path: abs, replacements: edits.length },
    });
  }
}
