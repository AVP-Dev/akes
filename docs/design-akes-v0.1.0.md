# DESIGN: AKES v0.1.0 — Personal AI Harness

## 0. Context and Boundaries
- **Version:** `0.1.0`
- **Stack:** Go 1.26, `modernc.org/sqlite` (`CGO_ENABLED=0`), HTML/Go Templates/HTMX 2.0/minimal JS, YAML, Git CLI, GitHub REST API, OpenAI-compatible HTTP/SSE LLM & ASR.
- **Lifecycle stage:** `Prototype / MVP -> Production-grade single-user self-hosted binary` (security, data integrity, and executor isolation meet Production requirements from the first release).

## 1. System Invariants
1. **Code immutability without authorization:** Read-only exploration does not modify repositories; CLI agents are launched only after an explicit `approval` bound to a specific `task_id`, `spec_hash` (specification version), `project_id`, `action_type`, and `allowed_scope`.
2. **Server as source of truth:** The LLM never authorizes actions, never transitions task states directly, and never substitutes for result verification.
3. **Data and secret isolation:** API keys, GitHub tokens, and session secrets never appear in plaintext in the DB, logs, LLM context, or child CLI process environments.
4. **Execution security (Fail-Closed Sandbox):** Without available isolation (`bwrap`, `sandbox-exec`, `docker`), CLI agent execution is blocked unless the user has explicitly authorized unisolated mode.
5. **Git integrity:** The system never automatically executes `git reset --hard`, `git push --force`, rollback/deletion of user changes, or switching branches on a dirty working tree.
6. **Memory and history:** `SQLite` is the single source of truth; FTS5 indexes both `memory_entries` and original `messages`; outdated decisions (`superseded`) preserve the `supersedes_id` link and are not presented as current facts; deleted memory is never automatically restored.
7. **Duplicate execution protection:** A worker claims a task from the SQLite queue in an atomic transaction (`UPDATE ... WHERE status = 'queued'`); on startup after a crash, unfinished `running` runs are transitioned to `interrupted` and are not blindly restarted.
8. **Scoped host permissions:** `once`, `task`, `session`, and `always` grants have distinct identity and bounded expiry. Group grants are limited to explicit commands and resource roots with exclusions and a risk ceiling; Go Policy Engine is the sole authority, and task grants are revoked when their task or execution scope ends. An unambiguous request in the attended, authenticated current user turn is one-shot authorization for only its minimum necessary, deterministically validated operation and exact resource scope; scheduled/delegated prompts do not create new authority, and unclear targets or operations outside that scope require clarification/approval. Decision models never create or widen grants.
9. **Dynamic capability routing:** Decision profiles receive only currently available, already-filtered tool summaries. Routing may shortlist candidates but cannot authorize them; for large registries, the primary LLM fallback retains access to the full Tool Registry allowed for the turn.
10. **Conversation file scopes:** Ordinary conversation file operations use typed tools backed by the existing ActionStore and Go Policy Engine. A direct request in an attended, authenticated user turn may authorize only the exact requested filesystem operation and resource; scheduled/delegated prompts cannot mint authority. Go validates the requested scope, protected paths, and filesystem state before a one-shot/task-scoped grant is activated. Complete self-contained temporary-file plans may derive their exact operation set from the current user request. Ambiguous roots, unsupported operation groups, and scope expansion require clarification or explicit review. Decision models are advisory and cannot grant/revoke explicit user authority; deterministic security policy remains fail-closed. `os.Root` and path checks prevent escapes. Completion requires tool evidence and task-scope revocation.
11. **Build identity and diagnostics:** Every project-produced binary reports a fixed application version, source commit, UTC build timestamp, and VCS dirty state consistently in CLI health/doctor output, `/healthz`, startup logs, and the read-only server diagnostic tool. Missing values are reported as `unknown`; commit time is not mislabeled as build time. Host diagnostics return observed values or explicit unavailable states, never infer health from missing metrics, and do not return log contents or secrets.
12. **Native local execution runtime:** `workspace_create`, `file_read`, `file_write`, `code_execute`, and `workspace_list` run locally without extra LLM calls through the existing `tools.Registry`. File access stays confined under opaque `temporary`, `conversation`, and `project` workspaces using `os.Root` and symlink/traversal checks; `code_execute` probes and enforces fail-closed OS/container isolation, scrubbed environments, no network by default, bounded resource/output/workspace limits, and process-tree termination; generated files are registered under `artifacts/<user_id>` and served with `CSP: default-src 'none'` and `nosniff`. Temporary cleanup never removes `project` or active `conversation` workspaces.
13. **Desktop handoff and OS keyring boundaries:** Desktop one-time loopback auth handoff (`/auth/desktop-handoff`) is permitted solely in `--mode desktop` from loopback peers, consumes the single-use `AKES_DESKTOP_HANDOFF_TOKEN` atomically, and redirects to strip secrets from history. Vault master key storage integrates OS Keychain / Secret Service / DPAPI with safe `.akes.master.key` migration and headless recovery fallback without plaintext credential leakage.
14. **Windows isolation strictness:** On Windows, Docker Desktop (`docker`) is the required sandbox backend for `code_execute` and sandboxed agents; `sandbox.required=true` stays enforced and fails closed whenever Docker isolation is unavailable.
15. **Hybrid Mode zero-trust capability bridge:** Client capabilities (`client.fs.*`, `client.cli.exec`) are disabled by default per remote profile. Outbound WebSocket bridges enforce per-user ownership and instant revocation on the server, while the local client independently enforces `os.Root` root confinement, `IsSensitivePath` denial, `InspectExecCommand` checks, and local user Confirmation Gate approval for writes and commands regardless of remote server instructions.
16. **Chat-first workspace areas:** User-named areas are actual directories inside the authenticated user's validated repository root; registered project paths determine group display. A newly created/cloned project is not active until the server confirms ownership/registration and binds it to the conversation. Do not guess roots or move existing project data implicitly.
17. **Visible, isolated automation:** Recurring jobs are first-class user-managed automations, separate from coding-task runs. Scheduled/delegated prompts carry no attended direct-intent authority, cannot mint grants, and remain within server policy, approval, and sandbox constraints. Each run must expose durable status/evidence before UI claims run history.
18. **Scoped data lifecycle and supervised continuation:** Memory/history management is user-scoped, provenance-aware, and distinguishes reversible archive from deletion; bulk clear requires a clearly scoped explicit action. A question/clarification cannot resume execution with expanded authority: any durable task pause/resume state must be server-enforced and retain the original task/spec grant and sandbox checks.
19. **Non-bypass CLI autonomy:** CLI adapters must not enable YOLO/bypass-permissions flags to avoid prompts. Non-interactive operation may rely only on AKES' explicit task/spec approval, isolated worktree, fail-closed sandbox, bounded scope, and separately authorized publication.

