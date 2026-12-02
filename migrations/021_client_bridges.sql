-- 021_client_bridges.sql: Hybrid Mode zero-trust client capability bridges.

CREATE TABLE IF NOT EXISTS client_bridges (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    allowed_capabilities_json TEXT NOT NULL DEFAULT '{"fs_read":false,"fs_write":false,"cli_exec":false}',
    status TEXT NOT NULL CHECK(status IN ('active', 'revoked')) DEFAULT 'active',
    last_seen_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    revoked_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_client_bridges_user_status
    ON client_bridges(user_id, status, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_client_bridges_token_hash
    ON client_bridges(token_hash);

-- Reversible rollback SQL (run manually if rolling back):
-- DROP INDEX IF EXISTS idx_client_bridges_token_hash;
-- DROP INDEX IF EXISTS idx_client_bridges_user_status;
-- DROP TABLE IF EXISTS client_bridges;
