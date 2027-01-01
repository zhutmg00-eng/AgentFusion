/**
 * SQLite persistence for AgentFusion (node:sqlite, no third-party deps).
 *
 * Primary tables: harness_sessions / harness_messages / harness_files /
 * harness_subruns (single-harness architecture) plus events, usage, projects
 * and appr_/mem_/skill_ tables owned by their modules. Legacy rooms/dm columns
 * remain in the schema so old databases open without migration loss.
 *
 * Everything lives under DATA_ROOT (default D:\AgentFusion) — see config.js.
 */
import { DatabaseSync } from "node:sqlite";
import fs from "node:fs";
import path from "node:path";
import crypto from "node:crypto";
import { DIRS, assertNotC } from "./config.js";
import { createLogger } from "./log.js";

const log = createLogger("store");

/** Positive-integer env override helper (falls back to the default on garbage). */
function positiveIntEnv(name, fallback) {
  const n = Number(process.env[name]);
  return Number.isFinite(n) && n > 0 ? Math.trunc(n) : fallback;
}

/**
 * Lifecycle window for the append-only `events` table (千会话扩展性).
 *
 * Every turn appends message×2 + state_changed×3+ + updated×3+ (payload = the
 * full session summary) + ~3 rows per tool call, so the table grows without
 * bound and reaches GB size at the 1000-session scale. The retention rule is
 * deliberately CONSERVATIVE — an event survives when it is among the newest
 * `rows` events OR younger than `days` days (union: whichever keeps more).
 * Only rows outside BOTH windows are deleted, always in `batchRows`-sized
 * batches so no long transaction ever blocks a live turn.
 *
 * Consumers (verified): SSE Last-Event-ID replay is clamped to the newest 2000
 * events, the thread-replay REST endpoint reads at most 5000 per thread, and
 * the context monitor reads the newest 1001 per session — all comfortably
 * inside this window. `rows` / `days` are overridable via env for operators.
 */
export const EVENT_RETENTION = Object.freeze({
  rows: positiveIntEnv("FUSION_EVENT_RETENTION_ROWS", 50_000),
  days: positiveIntEnv("FUSION_EVENT_RETENTION_DAYS", 30),
  batchRows: 5_000,
  /** Per-invocation batch cap so a first run on a GB-scale table yields back
   *  the event loop instead of grinding through millions of rows at once. */
  maxBatches: 400,
});

const SCHEMA = `
CREATE TABLE IF NOT EXISTS rooms(
  room_id TEXT PRIMARY KEY,
  title TEXT,
  owner_id TEXT,
  parent_room_id TEXT,
  topic TEXT DEFAULT '',
  context_policy TEXT DEFAULT 'shared',
  status TEXT DEFAULT 'active',
  settings_json TEXT,
  project_id TEXT,
  created_at TEXT,
  updated_at TEXT
);
CREATE TABLE IF NOT EXISTS room_members(
  room_id TEXT NOT NULL,
  bot_id TEXT NOT NULL,
  permissions_json TEXT,
  PRIMARY KEY(room_id, bot_id)
);
CREATE TABLE IF NOT EXISTS room_messages(
  room_id TEXT NOT NULL,
  seq INTEGER NOT NULL,
  speaker TEXT,
  content TEXT,
  kind TEXT DEFAULT 'message',
  ts TEXT,
  PRIMARY KEY(room_id, seq)
);
CREATE TABLE IF NOT EXISTS room_files(
  room_id TEXT NOT NULL,
  file_id TEXT NOT NULL,
  path TEXT,
  description TEXT,
  tags_json TEXT,
  updated_at TEXT,
  PRIMARY KEY(room_id, file_id)
);
CREATE TABLE IF NOT EXISTS pending_notices(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  parent_room_id TEXT,
  child_room_id TEXT,
  kind TEXT,
  text TEXT,
  created_at TEXT,
  drained_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_notices_pending_room
  ON pending_notices(parent_room_id) WHERE drained_at IS NULL;
CREATE TABLE IF NOT EXISTS events(
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  ts REAL,
  topic TEXT,
  sender TEXT,
  payload TEXT,
  thread_id TEXT
);
CREATE INDEX IF NOT EXISTS idx_events_thread ON events(thread_id, seq);
CREATE TABLE IF NOT EXISTS bots(id TEXT PRIMARY KEY, data TEXT);
CREATE TABLE IF NOT EXISTS kv(k TEXT PRIMARY KEY, v TEXT);
CREATE TABLE IF NOT EXISTS tickets(id TEXT PRIMARY KEY, data TEXT);
CREATE TABLE IF NOT EXISTS usage(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  bot_id TEXT, room_id TEXT, model TEXT,
  input_tokens INTEGER, output_tokens INTEGER, ms INTEGER, ts TEXT,
  ttft_ms INTEGER NOT NULL DEFAULT 0,
  tps REAL NOT NULL DEFAULT 0.0,
  cache_read_tokens INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_usage_room ON usage(room_id);
CREATE INDEX IF NOT EXISTS idx_usage_bot ON usage(bot_id);
CREATE INDEX IF NOT EXISTS idx_usage_ts ON usage(ts);
CREATE TABLE IF NOT EXISTS projects(
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  root_path TEXT NOT NULL,
  description TEXT DEFAULT '',
  created_at TEXT,
  updated_at TEXT,
  last_opened_at TEXT
);
CREATE TABLE IF NOT EXISTS dm_messages(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  bot_id TEXT NOT NULL,
  speaker TEXT NOT NULL,
  content TEXT,
  tools_json TEXT,
  telemetry_json TEXT,
  model TEXT,
  project_id TEXT,
  ts TEXT
);
CREATE INDEX IF NOT EXISTS idx_dm_messages_bot ON dm_messages(bot_id, id);
CREATE TABLE IF NOT EXISTS harness_sessions(
  session_id TEXT PRIMARY KEY,
  title TEXT,
  preset TEXT DEFAULT 'collaborate',
  project_id TEXT,
  status TEXT DEFAULT 'active',
  state TEXT DEFAULT 'idle',
  error TEXT,
  model TEXT,
  settings_json TEXT,
  created_at TEXT,
  updated_at TEXT,
  last_message_at TEXT,
  title_source TEXT DEFAULT 'auto',
  title_revision INTEGER NOT NULL DEFAULT 0,
  title_task_json TEXT,
  recap_json TEXT,
  last_opened_at INTEGER,
  last_auto_shown_recap_id TEXT
);
CREATE TABLE IF NOT EXISTS harness_messages(
  session_id TEXT NOT NULL,
  seq INTEGER NOT NULL,
  speaker TEXT,
  content TEXT,
  kind TEXT DEFAULT 'message',
  meta_json TEXT,
  ts TEXT,
  PRIMARY KEY(session_id, seq)
);
CREATE TABLE IF NOT EXISTS harness_files(
  session_id TEXT NOT NULL,
  file_id TEXT NOT NULL,
  path TEXT,
  description TEXT,
  tags_json TEXT,
  updated_at TEXT,
  PRIMARY KEY(session_id, file_id)
);
CREATE TABLE IF NOT EXISTS harness_subruns(
  session_id TEXT NOT NULL,
  run_id TEXT NOT NULL,
  tool_call_id TEXT,
  parent_run_id TEXT,
  agent TEXT,
  task TEXT,
  status TEXT DEFAULT 'running',
  result TEXT,
  error TEXT,
  usage_json TEXT,
  ms INTEGER,
  events_json TEXT,
  created_at TEXT,
  updated_at TEXT,
  PRIMARY KEY(session_id, run_id)
);
CREATE INDEX IF NOT EXISTS idx_harness_subruns_session ON harness_subruns(session_id, created_at);
-- 03-aux-model 辅助服务状态（与 Lane A 的产物表共存）。会话侧字段（title_source /
-- title_revision / title_task_json / recap_json / last_opened_at / last_auto_shown_recap_id）
-- 作为 harness_sessions 的附加列由 _migrate() 幂等补齐（见下）；标题与回顾回写一律走
-- 专用 UPDATE，只改自己的列，不触碰 last_message_at / updated_at（会话排序不变）。
-- 任务复盘：每个（会话, 任务）至多一条尝试记录，状态 queued/running/done/failed/skipped。
CREATE TABLE IF NOT EXISTS harness_task_reflections(
  session_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  status TEXT NOT NULL,
  reason TEXT,
  candidate_id TEXT,
  queued_at INTEGER,
  started_at INTEGER,
  done_at INTEGER,
  failed_at INTEGER,
  PRIMARY KEY(session_id, task_id)
);
-- 复盘候选：问题 / 证据 / 改进建议，等待用户确认（pending → confirmed / dismissed）。
CREATE TABLE IF NOT EXISTS harness_reflection_candidates(
  candidate_id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  status TEXT NOT NULL,
  data_json TEXT,
  created_at INTEGER,
  updated_at INTEGER
);
CREATE INDEX IF NOT EXISTS idx_reflection_candidates_session
  ON harness_reflection_candidates(session_id, created_at);
CREATE TABLE IF NOT EXISTS artifacts(
  artifact_id TEXT PRIMARY KEY,
  project_id TEXT,
  session_id TEXT NOT NULL,
  file_id TEXT NOT NULL,
  path TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  type TEXT NOT NULL DEFAULT 'file',
  status TEXT NOT NULL DEFAULT 'active',
  source TEXT NOT NULL DEFAULT 'agent',
  description TEXT NOT NULL DEFAULT '',
  current_version INTEGER NOT NULL DEFAULT 0,
  version_count INTEGER NOT NULL DEFAULT 0,
  availability_state TEXT NOT NULL DEFAULT 'unknown',
  available_version INTEGER,
  available_storage TEXT,
  availability_checked_at TEXT,
  created_at TEXT,
  updated_at TEXT,
  last_delivered_at TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_artifacts_session_file_project ON artifacts(session_id, file_id, COALESCE(project_id, ''));
CREATE INDEX IF NOT EXISTS idx_artifacts_session_file_lookup ON artifacts(session_id, file_id);
CREATE INDEX IF NOT EXISTS idx_artifacts_project ON artifacts(project_id, last_delivered_at);
-- Availability columns and their dependent index are installed, in order, by _migrate().
CREATE TABLE IF NOT EXISTS artifact_versions(
  artifact_id TEXT NOT NULL,
  version INTEGER NOT NULL,
  turn_id TEXT,
  message_seq INTEGER,
  storage_path TEXT NOT NULL DEFAULT '',
  file_id TEXT,
  path TEXT NOT NULL DEFAULT '',
  content_hash TEXT NOT NULL,
  size INTEGER NOT NULL DEFAULT 0,
  note TEXT,
  created_at TEXT,
  PRIMARY KEY(artifact_id, version)
);
CREATE TABLE IF NOT EXISTS artifact_events(
  event_key TEXT PRIMARY KEY,
  artifact_id TEXT,
  kind TEXT NOT NULL DEFAULT 'deliver',
  created_at TEXT
);
CREATE TABLE IF NOT EXISTS harness_turn_changes(
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  turn_id TEXT NOT NULL,
  message_seq INTEGER,
  project_id TEXT,
  project_root TEXT,
  is_git INTEGER NOT NULL DEFAULT 0,
  turn_status TEXT NOT NULL DEFAULT 'completed',
  capture_status TEXT NOT NULL DEFAULT 'complete',
  summary_state TEXT NOT NULL DEFAULT 'no_changes',
  controlled_count INTEGER NOT NULL DEFAULT 0,
  unattributed_count INTEGER NOT NULL DEFAULT 0,
  warnings_json TEXT NOT NULL DEFAULT '[]',
  entries_json TEXT NOT NULL DEFAULT '[]',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_harness_turn_changes_session ON harness_turn_changes(session_id, created_at DESC);
CREATE TABLE IF NOT EXISTS harness_goal_checklists(
  session_id TEXT PRIMARY KEY,
  contract_status TEXT NOT NULL DEFAULT 'agreed',
  plan_artifact_id TEXT,
  plan_version INTEGER,
  workspace_revision INTEGER NOT NULL DEFAULT 0,
  criteria_json TEXT NOT NULL DEFAULT '[]',
  updated_at INTEGER NOT NULL
);
`;

function nowIso() {
  return new Date().toISOString();
}

