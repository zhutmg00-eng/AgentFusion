import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";

/**
 * AF03: Turn-scoped project change tracker and pure-JS line-by-line diff engine.
 *
 * Guarantees:
 * - Captures on-disk baseline immediately before the FIRST controlled write
 *   (`edit` / `write`) to each file — never from `git HEAD` — so pre-existing
 *   uncommitted user edits stay in the baseline and non-Git folders work identically.
 * - Separately detects terminal (`bash`/`powershell`) and external mutations
 *   as `attribution: "unattributed"` ("归属待确认").
 * - Explicitly marks binary files, oversized files, and incomplete captures;
 *   NEVER emits `summary_state: "no_changes"` when capture is incomplete.
 */

export const MAX_DIFF_BYTES = 512 * 1024; // 512 KiB per file for line-by-line diff
export const MAX_DIFF_LINES = 4000; // max lines per side for Myers/LCS diff
export const MAX_INVENTORY_ENTRIES = 10_000;
const SMALL_HASH_MAX_FILES = 200;
const SMALL_HASH_MAX_TOTAL_BYTES = 4 * 1024 * 1024;
const SMALL_HASH_MAX_FILE_BYTES = 256 * 1024;

const IGNORED_DIRS = new Set([
  ".git",
  "node_modules",
  ".next",
  ".nuxt",
  ".cache",
  "__pycache__",
  ".venv",
  "venv",
  ".idea",
  ".vscode",
]);

function toPosix(p) {
  return String(p || "").replace(/\\/g, "/");
}

function canonicalKey(absPath) {
  const resolved = path.resolve(String(absPath || ""));
  return process.platform === "win32" ? resolved.toLowerCase() : resolved;
}

function sha256Buffer(buf) {
  return crypto.createHash("sha256").update(buf).digest("hex");
}

function looksBinary(buf) {
  const limit = Math.min(buf.length, 4096);
  for (let i = 0; i < limit; i += 1) {
    if (buf[i] === 0) return true;
  }
  return false;
}

function normalizeLines(text) {
  if (!text) return [];
  const norm = String(text).replace(/\r\n/g, "\n").replace(/\r/g, "\n");
  const lines = norm.split("\n");
  if (lines.length > 0 && lines[lines.length - 1] === "") lines.pop();
  return lines;
}

/**
 * Pure-JS Myers O(ND) shortest edit script line diff.
 * Produces structured unified hunks with 1-based old/new line numbers.
 *
 * @param {string} oldText
 * @param {string} newText
 * @param {{ contextLines?: number, maxLines?: number }} [options]
 */
export function computeLineDiff(oldText, newText, { contextLines = 3, maxLines = MAX_DIFF_LINES } = {}) {
  const oldLines = normalizeLines(oldText);
  const newLines = normalizeLines(newText);

  if (oldLines.length > maxLines || newLines.length > maxLines) {
    return {
      status: "too_large",
      additions: 0,
      deletions: 0,
      hunks: [],
      truncated: true,
      note: `文件行数过多（修改前 ${oldLines.length} 行，修改后 ${newLines.length} 行，超过 ${maxLines} 行上限），已省略逐行对比`,
    };
  }

  // Trim identical prefix & suffix for speed
  let prefix = 0;
  const minLen = Math.min(oldLines.length, newLines.length);
  while (prefix < minLen && oldLines[prefix] === newLines[prefix]) prefix += 1;

  let suffix = 0;
  while (
    suffix < (minLen - prefix) &&
    oldLines[oldLines.length - 1 - suffix] === newLines[newLines.length - 1 - suffix]
  ) {
    suffix += 1;
  }

  const a = oldLines.slice(prefix, oldLines.length - suffix);
  const b = newLines.slice(prefix, newLines.length - suffix);

  /** @type {Array<{type:"context"|"add"|"del", old_line:number|null, new_line:number|null, text:string}>} */
  const ops = [];
  for (let i = 0; i < prefix; i += 1) {
    ops.push({ type: "context", old_line: i + 1, new_line: i + 1, text: oldLines[i] });
  }

  const middleOps = myersDiffOps(a, b, prefix);
  if (!middleOps) {
    return {
      status: "too_large",
      additions: 0,
      deletions: 0,
      hunks: [],
      truncated: true,
      note: "变更跨度过大，已省略逐行对比",
    };
  }
  for (const op of middleOps) ops.push(op);

  for (let i = 0; i < suffix; i += 1) {
    const oi = oldLines.length - suffix + i;
    const ni = newLines.length - suffix + i;
    ops.push({ type: "context", old_line: oi + 1, new_line: ni + 1, text: oldLines[oi] });
  }

  let additions = 0;
  let deletions = 0;
  for (const op of ops) {
    if (op.type === "add") additions += 1;
    else if (op.type === "del") deletions += 1;
  }

  const hunks = buildUnifiedHunks(ops, contextLines);
  return {
    status: "ok",
    additions,
    deletions,
    hunks,
    truncated: false,
    note: "",
  };
}

