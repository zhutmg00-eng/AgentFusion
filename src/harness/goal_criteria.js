import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { CONTRACT_STATUS, GOAL_CRITERION_STATUS, GOAL_EVIDENCE_KINDS } from "../kernel/contracts.js";

/**
 * AF04: Main-session Goal acceptance checklist & verifiable evidence engine.
 *
 * Reuses `CONTRACT_STATUS` (`draft` | `agreed` | `superseded`) and
 * `SprintCriterion`-aligned item fields from `src/kernel/contracts.js`,
 * applying deterministic grading semantics (mirroring `sprint/grading.js`):
 * - A criterion only counts as `passed` when it has >= 1 valid, non-stale evidence item.
 * - Stale/expired evidence (newer artifact version, workspace mutation after test run,
 *   modified source file, or explicit revalidation) downgrades passed -> pending + stale.
 * - While combined `/plan` is awaiting approval (`planning === true`), criteria remain
 *   in `draft` mode and cannot be marked passed.
 */

const VALID_STATUSES = new Set(Object.values(GOAL_CRITERION_STATUS));
const VALID_EVIDENCE_KINDS = new Set(Object.values(GOAL_EVIDENCE_KINDS));
export const MAX_GOAL_CRITERIA = 30;
export const MAX_EVIDENCE_PER_CRITERION = 10;

function goalError(message, status = 400, extra = {}) {
  return Object.assign(new Error(message), { status, ...extra });
}

function makeId(prefix) {
  return `${prefix}_${crypto.randomBytes(4).toString("hex")}`;
}

/** 来源证据文件的大小上限：超过即记为无法校验，不读取内容。 */
export const MAX_GOAL_EVIDENCE_FILE_BYTES = 8 * 1024 * 1024;
const TOO_LARGE = Symbol("too_large");

function tooLargeReason(relPath) {
  return `来源文件过大（超过 ${Math.round(MAX_GOAL_EVIDENCE_FILE_BYTES / 1024 / 1024)} MB，${relPath}），无法校验`;
}

/** 分块计算摘要；超过上限返回 TOO_LARGE（不整读进内存）。 */
function sha256File(absPath) {
  const fd = fs.openSync(absPath, "r");
  try {
    const stat = fs.fstatSync(fd);
    if (!stat.isFile()) throw new Error("not a regular file");
    if (stat.size > MAX_GOAL_EVIDENCE_FILE_BYTES) return TOO_LARGE;
    const hash = crypto.createHash("sha256");
    const chunk = Buffer.alloc(Math.min(1024 * 1024, MAX_GOAL_EVIDENCE_FILE_BYTES + 1));
    let total = 0;
    for (;;) {
      const n = fs.readSync(fd, chunk, 0, chunk.length, null);
      if (!n) break;
      total += n;
      if (total > MAX_GOAL_EVIDENCE_FILE_BYTES) return TOO_LARGE;
      hash.update(chunk.subarray(0, n));
    }
    return hash.digest("hex");
  } finally {
    fs.closeSync(fd);
  }
}

function safeResolveInside(rootDir, relPath) {
  if (!rootDir || !relPath) return null;
  const rel = String(relPath).trim().replace(/\\/g, "/").replace(/^\/+/, "");
  if (!rel || rel.split("/").includes("..") || path.isAbsolute(rel)) return null;
  try {
    const realRoot = fs.realpathSync.native(path.resolve(rootDir));
    const candidate = path.resolve(realRoot, rel);
    if (!fs.existsSync(candidate)) return { missing: true, abs: candidate };
    const realCandidate = fs.realpathSync.native(candidate);
    const diff = path.relative(realRoot, realCandidate);
    if (diff === ".." || diff.startsWith(".." + path.sep) || path.isAbsolute(diff)) return null;
    return { missing: false, abs: realCandidate };
  } catch {
    return null;
  }
}

/**
 * Normalize one incoming evidence record.
 */
