-- Processing takes place on immutable originals. Results are bounded, user-scoped
-- and referenced only from the originating conversation and attachment.
CREATE TABLE capability_results (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    attachment_id TEXT NOT NULL REFERENCES attachments(id) ON DELETE CASCADE,
    cache_key TEXT NOT NULL,
    operation TEXT NOT NULL,
    content TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY(user_id, conversation_id, attachment_id, cache_key)
);

ALTER TABLE conversations ADD COLUMN pipeline_mode TEXT NOT NULL DEFAULT 'inherit'
    CHECK (pipeline_mode IN ('inherit','on','off'));

-- Pin existing specialized roles before chat model changes can alter an implicit model.
UPDATE role_profiles
SET model_id = COALESCE((
    SELECT model_id FROM provider_connections
    WHERE provider_connections.id = role_profiles.connection_id
      AND provider_connections.user_id = role_profiles.user_id
), '')
WHERE role_name IN ('vision','asr','text_norm') AND model_id = '' AND connection_id <> '';
