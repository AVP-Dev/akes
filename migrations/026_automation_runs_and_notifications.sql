ALTER TABLE scheduled_jobs ADD COLUMN notification_mode TEXT NOT NULL DEFAULT 'off'
    CHECK (notification_mode IN ('off', 'status', 'summary'));

CREATE TABLE automation_telegram_links (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    chat_id INTEGER UNIQUE NOT NULL
);

CREATE TABLE automation_telegram_codes (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    code_hash TEXT UNIQUE NOT NULL,
    expires_at TEXT NOT NULL
);

CREATE TABLE scheduled_job_runs (
    id TEXT PRIMARY KEY,
    job_id TEXT NOT NULL REFERENCES scheduled_jobs(id) ON DELETE CASCADE,
    scheduled_at TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('queued', 'running', 'ok', 'error', 'interrupted')),
    result_id TEXT NOT NULL DEFAULT '',
    result_kind TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    started_at TEXT NOT NULL DEFAULT '',
    finished_at TEXT NOT NULL DEFAULT '',
    UNIQUE (job_id, scheduled_at)
);

CREATE INDEX idx_scheduled_job_runs_queue ON scheduled_job_runs(state, scheduled_at);
CREATE UNIQUE INDEX idx_scheduled_job_runs_active ON scheduled_job_runs(job_id)
    WHERE state IN ('queued', 'running');

CREATE TABLE automation_notification_outbox (
    run_id TEXT PRIMARY KEY REFERENCES scheduled_job_runs(id) ON DELETE CASCADE,
    chat_id INTEGER NOT NULL,
    body TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'sent', 'failed', 'canceled'))
);

CREATE INDEX idx_automation_notification_due ON automation_notification_outbox(state, next_attempt_at);
