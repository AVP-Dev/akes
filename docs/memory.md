# Long-Term Memory & History (`v0.2.2`)

SQLite (`akes.db`) is the single source of truth for long-term memory, procedural skills, and conversation history.

## Memory Scopes (`scope`)

- `user` — user preferences, principles, working habits, and constraints.
- `project` — project purpose, stack, architecture, and repository specifics.
- `decision` — accepted decisions, rationale, alternatives, and validity status.
- `episodic` — notable discussions, events, and task outcomes.
- `idea` — unimplemented proposals and open questions.
- `experience` — discovered bugs, verified fixes, and lessons learned.

## Entry Statuses

- `candidate` — model-proposed candidate (not treated as confirmed fact).
- `active` — confirmed current entry.
- `superseded` — outdated decision replaced by a newer entry (`supersedes_id`).
- `archived` — archived entry.

## Bilingual Search (EN/RU FTS5 + BM25)

SQLite maintains two trigger-synchronized FTS5 indexes for `memory_entries` and `messages`:
1. `unicode61 remove_diacritics 2` — exact and prefix BM25 ranking across English and Russian words and identifiers.
2. `trigram` — morphology-tolerant substring search across Russian word forms and technical identifiers (`AuthMiddleware`, `camelCase`, file paths).

## Deduplication, Superseding & Deletion Protection

- **Deduplication:** unique partial index `(scope, COALESCE(project_id, ''), canonical_key)` for `active` entries plus `content_hash` (SHA-256) comparison. Entries from different projects are never merged.
- **Superseding:** updating with `Supersede` transitions the prior entry to `superseded` and links `supersedes_id`. Superseded entries are excluded from standard search.
- **Deletion Protection:** deleted entries (`deleted_at != NULL`) are removed from FTS5 and cannot be auto-recreated from historical conversations (`source != "user"`).

## Automatic History Retrieval & Rolling Summaries

On every user turn, AKES searches FTS5 locally across the current user's conversations using recent user utterances as search context, injecting matching snippets with source message/conversation IDs. Broad overview queries without keywords/dates/IDs include completed conversations via rolling summaries or short extractive excerpts from original messages.

Incremental rolling summaries are updated via the `memory` role when context overflow triggers `NeedsSummary` (for project conversations, preserving the G8 single-request plain-chat invariant). Message edits and rollbacks keep FTS5 synchronized via triggers and clear stale summaries. Deleting a conversation cascades to its summaries.

## Procedural Skills (`internal/skills/`)

Versioned, user-isolated how-to procedures are stored in `skills` and `skill_revisions` (`migrations/012_skills_and_todos.sql`) and exposed via `skill.list`, `skill.view`, `skill.save`, and `skill.archive`.
