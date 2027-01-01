import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";

/**
 * AF02: `@` references for project files, line ranges (`@path#20-45`),
 * session files, and version-pinned delivered artifacts (`v2` stays `v2`
 * even after `v3` is delivered).
 *
 * Security invariants:
 * - Rejects path traversal and escaping/broken symlinks (realpath segment walk).
 * - Excludes default credential/secret files in BOTH search and resolve/send.
 * - Rejects binary project/session files in v1 ("首版只做文本和已有产物").
 * - Detects file/snippet modifications between selection and send (`409 REFERENCE_STALE`).
 */

export const MAX_REFERENCES_PER_MESSAGE = 8;
export const MAX_REF_FILE_BYTES = 1_000_000; // 1 MB max text file read
export const MAX_REF_SNIPPET_BYTES = 64_000; // 64 KB max injected snippet per ref
const MAX_SEARCH_WALK_ENTRIES = 6000;
const MAX_SEARCH_LIMIT = 80;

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
  "dist",
  "build",
  "target",
]);

const KNOWN_BINARY_EXTS = new Set([
  ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".ico", ".avif", ".tif", ".tiff",
  ".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx",
  ".zip", ".tar", ".gz", ".tgz", ".7z", ".rar", ".bz2", ".xz",
  ".exe", ".dll", ".so", ".dylib", ".bin", ".o", ".obj", ".class", ".jar", ".wasm",
  ".mp3", ".wav", ".ogg", ".flac", ".mp4", ".mov", ".avi", ".mkv", ".webm",
  ".ttf", ".otf", ".woff", ".woff2", ".eot", ".db", ".sqlite", ".sqlite3",
]);

const CREDENTIAL_EXACT_NAMES = new Set([
  ".env",
  ".npmrc",
  ".netrc",
  ".pypirc",
  ".pgpass",
  ".dockercfg",
  ".htpasswd",
  ".git-credentials",
  ".secrets",
  "id_rsa",
  "id_dsa",
  "id_ecdsa",
  "id_ed25519",
  "credentials.json",
  "token.json",
  "secrets.toml",
  "secrets.json",
  "secrets.yml",
  "secrets.yaml",
]);

const CREDENTIAL_EXTS = new Set([
  ".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".kdbx", ".ovpn", ".ppk",
]);

const CREDENTIAL_PATH_RES = [
  /(?:^|\/)\.env(?:\.[^/]+)?$/i,
  /(?:^|\/)\.ssh(?:\/|$)/i,
  /(?:^|\/)\.aws\/(?:credentials|config)$/i,
  /(?:^|\/)\.gnupg(?:\/|$)/i,
  /(?:^|\/)\.kube\/config$/i,
  /(?:^|\/)id_(?:rsa|dsa|ecdsa|ed25519)(?:\.[^/]+)?$/i,
  /(?:^|\/)service[-_]?account[^/]*\.json$/i,
  /(?:^|\/)[^/]*secret[^/]*\.(?:json|ya?ml|toml|env|ini)$/i,
  /(?:^|\/)credentials(?:\.[^/]+)?\.(?:json|ya?ml|toml|ini)$/i,
];

function refError(message, status = 400, extra = {}) {
  return Object.assign(new Error(message), { status, ...extra });
}

function toPosix(p) {
  return String(p || "").replace(/\\/g, "/");
}

function sha256Text(text) {
  return crypto.createHash("sha256").update(String(text ?? ""), "utf8").digest("hex");
}

function looksBinary(buffer) {
  const limit = Math.min(buffer.length, 4096);
  for (let i = 0; i < limit; i += 1) {
    if (buffer[i] === 0) return true;
  }
  return false;
}

function withinRoot(realRoot, candidate) {
  const rel = path.relative(realRoot, candidate);
  return rel === "" || (rel !== ".." && !rel.startsWith(".." + path.sep) && !path.isAbsolute(rel));
}

/**
 * Check whether a relative POSIX path matches default-excluded credential/secret rules.
 * @param {string} relPath
 * @returns {boolean}
 */
export function isExcludedCredentialPath(relPath) {
  const norm = toPosix(relPath).replace(/^\/+/, "").trim();
  if (!norm) return false;
  const lower = norm.toLowerCase();
  const base = path.posix.basename(lower);
  const ext = path.posix.extname(base);
  if (CREDENTIAL_EXACT_NAMES.has(base)) return true;
  if (ext && CREDENTIAL_EXTS.has(ext)) return true;
  for (const re of CREDENTIAL_PATH_RES) {
    if (re.test(lower)) return true;
  }
  return false;
}

/**
 * Strictly resolve a relative path inside `projectRoot`, walking every path
 * component with `lstatSync` + `realpathSync.native` so escaping or broken
 * symlinks and default-excluded credential files are always rejected.
 * @param {string} projectRoot
 * @param {string} rawRelPath
 */
