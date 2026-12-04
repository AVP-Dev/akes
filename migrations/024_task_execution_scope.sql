CREATE TABLE IF NOT EXISTS task_execution_scopes (
    task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    execution_scope_id TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_task_execution_scopes_user_scope
    ON task_execution_scopes(user_id, execution_scope_id, created_at DESC);
