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
    fileSpace.assertActive?.();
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
    const session = this.store.getHarnessSession?.(sessionId) || null;
    // projectId：undefined = 跟随会话当前项目；null = 明确不归属；字符串 = 显式指定。
    const projectId = input.projectId === undefined
      ? (session?.project_id || null)
      : (input.projectId ? String(input.projectId) : null);
    // BUG-06：按 (session_id, file_id, project_id) 隔离产物，同一会话切项目后交付同文件
    // 必须为目标项目建立独立产物，绝不篡改原项目产物。
    const existing = typeof this.store.getArtifactBySessionFileProject === "function"
      ? this.store.getArtifactBySessionFileProject(sessionId, fileId, projectId)
      : this.store.getArtifactBySessionFile(sessionId, fileId);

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
    const expectedVersion = existing ? Number(existing.current_version) : 0;
    const versionNo = expectedVersion + 1;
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
        expectedVersion,
      });
      if (commit.conflict) {
        this.deleteSnapshotQuiet(snapshot.abs);
        return { ok: false, code: 409, conflict: true, stage: "conflict", reason: "产物并发更新冲突，请重试", artifact: commit.artifact || existing };
      }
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
   * 恢复前强制校验快照字节长度与 SHA-256 哈希（BUG-09），拒绝将损坏快照晋升为新正式版。
   * 支持 expectedVersion 乐观并发校验（BUG-06）。
   */
  restore({ artifactId, version, actor = "user", eventKey = null, note = "", expectedVersion = undefined } = {}) {
    const artifact = this.store.getArtifact(artifactId);
    if (!artifact) return { ok: false, code: 404, stage: "content", reason: `找不到成果 ${artifactId}` };
    const target = Number(version);
    const targetVersion = this.store.getArtifactVersion(artifact.artifact_id, target);
    if (!targetVersion) {
      return { ok: false, code: 404, stage: "content", reason: `版本 v${target} 不存在` };
    }
    if (eventKey && this.store.hasArtifactEvent(eventKey)) {
      return { ok: true, duplicate: true, artifact };
    }
    if (expectedVersion !== undefined && expectedVersion !== null && Number(expectedVersion) !== Number(artifact.current_version)) {
      return {
        ok: false,
        code: 409,
        conflict: true,
        stage: "conflict",
        reason: `当前正式版已变更为 v${artifact.current_version}，与预期版本 v${expectedVersion} 冲突，请刷新后重试`,
        artifact,
      };
    }
    if (target === artifact.current_version) {
      if (eventKey) this.store.recordArtifactEvent(eventKey, artifact.artifact_id, "restore");
      return { ok: true, unchanged: true, artifact };
    }
    // BUG-09：严格按字节数 + SHA-256 校验目标版本快照；若快照损坏/丢失则尝试从移动后的活副本校验恢复，仍不通过则硬拒绝。
    const snapCheck = this.verifySnapshotBytes(targetVersion);
    let bytes = snapCheck.ok ? snapCheck.bytes : null;
    if (!bytes) {
      bytes = this.readLiveBytes(artifact, targetVersion);
    }
    if (!bytes || !bytes.length) {
      const detail = snapCheck.reason === "corrupted" ? "快照内容已损坏（哈希校验失败）" : "快照文件已丢失";
      return { ok: false, code: snapCheck.reason === "corrupted" ? 422 : 410, stage: "content", reason: `版本 v${target} 的${detail}，无法恢复` };
    }
    const baseVersion = Number(artifact.current_version);
    const versionNo = baseVersion + 1;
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
          content_hash: sha256(bytes),
          size: bytes.length,
          note: note || `恢复自 v${target}`,
        },
        eventKey,
        eventKind: "restore",
        expectedVersion: baseVersion,
      });
      if (commit.conflict) {
        this.deleteSnapshotQuiet(snapshot.abs);
        return { ok: false, code: 409, conflict: true, stage: "conflict", reason: "产物并发更新冲突，请刷新后重试", artifact: commit.artifact || artifact };
      }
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

  /** 归入项目：绑定稳定项目 ID；项目必须已存在且目标项目无冲突记录。 */
  claim({ artifactId, projectId } = {}) {
    const artifact = this.store.getArtifact(artifactId);
    if (!artifact) return { ok: false, code: 404, reason: `找不到成果 ${artifactId}` };
    const pid = projectId ? String(projectId) : null;
    if (pid && !this.store.getProject?.(pid)) return { ok: false, code: 400, reason: "找不到指定的项目" };
    if (typeof this.store.getArtifactBySessionFileProject === "function") {
      const conflict = this.store.getArtifactBySessionFileProject(artifact.session_id, artifact.file_id, pid);
      if (conflict && conflict.artifact_id !== artifact.artifact_id) {
        return { ok: false, code: 409, reason: "目标项目已存在该文件的成果记录，请先处理冲突或重命名" };
      }
    }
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

  /**
   * 严格验证版本快照完整性（BUG-09）：同时核对非空普通文件、记录字节长度与 SHA-256 哈希，
   * 同长度内容篡改也绝不放行。
   */
  verifySnapshotBytes(versionRow) {
    if (!versionRow?.storage_path) return { ok: false, reason: "missing", bytes: null };
    let abs;
    try {
      abs = this.snapshotAbs(versionRow.storage_path);
    } catch {
      return { ok: false, reason: "missing", bytes: null };
    }
    let stat;
    try {
      stat = fs.statSync(abs);
    } catch {
      return { ok: false, reason: "missing", bytes: null };
    }
    if (!stat.isFile() || stat.size <= 0) return { ok: false, reason: "corrupted", bytes: null };
    if (Number(versionRow.size) > 0 && stat.size !== Number(versionRow.size)) {
      return { ok: false, reason: "corrupted", bytes: null };
    }
    let bytes;
    try {
      bytes = fs.readFileSync(abs);
    } catch {
      return { ok: false, reason: "missing", bytes: null };
    }
    if (!bytes || !bytes.length) return { ok: false, reason: "corrupted", bytes: null };
    if (Number(versionRow.size) > 0 && bytes.length !== Number(versionRow.size)) {
      return { ok: false, reason: "corrupted", bytes: null };
    }
    if (versionRow.content_hash && sha256(bytes) !== String(versionRow.content_hash)) {
      return { ok: false, reason: "corrupted", bytes: null };
    }
    return { ok: true, reason: "ok", bytes };
  }

  /** 版本快照是否可读且完整性校验通过（长度 + SHA-256）。 */
  snapshotReadable(versionRow) {
    return this.verifySnapshotBytes(versionRow).ok;
  }

  /**
   * 通过稳定 file_id（优先）回退历史路径解析会话活副本并核对 SHA-256（BUG-09）：
   * 即使会话内文件已移动/重命名，依然能准确找到活副本；若内容已被改写则哈希不匹配返回 null。
   */
  _resolveLiveCopy(artifact, versionRow) {
    if (!versionRow?.content_hash) return null;
    const candidates = [];
    try {
      const fid = versionRow.file_id || artifact.file_id;
      const liveRec = fid ? this.store.getHarnessFile?.(artifact.session_id, fid) : null;
      if (liveRec?.path) candidates.push(liveRec.path);
    } catch { /* ignore */ }
    if (artifact.path && !candidates.includes(artifact.path)) candidates.push(artifact.path);
    if (versionRow.path && !candidates.includes(versionRow.path)) candidates.push(versionRow.path);
    const root = path.resolve(DIRS.harness, "files", String(artifact.session_id));
    for (const rawPath of candidates) {
      try {
        const rel = sanitizeRelative(rawPath, "");
        if (!rel) continue;
        const abs = path.resolve(root, rel);
        if (abs !== root && !abs.startsWith(root + path.sep)) continue;
        const bytes = fs.readFileSync(abs);
        if (bytes && bytes.length && sha256(bytes) === String(versionRow.content_hash)) {
          return { bytes, abs };
        }
      } catch {
        /* try next candidate */
      }
    }
    return null;
  }

  /**
   * 可恢复副本：会话文件空间里的活文件。只有内容哈希与该版本一致时才算
   * 该版本的可恢复副本（活文件可能已被后续草稿改写）。
   */
  readLiveBytes(artifact, versionRow) {
    return this._resolveLiveCopy(artifact, versionRow)?.bytes ?? null;
  }

  /**
   * 单份成果的可用性（02/04 文件丢失降级）：当前版快照 → 会话活副本（哈希一致）→
   * 上一版快照。校验完成后同步回写缓存状态（BUG-13），全不可用时标为 missing，首页与项目页隐藏该项。
   */
  inspectAvailability(artifactOrId) {
    const artifact = typeof artifactOrId === "string" ? this.store.getArtifact(artifactOrId) : artifactOrId;
    if (!artifact) return null;
    const recordState = (res) => {
      try {
        const state = !res.available ? "missing" : (res.fallback ? "fallback" : "available");
        this.store.updateArtifactAvailability?.(artifact.artifact_id, {
          state,
          version: res.version,
          storage: res.storage,
        });
      } catch {
        /* 缓存写回失败不影响校验结果 */
      }
      return res;
    };
    const versions = this.store.listArtifactVersions(artifact.artifact_id);
    if (!versions.length) {
      return recordState({ artifact_id: artifact.artifact_id, available: false, version: null, storage: null, fallback: false });
    }
    const current = versions.find((v) => v.version === artifact.current_version) || versions.at(-1);
    if (this.snapshotReadable(current)) {
      return recordState({ artifact_id: artifact.artifact_id, available: true, version: current.version, storage: "snapshot", fallback: false });
    }
    if (this.readLiveBytes(artifact, current)) {
      return recordState({ artifact_id: artifact.artifact_id, available: true, version: current.version, storage: "live", fallback: false });
    }
    for (let i = versions.length - 1; i >= 0; i -= 1) {
      if (versions[i].version === current.version) continue;
      if (this.snapshotReadable(versions[i])) {
        return recordState({ artifact_id: artifact.artifact_id, available: true, version: versions[i].version, storage: "snapshot", fallback: true });
      }
    }
    return recordState({ artifact_id: artifact.artifact_id, available: false, version: null, storage: null, fallback: false });
  }

  /** 从已持久化缓存列构造免读盘的可用性摘要（供首页与分页列表使用，BUG-13）。 */
  _cachedAvailabilityOf(artifact) {
    const st = artifact.availability_state || "unknown";
    if (st === "missing") {
      return { artifact_id: artifact.artifact_id, available: false, version: null, storage: null, fallback: false };
    }
    const ver = artifact.available_version || artifact.current_version || null;
    const storage = artifact.available_storage || "snapshot";
    return {
      artifact_id: artifact.artifact_id,
      available: ver !== null && ver > 0,
      version: ver,
      storage,
      fallback: st === "fallback",
    };
  }

  /**
   * 有界后台可用性巡检（BUG-13）：按批检查最多 `limit` 条活跃成果并更新数据库状态，
   * 使磁盘缺失/老库 unknown 状态在后台逐步收敛而不阻塞首页请求。
   */
  sweepAvailability({ limit = 20 } = {}) {
    if (typeof this.store.listArtifactsForAvailabilitySweep !== "function") return { checked: 0, missing: 0 };
    const rows = this.store.listArtifactsForAvailabilitySweep({ limit });
    let missing = 0;
    for (const row of rows) {
      const res = this.inspectAvailability(row);
      if (res && !res.available) missing += 1;
    }
    return { checked: rows.length, missing };
  }

  /** 给 API 的成果元数据（不读文件内容）。availability 缺省时现查；已 JOIN 的名称直接复用避免 N+1。 */
  describeArtifact(artifact, availability = undefined) {
    const avail = availability === undefined ? this.inspectAvailability(artifact) : availability;
    let sessionTitle = artifact.session_title;
    let projectName = artifact.project_name;
    if (sessionTitle === undefined) {
      try {
        sessionTitle = this.store.getHarnessSession?.(artifact.session_id)?.title || "";
      } catch {
        sessionTitle = "";
      }
    }
    if (artifact.project_id && projectName === undefined) {
      try {
        projectName = this.store.getProject?.(artifact.project_id)?.name ?? undefined;
      } catch {
        projectName = undefined;
      }
    }
    return {
      artifact_id: artifact.artifact_id,
      project_id: artifact.project_id || null,
      project_name: projectName,
      session_id: artifact.session_id,
      session_title: sessionTitle || "",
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
   * 产物首页（02/04 + BUG-13 优化）：
   * 走 SQL 聚合与窗口函数只查各项目总数与最近 N 份元数据（2 条 SQL，零版本历史全扫、零同步读盘）；
   * 文件缺失由按需预览与有界巡检收敛为 availability_state='missing' 并由 SQL 直接隐藏。
   */
  homeView({ latestPerProject = 3 } = {}) {
    if (typeof this.store.queryArtifactsHome === "function") {
      const { groupRows, topRows } = this.store.queryArtifactsHome({ latestPerProject });
      const groupsById = new Map();
      const groups = [];
      let unassignedCount = 0;
      let unassignedAvailable = 0;
      for (const row of groupRows) {
        const total = Number(row.total || 0);
        const availTotal = Number(row.available_total || 0);
        if (!row.project_id) {
          unassignedCount += total;
          unassignedAvailable += availTotal;
          continue;
        }
        if (availTotal <= 0) continue;
        const g = {
          project_id: row.project_id,
          project_name: row.project_name || row.project_id,
          total: availTotal,
          latest: [],
        };
        groups.push(g);
        groupsById.set(row.project_id, g);
      }
      for (const art of topRows) {
        const g = groupsById.get(art.project_id);
        if (!g || g.latest.length >= latestPerProject) continue;
        g.latest.push(this.describeArtifact(art, this._cachedAvailabilityOf(art)));
      }
      return { groups, unassigned_count: unassignedCount, unassigned_available: unassignedAvailable };
    }

    // 兼容未实现聚合查询的自定义/Mock store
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
   * 项目分页（02/01 + BUG-13 优化）：SQL 侧完成名称/类型筛选与 LIMIT/OFFSET 分页（零模型调用、零全历史读盘）。
   */
  projectView({ projectId, offset = 0, limit = 50, q = "", type = "" } = {}) {
    const project = this.store.getProject?.(projectId) || null;
    if (!project) return { ok: false, code: 404, reason: "找不到指定的项目" };
    if (typeof this.store.queryProjectArtifacts === "function") {
      const res = this.store.queryProjectArtifacts({ projectId, offset, limit, q, type });
      return {
        ok: true,
        project,
        total: res.total,
        offset: res.offset,
        limit: res.limit,
        has_more: res.offset + res.limit < res.total,
        artifacts: res.rows.map((art) => this.describeArtifact(art, this._cachedAvailabilityOf(art))),
      };
    }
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
   * 预览读取（零模型调用）：默认读可用版本（丢失或损坏时回落上一版并带明确提示），
   * 指定 version 时严格读该版本（快照验真 → 同版本活副本验真；绝不静默返回其他版本）。
   */
  previewArtifact({ artifactId, version } = {}) {
    const artifact = this.store.getArtifact(artifactId);
    if (!artifact) return { ok: false, code: 404, reason: `找不到成果 ${artifactId}` };
    const availability = this.inspectAvailability(artifact);
    let row;
    let storage;
    let bytes = null;
    let liveAbs = null;
    let fallback = false;
    let notice = "";
    if (version !== undefined && version !== null && version !== "") {
      row = this.store.getArtifactVersion(artifact.artifact_id, Number(version));
      if (!row) return { ok: false, code: 404, reason: `版本 v${version} 不存在`, artifact: this.describeArtifact(artifact, availability) };
      const snapCheck = this.verifySnapshotBytes(row);
      if (snapCheck.ok) {
        storage = "snapshot";
        bytes = snapCheck.bytes;
      } else {
        const live = this._resolveLiveCopy(artifact, row);
        if (live) {
          storage = "live";
          bytes = live.bytes;
          liveAbs = live.abs;
        } else {
          const isCorrupt = snapCheck.reason === "corrupted";
          return {
            ok: false,
            code: isCorrupt ? 422 : 410,
            reason: isCorrupt ? `版本 v${version} 的快照已损坏（内容校验失败），无法预览` : `版本 v${version} 的文件已丢失，无法预览`,
            artifact: this.describeArtifact(artifact, availability),
          };
        }
      }
    } else {
      if (!availability.available) {
        return {
          ok: false,
          code: 410,
          reason: "成果的所有版本文件都已丢失或损坏；原会话仍保留重新关联入口",
          artifact: this.describeArtifact(artifact, availability),
        };
      }
      row = this.store.getArtifactVersion(artifact.artifact_id, availability.version);
      storage = availability.storage;
      fallback = Boolean(availability.fallback);
      if (fallback) notice = `当前版文件丢失或已损坏，已显示可用的上一版 v${row.version}`;
      if (storage === "live") {
        const live = this._resolveLiveCopy(artifact, row);
        bytes = live?.bytes ?? null;
        liveAbs = live?.abs ?? null;
      } else {
        const snapCheck = this.verifySnapshotBytes(row);
        bytes = snapCheck.ok ? snapCheck.bytes : null;
      }
    }
    if (!bytes || !bytes.length) {
      return { ok: false, code: 410, reason: "版本文件校验或读取失败", artifact: this.describeArtifact(artifact, availability) };
    }
    return {
      ok: true,
      artifact: this.describeArtifact(artifact, availability),
      version: row,
      bytes,
      storage,
      liveAbs,
      fallback,
      notice,
    };
  }

  /** 预览/缩略图的原始字节来源（inline 下载与缩略图回填用，已通过完整哈希校验）。 */
  artifactFileSource({ artifactId, version } = {}) {
    const result = this.previewArtifact({ artifactId, version });
    if (!result.ok) return result;
    const abs = result.storage === "live"
      ? (result.liveAbs || null)
      : this.snapshotAbs(result.version.storage_path);
    return { ...result, abs };
  }

  /* ------------------------------------------------------------- 会话删除处置（BUG-10） */

  /** 删会话前盘点：返回该会话关联的活跃项目产物与未归属产物清单，供客户端决定 detach/delete。 */
  deletePreview(sessionId) {
    const all = this.store.listArtifacts({ sessionId, includeRemoved: true });
    const active = all.filter((a) => a.status === "active");
    const projectBound = active.filter((a) => Boolean(a.project_id));
    const unassigned = active.filter((a) => !a.project_id);
    return {
      session_id: String(sessionId),
      total: all.length,
      active_count: active.length,
      project_bound_count: projectBound.length,
      unassigned_count: unassigned.length,
      artifacts: active.map((a) => this.describeArtifact(a)),
    };
  }

  /**
   * 删会话前独立副本固化（detach 模式）：确保所有仍可从活副本恢复的产物版本
   * 在删除会话文件前已写入并通过 SHA-256 验真到独立快照目录；若拷贝写入失败立即报错中止删除。
   */
  materializeIndependentSnapshots(sessionId) {
    const artifacts = this.store.listArtifacts({ sessionId, includeRemoved: true });
    let materialized = 0;
    for (const artifact of artifacts) {
      const versions = this.store.listArtifactVersions(artifact.artifact_id);
      for (const ver of versions) {
        if (this.verifySnapshotBytes(ver).ok) continue;
        const live = this._resolveLiveCopy(artifact, ver);
        if (!live) continue;
        const ext = path.extname(ver.path || artifact.path || "") || "";
        // writeSnapshot 内部完成原子写盘 + 字节长度与 SHA-256 校验，失败直接抛错阻止删会话。
        const snap = this.writeSnapshot({
          artifactId: artifact.artifact_id,
          version: ver.version,
          bytes: live.bytes,
          ext,
        });
        if (ver.storage_path !== snap.rel) {
          this.store.prepare("UPDATE artifact_versions SET storage_path = ? WHERE artifact_id = ? AND version = ?")
            .run(snap.rel, artifact.artifact_id, ver.version);
        }
        materialized += 1;
      }
    }
    return { ok: true, materialized, count: artifacts.length };
  }

  /**
   * 级联彻底删除某会话名下的全部产物与独立快照（delete 模式）：
   * 仅删除该 session_id 独占的产物行与 <artifactsRoot>/<artifact_id> 目录，绝不触碰其他会话或用户项目目录。
   */
  deleteSessionArtifacts(sessionId) {
    const ids = this.store.deleteArtifactsForSession(sessionId);
    return this.deleteSnapshotDirectories(ids);
  }

  deleteSnapshotDirectories(ids) {
    for (const aid of ids) {
      const dir = this.snapshotAbs(aid);
      try {
        if (fs.existsSync(dir)) fs.rmSync(dir, { recursive: true, force: true });
      } catch (err) {
        log.warn("delete artifact snapshot dir failed:", aid, err?.message || err);
      }
    }
    return { ok: true, deleted_artifacts: ids.length, artifact_ids: ids };
  }

  /* ------------------------------------------------------------- 快照写入 */

  /**
   * Each transaction owns the bytes it prepares. Keep the usual vN name if
   * unclaimed, otherwise use a private contender name. No attempt may replace
   * or clean another attempt's file, even on a stale version or duplicate event.
   * The transaction publishes the resulting storage_path only after verification.
   */
  writeSnapshot({ artifactId, version, bytes, ext = "" }) {
    if (!bytes?.length) throw new Error("snapshot bytes are required");
    const dir = this.snapshotAbs(artifactId);
    fs.mkdirSync(dir, { recursive: true });
    const stem = "v" + Number(version);
    const claimed = this.store.getArtifactVersion?.(artifactId, Number(version));
    let name = claimed ? stem + "-" + crypto.randomUUID() + ext : stem + ext;
    let abs, fd;
    for (;;) {
      abs = this.snapshotAbs(path.join(artifactId, name));
      try { fd = fs.openSync(abs, "wx"); break; }
      catch (e) {
        if (e.code !== "EEXIST") throw e;
        name = stem + "-" + crypto.randomUUID() + ext;
      }
    }
    try {
      try { fs.writeFileSync(fd, bytes); }
      finally { fs.closeSync(fd); }
      const verified = fs.readFileSync(abs);
      if (verified.length !== bytes.length || sha256(verified) !== sha256(bytes)) {
        throw new Error("snapshot verification failed: " + name);
      }
      return { abs, rel: toPosix(path.join(artifactId, name)) };
    } catch (e) {
      this.deleteSnapshotQuiet(abs);
      throw e;
    }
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
