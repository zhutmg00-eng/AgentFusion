/**
 * Kernel v1 session storage — append-only entry tree on node:sqlite.
 *
 * Contract: docs/KERNEL_P1_CONTRACT.md §A. Everything here is plain ESM JS with
 * JSDoc; the only dependencies are Node built-ins and the shared shapes in
 * ../contracts.js.
 *
 * Design notes:
 *  - A session is a row in `kernel_sessions`; every message / compaction /
 *    model-change is a row in `kernel_entries` pointing at its parent, so the
 *    history is a tree (forking = appending with an older parentId).
 *  - `leaf_entry_id` is the cursor of the session: `appendEntry` moves it to the
 *    new entry, `setLeaf` puts it back on any existing entry.
 *  - All writes are synchronous (`DatabaseSync`), so no locking is needed.
 *  - Unexpected states (unknown session, dangling parent, broken chain) throw:
 *    the contract reserves exceptions for programming errors, and every one of
 *    these means the caller or the database is wrong.
 */
import { DatabaseSync } from "node:sqlite";
import fs from "node:fs";
import path from "node:path";
import { ENTRY_KINDS, newId, nowIso } from "../contracts.js";

const SCHEMA = `
CREATE TABLE IF NOT EXISTS kernel_sessions(
  session_id TEXT PRIMARY KEY,
  cwd TEXT,
  model_id TEXT,
  leaf_entry_id TEXT,
  metadata_json TEXT NOT NULL DEFAULT '{}',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS kernel_entries(
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id TEXT NOT NULL,
  entry_id TEXT NOT NULL,
  parent_id TEXT,
  kind TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE(session_id, entry_id)
);
CREATE INDEX IF NOT EXISTS idx_kernel_entries_session_seq
  ON kernel_entries(session_id, seq);
CREATE INDEX IF NOT EXISTS idx_kernel_entries_session_parent
  ON kernel_entries(session_id, parent_id);
`;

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

/** Serialize an entry payload, turning non-JSON values into a clear error. */
function serializePayload(payload) {
  if (payload === undefined) {
    throw new Error("payload 必须可 JSON 序列化：收到 undefined");
  }
  let json;
  try {
    json = JSON.stringify(payload);
  } catch (err) {
    throw new Error(`payload 必须可 JSON 序列化：${err?.message || err}`);
  }
  if (typeof json !== "string") {
    throw new Error("payload 必须可 JSON 序列化：结果不是 JSON 文本");
  }
  return json;
}

/** Serialize a metadata object (defaults to `{}`). */
function serializeMetadata(metadata) {
  const value = metadata && typeof metadata === "object" && !Array.isArray(metadata) ? metadata : {};
  let json;
  try {
    json = JSON.stringify(value);
  } catch (err) {
    throw new Error(`metadata 必须可 JSON 序列化：${err?.message || err}`);
  }
  return typeof json === "string" ? json : "{}";
}

export class SessionStore {
  /**
   * @param {Object} [options]
   * @param {string} [options.dbPath]   Path of the sqlite file (opened + owned by this store).
   * @param {DatabaseSync} [options.db] An already-open DatabaseSync (borrowed, not closed by us).
   */
  constructor(options = {}) {
    // Tolerate `new SessionStore(dbPath)` — the contract signature is an object.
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
      throw new Error("SessionStore 需要 dbPath 或已打开的 DatabaseSync（db），二者缺一不可");
    }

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

  /** @returns {Object|null} */
  _rowToSession(row) {
    if (!row) return null;
    return {
      id: row.session_id,
      cwd: row.cwd ?? "",
      modelId: row.model_id ?? "",
      leafEntryId: row.leaf_entry_id ?? null,
      metadata: parseJson(row.metadata_json, {}),
      createdAt: row.created_at,
      updatedAt: row.updated_at,
    };
  }

