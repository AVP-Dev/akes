-- 021_provider_models_and_user_rules.sql: Persistent provider model catalog and optional per-user rules profile.

CREATE TABLE IF NOT EXISTS provider_models (
    connection_id TEXT NOT NULL REFERENCES provider_connections(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    model_id TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    is_free INTEGER,
    pricing_known INTEGER NOT NULL DEFAULT 0,
    prompt_price TEXT NOT NULL DEFAULT '',
    completion_price TEXT NOT NULL DEFAULT '',
    context_length INTEGER NOT NULL DEFAULT 0,
    available INTEGER NOT NULL DEFAULT 1,
    updated_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (connection_id, model_id)
);

CREATE INDEX IF NOT EXISTS idx_provider_models_lookup ON provider_models(user_id, connection_id, available, is_free);

CREATE TABLE IF NOT EXISTS user_prompt_rules (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    enabled INTEGER NOT NULL DEFAULT 0,
    rules_text TEXT NOT NULL DEFAULT '',
    preset_name TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);
