# AKES — Personal AI Harness

<div align="center">

**Self-hosted, single-binary, single-database Personal AI Harness in Go (`v0.2.2`)**

Long-term memory · Repository exploration · Approval-gated CLI coding agents · Multimodal capabilities pipeline · Mobile-ready PWA

</div>

---

**AKES** is a self-hosted Personal AI Harness built in Go (`CGO_ENABLED=0`) with pure-Go SQLite (`modernc.org/sqlite`). It brings together conversational AI, bilingual long-term memory, SSRF-safe web & host tools, multimodal document/image/video/audio processing, read-only repository exploration, and sandboxed CLI coding-agent execution (`codex`, `claude`, `opencode`, `agy`, `pi`, `omp`) inside isolated Git worktrees.

## Key Capabilities

- **Single Binary & Embedded SQLite:** Pure-Go SQLite with WAL mode, foreign keys, versioned migrations (`migrations/`), and embedded HTML/Go Templates/PWA assets (`embed.FS`). Zero external database or Node.js runtime required.
- **Modern Chat & Agent Loop (`internal/conversation`):**
  - Server-controlled agent loop with dynamic token budgeting (`internal/context`), SSE streaming with event replay (`SubscribeWithReplay`), stream stall watchdog, and instant cancel/abort.
  - Live **Thinking / Reasoning** visualization (`reasoning_content` & `<think>...</think>`), collapsible tool-execution accordions, Markdown tables/code blocks with one-click copy, and message **Edit / Retry / Rollback** + **Markdown/JSON export**.
  - Unified in-composer **Provider + Model** selector synced with Settings, plus per-user tool permission toggles (**Web** / **Host**).
- **Multimodal & Capabilities Pipeline (`internal/capabilities`, `internal/attachments`, `internal/speech`):**
  - Drag & drop and clipboard paste uploads with magic-byte checks, SHA-256 deduplication, an inline **Image Lightbox & Annotation Editor** (pen, rectangle, arrow, colors), and multimodal Vision routing.
  - Local-first PDF/document/video frame extraction, dedicated Vision/Parse/ASR/Translation adapters, per-user capability presets (including NVIDIA Free), and a shared `providerhttp` rate-limit & concurrency queue.
- **Bilingual Long-Term Memory (`internal/memory`):** SQLite FTS5 (`unicode61` + `trigram`) + BM25 search across long-term memory (`user`, `project`, `decision`, `episodic`, `idea`, `experience`) and original conversation history, with deduplication and superseding (`supersedes_id`).
- **Web, Host & Safe Git/GitHub Tools (`internal/webtools`, `internal/hosttools`, `internal/projects`):**
  - `web.fetch`, `web.search`, and `web.sitemap` over SSRF-hardened `NewSafeHTTPClient`.
  - `host.info` and `host.browse` strictly scoped to `allowed_project_roots` (hiding `.ssh`, `.env`, keys).
  - Read-only `fs.*`, `git.*`, and `github.*` tools with commit SHA pinning, dirty-tree protection, and `.env`/key blocking.
- **Approval-Gated Task Execution (`internal/tasks`, `internal/approvals`, `internal/execution`, `internal/agents`):**
  - Finite-state-machine tasks with server-enforced approvals (`spec_hash`), persistent atomic SQLite queue, isolated Git worktrees, fail-closed OS/container sandboxing (`bwrap`, `sandbox-exec`, `docker`), and independent diff/scope verification.

## Architecture

```text
Web / Mobile PWA (HTML + Go Templates + Minimal JS)
        │
    HTTP / SSE (PBKDF2 Auth + CSRF + Rate Limiting)
        │
    AKES Core (Modular Monolith)
        ├── Agent Loop, Context Budgeting & Tool Registry
        ├── Capabilities Pipeline & Provider Rate-Limit Queue
        ├── Memory Manager (SQLite FTS5 unicode61 + trigram)
        ├── Project Manager + Git CLI + GitHub REST API
        ├── Task Manager, Approvals & Sandboxed Worktree Runner
        ├── Web Tools (fetch/search/sitemap) & Host Tools (info/browse)
        ├── Attachment / Media Extractor & ASR Provider
        └── Secret Redactor & Audit Journal
        │
        ├── SQLite (WAL, FK, FTS5) + Local File Storage
        └── OpenAI-compatible LLMs (Cloud & Local) / ASR / CLI Agents
```

## Requirements

- Go `1.26+` (to build from source; runtime requires no external DB or Node.js)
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

