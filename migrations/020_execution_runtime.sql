-- 020_execution_runtime.sql: Execution Runtime workspaces, code executions, and generated artifacts.

CREATE TABLE IF NOT EXISTS exec_workspaces (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    type TEXT NOT NULL CHECK(type IN ('temporary', 'conversation', 'project')),
    status TEXT NOT NULL CHECK(status IN ('active', 'expired', 'deleted')) DEFAULT 'active',
    conversation_id TEXT NOT NULL DEFAULT '',
    project_id TEXT NOT NULL DEFAULT '',
    root_path TEXT NOT NULL,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    expires_at TEXT NOT NULL DEFAULT '',
    deleted_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_exec_workspaces_user_type_status
    ON exec_workspaces(user_id, type, status);
CREATE INDEX IF NOT EXISTS idx_exec_workspaces_conv
    ON exec_workspaces(user_id, conversation_id, status);
CREATE INDEX IF NOT EXISTS idx_exec_workspaces_proj
    ON exec_workspaces(user_id, project_id, status);
CREATE INDEX IF NOT EXISTS idx_exec_workspaces_expiry
    ON exec_workspaces(status, type, expires_at);

CREATE TABLE IF NOT EXISTS code_executions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    workspace_id TEXT NOT NULL REFERENCES exec_workspaces(id) ON DELETE CASCADE,
    conversation_id TEXT NOT NULL DEFAULT '',
    language TEXT NOT NULL CHECK(language IN ('python', 'go', 'bash')),
    entrypoint TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK(status IN ('running', 'completed', 'failed', 'timed_out', 'cancelled', 'blocked')),
    exit_code INTEGER NOT NULL DEFAULT -1,
    duration_ms INTEGER NOT NULL DEFAULT 0,
    stdout_bytes INTEGER NOT NULL DEFAULT 0,
    stderr_bytes INTEGER NOT NULL DEFAULT 0,
    truncated INTEGER NOT NULL DEFAULT 0,
    sandbox_backend TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    finished_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_code_executions_workspace
    ON code_executions(user_id, workspace_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_code_executions_conv
    ON code_executions(user_id, conversation_id, created_at DESC);

CREATE TABLE IF NOT EXISTS execution_artifacts (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    workspace_id TEXT NOT NULL REFERENCES exec_workspaces(id) ON DELETE CASCADE,
    execution_id TEXT NOT NULL REFERENCES code_executions(id) ON DELETE CASCADE,
    conversation_id TEXT NOT NULL DEFAULT '',
    message_id TEXT NOT NULL DEFAULT '',
    filename TEXT NOT NULL,
    safe_name TEXT NOT NULL,
    rel_path TEXT NOT NULL,
    mime_type TEXT NOT NULL,
    size_bytes INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    storage_path TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_execution_artifacts_conv
    ON execution_artifacts(user_id, conversation_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_execution_artifacts_exec
    ON execution_artifacts(execution_id);
CREATE INDEX IF NOT EXISTS idx_execution_artifacts_msg
    ON execution_artifacts(message_id);

-- Reversible rollback SQL (AKES forward-only migrator runs .sql files once; run manually if rolling back):
-- DROP INDEX IF EXISTS idx_execution_artifacts_msg;
-- DROP INDEX IF EXISTS idx_execution_artifacts_exec;
-- DROP INDEX IF EXISTS idx_execution_artifacts_conv;
-- DROP TABLE IF EXISTS execution_artifacts;
-- DROP INDEX IF EXISTS idx_code_executions_conv;
-- DROP INDEX IF EXISTS idx_code_executions_workspace;
-- DROP TABLE IF EXISTS code_executions;
-- DROP INDEX IF EXISTS idx_exec_workspaces_expiry;
-- DROP INDEX IF EXISTS idx_exec_workspaces_proj;
-- DROP INDEX IF EXISTS idx_exec_workspaces_conv;
-- DROP INDEX IF EXISTS idx_exec_workspaces_user_type_status;
-- DROP TABLE IF EXISTS exec_workspaces;
