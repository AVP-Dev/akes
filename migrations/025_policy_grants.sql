-- One-shot and scoped path grants for managed autonomy policy decisions.
CREATE TABLE IF NOT EXISTS policy_grants (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    conversation_id TEXT NOT NULL DEFAULT '',
    task_id TEXT NOT NULL DEFAULT '',
    execution_scope_id TEXT NOT NULL DEFAULT '',
    mode TEXT NOT NULL DEFAULT '',
    impact TEXT NOT NULL,
    operation TEXT NOT NULL DEFAULT '',
    path TEXT NOT NULL,
    canonical_path TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'active', -- active, used, revoked, expired
    use_count INTEGER NOT NULL DEFAULT 0,
    max_uses INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL DEFAULT '',
    used_at TEXT NOT NULL DEFAULT '',
    revoked_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_policy_grants_user_status ON policy_grants(user_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_policy_grants_scope ON policy_grants(user_id, conversation_id, task_id, execution_scope_id, status);
CREATE INDEX IF NOT EXISTS idx_policy_grants_path ON policy_grants(user_id, canonical_path, status);