export function makeId(bytes = 6) {
  return crypto.randomBytes(bytes).toString("hex");
}

function parseJson(value, fallback) {
  if (value === null || value === undefined || value === "") return fallback;
  try {
    return JSON.parse(value);
  } catch {
    return fallback;
  }
}

function json(value) {
  try {
    return JSON.stringify(value ?? null);
  } catch {
    return "null";
  }
}

/** Default permission object for a room member (matches the vision + old harness). */
export function defaultPermissions(overrides = {}) {
  return {
    can_speak: true,
    context_access: "full",
    can_create_subgroup: false,
    can_use_browser: false,
    can_use_computer: false,
    allowed_tool_overrides: null,
    ...overrides,
  };
}

export class Store {
  /** @param {string} [dbPath] */
  constructor(dbPath = DIRS.dbFile) {
    this.dbPath = assertNotC(dbPath, "sqlite db");
    fs.mkdirSync(path.dirname(this.dbPath), { recursive: true });
    this.db = new DatabaseSync(this.dbPath);
    this.db.exec("PRAGMA journal_mode = WAL");
    this.db.exec("PRAGMA synchronous = NORMAL");
    this.db.exec("PRAGMA foreign_keys = OFF");
    this.db.exec(SCHEMA);
    this._migrate();
    this._stmts = new Map();
    log.info("database ready at", this.dbPath);
  }

  prepare(sql) {
    let stmt = this._stmts.get(sql);
    if (!stmt) {
      stmt = this.db.prepare(sql);
      this._stmts.set(sql, stmt);
    }
    return stmt;
  }

  /**
   * 轻量迁移：给已存在的旧库补列。
   *
   * 为什么不用版本号表：fusion 的库经常被就地升级（用户不会重装），
   * `ALTER TABLE … ADD COLUMN` 在 SQLite 里是幂等且便宜的，靠 PRAGMA 探测列名比维护
   * schema_version 更不容易漏。新增列时记得同时改上面的 CREATE TABLE（新库走快路径）。
   */
  _migrate() {
    const addColumn = (table, column, ddl) => {
      const cols = this.db.prepare(`PRAGMA table_info(${table})`).all().map((c) => c.name);
      if (!cols.includes(column)) {
        this.db.exec(`ALTER TABLE ${table} ADD COLUMN ${ddl}`);
        return true;
      }
      return false;
    };
    // 房间级设置（disabled_toolsets / context budget …），JSON。
    addColumn("rooms", "settings_json", "settings_json TEXT");
    addColumn("rooms", "project_id", "project_id TEXT");
    // 遥测指标与缓存 Token 统计
    addColumn("usage", "ttft_ms", "ttft_ms INTEGER NOT NULL DEFAULT 0");
    addColumn("usage", "tps", "tps REAL NOT NULL DEFAULT 0.0");
    addColumn("usage", "cache_read_tokens", "cache_read_tokens INTEGER NOT NULL DEFAULT 0");
    addColumn("usage", "cache_write_tokens", "cache_write_tokens INTEGER NOT NULL DEFAULT 0");
    // 索引加速长任务与历史遥测查询
    this.db.exec("CREATE INDEX IF NOT EXISTS idx_usage_room ON usage(room_id)");
    this.db.exec("CREATE INDEX IF NOT EXISTS idx_usage_bot ON usage(bot_id)");
    this.db.exec("CREATE INDEX IF NOT EXISTS idx_usage_ts ON usage(ts)");
    this.db.exec("CREATE INDEX IF NOT EXISTS idx_dm_messages_bot ON dm_messages(bot_id, id)");
    // 03-aux-model 辅助服务状态（老库幂等补列；新库由 CREATE TABLE 直接带上）。
    const addedTitleSource = addColumn("harness_sessions", "title_source", "title_source TEXT DEFAULT 'auto'");
    addColumn("harness_sessions", "title_revision", "title_revision INTEGER NOT NULL DEFAULT 0");
    addColumn("harness_sessions", "title_task_json", "title_task_json TEXT");
    addColumn("harness_sessions", "recap_json", "recap_json TEXT");
    addColumn("harness_sessions", "last_opened_at", "last_opened_at INTEGER");
    addColumn("harness_sessions", "last_auto_shown_recap_id", "last_auto_shown_recap_id TEXT");
    if (addedTitleSource) {
      // BUG-08：pre-aux 老库已有非空标题来源未知（可能为用户手动重命名），
      // 升级时必须标记为 legacy 锁定，绝不能标成可被自动覆盖的 auto。
      this.db.exec("UPDATE harness_sessions SET title_source = 'legacy' WHERE TRIM(COALESCE(title, '')) != ''");
    }
    this.db.exec("CREATE INDEX IF NOT EXISTS idx_reflection_candidates_session ON harness_reflection_candidates(session_id, created_at)");
    // BUG-06：安全无损迁移旧 (session_id, file_id) 唯一索引为按项目隔离的唯一索引，
    // 同一会话切换项目 A→B 后交付同文件可独立存为项目 B 的产物而不篡改项目 A。
    this.db.exec("DROP INDEX IF EXISTS idx_artifacts_session_file");
    this.db.exec("CREATE UNIQUE INDEX IF NOT EXISTS idx_artifacts_session_file_project ON artifacts(session_id, file_id, COALESCE(project_id, ''))");
    this.db.exec("CREATE INDEX IF NOT EXISTS idx_artifacts_session_file_lookup ON artifacts(session_id, file_id)");
    // BUG-13：缓存产物可用性摘要与复合索引，避免首页/项目列表同步扫描全历史版本与全量读盘。
    addColumn("artifacts", "availability_state", "availability_state TEXT NOT NULL DEFAULT 'unknown'");
    addColumn("artifacts", "available_version", "available_version INTEGER");
    addColumn("artifacts", "available_storage", "available_storage TEXT");
    addColumn("artifacts", "availability_checked_at", "availability_checked_at TEXT");
    this.db.exec("CREATE INDEX IF NOT EXISTS idx_artifacts_home ON artifacts(status, availability_state, project_id, last_delivered_at DESC, created_at DESC)");
  }

  close() {
    try {
      this._stmts.clear();
      this.db.close();
    } catch (err) {
      log.warn("close failed", err?.message || err);
    }
  }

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

  /* ------------------------------------------------------------------ bots */

  listBots() {
    return this.prepare("SELECT data FROM bots ORDER BY rowid ASC")
      .all()
      .map((r) => parseJson(r.data, null))
      .filter(Boolean);
  }

  getBot(id) {
    const row = this.prepare("SELECT data FROM bots WHERE id = ?").get(String(id));
    return row ? parseJson(row.data, null) : null;
  }

  upsertBot(bot) {
    if (!bot || !bot.id) throw new Error("bot.id is required");
    this.prepare(
      "INSERT INTO bots(id, data) VALUES(?, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data",
    ).run(String(bot.id), json(bot));
    return bot;
  }

  deleteBot(id) {
    this.prepare("DELETE FROM bots WHERE id = ?").run(String(id));
  }

  /* ----------------------------------------------------------------- rooms */

  _roomFromRow(row) {
    if (!row) return null;
    return {
      room_id: row.room_id,
      title: row.title || "",
      owner_id: row.owner_id || null,
      parent_room_id: row.parent_room_id || null,
      topic: row.topic || "",
      context_policy: row.context_policy || "shared",
      status: row.status || "active",
      settings: parseJson(row.settings_json, {}) || {},
      project_id: row.project_id || null,
      created_at: row.created_at || "",
      updated_at: row.updated_at || "",
    };
  }

  listRooms() {
    return this.prepare("SELECT * FROM rooms ORDER BY created_at DESC").all().map((r) => this._roomFromRow(r));
  }

  getRoom(roomId) {
    return this._roomFromRow(this.prepare("SELECT * FROM rooms WHERE room_id = ?").get(String(roomId)));
  }

  upsertRoom(room) {
    if (!room || !room.room_id) throw new Error("room.room_id is required");
    const ts = nowIso();
    const existing = this.getRoom(room.room_id);
    const projectId = room.project_id !== undefined
      ? (room.project_id ? String(room.project_id) : null)
      : (existing?.project_id ?? null);
    this.prepare(
      `INSERT INTO rooms(room_id,title,owner_id,parent_room_id,topic,context_policy,status,settings_json,project_id,created_at,updated_at)
       VALUES(?,?,?,?,?,?,?,?,?,?,?)
       ON CONFLICT(room_id) DO UPDATE SET
         title = excluded.title, owner_id = excluded.owner_id,
         parent_room_id = excluded.parent_room_id, topic = excluded.topic,
         context_policy = excluded.context_policy, status = excluded.status,
         settings_json = excluded.settings_json,
         project_id = excluded.project_id,
         updated_at = excluded.updated_at`,
    ).run(
      String(room.room_id),
      String(room.title ?? ""),
      room.owner_id ? String(room.owner_id) : null,
      room.parent_room_id ? String(room.parent_room_id) : null,
      String(room.topic ?? ""),
      String(room.context_policy ?? "shared"),
      String(room.status ?? "active"),
      room.settings && typeof room.settings === "object" ? json(room.settings) : null,
      projectId,
      room.created_at || existing?.created_at || ts,
      room.updated_at || ts,
    );
    return this.getRoom(room.room_id);
  }

  setRoomStatus(roomId, status) {
    this.prepare("UPDATE rooms SET status = ?, updated_at = ? WHERE room_id = ?").run(
      String(status),
      nowIso(),
      String(roomId),
    );
    return this.getRoom(roomId);
  }

  /** Bump updated_at (turns / edits). */
  touchRoom(roomId) {
    this.prepare("UPDATE rooms SET updated_at = ? WHERE room_id = ?").run(nowIso(), String(roomId));
  }

  deleteRoom(roomId) {
    const id = String(roomId);
    this.tx(() => {
      this.prepare("DELETE FROM room_members WHERE room_id = ?").run(id);
      this.prepare("DELETE FROM room_messages WHERE room_id = ?").run(id);
      this.prepare("DELETE FROM room_files WHERE room_id = ?").run(id);
      this.prepare("DELETE FROM rooms WHERE room_id = ?").run(id);
      // 旧版证据记录表（已移除模块懒建）：表不存在时忽略，避免旧库清理失败。
      try {
        this.prepare("DELETE FROM ev_records WHERE room_id = ?").run(id);
      } catch {
        /* ev_records 尚未创建 */
      }
    });
  }

  /* --------------------------------------------------------- room members */

  listRoomMembers(roomId) {
    return this.prepare("SELECT room_id, bot_id, permissions_json FROM room_members WHERE room_id = ? ORDER BY rowid ASC")
      .all(String(roomId))
      .map((r) => ({
        room_id: r.room_id,
        bot_id: r.bot_id,
        permissions: parseJson(r.permissions_json, defaultPermissions()),
      }));
  }

  setRoomMembers(roomId, members = []) {
    const id = String(roomId);
    this.tx(() => {
      this.prepare("DELETE FROM room_members WHERE room_id = ?").run(id);
      const ins = this.prepare("INSERT INTO room_members(room_id, bot_id, permissions_json) VALUES(?,?,?)");
      for (const m of members) {
        const botId = typeof m === "string" ? m : m.bot_id || m.id;
        if (!botId) continue;
        const perms = (typeof m === "object" && m.permissions) || defaultPermissions();
        ins.run(id, String(botId), json(perms));
      }
    });
    return this.listRoomMembers(id);
  }

  setMemberPermissions(roomId, botId, permissions) {
    const row = this.prepare("SELECT permissions_json FROM room_members WHERE room_id = ? AND bot_id = ?").get(
      String(roomId),
      String(botId),
    );
    const next = { ...defaultPermissions(), ...(parseJson(row?.permissions_json, {}) || {}), ...(permissions || {}) };
    if (row) {
      this.prepare("UPDATE room_members SET permissions_json = ? WHERE room_id = ? AND bot_id = ?").run(
        json(next),
        String(roomId),
        String(botId),
      );
    } else {
      this.prepare("INSERT INTO room_members(room_id, bot_id, permissions_json) VALUES(?,?,?)").run(
        String(roomId),
        String(botId),
        json(next),
      );
    }
    return next;
  }

  removeRoomMember(roomId, botId) {
    this.prepare("DELETE FROM room_members WHERE room_id = ? AND bot_id = ?").run(String(roomId), String(botId));
  }