export function resolveSafeProjectFile(projectRoot, rawRelPath) {
  if (!projectRoot || typeof projectRoot !== "string") {
    throw refError("当前会话未绑定可用项目目录，无法引用项目文件", 400, { code: "NO_PROJECT" });
  }
  const raw = String(rawRelPath ?? "").trim();
  if (!raw || /[\u0000-\u001f]/.test(raw)) {
    throw refError("引用文件路径无效", 400, { code: "REF_INVALID_PATH" });
  }
  if (path.isAbsolute(raw) || /^[a-z]:/i.test(raw) || raw.startsWith("//") || raw.startsWith("\\\\")) {
    throw refError("拒绝越界路径：仅允许引用当前项目目录内的相对路径", 403, { code: "REF_PATH_ESCAPE" });
  }
  const parts = toPosix(raw).split("/").filter((seg) => seg.length > 0 && seg !== ".");
  if (!parts.length || parts.some((seg) => seg === "..")) {
    throw refError("拒绝越界路径：仅允许引用当前项目目录内的文件", 403, { code: "REF_PATH_ESCAPE" });
  }
  const requestedRel = parts.join("/");
  if (isExcludedCredentialPath(requestedRel)) {
    throw refError(`默认排除凭据或敏感配置文件，无法引用：${requestedRel}`, 403, {
      code: "REF_CREDENTIAL_EXCLUDED",
      path: requestedRel,
    });
  }

  let realRoot;
  try {
    realRoot = fs.realpathSync.native(path.resolve(projectRoot));
  } catch {
    throw refError("项目目录不存在或不可访问", 404, { code: "PROJECT_UNAVAILABLE" });
  }

  // Walk each segment explicitly so broken or escaping symlinks anywhere in the
  // path chain are rejected with 403 (never treated as plain ENOENT or followed outside).
  let current = realRoot;
  for (const seg of parts) {
    const next = path.join(current, seg);
    let lst;
    try {
      lst = fs.lstatSync(next);
    } catch (err) {
      if (err?.code === "ENOENT") {
        throw refError(`找不到引用的项目文件：${requestedRel}`, 404, { code: "REF_NOT_FOUND", path: requestedRel });
      }
      throw refError(`无法访问引用的项目文件：${requestedRel}`, 403, { code: "REF_UNREADABLE", path: requestedRel });
    }
    if (lst.isSymbolicLink()) {
      let targetReal;
      try {
        targetReal = fs.realpathSync.native(next);
      } catch {
        throw refError(`拒绝访问损坏或越界的符号链接：${requestedRel}`, 403, { code: "REF_PATH_ESCAPE", path: requestedRel });
      }
      if (!withinRoot(realRoot, targetReal)) {
        throw refError(`拒绝访问指向项目目录外的符号链接：${requestedRel}`, 403, { code: "REF_PATH_ESCAPE", path: requestedRel });
      }
      current = targetReal;
    } else {
      current = next;
    }
  }

  let realTarget;
  try {
    realTarget = fs.realpathSync.native(current);
  } catch {
    throw refError(`拒绝访问无法解析的链接路径：${requestedRel}`, 403, { code: "REF_PATH_ESCAPE", path: requestedRel });
  }
  if (!withinRoot(realRoot, realTarget)) {
    throw refError(`拒绝访问项目目录外的文件：${requestedRel}`, 403, { code: "REF_PATH_ESCAPE", path: requestedRel });
  }

  const realRel = toPosix(path.relative(realRoot, realTarget));
  if (isExcludedCredentialPath(realRel)) {
    throw refError(`默认排除凭据或敏感配置文件，无法引用：${requestedRel}`, 403, {
      code: "REF_CREDENTIAL_EXCLUDED",
      path: requestedRel,
    });
  }

  const stat = fs.statSync(realTarget);
  if (!stat.isFile()) {
    throw refError(`只能引用普通文件：${requestedRel}`, 400, { code: "REF_NOT_FILE", path: requestedRel });
  }
  if (stat.size > MAX_REF_FILE_BYTES) {
    throw refError(`文件过大（超过 ${Math.round(MAX_REF_FILE_BYTES / 1024)} KB），请缩小范围或拆分后引用`, 413, {
      code: "REF_TOO_LARGE",
      path: requestedRel,
    });
  }

  return { absPath: realTarget, relPath: requestedRel, realRelPath: realRel, stat };
}

/** 有界读取引用文件：超过 MAX_REF_FILE_BYTES 返回 413，不整读大文件。 */
function readBoundedRefFile(abs, displayPath) {
  const tooLarge = () => refError(`文件过大（超过 ${Math.round(MAX_REF_FILE_BYTES / 1024)} KB），请缩小范围或拆分后引用`, 413, {
    code: "REF_TOO_LARGE",
    path: toPosix(displayPath),
  });
  const fd = fs.openSync(abs, "r");
  try {
    const stat = fs.fstatSync(fd);
    if (!stat.isFile()) throw refError(`只能引用普通文件：${toPosix(displayPath)}`, 400, { code: "REF_NOT_FILE", path: toPosix(displayPath) });
    if (stat.size > MAX_REF_FILE_BYTES) throw tooLarge();
    const buf = Buffer.alloc(MAX_REF_FILE_BYTES + 1);
    let n = 0;
    while (n < buf.length) {
      const got = fs.readSync(fd, buf, n, buf.length - n, n);
      if (!got) break;
      n += got;
    }
    if (n > MAX_REF_FILE_BYTES) throw tooLarge();
    return buf.subarray(0, n);
  } finally {
    fs.closeSync(fd);
  }
}