## 2. Task State Machine (`tasks.status`)
```
draft -> awaiting_approval -> approved -> queued -> running -> verifying -> completed
                                                     |          |
                                                     v          v
                                                interrupted   failed / blocked
Any active/waiting state -> cancelled (on user request)
blocked / failed / interrupted -> awaiting_approval / draft (after revision)
```
Transitions are validated by the server-side `AllowedTransitions` matrix in `internal/tasks`.

## 3. Verified External Contracts (Pre-Implementation Verification)
- **`modernc.org/sqlite`:** Pure-Go, CGO-free, FTS5 (`unicode61` and `trigram`) support for `linux/amd64`, `linux/arm64`, `darwin/arm64`.
- **NVIDIA API (`https://integrate.api.nvidia.com/v1`):** OpenAI-compatible `/chat/completions`, supports `stream: true`, `tools` / `tool_calls` (on supported models, e.g. `meta/llama-3.3-70b-instruct`), vision `image_url` (on VLM models). Drop-in `/v1/audio/transcriptions` is not supported on the cloud catalog — a separate configurable OpenAI-compatible ASR endpoint is used for ASR.
- **Installed CLI agents (verified via `--help`):**
  - `codex` (0.172.0): `codex exec -C <dir> -s workspace-write --json -o <last_msg_file> [--model <m>] <prompt>`
  - `opencode` (v2.3.0): `opencode run --format json [--model <m>] [--auto] <prompt>` (cwd = workspace)
  - `pi` (0.82.1): `pi -p --mode json --no-session [--model <m>] <prompt>` (cwd = workspace)
  - `omp` (18.8.7): `omp -p --mode json --no-session --cwd <dir> [--model <m>] <prompt>`
  - `agy` (1.5.19): `agy -p --output-format stream-json --mode accept-edits [--model <m>] <prompt>` (cwd = workspace)
  - `generic`: configurable command + arguments template (without shell concatenation).

## 4. Acceptance Invariants
- All 7 stages complete with a green `./scripts/verify-project.sh`.
- Real tests cover: SQLite migrations, concurrent writes, FTS5 RU/EN search, memory deduplication and superseding, memory deletion, context budgeting, tool validation, permission checks, task state machine, duplicate launch protection, crash recovery (`interrupted`), LLM error and rate limit handling, dirty Git repository, worktree isolation, agent output verification, path traversal, command injection, CSRF, auth/rate-limiting, secret redaction in logs, safe file uploads, backup/restore.

## 5. G8 Extension — Specialized Capabilities

Chat model assignment is separated from permissions and specialized slot assignments. The default pipeline is enabled only after explicit consent. Any results from external sources enter as untrusted data, and tool execution requires per-request permission. The results store and network contract are described in [ADR-016](decisions.md#adr-016-independent-capabilities-pipeline-and-verifiable-preset-catalog-g8).

## 6. Build Identity and Server Diagnostics

Build identity is read from Go's embedded VCS metadata and explicit build-time linker values. The UTC build timestamp is distinct from the VCS commit timestamp. The `host.diagnostics` read-only tool collects bounded host, process, AKES user-service, filesystem, memory/load, SQLite, local healthcheck, and recent application error-count evidence; platform-dependent values can be unavailable. Its load average is not CPU utilization; root/data paths can share a filesystem; logs cover 15 minutes and at most 1 MiB; and health plus SQLite checks do not prove all subsystems healthy. Diagnostic answers must preserve these limits, distinguish partial samples from complete ones, and separate observed facts from inference. Log messages, secrets, and unrelated project contents are excluded.
