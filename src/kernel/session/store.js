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
CREATE INDEX IF NOT EXISTS idx_kernel_entries_session_kind_seq
  ON kernel_entries(session_id, kind, seq);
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
    /**
     * session id → last-known record, write-through from every mutation that
     * goes through this store. The kernel keeps exactly one SessionStore per
     * db file per process (kernel_backend.js owns a module-level map), so this
     * cache is authoritative for in-process writers; a fresh store (process
     * restart) simply falls back to the DB on its first read.
     * @type {Map<string, Object>}
     */
    this._sessionCache = new Map();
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

  /**
   * Run `fn` inside one sqlite transaction: either every statement lands or
   * none does. Reused by batch appends so a mid-batch failure leaves the
   * session exactly as it was (leaf included).
   * @template T
   * @param {() => T} fn
   * @returns {T}
   */
  tx(fn) {
    this.db.exec("BEGIN");
    try {
      const out = fn();
      this.db.exec("COMMIT");
      return out;
    } catch (err) {
      try {
        this.db.exec("ROLLBACK");
      } catch {
        /* ignore */
      }
      throw err;
    }
  }

  /**
   * Copy a session record for hand-out: callers must never be able to mutate
   * the cached object (reads used to build a fresh object per SQL read).
   * @param {Object|null} record
   * @returns {Object|null}
   */
  _copySession(record) {
    if (!record) return null;
    return { ...record, metadata: { ...record.metadata } };
  }

  /**
   * Record a leaf move in the in-memory session cache. Called only after the
   * corresponding DB write succeeded, so cache and DB never diverge on a
   * crash (an empty cache after restart re-reads the DB).
   * @param {string} sessionId @param {string|null} leafEntryId @param {string} updatedAt
   */
  _touchSessionLeaf(sessionId, leafEntryId, updatedAt) {
    const cached = this._sessionCache.get(sessionId);
    if (cached) {
      cached.leafEntryId = leafEntryId === null ? null : String(leafEntryId);
      cached.updatedAt = updatedAt;
    }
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
    const key = String(id);
    const cached = this._sessionCache.get(key);
    if (cached) return this._copySession(cached);
    // Cache miss (first read after open, or a session written by a previous
    // process): read the DB once, then serve from memory.
    const record = this._rowToSession(this.prepare("SELECT * FROM kernel_sessions WHERE session_id = ?").get(key));
    if (record) this._sessionCache.set(key, record);
    return this._copySession(record);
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
    // Invalidate + read back, so the returned record (and the cache) reflect
    // the stored row exactly, JSON round-trip included.
    this._sessionCache.delete(current.id);
    return this.getSession(current.id);
  }

  /** @param {string} sessionId @returns {boolean} true when a session row was removed */
  deleteSession(sessionId) {
    if (!sessionId) return false;
    const key = String(sessionId);
    this.prepare("DELETE FROM kernel_entries WHERE session_id = ?").run(key);
    const res = this.prepare("DELETE FROM kernel_sessions WHERE session_id = ?").run(key);
    this._sessionCache.delete(key);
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
    let parent;
    if (parentId === undefined) {
      // Hot path: `parent = current leaf`. The leaf is maintained by this
      // store (one SessionStore per db file per process), and every path that
      // moves it validates the target entry, so the cached leaf is
      // authoritative and needs no extra SELECT. An explicit parentId (fork)
      // keeps its DB existence check below.
      parent = session.leafEntryId;
    } else {
      parent = parentId ?? null;
      if (parent !== null) {
        if (!this.getEntry(sessionId, parent)) {
          throw new Error(`父条目不存在或不属于该会话：${parent}`);
        }
      }
    }
    const ts = createdAt ? String(createdAt) : nowIso();

    const inserted = this.prepare(
      `INSERT INTO kernel_entries(session_id, entry_id, parent_id, kind, payload_json, created_at)
       VALUES (?, ?, ?, ?, ?, ?)`,
    ).run(session.id, id, parent, kind, payloadJson, ts);

    const updatedTs = nowIso();
    this.prepare("UPDATE kernel_sessions SET leaf_entry_id = ?, updated_at = ? WHERE session_id = ?").run(
      id,
      updatedTs,
      session.id,
    );
    // Memory cache only after both writes succeeded.
    this._touchSessionLeaf(session.id, id, updatedTs);

    // Return value reconstructed from what was just written (payload re-parsed
    // from its stored JSON text, exactly like a getEntry read-back would).
    return {
      seq: Number(inserted?.lastInsertRowid ?? 0),
      sessionId: session.id,
      entryId: id,
      parentId: parent ?? null,
      kind,
      payload: parseJson(payloadJson, null),
      createdAt: ts,
    };
  }

  /**
   * Append several entries in ONE transaction — the write-side twin of the
   * batched `getBranch`. Semantics mirror sequential `appendEntry` calls:
   * an item with `parentId` omitted chains onto the entry appended just
   * before it (the session leaf for the first item), the session leaf moves
   * to the last appended entry, and every validation error aborts the whole
   * batch leaving the session untouched.
   * @param {string} sessionId
   * @param {Array<{ kind: string, payload: any, parentId?: string|null, entryId?: string, createdAt?: string }>} items
   * @returns {Array<import("../contracts.js").SessionEntry>}
   */
  appendEntries(sessionId, items) {
    if (!Array.isArray(items)) throw new Error("appendEntries 需要 items 数组");
    if (!sessionId) throw new Error("appendEntries 需要 sessionId");
    if (!items.length) return [];
    const session = this.getSession(sessionId);
    if (!session) throw new Error(`会话不存在：${sessionId}`);

    // Serialize/validate everything up front: a bad item must fail before any
    // row is written (same fail-fast order as a sequential loop of appends
    // where the store rejects the payload before touching the DB).
    const prepared = items.map((item) => {
      if (!item || typeof item !== "object") throw new Error("appendEntries 需要 item 对象");
      if (typeof item.kind !== "string" || !item.kind.trim()) throw new Error("appendEntry 需要非空的 kind");
      return {
        kind: item.kind,
        payloadJson: serializePayload(item.payload),
        id: item.entryId ? String(item.entryId) : newId("e"),
        parentId: item.parentId === undefined ? undefined : (item.parentId ?? null),
        createdAt: item.createdAt ? String(item.createdAt) : nowIso(),
      };
    });

    const insert = this.prepare(
      `INSERT INTO kernel_entries(session_id, entry_id, parent_id, kind, payload_json, created_at)
       VALUES (?, ?, ?, ?, ?, ?)`,
    );
    const setLeaf = this.prepare("UPDATE kernel_sessions SET leaf_entry_id = ?, updated_at = ? WHERE session_id = ?");
    const out = this.tx(() => {
      /** @type {Array<import("../contracts.js").SessionEntry>} */
      const entries = [];
      let previousId = session.leafEntryId;
      for (const item of prepared) {
        const parent = item.parentId === undefined ? previousId : item.parentId;
        if (item.parentId !== undefined && parent !== null) {
          if (!this.getEntry(sessionId, parent)) {
            throw new Error(`父条目不存在或不属于该会话：${parent}`);
          }
        }
        const inserted = insert.run(session.id, item.id, parent, item.kind, item.payloadJson, item.createdAt);
        entries.push({
          seq: Number(inserted?.lastInsertRowid ?? 0),
          sessionId: session.id,
          entryId: item.id,
          parentId: parent ?? null,
          kind: item.kind,
          payload: parseJson(item.payloadJson, null),
          createdAt: item.createdAt,
        });
        previousId = item.id;
      }
      const updatedTs = nowIso();
      setLeaf.run(previousId, updatedTs, session.id);
      return { entries, leaf: previousId, updatedTs };
    });

    // Cache only after the transaction committed.
    this._touchSessionLeaf(session.id, out.leaf, out.updatedTs);
    return out.entries;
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
   *
   * Batched read (was: one SELECT + one JSON.parse per chain hop):
   *  - full reads do ONE light scan of the session's link columns, rebuild the
   *    chain in memory, then fetch payloads in bounded `IN (…)` chunks — so
   *    payload JSON is parsed only for chain members, never for the table;
   *  - `contextOnly` reads first try a BOUNDED window around the last on-chain
   *    compaction (leaf point-read + compaction anchors + the retained
   *    suffix), costing a handful of statements whatever the history length;
   *    chain membership is decided by parent links only — seq order is never
   *    assumed (a fork can leave newer-seq rows off the chain), and any shape
   *    the window cannot prove falls back to the exact full walk.
   * @returns {Array<import("../contracts.js").SessionEntry>}
   */
  getBranch(sessionId, leafEntryId, { contextOnly = false } = {}) {
    const session = this.getSession(sessionId);
    if (!session) throw new Error(`会话不存在：${sessionId}`);
    const leaf = leafEntryId === undefined ? session.leafEntryId : (leafEntryId ?? null);
    if (!leaf) return [];

    if (contextOnly) {
      const bounded = this._getBoundedContextBranch(session.id, String(leaf));
      if (bounded) return bounded;
    }
    return this._getFullBranch(session.id, String(leaf), contextOnly);
  }

  /**
   * The retained window of the latest on-chain compaction, without touching
   * the rest of the session. Returns null when the shape cannot be proven
   * cheaply (no compaction anywhere / no compaction candidate on this chain /
   * dangling keepFromEntryId) — the caller then falls back to the full walk,
   * which reproduces the row-at-a-time semantics exactly.
   * @param {string} sessionId @param {string} leaf
   * @returns {Array<import("../contracts.js").SessionEntry>|null}
   */
  _getBoundedContextBranch(sessionId, leaf) {
    // Compaction anchors are rare and covered by idx (session_id, kind, seq).
    const anchors = this.prepare(
      "SELECT entry_id, seq, payload_json FROM kernel_entries WHERE session_id = ? AND kind = ?",
    ).all(sessionId, ENTRY_KINDS.COMPACTION);
    if (!anchors.length) return null;

    // Chain members always precede the leaf (parent rows are created before
    // their children), so candidates are anchors with seq <= leaf.seq, newest
    // first; the first one the walk actually reaches is the leaf-nearest
    // compaction on this chain.
    const leafRow = this._lightRow(sessionId, leaf);
    if (!leafRow) throw new Error(`分支叶条目不存在或不属于该会话：${leaf}`);
    const candidates = anchors
      .filter((anchor) => Number(anchor.seq) <= leafRow.seq)
      .sort((a, b) => Number(b.seq) - Number(a.seq));

    for (const anchor of candidates) {
      const keepFrom = parseJson(anchor.payload_json, null)?.keepFromEntryId || null;
      if (keepFrom) {
        // A dangling keepFrom cannot bound the window; the full walk owns
        // that shape (it walks to the root and returns the whole chain).
        const keepRow = this._lightRow(sessionId, String(keepFrom));
        if (!keepRow) continue;
        const window = this._lightRowsBetween(sessionId, Math.min(Number(anchor.seq), keepRow.seq), leafRow.seq);
        const collected = this._walkWindow(sessionId, window, leafRow, {
          stopAt: keepFrom,
          compactionId: anchor.entry_id,
        });
        if (collected === null) continue;
        return this._entriesFromLightRows(sessionId, collected);
      }
      const window = this._lightRowsBetween(sessionId, Number(anchor.seq), leafRow.seq);
      const collected = this._walkWindow(sessionId, window, leafRow, {
        stopAt: anchor.entry_id,
        compactionId: anchor.entry_id,
      });
      if (collected === null) continue;
      return this._entriesFromLightRows(sessionId, collected);
    }
    return null;
  }

  /**
   * Walk leaf → root inside a window of light rows. Returns the collected
   * rows (root → leaf) when the walk confirms `compactionId` on the chain and
   * reaches `stopAt`; null when this window proves nothing (caller tries the
   * next candidate or the full walk). Throws the same chain-integrity errors
   * as the full walk.
   * @param {string} sessionId
   * @param {Map<string, any>} window
   * @param {any} leafRow
   * @param {{ stopAt: string, compactionId: string }} target
   * @returns {Array<any>|null}
   */
  _walkWindow(sessionId, window, leafRow, { stopAt, compactionId }) {
    const collected = [];
    const seen = new Set();
    let confirmed = false;
    let cursor = leafRow;
    while (cursor) {
      if (seen.has(cursor.entry_id)) throw new Error(`条目链存在环：${cursor.entry_id}`);
      seen.add(cursor.entry_id);
      collected.push(cursor);
      if (!confirmed && cursor.entry_id === compactionId) confirmed = true;
      if (confirmed && cursor.entry_id === stopAt) {
        collected.reverse(); // root → leaf
        return collected;
      }
      if (cursor.parent_id === null || cursor.parent_id === undefined) return null; // root, compaction off-chain
      const parentRow = window.get(cursor.parent_id);
      if (!parentRow) {
        // Either the parent lives below the window (this branch forks away
        // from the candidate — try the next one) or the chain is broken.
        const below = this._lightRow(sessionId, cursor.parent_id);
        if (!below) throw new Error(`条目链断裂，父条目丢失：${cursor.parent_id}`);
        if (confirmed) return null; // keepFrom below the window: full walk owns this shape
        return null;
      }
      cursor = parentRow;
    }
    return null;
  }

  /** Link columns of one entry (or null). @param {string} sessionId @param {string} entryId */
  _lightRow(sessionId, entryId) {
    return this.prepare(
      "SELECT seq, entry_id, parent_id, kind, created_at FROM kernel_entries WHERE session_id = ? AND entry_id = ?",
    ).get(sessionId, entryId) ?? null;
  }

  /** Link columns of every entry with `lower <= seq <= upper`. */
  _lightRowsBetween(sessionId, lower, upper) {
    const rows = this.prepare(
      "SELECT seq, entry_id, parent_id, kind, created_at FROM kernel_entries WHERE session_id = ? AND seq >= ? AND seq <= ?",
    ).all(sessionId, lower, upper);
    const byId = new Map();
    for (const row of rows) byId.set(row.entry_id, row);
    return byId;
  }

  /**
   * The whole branch, root → leaf, from one light scan of the session.
   * @param {string} sessionId @param {string} leaf @param {boolean} contextOnly
   * @returns {Array<import("../contracts.js").SessionEntry>}
   */
  _getFullBranch(sessionId, leaf, contextOnly) {
    // Light scan: link columns only, no payloads.
    const lightRows = this.prepare(
      "SELECT seq, entry_id, parent_id, kind, created_at FROM kernel_entries WHERE session_id = ?",
    ).all(sessionId);
    const byId = new Map();
    for (const row of lightRows) byId.set(row.entry_id, row);

    const leafRow = byId.get(leaf);
    if (!leafRow) throw new Error(`分支叶条目不存在或不属于该会话：${leaf}`);

    // Walk leaf → root in memory. Same guard order as the row-at-a-time
    // implementation: cycle check → collect → compaction stop → root check →
    // parent lookup. Only the latest summary and its retained suffix
    // contribute to the model request (contextOnly); full history remains
    // available for audit and forks.
    const collected = [];
    const seen = new Set();
    let stopAt = null;
    let cursor = leafRow;
    while (cursor) {
      if (seen.has(cursor.entry_id)) throw new Error(`条目链存在环：${cursor.entry_id}`);
      seen.add(cursor.entry_id);
      collected.push(cursor);
      if (contextOnly && !stopAt && cursor.kind === ENTRY_KINDS.COMPACTION) {
        const compaction = this.getEntry(sessionId, cursor.entry_id);
        stopAt = compaction?.payload?.keepFromEntryId || cursor.entry_id;
      }
      if (stopAt && cursor.entry_id === stopAt) break;
      if (cursor.parent_id === null || cursor.parent_id === undefined) break;
      const parentRow = byId.get(cursor.parent_id);
      if (!parentRow) throw new Error(`条目链断裂，父条目丢失：${cursor.parent_id}`);
      cursor = parentRow;
    }
    collected.reverse(); // root → leaf
    return this._entriesFromLightRows(sessionId, collected);
  }

  /** Build SessionEntry objects (payload fetched + parsed) from light rows, root → leaf order preserved. */
  _entriesFromLightRows(sessionId, collected) {
    const payloads = this._payloadsById(sessionId, collected.map((row) => row.entry_id));
    return collected.map((row) => ({
      seq: Number(row.seq),
      sessionId,
      entryId: row.entry_id,
      parentId: row.parent_id ?? null,
      kind: row.kind,
      payload: payloads.get(row.entry_id) ?? null,
      createdAt: row.created_at,
    }));
  }

  /**
   * Fetch + parse `payload_json` for the given entry ids in one or few
   * `IN (…)` statements (chunks stay far below sqlite's host-parameter limit;
   * the last chunk is padded with an existing id so one prepared text serves
   * every chunk).
   * @param {string} sessionId @param {string[]} entryIds
   * @returns {Map<string, any>} entry id → parsed payload
   */
  _payloadsById(sessionId, entryIds) {
    const payloads = new Map();
    if (!entryIds.length) return payloads;
    const CHUNK = 500;
    for (let start = 0; start < entryIds.length; start += CHUNK) {
      const chunk = entryIds.slice(start, start + CHUNK);
      while (chunk.length < CHUNK) chunk.push(chunk[chunk.length - 1]);
      const placeholders = chunk.map(() => "?").join(",");
      const stmt = this.prepare(
        `SELECT entry_id, payload_json FROM kernel_entries WHERE session_id = ? AND entry_id IN (${placeholders})`,
      );
      for (const row of stmt.all(sessionId, ...chunk)) {
        payloads.set(row.entry_id, parseJson(row.payload_json, null));
      }
    }
    return payloads;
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
    const updatedTs = nowIso();
    this.prepare("UPDATE kernel_sessions SET leaf_entry_id = ?, updated_at = ? WHERE session_id = ?").run(
      entry.entryId,
      updatedTs,
      session.id,
    );
    this._touchSessionLeaf(session.id, entry.entryId, updatedTs);
    return this.getSession(session.id);
  }

  /* ----------------------------------------------------------------- misc */

  /** Close the sqlite handle — only when this store opened it. Idempotent. */
  close() {
    if (this._closed) return;
    this._closed = true;
    try {
      this._stmts.clear();
      this._sessionCache.clear();
      if (this._ownsDb) this.db.close();
    } catch {
      /* closing a already-gone handle must never fail teardown */
    }
  }
}
