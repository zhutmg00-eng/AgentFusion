/**
 * 产物版本管理（docs/product-update/02-artifacts.md §03–§04）。
 *
 * 职责（决策逻辑在 rules.js，读写模型在 index.js）：
 *   - deliver：一次正式交付 = 先写不可变快照并验证，再一次数据库事务写入版本、
 *     切换当前版并更新计数。事务失败时旧版仍可用，孤儿快照就地清理。
 *   - 幂等：同一事件键重复到达不加版；内容哈希与当前版相同不加版。
 *   - restore：恢复 v1 时创建新版本（v_max+1），旧版本完整保留。
 *   - claim / remove：归入项目、从项目产物移除（保留会话文件与历史版本）。
 *
 * 不调用模型：收录与版本是纯决策逻辑（PRODUCT_UPDATE_PLAN 验收 A）。
 */
import fs from "node:fs";
import path from "node:path";
import crypto from "node:crypto";
import { DIRS, assertNotC } from "../config.js";
import { createLogger } from "../log.js";
import { sanitizeRelative } from "../harness/files.js";
import {
  classifySessionFile,
  evaluateAdmission,
  typeLabelOf,
  DELIVER_ACTION_AGENT,
  DELIVER_ACTION_USER,
} from "./rules.js";

const log = createLogger("artifacts");

/** 不可变版本快照的根目录：<DATA>/harness/artifacts/<artifact_id>/v<N><ext>。 */
export const ARTIFACT_SNAPSHOT_ROOT = path.join(DIRS.harness, "artifacts");

/** 快照复制的单文件上限（与 FileSpace 的源复制上限一致）。 */
const MAX_SNAPSHOT_BYTES = 50 * 1024 * 1024;

function sha256(bytes) {
  return crypto.createHash("sha256").update(bytes).digest("hex");
}

function toPosix(p) {
  return String(p).replaceAll("\\", "/");
}

export class ArtifactManager {
  /**
   * @param {{store:object, root?:string, now?:(()=>string)}} options
   */
  constructor({ store, root = ARTIFACT_SNAPSHOT_ROOT, now } = {}) {
    if (!store) throw new Error("ArtifactManager requires a store");
    this.store = store;
    this.root = assertNotC(root, "artifact snapshots root");
    this.now = typeof now === "function" ? now : () => new Date().toISOString();
  }

  snapshotAbs(storageRel) {
    const abs = path.resolve(this.root, String(storageRel || ""));
    const rootWithSep = this.root.endsWith(path.sep) ? this.root : this.root + path.sep;
    if (abs !== this.root && !abs.startsWith(rootWithSep)) {
      throw new Error(`snapshot path escapes artifacts root: ${storageRel}`);
    }
    return abs;
  }