On first start without users, AKES writes a single-use cryptographic bootstrap token (`0600`, 30m TTL) to `./data/.akes.bootstrap.token`. Open `http://127.0.0.1:8080/setup`, enter the bootstrap token, create the first `admin` account, and complete the **Setup Wizard** (`/onboarding`) — or skip AI setup and configure providers later in **Settings**.

## Multi-User, Roles & Account Isolation

- **RBAC (`admin` / `user`):** Projects, repositories (`repositories/<user_id>`), conversations, memory + FTS5, tasks, approvals, attachments, provider connections, role profiles, usage events, budgets, and isolated CLI `HOME` (`cli_home/<user_id>`) are strictly isolated per `user_id`.
- **Admin Controls (`/admin`):** Create users with temporary passwords (`must_change_password = 1`), block/unblock accounts, revoke sessions, and set per-user `max_concurrent_tasks` and storage quotas (`max_storage_bytes`).
- **Password Recovery:**
  ```bash
  ./akes set-password --config akes.yaml --user <username>
  ```
  Updates the PBKDF2-SHA256 hash in SQLite and revokes all active sessions and running SSE/LLM streams.

## Configuration & Personal Providers

See [configs/akes.example.yaml](configs/akes.example.yaml). Clean installs start with no active provider; each user configures personal connections in `/settings` or `/onboarding`:

- **Cloud APIs:** OpenAI, Anthropic, Gemini, OpenRouter, NVIDIA NIM, Kimi/Moonshot, GLM/Zhipu, DeepSeek, or custom OpenAI-compatible endpoints. API keys are encrypted in SQLite with AES-256-GCM bound to `user_id:cred_id` using `.akes.master.key` (`0600`).
- **Local Models (Ollama, vLLM, LM Studio, llama.cpp):** Supported over LAN or WireGuard (`auth_mode: none` or key), governed by `execution.allowed_local_endpoints`.
- **Host Project Roots:** Configure `execution.allowed_project_roots` (in `akes.yaml` or Settings) to allow browsing and registering existing host folders (e.g. `~/Work`) via `host.browse` and `project.register`.
- **Budgets & Quotas:** SQLite-persisted atomic budget reservations (`budget_reservations`) enforce user-level and connection-level `MaxRequests`, `MaxTokens`, `MaxCostUSD`, and `BlockUnknownCost`.

## Connecting CLI Agents & GitHub

- **CLI Agents (Isolated Per-User HOME):**
  ```bash
  ./akes cli-login --config akes.yaml --user <username> <codex|claude|opencode|agy|pi|omp>
  ```
  Credentials are stored under `data/cli_home/<user_id>` with isolated `HOME` and `XDG_*` variables; host `$HOME` credentials are never inherited. Use `agent.status` in chat to inspect availability, auth state, and non-secret config.
- **GitHub:** Set `GITHUB_TOKEN` (fine-grained PAT). Creating repos/PRs and pushing branches require explicit `PUBLISH` approval.

## Private Access (WireGuard + Reverse Proxy)

Bind `server.listen_addr` to `127.0.0.1:8080` or your WireGuard interface IP, place Caddy/Nginx with HTTPS in front (required for mobile browser microphone/clipboard/PWA APIs), and set `server.trust_proxy: true`.

## Backup & Restore (Host-Owner Only)

```bash
# Consistent online SQLite snapshot or full bundle (excludes .akes.master.key and cli_home by default)
./akes backup --config akes.yaml ./data/backups/manual.db

# Restore verified snapshot/bundle (refuses if server is running)
./akes restore --config akes.yaml ./data/backups/manual.db
```

## Security Model

- Access tiers: `READ`, `PREPARE`, `EXECUTE`, `PUBLISH`, `DESTRUCTIVE`. LLM tool calls cannot bypass server approval checks.
- Outbound HTTP clients (`webtools`, LLM, ASR, GitHub) use `security.NewSafeHTTPClient` (connect-time DNS rebinding protection, private/loopback blocking unless explicitly allowlisted, cloud metadata blocking, cross-origin credential stripping).
- CLI execution is **blocked by default** if no OS/container sandbox (`bwrap`, `sandbox-exec`, `docker`) is available.

## Documentation

Detailed documentation (RU) under `docs/`: [architecture.md](docs/architecture.md), [memory.md](docs/memory.md), [security.md](docs/security.md), [providers.md](docs/providers.md), [agents.md](docs/agents.md), [capabilities-pipeline.md](docs/capabilities-pipeline.md), [deployment.md](docs/deployment.md), [development.md](docs/development.md).

---

<div align="center">
<sub>AVPdev · Software Development &amp; Automation · <a href="https://avpdev.com/">avpdev.com</a></sub>
</div>
