# AKES — Personal AI Harness

Self-hosted, single-user/multi-user, single-binary, single-database Personal AI Harness (`v0.4.13`) with long-term memory, procedural skills, local sandboxed execution runtime, repository exploration, task orchestration, MCP/Telegram integrations, and sandboxed CLI agent execution.

This file contains the project's working agreements aligned with the [onboarding protocol](docs/onboarding-protocol.md).

The engineering-standard reconciliation uses Agent Starter Kit revision `e117fdbc533e24efcdac3040ad8866fd81e8692b` (2026-11-30). AKES-specific contracts and stricter boundaries below take precedence where they are more restrictive; detailed execution and verification guidance lives in [verification](docs/verification.md).

## Project context

- **Stack and versions:** Go 1.26+ (`CGO_ENABLED=0`), pure-Go SQLite (`modernc.org/sqlite`, WAL + FTS5), HTML + Go `html/template` + HTMX 2.0 + minimal JS (embedded via `embed.FS`), YAML (`gopkg.in/yaml.v3`), OpenAI-compatible HTTP LLM/ASR clients, Git CLI + GitHub REST API, isolated CLI agent subprocesses + Git worktrees.
- **Structure and module owners:**
  - `cmd/akes/` — CLI entrypoint (`serve`, `health`, `backup`, `restore`, `doctor`, `set-password`, `cli-login`).
  - `internal/config/` — YAML config loading, env overrides, validation, secret resolution.
  - `internal/domain/` — shared domain types, enums, state transitions, user/correlation IDs.
  - `internal/storage/` — SQLite connection pool (WAL, FK, busy_timeout), versioned migrations (`migrations/`), backup/restore, audit journal.
  - `internal/security/` — auth (scrypt/HMAC sessions, CSRF, login rate limiting), AES-256-GCM vault, SSRF guards, secret redaction, path traversal guards, pre-execution command filter (`InspectExecCommand`), OS/container sandbox detection & enforcement (`bwrap`, `sandbox-exec`, `docker`).
  - `internal/llm/` — LLM provider interface, OpenAI-compatible adapter (streaming, tool calling, vision, rate-limit/retry, provider-aware `prompt_cache_key`, `FallbackProvider`, metering).
  - `internal/context/` — layered context builder (`Stable / Context / Volatile`), token budgeting, zero-LLM historical tool output pruning.
  - `internal/memory/` — long-term memory store, SQLite FTS5 + BM25 bilingual (EN/RU) search, deduplication, superseding, candidate proposal.
  - `internal/skills/` — user-isolated, versioned procedural skills (`skills` + `skill_revisions`) with `skill.list`, `skill.view`, `skill.save`, `skill.archive`.
  - `internal/projects/` + `internal/git/` + `internal/github/` — project registry, safe Git sync (commit SHA pinning, dirty-tree protection), GitHub REST API client, read-only repo exploration.
  - `internal/tools/` — structured Tool Registry with schema validation, permission gates, timeouts, output truncation, audit logging.
  - `internal/tasks/` + `internal/approvals/` + `internal/execution/` + `internal/agents/` — task state machine, explicit approval binding, persistent SQLite queue + worker pool, Git worktrees, CLI agent adapters (`codex`, `claude`, `opencode`, `pi`, `omp`, `agy`, `generic`), output verification.
  - `internal/mcp/` — pure-Go SSRF-safe JSON-RPC 2.0 MCP HTTP client (`AccessExecute` default for non-allowlisted tools).
  - `internal/scheduler/` — SQLite-backed recurring job scheduler (`@every`, `@hourly`, `@daily`, `HH:MM` UTC).
  - `internal/gateway/` — fail-closed Telegram Bot API gateway (`AllowedChatUsers` mapping).
  - `internal/attachments/` + `internal/speech/` — safe file/image uploads (magic-byte sniffing, SHA-256 deduplication) and ASR provider (`OpenAI-compatible /audio/transcriptions`).
  - `internal/conversation/` + `internal/web/` — conversations, agent loop, `conversation.search`, `conversation.clarify`, `conversation.todo_update`, `conversation.delegate_readonly`, HTTP/SSE server, i18n (EN primary, RU secondary), embedded templates/PWA static assets.