function myersDiffOps(a, b, lineOffset) {
  const N = a.length;
  const M = b.length;
  if (N === 0 && M === 0) return [];
  if (N === 0) {
    return b.map((text, idx) => ({ type: "add", old_line: null, new_line: lineOffset + idx + 1, text }));
  }
  if (M === 0) {
    return a.map((text, idx) => ({ type: "del", old_line: lineOffset + idx + 1, new_line: null, text }));
  }

  const maxD = Math.min(N + M, 4000);
  const offset = maxD;
  let v = new Int32Array(2 * maxD + 1);
  v.fill(-1);
  v[offset + 1] = 0;
  const trace = [];

  let foundD = -1;
  for (let d = 0; d <= maxD; d += 1) {
    trace.push(v.slice());
    for (let k = -d; k <= d; k += 2) {
      let x;
      if (k === -d || (k !== d && v[offset + k - 1] < v[offset + k + 1])) {
        x = v[offset + k + 1];
      } else {
        x = v[offset + k - 1] + 1;
      }
      let y = x - k;
      while (x < N && y < M && a[x] === b[y]) {
        x += 1;
        y += 1;
      }
      v[offset + k] = x;
      if (x >= N && y >= M) {
        foundD = d;
        break;
      }
    }
    if (foundD >= 0) break;
  }

  if (foundD < 0) return null;

  const rev = [];
  let x = N;
  let y = M;
  for (let d = foundD; d > 0; d -= 1) {
    const prevV = trace[d];
    const k = x - y;
    let prevK;
    if (k === -d || (k !== d && prevV[offset + k - 1] < prevV[offset + k + 1])) {
      prevK = k + 1;
    } else {
      prevK = k - 1;
    }
    const prevX = prevV[offset + prevK];
    const prevY = prevX - prevK;
    while (x > prevX && y > prevY) {
      rev.push({ type: "context", old_line: lineOffset + x, new_line: lineOffset + y, text: a[x - 1] });
      x -= 1;
      y -= 1;
    }
    if (x === prevX) {
      rev.push({ type: "add", old_line: null, new_line: lineOffset + y, text: b[y - 1] });
      y -= 1;
    } else {
      rev.push({ type: "del", old_line: lineOffset + x, new_line: null, text: a[x - 1] });
      x -= 1;
    }
  }
  while (x > 0 && y > 0) {
    rev.push({ type: "context", old_line: lineOffset + x, new_line: lineOffset + y, text: a[x - 1] });
    x -= 1;
    y -= 1;
  }
  rev.reverse();
  return rev;
}

function buildUnifiedHunks(ops, contextLines) {
  const changeIndices = [];
  for (let i = 0; i < ops.length; i += 1) {
    if (ops[i].type !== "context") changeIndices.push(i);
  }
  if (!changeIndices.length) return [];

  const ranges = [];
  for (const idx of changeIndices) {
    const start = Math.max(0, idx - contextLines);
    const end = Math.min(ops.length - 1, idx + contextLines);
    if (ranges.length && start <= ranges[ranges.length - 1].end + 1) {
      ranges[ranges.length - 1].end = Math.max(ranges[ranges.length - 1].end, end);
    } else {
      ranges.push({ start, end });
    }
  }

  return ranges.map(({ start, end }) => {
    const slice = ops.slice(start, end + 1);
    const oldLines = slice.filter((l) => l.type !== "add");
    const newLines = slice.filter((l) => l.type !== "del");
    const oldStart = oldLines.length ? oldLines[0].old_line : (slice[0]?.new_line || 1);
    const newStart = newLines.length ? newLines[0].new_line : (slice[0]?.old_line || 1);
    const oldCount = oldLines.length;
    const newCount = newLines.length;
    return {
      old_start: oldStart,
      old_count: oldCount,
      new_start: newStart,
      new_count: newCount,
      header: `@@ -${oldStart},${oldCount} +${newStart},${newCount} @@`,
      lines: slice,
    };
  });
}