  /** @returns {import("../contracts.js").SessionEntry|null} */
  _rowToEntry(row) {
    if (!row) return null;
    return {
      seq: Number(row.seq),
      sessionId: row.session_id,
      entryId: row.entry_id,
      parentId: row.parent_id ?? null,
      kind: row.kind,
      payload: parseJson(row.payload_json, null),
      createdAt: row.created_at,
    };
  }

  /* -------------------------------------------------------------- sessions */

  /**
   * Create a session record.
   * @param {{ id?: string, cwd?: string, modelId?: string, metadata?: Record<string, any> }} [options]
   */
  createSession({ id, cwd = "", modelId = "", metadata = {} } = {}) {
    const sessionId = id ? String(id) : newId("ks");
    const ts = nowIso();
    this.prepare(
      `INSERT INTO kernel_sessions(session_id, cwd, model_id, leaf_entry_id, metadata_json, created_at, updated_at)
       VALUES (?, ?, ?, NULL, ?, ?, ?)`,
    ).run(sessionId, String(cwd ?? ""), String(modelId ?? ""), serializeMetadata(metadata), ts, ts);
    return this.getSession(sessionId);
  }

  /** @param {string} id @returns {Object|null} */
  getSession(id) {
    if (!id) return null;
    return this._rowToSession(this.prepare("SELECT * FROM kernel_sessions WHERE session_id = ?").get(String(id)));
  }

  /** @returns {Array<Object>} sessions newest-updated first */
  listSessions() {
    return this.prepare("SELECT * FROM kernel_sessions ORDER BY updated_at DESC, rowid DESC")
      .all()
      .map((row) => this._rowToSession(row));
  }

  /**
   * Patch a session. Supported keys: `cwd`, `modelId`, `leafEntryId`, `metadata`
   * (metadata is shallow-merged into the existing object).
   * @returns {Object|null} the updated record, or null when the session is gone
   */
  updateSession(id, patch = {}) {
    const current = this.getSession(id);
    if (!current) return null;
    const next = {
      cwd: patch.cwd !== undefined ? String(patch.cwd ?? "") : current.cwd,
      modelId: patch.modelId !== undefined ? String(patch.modelId ?? "") : current.modelId,
      leafEntryId: patch.leafEntryId !== undefined ? (patch.leafEntryId ?? null) : current.leafEntryId,
      metadata:
        patch.metadata !== undefined
          ? { ...current.metadata, ...(patch.metadata && typeof patch.metadata === "object" ? patch.metadata : {}) }
          : current.metadata,
    };
    this.prepare(
      `UPDATE kernel_sessions
          SET cwd = ?, model_id = ?, leaf_entry_id = ?, metadata_json = ?, updated_at = ?
        WHERE session_id = ?`,
    ).run(
      next.cwd,
      next.modelId,
      next.leafEntryId === null ? null : String(next.leafEntryId),
      serializeMetadata(next.metadata),
      nowIso(),
      current.id,
    );
    return this.getSession(current.id);
  }

  /** @param {string} sessionId @returns {boolean} true when a session row was removed */
  deleteSession(sessionId) {
    if (!sessionId) return false;
    this.prepare("DELETE FROM kernel_entries WHERE session_id = ?").run(String(sessionId));
    const res = this.prepare("DELETE FROM kernel_sessions WHERE session_id = ?").run(String(sessionId));
    return Number(res?.changes || 0) > 0;
  }

  /* --------------------------------------------------------------- entries */