  /* -------------------------------------------------------- room messages */

  nextRoomSeq(roomId) {
    const row = this.prepare("SELECT COALESCE(MAX(seq),0) AS m FROM room_messages WHERE room_id = ?").get(String(roomId));
    return Number(row?.m || 0) + 1;
  }

  appendRoomMessage(roomId, { speaker, content, kind = "message", ts } = {}) {
    const id = String(roomId);
    const seq = this.nextRoomSeq(id);
    const stamp = ts || nowIso();
    this.prepare("INSERT INTO room_messages(room_id, seq, speaker, content, kind, ts) VALUES(?,?,?,?,?,?)").run(
      id,
      seq,
      String(speaker ?? "system"),
      String(content ?? ""),
      String(kind || "message"),
      stamp,
    );
    this.touchRoom(id);
    return { room_id: id, seq, speaker: speaker ?? "system", content: content ?? "", kind, ts: stamp };
  }

  // HTTP history is head-first / after a cursor; context assembly still needs newest N.
  listRoomMessagePage(roomId, { afterSeq = 0, limit = 500 } = {}) {
    if (limit === 0) return [];
    const id = String(roomId);
    return afterSeq > 0
      ? this.prepare("SELECT seq,speaker,content,kind,ts FROM room_messages WHERE room_id = ? AND seq > ? ORDER BY seq ASC LIMIT ?").all(id, afterSeq, limit)
      : this.prepare("SELECT seq,speaker,content,kind,ts FROM room_messages WHERE room_id = ? ORDER BY seq ASC LIMIT ?").all(id, limit);
  }

  listRoomMessages(roomId, limit = 500) {
    let rows;
    if (limit && Number(limit) > 0) {
      rows = this.prepare(`
        SELECT * FROM (
          SELECT * FROM room_messages WHERE room_id = ? ORDER BY seq DESC LIMIT ?
        ) ORDER BY seq ASC
      `).all(String(roomId), Number(limit));
    } else {
      rows = this.prepare("SELECT * FROM room_messages WHERE room_id = ? ORDER BY seq ASC").all(String(roomId));
    }
    return rows.map((r) => ({
      room_id: r.room_id,
      seq: Number(r.seq),
      speaker: r.speaker,
      content: r.content,
      kind: r.kind,
      ts: r.ts,
    }));
  }

  /* ----------------------------------------------------------- room files */

  upsertRoomFile(roomId, file) {
    const id = String(roomId);
    const rec = {
      room_id: id,
      file_id: String(file.file_id),
      path: String(file.path ?? ""),
      description: String(file.description ?? ""),
      tags: Array.isArray(file.tags) ? file.tags : parseJson(file.tags_json, []),
      updated_at: file.updated_at || nowIso(),
    };
    this.prepare(
      `INSERT INTO room_files(room_id, file_id, path, description, tags_json, updated_at)
       VALUES(?,?,?,?,?,?)
       ON CONFLICT(room_id, file_id) DO UPDATE SET
         path = excluded.path, description = excluded.description,
         tags_json = excluded.tags_json, updated_at = excluded.updated_at`,
    ).run(id, rec.file_id, rec.path, rec.description, json(rec.tags), rec.updated_at);
    return rec;
  }

  getRoomFile(roomId, fileId) {
    const row = this.prepare("SELECT * FROM room_files WHERE room_id = ? AND file_id = ?").get(String(roomId), String(fileId));
    if (!row) return null;
    return {
      room_id: row.room_id,
      file_id: row.file_id,
      path: row.path,
      description: row.description || "",
      tags: parseJson(row.tags_json, []),
      updated_at: row.updated_at,
    };
  }

  listRoomFiles(roomId) {
    return this.prepare("SELECT * FROM room_files WHERE room_id = ? ORDER BY updated_at ASC")
      .all(String(roomId))
      .map((row) => ({
        room_id: row.room_id,
        file_id: row.file_id,
        path: row.path,
        description: row.description || "",
        tags: parseJson(row.tags_json, []),
        updated_at: row.updated_at,
      }));
  }

  deleteRoomFile(roomId, fileId) {
    this.prepare("DELETE FROM room_files WHERE room_id = ? AND file_id = ?").run(String(roomId), String(fileId));
  }

  /* -------------------------------------------------------- pending notices */

  addNotice({ parent_room_id, child_room_id = null, kind = "info", text = "" }) {
    const ts = nowIso();
    this.prepare(
      "INSERT INTO pending_notices(parent_room_id, child_room_id, kind, text, created_at, drained_at) VALUES(?,?,?,?,?,NULL)",
    ).run(String(parent_room_id), child_room_id ? String(child_room_id) : null, String(kind), String(text), ts);
    return { parent_room_id, child_room_id, kind, text, created_at: ts };
  }

  /** Returns undrained notices for a room and marks them drained. */
  drainNotices(roomId) {
    const id = String(roomId);
    const rows = this.prepare("SELECT * FROM pending_notices WHERE parent_room_id = ? AND drained_at IS NULL ORDER BY id ASC")
      .all(id);
    if (rows.length) {
      const stamp = nowIso();
      const upd = this.prepare("UPDATE pending_notices SET drained_at = ? WHERE id = ?");
      for (const r of rows) upd.run(stamp, r.id);
    }
    return rows.map((r) => ({
      id: r.id,
      parent_room_id: r.parent_room_id,
      child_room_id: r.child_room_id,
      kind: r.kind,
      text: r.text,
      created_at: r.created_at,
    }));
  }

  listNotices(roomId, { includeDrained = false } = {}) {
    const sql = includeDrained
      ? "SELECT * FROM pending_notices WHERE parent_room_id = ? ORDER BY id ASC"
      : "SELECT * FROM pending_notices WHERE parent_room_id = ? AND drained_at IS NULL ORDER BY id ASC";
    return this.prepare(sql).all(String(roomId));
  }

  /* -------------------------------------------------------------------- kv */

  getKV(key, fallback = null) {
    const row = this.prepare("SELECT v FROM kv WHERE k = ?").get(String(key));
    if (!row) return fallback;
    return parseJson(row.v, fallback);
  }

  setKV(key, value) {
    this.prepare("INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v = excluded.v").run(
      String(key),
      json(value),
    );
    return value;
  }

  /* ---------------------------------------------------------------- events */

  appendEvent(evt) {
    const info = this.prepare("INSERT INTO events(ts, topic, sender, payload, thread_id) VALUES(?,?,?,?,?)").run(
      Number(evt.ts ?? Date.now() / 1000),
      String(evt.topic ?? ""),
      String(evt.sender ?? "system"),
      json(evt.payload ?? {}),
      evt.thread_id === undefined || evt.thread_id === null ? null : String(evt.thread_id),
    );
    return Number(info.lastInsertRowid);
  }

  listEvents({ thread_id = undefined, after_seq = 0, limit = 2000 } = {}) {
    const max = Math.max(1, Math.min(Number(limit) || 2000, 20000));
    const after = Number(after_seq) || 0;
    const rows =
      thread_id === undefined || thread_id === null
        ? this.prepare("SELECT * FROM events WHERE seq > ? ORDER BY seq ASC LIMIT ?").all(after, max)
        : this.prepare("SELECT * FROM events WHERE thread_id = ? AND seq > ? ORDER BY seq ASC LIMIT ?").all(
            String(thread_id),
            after,
            max,
          );
    return rows.map((r) => ({
      seq: Number(r.seq),
      ts: Number(r.ts),
      topic: r.topic,
      sender: r.sender,
      payload: parseJson(r.payload, {}),
      thread_id: r.thread_id,
    }));
  }

  /** Context-relevant events for one harness session (usage, compaction, tool health). */
  listSessionContextEvents(sessionId, limit = 1001) {
    const max = Math.max(1, Math.min(Number(limit) || 1001, 5001));
    const rows = this.prepare(`SELECT seq, ts, topic, sender, payload, thread_id
      FROM events WHERE thread_id = ? AND (
        topic LIKE 'harness.%.request_usage' OR topic LIKE 'harness.%.context_compacted'
        OR topic LIKE 'harness.%.tool_invoked' OR topic LIKE 'harness.%.tool_result'
        OR topic LIKE 'harness.%.tool_blocked'
        OR (topic LIKE 'harness.%.tool_accuracy' AND json_extract(payload, '$.type') = 'loop_prevented'))
      ORDER BY seq DESC LIMIT ?`).all(`session:${sessionId}`, max);
    return rows.reverse().map((r) => ({ ...r, seq: Number(r.seq), ts: Number(r.ts), payload: parseJson(r.payload, {}) }));
  }

  lastEventSeq() {
    const row = this.prepare("SELECT COALESCE(MAX(seq),0) AS m FROM events").get();
    return Number(row?.m || 0);
  }

  /**
   * Delete every event row of one thread (harness session lifecycle: the thread
   * `session:<id>` dies with its session). Batched like pruneEvents so a thread
   * with very many rows never produces one long transaction. Returns the number
   * of rows removed.
   */
  deleteThreadEvents(threadId) {
    const id = String(threadId ?? "");
    if (!id) return 0;
    const del = this.prepare(
      "DELETE FROM events WHERE seq IN (SELECT seq FROM events WHERE thread_id = ? ORDER BY seq ASC LIMIT ?)",
    );
    let deleted = 0;
    for (let i = 0; i < EVENT_RETENTION.maxBatches; i += 1) {
      const info = del.run(id, EVENT_RETENTION.batchRows);
      const n = Number(info?.changes || 0);
      deleted += n;
      if (n < EVENT_RETENTION.batchRows) break;
    }
    return deleted;
  }

  /**
   * Conservative lifecycle sweep of the events table — see EVENT_RETENTION.
   *
   * Semantics: keep the union of (newest `rows` events) and (events younger
   * than `days` days); delete only what falls outside both windows. Idempotent:
   * a second run finds nothing to delete. Watermark/progress land in the kv
   * table (`events_pruned_total` / `events_prune_last`) so operators and the
   * hourly sweep can report what happened.
   *
   * @param {{rows?:number, days?:number, batchRows?:number, maxBatches?:number}} [options]
   * @returns {{deleted:number, batches:number, before:number, after:number,
   *            cutoff_seq:number, cutoff_ts:number|null}}
   */
  pruneEvents(options = {}) {
    const num = (value, fallback, min) =>
      value === undefined || value === null ? fallback : Math.max(min, Math.trunc(Number(value) || 0));
    const cfg = {
      rows: Math.max(1, num(options.rows, EVENT_RETENTION.rows, 1)),
      days: num(options.days, EVENT_RETENTION.days, 0),
      batchRows: Math.max(1, num(options.batchRows, EVENT_RETENTION.batchRows, 1)),
      maxBatches: Math.max(1, num(options.maxBatches, EVENT_RETENTION.maxBatches, 1)),
    };
    const before = Number(this.prepare("SELECT COUNT(*) AS n FROM events").get()?.n || 0);
    const report = { deleted: 0, batches: 0, before, after: before, cutoff_seq: 0, cutoff_ts: null };
    // Anchor = the `rows`-th newest event. Everything strictly newer is inside
    // the row window and untouchable; fewer than `rows` events → nothing to do.
    const anchor = this.prepare("SELECT seq FROM events ORDER BY seq DESC LIMIT 1 OFFSET ?").get(cfg.rows - 1);
    const cutoffSeq = anchor ? Number(anchor.seq) : 0;
    report.cutoff_seq = cutoffSeq;
    if (cutoffSeq < 1) return report;
    const cutoffTs = Date.now() / 1000 - cfg.days * 86400;
    report.cutoff_ts = cutoffTs;
    const del = this.prepare(
      "DELETE FROM events WHERE seq IN (SELECT seq FROM events WHERE seq < ? AND ts <= ? ORDER BY seq ASC LIMIT ?)",
    );
    for (let i = 0; i < cfg.maxBatches; i += 1) {
      const info = del.run(cutoffSeq, cutoffTs, cfg.batchRows);
      const n = Number(info?.changes || 0);
      if (!n) break;
      report.deleted += n;
      report.batches += 1;
      if (n < cfg.batchRows) break;
    }
    if (report.deleted > 0) {
      report.after = Number(this.prepare("SELECT COUNT(*) AS n FROM events").get()?.n || 0);
      const prior = Number(this.getKV("events_pruned_total", 0)) || 0;
      this.setKV("events_pruned_total", prior + report.deleted);
      this.setKV("events_prune_last", {
        at: nowIso(),
        deleted: report.deleted,
        remaining: report.after,
        cutoff_seq: cutoffSeq,
      });
      // Recycle WAL space created by the mass delete; PASSIVE never blocks writers.
      try {
        this.db.exec("PRAGMA wal_checkpoint(PASSIVE)");
      } catch {
        /* best effort */
      }
    }
    return report;
  }

