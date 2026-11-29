# AKES — Personal AI Harness (v0.1.0)

**AKES** is a self-hosted, single-user, single-binary, single-database Personal AI Harness written in Go. It combines long-term memory, read-only repository exploration, GitHub & local Git integration, structured task planning with server-enforced approvals, and sandboxed CLI coding-agent execution inside isolated Git worktrees.

## Key Capabilities

- **Single Binary & Single SQLite Database:** Pure-Go SQLite (`modernc.org/sqlite`, `CGO_ENABLED=0`) with WAL mode, foreign keys, versioned migrations, and embedded HTML/Go Templates/HTMX/PWA assets (`embed.FS`).
- **Core Agent Loop (`internal/conversation`):** Server-controlled loop with dynamic context budgeting (`internal/context`), SSE streaming, stop/cancel support, bounded iterations, tool argument schema validation, and duplicate-tool-call loop protection.
- **Bilingual Long-Term Memory (`internal/memory`):** SQLite FTS5 (`unicode61` + `trigram`) + BM25 search across both long-term memory (`user`, `project`, `decision`, `episodic`, `idea`, `experience`) and original conversation history (`messages`). Supports deduplication, superseding outdated decisions (`supersedes_id`), and protection against resurrecting user-deleted records.
- **Safe Git & GitHub Integration (`internal/git`, `internal/github`, `internal/projects`):** Fetches remote refs, detects dirty/diverged/conflicted working trees without destructive resets, pins `HEAD` commit SHA before exploration, and enforces read-only `fs.*` access blocking `.env` and key files.
- **Approval-Gated Task Execution (`internal/tasks`, `internal/approvals`, `internal/execution`, `internal/agents`):** Finite-state-machine tasks, approvals bound to `spec_hash`, persistent atomic SQLite queue, isolated Git worktrees, fail-closed OS/container sandboxing (`bwrap`, `sandbox-exec`, `docker`), adapters for `codex`, `opencode`, `pi`, `omp`, `agy`, and `generic` CLIs, plus independent diff and scope verification.
- **Mobile PWA & Multimodal (`internal/attachments`, `internal/speech`, `web/`):** Responsive light/dark UI (RU/EN), PWA manifest & static-only service worker, image/file uploads with magic-byte checks and SHA-256 deduplication, vision model routing, and external OpenAI-compatible ASR voice input.

## Architecture

```text
Web / Mobile PWA (HTML + Go Templates + HTMX + minimal JS)
        │
    HTTP / SSE (Auth + PBKDF2 + CSRF + Rate Limiting)
        │
    AKES Core (Modular Monolith)
        ├── Agent Loop & Conversation Manager
        ├── Context Manager & Tool Registry
        ├── Memory Manager (SQLite FTS5 unicode61 + trigram)
        ├── Project Manager + Git CLI + GitHub REST API
        ├── Task Manager + Approval Manager + Persistent Queue
        ├── Execution Manager (Git worktrees + OS/Container Sandbox)
        ├── Attachment Manager + ASR Provider
        └── Structured Logger (Secret Redaction) & Audit Journal
        │
        ├── SQLite (WAL, FK, FTS5) + Local File Storage
        └── OpenAI-compatible LLM (NVIDIA NIM) / ASR / CLI Agents
```

## Requirements

- Go `1.26+` (for building from source; runtime needs zero external DB or Node.js)
- `git` CLI installed on host
- For sandboxed CLI agent execution: `bwrap` (Linux Bubblewrap), `sandbox-exec` (macOS), or `docker`

## Quick Start

```bash
# Build binary
CGO_ENABLED=0 go build -o akes ./cmd/akes

# Copy example config and customize (no AI provider is required to start)
cp configs/akes.example.yaml akes.yaml
chmod 600 akes.yaml

# Run diagnostics and start server (listens on 127.0.0.1:8080 by default)
./akes doctor --config akes.yaml
./akes serve --config akes.yaml
```

On first start without users, AKES writes a single-use cryptographic bootstrap token (`0600`, 30m TTL) to `./data/.akes.bootstrap.token`. Open `http://127.0.0.1:8080/setup`, enter the bootstrap token, create the first `admin` account (min 15-char password), and complete the multi-step **Setup Wizard** (`/onboarding`) — or skip AI setup and configure providers later.

## Multi-User, Roles & Account Management

- **Lightweight Multi-User & RBAC:** Supports `admin` and `user` roles. All projects, repositories (`repositories/<user_id>`), conversations, memory + FTS5, tasks, approvals, attachments, provider connections, role profiles, usage events, budgets, and CLI HOME (`cli_home/<user_id>`) are strictly isolated per `user_id`. Admin cannot view other users' private data or credentials.
- **Creating Users:** Admins create users in `/admin` with a temporary password (`must_change_password = 1`) and can block accounts, revoke sessions, or set per-user `max_concurrent_tasks` and attachment storage quotas (`max_storage_bytes`).
- **Password Recovery (`set-password --user`):**
  ```bash
  ./akes set-password --config akes.yaml --user <username>
  ```
  Updates the PBKDF2-SHA256 hash in SQLite and revokes all active sessions (including running SSE/LLM streams via `auth_version` check).

