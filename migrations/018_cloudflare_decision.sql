CREATE TABLE IF NOT EXISTS decision_cloud_config (
  id TEXT PRIMARY KEY,
  enabled INTEGER NOT NULL DEFAULT 0,
  account_id TEXT NOT NULL DEFAULT '',
  token_nonce TEXT NOT NULL DEFAULT '',
  token_ciphertext TEXT NOT NULL DEFAULT '',
  token_env TEXT NOT NULL DEFAULT '',
  model_id TEXT NOT NULL DEFAULT '@cf/cloudflare/clef-flash',
  model_selector TEXT NOT NULL DEFAULT '',
  base_url TEXT NOT NULL DEFAULT '',
  mode TEXT NOT NULL DEFAULT '',
  primary_provider TEXT NOT NULL DEFAULT '',
  fallback_provider TEXT NOT NULL DEFAULT '',
  timeout_ms INTEGER NOT NULL DEFAULT 5000,
  total_budget_ms INTEGER NOT NULL DEFAULT 8000,
  max_concurrent INTEGER NOT NULL DEFAULT 4,
  daily_allowance_neurons REAL NOT NULL DEFAULT 10000,
  usage_limit_pct REAL NOT NULL DEFAULT 80,
  paid_overflow INTEGER NOT NULL DEFAULT 0,
  custom_models_json TEXT NOT NULL DEFAULT '[]',
  tariffs_json TEXT NOT NULL DEFAULT '{}',
  catalog_cache_json TEXT NOT NULL DEFAULT '[]',
  catalog_updated_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS cloudflare_budget_daily (
  account_id TEXT NOT NULL,
  utc_date TEXT NOT NULL,
  reserved_neurons REAL NOT NULL DEFAULT 0,
  used_neurons REAL NOT NULL DEFAULT 0,
  estimated_requests INTEGER NOT NULL DEFAULT 0,
  actual_requests INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (account_id, utc_date)
);