function inspectFileState(absPath) {
  try {
    const st = fs.lstatSync(absPath);
    if (st.isSymbolicLink()) {
      // Follow symlink only if readable regular file
      const realSt = fs.statSync(absPath);
      if (!realSt.isFile()) {
        return { existed: true, readable: false, error: "目标不是普通文件", size: 0, sha256: null, binary: false, tooLarge: false, text: null };
      }
    } else if (!st.isFile()) {
      return { existed: true, readable: false, error: "目标不是普通文件", size: 0, sha256: null, binary: false, tooLarge: false, text: null };
    }
    const stat = fs.statSync(absPath);
    const size = stat.size;
    if (size > MAX_DIFF_BYTES) {
      // Sample first 4 KiB to detect binary and compute size-bounded fingerprint
      const fd = fs.openSync(absPath, "r");
      let sample;
      try {
        sample = Buffer.alloc(Math.min(4096, size));
        fs.readSync(fd, sample, 0, sample.length, 0);
      } finally {
        fs.closeSync(fd);
      }
      const binary = looksBinary(sample);
      const hash = crypto.createHash("sha256");
      const chunk = Buffer.alloc(65536);
      const fd2 = fs.openSync(absPath, "r");
      try {
        let pos = 0;
        while (pos < size) {
          const n = fs.readSync(fd2, chunk, 0, Math.min(chunk.length, size - pos), pos);
          if (n <= 0) break;
          hash.update(chunk.subarray(0, n));
          pos += n;
        }
      } finally {
        fs.closeSync(fd2);
      }
      return {
        existed: true,
        readable: true,
        size,
        mtimeNs: String(fs.statSync(absPath, { bigint: true }).mtimeNs),
        sha256: hash.digest("hex"),
        binary,
        tooLarge: true,
        text: null,
      };
    }
    const buf = fs.readFileSync(absPath);
    const binary = looksBinary(buf);
    return {
      existed: true,
      readable: true,
      size: buf.length,
      mtimeNs: String(fs.statSync(absPath, { bigint: true }).mtimeNs),
      sha256: sha256Buffer(buf),
      binary,
      tooLarge: false,
      text: binary ? null : buf.toString("utf8"),
    };
  } catch (err) {
    if (err?.code === "ENOENT" || err?.code === "ENOTDIR") {
      return { existed: false, readable: true, size: 0, mtimeNs: null, sha256: null, binary: false, tooLarge: false, text: null };
    }
    return {
      existed: true,
      readable: false,
      error: err?.message || String(err),
      size: 0,
      mtimeNs: null,
      sha256: null,
      binary: false,
      tooLarge: false,
      text: null,
    };
  }
}

function scanDirectoryInventory(rootDir, { maxEntries = MAX_INVENTORY_ENTRIES, computeSmallHashes = true } = {}) {
  const files = new Map();
  const warnings = [];
  let truncated = false;
  let errors = 0;

  if (!rootDir) {
    return { files, truncated: false, errors: 0, unavailable: true, warnings: ["未绑定可用项目目录，无法扫描外部改动"] };
  }
  let realRoot;
  try {
    realRoot = fs.realpathSync.native(path.resolve(rootDir));
    if (!fs.statSync(realRoot).isDirectory()) {
      return { files, truncated: false, errors: 1, unavailable: true, warnings: ["项目目录不可用，无法扫描改动"] };
    }
  } catch (err) {
    return { files, truncated: false, errors: 1, unavailable: true, warnings: [`项目目录不可读：${err?.message || err}`] };
  }

  const stack = [{ abs: realRoot, rel: "" }];
  let visited = 0;
  let hashedBytes = 0;

  while (stack.length > 0) {
    const cur = stack.pop();
    let entries;
    try {
      entries = fs.readdirSync(cur.abs, { withFileTypes: true });
    } catch (err) {
      errors += 1;
      if (warnings.length < 5) warnings.push(`目录读取失败（${cur.rel || "."}）：${err?.code || err?.message}`);
      continue;
    }
    for (const entry of entries) {
      visited += 1;
      if (visited > maxEntries) {
        truncated = true;
        break;
      }
      const rel = cur.rel ? `${cur.rel}/${entry.name}` : entry.name;
      const abs = path.join(cur.abs, entry.name);
      if (entry.isDirectory()) {
        if (IGNORED_DIRS.has(entry.name)) continue;
        stack.push({ abs, rel });
        continue;
      }
      if (!entry.isFile()) continue;
      let st;
      try {
        st = fs.statSync(abs, { bigint: true });
      } catch {
        errors += 1;
        continue;
      }
      const size = Number(st.size);
      let sha256 = null;
      if (
        computeSmallHashes &&
        files.size < SMALL_HASH_MAX_FILES &&
        size <= SMALL_HASH_MAX_FILE_BYTES &&
        hashedBytes + size <= SMALL_HASH_MAX_TOTAL_BYTES
      ) {
        try {
          const buf = fs.readFileSync(abs);
          sha256 = sha256Buffer(buf);
          hashedBytes += size;
        } catch {
          /* ignore hash failure, fallback to size+mtimeNs */
        }
      }
      files.set(canonicalKey(abs), {
        relPath: rel,
        absPath: abs,
        size,
        mtimeNs: String(st.mtimeNs),
        sha256,
      });
    }
    if (truncated) break;
  }

  if (truncated) {
    warnings.push(`项目文件数超过扫描上限（${maxEntries}），部分外部改动可能未被捕获`);
  }
  return { files, truncated, errors, unavailable: false, warnings };
}

