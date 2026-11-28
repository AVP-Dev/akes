-- 006_providers_and_profiles.sql: Per-user provider connections, encrypted credential vault, and role profiles.

CREATE TABLE IF NOT EXISTS provider_connections (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('cloud_api', 'local', 'subscription')),
    provider_preset TEXT NOT NULL DEFAULT 'custom',
    protocol TEXT NOT NULL DEFAULT 'openai-compatible',
    base_url TEXT NOT NULL DEFAULT '',
    model_id TEXT NOT NULL DEFAULT '',
    model_verified INTEGER NOT NULL DEFAULT 0,
    auth_mode TEXT NOT NULL CHECK(auth_mode IN ('none', 'env_ref', 'vault_secret', 'oauth', 'cli_delegated')) DEFAULT 'none',
    credential_ref TEXT NOT NULL DEFAULT '',
    timeout_seconds INTEGER NOT NULL DEFAULT 120,
    context_limit INTEGER NOT NULL DEFAULT 32768,
    max_output_tokens INTEGER NOT NULL DEFAULT 4096,
    temperature REAL NOT NULL DEFAULT 0.2,
    use_temperature INTEGER NOT NULL DEFAULT 1,
    is_paid INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1,
    allow_private_network INTEGER NOT NULL DEFAULT 0,
    capabilities_json TEXT NOT NULL DEFAULT '{}',
    status TEXT NOT NULL DEFAULT 'untested',
    last_checked_at TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    known_limits TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(user_id, name)
);

CREATE INDEX IF NOT EXISTS idx_provider_connections_user ON provider_connections(user_id, kind, enabled);

CREATE TABLE IF NOT EXISTS encrypted_credentials (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    nonce_b64 TEXT NOT NULL,
    ciphertext_b64 TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_encrypted_credentials_user ON encrypted_credentials(user_id);

CREATE TABLE IF NOT EXISTS role_profiles (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    scope_type TEXT NOT NULL CHECK(scope_type IN ('user', 'project', 'conversation', 'task')) DEFAULT 'user',
    scope_id TEXT NOT NULL DEFAULT '',
    role_name TEXT NOT NULL CHECK(role_name IN ('conversation', 'supervisor', 'writer', 'critic', 'memory', 'vision', 'asr', 'text_norm', 'executor')),
    connection_id TEXT NOT NULL DEFAULT '',
    model_id TEXT NOT NULL DEFAULT '',
    executor_name TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL,
    UNIQUE(user_id, scope_type, scope_id, role_name)
);

CREATE INDEX IF NOT EXISTS idx_role_profiles_lookup ON role_profiles(user_id, scope_type, scope_id, role_name);
