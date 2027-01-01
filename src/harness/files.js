/**
 * Task file space for one harness session.
 *
 * Every session owns a small file store for inputs (attachments the user sent)
 * and deliverables (files the assistant saves with `task_file_save`). Files are
 * referenced by a stable 8-hex `file_id`; moving a file keeps its `file_id`.
 *
 * Disk layout: <DATA>/harness/files/<sessionId>/<relative posix path>
 */
import fs from "node:fs";
import path from "node:path";
import crypto from "node:crypto";
import { DIRS, assertNotC } from "../config.js";
import { createLogger } from "../log.js";

const log = createLogger("harness.files");
const MAX_READ_BYTES = 200_000;
export const MAX_PAGED_READ_BYTES = 2_000_000;
const MAX_SOURCE_COPY_BYTES = 50 * 1024 * 1024;
const PAGE_CHARS = 6000;

function toPosix(p) {
  return String(p).replaceAll("\\", "/");
}

/**
 * 规范化任务文件逻辑键：统一 POSIX 分隔符、去前导斜杠、NFC 归一并按小写折算，
 * 解决 Windows 大小写不敏感文件系统上 Report.md 与 report.md 指向同一物理文件的问题。
 */
export function canonicalFileKey(relPath) {
  const norm = sanitizeRelative(relPath);
  return toPosix(norm).replace(/^\/+/, "").normalize("NFC").toLowerCase();
}

// The entire user-input namespace is immutable to agents. The immutable
// metadata tag also protects older attachment records at nonstandard paths.
function assertFileMutationAllowed(actor, rel, record = null) {
  const key = canonicalFileKey(rel);
  if (actor !== "user" && (key === "inputs" || key.startsWith("inputs/") || record?.tags?.includes("input"))) {
    throw Object.assign(new Error("用户输入资料不可修改"), { code: "INPUT_FILE_PROTECTED" });
  }
}
function requireRegularTarget(abs) {
  const stat = fs.lstatSync(abs, { throwIfNoEntry: false });
  if (stat && !stat.isFile()) throw new Error("目标必须是普通文件");
}
function makeTempSiblingPath(targetAbs, tag) {
  return path.join(path.dirname(targetAbs), `.af-${tag}-${crypto.randomBytes(6).toString("hex")}.tmp`);
}

function safeUnlink(abs) {
  if (!abs) return;
  try {
    if (fs.existsSync(abs)) fs.rmSync(abs, { force: true });
  } catch { /* ignore */ }
}

/** Windows/NTFS 上仅大小写变化的重命名必须走两步临时名，避免原地 rename 被忽略或冲突。 */
function twoStepRenameSync(fromAbs, toAbs) {
  const tmpAbs = makeTempSiblingPath(toAbs, "ren");
  fs.renameSync(fromAbs, tmpAbs);
  try {
    fs.renameSync(tmpAbs, toAbs);
  } catch (err) {
    try { fs.renameSync(tmpAbs, fromAbs); } catch { /* best-effort rollback */ }
    throw err;
  }
}

