CREATE TABLE IF NOT EXISTS skills (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL,
	project_id TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL,
	description TEXT NOT NULL,
	content TEXT NOT NULL,
	version INTEGER NOT NULL DEFAULT 1,
	source TEXT NOT NULL DEFAULT 'user',
	status TEXT NOT NULL DEFAULT 'active',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE(user_id, project_id, name)
);

CREATE INDEX IF NOT EXISTS idx_skills_user_status ON skills(user_id, status, project_id);

CREATE TABLE IF NOT EXISTS skill_revisions (
	id TEXT PRIMARY KEY,
	skill_id TEXT NOT NULL REFERENCES skills(id) ON DELETE CASCADE,
	user_id TEXT NOT NULL,
	version INTEGER NOT NULL,
	description TEXT NOT NULL,
	content TEXT NOT NULL,
	change_note TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_skill_revisions_skill ON skill_revisions(skill_id, version DESC);

CREATE TABLE IF NOT EXISTS conversation_todos (
	conversation_id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL,
	items_json TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
