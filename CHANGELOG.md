# Changelog

## [Unreleased]

### Added (Growth Roadmap — In Progress)
- **G2.2 Native Coding Executor:** Added built-in `runNativeAttempt` writer loop (`internal/execution/native.go`) using isolated `WorkspaceToolbox`, `SupportsTools` gate, specification-preserving context compaction, loop guard, and `AutonomyBudget` accounting; added `ExecutionConfig.DefaultExecutor` (`auto`/`native`/CLI) with automatic fallback to Native when external CLIs are missing (`Runner.resolveExecutor`), Web UI executor selection on `/agents`, `/tasks`, and `/settings`, and zero-CLI E2E coverage (`g2_native_test.go`).
- **G2.1 Workspace Write, Patch & Exec Tools:** Added `DefinitionsForAccess` filtering to isolate Conversation Agent Loop (`READ+PREPARE` only) from execution tools; implemented confined `WorkspaceToolbox` (`internal/execution/toolbox.go`) with `os.OpenRoot`, `AllowedScope`, `.git`/secret blocking, `expected_sha256` optimistic concurrency (`fs.create`, `fs.write`, `fs.apply_patch`, `fs.mkdir`, `fs.move`, `fs.delete`), workspace-scoped read/git tools, and allowlisted sandboxed `exec.run`/`exec.status`/`exec.cancel` (`Setpgid`).
- **G1.3 Correction Loop, Autonomy Budget & Stagnation Guard:** Added automated bounded `Writer -> Verification -> Critic -> Correction` loop (`internal/execution/runner.go`, `stagnation.go`), scoped correction packets, `AutonomyBudget` (`max_corrections`, LLM calls, tokens, duration), `StagnationTracker` (unchanged `patch_sha256`, A->B->A oscillation, repeating findings), single-writer workspace locking, `SwitchExecutor` (`POST /tasks/{id}/switch-executor`, `task.switch_executor`) preserving spec/worktree/budget across restarts, Critic review visibility in `task.status`/`task.result`, and automated G1 acceptance tests (`g1_scenarios_test.go`).
- **G1.2 Sandboxed Project Checks & Critic Review Contract:** Added allowlisted deterministic project check execution (`internal/projects/checks.go`, `internal/execution/checks.go`, `project.set_checks`) isolated via `security.WrapCommand`; implemented `internal/review` Structured Review Contract validator (strict schema, mandatory criterion coverage, out-of-scope backlog routing, ground-truth approval blocking), isolated LLM `Critic`, immutable `task_reviews` persistence (`GET /tasks/{id}/review`), and post-review `RevisionID` verification in `Runner` & `PublishTask`.
- **G1.1 Spec & Revision Identity:** Added migration `002_growth_g1.sql`; normalized stable `REQ-XX` and `AC-XX` identifiers on task requirements/acceptance criteria; added `ForbiddenActions` and `LinkedDecisions` to task specification & `spec_hash`; implemented canonical `RevisionSnapshot` (`RevisionID` + `PatchSHA256`, fail-closed on size cap) in `internal/git/revision.go` (adapted from TALOS); bound `PublishTask` to verified live `RevisionID` (`ErrRevisionMismatch` on post-verification mutation).

### Fixed & Hardened (Post-v0.1.0 Stabilization)
- **Security:** Bumped Go toolchain baseline in `go.mod` to `1.26.11` (`govulncheck` clean); enforced `os.OpenRoot` + symlink target checks in `fs.*` tools; hardened `bwrap`, `sandbox-exec` (isolated `TMPDIR` and realpath resolution), and `docker` (`--pids-limit`); disabled Git hooks/fsmonitor (`core.hooksPath=/dev/null`, `core.fsmonitor=false`) and verified `.git` file integrity in worktrees; added `Origin` checks on state-changing HTTP requests; removed external CDN HTMX dependency; persisted auto-generated `auth.session_secret` in SQLite `settings`.
- **Execution & Memory:** Fixed `memory.RetrieveRelevant` project isolation (`GlobalOnly`); surfaced FTS5 query errors and tokenized `SearchMessagesFTS`; added process-group (`Setpgid`) termination on cancel/timeout; included untracked files in `WorktreeDiff`; prevented false `completed` on zero Git changes; diagnosed unborn `HEAD` clearly; serialized `ApproveAndEnqueue` and `PublishTask`; added `GET` retry/pagination in GitHub client.
- **Operations & UI:** Changed `akes set-password` to no-echo TTY / `--stdin` (rejected `argv`); added `akes.lock` (`flock`) to prevent `restore` while `serve` is running; made `backup` atomic via `.tmp` + `Statfs` space check + `--force` conflict guard; enforced `max_storage_bytes` quota and `workspace_retention_days` cleanup; loaded persisted `akes.runtime.yaml` on startup; added SSE auto-reconnect on page reload, MIME-aware ASR filenames with retry preservation, and `Reopen Draft` task button.
- **Docs:** Added [docs/growth-roadmap.md](docs/growth-roadmap.md) as the unified stabilization and growth plan.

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