function relativeToRoot(rootDir, absPath) {
  if (!rootDir) return { relPath: toPosix(absPath), outsideRoot: true };
  let realRoot = path.resolve(rootDir);
  try { realRoot = fs.realpathSync.native(realRoot); } catch { /* keep resolved */ }
  const resolvedAbs = path.resolve(absPath);
  const rel = path.relative(realRoot, resolvedAbs);
  if (rel && rel !== ".." && !rel.startsWith(".." + path.sep) && !path.isAbsolute(rel)) {
    return { relPath: toPosix(rel), outsideRoot: false };
  }
  return { relPath: toPosix(resolvedAbs), outsideRoot: true };
}

/**
 * Tracks all controlled writes (`edit`/`write`) and unattributed filesystem
 * mutations during a single HarnessSession turn.
 */
export class TurnChangeTracker {
  constructor({ sessionId, turnId, projectId = null, projectRoot = null, cwd = null, maxInventoryEntries = MAX_INVENTORY_ENTRIES } = {}) {
    this.sessionId = String(sessionId || "");
    this.turnId = String(turnId || "");
    this.projectId = projectId || null;
    this.rootDir = projectRoot || cwd || null;
    this.hasProjectRoot = Boolean(projectRoot);
    this.maxInventoryEntries = maxInventoryEntries;
    this.isGit = false;
    this.initialInventory = null;
    this.controlled = new Map(); // canonicalKey -> { absPath, relPath, outsideRoot, baseline, postControlled, tools: Set<string>, actors: Set<string>, writeCount: number }
    this.uncontrolledTools = new Set();
    this.warnings = [];
    this.captureIncomplete = false;
    this.startedAt = Date.now();
  }

  begin() {
    if (this.rootDir) {
      try {
        this.isGit = fs.existsSync(path.join(this.rootDir, ".git"));
      } catch {
        this.isGit = false;
      }
    }
    this.initialInventory = scanDirectoryInventory(this.rootDir, {
      maxEntries: this.maxInventoryEntries,
      computeSmallHashes: true,
    });
    if (this.initialInventory.unavailable || this.initialInventory.truncated || this.initialInventory.errors > 0) {
      this.captureIncomplete = true;
      for (const w of this.initialInventory.warnings) this.warnings.push(w);
    }
    return this;
  }

  /**
   * Called by `edit` / `write` immediately BEFORE mutating `absPath` on disk.
   * Captures the exact pre-write on-disk baseline (preserving pre-existing user edits).
   */
  beforeControlledWrite({ tool, path: absPath, actor = "main" } = {}) {
    if (!absPath) return;
    const resolved = path.resolve(String(absPath));
    const key = canonicalKey(resolved);
    let entry = this.controlled.get(key);
    if (!entry) {
      const { relPath, outsideRoot } = relativeToRoot(this.rootDir, resolved);
      const baseline = inspectFileState(resolved);
      if (!baseline.readable) {
        this.captureIncomplete = true;
        this.warnings.push(`受控写入前未能完整读取基线（${relPath}）：${baseline.error || "不可读"}`);
      }
      entry = {
        absPath: resolved,
        relPath,
        outsideRoot,
        baseline,
        postControlled: null,
        tools: new Set(),
        actors: new Set(),
        writeCount: 0,
      };
      this.controlled.set(key, entry);
    }
    if (tool) entry.tools.add(String(tool));
    if (actor) entry.actors.add(String(actor));
  }