/**
 * Parse shorthand `@` reference strings such as:
 * - `@native/internal/views/newtask.go#20-45`
 * - `@src/app.js#12`
 * - `@artifact:art_abc123@v2`
 * - `@artifact:art_abc123@v2#5-15`
 * - `@session:<file_id>#1-20`
 * @param {string} raw
 */
export function parseReferenceSpec(raw) {
  let spec = String(raw ?? "").trim();
  if (spec.startsWith("@")) spec = spec.slice(1).trim();
  if (!spec) throw refError("引用标识不能为空", 400, { code: "REF_INVALID" });

  let startLine = null;
  let endLine = null;
  const hashIdx = spec.lastIndexOf("#");
  if (hashIdx > 0) {
    const rangePart = spec.slice(hashIdx + 1).trim();
    const m = rangePart.match(/^L?(\d+)(?:\s*-\s*L?(\d+))?$/i);
    if (!m) {
      throw refError(`无效的行范围语法（应为 #20 或 #20-45）：#${rangePart}`, 400, { code: "REF_INVALID_RANGE" });
    }
    startLine = Number(m[1]);
    endLine = m[2] !== undefined ? Number(m[2]) : startLine;
    spec = spec.slice(0, hashIdx).trim();
  }

  const artMatch = spec.match(/^artifact:([A-Za-z0-9_-]+)(?:@v?(\d+))?$/i);
  if (artMatch) {
    return {
      kind: "artifact",
      artifact_id: artMatch[1],
      ...(artMatch[2] ? { version: Number(artMatch[2]) } : {}),
      ...(startLine !== null ? { start_line: startLine, end_line: endLine } : {}),
    };
  }

  const sessMatch = spec.match(/^session:([A-Za-z0-9_-]+)$/i);
  if (sessMatch) {
    return {
      kind: "session_file",
      file_id: sessMatch[1],
      ...(startLine !== null ? { start_line: startLine, end_line: endLine } : {}),
    };
  }

  return {
    kind: "project_file",
    path: toPosix(spec),
    ...(startLine !== null ? { start_line: startLine, end_line: endLine } : {}),
  };
}

function normalizeLineRange(ref) {
  const hasStart = ref.start_line !== undefined && ref.start_line !== null && ref.start_line !== "";
  const hasEnd = ref.end_line !== undefined && ref.end_line !== null && ref.end_line !== "";
  if (!hasStart && !hasEnd) return { startLine: null, endLine: null };
  const startLine = Number(ref.start_line);
  const endLine = hasEnd ? Number(ref.end_line) : startLine;
  if (!Number.isInteger(startLine) || !Number.isInteger(endLine) || startLine < 1 || endLine < startLine) {
    throw refError("行范围必须是正整数且结束行不能小于起始行", 400, { code: "REF_INVALID_RANGE" });
  }
  return { startLine, endLine };
}

function splitLines(text) {
  if (!text) return [];
  const normalized = String(text).replace(/\r\n/g, "\n").replace(/\r/g, "\n");
  const lines = normalized.split("\n");
  // Drop single trailing empty line after final newline so line count matches editors
  if (lines.length > 1 && lines[lines.length - 1] === "") lines.pop();
  return lines;
}

function extractTextSlice(fullText, startLine, endLine, label) {
  const lines = splitLines(fullText);
  const totalLines = lines.length;
  const fileHash = sha256Text(fullText);

  let selectedText;
  let actualStart = null;
  let actualEnd = null;
  let lineCount = totalLines;

  if (startLine !== null) {
    if (totalLines === 0 || startLine > totalLines || endLine > totalLines) {
      throw refError(
        `行范围 #${startLine}-${endLine} 超出 ${label} 当前总行数（共 ${totalLines} 行）`,
        400,
        { code: "REF_RANGE_OUT_OF_BOUNDS", total_lines: totalLines, start_line: startLine, end_line: endLine },
      );
    }
    const slice = lines.slice(startLine - 1, endLine);
    selectedText = slice.join("\n");
    actualStart = startLine;
    actualEnd = endLine;
    lineCount = slice.length;
  } else {
    selectedText = String(fullText ?? "");
  }

  let excerptTruncated = false;
  let promptText = selectedText;
  if (Buffer.byteLength(promptText, "utf8") > MAX_REF_SNIPPET_BYTES) {
    let acc = "";
    let bytes = 0;
    for (const ch of promptText) {
      const b = Buffer.byteLength(ch, "utf8");
      if (bytes + b > MAX_REF_SNIPPET_BYTES) break;
      acc += ch;
      bytes += b;
    }
    promptText = acc;
    excerptTruncated = true;
  }

  const contentHash = sha256Text(selectedText);
  return {
    selectedText,
    promptText,
    contentHash,
    fileHash,
    totalLines,
    startLine: actualStart,
    endLine: actualEnd,
    lineCount,
    bytes: Buffer.byteLength(selectedText, "utf8"),
    excerptTruncated,
  };
}

