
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
