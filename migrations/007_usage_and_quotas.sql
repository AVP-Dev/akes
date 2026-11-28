-- 007_usage_and_quotas.sql: Per-user usage accounting, subscription/API quotas, and budget limits.

CREATE TABLE IF NOT EXISTS usage_events (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    connection_id TEXT NOT NULL DEFAULT '',
    provider_preset TEXT NOT NULL DEFAULT '',
    model_id TEXT NOT NULL DEFAULT '',
    role_name TEXT NOT NULL DEFAULT '',
    project_id TEXT NOT NULL DEFAULT '',
    task_id TEXT NOT NULL DEFAULT '',
    request_count INTEGER NOT NULL DEFAULT 1,
    input_tokens INTEGER NOT NULL DEFAULT 0,
    output_tokens INTEGER NOT NULL DEFAULT 0,
    cached_tokens INTEGER NOT NULL DEFAULT 0,
    reasoning_tokens INTEGER NOT NULL DEFAULT 0,
    asr_seconds REAL NOT NULL DEFAULT 0,
    latency_ms INTEGER NOT NULL DEFAULT 0,
    cost_usd REAL NOT NULL DEFAULT 0,
    cost_status TEXT NOT NULL CHECK(cost_status IN ('provider_reported', 'estimated', 'unknown')) DEFAULT 'unknown',
    tariff_version TEXT NOT NULL DEFAULT '',
    error_code TEXT NOT NULL DEFAULT '',
    rate_limited INTEGER NOT NULL DEFAULT 0,
    retry_after_seconds INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_usage_events_user_time ON usage_events(user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_usage_events_conn ON usage_events(user_id, connection_id, created_at DESC);

CREATE TABLE IF NOT EXISTS provider_quotas (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    connection_id TEXT NOT NULL DEFAULT '',
    window_name TEXT NOT NULL,
    limit_type TEXT NOT NULL DEFAULT '',
    total_amount REAL NOT NULL DEFAULT 0,
    used_amount REAL NOT NULL DEFAULT 0,
    remaining_amount REAL NOT NULL DEFAULT 0,
    unit TEXT NOT NULL DEFAULT '',
    reset_at TEXT NOT NULL DEFAULT '',
    source_status TEXT NOT NULL CHECK(source_status IN ('provider_reported', 'locally_observed', 'estimated', 'unknown', 'stale', 'unsupported')) DEFAULT 'unknown',
    checked_at TEXT NOT NULL,
    UNIQUE(user_id, connection_id, window_name)
);

CREATE TABLE IF NOT EXISTS user_budgets (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    connection_id TEXT NOT NULL DEFAULT '',
    max_requests INTEGER NOT NULL DEFAULT 0,
    max_tokens INTEGER NOT NULL DEFAULT 0,
    max_cost_usd REAL NOT NULL DEFAULT 0,
    soft_warn_pct INTEGER NOT NULL DEFAULT 80,
    block_unknown_cost INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL,
    UNIQUE(user_id, connection_id)
);