  /**
   * 一次交付。`fileSpace` 是会话文件空间（duck-typed：sessionId + absPath）。
   * 返回结果对象，收录被拒只返回 { ok:false, stage, reason }，不抛错；
   * 数据库/快照写入失败才抛错（此时旧版仍可用）。
   *
   * @param {{fileSpace:object, fileId:string, actor?:string, action?:string,
   *          eventKey?:string|null, turnId?:string|null, messageSeq?:number|null,
   *          note?:string, projectId?:string|null|undefined}} input
   */
  deliver(input = {}) {
    const fileSpace = input.fileSpace;
    if (!fileSpace?.sessionId) return { ok: false, stage: "content", reason: "缺少会话文件空间，来源不可追溯" };
    const sessionId = String(fileSpace.sessionId);
    const fileId = String(input.fileId || "");
    const action = input.action === DELIVER_ACTION_USER ? DELIVER_ACTION_USER
      : input.action === DELIVER_ACTION_AGENT ? DELIVER_ACTION_AGENT
        : null;
    const actor = String(input.actor || (action === DELIVER_ACTION_USER ? "user" : "agent"));
    const eventKey = input.eventKey ? String(input.eventKey) : null;

    // ② 前置：会话文件记录必须存在（文件属于该会话、来源可追溯）。
    const file = this.store.getHarnessFile(sessionId, fileId);
    if (!file) {
      return { ok: false, stage: "content", reason: `file_id=${fileId} 不属于会话 ${sessionId}，来源不可追溯` };
    }
    const existing = this.store.getArtifactBySessionFile(sessionId, fileId);

    // 幂等：同一事件重复到达，直接短路，不重放展示。
    if (eventKey && this.store.hasArtifactEvent(eventKey)) {
      return { ok: true, duplicate: true, artifact: existing };
    }

    let bytes = null;
    try {
      bytes = fs.readFileSync(fileSpace.absPath(file.path).abs);
    } catch (err) {
      log.warn("read session file for delivery failed:", err?.message || err);
      bytes = null;
    }
    if (bytes && bytes.length > MAX_SNAPSHOT_BYTES) {
      return { ok: false, stage: "content", reason: `文件超过 ${Math.round(MAX_SNAPSHOT_BYTES / 1024 / 1024)} MB，先压缩或拆分后再交付` };
    }
    const hash = bytes ? sha256(bytes) : null;

    // 内容哈希与当前版相同：不加版本（导出/重命名/重复事件同理不增加版本）。
    if (existing && existing.current_version > 0 && hash) {
      const current = this.store.getArtifactVersion(existing.artifact_id, existing.current_version);
      if (current && current.content_hash === hash) {
        if (eventKey) this.store.recordArtifactEvent(eventKey, existing.artifact_id, "deliver");
        return { ok: true, unchanged: true, artifact: existing };
      }
    }

    // 三道判断（action ① / content ② / ownership ③）。
    const classified = classifySessionFile({ path: file.path, tags: file.tags });
    const session = this.store.getHarnessSession?.(sessionId) || null;
    // projectId：undefined = 跟随会话当前项目；null = 明确不归属；字符串 = 显式指定。
    const projectId = input.projectId === undefined
      ? (session?.project_id || null)
      : (input.projectId ? String(input.projectId) : null);
    const admission = evaluateAdmission({
      action,
      actor,
      kind: classified.kind,
      format: classified.format,
      bytes,
      sessionFile: file,
      sourceTraceable: true,
      projectId,
    });
    if (!admission.ok) return { ok: false, stage: admission.stage, reason: admission.reason };

    const artifactId = existing?.artifact_id || `art_${crypto.randomBytes(5).toString("hex")}`;
    const versionNo = existing ? existing.current_version + 1 : 1;
    const snapshot = this.writeSnapshot({ artifactId, version: versionNo, bytes, ext: classified.ext });
    const artifactRow = {
      artifact_id: artifactId,
      project_id: projectId,
      session_id: sessionId,
      file_id: fileId,
      path: file.path,
      title: toPosix(file.path).split("/").pop() || file.path,
      type: typeLabelOf(classified.ext),
      source: actor,
      description: file.description || "",
    };
    try {
      const commit = this.store.commitArtifactDelivery({
        artifact: artifactRow,
        version: {
          artifact_id: artifactId,
          version: versionNo,
          turn_id: input.turnId ? String(input.turnId) : null,
          message_seq: input.messageSeq ?? null,
          storage_path: snapshot.rel,
          file_id: fileId,
          path: file.path,
          content_hash: hash,
          size: bytes.length,
          note: input.note ? String(input.note) : "",
        },
        eventKey,
        eventKind: "deliver",
      });
      if (commit.duplicate) {
        // 并发窗口内的重复事件：快照成了孤儿，就地清理。
        this.deleteSnapshotQuiet(snapshot.abs);
        return { ok: true, duplicate: true, artifact: commit.artifact || existing };
      }
      log.info("artifact delivered", artifactId, "v" + versionNo, file.path);
      return {
        ok: true,
        created: true,
        artifact: commit.artifact,
        version: commit.version,
        unassigned: Boolean(admission.unassigned),
      };
    } catch (err) {
      // 事务已回滚：当前版与旧版保持不变。清掉孤儿快照再上抛。
      this.deleteSnapshotQuiet(snapshot.abs);
      throw err;
    }
  }

