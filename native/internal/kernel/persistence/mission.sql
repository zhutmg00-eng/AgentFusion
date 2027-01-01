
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
