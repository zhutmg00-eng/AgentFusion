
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