export function normalizeEvidence(raw, { workspaceRevision = 0, turnId = null, projectRoot = null, store = null, now = Date.now() } = {}) {
  if (!raw || typeof raw !== "object") {
    throw goalError("证据项必须是对象", 400, { code: "INVALID_EVIDENCE" });
  }
  const kind = String(raw.kind || "").trim().toLowerCase();
  if (!VALID_EVIDENCE_KINDS.has(kind)) {
    throw goalError("证据类型须为 test_result、artifact_version 或 source", 400, { code: "INVALID_EVIDENCE_KIND" });
  }
  const summary = String(raw.summary ?? "").trim().slice(0, 500);
  const id = typeof raw.id === "string" && raw.id.trim() ? raw.id.trim().slice(0, 64) : makeId("ev");
  const capturedAt = Number(raw.captured_at) > 0 ? Number(raw.captured_at) : now;
  const expiresAt = raw.expires_at !== undefined && raw.expires_at !== null && raw.expires_at !== ""
    ? Number(raw.expires_at)
    : null;

  if (kind === GOAL_EVIDENCE_KINDS.TEST_RESULT) {
    const command = String(raw.command ?? "").trim().slice(0, 300);
    const outputExcerpt = String(raw.output_excerpt ?? "").trim().slice(0, 1200);
    const exitCode = raw.exit_code !== undefined && raw.exit_code !== null && raw.exit_code !== ""
      ? Number(raw.exit_code)
      : 0;
    if (!summary && !command && !outputExcerpt) {
      throw goalError("test_result 证据需要提供 summary、command 或 output_excerpt", 400, { code: "INVALID_EVIDENCE" });
    }
    return {
      id,
      kind,
      summary: summary || (command ? `命令 ${command} 退出码 ${exitCode}` : "测试验证结果"),
      command: command || null,
      exit_code: Number.isFinite(exitCode) ? exitCode : null,
      output_excerpt: outputExcerpt || null,
      workspace_revision: raw.workspace_revision !== undefined && raw.workspace_revision !== null
        ? Number(raw.workspace_revision)
        : Number(workspaceRevision || 0),
      captured_at: capturedAt,
      turn_id: raw.turn_id || turnId || null,
      ...(Number.isFinite(expiresAt) ? { expires_at: expiresAt } : {}),
    };
  }

  if (kind === GOAL_EVIDENCE_KINDS.ARTIFACT_VERSION) {
    const artifactId = String(raw.artifact_id ?? "").trim();
    const version = Number(raw.version);
    if (!artifactId || !Number.isInteger(version) || version < 1) {
      throw goalError("artifact_version 证据需要有效的 artifact_id 和正整数 version", 400, { code: "INVALID_EVIDENCE" });
    }
    let contentHash = typeof raw.content_hash === "string" && raw.content_hash.trim() ? raw.content_hash.trim() : null;
    let title = typeof raw.title === "string" && raw.title.trim() ? raw.title.trim() : null;
    if (store?.getArtifact && store?.getArtifactVersion) {
      const art = store.getArtifact(artifactId);
      const ver = store.getArtifactVersion(artifactId, version);
      if (!art || !ver) {
        throw goalError(`证据引用的产物版本不存在：${artifactId} v${version}`, 400, { code: "EVIDENCE_ARTIFACT_NOT_FOUND" });
      }
      if (!contentHash) contentHash = ver.content_hash || null;
      if (!title) title = art.title || ver.path || artifactId;
    }
    return {
      id,
      kind,
      artifact_id: artifactId,
      version,
      content_hash: contentHash,
      title: title || artifactId,
      summary: summary || `${title || artifactId} v${version}`,
      captured_at: capturedAt,
      turn_id: raw.turn_id || turnId || null,
      ...(Number.isFinite(expiresAt) ? { expires_at: expiresAt } : {}),
    };
  }

  // kind === "source"
  const srcPath = typeof raw.path === "string" && raw.path.trim() ? raw.path.trim().replace(/\\/g, "/") : null;
  const srcUrl = typeof raw.url === "string" && raw.url.trim() ? raw.url.trim() : null;
  const lineRange = typeof raw.line_range === "string" && raw.line_range.trim() ? raw.line_range.trim() : null;
  if (!srcPath && !srcUrl && !summary) {
    throw goalError("source 证据需要提供 path、url 或 summary", 400, { code: "INVALID_EVIDENCE" });
  }
  let contentHash = typeof raw.content_hash === "string" && raw.content_hash.trim() ? raw.content_hash.trim() : null;
  let unverifiable = null;
  if (!contentHash && srcPath && projectRoot) {
    const resolved = safeResolveInside(projectRoot, srcPath);
    if (resolved && !resolved.missing) {
      try {
        const h = sha256File(resolved.abs);
        if (h === TOO_LARGE) unverifiable = tooLargeReason(srcPath);
        else contentHash = h;
      } catch { /* ignore */ }
    }
  }
  return {
    id,
    kind,
    path: srcPath,
    url: srcUrl,
    line_range: lineRange,
    content_hash: contentHash,
    ...(unverifiable ? { unverifiable_reason: unverifiable } : {}),
    summary: summary || srcPath || srcUrl || "来源核对",
    captured_at: capturedAt,
    turn_id: raw.turn_id || turnId || null,
    ...(Number.isFinite(expiresAt) ? { expires_at: expiresAt } : {}),
  };
}