- **Development and verification commands:**
  - `./scripts/verify-project.sh` — full Acceptance Gate (`gofmt-check`, `go-vet`, `go-test`, `go-test-race`, `security-secrets`, `build-linux-amd64`, `build-linux-arm64`).
  - `go test ./...` — unit and integration tests (uses mock LLM and mock CLI executor; no paid APIs required).
- **Operational stage and review triggers:** `Production-ready self-hosted binary (v0.4.13)`. Security, SQLite transactional integrity, prompt injection defenses, CLI executor isolation, and secret redaction apply at production strictness. Review triggers: adding remote executors, changing DB schemas, adding new external providers.

## Mandatory boundaries

The human approvals in this section form the Confirmation Gate. Technical verification does not substitute for explicit approval.

| Zone | Authority |
|---|---|
| Zone 1 | The agent implements reversible changes within the accepted contract and verifies them with tests. |
| Zone 2 | Changes to schema, API contracts, permission models, sandbox policies, or task state transitions require separate explicit approval through the Confirmation Gate, alignment with the DESIGN manifest, and recording in an ADR before implementation. |
| Zone 3 | Irreversible external actions (Git push, PR/repo creation, merge, deployment, data deletion, running unisolated agents) require explicit user authorization. |

- A user's explicit authorization of an implementation task is sufficient authority to change source code within that task's agreed scope. No separate approval is needed for each file, component, or implementation stage. Obtain additional authorization before crossing the agreed scope or whenever the Confirmation Gate above applies; this does not authorize unrelated work or weaken any security boundary.
- This development-time authority applies to the agent implementing AKES under the user's task authorization. It does not grant permissions to agents launched by AKES: their runtime execution still requires server-side approval bound to `task_id` and `spec_hash`, permission checks, an isolated worktree and sandbox, and fail-closed enforcement.
- The LLM is never the source of truth for permissions, state transitions, or execution outcomes — all are enforced server-side.
- Secrets (API keys, GitHub tokens, session secrets, Telegram bot tokens) must never be hardcoded, stored in plaintext in SQLite, or exposed in logs, UI, or LLM context.
- If reliable OS/container isolation is unavailable, CLI agent execution is blocked by default; unisolated mode requires explicit user authorization.
- Formatting is checked without auto-rewriting in CI (`gofmt -l`).
- Preserve the Confirmation Gate and all project-specific security, data-integrity, and isolation requirements. An authorized task can proceed through its full agreed scope; intermediate checkpoints do not require renewed approval unless the next step crosses a Confirmation Gate boundary, the agreed scope, or an explicit hard limit.
- Prefer implementation once repository evidence establishes a safe approach. Keep research proportional, reuse current verified context and check results, and reopen investigation only for a concrete blocker, new evidence, or material risk.
- Documentation, development notes, and code comments are maintained in English; Russian is retained only as the secondary user-facing UI/system language.

## Result verification

1. Use proportionate targeted checks during development and maintain a cumulative functional audit of the changed behavior, affected consumers, regressions, and applicable security invariants. Reuse valid recent results when the code, environment, and scope they cover have not changed.
2. Run the unfiltered `./scripts/verify-project.sh` Acceptance Gate at the agreed acceptance boundary (before commit/release, or earlier when required by risk). Keep the required positive, negative, security, regression, `go vet`, formatting, secret-scan, and build checks intact; partial runs do not substitute for the full gate.
3. Limit unsuccessful retries to the specific blocker and change approach when evidence shows a retry would repeat the same failure. Continue independent authorized work and do not treat a blocked check as the whole task being blocked.
4. Update affected canonical documentation when behavior, architecture, contracts, or operational constraints change, regardless of diff size. Record accepted significant architectural decisions in an ADR. Update `docs/state.md` at meaningful project changes and handoffs, preserving existing history and linking durable verification evidence. Detailed policy: [verification](docs/verification.md); architecture, decisions, and design constraints: [architecture](docs/architecture.md), [decisions](docs/decisions.md), [design manifest](docs/design-akes-v0.1.0.md).