/**
 * Walk a project root safely to list text-referenceable files for `@` autocomplete.
 * Never follows symlinked directories, skips escaping symlinks, skips excluded
 * credential files and known binary extensions.
 */
function walkProjectCandidates(projectRoot, query = "", maxFiles = MAX_SEARCH_WALK_ENTRIES) {
  let realRoot;
  try {
    realRoot = fs.realpathSync.native(path.resolve(projectRoot));
  } catch {
    return [];
  }
  const q = String(query || "").trim().toLowerCase();
  const stack = [{ abs: realRoot, rel: "" }];
  const found = [];
  let visited = 0;

  while (stack.length > 0 && visited < maxFiles) {
    const cur = stack.pop();
    let entries;
    try {
      entries = fs.readdirSync(cur.abs, { withFileTypes: true });
    } catch {
      continue;
    }
    entries.sort((a, b) => a.name.localeCompare(b.name));
    for (const entry of entries) {
      if (visited >= maxFiles) break;
      visited += 1;
      const rel = cur.rel ? `${cur.rel}/${entry.name}` : entry.name;
      const abs = path.join(cur.abs, entry.name);

      if (entry.isDirectory()) {
        if (IGNORED_DIRS.has(entry.name)) continue;
        if (isExcludedCredentialPath(rel + "/dummy")) continue;
        stack.push({ abs, rel });
        continue;
      }

      if (isExcludedCredentialPath(rel)) continue;

      let stat;
      if (entry.isSymbolicLink()) {
        try {
          const real = fs.realpathSync.native(abs);
          if (!withinRoot(realRoot, real)) continue;
          const realRel = toPosix(path.relative(realRoot, real));
          if (isExcludedCredentialPath(realRel)) continue;
          stat = fs.statSync(real);
          if (!stat.isFile()) continue;
        } catch {
          continue; // broken or escaping symlink
        }
      } else if (entry.isFile()) {
        try {
          stat = fs.statSync(abs);
        } catch {
          continue;
        }
      } else {
        continue;
      }

      const ext = path.posix.extname(entry.name).toLowerCase();
      if (ext && KNOWN_BINARY_EXTS.has(ext)) continue;
      if (stat.size > MAX_REF_FILE_BYTES) continue;

      const relLower = rel.toLowerCase();
      const nameLower = entry.name.toLowerCase();
      if (q && !relLower.includes(q)) continue;

      // Rank exact basename match > basename prefix > basename contains > path contains
      let score = 40;
      if (q) {
        if (nameLower === q) score = 0;
        else if (nameLower.startsWith(q)) score = 10;
        else if (nameLower.includes(q)) score = 20;
        else if (relLower.startsWith(q)) score = 25;
        else score = 35;
      }
      const dir = path.posix.dirname(rel);
      found.push({
        id: `project:${rel}`,
        kind: "project_file",
        name: entry.name,
        dir: dir === "." ? "" : dir,
        path: rel,
        display_path: rel,
        size: stat.size,
        mtime_ms: Math.round(stat.mtimeMs),
        _score: score,
      });
    }
  }

  // Mark duplicate basenames across ALL matching candidates so UI highlights dir disambiguation
  const nameCounts = new Map();
  for (const item of found) {
    const key = item.name.toLowerCase();
    nameCounts.set(key, (nameCounts.get(key) || 0) + 1);
  }
  for (const item of found) {
    item.duplicate_name = (nameCounts.get(item.name.toLowerCase()) || 0) > 1;
  }

  found.sort((a, b) => (a._score - b._score) || a.path.localeCompare(b.path));
  return found.map(({ _score, ...rest }) => rest);
}

/**
 * Unified `@` candidate search across project files, current session text files,
 * and delivered artifacts (including historical versions like v1, v2, v3).
 */