/**
 * Normalize a list of criteria (reusing `SprintCriterion` fields: id, description,
 * threshold, weight, source + Goal status/reason/evidence).
 */
export function normalizeCriteriaList(rawList, { existing = [], planning = false, workspaceRevision = 0, turnId = null, projectRoot = null, store = null, now = Date.now() } = {}) {
  if (!Array.isArray(rawList)) {
    throw goalError("criteria 必须是数组", 400, { code: "INVALID_CRITERIA" });
  }
  if (rawList.length > MAX_GOAL_CRITERIA) {
    throw goalError(`验收标准最多 ${MAX_GOAL_CRITERIA} 条`, 400, { code: "TOO_MANY_CRITERIA" });
  }

  const prevById = new Map((existing || []).map((c) => [String(c.id), c]));
  const seenIds = new Set();
  const out = [];

  for (let i = 0; i < rawList.length; i += 1) {
    const raw = rawList[i];
    const obj = typeof raw === "string" ? { description: raw } : raw;
    if (!obj || typeof obj !== "object") {
      throw goalError(`第 ${i + 1} 条验收标准格式无效`, 400, { code: "INVALID_CRITERIA" });
    }
    const description = String(obj.description ?? obj.title ?? "").trim().slice(0, 400);
    if (!description) {
      throw goalError(`第 ${i + 1} 条验收标准描述不能为空`, 400, { code: "INVALID_CRITERIA" });
    }
    let id = typeof obj.id === "string" && obj.id.trim() ? obj.id.trim().slice(0, 64) : `c${i + 1}`;
    while (seenIds.has(id)) id = `${id}_${i + 1}`;
    seenIds.add(id);

    const prev = prevById.get(id) || null;
    const requestedStatus = obj.status !== undefined
      ? String(obj.status).trim().toLowerCase()
      : (prev?.status || GOAL_CRITERION_STATUS.PENDING);
    if (!VALID_STATUSES.has(requestedStatus)) {
      throw goalError(`验收标准状态无效（须为 pending / passed / failed / blocked）：${requestedStatus}`, 400, { code: "INVALID_STATUS" });
    }
    if (planning && requestedStatus === GOAL_CRITERION_STATUS.PASSED) {
      throw goalError("计划批准前仅允许拟定验收标准，不能标记为已通过。", 409, { code: "PLAN_APPROVAL_REQUIRED" });
    }

    const descriptionChanged = prev && prev.description !== description;
    const rawEvidence = obj.evidence !== undefined
      ? (Array.isArray(obj.evidence) ? obj.evidence : [])
      : (descriptionChanged ? [] : (prev?.evidence || []));
    if (rawEvidence.length > MAX_EVIDENCE_PER_CRITERION) {
      throw goalError(`单条标准最多附带 ${MAX_EVIDENCE_PER_CRITERION} 条证据`, 400, { code: "TOO_MANY_EVIDENCE" });
    }
    const evidence = planning
      ? []
      : rawEvidence.map((ev) => normalizeEvidence(ev, { workspaceRevision, turnId, projectRoot, store, now }));

    const status = planning
      ? GOAL_CRITERION_STATUS.PENDING
      : (descriptionChanged && obj.status === undefined ? GOAL_CRITERION_STATUS.PENDING : requestedStatus);

    const source = obj.source === "user" || obj.source === "planner" || obj.source === "agent"
      ? obj.source
      : (prev?.source || "agent");

    out.push({
      id,
      description,
      threshold: Number.isFinite(Number(obj.threshold)) ? Number(obj.threshold) : (prev?.threshold ?? 100),
      weight: Number.isFinite(Number(obj.weight)) ? Number(obj.weight) : (prev?.weight ?? 1),
      source,
      status,
      reason: String(obj.reason ?? (descriptionChanged ? "" : prev?.reason) ?? "").trim().slice(0, 400),
      evidence,
      manual_stale: planning ? false : Boolean(obj.manual_stale === true || (!descriptionChanged && obj.status === undefined && prev?.manual_stale === true)),
      stale_reason: String(obj.stale_reason ?? (prev?.stale_reason || "")).trim().slice(0, 300),
      verified_at: status === GOAL_CRITERION_STATUS.PASSED && evidence.length ? now : (prev?.verified_at ?? null),
      updated_at: now,
    });
  }

  return out;
}

