-- Pending approval-gated host terminal actions scoped to users and conversations.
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
    resolved_at TEXT,
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_terminal_pending_actions_user_conv ON terminal_pending_actions(user_id, conversation_id, status);
CREATE INDEX IF NOT EXISTS idx_terminal_pending_actions_status ON terminal_pending_actions(status, created_at);