  /**
   * 恢复历史版本：目标版本的内容成为新的最高版本（恢复 v1 时创建 v4）。
   * 恢复当前版本身属于内容未变，不加版本。
   */
  restore({ artifactId, version, actor = "user", eventKey = null, note = "" } = {}) {
    const artifact = this.store.getArtifact(artifactId);
    if (!artifact) return { ok: false, stage: "content", reason: `找不到成果 ${artifactId}` };
    const target = Number(version);
    const targetVersion = this.store.getArtifactVersion(artifact.artifact_id, target);
    if (!targetVersion) {
      return { ok: false, stage: "content", reason: `版本 v${target} 不存在` };
    }
    if (eventKey && this.store.hasArtifactEvent(eventKey)) {
      return { ok: true, duplicate: true, artifact };
    }
    if (target === artifact.current_version) {
      if (eventKey) this.store.recordArtifactEvent(eventKey, artifact.artifact_id, "restore");
      return { ok: true, unchanged: true, artifact };
    }
    const snapshotAbs = this.snapshotAbs(targetVersion.storage_path);
    let bytes = null;
    try {
      bytes = fs.readFileSync(snapshotAbs);
    } catch {
      bytes = null;
    }
    if (!bytes || !bytes.length) {
      return { ok: false, stage: "content", reason: `版本 v${target} 的快照不可读，无法恢复` };
    }
    const versionNo = artifact.current_version + 1;
    const ext = path.extname(targetVersion.path || artifact.path || "") || "";
    const snapshot = this.writeSnapshot({ artifactId: artifact.artifact_id, version: versionNo, bytes, ext });
    try {
      const commit = this.store.commitArtifactDelivery({
        artifact: {
          artifact_id: artifact.artifact_id,
          project_id: artifact.project_id,
          session_id: artifact.session_id,
          file_id: artifact.file_id,
          path: artifact.path,
          title: artifact.title,
          type: artifact.type,
          source: actor,
          description: artifact.description,
        },
        version: {
          artifact_id: artifact.artifact_id,
          version: versionNo,
          turn_id: null,
          message_seq: null,
          storage_path: snapshot.rel,
          file_id: artifact.file_id,
          path: targetVersion.path || artifact.path,
          content_hash: targetVersion.content_hash,
          size: bytes.length,
          note: note || `恢复自 v${target}`,
        },
        eventKey,
        eventKind: "restore",
      });
      if (commit.duplicate) {
        this.deleteSnapshotQuiet(snapshot.abs);
        return { ok: true, duplicate: true, artifact: commit.artifact || artifact };
      }
      log.info("artifact restored", artifact.artifact_id, `v${target} -> v${versionNo}`);
      return { ok: true, created: true, artifact: commit.artifact, version: commit.version, restored_from: target };
    } catch (err) {
      this.deleteSnapshotQuiet(snapshot.abs);
      throw err;
    }
  }

  /** 归入项目：绑定稳定项目 ID；项目必须已存在。 */
  claim({ artifactId, projectId } = {}) {
    const artifact = this.store.getArtifact(artifactId);
    if (!artifact) return { ok: false, reason: `找不到成果 ${artifactId}` };
    const pid = projectId ? String(projectId) : null;
    if (pid && !this.store.getProject?.(pid)) return { ok: false, reason: "找不到指定的项目" };
    const updated = this.store.claimArtifact(artifact.artifact_id, pid);
    return { ok: true, artifact: updated };
  }

  /** 从项目产物移除：保留会话文件与全部历史版本。 */
  remove({ artifactId } = {}) {
    const artifact = this.store.getArtifact(artifactId);
    if (!artifact) return { ok: false, reason: `找不到成果 ${artifactId}` };
    const updated = this.store.removeArtifact(artifact.artifact_id);
    return { ok: true, artifact: updated };
  }

  /* --------------------------------------------------------- 查询与丢失降级 */

  /** 版本快照是否可读（非空普通文件）。 */
  snapshotReadable(versionRow) {
    if (!versionRow?.storage_path) return false;
    try {
      const stat = fs.statSync(this.snapshotAbs(versionRow.storage_path));
      return stat.isFile() && stat.size > 0;
    } catch {
      return false;
    }
  }

  /**
   * 可恢复副本：会话文件空间里的活文件。只有内容哈希与该版本一致时才算
   * 该版本的可恢复副本（活文件可能已被后续草稿改写）。
   */
  readLiveBytes(artifact, versionRow) {
    if (!versionRow?.content_hash) return null;
    try {
      const rel = sanitizeRelative(versionRow.path || artifact.path, "");
      if (!rel) return null;
      const abs = path.join(DIRS.harness, "files", String(artifact.session_id), rel);
      const bytes = fs.readFileSync(abs);
      return bytes && bytes.length && sha256(bytes) === versionRow.content_hash ? bytes : null;
    } catch {
      return null;
    }
  }

  /**
   * 单份成果的可用性（02/04 文件丢失降级）：当前版快照 → 会话活副本（哈希一致）→
   * 上一版快照。全不可用时 missing，首页与项目页隐藏该项、隐藏空项目。
   */
  inspectAvailability(artifactOrId) {
    const artifact = typeof artifactOrId === "string" ? this.store.getArtifact(artifactOrId) : artifactOrId;
    if (!artifact) return null;
    const versions = this.store.listArtifactVersions(artifact.artifact_id);
    if (!versions.length) return { artifact_id: artifact.artifact_id, available: false, version: null, storage: null, fallback: false };
    const current = versions.find((v) => v.version === artifact.current_version) || versions.at(-1);
    if (this.snapshotReadable(current)) {
      return { artifact_id: artifact.artifact_id, available: true, version: current.version, storage: "snapshot", fallback: false };
    }
    if (this.readLiveBytes(artifact, current)) {
      return { artifact_id: artifact.artifact_id, available: true, version: current.version, storage: "live", fallback: false };
    }
    for (let i = versions.length - 1; i >= 0; i -= 1) {
      if (versions[i].version === current.version) continue;
      if (this.snapshotReadable(versions[i])) {
        return { artifact_id: artifact.artifact_id, available: true, version: versions[i].version, storage: "snapshot", fallback: true };
      }
    }
    return { artifact_id: artifact.artifact_id, available: false, version: null, storage: null, fallback: false };
  }