/**
 * Evaluate a single evidence item's live validity & staleness against store/disk/revision.
 */
export function evaluateEvidenceItem(ev, { store = null, projectRoot = null, workspaceRevision = 0, now = Date.now() } = {}) {
  let stale = Boolean(ev.invalidated_at);
  let staleReason = ev.stale_reason || (stale ? "已标记过期，需重新验证" : "");
  let validForPass = true;
  let unverifiable = false;

  if (!stale && Number.isFinite(Number(ev.expires_at)) && Number(ev.expires_at) <= now) {
    stale = true;
    staleReason = "证据已超过有效期，需重新验证";
  }

  if (ev.kind === GOAL_EVIDENCE_KINDS.TEST_RESULT) {
    if (ev.exit_code !== null && ev.exit_code !== undefined && Number(ev.exit_code) !== 0) {
      validForPass = false;
    }
    if (!stale && ev.workspace_revision !== null && ev.workspace_revision !== undefined && Number(ev.workspace_revision) < Number(workspaceRevision || 0)) {
      stale = true;
      staleReason = "测试验证后项目已发生变更，需重新验证";
    }
  } else if (ev.kind === GOAL_EVIDENCE_KINDS.ARTIFACT_VERSION) {
    if (store?.getArtifact && store?.getArtifactVersion) {
      const art = store.getArtifact(ev.artifact_id);
      const ver = store.getArtifactVersion(ev.artifact_id, Number(ev.version));
      if (!art || art.status !== "active" || !ver) {
        stale = true;
        staleReason = `产物 ${ev.title || ev.artifact_id} v${ev.version} 已移除或不可用，需重新验证`;
      } else if (Number(art.current_version) !== Number(ev.version)) {
        stale = true;
        staleReason = `产物 ${art.title || ev.artifact_id} 已更新至 v${art.current_version}，原 v${ev.version} 证据已过期，需重新验证`;
      } else if (ev.content_hash && ver.content_hash && ev.content_hash !== ver.content_hash) {
        stale = true;
        staleReason = `产物 ${art.title || ev.artifact_id} 内容摘要已变化，需重新验证`;
      }
    }
  } else if (ev.kind === GOAL_EVIDENCE_KINDS.SOURCE) {
    if (!stale && ev.path && !ev.content_hash && ev.unverifiable_reason) {
      // 采集时没有得到摘要，文件后来缩小也不能证明当时的内容。
      stale = true;
      unverifiable = true;
      staleReason = ev.unverifiable_reason;
    }
    if (!stale && ev.path && projectRoot && !ev.content_hash) {
      // 未记录摘要的来源：文件超限时同样无法校验，不能算作有效证据。
      const resolved = safeResolveInside(projectRoot, ev.path);
      let tooLarge = false;
      if (resolved?.abs && !resolved.missing) {
        try { tooLarge = fs.statSync(resolved.abs).size > MAX_GOAL_EVIDENCE_FILE_BYTES; } catch { /* keep */ }
      }
      if (tooLarge) {
        stale = true;
        unverifiable = true;
        staleReason = tooLargeReason(ev.path);
      }
    }
    if (!stale && ev.path && ev.content_hash && projectRoot) {
      const resolved = safeResolveInside(projectRoot, ev.path);
      if (resolved?.missing) {
        stale = true;
        staleReason = `来源文件已删除（${ev.path}），需重新验证`;
      } else if (resolved?.abs) {
        try {
          const curHash = sha256File(resolved.abs);
          if (curHash === TOO_LARGE) {
            stale = true;
            unverifiable = true;
            staleReason = tooLargeReason(ev.path);
          } else if (curHash !== ev.content_hash) {
            stale = true;
            staleReason = `来源文件已变更（${ev.path}），需重新验证`;
          }
        } catch { /* keep current state */ }
      }
    }
  }

  return {
    ...ev,
    stale,
    stale_reason: stale ? staleReason : "",
    ...(unverifiable ? { unverifiable: true } : {}),
    valid_for_pass: validForPass && !stale,
  };
}

