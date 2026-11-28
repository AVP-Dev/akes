-- 005_multi_user.sql: Lightweight Multi-User accounts, RBAC, and strict per-user data isolation.

CREATE TABLE IF NOT EXISTS users (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL UNIQUE COLLATE NOCASE,
    role TEXT NOT NULL CHECK(role IN ('admin', 'user')) DEFAULT 'user',
    status TEXT NOT NULL CHECK(status IN ('active', 'blocked')) DEFAULT 'active',
    password_hash TEXT NOT NULL,
    must_change_password INTEGER NOT NULL DEFAULT 0,
    language TEXT NOT NULL DEFAULT 'ru',
    theme TEXT NOT NULL DEFAULT 'dark',
    max_concurrent_tasks INTEGER NOT NULL DEFAULT 0,
    max_storage_bytes INTEGER NOT NULL DEFAULT 0,
    last_login_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

ALTER TABLE auth_sessions ADD COLUMN user_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_auth_sessions_user ON auth_sessions(user_id);

CREATE TABLE IF NOT EXISTS user_settings (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    value_json TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (user_id, key)
);

-- Recreate projects with user_id and per-user slug uniqueness.
CREATE TABLE projects_new (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL,
    slug TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    github_repo_id INTEGER NOT NULL DEFAULT 0,
    github_full_name TEXT NOT NULL DEFAULT '',
    remote_url TEXT NOT NULL DEFAULT '',
    local_path TEXT NOT NULL DEFAULT '',
    default_branch TEXT NOT NULL DEFAULT 'main',
    working_branch TEXT NOT NULL DEFAULT '',
    rules_md TEXT NOT NULL DEFAULT '',
    preferred_agent TEXT NOT NULL DEFAULT '',
    last_sync_sha TEXT NOT NULL DEFAULT '',
    last_sync_status TEXT NOT NULL DEFAULT 'uninitialized',
    checks_json TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(user_id, slug)
);

INSERT INTO projects_new (
    id, user_id, name, slug, description, github_repo_id, github_full_name,
    remote_url, local_path, default_branch, working_branch, rules_md,
    preferred_agent, last_sync_sha, last_sync_status, checks_json, created_at, updated_at
)
SELECT
    id, '', name, slug, description, github_repo_id, github_full_name,
    remote_url, local_path, default_branch, working_branch, rules_md,
    preferred_agent, last_sync_sha, last_sync_status, checks_json, created_at, updated_at
FROM projects;

DROP TABLE projects;
ALTER TABLE projects_new RENAME TO projects;
CREATE INDEX IF NOT EXISTS idx_projects_github_repo_id ON projects(github_repo_id);
CREATE INDEX IF NOT EXISTS idx_projects_user ON projects(user_id, updated_at DESC);

ALTER TABLE conversations ADD COLUMN user_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_conversations_user ON conversations(user_id, updated_at DESC);

-- Memory isolation: add user_id, update uniqueness/hash indexes, and rebuild FTS5 with user_id.
ALTER TABLE memory_entries ADD COLUMN user_id TEXT NOT NULL DEFAULT '';
DROP INDEX IF EXISTS idx_memory_active_canonical;
DROP INDEX IF EXISTS idx_memory_content_hash;
CREATE UNIQUE INDEX IF NOT EXISTS idx_memory_active_canonical
    ON memory_entries(user_id, scope, COALESCE(project_id, ''), canonical_key)
    WHERE status = 'active' AND deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_memory_content_hash
    ON memory_entries(user_id, scope, COALESCE(project_id, ''), content_hash);
CREATE INDEX IF NOT EXISTS idx_memory_user_status
    ON memory_entries(user_id, project_id, status, scope, updated_at DESC);

DROP TRIGGER IF EXISTS trg_memory_ai;
DROP TRIGGER IF EXISTS trg_memory_ad;
DROP TRIGGER IF EXISTS trg_memory_au;
DROP TABLE IF EXISTS memory_fts;
DROP TABLE IF EXISTS memory_trigram_fts;

CREATE VIRTUAL TABLE memory_fts USING fts5(
    memory_id UNINDEXED,
    user_id UNINDEXED,
    project_id UNINDEXED,
    scope UNINDEXED,
    category UNINDEXED,
    title,
    content,
    canonical_key,
    tokenize='unicode61 remove_diacritics 2'
);

CREATE VIRTUAL TABLE memory_trigram_fts USING fts5(
    memory_id UNINDEXED,
    user_id UNINDEXED,
    project_id UNINDEXED,
    title,
    content,
    canonical_key,
    tokenize='trigram'
);

INSERT INTO memory_fts(memory_id, user_id, project_id, scope, category, title, content, canonical_key)
SELECT id, user_id, COALESCE(project_id, ''), scope, category, title, content, canonical_key FROM memory_entries;

INSERT INTO memory_trigram_fts(memory_id, user_id, project_id, title, content, canonical_key)
SELECT id, user_id, COALESCE(project_id, ''), title, content, canonical_key FROM memory_entries;

CREATE TRIGGER trg_memory_ai AFTER INSERT ON memory_entries BEGIN
    INSERT INTO memory_fts(memory_id, user_id, project_id, scope, category, title, content, canonical_key)
    VALUES (NEW.id, NEW.user_id, COALESCE(NEW.project_id, ''), NEW.scope, NEW.category, NEW.title, NEW.content, NEW.canonical_key);
    INSERT INTO memory_trigram_fts(memory_id, user_id, project_id, title, content, canonical_key)
    VALUES (NEW.id, NEW.user_id, COALESCE(NEW.project_id, ''), NEW.title, NEW.content, NEW.canonical_key);
END;

CREATE TRIGGER trg_memory_ad AFTER DELETE ON memory_entries BEGIN
    DELETE FROM memory_fts WHERE memory_id = OLD.id;
    DELETE FROM memory_trigram_fts WHERE memory_id = OLD.id;
END;

CREATE TRIGGER trg_memory_au AFTER UPDATE ON memory_entries BEGIN
    DELETE FROM memory_fts WHERE memory_id = OLD.id;
    DELETE FROM memory_trigram_fts WHERE memory_id = OLD.id;
    INSERT INTO memory_fts(memory_id, user_id, project_id, scope, category, title, content, canonical_key)
    VALUES (NEW.id, NEW.user_id, COALESCE(NEW.project_id, ''), NEW.scope, NEW.category, NEW.title, NEW.content, NEW.canonical_key);
    INSERT INTO memory_trigram_fts(memory_id, user_id, project_id, title, content, canonical_key)
    VALUES (NEW.id, NEW.user_id, COALESCE(NEW.project_id, ''), NEW.title, NEW.content, NEW.canonical_key);
END;

ALTER TABLE tasks ADD COLUMN user_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_tasks_user ON tasks(user_id, updated_at DESC);

ALTER TABLE approvals ADD COLUMN user_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_approvals_user ON approvals(user_id, task_id);

ALTER TABLE task_executions ADD COLUMN user_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_task_executions_user ON task_executions(user_id, task_id);

ALTER TABLE task_reviews ADD COLUMN user_id TEXT NOT NULL DEFAULT '';

-- Recreate attachments with user_id and per-user sha256 deduplication (no cross-user dedup leak).
CREATE TABLE attachments_new (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL DEFAULT '',
    conversation_id TEXT REFERENCES conversations(id) ON DELETE SET NULL,
    project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
    filename TEXT NOT NULL,
    safe_name TEXT NOT NULL,
    mime_type TEXT NOT NULL,
    kind TEXT NOT NULL,
    size_bytes INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    storage_path TEXT NOT NULL,
    created_at TEXT NOT NULL,
    UNIQUE(user_id, sha256)
);

INSERT INTO attachments_new (
    id, user_id, conversation_id, project_id, filename, safe_name,
    mime_type, kind, size_bytes, sha256, storage_path, created_at
)
SELECT
    id, '', conversation_id, project_id, filename, safe_name,
    mime_type, kind, size_bytes, sha256, storage_path, created_at
FROM attachments;

DROP TABLE attachments;
ALTER TABLE attachments_new RENAME TO attachments;
CREATE INDEX IF NOT EXISTS idx_attachments_conv ON attachments(conversation_id);
CREATE INDEX IF NOT EXISTS idx_attachments_user ON attachments(user_id, conversation_id);

ALTER TABLE audit_events ADD COLUMN user_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_audit_events_user ON audit_events(user_id, created_at DESC);

CREATE TABLE IF NOT EXISTS user_cli_agents (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    agent_name TEXT NOT NULL,
    auth_status TEXT NOT NULL DEFAULT 'unknown',
    cli_home_dir TEXT NOT NULL DEFAULT '',
    last_checked_at TEXT NOT NULL DEFAULT '',
    last_live_checked_at TEXT NOT NULL DEFAULT '',
    details_json TEXT NOT NULL DEFAULT '{}',
    PRIMARY KEY (user_id, agent_name)
);
