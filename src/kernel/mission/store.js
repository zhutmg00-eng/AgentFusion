/**
 * Kernel P4 — MissionStore: the mission / crew ledger on node:sqlite.
 *
 * Contract: docs/KERNEL_P4_P5_CONTRACT.md §4.2. Six tables, all snake_case in
 * the database and camelCase in JS:
 *
 *   agent_missions      one mission per (thread, root message)
 *   agent_runs          one row per delegated task (`task_id` is UNIQUE)
 *   agent_handoffs      the packet handed to a run (+ its result summary)
 *   mission_sprints     P5 sprint records (owned by the harness, stored here)
 *   sprint_contracts    versioned acceptance criteria per sprint
 *   sprint_evaluations  per-attempt grades
 *
 * Design notes:
 *  - Every method is synchronous (`DatabaseSync`); `get*` on an unknown id
 *    returns `null` instead of throwing — "already gone" is a normal outcome.
 *  - `update*` patches ignore unknown keys and always refresh `updatedAt`.
 *  - JSON columns (`packet`, `criteria`, `negotiation_log`, `grades`) are
 *    serialised on write and parsed back on every read.
 *  - `close()` is idempotent and only closes a connection this store opened.
 *
 * @typedef {import("../contracts.js").MissionRecord} MissionRecord
 * @typedef {import("../contracts.js").RunRecord} RunRecord
 * @typedef {import("../contracts.js").HandoffRecord} HandoffRecord
 * @typedef {import("../contracts.js").HandoffPacket} HandoffPacket
 * @typedef {import("../contracts.js").SprintRecord} SprintRecord
 * @typedef {import("../contracts.js").ContractRecord} ContractRecord
 * @typedef {import("../contracts.js").EvaluationRecord} EvaluationRecord
 */
import { DatabaseSync } from "node:sqlite";
import fs from "node:fs";
import path from "node:path";
import {
  CONTRACT_STATUS,
  HANDOFF_STATUS,
  MISSION_STATUS,
  RUN_STATUS,
  SPRINT_STATUS,
  newId,
  nowIso,
} from "../contracts.js";

const SCHEMA = `
CREATE TABLE IF NOT EXISTS agent_missions(
  id TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL,
  root_message_id TEXT NOT NULL,
  title TEXT NOT NULL,
  objective TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'running',
  shared_summary TEXT,
  harness_mode TEXT,
  spec_artifact_path TEXT,
  max_iterations INTEGER,
  current_phase TEXT,
  current_sprint_id TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS agent_runs(
  id TEXT PRIMARY KEY,
  mission_id TEXT NOT NULL,
  task_id TEXT NOT NULL UNIQUE,
  agent_id TEXT NOT NULL,
  agent_name TEXT NOT NULL,
  parent_run_id TEXT,
  spawned_by_handoff_id TEXT,
  execution_mode TEXT NOT NULL,
  model TEXT,
  status TEXT NOT NULL DEFAULT 'queued',
  input_summary TEXT NOT NULL,
  output_summary TEXT,
  harness_role TEXT,
  sprint_id TEXT,
  attempt_number INTEGER,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS agent_handoffs(
  id TEXT PRIMARY KEY,
  mission_id TEXT NOT NULL,
  from_run_id TEXT,
  to_agent_id TEXT NOT NULL,
  to_agent_name TEXT NOT NULL,
  to_run_id TEXT,
  status TEXT NOT NULL DEFAULT 'created',
  packet TEXT NOT NULL,
  result_summary TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS mission_sprints(
  id TEXT PRIMARY KEY,
  mission_id TEXT NOT NULL,
  sprint_number INTEGER NOT NULL,
  title TEXT NOT NULL,
  description TEXT NOT NULL,
  agent_id TEXT,
  status TEXT NOT NULL DEFAULT 'pending',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS sprint_contracts(
  id TEXT PRIMARY KEY,
  sprint_id TEXT NOT NULL,
  version INTEGER NOT NULL DEFAULT 1,
  criteria TEXT NOT NULL,
  negotiation_log TEXT,
  status TEXT NOT NULL DEFAULT 'draft',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS sprint_evaluations(
  id TEXT PRIMARY KEY,
  sprint_id TEXT NOT NULL,
  contract_id TEXT NOT NULL,
  attempt_number INTEGER NOT NULL DEFAULT 1,
  generator_run_id TEXT,
  evaluator_run_id TEXT,
  grades TEXT NOT NULL,
  overall_passed INTEGER NOT NULL DEFAULT 0,
  feedback_summary TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agent_missions_thread_root ON agent_missions(thread_id, root_message_id);
CREATE INDEX IF NOT EXISTS idx_agent_runs_mission ON agent_runs(mission_id);
CREATE INDEX IF NOT EXISTS idx_agent_handoffs_mission ON agent_handoffs(mission_id);
CREATE INDEX IF NOT EXISTS idx_mission_sprints_mission ON mission_sprints(mission_id);
CREATE INDEX IF NOT EXISTS idx_sprint_contracts_sprint ON sprint_contracts(sprint_id);
CREATE INDEX IF NOT EXISTS idx_sprint_evaluations_sprint ON sprint_evaluations(sprint_id);
`;