  /**
   * Called by `edit` / `write` immediately AFTER writing `absPath` to disk.
   */
  afterControlledWrite({ tool, path: absPath, ok = true, actor = "main" } = {}) {
    if (!absPath || !ok) return;
    const resolved = path.resolve(String(absPath));
    const key = canonicalKey(resolved);
    const entry = this.controlled.get(key);
    if (!entry) return;
    entry.writeCount += 1;
    if (tool) entry.tools.add(String(tool));
    if (actor) entry.actors.add(String(actor));
    entry.postControlled = inspectFileState(resolved);
  }

  /** Note execution of shell or other uncontrolled mutating tools during the turn. */
  noteUncontrolledTool(toolName) {
    if (toolName) this.uncontrolledTools.add(String(toolName));
  }

  /**
   * Produce the final persisted turn change record.
   * Safe to call on normal completion, agent failure, timeout, or user stop.
   */
  finalize({ turnStatus = "completed", messageSeq = null, aborted = false, error = null } = {}) {
    const warnings = [...this.warnings];
    let incomplete = this.captureIncomplete;

    const finalInventory = scanDirectoryInventory(this.rootDir, {
      maxEntries: this.maxInventoryEntries,
      computeSmallHashes: true,
    });
    if (finalInventory.unavailable || finalInventory.truncated || finalInventory.errors > 0) {
      incomplete = true;
      for (const w of finalInventory.warnings) {
        if (!warnings.includes(w)) warnings.push(w);
      }
    }

    const entries = [];
    let entrySeq = 0;
    const nextEntryId = () => `chg_${++entrySeq}`;

    // 1) Controlled writes (`edit` / `write`)
    for (const [key, item] of this.controlled.entries()) {
      if (item.writeCount === 0) continue; // write never completed
      const baseline = item.baseline;
      const finalState = inspectFileState(item.absPath);
      const postControlled = item.postControlled || finalState;

      // Did something else modify or delete the file AFTER our last controlled write?
      const postDrift = Boolean(
        postControlled &&
        (postControlled.existed !== finalState.existed ||
          (postControlled.sha256 && finalState.sha256 && postControlled.sha256 !== finalState.sha256)),
      );

      // Compute the controlled portion strictly against `baseline` -> `postControlled` (or `finalState` if no postDrift)
      const targetForControlled = postDrift ? postControlled : finalState;
      const controlledEntry = buildDiffEntry({
        id: nextEntryId(),
        relPath: item.relPath,
        outsideRoot: item.outsideRoot,
        attribution: "controlled",
        attributionLabel: "受控工具写入",
        tools: [...item.tools],
        actors: [...item.actors],
        baseline,
        finalState: targetForControlled,
        mixedAttribution: postDrift,
      });
      if (controlledEntry) {
        if (controlledEntry.incomplete) incomplete = true;
        entries.push(controlledEntry);
      }

      if (postDrift) {
        // Separately record the extra post-controlled mutation as unattributed ("归属待确认")
        const driftEntry = buildDiffEntry({
          id: nextEntryId(),
          relPath: item.relPath,
          outsideRoot: item.outsideRoot,
          attribution: "unattributed",
          attributionLabel: "归属待确认",
          tools: [...this.uncontrolledTools],
          actors: [],
          baseline: postControlled,
          finalState,
          reason: this.uncontrolledTools.size
            ? `受控写入后又检测到终端（${[...this.uncontrolledTools].join("/")}）或外部改动，归属待确认`
            : "受控写入后又检测到外部改动，归属待确认",
        });
        if (driftEntry) entries.push(driftEntry);
      }

      // Mark key as seen so step 2 doesn't double-count controlled-only files
      if (this.initialInventory?.files) this.initialInventory.files.delete(key);
      if (finalInventory?.files) finalInventory.files.delete(key);
    }

    // 2) Unattributed changes ("归属待确认"): terminal commands or external tools
    if (!this.initialInventory?.unavailable && !finalInventory.unavailable) {
      const initFiles = this.initialInventory.files;
      const endFiles = finalInventory.files;
      const reasonBase = this.uncontrolledTools.size
        ? `可能由终端工具（${[...this.uncontrolledTools].join("/")}）或外部程序引起，归属待确认`
        : "本轮期间项目文件发生变化（非受控编辑工具写入），归属待确认";

      // Added or modified files
      for (const [key, endMeta] of endFiles.entries()) {
        const startMeta = initFiles.get(key);
        if (!startMeta) {
          const finalState = inspectFileState(endMeta.absPath);
          const addedEntry = buildDiffEntry({
            id: nextEntryId(),
            relPath: endMeta.relPath,
            outsideRoot: false,
            attribution: "unattributed",
            attributionLabel: "归属待确认",
            tools: [...this.uncontrolledTools],
            actors: [],
            baseline: { existed: false, readable: true, size: 0, sha256: null, binary: false, tooLarge: false, text: null },
            finalState,
            reason: reasonBase,
          });
          if (addedEntry) entries.push(addedEntry);
          continue;
        }
        const changed = (startMeta.sha256 && endMeta.sha256)
          ? startMeta.sha256 !== endMeta.sha256
          : (startMeta.size !== endMeta.size || startMeta.mtimeNs !== endMeta.mtimeNs);
        if (changed) {
          const finalState = inspectFileState(endMeta.absPath);
          let diffStatus = "baseline_unavailable";
          let statusNote = `${reasonBase}；未通过受控写入工具修改，缺少修改前基线文本`;
          if (finalState.binary) {
            diffStatus = "binary";
            statusNote = `二进制文件（${reasonBase}），不支持逐行对比`;
          } else if (finalState.tooLarge) {
            diffStatus = "too_large";
            statusNote = `超大文件（${formatBytes(finalState.size)}，${reasonBase}），已省略逐行对比`;
          }
          entries.push({
            id: nextEntryId(),
            path: endMeta.relPath,
            outside_root: false,
            change_type: "modified",
            attribution: "unattributed",
            attribution_label: "归属待确认",
            tools: [...this.uncontrolledTools],
            actors: [],
            binary: Boolean(finalState.binary),
            too_large: Boolean(finalState.tooLarge),
            incomplete: !finalState.readable,
            diff_status: diffStatus,
            status_note: statusNote,
            reason: reasonBase,
            old_size: startMeta.size,
            new_size: finalState.size,
            old_hash: startMeta.sha256 || null,
            new_hash: finalState.sha256 || null,
            additions: 0,
            deletions: 0,
            hunks: [],
          });
        }
      }

      // Deleted files
      for (const [key, startMeta] of initFiles.entries()) {
        if (!endFiles.has(key)) {
          entries.push({
            id: nextEntryId(),
            path: startMeta.relPath,
            outside_root: false,
            change_type: "deleted",
            attribution: "unattributed",
            attribution_label: "归属待确认",
            tools: [...this.uncontrolledTools],
            actors: [],
            binary: false,
            too_large: false,
            incomplete: false,
            diff_status: "baseline_unavailable",
            status_note: `文件已删除（${reasonBase}），缺少删除前完整文本基线`,
            reason: reasonBase,
            old_size: startMeta.size,
            new_size: 0,
            old_hash: startMeta.sha256 || null,
            new_hash: null,
            additions: 0,
            deletions: 0,
            hunks: [],
          });
        }
      }
    }

    entries.sort((a, b) => {
      if (a.attribution !== b.attribution) return a.attribution === "controlled" ? -1 : 1;
      return a.path.localeCompare(b.path);
    });

    const controlledCount = entries.filter((e) => e.attribution === "controlled").length;
    const unattributedCount = entries.filter((e) => e.attribution === "unattributed").length;
    const captureStatus = this.initialInventory?.unavailable && finalInventory.unavailable
      ? "unavailable"
      : (incomplete ? "partial" : "complete");

    // Anti-false-negative invariant: NEVER emit "no_changes" when capture is incomplete!
    const summaryState = (controlledCount > 0 || unattributedCount > 0)
      ? "has_changes"
      : (captureStatus === "complete" ? "no_changes" : "incomplete");

    if (summaryState === "incomplete" && warnings.length === 0) {
      warnings.push("改动记录不完整，无法确认是否没有改动");
    }

    return {
      id: `tch_${this.turnId}`,
      session_id: this.sessionId,
      turn_id: this.turnId,
      message_seq: messageSeq ?? null,
      project_id: this.projectId,
      project_root: this.rootDir,
      is_git: this.isGit,
      turn_status: aborted ? "aborted" : (error ? "failed" : turnStatus),
      capture_status: captureStatus,
      summary_state: summaryState,
      controlled_count: controlledCount,
      unattributed_count: unattributedCount,
      warnings,
      entries,
      created_at: Date.now(),
    };
  }
}