/**
 * Deterministic live evaluation of a main-session Goal checklist.
 * Never trusts a bare `passed` status without >= 1 valid, non-stale evidence item.
 */
export function evaluateGoalChecklist(checklist, { store = null, projectRoot = null, planning = false, now = Date.now() } = {}) {
  const base = checklist && typeof checklist === "object"
    ? checklist
    : {
        contract_status: planning ? CONTRACT_STATUS.DRAFT : CONTRACT_STATUS.AGREED,
        plan_artifact_id: null,
        plan_version: null,
        workspace_revision: 0,
        criteria: [],
        updated_at: now,
      };
  const workspaceRevision = Number(base.workspace_revision) || 0;
  const rawCriteria = Array.isArray(base.criteria) ? base.criteria : [];

  let passed = 0;
  let failed = 0;
  let blocked = 0;
  let pending = 0;
  let staleCount = 0;

  const items = rawCriteria.map((item) => {
    const evaluatedEvidence = (Array.isArray(item.evidence) ? item.evidence : [])
      .map((ev) => evaluateEvidenceItem(ev, { store, projectRoot, workspaceRevision, now }));
    const validPassEvidence = evaluatedEvidence.filter((e) => e.valid_for_pass);
    const staleEvidence = evaluatedEvidence.filter((e) => e.stale);

    let effectiveStatus = VALID_STATUSES.has(item.status) ? item.status : GOAL_CRITERION_STATUS.PENDING;
    let isStale = Boolean(item.manual_stale);
    let reason = String(item.reason || "").trim();

    if (planning) {
      effectiveStatus = GOAL_CRITERION_STATUS.PENDING;
      isStale = false;
      if (!reason) reason = "计划批准前仅拟定标准";
    } else if (item.manual_stale) {
      effectiveStatus = GOAL_CRITERION_STATUS.PENDING;
      isStale = true;
      reason = item.stale_reason || reason || "证据已标记过期，需重新验证";
    } else if (effectiveStatus === GOAL_CRITERION_STATUS.PASSED) {
      if (validPassEvidence.length > 0) {
        effectiveStatus = GOAL_CRITERION_STATUS.PASSED;
        isStale = false;
      } else if (staleEvidence.length > 0) {
        effectiveStatus = GOAL_CRITERION_STATUS.PENDING;
        isStale = true;
        reason = staleEvidence[0].stale_reason || "验收证据已过期，需重新验证";
      } else {
        effectiveStatus = GOAL_CRITERION_STATUS.PENDING;
        isStale = false;
        reason = reason || (evaluatedEvidence.length > 0
          ? "附带的证据未达通过条件（如测试退出码非 0），待重新验证"
          : "缺少有效验收证据，待验证");
      }
    } else if (effectiveStatus === GOAL_CRITERION_STATUS.FAILED && !reason) {
      reason = "验证未通过";
    } else if (effectiveStatus === GOAL_CRITERION_STATUS.BLOCKED && !reason) {
      reason = "存在阻塞项，待处理";
    } else if (effectiveStatus === GOAL_CRITERION_STATUS.PENDING && !reason) {
      reason = staleEvidence.length > 0
        ? (staleEvidence[0].stale_reason || "证据已过期，需重新验证")
        : "尚未提供验收证据";
      if (staleEvidence.length > 0) isStale = true;
    }

    if (effectiveStatus === GOAL_CRITERION_STATUS.PASSED) passed += 1;
    else if (effectiveStatus === GOAL_CRITERION_STATUS.FAILED) failed += 1;
    else if (effectiveStatus === GOAL_CRITERION_STATUS.BLOCKED) blocked += 1;
    else pending += 1;
    if (isStale) staleCount += 1;

    return {
      id: item.id,
      description: item.description,
      threshold: item.threshold ?? 100,
      weight: item.weight ?? 1,
      source: item.source || "agent",
      declared_status: item.status || GOAL_CRITERION_STATUS.PENDING,
      status: effectiveStatus,
      stale: isStale,
      reason,
      evidence: evaluatedEvidence,
      valid_evidence_count: validPassEvidence.length,
      verified_at: effectiveStatus === GOAL_CRITERION_STATUS.PASSED ? (item.verified_at || now) : null,
      updated_at: item.updated_at || now,
    };
  });

  const total = items.length;
  const contractStatus = planning
    ? CONTRACT_STATUS.DRAFT
    : (base.contract_status || CONTRACT_STATUS.AGREED);

  return {
    contract_status: contractStatus,
    plan_draft_only: Boolean(planning),
    plan_artifact_id: base.plan_artifact_id || null,
    plan_version: base.plan_version ?? null,
    workspace_revision: workspaceRevision,
    total,
    passed,
    failed,
    blocked,
    pending,
    stale: staleCount,
    label: total > 0 ? `${passed}/${total}` : "0/0",
    all_passed: total > 0 && passed === total && !planning,
    items,
    updated_at: base.updated_at || now,
  };
}