/** True for `{}`-like objects (arrays, null and class instances are rejected). */
function isPlainObject(value) {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const proto = Object.getPrototypeOf(value);
  return proto === Object.prototype || proto === null;
}

/** Parse a JSON column, falling back when the stored text is unusable. */
function parseJson(text, fallback) {
  if (typeof text !== "string" || !text) return fallback;
  try {
    const value = JSON.parse(text);
    return value === null || value === undefined ? fallback : value;
  } catch {
    return fallback;
  }
}

/** Serialize a value that must survive a round-trip through a JSON column. */
function serializeJson(value, label) {
  let json;
  try {
    json = JSON.stringify(value ?? null);
  } catch (err) {
    throw new Error(`${label} 必须可 JSON 序列化：${err?.message || err}`);
  }
  if (typeof json !== "string") throw new Error(`${label} 必须可 JSON 序列化：结果不是 JSON 文本`);
  return json;
}

/** Optional text column: trimmed string or null. */
function optionalText(value) {
  if (value === undefined || value === null) return null;
  const text = String(value).trim();
  return text ? text : null;
}

/** Required text column: trimmed string (empty allowed). */
function text(value) {
  if (value === undefined || value === null) return "";
  return String(value).trim();
}

/** Optional integer column. */
function optionalInt(value) {
  if (value === undefined || value === null || value === "") return null;
  const number = Number(value);
  return Number.isFinite(number) ? Math.floor(number) : null;
}

export class MissionStore {
  /**
   * @param {Object} [options]
   * @param {string} [options.dbPath]  Path of the sqlite file (opened + owned by this store).
   * @param {import("node:sqlite").DatabaseSync} [options.db] Already-open handle (borrowed, never closed by us).
   */
  constructor(options = {}) {
    const opts = typeof options === "string" ? { dbPath: options } : options || {};
    const { dbPath, db } = opts;

    if (db) {
      /** @type {DatabaseSync} */
      this.db = db;
      this.dbPath = dbPath ? String(dbPath) : null;
      this._ownsDb = false;
    } else if (dbPath) {
      this.dbPath = String(dbPath);
      fs.mkdirSync(path.dirname(this.dbPath), { recursive: true });
      this.db = new DatabaseSync(this.dbPath);
      this.db.exec("PRAGMA journal_mode = WAL");
      this.db.exec("PRAGMA synchronous = NORMAL");
      this._ownsDb = true;
    } else {
      throw new Error("MissionStore 需要 dbPath 或已打开的 DatabaseSync（db），二者缺一不可");
    }

    /** @type {Map<string, any>} */
    this._stmts = new Map();
    this._closed = false;
    this.db.exec(SCHEMA);
  }

  /* ------------------------------------------------------------- internals */

  /** @param {string} sql */
  prepare(sql) {
    let stmt = this._stmts.get(sql);
    if (!stmt) {
      stmt = this.db.prepare(sql);
      this._stmts.set(sql, stmt);
    }
    return stmt;
  }

  /** @returns {MissionRecord|null} */
  _rowToMission(row) {
    if (!row) return null;
    return {
      id: row.id,
      threadId: row.thread_id ?? "",
      rootMessageId: row.root_message_id ?? "",
      title: row.title ?? "",
      objective: row.objective ?? "",
      status: row.status ?? MISSION_STATUS.RUNNING,
      sharedSummary: row.shared_summary ?? null,
      harnessMode: row.harness_mode ?? null,
      specArtifactPath: row.spec_artifact_path ?? null,
      maxIterations: row.max_iterations === null || row.max_iterations === undefined ? null : Number(row.max_iterations),
      currentPhase: row.current_phase ?? null,
      currentSprintId: row.current_sprint_id ?? null,
      createdAt: row.created_at,
      updatedAt: row.updated_at,
    };
  }

