CREATE TABLE IF NOT EXISTS local_models (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  version TEXT NOT NULL,
  revision TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL,
  purpose TEXT NOT NULL,
  runtime TEXT NOT NULL,
  adapter TEXT NOT NULL,
  format TEXT NOT NULL,
  capabilities_json TEXT NOT NULL,
  path TEXT NOT NULL,
  model_path TEXT NOT NULL DEFAULT '',
  runtime_path TEXT NOT NULL DEFAULT '',
  tokenizer_path TEXT NOT NULL DEFAULT '',
  size_bytes INTEGER NOT NULL DEFAULT 0,
  context_window INTEGER NOT NULL DEFAULT 0,
  checksums_json TEXT NOT NULL DEFAULT '{}',
  license TEXT NOT NULL DEFAULT '',
  install_status TEXT NOT NULL,
  compatibility_status TEXT NOT NULL DEFAULT 'unchecked',
  installed_at TEXT NOT NULL,
  active INTEGER NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_local_models_version ON local_models(id, version);
CREATE INDEX IF NOT EXISTS idx_local_models_active ON local_models(active);

CREATE TABLE IF NOT EXISTS local_model_runtimes (
  version TEXT NOT NULL,
  platform TEXT NOT NULL,
  source TEXT NOT NULL,
  path TEXT NOT NULL,
  sha256 TEXT NOT NULL,
  size_bytes INTEGER NOT NULL,
  installed_at TEXT NOT NULL,
  PRIMARY KEY(version,platform)
);

CREATE TABLE IF NOT EXISTS task_gate_evidence (
  id TEXT PRIMARY KEY,
  task_id TEXT NOT NULL,
  criterion_id TEXT NOT NULL DEFAULT '',
  gate TEXT NOT NULL,
  status TEXT NOT NULL,
  source TEXT NOT NULL,
  artifact_ref TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '',
  revision_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_task_gate_evidence_task ON task_gate_evidence(task_id, created_at);
