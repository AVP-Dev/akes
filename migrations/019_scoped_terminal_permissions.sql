-- Existing action/grant tables were first created idempotently by ActionStore.
-- Create their legacy shape here for fresh installs, then add the scoped fields.
CREATE TABLE IF NOT EXISTS terminal_pending_actions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    conversation_id TEXT NOT NULL DEFAULT '',
    command TEXT NOT NULL,
    args TEXT NOT NULL DEFAULT '[]',
    reason TEXT NOT NULL DEFAULT '',
    risk TEXT NOT NULL,
    risks TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'pending',
    output TEXT NOT NULL DEFAULT '',
    exit_code INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    resolved_at TEXT
);
ALTER TABLE terminal_pending_actions ADD COLUMN execution_scope_id TEXT NOT NULL DEFAULT '';
ALTER TABLE terminal_pending_actions ADD COLUMN task_id TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS terminal_permission_grants (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    conversation_id TEXT NOT NULL DEFAULT '',
    task_id TEXT NOT NULL DEFAULT '',
    grant_mode TEXT NOT NULL,
    command TEXT NOT NULL,
    allowed_ops_json TEXT NOT NULL DEFAULT '[]',
    scope_summary TEXT NOT NULL DEFAULT '',
    exclusions_json TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL,
    revoked_at TEXT NOT NULL DEFAULT ''
);
ALTER TABLE terminal_permission_grants ADD COLUMN execution_scope_id TEXT NOT NULL DEFAULT '';
ALTER TABLE terminal_permission_grants ADD COLUMN allowed_commands_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE terminal_permission_grants ADD COLUMN resource_roots_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE terminal_permission_grants ADD COLUMN risk_ceiling TEXT NOT NULL DEFAULT 'medium';
ALTER TABLE terminal_permission_grants ADD COLUMN expires_at TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_terminal_actions_scope ON terminal_pending_actions(user_id, execution_scope_id, status);
CREATE INDEX IF NOT EXISTS idx_terminal_grants_scope ON terminal_permission_grants(user_id, execution_scope_id, grant_mode, revoked_at);
CREATE INDEX IF NOT EXISTS idx_terminal_grants_task ON terminal_permission_grants(user_id, task_id, grant_mode, revoked_at);

CREATE TRIGGER IF NOT EXISTS revoke_terminal_task_grants_on_terminal_status
AFTER UPDATE OF status ON tasks
WHEN NEW.status IN ('completed', 'cancelled', 'failed', 'interrupted')
BEGIN
  UPDATE terminal_permission_grants
  SET revoked_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
  WHERE task_id = NEW.id AND revoked_at = '';
END;