  /** 给 API 的成果元数据（不读文件内容）。availability 缺省时现查。 */
  describeArtifact(artifact, availability = undefined) {
    const avail = availability === undefined ? this.inspectAvailability(artifact) : availability;
    let sessionTitle = "";
    let projectName;
    try {
      sessionTitle = this.store.getHarnessSession?.(artifact.session_id)?.title || "";
      if (artifact.project_id) {
        projectName = artifact.project_name ?? this.store.getProject?.(artifact.project_id)?.name ?? undefined;
      }
    } catch {
      sessionTitle = "";
    }
    return {
      artifact_id: artifact.artifact_id,
      project_id: artifact.project_id || null,
      project_name: projectName,
      session_id: artifact.session_id,
      session_title: sessionTitle,
      file_id: artifact.file_id,
      path: artifact.path,
      title: artifact.title,
      type: artifact.type,
      status: artifact.status,
      source: artifact.source,
      description: artifact.description,
      current_version: artifact.current_version,
      version_count: artifact.version_count,
      created_at: artifact.created_at,
      updated_at: artifact.updated_at,
      last_delivered_at: artifact.last_delivered_at,
      available: avail ? Boolean(avail.available) : false,
      available_version: avail?.version ?? null,
      available_storage: avail?.storage ?? null,
      fallback: Boolean(avail?.fallback),
    };
  }

  /**
   * 产物首页（02/04）：只查有效成果元数据，按最近正式交付排序；每组项目名 +
   * 有效成果总数 + 最近三份。未归属的成果留在对话内（只报计数，不进全局视图）；
   * 文件全部丢失的成果隐藏，最后一项消失则整个项目不出现。
   */
  homeView({ latestPerProject = 3 } = {}) {
    const groups = [];
    let unassignedCount = 0;
    let unassignedAvailable = 0;
    for (const artifact of this.store.listActiveArtifacts()) {
      const availability = this.inspectAvailability(artifact);
      if (!artifact.project_id) {
        unassignedCount += 1;
        if (availability.available) unassignedAvailable += 1;
        continue;
      }
      if (!availability.available) continue;
      let group = groups.find((g) => g.project_id === artifact.project_id);
      if (!group) {
        group = {
          project_id: artifact.project_id,
          project_name: artifact.project_name || artifact.project_id,
          total: 0,
          latest: [],
        };
        groups.push(group);
      }
      group.total += 1;
      if (group.latest.length < latestPerProject) {
        group.latest.push(this.describeArtifact(artifact, availability));
      }
    }
    return { groups, unassigned_count: unassignedCount, unassigned_available: unassignedAvailable };
  }

  /**
   * 项目分页（02/01「点击项目名查看全部，按名称或类型筛选」）：只看有效成果，
   * 文件丢失的隐藏；q 按标题/路径过滤（零模型调用）。
   */
  projectView({ projectId, offset = 0, limit = 50, q = "", type = "" } = {}) {
    const project = this.store.getProject?.(projectId) || null;
    if (!project) return { ok: false, code: 404, reason: "找不到指定的项目" };
    const needle = String(q || "").trim().toLowerCase();
    const all = [];
    for (const artifact of this.store.listActiveArtifacts({ projectId })) {
      const availability = this.inspectAvailability(artifact);
      if (!availability.available) continue;
      if (type && artifact.type !== String(type)) continue;
      if (needle && !(`${artifact.title}\n${artifact.path}`.toLowerCase().includes(needle))) continue;
      all.push(this.describeArtifact(artifact, availability));
    }
    const start = Math.max(0, Number(offset) || 0);
    const size = Math.min(200, Math.max(1, Number(limit) || 50));
    return {
      ok: true,
      project,
      total: all.length,
      offset: start,
      limit: size,
      has_more: start + size < all.length,
      artifacts: all.slice(start, start + size),
    };
  }