  /** @returns {RunRecord|null} */
  _rowToRun(row) {
    if (!row) return null;
    return {
      id: row.id,
      missionId: row.mission_id ?? "",
      taskId: row.task_id ?? "",
      agentId: row.agent_id ?? "",
      agentName: row.agent_name ?? "",
      parentRunId: row.parent_run_id ?? null,
      spawnedByHandoffId: row.spawned_by_handoff_id ?? null,
      executionMode: row.execution_mode ?? "",
      model: row.model ?? null,
      status: row.status ?? "queued",
      inputSummary: row.input_summary ?? "",
      outputSummary: row.output_summary ?? null,
      harnessRole: row.harness_role ?? null,
      sprintId: row.sprint_id ?? null,
      attemptNumber: row.attempt_number === null || row.attempt_number === undefined ? null : Number(row.attempt_number),
      createdAt: row.created_at,
      updatedAt: row.updated_at,
    };
  }

  /** @returns {HandoffRecord|null} */
  _rowToHandoff(row) {
    if (!row) return null;
    const packet = parseJson(row.packet, {});
    return {
      id: row.id,
      missionId: row.mission_id ?? "",
      fromRunId: row.from_run_id ?? null,
      toAgentId: row.to_agent_id ?? "",
      toAgentName: row.to_agent_name ?? "",
      toRunId: row.to_run_id ?? null,
      status: row.status ?? "created",
      packet: isPlainObject(packet) ? packet : {},
      resultSummary: row.result_summary ?? null,
      createdAt: row.created_at,
      updatedAt: row.updated_at,
    };
  }

  /** @returns {SprintRecord|null} */
  _rowToSprint(row) {
    if (!row) return null;
    return {
      id: row.id,
      missionId: row.mission_id ?? "",
      sprintNumber: Number(row.sprint_number ?? 0),
      title: row.title ?? "",
      description: row.description ?? "",
      agentId: row.agent_id ?? null,
      status: row.status ?? "pending",
      createdAt: row.created_at,
      updatedAt: row.updated_at,
    };
  }

  /** @returns {ContractRecord|null} */
  _rowToContract(row) {
    if (!row) return null;
    const criteria = parseJson(row.criteria, []);
    return {
      id: row.id,
      sprintId: row.sprint_id ?? "",
      version: Number(row.version ?? 1),
      criteria: Array.isArray(criteria) ? criteria : [],
      negotiationLog: parseJson(row.negotiation_log, null),
      status: row.status ?? "draft",
      createdAt: row.created_at,
      updatedAt: row.updated_at,
    };
  }

  /** @returns {EvaluationRecord|null} */
  _rowToEvaluation(row) {
    if (!row) return null;
    const grades = parseJson(row.grades, []);
    return {
      id: row.id,
      sprintId: row.sprint_id ?? "",
      contractId: row.contract_id ?? "",
      attemptNumber: Number(row.attempt_number ?? 1),
      generatorRunId: row.generator_run_id ?? null,
      evaluatorRunId: row.evaluator_run_id ?? null,
      grades: Array.isArray(grades) ? grades : [],
      overallPassed: Number(row.overall_passed ?? 0) === 1,
      feedbackSummary: row.feedback_summary ?? null,
      createdAt: row.created_at,
      updatedAt: row.updated_at,
    };
  }

  /* -------------------------------------------------------------- missions */

  /**
   * Look up (or create) the mission a delegation belongs to. An existing
   * mission keeps its title/objective — the first delegation owns them.
   *
   * @param {{ threadId?: string, rootMessageId?: string, title?: string, objective?: string }} input
   * @returns {MissionRecord}
   */
  getOrCreateAgentMission({ threadId, rootMessageId, title, objective } = {}) {
    const thread = text(threadId);
    const root = text(rootMessageId);
    const existing = this.getMissionByThreadRoot(thread, root);
    if (existing) return existing;

    const id = newId("mission");
    const ts = nowIso();
    this.prepare(
      `INSERT INTO agent_missions(
         id, thread_id, root_message_id, title, objective, status, shared_summary, harness_mode,
         spec_artifact_path, max_iterations, current_phase, current_sprint_id, created_at, updated_at)
       VALUES (?, ?, ?, ?, ?, ?, NULL, NULL, NULL, NULL, NULL, NULL, ?, ?)`,
    ).run(id, thread, root, text(title), text(objective), MISSION_STATUS.RUNNING, ts, ts);
    return this.getAgentMission(id);
  }

  /** @returns {MissionRecord|null} */
  getAgentMission(id) {
    if (!id) return null;
    return this._rowToMission(this.prepare("SELECT * FROM agent_missions WHERE id = ?").get(String(id)));
  }