  /* ---------------------------------------------------------------- usage */

  addUsage({
    bot_id = null,
    botId = null,
    room_id = null,
    roomId = null,
    model = null,
    input_tokens = 0,
    output_tokens = 0,
    cache_read_tokens = 0,
    cache_write_tokens = 0,
    ms = 0,
    ttft_ms = 0,
    tps = 0,
  } = {}) {
    const finalBotId = bot_id ?? botId;
    const finalRoomId = room_id ?? roomId;
    this.prepare(
      `INSERT INTO usage(bot_id, room_id, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, ms, ttft_ms, tps, ts)
       VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
    ).run(
      finalBotId ? String(finalBotId) : null,
      finalRoomId ? String(finalRoomId) : null,
      model ? String(model) : null,
      Number(input_tokens) || 0,
      Number(output_tokens) || 0,
      Number(cache_read_tokens) || 0,
      Number(cache_write_tokens) || 0,
      Number(ms) || 0,
      Number(ttft_ms) || 0,
      Number(tps) || 0,
      nowIso(),
    );
  }

  usageSummary({ allFields = false, roomId = null } = {}) {
    const whereClause = roomId ? "WHERE room_id = ?" : "";
    const params = roomId ? [String(roomId)] : [];
    const totals = this.prepare(`
      SELECT COUNT(*) AS calls,
             COALESCE(SUM(input_tokens),0) AS input,
             COALESCE(SUM(output_tokens),0) AS output,
             COALESCE(SUM(cache_read_tokens),0) AS cache_read,
             COALESCE(SUM(cache_write_tokens),0) AS cache_write,
             COALESCE(SUM(ms),0) AS ms,
             COALESCE(AVG(CASE WHEN ttft_ms > 0 THEN ttft_ms ELSE NULL END), 0) AS avg_ttft_ms,
             COALESCE(AVG(CASE WHEN tps > 0 THEN tps ELSE NULL END), 0) AS avg_tps
        FROM usage
        ${whereClause}
    `).get(...params);

    const calls = Number(totals.calls || 0);
    if (calls === 0 && !allFields) {
      return {
        calls: 0,
        input_tokens: 0,
        output_tokens: 0,
        total_tokens: 0,
        ms: 0,
        by_bot: [],
      };
    }

    const byBot = this.prepare(`
      SELECT bot_id,
             COUNT(*) AS calls,
             COALESCE(SUM(input_tokens),0) AS input,
             COALESCE(SUM(output_tokens),0) AS output,
             COALESCE(SUM(cache_read_tokens),0) AS cache_read,
             COALESCE(SUM(cache_write_tokens),0) AS cache_write,
             COALESCE(SUM(ms),0) AS ms,
             COALESCE(AVG(CASE WHEN ttft_ms > 0 THEN ttft_ms ELSE NULL END), 0) AS avg_ttft_ms,
             COALESCE(AVG(CASE WHEN tps > 0 THEN tps ELSE NULL END), 0) AS avg_tps
        FROM usage
        ${whereClause}
       GROUP BY bot_id
       ORDER BY calls DESC
    `).all(...params);

    return {
      calls,
      input_tokens: Number(totals.input || 0),
      output_tokens: Number(totals.output || 0),
      cache_read: Number(totals.cache_read || 0),
      cache_read_tokens: Number(totals.cache_read || 0),
      cache_write: Number(totals.cache_write || 0),
      cache_write_tokens: Number(totals.cache_write || 0),
      total_tokens: Number(totals.input || 0) + Number(totals.output || 0),
      ms: Number(totals.ms || 0),
      avg_ttft_ms: Math.round(Number(totals.avg_ttft_ms || 0)),
      avg_tps: Number(Number(totals.avg_tps || 0).toFixed(1)),
      by_bot: byBot.map((r) => ({
        bot_id: r.bot_id,
        calls: Number(r.calls),
        input_tokens: Number(r.input),
        output_tokens: Number(r.output),
        cache_read: Number(r.cache_read || 0),
        cache_read_tokens: Number(r.cache_read || 0),
        cache_write: Number(r.cache_write || 0),
        cache_write_tokens: Number(r.cache_write || 0),
        ms: Number(r.ms),
        avg_ttft_ms: Math.round(Number(r.avg_ttft_ms || 0)),
        avg_tps: Number(Number(r.avg_tps || 0).toFixed(1)),
      })),
    };
  }

  /* -------------------------------------------------------------- tickets */

  createTicket(ticket) {
    const id = ticket.id || makeId(6);
    const rec = { id, created_at: nowIso(), ...ticket, id };
    this.prepare("INSERT INTO tickets(id, data) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET data = excluded.data").run(
      String(id),
      json(rec),
    );
    return rec;
  }

  updateTicket(id, patch = {}) {
    const row = this.prepare("SELECT data FROM tickets WHERE id = ?").get(String(id));
    const rec = { ...(parseJson(row?.data, {}) || {}), ...patch, id: String(id) };
    this.prepare("INSERT INTO tickets(id, data) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET data = excluded.data").run(
      String(id),
      json(rec),
    );
    return rec;
  }

  getTicket(id) {
    const row = this.prepare("SELECT data FROM tickets WHERE id = ?").get(String(id));
    return row ? parseJson(row.data, null) : null;
  }

  listTickets(limit = 50) {
    return this.prepare("SELECT data FROM tickets ORDER BY rowid DESC LIMIT ?")
      .all(Math.max(1, Number(limit) || 50))
      .map((r) => parseJson(r.data, null))
      .filter(Boolean);
  }

  /* ------------------------------------------------------------- projects */

  _projectFromRow(row) {
    if (!row) return null;
    return {
      id: row.id,
      name: row.name || "",
      root_path: row.root_path || "",
      description: row.description || "",
      created_at: row.created_at || "",
      updated_at: row.updated_at || "",
      last_opened_at: row.last_opened_at || "",
    };
  }

  listProjects() {
    return this.prepare(
      "SELECT * FROM projects ORDER BY COALESCE(last_opened_at, updated_at, created_at) DESC, created_at DESC",
    )
      .all()
      .map((r) => this._projectFromRow(r));
  }

  getProject(id) {
    if (!id) return null;
    return this._projectFromRow(this.prepare("SELECT * FROM projects WHERE id = ?").get(String(id)));
  }

  createProject({ id = null, name, root_path, description = "" } = {}) {
    if (!root_path) throw new Error("project.root_path is required");
    const ts = nowIso();
    const pid = id ? String(id) : `proj_${makeId(4)}`;
    const cleanName = String(name || "").trim() || path.basename(String(root_path)) || pid;
    this.prepare(
      `INSERT INTO projects(id, name, root_path, description, created_at, updated_at, last_opened_at)
       VALUES(?,?,?,?,?,?,?)`,
    ).run(pid, cleanName, String(root_path), String(description || ""), ts, ts, ts);
    return this.getProject(pid);
  }

  updateProject(id, patch = {}) {
    const existing = this.getProject(id);
    if (!existing) return null;
    const next = {
      ...existing,
      name: typeof patch.name === "string" && patch.name.trim() ? patch.name.trim() : existing.name,
      root_path: typeof patch.root_path === "string" && patch.root_path.trim() ? patch.root_path.trim() : existing.root_path,
      description: typeof patch.description === "string" ? patch.description : existing.description,
      updated_at: nowIso(),
      last_opened_at: patch.last_opened_at || existing.last_opened_at || nowIso(),
    };
    this.prepare(
      "UPDATE projects SET name = ?, root_path = ?, description = ?, updated_at = ?, last_opened_at = ? WHERE id = ?",
    ).run(next.name, next.root_path, next.description, next.updated_at, next.last_opened_at, String(id));
    return this.getProject(id);
  }

  deleteProject(id) {
    const pid = String(id);
    this.prepare("DELETE FROM projects WHERE id = ?").run(pid);
    this.prepare("UPDATE rooms SET project_id = NULL WHERE project_id = ?").run(pid);
    if (this.getActiveProjectId() === pid) {
      const remaining = this.listProjects();
      this.setActiveProjectId(remaining[0]?.id || null);
    }
    return true;
  }

  getActiveProjectId() {
    const val = this.getKV("active_project_id", null);
    return val ? String(val) : null;
  }

  setActiveProjectId(id) {
    const clean = id ? String(id) : null;
    this.setKV("active_project_id", clean);
    if (clean) {
      try {
        this.prepare("UPDATE projects SET last_opened_at = ? WHERE id = ?").run(nowIso(), clean);
      } catch {
        /* ignore */
      }
    }
    return clean;
  }

  /* ---------------------------------------------------------- dm messages */

  _dmFromRow(row) {
    if (!row) return null;
    return {
      id: Number(row.id),
      bot_id: row.bot_id,
      speaker: row.speaker,
      content: row.content || "",
      tools: parseJson(row.tools_json, []) || [],
      telemetry: parseJson(row.telemetry_json, null),
      model: row.model || "",
      project_id: row.project_id || null,
      ts: row.ts || "",
    };
  }

  appendDmMessage(botId, { speaker, content, tools = [], telemetry = null, model = "", project_id = null, ts = null } = {}) {
    const id = String(botId || "").trim();
    if (!id) throw new Error("bot_id is required");
    const stamp = ts || nowIso();
    const info = this.prepare(
      `INSERT INTO dm_messages(bot_id, speaker, content, tools_json, telemetry_json, model, project_id, ts)
       VALUES(?,?,?,?,?,?,?,?)`,
    ).run(
      id,
      String(speaker || "user"),
      String(content ?? ""),
      Array.isArray(tools) && tools.length ? json(tools) : null,
      telemetry && typeof telemetry === "object" ? json(telemetry) : null,
      model ? String(model) : null,
      project_id ? String(project_id) : null,
      stamp,
    );
    return this._dmFromRow(this.prepare("SELECT * FROM dm_messages WHERE id = ?").get(Number(info.lastInsertRowid)));
  }

  listDmMessages(botId, limit = 200) {
    const id = String(botId || "").trim();
    const max = Math.max(1, Math.min(Number(limit) || 200, 2000));
    const rows = this.prepare(`
      SELECT * FROM (
        SELECT * FROM dm_messages WHERE bot_id = ? ORDER BY id DESC LIMIT ?
      ) ORDER BY id ASC
    `).all(id, max);
    return rows.map((r) => this._dmFromRow(r));
  }

  clearDmMessages(botId) {
    const id = String(botId || "").trim();
    const info = this.prepare("DELETE FROM dm_messages WHERE bot_id = ?").run(id);
    return Number(info?.changes || 0);
  }

  listDmSummaries() {
    const rows = this.prepare(`
      SELECT m.bot_id,
             COUNT(*) AS message_count,
             MAX(m.id) AS last_id
        FROM dm_messages m
       GROUP BY m.bot_id
    `).all();
    return rows.map((r) => {
      const last = this.prepare("SELECT speaker, content, ts FROM dm_messages WHERE id = ?").get(Number(r.last_id));
      return {
        bot_id: r.bot_id,
        message_count: Number(r.message_count || 0),
        last_speaker: last?.speaker || "",
        last_content: last?.content || "",
        last_ts: last?.ts || null,
      };
    });
  }

  getDmProjectId(botId) {
    const val = this.getKV(`dm.project.${String(botId || "").trim()}`, null);
    return val ? String(val) : null;
  }

  setDmProjectId(botId, projectId) {
    const clean = projectId ? String(projectId) : null;
    this.setKV(`dm.project.${String(botId || "").trim()}`, clean);
    return clean;
  }

  /* ------------------------------------------------------- harness sessions */

  _harnessSessionFromRow(row) {
    if (!row) return null;
    return {
      session_id: row.session_id,
      title: row.title || "",
      preset: row.preset || "collaborate",
      project_id: row.project_id || null,
      status: row.status || "active",
      state: row.state || "idle",
      error: row.error || null,
      model: row.model || null,
      settings: parseJson(row.settings_json, {}) || {},
      created_at: row.created_at || null,
      updated_at: row.updated_at || null,
      last_message_at: row.last_message_at || null,
      // 03-aux-model 辅助状态（标题 CAS / 回顾 / 最近打开）；老库经 _migrate 补列后同样存在。
      title_source: row.title_source || "auto",
      title_revision: Number(row.title_revision || 0),
      title_task: parseJson(row.title_task_json, null),
      recap: parseJson(row.recap_json, null),
      last_opened_at: row.last_opened_at === null || row.last_opened_at === undefined ? null : Number(row.last_opened_at),
      last_auto_shown_recap_id: row.last_auto_shown_recap_id || null,
    };
  }

  listHarnessSessions() {
    return this.prepare("SELECT * FROM harness_sessions ORDER BY COALESCE(last_message_at, updated_at, created_at) DESC")
      .all()
      .map((row) => this._harnessSessionFromRow(row));
  }

  getHarnessSession(sessionId) {
    const row = this.prepare("SELECT * FROM harness_sessions WHERE session_id = ?").get(String(sessionId));
    return row ? this._harnessSessionFromRow(row) : null;
  }

  upsertHarnessSession(session) {
    const id = String(session.session_id || session.id || "").trim();
    if (!id) throw new Error("session_id is required");
    const existing = this.getHarnessSession(id);
    const stamp = session.updated_at || nowIso();
    const rec = {
      session_id: id,
      title: String(session.title ?? existing?.title ?? "").slice(0, 120),
      preset: String(session.preset ?? existing?.preset ?? "collaborate"),
      project_id: session.project_id !== undefined ? (session.project_id ? String(session.project_id) : null) : (existing?.project_id ?? null),
      status: String(session.status ?? existing?.status ?? "active"),
      state: String(session.state ?? existing?.state ?? "idle"),
      error: session.error !== undefined ? (session.error ? String(session.error) : null) : (existing?.error ?? null),
      model: session.model !== undefined ? (session.model ? String(session.model) : null) : (existing?.model ?? null),
      settings: session.settings && typeof session.settings === "object"
        ? session.settings
        : (existing?.settings || {}),
      created_at: session.created_at || existing?.created_at || stamp,
      updated_at: stamp,
      last_message_at: session.last_message_at !== undefined ? (session.last_message_at || null) : (existing?.last_message_at || null),
      title_source: String(session.title_source || existing?.title_source || "auto"),
    };
    this.prepare(
      `INSERT INTO harness_sessions(session_id, title, preset, project_id, status, state, error, model, settings_json, created_at, updated_at, last_message_at, title_source)
       VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
       ON CONFLICT(session_id) DO UPDATE SET
         title = excluded.title, preset = excluded.preset, project_id = excluded.project_id,
         status = excluded.status, state = excluded.state, error = excluded.error, model = excluded.model,
         settings_json = excluded.settings_json, created_at = excluded.created_at,
         updated_at = excluded.updated_at, last_message_at = excluded.last_message_at`,
    ).run(
      rec.session_id, rec.title, rec.preset, rec.project_id, rec.status, rec.state, rec.error, rec.model,
      json(rec.settings), rec.created_at, rec.updated_at, rec.last_message_at, rec.title_source,
    );
    return this.getHarnessSession(id);
  }

  patchHarnessSession(sessionId, patch = {}) {
    const existing = this.getHarnessSession(sessionId);
    if (!existing) return null;
    // 辅助状态列（title_source / title_revision / title_task / recap / last_opened_at /
    // last_auto_shown_recap_id）只走下面的专用方法，普通 patch 不碰它们（upsert 的
    // UPDATE 子句也不列这些列，所以 existing 里的旧值会原样保留）。
    return this.upsertHarnessSession({ ...existing, ...patch, session_id: existing.session_id });
  }

  /* ------------------------------------------- 03-aux-model: 自动标题 CAS */

  /**
   * 标题状态（TitleService 的 store 适配器读取）。会话不存在返回 `{ exists: false }`。
   * 不改任何排序字段。
   */
  getTitleState(sessionId) {
    const id = String(sessionId);
    const row = this.prepare(
      "SELECT session_id, title, title_source, title_revision, title_task_json FROM harness_sessions WHERE session_id = ?",
    ).get(id);
    if (!row) return { exists: false };
    const msgMeta = this.prepare(
      "SELECT MIN(seq) AS first_seq, COUNT(*) AS total FROM harness_messages WHERE session_id = ?",
    ).get(id);
    return {
      exists: true,
      title: row.title || "",
      titleSource: row.title_source || "auto",
      titleRevision: Number(row.title_revision || 0),
      titleTask: parseJson(row.title_task_json, null),
      firstMessageSeq: msgMeta?.first_seq == null ? null : Number(msgMeta.first_seq),
      messageCount: Number(msgMeta?.total || 0),
    };
  }

  /**
   * 原子 CAS：仅当 `title_revision` 仍等于 `expectRevision` 时写入标题 / 来源 / 任务记录，
   * 修订号 +1。只改标题相关列——**不更新 last_message_at / updated_at**，会话排序不变。
   * @returns {{ok: true, state: object}|{ok: false, reason: "missing_session"|"revision_mismatch"}}
   */
  compareAndSaveTitle(sessionId, { expectRevision, title, titleSource, titleTask } = {}) {
    const id = String(sessionId);
    const current = this.getTitleState(id);
    if (!current.exists) return { ok: false, reason: "missing_session" };
    const sets = [];
    const params = [];
    if (title !== undefined) { sets.push("title = ?"); params.push(String(title).slice(0, 120)); }
    if (titleSource !== undefined) { sets.push("title_source = ?"); params.push(String(titleSource)); }
    if (titleTask !== undefined) { sets.push("title_task_json = ?"); params.push(titleTask ? json(titleTask) : null); }
    if (!sets.length) return { ok: true, state: current };
    // 修订号只在标题/来源实际变化时推进（与 auxmodel 契约一致）：任务记录的状态流转
    //（queued→running→done）不改标题，不算修订，否则迟到保护会把自己的回写误判为冲突。
    const bumpsTitle = title !== undefined || titleSource !== undefined;
    if (bumpsTitle) sets.push("title_revision = title_revision + 1");
    // 绑定顺序必须与 WHERE 子句一致：session_id 在前、title_revision 在后。
    params.push(id, Number(expectRevision));
    const info = this.prepare(
      `UPDATE harness_sessions SET ${sets.join(", ")} WHERE session_id = ? AND title_revision = ?`,
    ).run(...params);
    if (Number(info?.changes || 0) === 0) {
      // 0 行命中：要么修订号已变，要么会话刚好被删——按当前状态区分。
      const latest = this.getTitleState(id);
      if (!latest.exists) return { ok: false, reason: "missing_session" };
      return { ok: false, reason: "revision_mismatch" };
    }
    return { ok: true, state: this.getTitleState(id) };
  }

  /* --------------------------------------------- 03-aux-model: 会话回顾 */

  /** 回顾视图所需的持久部分（RecapService.getRecapView 的数据源之一）。 */
  getRecapState(sessionId) {
    const row = this.prepare(
      "SELECT session_id, recap_json, last_opened_at, last_auto_shown_recap_id, last_message_at FROM harness_sessions WHERE session_id = ?",
    ).get(String(sessionId));
    if (!row) return null;
    return {
      recap: parseJson(row.recap_json, null),
      lastOpenedAt: row.last_opened_at === null || row.last_opened_at === undefined ? null : Number(row.last_opened_at),
      lastAutoShownRecapId: row.last_auto_shown_recap_id || null,
      lastMessageAt: row.last_message_at || null,
    };
  }

  /** 保存回顾记录（覆盖）。会话不存在返回 null → 调用方丢弃结果。不改排序字段。 */
  saveRecap(sessionId, recap) {
    const id = String(sessionId);
    const info = this.prepare("UPDATE harness_sessions SET recap_json = ? WHERE session_id = ?")
      .run(recap ? json(recap) : null, id);
    if (Number(info?.changes || 0) === 0 && !this.getHarnessSession(id)) return null;
    return recap;
  }

  /** 记录「用户真实打开会话」的时间（只在 UI 打开事件调用；不改排序字段）。 */
  noteSessionOpened(sessionId, atMs) {
    const id = String(sessionId);
    const info = this.prepare("UPDATE harness_sessions SET last_opened_at = ? WHERE session_id = ?")
      .run(Math.max(0, Math.trunc(Number(atMs) || 0)), id);
    if (Number(info?.changes || 0) === 0 && !this.getHarnessSession(id)) return null;
    return { lastOpenedAt: Number(atMs) || 0 };
  }

  /** 记录最近一次自动展开的回顾 id（同一版本只自动展开一次）。 */
  markRecapAutoShown(sessionId, recapId) {
    const id = String(sessionId);
    this.prepare("UPDATE harness_sessions SET last_auto_shown_recap_id = ? WHERE session_id = ?")
      .run(recapId ? String(recapId) : null, id);
    return { lastAutoShownRecapId: recapId || null };
  }

  /* --------------------------------------------- 03-aux-model: 任务复盘 */

  /** 任务记录是否存在（ReflectionService 的 once-per-task 守卫）。 */
  getTaskReflection(sessionId, taskId) {
    const row = this.prepare(
      "SELECT * FROM harness_task_reflections WHERE session_id = ? AND task_id = ?",
    ).get(String(sessionId), String(taskId));
    return row ? this._taskReflectionFromRow(row) : null;
  }

  /**
   * 写入 / 合并任务复盘记录。会话不存在时返回 null（调用方按 missing_session 处理）。
   * 首次写入要求会话存在；后续状态推进不再重复校验会话（会话被删时级联已清掉记录，
   * 此时 UPDATE 命中 0 行、INSERT 因会话不存在而不执行 → 返回 null）。
   */
  saveTaskReflection(sessionId, taskId, patch = {}) {
    const sid = String(sessionId);
    const tid = String(taskId);
    const current = this.getTaskReflection(sid, tid);
    if (!current && !this.getHarnessSession(sid)) return null;
    if (!current) {
      this.prepare(
        `INSERT INTO harness_task_reflections(session_id, task_id, status, reason, candidate_id, queued_at, started_at, done_at, failed_at)
         VALUES(?,?,?,?,?,?,?,?,?)`,
      ).run(
        sid, tid,
        String(patch.status || "queued"),
        patch.reason ? String(patch.reason) : null,
        patch.candidateId ? String(patch.candidateId) : null,
        patch.queuedAt ?? null, patch.startedAt ?? null, patch.doneAt ?? null, patch.failedAt ?? null,
      );
    } else {
      const sets = [];
      const params = [];
      for (const key of ["status", "reason", "candidateId", "queuedAt", "startedAt", "doneAt", "failedAt"]) {
        if (patch[key] === undefined) continue;
        const column = key === "candidateId" ? "candidate_id"
          : key === "queuedAt" ? "queued_at"
            : key === "startedAt" ? "started_at"
              : key === "doneAt" ? "done_at"
                : key === "failedAt" ? "failed_at" : key;
        sets.push(`${column} = ?`);
        params.push(patch[key] === null ? null : typeof patch[key] === "number" ? Math.trunc(patch[key]) : String(patch[key]));
      }
      if (sets.length) {
        params.push(sid, tid);
        this.prepare(`UPDATE harness_task_reflections SET ${sets.join(", ")} WHERE session_id = ? AND task_id = ?`).run(...params);
      }
    }
    return this.getTaskReflection(sid, tid);
  }

  _taskReflectionFromRow(row) {
    return {
      sessionId: row.session_id,
      taskId: row.task_id,
      status: row.status,
      reason: row.reason || null,
      candidateId: row.candidate_id || null,
      queuedAt: row.queued_at === null || row.queued_at === undefined ? null : Number(row.queued_at),
      startedAt: row.started_at === null || row.started_at === undefined ? null : Number(row.started_at),
      doneAt: row.done_at === null || row.done_at === undefined ? null : Number(row.done_at),
      failedAt: row.failed_at === null || row.failed_at === undefined ? null : Number(row.failed_at),
    };
  }

  getReflectionCandidate(candidateId) {
    const row = this.prepare("SELECT * FROM harness_reflection_candidates WHERE candidate_id = ?").get(String(candidateId));
    return row ? parseJson(row.data_json, null) : null;
  }

  /** 按 id upsert 候选（全量 JSON 覆盖）；候选所属会话已不存在时返回 null。 */
  saveReflectionCandidate(candidate) {
    if (!candidate || !candidate.id) return null;
    const id = String(candidate.id);
    const existing = this.prepare("SELECT session_id FROM harness_reflection_candidates WHERE candidate_id = ?").get(id);
    if (!existing && !this.getHarnessSession(candidate.sessionId)) return null;
    const now = Date.now();
    this.prepare(
      `INSERT INTO harness_reflection_candidates(candidate_id, session_id, task_id, status, data_json, created_at, updated_at)
       VALUES(?,?,?,?,?,?,?)
       ON CONFLICT(candidate_id) DO UPDATE SET status = excluded.status, data_json = excluded.data_json, updated_at = excluded.updated_at`,
    ).run(id, String(candidate.sessionId), String(candidate.taskId), String(candidate.status || "pending_confirmation"), json(candidate),
      candidate.createdAt ?? now, candidate.updatedAt ?? now);
    return this.getReflectionCandidate(id);
  }

  /** 会话的全部复盘候选（UI 列表用）。 */
  listReflectionCandidates(sessionId) {
    return this.prepare("SELECT data_json FROM harness_reflection_candidates WHERE session_id = ? ORDER BY created_at ASC")
      .all(String(sessionId))
      .map((row) => parseJson(row.data_json, null))
      .filter(Boolean);
  }

  /**
   * Fusion-side session delete (four harness tables). The kernel-side cascade
   * (kernel.db `kernel:<id>:*` sessions/entries) and the thread's event rows
   * are cleaned by HarnessManager.delete — store.js must not import the kernel
   * session store (dependency direction), so callers using this method
   * directly only get the fusion tables cleaned.
   */
  deleteHarnessSession(sessionId) {
    const id = String(sessionId);
    this.prepare("DELETE FROM harness_messages WHERE session_id = ?").run(id);
    this.prepare("DELETE FROM harness_files WHERE session_id = ?").run(id);
    this.prepare("DELETE FROM harness_subruns WHERE session_id = ?").run(id);
    // 03-aux-model：复盘任务记录与候选随会话一起删除（标题/回顾状态在会话行本身）。
    this.prepare("DELETE FROM harness_task_reflections WHERE session_id = ?").run(id);
    this.prepare("DELETE FROM harness_reflection_candidates WHERE session_id = ?").run(id);
    this.prepare("DELETE FROM harness_turn_changes WHERE session_id = ?").run(id);
    this.prepare("DELETE FROM harness_goal_checklists WHERE session_id = ?").run(id);
    this.prepare("DELETE FROM harness_sessions WHERE session_id = ?").run(id);
  }

  getHarnessGoalChecklist(sessionId) {
    const row = this.prepare(
      "SELECT * FROM harness_goal_checklists WHERE session_id = ?",
    ).get(String(sessionId));
    if (!row) return null;
    return {
      session_id: row.session_id,
      contract_status: row.contract_status || "agreed",
      plan_artifact_id: row.plan_artifact_id || null,
      plan_version: row.plan_version ?? null,
      workspace_revision: Number(row.workspace_revision) || 0,
      criteria: parseJson(row.criteria_json, []),
      updated_at: Number(row.updated_at) || 0,
    };
  }

  saveHarnessGoalChecklist(sessionId, checklist) {
    if (!sessionId || !checklist) return null;
    const id = String(sessionId);
    const updatedAt = Number(checklist.updated_at) || Date.now();
    this.prepare(`
      INSERT INTO harness_goal_checklists(
        session_id, contract_status, plan_artifact_id, plan_version, workspace_revision, criteria_json, updated_at
      ) VALUES(?,?,?,?,?,?,?)
      ON CONFLICT(session_id) DO UPDATE SET
        contract_status=excluded.contract_status,
        plan_artifact_id=excluded.plan_artifact_id,
        plan_version=excluded.plan_version,
        workspace_revision=excluded.workspace_revision,
        criteria_json=excluded.criteria_json,
        updated_at=excluded.updated_at
    `).run(
      id,
      String(checklist.contract_status || "agreed"),
      checklist.plan_artifact_id || null,
      checklist.plan_version ?? null,
      Number(checklist.workspace_revision) || 0,
      json(Array.isArray(checklist.criteria) ? checklist.criteria : []),
      updatedAt,
    );
    return this.getHarnessGoalChecklist(id);
  }

  deleteHarnessGoalChecklist(sessionId) {
    this.prepare("DELETE FROM harness_goal_checklists WHERE session_id = ?").run(String(sessionId));
  }

  saveHarnessTurnChanges(record) {
    if (!record || !record.session_id || !record.turn_id) return null;
    const id = String(record.id || `tch_${record.turn_id}`);
    const createdAt = Number(record.created_at) || Date.now();
    this.prepare(`
      INSERT INTO harness_turn_changes(
        id, session_id, turn_id, message_seq, project_id, project_root, is_git,
        turn_status, capture_status, summary_state, controlled_count, unattributed_count,
        warnings_json, entries_json, created_at
      ) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
      ON CONFLICT(id) DO UPDATE SET
        message_seq=excluded.message_seq,
        turn_status=excluded.turn_status,
        capture_status=excluded.capture_status,
        summary_state=excluded.summary_state,
        controlled_count=excluded.controlled_count,
        unattributed_count=excluded.unattributed_count,
        warnings_json=excluded.warnings_json,
        entries_json=excluded.entries_json
    `).run(
      id,
      String(record.session_id),
      String(record.turn_id),
      record.message_seq ?? null,
      record.project_id || null,
      record.project_root || null,
      record.is_git ? 1 : 0,
      String(record.turn_status || "completed"),
      String(record.capture_status || "complete"),
      String(record.summary_state || "no_changes"),
      Number(record.controlled_count) || 0,
      Number(record.unattributed_count) || 0,
      json(Array.isArray(record.warnings) ? record.warnings : []),
      json(Array.isArray(record.entries) ? record.entries : []),
      createdAt,
    );
    return this.getHarnessTurnChanges(record.session_id, record.turn_id);
  }

  _turnChangesFromRow(row) {
    if (!row) return null;
    return {
      id: row.id,
      session_id: row.session_id,
      turn_id: row.turn_id,
      message_seq: row.message_seq ?? null,
      project_id: row.project_id || null,
      project_root: row.project_root || null,
      is_git: Boolean(row.is_git),
      turn_status: row.turn_status || "completed",
      capture_status: row.capture_status || "complete",
      summary_state: row.summary_state || "no_changes",
      controlled_count: Number(row.controlled_count) || 0,
      unattributed_count: Number(row.unattributed_count) || 0,
      warnings: parseJson(row.warnings_json, []),
      entries: parseJson(row.entries_json, []),
      created_at: Number(row.created_at) || 0,
    };
  }

  getHarnessTurnChanges(sessionId, turnId) {
    const row = this.prepare(
      "SELECT * FROM harness_turn_changes WHERE session_id = ? AND turn_id = ? LIMIT 1",
    ).get(String(sessionId), String(turnId));
    return this._turnChangesFromRow(row);
  }

  listHarnessTurnChanges(sessionId, { limit = 30 } = {}) {
    const cap = Math.max(1, Math.min(200, Number(limit) || 30));
    return this.prepare(
      "SELECT * FROM harness_turn_changes WHERE session_id = ? ORDER BY created_at DESC LIMIT ?",
    ).all(String(sessionId), cap).map((r) => this._turnChangesFromRow(r));
  }

  getLatestHarnessTurnChanges(sessionId) {
    const row = this.prepare(
      "SELECT * FROM harness_turn_changes WHERE session_id = ? ORDER BY created_at DESC LIMIT 1",
    ).get(String(sessionId));
    return this._turnChangesFromRow(row);
  }

  nextHarnessSeq(sessionId) {
    return this.lastHarnessMessageSeq(sessionId) + 1;
  }

  /** 会话真实最大消息序号 MAX(seq)（BUG-05：长会话截断或未驻留内存时绝不用 messages.length 代替）。 */
  lastHarnessMessageSeq(sessionId) {
    const row = this.prepare("SELECT COALESCE(MAX(seq),0) AS m FROM harness_messages WHERE session_id = ?").get(String(sessionId));
    return Number(row?.m || 0);
  }

  appendHarnessMessage(sessionId, { speaker, content, kind = "message", meta = null, ts } = {}) {
    const id = String(sessionId);
    const seq = this.nextHarnessSeq(id);
    const stamp = ts || nowIso();
    const metaJson = meta && typeof meta === "object" ? json(meta) : null;
    this.prepare("INSERT INTO harness_messages(session_id, seq, speaker, content, kind, meta_json, ts) VALUES(?,?,?,?,?,?,?)")
      .run(id, seq, String(speaker ?? "system"), String(content ?? ""), String(kind || "message"), metaJson, stamp);
    this.prepare("UPDATE harness_sessions SET updated_at = ?, last_message_at = ? WHERE session_id = ?")
      .run(stamp, stamp, id);
    return { session_id: id, seq, speaker: speaker ?? "system", content: content ?? "", kind, meta: meta || null, ts: stamp };
  }

  listHarnessMessages(sessionId, { afterSeq = 0, limit = 1000 } = {}) {
    const id = String(sessionId);
    const max = Number(limit) === 0 ? 0 : Math.max(1, Math.min(Number(limit) || 1000, 5000));
    if (afterSeq > 0) {
      return this.prepare("SELECT * FROM harness_messages WHERE session_id = ? AND seq > ? ORDER BY seq ASC LIMIT ?")
        .all(id, afterSeq, max)
        .map((row) => this._harnessMessageFromRow(row));
    }
    if (max === 0) return [];
    return this.prepare(`
      SELECT * FROM (
        SELECT * FROM harness_messages WHERE session_id = ? ORDER BY seq DESC LIMIT ?
      ) ORDER BY seq ASC
    `).all(id, max).map((row) => this._harnessMessageFromRow(row));
  }

  /**
   * One backwards page of history for GET /api/sessions/:id/messages (前端并行
   * 适配的分页端点). `before: null` returns the newest page; otherwise the page
   * holds the newest `limit` messages with seq < before. Pages come back
   * oldest-first (ascending), exactly like listHarnessMessages, so a UI can
   * concatenate pages directly. Pure addition — the existing endpoints keep
   * using listHarnessMessages.
   */
  listHarnessMessagesBefore(sessionId, { before = null, limit = 200 } = {}) {
    const id = String(sessionId);
    const max = Math.max(1, Math.min(Number(limit) || 200, 500));
    const cursor = before === null || before === undefined ? null : Number(before);
    const sql = cursor === null
      ? `SELECT * FROM (
           SELECT * FROM harness_messages WHERE session_id = ? ORDER BY seq DESC LIMIT ?
         ) ORDER BY seq ASC`
      : `SELECT * FROM (
           SELECT * FROM harness_messages WHERE session_id = ? AND seq < ? ORDER BY seq DESC LIMIT ?
         ) ORDER BY seq ASC`;
    const rows = cursor === null
      ? this.prepare(sql).all(id, max)
      : this.prepare(sql).all(id, cursor, max);
    return rows.map((row) => this._harnessMessageFromRow(row));
  }

  /** True when messages older than `seq` exist (drives `has_more` of the page endpoint). */
  hasHarnessMessagesBefore(sessionId, seq) {
    const cursor = Number(seq);
    if (!Number.isFinite(cursor)) return false;
    const row = this.prepare("SELECT 1 AS hit FROM harness_messages WHERE session_id = ? AND seq < ? LIMIT 1")
      .get(String(sessionId), cursor);
    return Boolean(row);
  }

  _harnessMessageFromRow(row) {
    return {
      session_id: row.session_id,
      seq: Number(row.seq),
      speaker: row.speaker,
      content: row.content || "",
      kind: row.kind || "message",
      meta: parseJson(row.meta_json, null),
      ts: row.ts || null,
    };
  }

  /* harness session files */

  upsertHarnessFile(sessionId, file) {
    const id = String(sessionId);
    const rec = {
      session_id: id,
      file_id: String(file.file_id),
      path: String(file.path ?? ""),
      description: String(file.description ?? ""),
      tags: Array.isArray(file.tags) ? file.tags : parseJson(file.tags_json, []),
      updated_at: file.updated_at || nowIso(),
    };
    this.prepare(
      `INSERT INTO harness_files(session_id, file_id, path, description, tags_json, updated_at)
       VALUES(?,?,?,?,?,?)
       ON CONFLICT(session_id, file_id) DO UPDATE SET
         path = excluded.path, description = excluded.description,
         tags_json = excluded.tags_json, updated_at = excluded.updated_at`,
    ).run(id, rec.file_id, rec.path, rec.description, json(rec.tags), rec.updated_at);
    return rec;
  }

  getHarnessFile(sessionId, fileId) {
    const row = this.prepare("SELECT * FROM harness_files WHERE session_id = ? AND file_id = ?").get(String(sessionId), String(fileId));
    if (!row) return null;
    return {
      session_id: row.session_id,
      file_id: row.file_id,
      path: row.path,
      description: row.description || "",
      tags: parseJson(row.tags_json, []),
      updated_at: row.updated_at,
    };
  }

  listHarnessFiles(sessionId) {
    return this.prepare("SELECT * FROM harness_files WHERE session_id = ? ORDER BY updated_at ASC")
      .all(String(sessionId))
      .map((row) => ({
        session_id: row.session_id,
        file_id: row.file_id,
        path: row.path,
        description: row.description || "",
        tags: parseJson(row.tags_json, []),
        updated_at: row.updated_at,
      }));
  }

  deleteHarnessFile(sessionId, fileId) {
    this.prepare("DELETE FROM harness_files WHERE session_id = ? AND file_id = ?").run(String(sessionId), String(fileId));
  }

  /* native subagent runs */

  upsertHarnessSubrun(sessionId, run) {
    const id = String(sessionId);
    const runId = String(run.run_id || run.runId || "");
    if (!runId) throw new Error("run_id is required");
    const existing = this.getHarnessSubrun(id, runId);
    const stamp = run.updated_at || nowIso();
    const rec = {
      session_id: id,
      run_id: runId,
      tool_call_id: run.tool_call_id ?? existing?.tool_call_id ?? null,
      parent_run_id: run.parent_run_id ?? existing?.parent_run_id ?? null,
      agent: String(run.agent ?? existing?.agent ?? "worker"),
      task: String(run.task ?? existing?.task ?? ""),
      status: String(run.status ?? existing?.status ?? "running"),
      result: run.result !== undefined ? (run.result ?? null) : (existing?.result ?? null),
      error: run.error !== undefined ? (run.error ?? null) : (existing?.error ?? null),
      usage: run.usage !== undefined ? (run.usage || null) : (existing?.usage || null),
      ms: run.ms !== undefined ? (Number(run.ms) || 0) : (existing?.ms ?? null),
      events: Array.isArray(run.events) ? run.events : (existing?.events || []),
      created_at: run.created_at || existing?.created_at || stamp,
      updated_at: stamp,
    };
    this.prepare(
      `INSERT INTO harness_subruns(session_id, run_id, tool_call_id, parent_run_id, agent, task, status, result, error, usage_json, ms, events_json, created_at, updated_at)
       VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
       ON CONFLICT(session_id, run_id) DO UPDATE SET
         tool_call_id = excluded.tool_call_id, parent_run_id = excluded.parent_run_id,
         agent = excluded.agent, task = excluded.task, status = excluded.status,
         result = excluded.result, error = excluded.error, usage_json = excluded.usage_json,
         ms = excluded.ms, events_json = excluded.events_json,
         created_at = excluded.created_at, updated_at = excluded.updated_at`,
    ).run(
      rec.session_id, rec.run_id, rec.tool_call_id, rec.parent_run_id, rec.agent, rec.task, rec.status,
      rec.result, rec.error, rec.usage ? json(rec.usage) : null, rec.ms, json(rec.events), rec.created_at, rec.updated_at,
    );
    return this.getHarnessSubrun(id, runId);
  }

  getHarnessSubrun(sessionId, runId) {
    const row = this.prepare("SELECT * FROM harness_subruns WHERE session_id = ? AND run_id = ?").get(String(sessionId), String(runId));
    return row ? this._harnessSubrunFromRow(row) : null;
  }

  listHarnessSubruns(sessionId) {
    return this.prepare("SELECT * FROM harness_subruns WHERE session_id = ? ORDER BY created_at ASC, rowid ASC")
      .all(String(sessionId))
      .map((row) => this._harnessSubrunFromRow(row));
  }

  deleteHarnessSubruns(sessionId) {
    this.prepare("DELETE FROM harness_subruns WHERE session_id = ?").run(String(sessionId));
  }

  _harnessSubrunFromRow(row) {
    return {
      session_id: row.session_id,
      run_id: row.run_id,
      tool_call_id: row.tool_call_id || null,
      parent_run_id: row.parent_run_id || null,
      agent: row.agent || "worker",
      task: row.task || "",
      status: row.status || "running",
      result: row.result ?? null,
      error: row.error ?? null,
      usage: parseJson(row.usage_json, null),
      ms: row.ms === null || row.ms === undefined ? null : Number(row.ms),
      events: parseJson(row.events_json, []) || [],
      created_at: row.created_at || null,
      updated_at: row.updated_at || null,
    };
  }

  /* -------------------------------------------------------------- artifacts */
  /*
   * Artifacts 产物系统（docs/product-update/02-artifacts.md §04）。
   *
   * artifacts        一份成果 = 会话文件空间里的一个 file_id（(session_id, file_id)
   *                  唯一）。project_id 为空表示尚未归属：留在对话内，等待「归入项目」。
   * artifact_versions 不可变版本副本：内容哈希 + 快照存储引用；只插入、不更新。
   * artifact_events  交付事件幂等键：同一事件重复到达不加版本；被移除后事件重放
   *                  也不会再次自动展示。
   */

  _artifactFromRow(row) {
    if (!row) return null;
    return {
      artifact_id: row.artifact_id,
      project_id: row.project_id || null,
      session_id: row.session_id,
      file_id: row.file_id,
      path: row.path || "",
      title: row.title || "",
      type: row.type || "file",
      status: row.status || "active",
      source: row.source || "agent",
      description: row.description || "",
      current_version: Number(row.current_version || 0),
      version_count: Number(row.version_count || 0),
      availability_state: row.availability_state || "unknown",
      available_version: row.available_version === null || row.available_version === undefined ? null : Number(row.available_version),
      available_storage: row.available_storage || null,
      availability_checked_at: row.availability_checked_at || null,
      created_at: row.created_at || null,
      updated_at: row.updated_at || null,
      last_delivered_at: row.last_delivered_at || null,
      project_name: row.project_name ?? undefined,
      session_title: row.session_title ?? undefined,
    };
  }

  /** 持久化单份成果的可用性校验结果（由交付、预览或有界后台巡检写入，BUG-13）。 */
  updateArtifactAvailability(artifactId, { state = "unknown", version = null, storage = null } = {}) {
    const id = String(artifactId);
    const cleanState = ["available", "fallback", "missing", "unknown"].includes(state) ? state : "unknown";
    this.prepare(
      `UPDATE artifacts
          SET availability_state = ?, available_version = ?, available_storage = ?, availability_checked_at = ?
        WHERE artifact_id = ?`,
    ).run(
      cleanState,
      version === null || version === undefined ? null : Number(version),
      storage ? String(storage) : null,
      nowIso(),
      id,
    );
  }

  /**
   * 产物首页 SQL 聚合查询（BUG-13）：
   * 仅 2 条常数级索引查询（按项目 COUNT + 窗口函数取每组最近 N 份并 JOIN projects / harness_sessions），
   * 不再全表拉取所有产物与全部历史版本，也不在首页同步读盘。
   */
  queryArtifactsHome({ latestPerProject = 3 } = {}) {
    const limitN = Math.max(1, Math.min(20, Math.trunc(Number(latestPerProject) || 3)));
    const groupRows = this.prepare(`
      SELECT a.project_id,
             p.name AS project_name,
             COUNT(*) AS total,
             SUM(CASE WHEN a.availability_state != 'missing' THEN 1 ELSE 0 END) AS available_total,
             MAX(COALESCE(a.last_delivered_at, a.created_at)) AS latest_at
        FROM artifacts a
        LEFT JOIN projects p ON p.id = a.project_id
       WHERE a.status = 'active'
       GROUP BY a.project_id
       ORDER BY latest_at DESC
    `).all();
    const topRows = this.prepare(`
      WITH ranked AS (
        SELECT a.*, p.name AS project_name, s.title AS session_title,
               ROW_NUMBER() OVER (
                 PARTITION BY a.project_id
                 ORDER BY a.last_delivered_at DESC, a.created_at DESC
               ) AS rn
          FROM artifacts a
          LEFT JOIN projects p ON p.id = a.project_id
          LEFT JOIN harness_sessions s ON s.session_id = a.session_id
         WHERE a.status = 'active'
           AND a.project_id IS NOT NULL
           AND a.availability_state != 'missing'
      )
      SELECT * FROM ranked
       WHERE rn <= ?
       ORDER BY last_delivered_at DESC, created_at DESC
    `).all(limitN).map((row) => this._artifactFromRow(row));
    return { groupRows, topRows };
  }

  /**
   * 项目产物页 SQL 侧筛选与分页查询（BUG-13）：2 条索引查询（COUNT + LIMIT/OFFSET），
   * 附带 JOIN projects / harness_sessions，避免全量加载版本历史与同步读盘。
   */
  queryProjectArtifacts({ projectId, offset = 0, limit = 50, q = "", type = "" } = {}) {
    const where = ["a.status = 'active'", "a.project_id = ?", "a.availability_state != 'missing'"];
    const params = [String(projectId)];
    if (type) {
      where.push("a.type = ?");
      params.push(String(type));
    }
    const needle = String(q || "").trim().toLowerCase();
    if (needle) {
      const escaped = needle.replace(/[\\%_]/g, (ch) => `\\${ch}`);
      where.push("(LOWER(a.title) LIKE ? ESCAPE '\\' OR LOWER(a.path) LIKE ? ESCAPE '\\')");
      params.push(`%${escaped}%`, `%${escaped}%`);
    }
    const whereSql = where.join(" AND ");
    const totalRow = this.prepare(`SELECT COUNT(*) AS n FROM artifacts a WHERE ${whereSql}`).get(...params);
    const total = Number(totalRow?.n || 0);
    const start = Math.max(0, Math.trunc(Number(offset) || 0));
    const size = Math.min(200, Math.max(1, Math.trunc(Number(limit) || 50)));
    const rows = this.prepare(`
      SELECT a.*, p.name AS project_name, s.title AS session_title
        FROM artifacts a
        LEFT JOIN projects p ON p.id = a.project_id
        LEFT JOIN harness_sessions s ON s.session_id = a.session_id
       WHERE ${whereSql}
       ORDER BY a.last_delivered_at DESC, a.created_at DESC
       LIMIT ? OFFSET ?
    `).all(...params, size, start).map((row) => this._artifactFromRow(row));
    return { total, offset: start, limit: size, rows };
  }

  /** 待后台有界巡检的活跃成果（优先检查尚未校验或最久未检查的记录）。 */
  listArtifactsForAvailabilitySweep({ limit = 20 } = {}) {
    const max = Math.max(1, Math.min(200, Math.trunc(Number(limit) || 20)));
    return this.prepare(`
      SELECT a.*, p.name AS project_name
        FROM artifacts a
        LEFT JOIN projects p ON p.id = a.project_id
       WHERE a.status = 'active'
       ORDER BY CASE WHEN a.availability_state = 'unknown' THEN 0 ELSE 1 END ASC,
                COALESCE(a.availability_checked_at, '') ASC,
                a.last_delivered_at DESC
       LIMIT ?
    `).all(max).map((row) => this._artifactFromRow(row));
  }

  getArtifact(artifactId) {
    if (!artifactId) return null;
    return this._artifactFromRow(this.prepare("SELECT * FROM artifacts WHERE artifact_id = ?").get(String(artifactId)));
  }

  /** 按 (会话, 文件, 项目) 精确查找产物：同一会话切换项目后交付同文件互不串写（BUG-06）。 */
  getArtifactBySessionFileProject(sessionId, fileId, projectId = null) {
    const pid = projectId ? String(projectId) : "";
    const row = this.prepare(
      "SELECT * FROM artifacts WHERE session_id = ? AND file_id = ? AND COALESCE(project_id, '') = ?",
    ).get(String(sessionId), String(fileId), pid);
    return this._artifactFromRow(row);
  }

  /** 会话 ID 与文件 ID 组合查找（兼容旧调用方，返回最近交付的一条）。 */
  getArtifactBySessionFile(sessionId, fileId) {
    const row = this.prepare(
      "SELECT * FROM artifacts WHERE session_id = ? AND file_id = ? ORDER BY last_delivered_at DESC, updated_at DESC LIMIT 1",
    ).get(String(sessionId), String(fileId));
    return this._artifactFromRow(row);
  }

  /**
   * 活跃成果列表（首页/项目页只看 active）。JOIN projects 拿项目名：项目改名
   * 不影响归属，显示名永远取当前 projects 行。
   */
  listActiveArtifacts({ projectId = undefined, sessionId = undefined } = {}) {
    const where = [];
    const params = [];
    if (projectId === null) where.push("a.project_id IS NULL");
    else if (projectId !== undefined) {
      where.push("a.project_id = ?");
      params.push(String(projectId));
    }
    if (sessionId !== undefined) {
      where.push("a.session_id = ?");
      params.push(String(sessionId));
    }
    const sql = `SELECT a.*, p.name AS project_name FROM artifacts a
      LEFT JOIN projects p ON p.id = a.project_id
      WHERE a.status = 'active' ${where.length ? "AND " + where.join(" AND ") : ""}
      ORDER BY a.last_delivered_at DESC, a.created_at DESC`;
    return this.prepare(sql).all(...params).map((row) => this._artifactFromRow(row));
  }

  /** 含已移除成果（会话内「归入项目」入口与历史追溯用）。 */
  listArtifacts({ projectId = undefined, sessionId = undefined, includeRemoved = false } = {}) {
    const where = [];
    const params = [];
    if (!includeRemoved) where.push("a.status = 'active'");
    if (projectId === null) where.push("a.project_id IS NULL");
    else if (projectId !== undefined) {
      where.push("a.project_id = ?");
      params.push(String(projectId));
    }
    if (sessionId !== undefined) {
      where.push("a.session_id = ?");
      params.push(String(sessionId));
    }
    const sql = `SELECT a.*, p.name AS project_name FROM artifacts a
      LEFT JOIN projects p ON p.id = a.project_id
      ${where.length ? "WHERE " + where.join(" AND ") : ""}
      ORDER BY a.last_delivered_at DESC, a.created_at DESC`;
    return this.prepare(sql).all(...params).map((row) => this._artifactFromRow(row));
  }

  listArtifactVersions(artifactId) {
    return this.prepare("SELECT * FROM artifact_versions WHERE artifact_id = ? ORDER BY version ASC")
      .all(String(artifactId))
      .map((row) => this._artifactVersionFromRow(row));
  }

  getArtifactVersion(artifactId, version) {
    const row = this.prepare("SELECT * FROM artifact_versions WHERE artifact_id = ? AND version = ?")
      .get(String(artifactId), Number(version));
    return row ? this._artifactVersionFromRow(row) : null;
  }

  _artifactVersionFromRow(row) {
    return {
      artifact_id: row.artifact_id,
      version: Number(row.version),
      turn_id: row.turn_id || null,
      message_seq: row.message_seq === null || row.message_seq === undefined ? null : Number(row.message_seq),
      storage_path: row.storage_path || "",
      file_id: row.file_id || null,
      path: row.path || "",
      content_hash: row.content_hash || "",
      size: Number(row.size || 0),
      note: row.note || "",
      created_at: row.created_at || null,
    };
  }

  hasArtifactEvent(eventKey) {
    if (!eventKey) return false;
    return Boolean(this.prepare("SELECT 1 AS hit FROM artifact_events WHERE event_key = ?").get(String(eventKey)));
  }

  /** 记录交付事件键（幂等）：重复键返回 { recorded: false }，不重复记录。 */
  recordArtifactEvent(eventKey, artifactId, kind = "deliver") {
    if (!eventKey) return { recorded: false };
    const info = this.prepare(
      "INSERT OR IGNORE INTO artifact_events(event_key, artifact_id, kind, created_at) VALUES(?,?,?,?)",
    ).run(String(eventKey), artifactId ? String(artifactId) : null, String(kind), nowIso());
    return { recorded: Number(info?.changes || 0) > 0 };
  }

  /** 文件移动/重命名时同步成果的路径镜像：不产生版本，版本快照不变。 */
  updateArtifactMirror(sessionId, fileId, { path, title } = {}) {
    const sets = [];
    const params = [];
    if (path !== undefined) {
      sets.push("path = ?");
      params.push(String(path));
    }
    if (title !== undefined) {
      sets.push("title = ?");
      params.push(String(title));
    }
    if (!sets.length) return null;
    sets.push("updated_at = ?");
    params.push(nowIso());
    const session = this.getHarnessSession(sessionId);
    if (!session) return null;
    const project = session.project_id ?? null;
    params.push(String(sessionId), String(fileId), project);
    this.prepare("UPDATE artifacts SET " + sets.join(", ") + " WHERE session_id = ? AND file_id = ? AND COALESCE(project_id,'')=COALESCE(?,'')").run(...params);
    return this.getArtifactBySessionFileProject(sessionId, fileId, project);
  }

  /** 归入项目：绑定稳定项目 ID。调用方先验证项目存在且目标项目无同名同文件冲突。 */
  claimArtifact(artifactId, projectId) {
    const id = String(artifactId);
    this.prepare("UPDATE artifacts SET project_id = ?, updated_at = ? WHERE artifact_id = ?")
      .run(projectId ? String(projectId) : null, nowIso(), id);
    return this.getArtifact(id);
  }

  /** 从项目产物移除：保留会话文件与全部历史版本（status 只做标记）。 */
  removeArtifact(artifactId) {
    const id = String(artifactId);
    this.prepare("UPDATE artifacts SET status = 'removed', updated_at = ? WHERE artifact_id = ?").run(nowIso(), id);
    return this.getArtifact(id);
  }

  /** 级联彻底删除某会话名下的全部产物元数据、版本记录与幂等事件（BUG-10 delete 模式）。 */
  _deleteArtifactRows(sessionId) {
    const sid = String(sessionId);
    const ids = this.prepare("SELECT artifact_id FROM artifacts WHERE session_id = ?").all(sid).map((r) => String(r.artifact_id)).filter(Boolean);
    for (const aid of ids) {
      this.prepare("DELETE FROM artifact_versions WHERE artifact_id = ?").run(aid);
      this.prepare("DELETE FROM artifact_events WHERE artifact_id = ?").run(aid);
    }
    this.prepare("DELETE FROM artifacts WHERE session_id = ?").run(sid);
    return ids;
  }

  deleteArtifactsForSession(sessionId) {
    return this.tx(() => this._deleteArtifactRows(sessionId));
  }

  // Commit authoritative rows together. Files and resident state remain
  // available if SQLite rolls back, so the same deletion can be retried.
  deleteSessionMetadata(sessionId, deleteArtifacts) {
    return this.tx(() => {
      const ids = deleteArtifacts ? this._deleteArtifactRows(sessionId) : [];
      this.deleteHarnessSession(sessionId);
      return ids;
    });
  }

  /** 永久删除单个产物记录及其版本与事件（区分于 removeArtifact 的仅从项目视图移除）。 */
  deleteArtifactPermanently(artifactId) {
    const aid = String(artifactId);
    return this.tx(() => {
      const existing = this.getArtifact(aid);
      if (!existing) return null;
      this.prepare("DELETE FROM artifact_versions WHERE artifact_id = ?").run(aid);
      this.prepare("DELETE FROM artifact_events WHERE artifact_id = ?").run(aid);
      this.prepare("DELETE FROM artifacts WHERE artifact_id = ?").run(aid);
      return existing;
    });
  }

  /**
   * 一次事务写入版本 + 切换当前版 + 更新计数（02/04「写入顺序」）。
   *
   * 事务内先核对事件幂等键：重复事件直接返回 { duplicate: true }，不写任何行。
   * 支持 expectedVersion 乐观并发校验：并发交付/恢复竞争同一产物时返回 { conflict: true }，
   * 整体回滚并由调用方清理孤儿快照。
   * 任何一步失败整体回滚：旧版本与当前版保持可用。
   */
  commitArtifactDelivery({ artifact, version, eventKey = null, eventKind = "deliver", expectedVersion = undefined } = {}) {
    if (!artifact?.artifact_id) throw new Error("artifact.artifact_id is required");
    if (!Number.isInteger(Number(version?.version)) || Number(version?.version) < 1) {
      throw new Error("version.version must be a positive integer");
    }
    const artifactId = String(artifact.artifact_id);
    return this.tx(() => {
      if (eventKey && this.hasArtifactEvent(eventKey)) {
        return { duplicate: true, artifact: this.getArtifact(artifactId), version: null };
      }
      const ts = nowIso();
      const existing = this.getArtifact(artifactId);
      if (expectedVersion !== undefined && expectedVersion !== null) {
        const curVer = existing ? Number(existing.current_version) : 0;
        if (curVer !== Number(expectedVersion)) {
          return { conflict: true, current_version: curVer, artifact: existing };
        }
      }
      if (!existing) {
        this.prepare(
          `INSERT INTO artifacts(artifact_id, project_id, session_id, file_id, path, title, type, status, source, description,
            current_version, version_count, availability_state, available_version, available_storage, availability_checked_at,
            created_at, updated_at, last_delivered_at)
           VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
        ).run(
          artifactId,
          artifact.project_id ? String(artifact.project_id) : null,
          String(artifact.session_id),
          String(artifact.file_id),
          String(artifact.path ?? ""),
          String(artifact.title ?? ""),
          String(artifact.type ?? "file"),
          "active",
          String(artifact.source ?? "agent"),
          String(artifact.description ?? ""),
          Number(version.version),
          1,
          "available",
          Number(version.version),
          "snapshot",
          ts,
          ts,
          ts,
          ts,
        );
      } else {
        this.prepare(
          `UPDATE artifacts SET
             project_id = COALESCE(project_id, ?), path = ?, title = ?, type = ?, description = ?,
             status = 'active', current_version = ?, version_count = version_count + 1,
             availability_state = 'available', available_version = ?, available_storage = 'snapshot',
             availability_checked_at = ?, updated_at = ?, last_delivered_at = ?
           WHERE artifact_id = ?`,
        ).run(
          artifact.project_id ? String(artifact.project_id) : null,
          String(artifact.path ?? existing.path),
          String(artifact.title ?? existing.title),
          String(artifact.type ?? existing.type),
          String(artifact.description ?? existing.description),
          Number(version.version),
          Number(version.version),
          ts,
          ts,
          ts,
          artifactId,
        );
      }
      // 版本行只插入不更新：同版本号重复写入会在这里抛错并整体回滚。
      this.prepare(
        `INSERT INTO artifact_versions(artifact_id, version, turn_id, message_seq, storage_path, file_id, path,
           content_hash, size, note, created_at)
         VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
      ).run(
        artifactId,
        Number(version.version),
        version.turn_id ? String(version.turn_id) : null,
        version.message_seq === null || version.message_seq === undefined ? null : Number(version.message_seq),
        String(version.storage_path ?? ""),
        version.file_id ? String(version.file_id) : null,
        String(version.path ?? ""),
        String(version.content_hash ?? ""),
        Number(version.size || 0),
        version.note ? String(version.note) : null,
        ts,
      );
      if (eventKey) {
        this.prepare("INSERT INTO artifact_events(event_key, artifact_id, kind, created_at) VALUES(?,?,?,?)")
          .run(String(eventKey), artifactId, String(eventKind), ts);
      }
      return {
        duplicate: false,
        artifact: this.getArtifact(artifactId),
        version: this.getArtifactVersion(artifactId, Number(version.version)),
      };
    });
  }
}

export { nowIso };