  /**
   * Append an entry to the session tree and move the session leaf onto it.
   * @param {string} sessionId
   * @param {string} kind
   * @param {any} payload            Must be JSON-serializable.
   * @param {{ parentId?: string|null, entryId?: string, createdAt?: string }} [options]
   *   `parentId` omitted → current leaf (may be null); `parentId: null` → root entry.
   * @returns {import("../contracts.js").SessionEntry}
   */
  appendEntry(sessionId, kind, payload, { parentId, entryId, createdAt } = {}) {
    if (!sessionId) throw new Error("appendEntry 需要 sessionId");
    if (typeof kind !== "string" || !kind.trim()) throw new Error("appendEntry 需要非空的 kind");
    const session = this.getSession(sessionId);
    if (!session) throw new Error(`会话不存在：${sessionId}`);

    const payloadJson = serializePayload(payload);
    const id = entryId ? String(entryId) : newId("e");
    const parent = parentId === undefined ? session.leafEntryId : (parentId ?? null);
    if (parent !== null) {
      if (!this.getEntry(sessionId, parent)) {
        throw new Error(`父条目不存在或不属于该会话：${parent}`);
      }
    }
    const ts = createdAt ? String(createdAt) : nowIso();

    this.prepare(
      `INSERT INTO kernel_entries(session_id, entry_id, parent_id, kind, payload_json, created_at)
       VALUES (?, ?, ?, ?, ?, ?)`,
    ).run(session.id, id, parent, kind, payloadJson, ts);

    this.prepare("UPDATE kernel_sessions SET leaf_entry_id = ?, updated_at = ? WHERE session_id = ?").run(
      id,
      nowIso(),
      session.id,
    );

    return this.getEntry(session.id, id);
  }

  /** @returns {import("../contracts.js").SessionEntry|null} */
  getEntry(sessionId, entryId) {
    if (!sessionId || !entryId) return null;
    return this._rowToEntry(
      this.prepare("SELECT * FROM kernel_entries WHERE session_id = ? AND entry_id = ?").get(
        String(sessionId),
        String(entryId),
      ),
    );
  }

  /**
   * Entries from the root down to `leafEntryId` (defaults to the session leaf).
   * An empty session (no leaf yet) yields `[]`; an unknown/foreign leaf throws.
   * @returns {Array<import("../contracts.js").SessionEntry>}
   */
  getBranch(sessionId, leafEntryId, { contextOnly = false } = {}) {
    const session = this.getSession(sessionId);
    if (!session) throw new Error(`会话不存在：${sessionId}`);
    const leaf = leafEntryId === undefined ? session.leafEntryId : (leafEntryId ?? null);
    if (!leaf) return [];

    const entries = [];
    let stopAt = null;
    const seen = new Set();
    let cursor = this.getEntry(session.id, leaf);
    if (!cursor) throw new Error(`分支叶条目不存在或不属于该会话：${leaf}`);
    while (cursor) {
      if (seen.has(cursor.entryId)) throw new Error(`条目链存在环：${cursor.entryId}`);
      seen.add(cursor.entryId);
      entries.push(cursor);
      // Only the latest summary and its retained suffix contribute to the
      // model request. Full history remains available for audit and forks.
      if (contextOnly && !stopAt && cursor.kind === ENTRY_KINDS.COMPACTION) {
        stopAt = cursor.payload?.keepFromEntryId || cursor.entryId;
      }
      if (stopAt && cursor.entryId === stopAt) break;
      if (cursor.parentId === null) break;
      const parent = this.getEntry(session.id, cursor.parentId);
      if (!parent) throw new Error(`条目链断裂，父条目丢失：${cursor.parentId}`);
      cursor = parent;
    }
    return entries.reverse();
  }

  /**
   * Point the session leaf at an existing entry of that session.
   * @returns {Object} the updated session record
   */
  setLeaf(sessionId, entryId) {
    if (!entryId) throw new Error("setLeaf 需要非空的 entryId");
    const session = this.getSession(sessionId);
    if (!session) throw new Error(`会话不存在：${sessionId}`);
    const entry = this.getEntry(session.id, entryId);
    if (!entry) throw new Error(`条目不存在或不属于该会话：${entryId}`);
    this.prepare("UPDATE kernel_sessions SET leaf_entry_id = ?, updated_at = ? WHERE session_id = ?").run(
      entry.entryId,
      nowIso(),
      session.id,
    );
    return this.getSession(session.id);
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
      /* closing a already-gone handle must never fail teardown */
    }
  }
}
