/**
 * Kernel P3 — TaskStore: durable task records on node:sqlite.
 *
 * Contract: docs/KERNEL_P2_P3_CONTRACT.md §P3 I1. Shared shapes (TaskRecord,
 * TASK_STATUS, KernelUsage) come from ../contracts.js.
 *
 * Design notes:
 *  - One row per task in `kernel_tasks`; `usage` / `meta` / `allowedTools` are
 *    stored as JSON columns and parsed back into objects on every read.
 *  - Every method is synchronous (`DatabaseSync`), so no locking is needed.
 *  - `updateTask` shallow-merges `meta` and always refreshes `updatedAt`;
 *    an unknown id returns `null` (a caller's "already gone" is not an error).
 *  - `createTask` validates its input eagerly and throws: a task without a
 *    description or prompt is a programming error, not a runtime outcome.
 */
import { DatabaseSync } from "node:sqlite";
import fs from "node:fs";
import path from "node:path";
import { TASK_STATUS, newId, nowIso } from "../contracts.js";

const SCHEMA = `
CREATE TABLE IF NOT EXISTS kernel_tasks(
  id TEXT PRIMARY KEY,
  parent_task_id TEXT,
  thread_id TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  description TEXT NOT NULL,
  prompt TEXT NOT NULL,
  lane TEXT NOT NULL DEFAULT 'worker',
  agent_id TEXT,
  model_id TEXT,
  thinking_level TEXT,
  max_steps INTEGER,
  status TEXT NOT NULL DEFAULT 'created',
  result TEXT,
  error TEXT,
  usage_json TEXT,
  meta_json TEXT NOT NULL DEFAULT '{}',
  allowed_tools_json TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_kernel_tasks_thread ON kernel_tasks(thread_id);
CREATE INDEX IF NOT EXISTS idx_kernel_tasks_status ON kernel_tasks(status);
CREATE INDEX IF NOT EXISTS idx_kernel_tasks_parent ON kernel_tasks(parent_task_id);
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
    json = JSON.stringify(value);
  } catch (err) {
    throw new Error(`${label} 必须可 JSON 序列化：${err?.message || err}`);
  }
  if (typeof json !== "string") throw new Error(`${label} 必须可 JSON 序列化：结果不是 JSON 文本`);
  return json;
}

/** `allowedTools` input -> `string[] | null`. */
function normalizeAllowedTools(value) {
  if (value === undefined || value === null) return null;
  if (!Array.isArray(value)) throw new Error("allowedTools 必须是字符串数组或 null");
  const names = value.map((name) => String(name ?? "").trim()).filter(Boolean);
  return Array.from(new Set(names));
}

/** `usage` input -> plain object | null. */
function normalizeUsage(value) {
  if (value === undefined || value === null) return null;
  if (!isPlainObject(value)) throw new Error("usage 必须是对象或 null");
  return { ...value };
}

/** `maxSteps` input -> positive integer | null. */
function normalizeMaxSteps(value) {
  if (value === undefined || value === null || value === "") return null;
  const number = Number(value);
  if (!Number.isFinite(number) || number <= 0) throw new Error("maxSteps 必须是正整数或 null");
  return Math.floor(number);
}

/** Optional string column. */
function optionalText(value) {
  if (value === undefined || value === null) return null;
  const text = String(value).trim();
  return text ? text : null;
}

export class TaskStore {
  /**
   * @param {Object} [options]
   * @param {string} [options.dbPath]   Path of the sqlite file (opened + owned by this store).
   * @param {import("node:sqlite").DatabaseSync} [options.db] An already-open handle (borrowed, never closed by us).
   */
  constructor(options = {}) {
    // Tolerate `new TaskStore(dbPath)` — the contract signature is an object.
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
      throw new Error("TaskStore 需要 dbPath 或已打开的 DatabaseSync（db），二者缺一不可");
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

  /** @returns {import("../contracts.js").TaskRecord|null} */
  _rowToTask(row) {
    if (!row) return null;
    const allowedTools = parseJson(row.allowed_tools_json, null);
    const meta = parseJson(row.meta_json, {});
    const usage = parseJson(row.usage_json, null);
    const maxSteps = row.max_steps === null || row.max_steps === undefined ? null : Number(row.max_steps);
    return {
      id: row.id,
      parentTaskId: row.parent_task_id ?? null,
      threadId: row.thread_id ?? "",
      sessionId: row.session_id ?? "",
      description: row.description ?? "",
      prompt: row.prompt ?? "",
      lane: row.lane ?? "worker",
      agentId: row.agent_id ?? null,
      modelId: row.model_id ?? null,
      thinkingLevel: row.thinking_level ?? null,
      maxSteps: Number.isFinite(maxSteps) ? maxSteps : null,
      status: row.status ?? TASK_STATUS.CREATED,
      result: row.result ?? null,
      error: row.error ?? null,
      usage: isPlainObject(usage) ? usage : null,
      meta: isPlainObject(meta) ? meta : {},
      allowedTools: Array.isArray(allowedTools) ? allowedTools : null,
      createdAt: row.created_at,
      updatedAt: row.updated_at,
    };
  }

  /* ---------------------------------------------------------------- writes */

  /**
   * Insert a task record.
   * @param {Object} input
   * @param {string} [input.id]                Defaults to `newId("task")`.
   * @param {string|null} [input.parentTaskId]
   * @param {string} [input.threadId]
   * @param {string} [input.sessionId]
   * @param {string} input.description         Non-empty string (required).
   * @param {string} input.prompt              Non-empty string (required).
   * @param {string} [input.lane]              Profile name, default `worker`.
   * @param {string|null} [input.agentId]
   * @param {string|null} [input.modelId]
   * @param {string|null} [input.thinkingLevel]
   * @param {number|null} [input.maxSteps]
   * @param {string} [input.status]            One of TASK_STATUS values.
   * @param {Record<string, any>} [input.meta]
   * @param {string[]|null} [input.allowedTools]
   * @returns {import("../contracts.js").TaskRecord}
   */
  createTask(input = {}) {
    const {
      id,
      parentTaskId = null,
      threadId = "",
      sessionId = "",
      description,
      prompt,
      lane = "worker",
      agentId = null,
      modelId = null,
      thinkingLevel = null,
      maxSteps = null,
      status = TASK_STATUS.CREATED,
      meta = {},
      allowedTools = null,
    } = input || {};

    const desc = typeof description === "string" ? description.trim() : "";
    if (!desc) throw new Error("createTask 需要非空的 description");
    const promptText = typeof prompt === "string" ? prompt.trim() : "";
    if (!promptText) throw new Error("createTask 需要非空的 prompt");

    const taskId = id ? String(id) : newId("task");
    const ts = nowIso();
    const metaValue = isPlainObject(meta) ? meta : {};
    const allowed = normalizeAllowedTools(allowedTools);

    this.prepare(
      `INSERT INTO kernel_tasks(
         id, parent_task_id, thread_id, session_id, description, prompt, lane,
         agent_id, model_id, thinking_level, max_steps, status, result, error,
         usage_json, meta_json, allowed_tools_json, created_at, updated_at)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, NULL, ?, ?, ?, ?)`,
    ).run(
      taskId,
      optionalText(parentTaskId),
      String(threadId ?? ""),
      String(sessionId ?? ""),
      desc,
      promptText,
      String(lane ?? "worker").trim() || "worker",
      optionalText(agentId),
      optionalText(modelId),
      optionalText(thinkingLevel),
      normalizeMaxSteps(maxSteps),
      String(status ?? TASK_STATUS.CREATED),
      serializeJson(metaValue, "meta"),
      allowed === null ? null : serializeJson(allowed, "allowedTools"),
      ts,
      ts,
    );

    return this.getTask(taskId);
  }

  /**
   * @param {string} id
   * @returns {import("../contracts.js").TaskRecord|null}
   */
  getTask(id) {
    if (!id) return null;
    return this._rowToTask(this.prepare("SELECT * FROM kernel_tasks WHERE id = ?").get(String(id)));
  }

  /**
   * Patch a task record. Supported keys: `status`, `result`, `error`, `usage`,
   * `meta` (shallow-merged into the existing object), `sessionId`, `modelId`,
   * `thinkingLevel`, `maxSteps`, `lane`, `agentId`, `parentTaskId`, `threadId`,
   * `description`, `prompt`, `allowedTools`. `updatedAt` is always refreshed.
   *
   * @param {string} id
   * @param {Record<string, any>} [patch]
   * @returns {import("../contracts.js").TaskRecord|null} the updated record, or null when unknown
   */
  updateTask(id, patch = {}) {
    const current = this.getTask(id);
    if (!current) return null;
    const next = { ...current };
    const changes = isPlainObject(patch) ? patch : {};

    if (changes.status !== undefined) next.status = String(changes.status ?? TASK_STATUS.CREATED);
    if (changes.result !== undefined) next.result = changes.result === null ? null : String(changes.result);
    if (changes.error !== undefined) next.error = changes.error === null ? null : String(changes.error);
    if (changes.usage !== undefined) next.usage = normalizeUsage(changes.usage);
    if (changes.meta !== undefined) {
      next.meta = isPlainObject(changes.meta) ? { ...current.meta, ...changes.meta } : current.meta;
    }
    if (changes.sessionId !== undefined) next.sessionId = String(changes.sessionId ?? "");
    if (changes.modelId !== undefined) next.modelId = optionalText(changes.modelId);
    if (changes.thinkingLevel !== undefined) next.thinkingLevel = optionalText(changes.thinkingLevel);
    if (changes.maxSteps !== undefined) next.maxSteps = normalizeMaxSteps(changes.maxSteps);
    if (changes.lane !== undefined) next.lane = String(changes.lane ?? "worker").trim() || "worker";
    if (changes.agentId !== undefined) next.agentId = optionalText(changes.agentId);
    if (changes.parentTaskId !== undefined) next.parentTaskId = optionalText(changes.parentTaskId);
    if (changes.threadId !== undefined) next.threadId = String(changes.threadId ?? "");
    if (changes.description !== undefined) {
      const desc = typeof changes.description === "string" ? changes.description.trim() : "";
      if (!desc) throw new Error("description 不能为空");
      next.description = desc;
    }
    if (changes.prompt !== undefined) {
      const promptText = typeof changes.prompt === "string" ? changes.prompt.trim() : "";
      if (!promptText) throw new Error("prompt 不能为空");
      next.prompt = promptText;
    }
    if (changes.allowedTools !== undefined) next.allowedTools = normalizeAllowedTools(changes.allowedTools);

    const ts = nowIso();
    this.prepare(
      `UPDATE kernel_tasks
          SET parent_task_id = ?, thread_id = ?, session_id = ?, description = ?, prompt = ?, lane = ?,
              agent_id = ?, model_id = ?, thinking_level = ?, max_steps = ?, status = ?, result = ?,
              error = ?, usage_json = ?, meta_json = ?, allowed_tools_json = ?, updated_at = ?
        WHERE id = ?`,
    ).run(
      next.parentTaskId ?? null,
      next.threadId ?? "",
      next.sessionId ?? "",
      next.description,
      next.prompt,
      next.lane,
      next.agentId ?? null,
      next.modelId ?? null,
      next.thinkingLevel ?? null,
      next.maxSteps ?? null,
      next.status,
      next.result ?? null,
      next.error ?? null,
      next.usage === null ? null : serializeJson(next.usage, "usage"),
      serializeJson(next.meta ?? {}, "meta"),
      next.allowedTools === null || next.allowedTools === undefined
        ? null
        : serializeJson(next.allowedTools, "allowedTools"),
      ts,
      current.id,
    );
    return this.getTask(current.id);
  }

  /* ----------------------------------------------------------------- read */

  /**
   * List task records, oldest first (`created_at ASC, rowid ASC`).
   * Filters combine with AND; `parentTaskId: null` selects root tasks only.
   * @param {{ threadId?: string, parentTaskId?: string|null, status?: string|string[] }} [filter]
   * @returns {Array<import("../contracts.js").TaskRecord>}
   */
  listTasks({ threadId, parentTaskId, status } = {}) {
    const where = [];
    const params = [];
    if (threadId !== undefined && threadId !== null) {
      where.push("thread_id = ?");
      params.push(String(threadId));
    }
    if (parentTaskId !== undefined) {
      if (parentTaskId === null) {
        where.push("parent_task_id IS NULL");
      } else {
        where.push("parent_task_id = ?");
        params.push(String(parentTaskId));
      }
    }
    if (status !== undefined && status !== null) {
      const statuses = Array.isArray(status) ? status.map(String) : [String(status)];
      if (statuses.length) {
        where.push(`status IN (${statuses.map(() => "?").join(", ")})`);
        params.push(...statuses);
      }
    }
    const sql = `SELECT * FROM kernel_tasks${where.length ? ` WHERE ${where.join(" AND ")}` : ""} ORDER BY created_at ASC, rowid ASC`;
    return this.prepare(sql)
      .all(...params)
      .map((row) => this._rowToTask(row));
  }

  /* ----------------------------------------------------------------- misc */

  /** Close the sqlite handle — only when this store opened it. Idempotent. */
  close() {
    if (this._closed) return;
    this._closed = true;
    try {
      this._stmts.clear();
      if (this._ownsDb) this.db.close();
    } catch {
      /* closing an already-gone handle must never fail teardown */
    }
  }
}

export default TaskStore;
