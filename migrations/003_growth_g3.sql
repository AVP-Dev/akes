-- AKES Growth G3 Schema Additions
-- Stores OS process identity fingerprints (preventing PID reuse hazards after restart)
-- and parsed CLI session identifiers on task_executions.

ALTER TABLE task_executions ADD COLUMN process_fingerprint TEXT NOT NULL DEFAULT '';
ALTER TABLE task_executions ADD COLUMN cli_session_id TEXT NOT NULL DEFAULT '';
