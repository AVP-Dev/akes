-- AKES Growth G1 Schema Additions
-- Adds immutable task specification fields (forbidden actions, linked architectural decisions),
-- canonical revision tracking on tasks and executions, project verification checks config,
-- correction budget counters, and immutable structured critic review storage.

ALTER TABLE tasks ADD COLUMN forbidden_actions_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE tasks ADD COLUMN linked_decisions_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE tasks ADD COLUMN approved_revision_id TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN latest_revision_id TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN max_corrections INTEGER NOT NULL DEFAULT 3;
ALTER TABLE tasks ADD COLUMN correction_count INTEGER NOT NULL DEFAULT 0;

ALTER TABLE task_executions ADD COLUMN revision_id TEXT NOT NULL DEFAULT '';
ALTER TABLE task_executions ADD COLUMN patch_sha256 TEXT NOT NULL DEFAULT '';

ALTER TABLE projects ADD COLUMN checks_json TEXT NOT NULL DEFAULT '[]';

CREATE TABLE IF NOT EXISTS task_reviews (
    id TEXT PRIMARY KEY,
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    execution_id TEXT NOT NULL DEFAULT '',
    spec_hash TEXT NOT NULL,
    revision_id TEXT NOT NULL,
    decision TEXT NOT NULL,
    summary TEXT NOT NULL DEFAULT '',
    criteria_json TEXT NOT NULL DEFAULT '[]',
    findings_json TEXT NOT NULL DEFAULT '[]',
    backlog_notes_json TEXT NOT NULL DEFAULT '[]',
    reviewer_model TEXT NOT NULL DEFAULT '',
    raw_json TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_task_reviews_task ON task_reviews(task_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_task_reviews_revision ON task_reviews(task_id, revision_id);