## Configuration & Personal Providers

See [configs/akes.example.yaml](configs/akes.example.yaml). Clean installs start with **no active LLM/NVIDIA/ASR provider**; each user configures personal connections in `/settings` or `/onboarding`:

- **Cloud APIs:** OpenAI, Anthropic, Gemini, OpenRouter, NVIDIA NIM, Kimi/Moonshot, GLM/Zhipu, DeepSeek, or custom OpenAI-compatible endpoints. API keys are encrypted in SQLite with AES-256-GCM bound to `user_id:cred_id` using `.akes.master.key` (`0600`, stored separately from backups).
- **Local Models (Ollama, vLLM, LM Studio, llama.cpp):** Supported over LAN or WireGuard with or without an API key (`auth_mode: none`), governed by the admin's `execution.allowed_local_endpoints` allowlist (enforced at connection creation, editing, connect time, and redirects).
- **Role Profiles:** Independent per-user assignment (with `Task → Conversation → Project → User` hierarchy and `conversation` inheritance) for `conversation`, `supervisor`, `writer`, `critic`, `memory`, `vision`, `asr`, and `text_norm`, plus independent executor selection (`auto`, `native`, or CLI agents).
- **Usage, Budgets & Quotas:** SQLite-persisted atomic budget reservations (`budget_reservations`) jointly enforce both user-level and connection-level `MaxRequests`, `MaxTokens`, `MaxCostUSD`, and `BlockUnknownCost`. External CLI runs are recorded with `cost_status = "unknown"`. Provider quotas display `unsupported` / `locally_observed` when no official quota API is available.

## Connecting CLI Agents & GitHub

- **CLI Agents (Isolated Per-User HOME):** Authenticate per user via:
  ```bash
  ./akes cli-login --config akes.yaml --user <username> <codex|claude|opencode|agy|pi|omp>
  ```
  Credentials are stored strictly under `data/cli_home/<user_id>` with isolated `HOME` and `XDG_*` variables; host `$HOME` credentials are never inherited, and each sandboxed executor only sees its own adapter subpaths.
- **GitHub:** Set `GITHUB_TOKEN` (fine-grained PAT with `repo` scope as needed). Creating repos/PRs and pushing branches require explicit `PUBLISH` approval.

## Private Access (WireGuard + Reverse Proxy)

Bind `server.listen_addr` to `127.0.0.1:8080` or your WireGuard interface IP, place Caddy/Nginx with HTTPS in front (required for mobile browser microphone/PWA APIs), and set `server.trust_proxy: true`.

## Backup & Restore (Host-Owner Only)

Full system backup and restore are host-owner CLI operations (intentionally disabled in the web UI):

```bash
# Consistent online SQLite snapshot or full bundle (excludes .akes.master.key and cli_home by default)
./akes backup --config akes.yaml ./data/backups/manual.db

# Restore verified snapshot/bundle (crash-safe journal recovery; refuses if server is running)
./akes restore --config akes.yaml ./data/backups/manual.db
```

**Restoring without `.akes.master.key`:** Connection metadata is preserved, while encrypted API credentials cannot be decrypted and connections enter `auth_required` until re-authorized by their owners.

## Security Model & Known Limitations

- Access tiers: `READ`, `PREPARE`, `EXECUTE`, `PUBLISH`, `DESTRUCTIVE`. LLM tool calls cannot bypass server approval checks.
- Untrusted inputs (repos, tool outputs, images, agent logs) are fenced in system instructions and never treated as approvals.
- Outbound LLM/ASR/GitHub HTTP clients use `security.NewSafeHTTPClient` (connect-time DNS rebinding protection, cloud metadata blocking, cross-origin credential stripping).
- CLI execution is **blocked by default** if no OS/container sandbox (`bwrap`, `sandbox-exec`, `docker`) is available.
- **Known v0.1.0 limitations & `DEF-011`:** Local CLI executors only (no remote SSH/cluster scheduling); no vector embeddings (FTS5 BM25 only); offline PWA caches static shell only; live platform/external checks (`linux/amd64` & `linux/arm64` runtime, `bwrap`, `docker`, cloud/local LLMs, real CLI subscriptions, live ASR/Vision, GitHub API, mobile HTTPS) remain tracked under `DEF-011`.

## Usage Examples

1. **Investigate a bug:** Select a registered project in Chat and ask: `"Inspect auth middleware and find why sessions expire early."` AKES pins the commit SHA, reads files read-only, and cites exact file paths and line numbers without altering source code.
2. **Approve & execute fix:** Create/submit the task draft in `Tasks`, click **Approve & Run**, and inspect the isolated worktree diff and log upon completion. Separately confirm **Commit & Push** if ready to publish.
3. **Resume prior context:** Ask `"What did we decide earlier about the database?"` AKES searches FTS5 memory and original conversation history to restore decisions and open questions.

See Russian documentation under `docs/`: [architecture.md](docs/architecture.md), [memory.md](docs/memory.md), [security.md](docs/security.md), [providers.md](docs/providers.md), [agents.md](docs/agents.md), [deployment.md](docs/deployment.md), [development.md](docs/development.md).
