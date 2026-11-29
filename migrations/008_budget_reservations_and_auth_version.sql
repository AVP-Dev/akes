CREATE TABLE IF NOT EXISTS budget_reservations (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    connection_id TEXT NOT NULL DEFAULT '',
    reserved_requests INTEGER NOT NULL DEFAULT 1,
    reserved_tokens INTEGER NOT NULL DEFAULT 0,
    reserved_cost_usd REAL NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT 'reserved',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_budget_reservations_user_status ON budget_reservations(user_id, status, connection_id);

ALTER TABLE users ADD COLUMN auth_version INTEGER NOT NULL DEFAULT 1;
