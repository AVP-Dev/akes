# AKES Architecture (`v0.2.2`)

AKES is built as a modular Go monolith (`Lightweight Multi-User, Single Binary, Single Database`) following KISS, YAGNI, DRY, and strict separation of read-only exploration and side-effecting execution.

## Package Map (`internal/` and `cmd/`)

- `cmd/akes/main.go` — CLI entrypoint (`serve`, `health`, `backup`, `restore`, `doctor`, `set-password`, `cli-login`).
- `internal/app/` — composition root (`Application`) wiring subsystems, background lifecycles, and HTTP routes.
- `internal/config/` — YAML config (`akes.yaml`) loading, `AKES_*` env overrides, validation, and secret resolution.
- `internal/domain/` — shared domain enums (`AccessLevel`, `TaskStatus`, `MemoryScope`, `MemoryStatus`), user/correlation IDs.
- `internal/storage/` — single SQLite database (`modernc.org/sqlite`, `CGO_ENABLED=0`, WAL, FK, `busy_timeout`), versioned migrations (`migrations/001..016`), `VACUUM INTO` and `.tar.gz` backups with crash-safe restore journal, audit journal (`audit_events`).
- `internal/decision/` + `internal/modelmanager/` — shared capability-based decision API and versioned profiles, Julia 1.5 ONNX INT8 adapter, plus hash-verified local model/runtime lifecycle outside SQLite.
- `internal/users/` — user accounts (`admin` / `user`), idempotent Single-User -> Multi-User migration, status and passphrase management.
- `internal/providers/` + `internal/usage/` — personal provider connections (`cloud_api`, `local`, `subscription`), `role_profiles` hierarchy, usage accounting, quotas, and atomic budget reservations.
- `internal/observability/` — structured JSON logger (`log/slog`) with file rotation and automatic secret redaction.
- `internal/security/` — authentication (scrypt/PBKDF2, rate limiter, CSRF), AES-256-GCM vault, SSRF guards, `Redactor`, `SafeJoin`, sensitive path filter, pre-execution shell command filter (`InspectExecCommand`), OS/container sandbox detection & enforcement (`bwrap`, `sandbox-exec`, `docker`).
- `internal/llm/` — `Provider` interface, OpenAI-compatible HTTP/SSE adapter, provider-aware `prompt_cache_key`, `FallbackProvider`, and per-user `Manager`.
- `internal/context/` — layered context builder (`Stable / Context / Volatile`), token budgeting, zero-LLM historical tool output pruning, and prompt injection boundary.
- `internal/conversation/` — conversation & message storage (with FTS5 indexing), SSE broker, Core Agent Loop, `conversation.search`, `conversation.clarify`, `conversation.todo_update`, and `conversation.delegate_readonly`.
- `internal/tools/` — server-side Tool Registry with JSON Schema validation, permission gates, timeouts, output truncation, and audit logging.
- `internal/memory/` — long-term memory on SQLite FTS5 (`unicode61` + `trigram`), deduplication, superseding (`supersedes_id`), deletion protection.
- `internal/skills/` — user-isolated, versioned procedural skills (`skills` + `skill_revisions`) with `skill.list`, `skill.view`, `skill.save`, `skill.archive`.
- `internal/git/` + `internal/github/` + `internal/projects/` — safe Git operations, GitHub REST API client, project registry, and read-only `fs.*` tools.
- `internal/approvals/` + `internal/tasks/` + `internal/agents/` + `internal/execution/` — task state machine, `spec_hash`-bound approvals, atomic SQLite queue, Git worktrees, CLI adapters, diff/scope verification, and evidence-backed completion gates.
- `internal/mcp/` — pure-Go SSRF-safe JSON-RPC 2.0 MCP HTTP client (`AccessExecute` default for non-allowlisted tools).
- `internal/scheduler/` — SQLite-backed recurring job scheduler (`@every`, `@hourly`, `@daily`, `HH:MM` UTC).
- `internal/gateway/` — fail-closed Telegram Bot API gateway (`AllowedChatUsers` mapping).
- `internal/terminal/` — host diagnostics, approval-gated actions, and typed conversation file tools. Temporary file scopes use the existing ActionStore and Go Policy Engine; a complete self-contained file request receives only `file.prepare` and one grouped `file.execute_workflow` schema plus current-turn context. The operation plan is derived from the request. Explicitly bounded user permission can create the exact generated-root task grant automatically; absent that permission or when a confident applied Decision Service review signal exists, AKES presents the generated scope for review. The grouped workflow uses the existing typed `file.create`/`file.read`/`file.delete` checks, compares read-back content, and finishes through the existing empty-directory check and task-grant revocation. All file access remains confined under `os.Root`.
- `internal/attachments/` + `internal/speech/` + `internal/capabilities/` — safe file/image uploads (magic-byte sniffing + SHA-256), OpenAI-compatible ASR, and local-first media/vision pipeline.
- `internal/web/` + `web/` — embedded (`embed.FS`) HTTP/SSE server, i18n (EN primary, RU secondary), responsive UI, and PWA.

## Separation of Exploration and Execution

1. **Exploration (`READ` / `PREPARE`):** memory/history search, remote ref sync with commit SHA pinning, file reads/search, read-only subagent delegation. Target source code is never modified.
2. **Execution (`EXECUTE`):** available only after explicit human approval bound to `task_id` and `spec_hash`, executed inside an isolated Git worktree and OS/container sandbox.
3. **Publication (`PUBLISH`):** committing, pushing branches, and creating PRs or repositories require separate explicit user confirmation.

## Decision Service Integration

Conversation intent and routing profiles are batched once per user turn. Tool routing candidates are derived from the turn's Tool Registry definitions after access-level, user-setting, and capability filters, then shortlisted against the request (18 concrete tools, `none`, and a full-registry primary-model fallback); an accepted exact tool route moves that tool to the front while retaining the complete filtered registry. An accepted `tool_required=false` result omits tool schemas on an ordinary turn; a self-contained temporary-file workflow keeps only `file.prepare` and the grouped `file.execute_workflow` schema plus current-turn context, including on same-turn and background continuations. The grouped tool performs the complete create/read-verify/delete/finish sequence under the existing per-operation Go policy checks. After an executed tool batch, `execution_strategy` and `step_completeness` share one bounded, redacted inference batch; step completeness is omitted while approval is pending. `request_approval` blocks unscoped typed file mutations. Preparing a temporary file scope makes one bounded `action_risk` + `approval_recommendation` batch over the current request and derived operations/root. Go Policy Engine may create an exact task grant without an extra confirmation only when the current request explicitly authorizes all operations inside the new system-generated temporary root for that task. Otherwise a review card is required; applied, high-confidence deny or require-approval recommendations may also hold the plan. Uncertain advice cannot override explicit permission, and model output never grants authority. Local and Cloudflare providers receive the same typed profile contracts. The Decision Service never dispatches tools or grants permissions; Tool Registry and Go policy checks remain authoritative. Scoped terminal grants distinguish once/task/session/always, carry finite expiry, command/resource limits, exclusions and a risk ceiling, and use no-shell filesystem execution under granted roots. Temporary conversation scopes expire with the execution scope. See [ADR-022](decisions.md#adr-022-event-driven-decision-feedback-and-dynamic-tool-routing), [ADR-023](decisions.md#adr-023-scoped-terminal-grants-and-execution-stage-decisions), [ADR-024](decisions.md#adr-024-typed-conversation-file-operations-and-semantic-review), and [ADR-025](decisions.md#adr-025-explicitly-authorized-temporary-file-scopes).
