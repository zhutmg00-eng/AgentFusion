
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