  /** @returns {MissionRecord|null} */
  getMissionByThreadRoot(threadId, rootMessageId) {
    if (threadId === undefined || threadId === null || rootMessageId === undefined || rootMessageId === null) {
      return null;
    }
    return this._rowToMission(
      this.prepare(
        `SELECT * FROM agent_missions
          WHERE thread_id = ? AND root_message_id = ?
          ORDER BY created_at ASC, rowid ASC
          LIMIT 1`,
      ).get(text(threadId), text(rootMessageId)),
    );
  }

  /**
   * Patch a mission. Writable keys: `title`, `objective`, `status`,
   * `sharedSummary`, `harnessMode`, `specArtifactPath`, `maxIterations`,
   * `currentPhase`, `currentSprintId`. Unknown keys are ignored.
   *
   * @param {string} id
   * @param {Record<string, any>} [patch]
   * @returns {MissionRecord|null}
   */
  updateAgentMission(id, patch = {}) {
    const current = this.getAgentMission(id);
    if (!current) return null;
    const next = { ...current };
    const changes = isPlainObject(patch) ? patch : {};

    if (changes.title !== undefined) next.title = text(changes.title);
    if (changes.objective !== undefined) next.objective = text(changes.objective);
    if (changes.status !== undefined) next.status = text(changes.status) || MISSION_STATUS.RUNNING;
    if (changes.sharedSummary !== undefined) next.sharedSummary = optionalText(changes.sharedSummary);
    if (changes.harnessMode !== undefined) next.harnessMode = optionalText(changes.harnessMode);
    if (changes.specArtifactPath !== undefined) next.specArtifactPath = optionalText(changes.specArtifactPath);
    if (changes.maxIterations !== undefined) next.maxIterations = optionalInt(changes.maxIterations);
    if (changes.currentPhase !== undefined) next.currentPhase = optionalText(changes.currentPhase);
    if (changes.currentSprintId !== undefined) next.currentSprintId = optionalText(changes.currentSprintId);

    const ts = nowIso();
    this.prepare(
      `UPDATE agent_missions
          SET thread_id = ?, root_message_id = ?, title = ?, objective = ?, status = ?, shared_summary = ?,
              harness_mode = ?, spec_artifact_path = ?, max_iterations = ?, current_phase = ?,
              current_sprint_id = ?, updated_at = ?
        WHERE id = ?`,
    ).run(
      next.threadId ?? "",
      next.rootMessageId ?? "",
      next.title ?? "",
      next.objective ?? "",
      next.status,
      next.sharedSummary ?? null,
      next.harnessMode ?? null,
      next.specArtifactPath ?? null,
      next.maxIterations ?? null,
      next.currentPhase ?? null,
      next.currentSprintId ?? null,
      ts,
      current.id,
    );
    return this.getAgentMission(current.id);
  }

  /**
   * Missions, most recently updated first. `threadId` narrows to one thread.
   * @param {{ threadId?: string }} [filter]
   * @returns {MissionRecord[]}
   */
  listMissions({ threadId } = {}) {
    const where = [];
    const params = [];
    if (threadId !== undefined && threadId !== null) {
      where.push("thread_id = ?");
      params.push(text(threadId));
    }
    const sql = `SELECT * FROM agent_missions${where.length ? ` WHERE ${where.join(" AND ")}` : ""} ORDER BY updated_at DESC, rowid DESC`;
    return this.prepare(sql)
      .all(...params)
      .map((row) => this._rowToMission(row));
  }

  /* ------------------------------------------------------------------ runs */