export function sanitizeRelative(input, fallbackName = "file.md") {
  let raw = String(input ?? "").trim();
  raw = raw.replaceAll("\\", "/");
  if (!raw) raw = fallbackName;
  raw = raw.replace(/^[a-zA-Z]:/, "").replace(/^\/+/, "");
  const parts = [];
  for (const part of raw.split("/")) {
    if (!part || part === "." || part === "..") continue;
    parts.push(part.replace(/[<>:"|?*\u0000-\u001f]/g, "_"));
  }
  if (!parts.length) parts.push(fallbackName);
  return parts.join("/");
}

export class FileSpace {
  /**
   * @param {{sessionId:string, root?:string, store:object, events?:object}} options
   */
  constructor({ sessionId, root, store, events }) {
    if (!sessionId) throw new Error("FileSpace requires sessionId");
    this.sessionId = String(sessionId);
    this.store = store;
    this.events = events;
    this.root = assertNotC(root || path.join(DIRS.harness, "files", this.sessionId), "session files root");
    fs.mkdirSync(this.root, { recursive: true });
  }

  retire() { this._retired = true; }
  assertActive() {
    if (this._retired) throw Object.assign(new Error("会话已关闭"), { code: "SESSION_CLOSED", status: 410 });
  }

  get threadId() {
    return `session:${this.sessionId}`;
  }

  absPath(relPath) {
    const rel = sanitizeRelative(relPath);
    const abs = path.resolve(this.root, rel);
    const rootWithSep = this.root.endsWith(path.sep) ? this.root : this.root + path.sep;
    if (abs !== this.root && !abs.startsWith(rootWithSep)) {
      throw new Error(`path escapes session file space: ${relPath}`);
    }
    return { abs, rel: toPosix(path.relative(this.root, abs)) };
  }

  exists(relPath) {
    try {
      return fs.existsSync(this.absPath(relPath).abs);
    } catch {
      return false;
    }
  }

  /** @returns {Array<{session_id,file_id,path,description,tags,updated_at}>} */
  list() {
    return this.store.listHarnessFiles(this.sessionId);
  }

  index() {
    const map = new Map();
    for (const rec of this.list()) map.set(rec.file_id, rec);
    return map;
  }

  get(fileId) {
    return this.store.getHarnessFile(this.sessionId, fileId);
  }

  _matchesByCanonicalPath(relPath) {
    const key = canonicalFileKey(relPath);
    return this.list().filter((f) => canonicalFileKey(f.path) === key);
  }

  fileIdForPath(relPath) {
    const { rel } = this.absPath(relPath);
    const matches = this._matchesByCanonicalPath(rel);
    if (!matches.length) return null;
    const exact = matches.find((f) => f.path === rel);
    if (exact) return exact.file_id;
    return matches.length === 1 ? matches[0].file_id : null;
  }

  /**
   * Save (create or overwrite at the same path) a text file, raw binary bytes
   * (`bytes: Buffer | Uint8Array`), or copy an existing file from disk
   * byte-for-byte when `sourcePath` is given (used for binary deliverables such
   * as pdf / docx / pptx / xlsx). When `sourceRoot` is provided, `sourcePath`
   * must stay inside it.
   * @returns {Promise<{file_id:string,path:string,name:string,description:string,tags:string[],updated_at:string}>}
   */
  async save({ name, content, bytes = null, sourcePath = null, sourceRoot = null, description = "", tags = [], actor = "assistant" } = {}) {
    this.assertActive();
    const { abs, rel } = this.absPath(name);

    // 1) 写盘前冲突与保护校验：统一按 canonicalFileKey 判重，拒绝静默覆盖历史冲突项或用户输入附件。
    const matches = this._matchesByCanonicalPath(rel);
    if (matches.length > 1) {
      const conflictPaths = matches.map((m) => m.path).join(" / ");
      throw Object.assign(
        new Error(`存在历史大小写冲突记录（${conflictPaths}），拒绝静默覆盖；请先重命名或移除冲突文件`),
        { code: "FILE_CASE_COLLISION" },
      );
    }
    const existing = matches[0] || null;
    assertFileMutationAllowed(actor, rel, existing);
    requireRegularTarget(abs);
    if (existing) requireRegularTarget(this.absPath(existing.path).abs);

    // 2) 校验输入源（在触碰目标文件之前完成所有可读性与边界检查）。
    let realSource = null;
    let rawBytes = null;
    if (bytes !== null && bytes !== undefined) {
      if (!(Buffer.isBuffer(bytes) || bytes instanceof Uint8Array)) {
        throw new Error("bytes 必须是 Buffer 或 Uint8Array");
      }
      if (bytes.byteLength > MAX_SOURCE_COPY_BYTES) {
        throw new Error(`文件超过 ${Math.round(MAX_SOURCE_COPY_BYTES / 1024 / 1024)} MB，请先压缩或拆分`);
      }
      rawBytes = Buffer.isBuffer(bytes) ? bytes : Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    } else if (sourcePath !== null && sourcePath !== undefined) {
      const raw = String(sourcePath).trim();
      if (!raw) throw new Error("source_path 不能为空");
      const root = sourceRoot ? path.resolve(String(sourceRoot)) : null;
      const src = root && !path.isAbsolute(raw) ? path.resolve(root, raw) : path.resolve(raw);
      let real = src;
      try {
        real = fs.realpathSync(src);
      } catch {
        throw new Error(`找不到源文件：${raw}`);
      }
      if (root) {
        let realRoot = root;
        try { realRoot = fs.realpathSync(root); } catch { /* keep resolved root */ }
        const rootWithSep = realRoot.endsWith(path.sep) ? realRoot : realRoot + path.sep;
        if (real !== realRoot && !real.startsWith(rootWithSep)) {
          throw new Error("source_path 必须位于当前工作区内");
        }
      }
      const stat = fs.statSync(real);
      if (!stat.isFile()) throw new Error(`不是普通文件：${raw}`);
      if (stat.size > MAX_SOURCE_COPY_BYTES) {
        throw new Error(`源文件超过 ${Math.round(MAX_SOURCE_COPY_BYTES / 1024 / 1024)} MB，请先压缩或拆分`);
      }
      realSource = real;
    } else if (content === undefined || content === null) {
      throw new Error("content is required");
    }

    // 3) 临时文件暂存 + 旧文件备份，保证写库失败时磁盘完整回滚，且大小写变更时更新 NTFS 目录项。
    fs.mkdirSync(path.dirname(abs), { recursive: true });
    const tmpAbs = makeTempSiblingPath(abs, "save");
    let backupAbs = null;
    const oldDiskAbs = existing ? this.absPath(existing.path).abs : abs;
    const hadOldDiskFile = fs.existsSync(oldDiskAbs);
    let movedTargetInPlace = false;
    let rec = null;

    try {
      if (rawBytes) {
        fs.writeFileSync(tmpAbs, rawBytes);
      } else if (realSource) {
        fs.copyFileSync(realSource, tmpAbs);
      } else {
        fs.writeFileSync(tmpAbs, String(content), "utf8");
      }

      if (hadOldDiskFile) {
        backupAbs = makeTempSiblingPath(oldDiskAbs, "bak");
        fs.renameSync(oldDiskAbs, backupAbs);
      }

      fs.renameSync(tmpAbs, abs);
      movedTargetInPlace = true;

      const fileId = existing?.file_id || crypto.randomBytes(4).toString("hex");
      const nextTags = Array.isArray(tags) ? tags : [];
      rec = this.store.upsertHarnessFile(this.sessionId, {
        file_id: fileId,
        path: rel,
        description,
        tags: nextTags,
        updated_at: new Date().toISOString(),
      });
    } catch (err) {
      // 写库或替换失败：将磁盘回滚到操作前的状态并清理临时文件。
      if (movedTargetInPlace) safeUnlink(abs);
      if (backupAbs && fs.existsSync(backupAbs)) {
        try { fs.renameSync(backupAbs, oldDiskAbs); } catch { /* best-effort rollback */ }
      }
      safeUnlink(tmpAbs);
      safeUnlink(backupAbs);
      throw err;
    }

    safeUnlink(backupAbs);
    if (existing && existing.path !== rec.path) {
      try {
        this.store.updateArtifactMirror?.(this.sessionId, rec.file_id, {
          path: rec.path,
          title: path.posix.basename(rec.path),
        });
      } catch (err) {
        log.warn("artifact mirror casing sync failed:", err?.message || err);
      }
    }

    const payload = {
      file_id: rec.file_id,
      path: rec.path,
      name: path.posix.basename(rec.path),
      description: rec.description,
      tags: rec.tags,
      actor,
      replaced: Boolean(existing),
    };
    await this.events?.publish?.({
      topic: `session.${this.sessionId}.file_saved`,
      sender: actor,
      payload,
      thread_id: this.threadId,
    });
    log.info("saved", this.sessionId, rec.file_id, rec.path);
    return rec;
  }

  /** Read a file by stable file_id. */
  read({ fileId } = {}) {
    const rec = this.store.getHarnessFile(this.sessionId, fileId);
    if (!rec) throw new Error(`file_id not found: ${fileId}`);
    const { abs } = this.absPath(rec.path);
    if (!fs.existsSync(abs)) {
      throw new Error(`file ${rec.file_id} is registered at ${rec.path} but missing on disk`);
    }
    const stat = fs.statSync(abs);
    if (stat.isDirectory()) throw new Error(`${rec.path} is a directory`);
    const raw = fs.readFileSync(abs);
    const truncated = raw.length > MAX_READ_BYTES;
    const content = raw.subarray(0, MAX_READ_BYTES).toString("utf8");
    return {
      file_id: rec.file_id,
      path: rec.path,
      name: path.posix.basename(rec.path),
      description: rec.description,
      tags: rec.tags,
      bytes: stat.size,
      truncated,
      content: truncated ? `${content}\n\n…（已截断，完整文件 ${stat.size} 字节）` : content,
    };
  }

  _fileIdHint(fileId) {
    const input = String(fileId).toLowerCase();
    if (!/^[0-9a-f]{7,9}$/.test(input)) return null;
    let near = null;
    for (const { file_id: id } of this.store.listHarnessFiles?.(this.sessionId) || []) {
      if (typeof id !== "string" || !/^[0-9a-f]{8}$/.test(id)) continue;
      let first = 0;
      while (first < input.length && input[first] === id[first]) first++;
      const restMatches = input.length === id.length
        ? input.slice(first + 1) === id.slice(first + 1)
        : input.length > id.length
          ? input.slice(first + 1) === id.slice(first)
          : input.slice(first) === id.slice(first + 1);
      if (!restMatches) continue;
      if (near !== null && near !== id) return null;
      near = id;
    }
    return near;
  }

  /**
   * Bounded agent-facing read, independent of the full preview/download.
   * Coordinates are 1-based; columns count Unicode code points.
   * Never return an incomplete page without an explicit continuation.
   */
  readPage({ fileId, startLine = 1, lineCount = 60, startColumn = 1, contains = "" } = {}) {
    const rec = this.store.getHarnessFile(this.sessionId, fileId);
    if (!rec) {
      const hint = this._fileIdHint(fileId);
      const recovery = hint ? `\nVerify file_id=${hint} and retry with the exact ID. No file was read.`
        : "\nUse task_file_list to find the exact file_id. No file was read.";
      throw Object.assign(new Error("file_id not found: " + fileId + recovery), { code: "SESSION_FILE_ID_NOT_FOUND" });
    }
    const { abs } = this.absPath(rec.path);
    const stat = fs.statSync(abs);
    if (!stat.isFile()) throw new Error("不是普通文件：" + rec.path);
    if (stat.size > MAX_PAGED_READ_BYTES) throw new Error("文件超过 2 MB，请先分割后再通过任务文件读取。");
    const positiveInt = (value, name, max = Number.MAX_SAFE_INTEGER) => {
      if (!Number.isSafeInteger(value) || value < 1 || value > max)
        throw new Error(name + " 必须是 1 到 " + max + " 的整数。");
    };
    positiveInt(startLine, "start_line");
    positiveInt(startColumn, "start_column");
    positiveInt(lineCount, "line_count", 100);
    if (typeof contains !== "string" || contains.length > 160 || /[\r\n]/.test(contains))
      throw new Error("contains 必须是至多 160 字符的单行文本。");
    if (contains && startColumn !== 1) throw new Error("按 contains 查找时不指定 start_column。");

    const lines = fs.readFileSync(abs, "utf8").split(/\r\n|\n|\r/);
    const rows = [];
    let used = 0;
    let next = null;
    for (let index = startLine - 1; index < lines.length; index++) {
      const line = lines[index];
      if (contains && !line.includes(contains)) continue;
      const number = index + 1;
      const first = number === startLine ? startColumn - 1 : 0;
      if (rows.length >= lineCount || used >= PAGE_CHARS) {
        next = { start_line: number, start_column: first + 1, ...(contains ? { contains } : {}) };
        break;
      }
      const original = Array.from(line);
      if (first > original.length) throw new Error("start_column 超过第 " + number + " 行长度。");
      const prefix = contains ? "[" + number + "] " : "";
      const budget = PAGE_CHARS - used - prefix.length - 1;
      if (budget < 2 || (contains && budget < 2 * (contains.length + 110))) {
        next = { start_line: number, start_column: first + 1, ...(contains ? { contains } : {}) };
        break;
      }
      const contentsFit = line.length <= budget;
      const from = contains && !contentsFit
        ? Math.max(0, Array.from(line.slice(0, line.indexOf(contains))).length - 100) : first;
      const take = contentsFit ? original.length - from : Math.floor(budget / 2);
      const part = original.slice(from, from + take).join("");
      const partial = contains ? from > 0 || from + take < original.length : from + take < original.length;
      rows.push({ line: number, rendered: prefix + part, partial });
      used += prefix.length + part.length + 1;
      if (!contains && partial) {
        next = { start_line: number, start_column: from + take + 1 };
        break;
      }
    }
    return {
      file_id: rec.file_id, path: rec.path, bytes: stat.size, total_lines: lines.length,
      start_line: rows[0]?.line ?? startLine, end_line: rows.at(-1)?.line ?? null,
      matched: rows.length, partial_line: rows.some(row => row.partial), next,
      content: rows.map(row => row.rendered).join("\n"),
    };
  }

  /** Move/rename a file. The file_id is preserved. */
  async move({ fileId, path: newPath, description, actor = "assistant" } = {}) {
    this.assertActive();
    const rec = this.store.getHarnessFile(this.sessionId, fileId);
    if (!rec) throw new Error(`file_id not found: ${fileId}`);
    const target = newPath || rec.path;
    const { abs: oldAbs, rel: oldRel } = this.absPath(rec.path);
    const { abs: newAbs, rel: newRel } = this.absPath(target);
    assertFileMutationAllowed(actor, oldRel, rec);
    assertFileMutationAllowed(actor, newRel);
    requireRegularTarget(oldAbs);
    requireRegularTarget(newAbs);
    const oldKey = canonicalFileKey(oldRel);
    const newKey = canonicalFileKey(newRel);
    const allFiles = this.list();

    // 目标路径不得与任意其他记录发生规范化（含大小写）冲突。
    const targetCollision = allFiles.find((f) => f.file_id !== rec.file_id && canonicalFileKey(f.path) === newKey);
    if (targetCollision) {
      throw new Error(`target already exists: ${newRel}`);
    }
    const oldSiblings = allFiles.filter((f) => f.file_id !== rec.file_id && canonicalFileKey(f.path) === oldKey);

    let diskMode = "none"; // "none" | "case_only" | "copy" | "rename"
    if (oldRel !== newRel) {
      fs.mkdirSync(path.dirname(newAbs), { recursive: true });
      if (oldKey === newKey) {
        // 仅修改大小写重命名：NTFS 上通过临时文件两步重命名，确保目录项真实更新。
        if (fs.existsSync(oldAbs)) {
          twoStepRenameSync(oldAbs, newAbs);
          diskMode = "case_only";
        }
      } else {
        if (fs.existsSync(newAbs)) throw new Error(`target already exists: ${newRel}`);
        if (oldSiblings.length > 0) {
          // 历史库有兄弟记录共享同一物理文件：复制迁出，保留原物理文件给兄弟记录。
          const tmpAbs = makeTempSiblingPath(newAbs, "copy");
          try {
            fs.copyFileSync(oldAbs, tmpAbs);
            fs.renameSync(tmpAbs, newAbs);
          } catch (err) {
            safeUnlink(tmpAbs);
            throw err;
          }
          diskMode = "copy";
        } else {
          fs.renameSync(oldAbs, newAbs);
          diskMode = "rename";
        }
      }
    }

    let next;
    try {
      next = this.store.upsertHarnessFile(this.sessionId, {
        file_id: rec.file_id,
        path: newRel,
        description: description === undefined ? rec.description : description,
        tags: rec.tags,
        updated_at: new Date().toISOString(),
      });
    } catch (err) {
      try {
        if (diskMode === "case_only") twoStepRenameSync(newAbs, oldAbs);
        else if (diskMode === "copy") safeUnlink(newAbs);
        else if (diskMode === "rename") fs.renameSync(newAbs, oldAbs);
      } catch { /* best-effort rollback */ }
      throw err;
    }

    // 产物镜像：移动/重命名不加版本（02/03 幂等），只同步 artifacts 表的路径与标题。
    try {
      this.store.updateArtifactMirror?.(this.sessionId, next.file_id, {
        path: next.path,
        title: path.posix.basename(next.path),
      });
    } catch (err) {
      log.warn("artifact mirror update failed:", err?.message || err);
    }
    const payload = {
      file_id: next.file_id,
      old_path: rec.path,
      new_path: next.path,
      name: path.posix.basename(next.path),
      description: next.description,
      actor,
    };
    await this.events?.publish?.({
      topic: `session.${this.sessionId}.file_moved`,
      sender: actor,
      payload,
      thread_id: this.threadId,
    });
    log.info("moved", this.sessionId, next.file_id, rec.path, "→", next.path);
    return next;
  }

  remove({ fileId, actor = "assistant" } = {}) {
    this.assertActive();
    const rec = this.store.getHarnessFile(this.sessionId, fileId);
    if (!rec) throw new Error(`file_id not found: ${fileId}`);
    assertFileMutationAllowed(actor, rec.path, rec);
    requireRegularTarget(this.absPath(rec.path).abs);
    const key = canonicalFileKey(rec.path);
    const siblings = this.list().filter((f) => f.file_id !== rec.file_id && canonicalFileKey(f.path) === key);
    this.deleteRow(fileId);
    // 仅当没有历史大小写冲突的兄弟记录共享该物理文件时，才删除磁盘文件。
    if (siblings.length === 0) {
      try {
        const { abs } = this.absPath(rec.path);
        if (fs.existsSync(abs)) fs.rmSync(abs, { force: true });
      } catch (err) {
        log.warn("remove disk file failed", err?.message || err);
      }
    }
    return rec;
  }

  deleteRow(fileId) {
    this.store.deleteHarnessFile(this.sessionId, fileId);
  }

  /** Compact index text injected into the model prompt. */
  indexText({ max = 40 } = {}) {
    const files = this.list().slice(0, max);
    if (!files.length) return "（任务文件空间为空）";
    return files
      .map((f) => `- file_id=${f.file_id} · ${path.posix.basename(f.path)}${f.description ? ` — ${f.description}` : ""}`)
      .join("\n");
  }
}

export function createFileSpace(options) {
  return new FileSpace(options);
}

/** Absolute root of a session's file space (used by HTTP download/preview). */
export function sessionFileRoot(sessionId) {
  return assertNotC(path.join(DIRS.harness, "files", String(sessionId)), "session files root");
}

/** Resolve a stored relative path inside the session file space; rejects traversal. */
export function resolveSessionFilePath(sessionId, relPath, { allowWorkspace = false } = {}) {
  const root = path.resolve(sessionFileRoot(sessionId));
  const raw = String(relPath ?? "");
  if (!raw) return null;
  if (path.isAbsolute(raw)) {
    const abs = path.resolve(raw);
    const insideRoot = abs === root || abs.startsWith(root + path.sep);
    const insideWorkspace = allowWorkspace && abs.startsWith(path.resolve(DIRS.workspace) + path.sep);
    return insideRoot || insideWorkspace ? abs : null;
  }
  const parts = raw.split(/[\\/]+/).filter(Boolean);
  if (!parts.length || parts.some((part) => part === "..")) return null;
  const abs = path.resolve(root, ...parts);
  if (abs !== root && !abs.startsWith(root + path.sep)) return null;
  return abs;
}