function formatBytes(n) {
  const v = Number(n) || 0;
  if (v >= 1024 * 1024) return `${(v / 1024 / 1024).toFixed(1)} MB`;
  if (v >= 1024) return `${Math.round(v / 1024)} KB`;
  return `${v} B`;
}

function buildDiffEntry({ id, relPath, outsideRoot, attribution, attributionLabel, tools, actors, baseline, finalState, mixedAttribution = false, reason = "" }) {
  const existedBefore = Boolean(baseline?.existed);
  const existedAfter = Boolean(finalState?.existed);

  let changeType;
  if (!existedBefore && existedAfter) changeType = "added";
  else if (existedBefore && !existedAfter) changeType = "deleted";
  else if (existedBefore && existedAfter) {
    if (baseline.readable && finalState.readable && baseline.sha256 && finalState.sha256 && baseline.sha256 === finalState.sha256) {
      return null; // net content unchanged
    }
    changeType = "modified";
  } else {
    return null;
  }

  const binary = Boolean(baseline?.binary || finalState?.binary);
  const tooLarge = Boolean(baseline?.tooLarge || finalState?.tooLarge);
  const incomplete = Boolean(!baseline?.readable || !finalState?.readable);

  let diff = { status: "ok", additions: 0, deletions: 0, hunks: [], truncated: false, note: "" };
  let statusNote = "";

  if (incomplete) {
    diff.status = "incomplete";
    statusNote = `基线或最终内容读取不完整：${baseline?.error || finalState?.error || "未知原因"}`;
  } else if (binary) {
    diff.status = "binary";
    statusNote = `二进制文件（${formatBytes(baseline?.size || 0)} → ${formatBytes(finalState?.size || 0)}），不支持逐行对比`;
  } else if (tooLarge) {
    diff.status = "too_large";
    statusNote = `超大文件（${formatBytes(Math.max(baseline?.size || 0, finalState?.size || 0))}，超过 ${formatBytes(MAX_DIFF_BYTES)} 上限），已省略逐行对比`;
  } else {
    const oldText = existedBefore ? String(baseline?.text ?? "") : "";
    const newText = existedAfter ? String(finalState?.text ?? "") : "";
    diff = computeLineDiff(oldText, newText);
    if (diff.status !== "ok") statusNote = diff.note;
  }

  if (mixedAttribution) {
    statusNote = [statusNote, "受控写入后检测到额外外部变动（已单列归属待确认）"].filter(Boolean).join("；");
  }

  return {
    id,
    path: relPath,
    outside_root: Boolean(outsideRoot),
    change_type: changeType,
    attribution,
    attribution_label: attributionLabel,
    tools,
    actors,
    mixed_attribution: Boolean(mixedAttribution),
    binary,
    too_large: tooLarge || diff.status === "too_large",
    incomplete,
    diff_status: diff.status,
    status_note: statusNote,
    reason,
    old_size: Number(baseline?.size) || 0,
    new_size: Number(finalState?.size) || 0,
    old_hash: baseline?.sha256 || null,
    new_hash: finalState?.sha256 || null,
    additions: diff.additions,
    deletions: diff.deletions,
    hunks: diff.hunks,
  };
}

/** Lightweight projection of a persisted turn change record (omits full diff hunks). */
export function summarizeTurnChangeRecord(record) {
  if (!record) return null;
  const entries = Array.isArray(record.entries) ? record.entries : [];
  return {
    id: record.id,
    session_id: record.session_id,
    turn_id: record.turn_id,
    message_seq: record.message_seq ?? null,
    project_id: record.project_id || null,
    is_git: Boolean(record.is_git),
    turn_status: record.turn_status || "completed",
    capture_status: record.capture_status || "complete",
    summary_state: record.summary_state || "no_changes",
    controlled_count: Number(record.controlled_count) || 0,
    unattributed_count: Number(record.unattributed_count) || 0,
    warnings: Array.isArray(record.warnings) ? record.warnings : [],
    created_at: record.created_at || 0,
    entries: entries.map(({ hunks, ...meta }) => ({
      ...meta,
      hunk_count: Array.isArray(hunks) ? hunks.length : 0,
    })),
  };
}