/**
 * Adapter from existing subtask/SprintHarness contract + evaluation structures
 * (`src/kernel/mission/store.js` & `src/kernel/contracts.js`) into main-session
 * `GoalCriterion` items so subtask acceptance results can feed directly into Goal checklists.
 */
export function criteriaFromSprintEvaluation(contract, evaluation = null) {
  const criteria = Array.isArray(contract?.criteria) ? contract.criteria : [];
  const gradesById = new Map(
    (Array.isArray(evaluation?.grades) ? evaluation.grades : []).map((g) => [String(g.criterionId), g]),
  );
  return criteria.map((c) => {
    const grade = gradesById.get(String(c.id)) || null;
    const evidence = grade
      ? [{
          kind: GOAL_EVIDENCE_KINDS.TEST_RESULT,
          summary: `子任务评估得分 ${grade.score}/${c.threshold ?? 100}${grade.feedback ? `：${grade.feedback}` : ""}`,
          exit_code: grade.passed ? 0 : 1,
          output_excerpt: grade.feedback || "",
        }]
      : [];
    return {
      id: String(c.id),
      description: String(c.description || ""),
      threshold: c.threshold ?? 100,
      weight: c.weight ?? 1,
      source: c.source || "planner",
      status: grade ? (grade.passed ? GOAL_CRITERION_STATUS.PASSED : GOAL_CRITERION_STATUS.FAILED) : GOAL_CRITERION_STATUS.PENDING,
      reason: grade && !grade.passed ? (grade.feedback || "子任务评估未通过") : "",
      evidence,
    };
  });
}

/** Format live Goal checklist into a concise dynamic context block for the model. */
export function formatGoalChecklistForContext(evaluated) {
  if (!evaluated || !evaluated.total) return "";
  const header = evaluated.plan_draft_only
    ? `当前处于规划草稿阶段（计划未批准前只能拟定标准，不能标记通过）：共 ${evaluated.total} 条标准`
    : `当前进度 ${evaluated.passed}/${evaluated.total}${evaluated.stale ? `（${evaluated.stale} 条证据已过期需重验）` : ""}`;
  const lines = evaluated.items.map((it) => {
    const tag = it.stale ? "已过期/待重验"
      : it.status === "passed" ? "通过"
      : it.status === "failed" ? "失败"
      : it.status === "blocked" ? "阻塞"
      : "待验证";
    const detail = it.status === "passed"
      ? `（有效证据 ${it.valid_evidence_count} 条）`
      : (it.reason ? `（原因：${it.reason}）` : "");
    return `- [${it.id}] ${tag}：${it.description}${detail}`;
  });
  return `${header}\n${lines.join("\n")}`;
}