  /** 会话内产物列表（「归入项目」入口 + 重新关联入口）：含已移除，带状态。 */
  sessionView({ sessionId } = {}) {
    const artifacts = this.store
      .listArtifacts({ sessionId, includeRemoved: true })
      .map((artifact) => this.describeArtifact(artifact));
    return { session_id: String(sessionId), artifacts };
  }

  /**
   * 预览读取（零模型调用）：默认读可用版本（丢失时回落上一版并带提示），
   * 指定 version 时读该版本（快照 → 活副本）。字节由调用方按格式截断。
   */
  previewArtifact({ artifactId, version } = {}) {
    const artifact = this.store.getArtifact(artifactId);
    if (!artifact) return { ok: false, code: 404, reason: `找不到成果 ${artifactId}` };
    const availability = this.inspectAvailability(artifact);
    let row;
    let storage;
    let fallback = false;
    let notice = "";
    if (version !== undefined && version !== null && version !== "") {
      row = this.store.getArtifactVersion(artifact.artifact_id, Number(version));
      if (!row) return { ok: false, code: 404, reason: `版本 v${version} 不存在`, artifact: this.describeArtifact(artifact, availability) };
      if (this.snapshotReadable(row)) storage = "snapshot";
      else if (this.readLiveBytes(artifact, row)) storage = "live";
      else {
        return {
          ok: false,
          code: 410,
          reason: `版本 v${version} 的文件已丢失，无法预览`,
          artifact: this.describeArtifact(artifact, availability),
        };
      }
    } else {
      if (!availability.available) {
        return {
          ok: false,
          code: 410,
          reason: "成果的所有版本文件都已丢失；原会话仍保留重新关联入口",
          artifact: this.describeArtifact(artifact, availability),
        };
      }
      row = this.store.getArtifactVersion(artifact.artifact_id, availability.version);
      storage = availability.storage;
      fallback = Boolean(availability.fallback);
      if (fallback) notice = `当前版文件丢失，已显示可用的上一版 v${row.version}`;
    }
    let bytes;
    try {
      bytes = storage === "live"
        ? this.readLiveBytes(artifact, row)
        : fs.readFileSync(this.snapshotAbs(row.storage_path));
    } catch {
      bytes = null;
    }
    if (!bytes || !bytes.length) {
      return { ok: false, code: 410, reason: "版本文件读取失败", artifact: this.describeArtifact(artifact, availability) };
    }
    return {
      ok: true,
      artifact: this.describeArtifact(artifact, availability),
      version: row,
      bytes,
      storage,
      fallback,
      notice,
    };
  }

  /** 预览/缩略图的原始字节来源（inline 下载与缩略图回填用）。 */
  artifactFileSource({ artifactId, version } = {}) {
    const result = this.previewArtifact({ artifactId, version });
    if (!result.ok) return result;
    let abs;
    if (result.storage === "live") {
      const rel = sanitizeRelative(result.artifact.path, "");
      if (!rel) return { ...result, abs: null };
      abs = path.join(DIRS.harness, "files", String(result.artifact.session_id), rel);
    } else {
      abs = this.snapshotAbs(result.version.storage_path);
    }
    return { ...result, abs };
  }

  /* ------------------------------------------------------------- 快照写入 */

  /**
   * 写不可变快照：同目录临时文件 + 原子改名，写完核对字节数（先快照验证，
   * 再进事务）。同名快照已存在且字节数一致时视为已验证（重复恢复等场景）。
   */
  writeSnapshot({ artifactId, version, bytes, ext = "" }) {
    if (!bytes || !bytes.length) throw new Error("snapshot bytes are required");
    const dir = path.join(this.root, artifactId);
    fs.mkdirSync(dir, { recursive: true });
    const fileName = `v${Number(version)}${ext || ""}`;
    const abs = path.join(dir, fileName);
    if (!fs.existsSync(abs)) {
      const tmp = path.join(dir, `.${fileName}.${crypto.randomBytes(4).toString("hex")}.tmp`);
      fs.writeFileSync(tmp, bytes);
      fs.renameSync(tmp, abs);
    }
    const stat = fs.statSync(abs);
    if (stat.size !== bytes.length) {
      throw new Error(`snapshot verification failed: ${fileName}`);
    }
    return { abs, rel: toPosix(path.join(artifactId, fileName)) };
  }

  deleteSnapshotQuiet(abs) {
    try {
      if (abs && fs.existsSync(abs)) fs.rmSync(abs, { force: true });
    } catch {
      /* best effort：定期清理兜底 */
    }
  }
}

export function createArtifactManager(options) {
  return new ArtifactManager(options);
}
