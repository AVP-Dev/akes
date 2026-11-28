-- AKES Audit Fixes: persistent Autonomy Budget accounting on tasks.
-- Preserves LLM calls, token usage, unknown-token indicator, and elapsed duration across restarts and executor switches.

ALTER TABLE tasks ADD COLUMN llm_calls_used INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN tokens_used INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN tokens_unknown INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN elapsed_seconds INTEGER NOT NULL DEFAULT 0;