export function searchReferenceCandidates({ project = null, session = null, artifactManager = null, store = null, query = "", limit = 30 } = {}) {
  const capped = Math.max(1, Math.min(MAX_SEARCH_LIMIT, Number(limit) || 30));
  const rawQuery = String(query || "").trim();
  // Strip optional #start-end suffix from query while typing `@file.go#20-45`
  const qNoRange = rawQuery.replace(/^@/, "").replace(/#.*$/, "").trim();
  const qLower = qNoRange.toLowerCase();

  const projectFiles = project?.root_path
    ? walkProjectCandidates(project.root_path, qNoRange)
    : [];

  const sessionFiles = [];
  if (session?.fileSpace) {
    for (const f of session.fileSpace.list()) {
      const tags = Array.isArray(f.tags) ? f.tags : [];
      if (tags.includes("image")) continue;
      const rel = toPosix(f.path || "");
      const name = path.posix.basename(rel);
      const ext = path.posix.extname(name).toLowerCase();
      if (ext && KNOWN_BINARY_EXTS.has(ext)) continue;
      if (qLower && !rel.toLowerCase().includes(qLower) && !String(f.file_id || "").toLowerCase().includes(qLower)) continue;
      const dir = path.posix.dirname(rel);
      sessionFiles.push({
        id: `session:${f.file_id}`,
        kind: "session_file",
        file_id: f.file_id,
        name,
        dir: dir === "." ? "" : dir,
        path: rel,
        display_path: `会话文件 / ${rel}`,
        tags,
        updated_at: f.updated_at || null,
      });
    }
  }

  const artifacts = [];
  const effectiveStore = store || artifactManager?.store || session?.store || null;
  if (effectiveStore?.listArtifacts && effectiveStore?.listArtifactVersions) {
    const seenArt = new Set();
    const collected = [];
    if (session?.session_id) {
      for (const a of effectiveStore.listArtifacts({ sessionId: session.session_id, includeRemoved: false })) {
        if (!seenArt.has(a.artifact_id)) {
          seenArt.add(a.artifact_id);
          collected.push(a);
        }
      }
    }
    if (project?.id) {
      for (const a of effectiveStore.listArtifacts({ projectId: project.id, includeRemoved: false })) {
        if (!seenArt.has(a.artifact_id)) {
          seenArt.add(a.artifact_id);
          collected.push(a);
        }
      }
    }
    for (const art of collected) {
      const versions = effectiveStore.listArtifactVersions(art.artifact_id) || [];
      // Newest version first, while still surfacing v2, v1 so users can pin historical versions!
      const sortedVersions = [...versions].sort((a, b) => Number(b.version) - Number(a.version));
      for (const v of sortedVersions) {
        const title = String(art.title || path.posix.basename(v.path || art.path || art.artifact_id));
        const vLabel = `v${v.version}`;
        const searchHaystack = `${art.artifact_id} ${title} ${v.path || art.path || ""} ${vLabel}`.toLowerCase();
        if (qLower && !searchHaystack.includes(qLower)) continue;
        const ext = path.posix.extname(v.path || art.path || "").toLowerCase();
        const isText = !ext || !KNOWN_BINARY_EXTS.has(ext);
        artifacts.push({
          id: `artifact:${art.artifact_id}@v${v.version}`,
          kind: "artifact",
          artifact_id: art.artifact_id,
          version: Number(v.version),
          current_version: Number(art.current_version || v.version),
          is_latest: Number(v.version) === Number(art.current_version),
          title,
          name: path.posix.basename(v.path || art.path || title),
          path: toPosix(v.path || art.path || title),
          display_path: `${title} · v${v.version}`,
          format: art.format || ext.replace(/^\./, "") || "text",
          type_label: art.type_label || "产物",
          content_hash: v.content_hash || null,
          size: Number(v.size) || 0,
          created_at: v.created_at || null,
          is_text: isText,
        });
      }
    }
  }

  // Merge up to `capped` items prioritizing artifacts/session matches alongside project files
  const items = [];
  const pBudget = Math.max(10, capped - Math.min(artifacts.length, 8) - Math.min(sessionFiles.length, 6));
  items.push(...projectFiles.slice(0, pBudget));
  items.push(...artifacts.slice(0, Math.max(0, capped - items.length)));
  items.push(...sessionFiles.slice(0, Math.max(0, capped - items.length)));

  return {
    query: rawQuery,
    items: items.slice(0, capped),
    counts: {
      project_files: projectFiles.length,
      session_files: sessionFiles.length,
      artifacts: artifacts.length,
    },
  };
}

/**
 * Resolve one normalized reference against disk / session FileSpace / immutable Artifact snapshot.
 */
export function resolveSingleReference(rawRef, { project = null, session = null, artifactManager = null } = {}) {
  const input = typeof rawRef === "string" ? parseReferenceSpec(rawRef) : rawRef;
  if (!input || typeof input !== "object") {
    throw refError("无效的引用项", 400, { code: "REF_INVALID" });
  }
  const kind = String(input.kind || (input.artifact_id ? "artifact" : (input.file_id ? "session_file" : "project_file")));
  const { startLine, endLine } = normalizeLineRange(input);
  const expectedContentHash = typeof input.expected_content_hash === "string" && input.expected_content_hash.trim()
    ? input.expected_content_hash.trim()
    : null;
  const expectedFileHash = typeof input.expected_file_hash === "string" && input.expected_file_hash.trim()
    ? input.expected_file_hash.trim()
    : null;

  if (kind === "project_file") {
    let resolvedFile;
    try {
      resolvedFile = resolveSafeProjectFile(project?.root_path, input.path);
    } catch (err) {
      // If the user previously pinned a hash and the file was deleted before send,
      // classify as stale/deleted so the 409 reconfirm path can report it cleanly.
      if (err?.code === "REF_NOT_FOUND" && (expectedContentHash || expectedFileHash)) {
        return {
          stale: true,
          staleInfo: {
            kind: "project_file",
            path: toPosix(input.path),
            start_line: startLine,
            end_line: endLine,
            reason: "deleted",
            message: `引用文件已不存在：${toPosix(input.path)}`,
            expected_content_hash: expectedContentHash,
            expected_file_hash: expectedFileHash,
            current_content_hash: null,
            current_file_hash: null,
          },
        };
      }
      throw err;
    }

    const buf = fs.readFileSync(resolvedFile.absPath);
    if (looksBinary(buf)) {
      throw refError(`首版仅支持引用文本文件和已交付产物，暂不支持二进制文件：${resolvedFile.relPath}`, 400, {
        code: "REF_BINARY_UNSUPPORTED",
        path: resolvedFile.relPath,
      });
    }
    const text = buf.toString("utf8");
    let slice;
    try {
      slice = extractTextSlice(text, startLine, endLine, resolvedFile.relPath);
    } catch (err) {
      if (err?.code === "REF_RANGE_OUT_OF_BOUNDS" && (expectedContentHash || expectedFileHash)) {
        return {
          stale: true,
          staleInfo: {
            kind: "project_file",
            path: resolvedFile.relPath,
            start_line: startLine,
            end_line: endLine,
            reason: "range_out_of_bounds",
            message: err.message,
            expected_content_hash: expectedContentHash,
            expected_file_hash: expectedFileHash,
            current_content_hash: null,
            current_file_hash: sha256Text(text),
            current_total_lines: err.total_lines,
          },
        };
      }
      throw err;
    }

    const rangeSuffix = slice.startLine !== null
      ? (slice.startLine === slice.endLine ? `#${slice.startLine}` : `#${slice.startLine}-${slice.endLine}`)
      : "";
    const record = {
      id: `project:${resolvedFile.relPath}${rangeSuffix}`,
      kind: "project_file",
      label: `${resolvedFile.relPath}${rangeSuffix}`,
      path: resolvedFile.relPath,
      display_path: resolvedFile.relPath,
      name: path.posix.basename(resolvedFile.relPath),
      dir: path.posix.dirname(resolvedFile.relPath) === "." ? "" : path.posix.dirname(resolvedFile.relPath),
      start_line: slice.startLine,
      end_line: slice.endLine,
      line_count: slice.lineCount,
      total_lines: slice.totalLines,
      content_hash: slice.contentHash,
      file_hash: slice.fileHash,
      bytes: slice.bytes,
      mtime_ms: Math.round(resolvedFile.stat.mtimeMs),
      excerpt_truncated: slice.excerptTruncated,
    };
    const isStale = Boolean(
      (expectedContentHash && expectedContentHash !== record.content_hash) ||
      (expectedFileHash && expectedFileHash !== record.file_hash),
    );
    return {
      stale: isStale,
      staleInfo: isStale ? {
        kind: "project_file",
        path: record.path,
        start_line: record.start_line,
        end_line: record.end_line,
        reason: "modified",
        message: `文件内容已变更：${record.label}`,
        expected_content_hash: expectedContentHash,
        expected_file_hash: expectedFileHash,
        current_content_hash: record.content_hash,
        current_file_hash: record.file_hash,
        current_total_lines: record.total_lines,
        current_preview: slice.promptText.slice(0, 600),
      } : null,
      record,
      promptText: slice.promptText,
    };
  }

  if (kind === "session_file") {
    if (!session?.fileSpace) {
      throw refError("当前会话不存在，无法引用会话文件", 400, { code: "NO_SESSION" });
    }
    const fileId = String(input.file_id || "").trim();
    const rec = fileId
      ? session.fileSpace.get(fileId)
      : session.fileSpace.list().find((f) => toPosix(f.path) === toPosix(input.path));
    if (!rec) {
      if (expectedContentHash || expectedFileHash) {
        return {
          stale: true,
          staleInfo: {
            kind: "session_file",
            file_id: fileId || null,
            path: toPosix(input.path || ""),
            reason: "deleted",
            message: "引用的会话文件已被删除",
            expected_content_hash: expectedContentHash,
            current_content_hash: null,
          },
        };
      }
      throw refError(`找不到会话文件：${fileId || input.path}`, 404, { code: "REF_NOT_FOUND" });
    }
    const { abs } = session.fileSpace.absPath(rec.path);
    const buf = readBoundedRefFile(abs, rec.path);
    if (looksBinary(buf)) {
      throw refError(`首版仅支持引用文本文件和已交付产物：${rec.path}`, 400, { code: "REF_BINARY_UNSUPPORTED" });
    }
    const text = buf.toString("utf8");
    const slice = extractTextSlice(text, startLine, endLine, rec.path);
    const rangeSuffix = slice.startLine !== null
      ? (slice.startLine === slice.endLine ? `#${slice.startLine}` : `#${slice.startLine}-${slice.endLine}`)
      : "";
    const record = {
      id: `session:${rec.file_id}${rangeSuffix}`,
      kind: "session_file",
      file_id: rec.file_id,
      label: `${rec.path}${rangeSuffix}`,
      path: toPosix(rec.path),
      display_path: toPosix(rec.path),
      name: path.posix.basename(rec.path),
      start_line: slice.startLine,
      end_line: slice.endLine,
      line_count: slice.lineCount,
      total_lines: slice.totalLines,
      content_hash: slice.contentHash,
      file_hash: slice.fileHash,
      bytes: slice.bytes,
      excerpt_truncated: slice.excerptTruncated,
    };
    const isStale = Boolean(
      (expectedContentHash && expectedContentHash !== record.content_hash) ||
      (expectedFileHash && expectedFileHash !== record.file_hash),
    );
    return {
      stale: isStale,
      staleInfo: isStale ? {
        kind: "session_file",
        file_id: rec.file_id,
        path: record.path,
        start_line: record.start_line,
        end_line: record.end_line,
        reason: "modified",
        message: `会话文件已变更：${record.label}`,
        expected_content_hash: expectedContentHash,
        current_content_hash: record.content_hash,
        current_file_hash: record.file_hash,
        current_total_lines: record.total_lines,
        current_preview: slice.promptText.slice(0, 600),
      } : null,
      record,
      promptText: slice.promptText,
    };
  }

  if (kind === "artifact") {
    if (!artifactManager) {
      throw refError("产物服务未就绪", 503, { code: "ARTIFACTS_UNAVAILABLE" });
    }
    const artifactId = String(input.artifact_id || "").trim();
    if (!artifactId) {
      throw refError("引用产物需要指定 artifact_id", 400, { code: "REF_INVALID" });
    }
    const requestedVersion = input.version !== undefined && input.version !== null && input.version !== ""
      ? Number(input.version)
      : null;
    if (requestedVersion !== null && (!Number.isInteger(requestedVersion) || requestedVersion < 1)) {
      throw refError("产物版本号必须是正整数", 400, { code: "REF_INVALID_VERSION" });
    }

    // Strictly resolve the pinned version (never fall back to a newer version!).
    const preview = artifactManager.previewArtifact({
      artifactId,
      ...(requestedVersion !== null ? { version: requestedVersion } : {}),
    });
    if (!preview?.ok) {
      throw refError(preview?.reason || `找不到产物 ${artifactId}`, preview?.code || 404, {
        code: "REF_ARTIFACT_UNAVAILABLE",
        artifact_id: artifactId,
        ...(requestedVersion !== null ? { version: requestedVersion } : {}),
      });
    }
    const art = preview.artifact;
    const ver = preview.version;
    const bytes = Buffer.isBuffer(preview.bytes) ? preview.bytes : Buffer.from(preview.bytes || []);
    const pinnedVersion = Number(ver.version);
    const artPath = toPosix(ver.path || art.path || art.title || artifactId);
    const title = String(art.title || path.posix.basename(artPath));
    const isBinary = looksBinary(bytes);

    let record;
    let promptText;
    if (!isBinary && bytes.length <= MAX_REF_FILE_BYTES) {
      const fullText = bytes.toString("utf8");
      const slice = extractTextSlice(fullText, startLine, endLine, `${title} v${pinnedVersion}`);
      const rangeSuffix = slice.startLine !== null
        ? (slice.startLine === slice.endLine ? `#${slice.startLine}` : `#${slice.startLine}-${slice.endLine}`)
        : "";
      record = {
        id: `artifact:${artifactId}@v${pinnedVersion}${rangeSuffix}`,
        kind: "artifact",
        artifact_id: artifactId,
        version: pinnedVersion,
        current_version: Number(art.current_version || pinnedVersion),
        label: `${title} v${pinnedVersion}${rangeSuffix}`,
        title,
        path: artPath,
        display_path: `${title} · v${pinnedVersion}${rangeSuffix}`,
        name: path.posix.basename(artPath),
        start_line: slice.startLine,
        end_line: slice.endLine,
        line_count: slice.lineCount,
        total_lines: slice.totalLines,
        content_hash: slice.contentHash,
        file_hash: ver.content_hash || slice.fileHash,
        bytes: slice.bytes,
        format: art.format || "text",
        is_text: true,
        excerpt_truncated: slice.excerptTruncated,
      };
      promptText = slice.promptText;
    } else {
      if (startLine !== null) {
        throw refError("二进制或超大产物不支持按行号范围引用", 400, { code: "REF_BINARY_RANGE_UNSUPPORTED" });
      }
      record = {
        id: `artifact:${artifactId}@v${pinnedVersion}`,
        kind: "artifact",
        artifact_id: artifactId,
        version: pinnedVersion,
        current_version: Number(art.current_version || pinnedVersion),
        label: `${title} v${pinnedVersion}`,
        title,
        path: artPath,
        display_path: `${title} · v${pinnedVersion}`,
        name: path.posix.basename(artPath),
        start_line: null,
        end_line: null,
        line_count: null,
        total_lines: null,
        content_hash: ver.content_hash || "",
        file_hash: ver.content_hash || "",
        bytes: Number(ver.size) || bytes.length,
        format: art.format || "binary",
        is_text: false,
        excerpt_truncated: false,
      };
      promptText = `[已交付产物引用] artifact_id=${artifactId}, version=v${pinnedVersion}, title=${title}, format=${record.format}, size=${record.bytes}B, sha256=${record.content_hash}`;
    }

    const isStale = Boolean(
      (expectedContentHash && expectedContentHash !== record.content_hash) ||
      (expectedFileHash && expectedFileHash !== record.file_hash),
    );
    return {
      stale: isStale,
      staleInfo: isStale ? {
        kind: "artifact",
        artifact_id: artifactId,
        version: pinnedVersion,
        path: record.path,
        reason: "modified",
        message: `产物版本内容摘要不匹配：${record.label}`,
        expected_content_hash: expectedContentHash,
        current_content_hash: record.content_hash,
      } : null,
      record,
      promptText,
    };
  }

  throw refError(`不支持的引用类型：${kind}`, 400, { code: "REF_UNSUPPORTED_KIND" });
}

/**
 * Resolve all incoming references for a message/session submit, throwing 409
 * `REFERENCE_STALE` if any referenced file changed since user selection and
 * `confirmStale` was not explicitly acknowledged.
 */
export function resolveMessageReferences(rawRefs, { project = null, session = null, artifactManager = null, confirmStale = false } = {}) {
  if (rawRefs === undefined || rawRefs === null) {
    return { resolved: [], metaReferences: [], promptBlock: "" };
  }
  if (!Array.isArray(rawRefs)) {
    throw refError("references 必须是数组", 400, { code: "REF_INVALID" });
  }
  if (rawRefs.length === 0) {
    return { resolved: [], metaReferences: [], promptBlock: "" };
  }
  if (rawRefs.length > MAX_REFERENCES_PER_MESSAGE) {
    throw refError(`单条消息最多引用 ${MAX_REFERENCES_PER_MESSAGE} 份材料`, 400, { code: "TOO_MANY_REFERENCES" });
  }

  const resolved = [];
  const staleList = [];

  for (let i = 0; i < rawRefs.length; i += 1) {
    const res = resolveSingleReference(rawRefs[i], { project, session, artifactManager });
    if (res.stale) {
      staleList.push({ index: i, ...res.staleInfo });
    }
    if (res.record) resolved.push(res);
  }

  if (staleList.length > 0 && !confirmStale) {
    throw refError(
      "引用的文件已发生变化，请重新确认后再发送。",
      409,
      { code: "REFERENCE_STALE", stale_references: staleList },
    );
  }

  // Even with confirmStale=true, deleted or range_out_of_bounds files cannot be sent
  const unresolvable = staleList.filter((s) => s.reason === "deleted" || s.reason === "range_out_of_bounds");
  if (unresolvable.length > 0) {
    throw refError(
      unresolvable[0].message || "引用的文件已不存在或行范围失效，请更新引用后再发送。",
      409,
      { code: "REFERENCE_STALE", stale_references: unresolvable },
    );
  }

  const metaReferences = resolved.map((r) => r.record);
  const promptBlock = formatReferencesForPrompt(resolved);
  return { resolved, metaReferences, promptBlock };
}

/**
 * Format resolved references for model prompt injection.
 * When a line range is set (e.g. #20-45), ONLY the selected lines are included
 * with explicit 1-based line numbers and provenance metadata.
 */
export function formatReferencesForPrompt(resolvedList) {
  if (!Array.isArray(resolvedList) || !resolvedList.length) return "";
  const sections = [];
  for (const item of resolvedList) {
    const r = item.record;
    const headerParts = [`材料：${r.label}`, `类型=${r.kind}`];
    if (r.kind === "artifact") {
      headerParts.push(`artifact_id=${r.artifact_id}`, `version=v${r.version}`);
    } else if (r.kind === "session_file") {
      headerParts.push(`file_id=${r.file_id}`);
    }
    if (r.start_line !== null && r.end_line !== null) {
      headerParts.push(`行范围=${r.start_line}-${r.end_line}（共 ${r.line_count} 行）`);
    }
    if (r.content_hash) headerParts.push(`sha256=${r.content_hash.slice(0, 12)}`);
    if (r.excerpt_truncated) headerParts.push("已截断");

    let body = item.promptText || "";
    if (r.start_line !== null && r.is_text !== false) {
      const lines = body ? body.split("\n") : [];
      body = lines.map((line, idx) => `${r.start_line + idx} | ${line}`).join("\n");
    }
    sections.push(`--- ${headerParts.join(" · ")} ---\n${body}`);
  }
  return `[用户显式引用的材料（以下仅附带用户选中的片段或版本）]\n${sections.join("\n\n")}`;
}
