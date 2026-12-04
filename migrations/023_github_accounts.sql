-- 023_github_accounts.sql: Native GitHub App integration — per-user connected accounts
-- with OAuth expiring tokens (vault-sealed) and refresh-token rotation support.

CREATE TABLE IF NOT EXISTS github_accounts (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    login TEXT NOT NULL,
    account_type TEXT NOT NULL DEFAULT 'User' CHECK(account_type IN ('User', 'Organization')),
    auth_method TEXT NOT NULL DEFAULT 'device' CHECK(auth_method IN ('device', 'oauth_web', 'env_ref')),
    client_id TEXT NOT NULL DEFAULT '',
    token_nonce TEXT NOT NULL DEFAULT '',
    token_ciphertext TEXT NOT NULL DEFAULT '',
    token_env TEXT NOT NULL DEFAULT '',
    refresh_nonce TEXT NOT NULL DEFAULT '',
    refresh_ciphertext TEXT NOT NULL DEFAULT '',
    scopes TEXT NOT NULL DEFAULT '',
    token_expires_at TEXT NOT NULL DEFAULT '',
    refresh_expires_at TEXT NOT NULL DEFAULT '',
    github_app_slug TEXT NOT NULL DEFAULT '',
    installation_id INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active', 'reauth_required', 'revoked')),
    last_error TEXT NOT NULL DEFAULT '',
    last_checked_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(user_id, login)
);

CREATE INDEX IF NOT EXISTS idx_github_accounts_user_status
    ON github_accounts(user_id, status, created_at DESC);

-- Reversible rollback SQL (run manually if rolling back):
-- DROP INDEX IF EXISTS idx_github_accounts_user_status;
-- DROP TABLE IF EXISTS github_accounts;