  /**
   * Record one delegated task run. `taskId` is UNIQUE — the caller (crew
   * `registerTask`) looks an existing run up first and patches it instead.
   *
   * @param {Object} input
   * @param {string} input.missionId
   * @param {string} input.taskId
   * @param {string} input.agentId
   * @param {string} input.agentName
   * @param {string|null} [input.parentRunId]
   * @param {string|null} [input.spawnedByHandoffId]
   * @param {string} input.executionMode
   * @param {string|null} [input.model]
   * @param {string} [input.status]                      Default `queued`.
   * @param {string} input.inputSummary
   * @param {string|null} [input.outputSummary]
   * @param {'planner'|'generator'|'evaluator'|null} [input.harnessRole]
   * @param {string|null} [input.sprintId]
   * @param {number|null} [input.attemptNumber]
   * @returns {RunRecord}
   */
  createAgentRun({
    missionId,
    taskId,
    agentId,
    agentName,
    parentRunId = null,
    spawnedByHandoffId = null,
    executionMode,
    model = null,
    status = RUN_STATUS.QUEUED,
    inputSummary,
    outputSummary = null,
    harnessRole = null,
    sprintId = null,
    attemptNumber = null,
  } = {}) {
    const id = newId("run");
    const ts = nowIso();
    this.prepare(
      `INSERT INTO agent_runs(
         id, mission_id, task_id, agent_id, agent_name, parent_run_id, spawned_by_handoff_id,
         execution_mode, model, status, input_summary, output_summary, harness_role, sprint_id,
         attempt_number, created_at, updated_at)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
    ).run(
      id,
      text(missionId),
      text(taskId),
      text(agentId),
      text(agentName),
      optionalText(parentRunId),
      optionalText(spawnedByHandoffId),
      text(executionMode),
      optionalText(model),
      text(status) || RUN_STATUS.QUEUED,
      text(inputSummary),
      optionalText(outputSummary),
      optionalText(harnessRole),
      optionalText(sprintId),
      optionalInt(attemptNumber),
      ts,
      ts,
    );
    return this.getAgentRun(id);
  }

  /** @returns {RunRecord|null} */
  getAgentRun(id) {
    if (!id) return null;
    return this._rowToRun(this.prepare("SELECT * FROM agent_runs WHERE id = ?").get(String(id)));
  }

  /** @returns {RunRecord|null} */
  getAgentRunByTaskId(taskId) {
    if (taskId === undefined || taskId === null || taskId === "") return null;
    return this._rowToRun(this.prepare("SELECT * FROM agent_runs WHERE task_id = ?").get(text(taskId)));
  }

  /**
   * Patch a run. Writable keys: `status`, `inputSummary`, `outputSummary`,
   * `agentId`, `agentName`, `executionMode`, `model`, `harnessRole`,
   * `sprintId`, `attemptNumber`, `parentRunId`, `spawnedByHandoffId`. Unknown
   * keys are ignored. (`inputSummary` is writable because re-registering a task
   * re-queues its run with the new prompt — see crew `registerTask`.)
   *
   * @param {string} id
   * @param {Record<string, any>} [patch]
   * @returns {RunRecord|null}
   */
  updateAgentRun(id, patch = {}) {
    const current = this.getAgentRun(id);
    if (!current) return null;
    const next = { ...current };
    const changes = isPlainObject(patch) ? patch : {};

    if (changes.status !== undefined) next.status = text(changes.status) || RUN_STATUS.QUEUED;
    if (changes.inputSummary !== undefined) next.inputSummary = text(changes.inputSummary);
    if (changes.outputSummary !== undefined) next.outputSummary = optionalText(changes.outputSummary);
    if (changes.agentId !== undefined) next.agentId = text(changes.agentId);
    if (changes.agentName !== undefined) next.agentName = text(changes.agentName);
    if (changes.executionMode !== undefined) next.executionMode = text(changes.executionMode);
    if (changes.model !== undefined) next.model = optionalText(changes.model);
    if (changes.harnessRole !== undefined) next.harnessRole = optionalText(changes.harnessRole);
    if (changes.sprintId !== undefined) next.sprintId = optionalText(changes.sprintId);
    if (changes.attemptNumber !== undefined) next.attemptNumber = optionalInt(changes.attemptNumber);
    if (changes.parentRunId !== undefined) next.parentRunId = optionalText(changes.parentRunId);
    if (changes.spawnedByHandoffId !== undefined) {
      next.spawnedByHandoffId = optionalText(changes.spawnedByHandoffId);
    }

    this.prepare(
      `UPDATE agent_runs
          SET mission_id = ?, task_id = ?, agent_id = ?, agent_name = ?, parent_run_id = ?,
              spawned_by_handoff_id = ?, execution_mode = ?, model = ?, status = ?, input_summary = ?,
              output_summary = ?, harness_role = ?, sprint_id = ?, attempt_number = ?, updated_at = ?
        WHERE id = ?`,
    ).run(
      next.missionId ?? "",
      next.taskId ?? "",
      next.agentId ?? "",
      next.agentName ?? "",
      next.parentRunId ?? null,
      next.spawnedByHandoffId ?? null,
      next.executionMode ?? "",
      next.model ?? null,
      next.status,
      next.inputSummary ?? "",
      next.outputSummary ?? null,
      next.harnessRole ?? null,
      next.sprintId ?? null,
      next.attemptNumber ?? null,
      nowIso(),
      current.id,
    );
    return this.getAgentRun(current.id);
  }

  /**
   * Runs of a mission, oldest first (`created_at ASC, rowid ASC`).
   * @param {string} missionId
   * @returns {RunRecord[]}
   */
  listAgentRuns(missionId) {
    if (!missionId) return [];
    return this.prepare(
      "SELECT * FROM agent_runs WHERE mission_id = ? ORDER BY created_at ASC, rowid ASC",
    )
      .all(text(missionId))
      .map((row) => this._rowToRun(row));
  }

  /* -------------------------------------------------------------- handoffs */

  /**
   * Record the packet handed to a run.
   *
   * @param {Object} input
   * @param {string} input.missionId
   * @param {string|null} [input.fromRunId]
   * @param {string} input.toAgentId
   * @param {string} input.toAgentName
   * @param {string|null} [input.toRunId]
   * @param {string} [input.status]        Default `created`.
   * @param {import("../contracts.js").HandoffPacket|Record<string, any>} input.packet
   * @param {string|null} [input.resultSummary]
   * @returns {HandoffRecord}
   */
  createAgentHandoff({
    missionId,
    fromRunId = null,
    toAgentId,
    toAgentName,
    toRunId = null,
    status = HANDOFF_STATUS.CREATED,
    packet,
    resultSummary = null,
  } = {}) {
    const id = newId("handoff");
    const ts = nowIso();
    this.prepare(
      `INSERT INTO agent_handoffs(
         id, mission_id, from_run_id, to_agent_id, to_agent_name, to_run_id, status, packet,
         result_summary, created_at, updated_at)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
    ).run(
      id,
      text(missionId),
      optionalText(fromRunId),
      text(toAgentId),
      text(toAgentName),
      optionalText(toRunId),
      text(status) || HANDOFF_STATUS.CREATED,
      serializeJson(packet ?? {}, "packet"),
      optionalText(resultSummary),
      ts,
      ts,
    );
    return this.getAgentHandoff(id);
  }

