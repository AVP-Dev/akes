# Changelog

## [0.1.0] - 2026-11-28

### Added
- Initial vertical slice of **AKES — Personal AI Harness**.
- Pure-Go SQLite (`modernc.org/sqlite`, `CGO_ENABLED=0`) storage with WAL, foreign keys, versioned migrations, `VACUUM INTO` backups, and restore command.
- Bilingual (RU/EN) FTS5 (`unicode61` + `trigram`) search over both `memory_entries` and original conversation `messages`.
- Single-user authentication with PBKDF2-SHA256, SQLite-backed sessions, CSRF protection, login rate limiting, and secret redaction.
- OpenAI-compatible LLM adapter with NVIDIA NIM defaults, streaming SSE, tool calling, vision routing, and bounded retry/rate-limit handling.
- Dynamic Context Manager with token budgeting, prompt-injection security boundary, and discussion summarization.
- Server-enforced Tool Registry (`memory.*`, `project.*`, `fs.*`, `git.*`, `github.*`, `task.*`, `agent.*`) with JSON schema validation, timeouts, truncation, and audit logging.
- Project Manager with safe Git sync (dirty/diverged detection, commit SHA pinning) and GitHub REST API client.
- Task finite state machine, `spec_hash`-bound approvals, atomic SQLite worker queue, crash recovery (`interrupted`), isolated Git worktrees, fail-closed OS/container sandboxing (`bwrap`, `sandbox-exec`, `docker`), CLI adapters (`codex`, `opencode`, `pi`, `omp`, `agy`, `generic`), and diff/scope verification.
- Responsive light/dark Web UI (RU/EN), PWA manifest and static-only service worker, safe attachment uploads with SHA-256 deduplication, and OpenAI-compatible ASR voice transcription.
- GitHub Actions CI (`ci.yml`) and release (`release.yml`) workflows, systemd unit (`deploy/akes.service`).