  /** @returns {HandoffRecord|null} */
  getAgentHandoff(id) {
    if (!id) return null;
    return this._rowToHandoff(this.prepare("SELECT * FROM agent_handoffs WHERE id = ?").get(String(id)));
  }

  /**
   * Patch a handoff. Writable keys: `status`, `resultSummary`, `toRunId`,
   * `packet`. Unknown keys are ignored.
   *
   * @param {string} id
   * @param {Record<string, any>} [patch]
   * @returns {HandoffRecord|null}
   */
  updateAgentHandoff(id, patch = {}) {
    const current = this.getAgentHandoff(id);
    if (!current) return null;
    const next = { ...current };
    const changes = isPlainObject(patch) ? patch : {};

    if (changes.status !== undefined) next.status = text(changes.status) || HANDOFF_STATUS.CREATED;
    if (changes.resultSummary !== undefined) next.resultSummary = optionalText(changes.resultSummary);
    if (changes.toRunId !== undefined) next.toRunId = optionalText(changes.toRunId);
    if (changes.packet !== undefined) {
      next.packet = isPlainObject(changes.packet) ? changes.packet : {};
    }

    this.prepare(
      `UPDATE agent_handoffs
          SET mission_id = ?, from_run_id = ?, to_agent_id = ?, to_agent_name = ?, to_run_id = ?,
              status = ?, packet = ?, result_summary = ?, updated_at = ?
        WHERE id = ?`,
    ).run(
      next.missionId ?? "",
      next.fromRunId ?? null,
      next.toAgentId ?? "",
      next.toAgentName ?? "",
      next.toRunId ?? null,
      next.status,
      serializeJson(next.packet ?? {}, "packet"),
      next.resultSummary ?? null,
      nowIso(),
      current.id,
    );
    return this.getAgentHandoff(current.id);
  }

  /**
   * Handoffs of a mission, oldest first (`created_at ASC, rowid ASC`).
   * @param {string} missionId
   * @returns {HandoffRecord[]}
   */
  listAgentHandoffs(missionId) {
    if (!missionId) return [];
    return this.prepare(
      "SELECT * FROM agent_handoffs WHERE mission_id = ? ORDER BY created_at ASC, rowid ASC",
    )
      .all(text(missionId))
      .map((row) => this._rowToHandoff(row));
  }

  /* --------------------------------------------------------------- sprints */

  /**
   * @param {{ missionId: string, sprintNumber: number, title: string, description: string,
   *           agentId?: string|null, status?: string }} input
   * @returns {SprintRecord}
   */
  createMissionSprint({
    missionId,
    sprintNumber,
    title,
    description,
    agentId = null,
    status = SPRINT_STATUS.PENDING,
  } = {}) {
    const id = newId("sprint");
    const ts = nowIso();
    this.prepare(
      `INSERT INTO mission_sprints(
         id, mission_id, sprint_number, title, description, agent_id, status, created_at, updated_at)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
    ).run(
      id,
      text(missionId),
      optionalInt(sprintNumber) ?? 0,
      text(title),
      text(description),
      optionalText(agentId),
      text(status) || SPRINT_STATUS.PENDING,
      ts,
      ts,
    );
    return this.getMissionSprint(id);
  }

  /** @returns {SprintRecord|null} */
  getMissionSprint(id) {
    if (!id) return null;
    return this._rowToSprint(this.prepare("SELECT * FROM mission_sprints WHERE id = ?").get(String(id)));
  }

  /**
   * Patch a sprint. Writable keys: `status`, `title`, `description`, `agentId`.
   * Unknown keys are ignored.
   *
   * @param {string} id
   * @param {Record<string, any>} [patch]
   * @returns {SprintRecord|null}
   */
  updateMissionSprint(id, patch = {}) {
    const current = this.getMissionSprint(id);
    if (!current) return null;
    const next = { ...current };
    const changes = isPlainObject(patch) ? patch : {};

    if (changes.status !== undefined) next.status = text(changes.status) || SPRINT_STATUS.PENDING;
    if (changes.title !== undefined) next.title = text(changes.title);
    if (changes.description !== undefined) next.description = text(changes.description);
    if (changes.agentId !== undefined) next.agentId = optionalText(changes.agentId);

    this.prepare(
      `UPDATE mission_sprints
          SET mission_id = ?, sprint_number = ?, title = ?, description = ?, agent_id = ?, status = ?,
              updated_at = ?
        WHERE id = ?`,
    ).run(
      next.missionId ?? "",
      next.sprintNumber ?? 0,
      next.title ?? "",
      next.description ?? "",
      next.agentId ?? null,
      next.status,
      nowIso(),
      current.id,
    );
    return this.getMissionSprint(current.id);
  }

  /**
   * Sprints of a mission in execution order (`sprint_number ASC, rowid ASC`).
   * @param {string} missionId
   * @returns {SprintRecord[]}
   */
  getSprintsByMissionId(missionId) {
    if (!missionId) return [];
    return this.prepare(
      "SELECT * FROM mission_sprints WHERE mission_id = ? ORDER BY sprint_number ASC, rowid ASC",
    )
      .all(text(missionId))
      .map((row) => this._rowToSprint(row));
  }

  /* ------------------------------------------------------------- contracts */

  /**
   * @param {{ sprintId: string, version?: number, criteria: Array<Record<string, any>>,
   *           negotiationLog?: any, status?: string }} input
   * @returns {ContractRecord}
   */
  createSprintContract({
    sprintId,
    version = 1,
    criteria,
    negotiationLog = null,
    status = CONTRACT_STATUS.AGREED,
  } = {}) {
    const id = newId("contract");
    const ts = nowIso();
    this.prepare(
      `INSERT INTO sprint_contracts(
         id, sprint_id, version, criteria, negotiation_log, status, created_at, updated_at)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
    ).run(
      id,
      text(sprintId),
      optionalInt(version) ?? 1,
      serializeJson(Array.isArray(criteria) ? criteria : [], "criteria"),
      negotiationLog === null || negotiationLog === undefined
        ? null
        : serializeJson(negotiationLog, "negotiationLog"),
      text(status) || CONTRACT_STATUS.AGREED,
      ts,
      ts,
    );
    return this.getSprintContract(id);
  }

  /** @returns {ContractRecord|null} */
  getSprintContract(id) {
    if (!id) return null;
    return this._rowToContract(this.prepare("SELECT * FROM sprint_contracts WHERE id = ?").get(String(id)));
  }

  /**
   * The contract a sprint is judged against: the highest `version` among the
   * `agreed` ones, latest inserted on a version tie.
   *
   * @param {string} sprintId
   * @returns {ContractRecord|null}
   */
  getActiveContractForSprint(sprintId) {
    if (!sprintId) return null;
    return this._rowToContract(
      this.prepare(
        `SELECT * FROM sprint_contracts
          WHERE sprint_id = ? AND status = ?
          ORDER BY version DESC, created_at DESC, rowid DESC
          LIMIT 1`,
      ).get(text(sprintId), CONTRACT_STATUS.AGREED),
    );
  }

  /**
   * Every contract of a sprint, oldest version first.
   * @param {string} sprintId
   * @returns {ContractRecord[]}
   */
  listContractsBySprintId(sprintId) {
    if (!sprintId) return [];
    return this.prepare(
      "SELECT * FROM sprint_contracts WHERE sprint_id = ? ORDER BY version ASC, rowid ASC",
    )
      .all(text(sprintId))
      .map((row) => this._rowToContract(row));
  }

  /* ----------------------------------------------------------- evaluations */

  /**
   * @param {{ sprintId: string, contractId: string, attemptNumber?: number,
   *           generatorRunId?: string|null, evaluatorRunId?: string|null,
   *           grades: Array<Record<string, any>>, overallPassed?: boolean,
   *           feedbackSummary?: string|null }} input
   * @returns {EvaluationRecord}
   */
  createSprintEvaluation({
    sprintId,
    contractId,
    attemptNumber = 1,
    generatorRunId = null,
    evaluatorRunId = null,
    grades,
    overallPassed = false,
    feedbackSummary = null,
  } = {}) {
    const id = newId("evaluation");
    const ts = nowIso();
    this.prepare(
      `INSERT INTO sprint_evaluations(
         id, sprint_id, contract_id, attempt_number, generator_run_id, evaluator_run_id, grades,
         overall_passed, feedback_summary, created_at, updated_at)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
    ).run(
      id,
      text(sprintId),
      text(contractId),
      optionalInt(attemptNumber) ?? 1,
      optionalText(generatorRunId),
      optionalText(evaluatorRunId),
      serializeJson(Array.isArray(grades) ? grades : [], "grades"),
      overallPassed === true ? 1 : 0,
      optionalText(feedbackSummary),
      ts,
      ts,
    );
    return this.getSprintEvaluation(id);
  }

  /** @returns {EvaluationRecord|null} */
  getSprintEvaluation(id) {
    if (!id) return null;
    return this._rowToEvaluation(
      this.prepare("SELECT * FROM sprint_evaluations WHERE id = ?").get(String(id)),
    );
  }

  /**
   * Evaluations of a sprint in attempt order (`attempt_number ASC, rowid ASC`).
   * @param {string} sprintId
   * @returns {EvaluationRecord[]}
   */
  getEvaluationsBySprintId(sprintId) {
    if (!sprintId) return [];
    return this.prepare(
      "SELECT * FROM sprint_evaluations WHERE sprint_id = ? ORDER BY attempt_number ASC, rowid ASC",
    )
      .all(text(sprintId))
      .map((row) => this._rowToEvaluation(row));
  }

  /* ----------------------------------------------------------- aggregation */

  /**
   * Everything the sprint harness / Crew timeline needs for one mission.
   *
   * @param {string} missionId
   * @returns {{ sprints: SprintRecord[], contracts: ContractRecord[], evaluations: EvaluationRecord[] }}
   */
  getHarnessDataByMissionId(missionId) {
    const sprints = this.getSprintsByMissionId(missionId);
    const contracts = sprints.flatMap((sprint) => this.listContractsBySprintId(sprint.id));
    const evaluations = sprints.flatMap((sprint) => this.getEvaluationsBySprintId(sprint.id));
    return { sprints, contracts, evaluations };
  }

  /**
   * A mission plus its whole ledger and a run-count summary.
   *
   * `activeRuns` counts `queued` + `running`; `failedRuns` counts `failed` +
   * `cancelled` (a cancelled run is a run that did not deliver).
   *
   * @param {string} missionId
   * @returns {{
   *   mission: MissionRecord,
   *   runs: RunRecord[],
   *   handoffs: HandoffRecord[],
   *   sprints: SprintRecord[],
   *   contracts: ContractRecord[],
   *   evaluations: EvaluationRecord[],
   *   summary: { totalRuns: number, completedRuns: number, failedRuns: number, activeRuns: number },
   * } | null}
   */
  getMissionWithTimeline(missionId) {
    const mission = this.getAgentMission(missionId);
    if (!mission) return null;
    const runs = this.listAgentRuns(missionId);
    const handoffs = this.listAgentHandoffs(missionId);
    const { sprints, contracts, evaluations } = this.getHarnessDataByMissionId(missionId);
    const count = (statuses) =>
      runs.filter((run) => statuses.includes(run.status)).length;
    return {
      mission,
      runs,
      handoffs,
      sprints,
      contracts,
      evaluations,
      summary: {
        totalRuns: runs.length,
        completedRuns: count([RUN_STATUS.COMPLETED]),
        failedRuns: count([RUN_STATUS.FAILED, RUN_STATUS.CANCELLED]),
        activeRuns: count([RUN_STATUS.QUEUED, RUN_STATUS.RUNNING]),
      },
    };
  }

  /** Close the sqlite connection this store opened. Idempotent. */
  close() {
    if (this._closed) return;
    this._closed = true;
    this._stmts.clear();
    if (!this._ownsDb) return;
    try {
      this.db.close();
    } catch {
      /* teardown must never fail */
    }
  }
}

export default MissionStore;
