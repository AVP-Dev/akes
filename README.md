<div align="center">

# AKES — Personal AI Harness

**Self-hosted, single-binary, single-database Personal AI Harness in Go (`v0.5.10`)**

Long-term memory · Procedural skills · MCP (`HTTP` & `stdio`) · Mid-turn steering · Local Execution Runtime · Sandboxed CLI agents · Mobile PWA

</div>

---

**AKES** is a self-hosted Personal AI Harness built in Go (`CGO_ENABLED=0`) with embedded pure-Go SQLite (`modernc.org/sqlite`, WAL + FTS5) and embedded HTML/Go templates + PWA assets (`embed.FS`). It combines conversational AI, cross-device live sync, native sandboxed local code execution (Python 3, Go, Bash), bilingual long-term memory, SSRF-safe web & host diagnostics, MCP tool integrations (including headless Playwright via `stdio`), multimodal media/document processing, read-only repository exploration, and sandboxed CLI coding-agent execution (`codex`, `claude`, `opencode`, `agy`, `pi`, `omp`) inside isolated Git worktrees.

## Key Capabilities

- **Single Binary & Automatic Migrations:** Pure-Go SQLite with WAL mode, foreign keys, and embedded versioned migrations (`migrations/001..024`). Zero external database required at runtime.
- **Native Sandboxed Execution Runtime (`internal/execruntime`):** Local Python 3, Go, and Bash execution inside isolated `temporary`, `conversation`, and `project` workspaces (`workspace_create`, `file_read`, `file_write`, `code_execute`, `workspace_list`) with fail-closed OS/container sandboxing (`bwrap` explicit allowlists, macOS Seatbelt `(deny default)`, or `docker`), Linux cgroups / host RSS & process watchdogs, and downloadable chat artifacts (`/artifacts/{id}`). See [docs/execution-runtime.md](docs/execution-runtime.md).
- **Agent Loop, Steering & Cross-Device Live Sync (`internal/conversation`):**
  - Server-controlled loop with dynamic token budgeting (`internal/context`), SSE streaming with replay, stall watchdog, and **mid-turn steering** (`/api/conversations/{id}/steer`).
  - Seamless DOM updates (edit, retry, delete, rename without page reloads), collapsed-by-default thinking & agent step accordions, persisted response duration (`duration_ms`), Markdown/JSON export, and **`/api/sync`** for real-time multi-device/tab sync.
- **Bilingual Memory & Procedural Skills (`internal/memory`, `internal/skills`):**
  - SQLite FTS5 (`unicode61` + `trigram`) + BM25 search across long-term memory and conversation history (`conversation.search`).
  - Always-in-context **Core Memory Blocks** (`memory.block_set`), candidate consolidation (`memory.consolidate`), and versioned user-isolated procedural skills (`skill.*`).
- **MCP (`HTTP` & `stdio`), Web, Host & Telegram (`internal/mcp`, `internal/webtools`, `internal/hosttools`, `internal/gateway`):**
  - Pure-Go JSON-RPC 2.0 MCP client supporting both SSRF-safe HTTP and local `stdio` servers (e.g., `@playwright/mcp`), with `AccessExecute` default for non-allowlisted tools.
  - `web.fetch`, `web.fetch_many`, `web.search`, `web.sitemap` over `NewSafeHTTPClient`.
  - Read-only host diagnostics (`host.info`, `host.browse`, `terminal_exec` for `df`, `ls`, `find`, `du`, etc.) and approval-gated `terminal_request`.
  - Fail-closed Telegram Bot API gateway (`AllowedChatUsers`) with `/approve` / `/reject` and inline callback support, plus SQLite-backed recurring `scheduler`.
- **Multimodal & Capabilities Pipeline (`internal/capabilities`, `internal/attachments`, `internal/speech`):**
  - Drag & drop / clipboard uploads with magic-byte checks, SHA-256 deduplication, inline image annotation editor, local-first PDF/video frame extraction, and OpenAI-compatible ASR.
- **Providers, Models & Personal Rules (`internal/providers`, `internal/context`):** Named custom OpenAI-compatible connections (plus presets for OpenRouter, TokenRouter, NVIDIA, OpenAI, Gemini, DeepSeek, Ollama, etc.), persistent `/models` catalog caching in SQLite (`Free`/`Paid` pricing & context metadata, 6h background refresh), opt-in per-user rules profile (`AGENTS.md` / working style), modular turn system prompt, and system-prompt confidentiality guard.
- **Decision Service & Model Routing (`internal/decision`, `internal/modelmanager`):** Provider-aware decision profiles, optional local decision models and Cloudflare Workers AI, RU/EN tool intent routing, collapsible single-row live status pill, and visible diagnostics. Decisions remain advisory; permissions and execution outcomes are enforced by Go.
- **Approval-Gated Task Execution (`internal/tasks`, `internal/approvals`, `internal/execution`, `internal/agents`):**
  - Finite-state-machine tasks with server-enforced approvals (`spec_hash`), persistent SQLite queue, isolated Git worktrees, fail-closed OS/container sandboxing (`bwrap`, `sandbox-exec`, `docker`), and independent verification.

## Architecture

```text
Web / Mobile PWA (HTML + Go Templates + Minimal JS + Network-First SW)
        │
    HTTP / SSE (/api/sync, /stream, /steer)
        │
    AKES Core (Modular Monolith)
        ├── Agent Loop, Context Budgeting & Tool Registry
        ├── Capabilities Pipeline & Provider Rate-Limit Queue
        ├── Memory (FTS5 + Core Blocks) & Versioned Skills
        ├── MCP Client (HTTP & stdio) + Web/Host/Terminal Tools
        ├── Project Manager + Git CLI + GitHub REST API
        ├── Execution Runtime (Workspaces, SandboxRunner & Artifacts)
        ├── Task Manager, Approvals & Sandboxed Worktree Runner
        ├── Scheduler + Fail-Closed Telegram Gateway
        └── Secret Redactor & Audit Journal
        │
        ├── SQLite (WAL, FK, FTS5) + Local File Storage
        └── OpenAI-compatible LLMs / ASR / MCP Servers / CLI Agents
```

## Requirements

- Go `1.26+` (to build from source)
- `git` CLI on host
- For sandboxed CLI agent & local code execution: `bwrap` (Linux Bubblewrap), `sandbox-exec` (macOS), or `docker`, plus `python3`, `go`, and `bash` for the Execution Runtime
- Optional: Node.js (`npx`) for `stdio` MCP servers like `@playwright/mcp`

## Quick Start

### Homebrew (macOS / Linux)

```bash
brew install AVP-Dev/apps/akes
# Upgrade later:
brew upgrade akes
```

### Build from Source

```bash
CGO_ENABLED=0 go build -o akes ./cmd/akes
cp configs/akes.example.yaml akes.yaml
chmod 600 akes.yaml

./akes doctor --config akes.yaml
./akes serve --config akes.yaml
```

On first start without users, AKES writes a single-use bootstrap token (`0600`, 30m TTL) to `./data/.akes.bootstrap.token`. Open `http://127.0.0.1:8080/setup` to create the `admin` account and run the Setup Wizard.

## Multi-User & Security Model

- **Strict per-user isolation (`admin` / `user`):** Projects, repositories (`repositories/<user_id>`), conversations, memory + FTS5, tasks, approvals, attachments, AES-256-GCM encrypted provider keys, budgets, and isolated CLI `HOME` (`cli_home/<user_id>`) are scoped by `user_id`.
- **Access tiers:** `READ`, `PREPARE`, `EXECUTE`, `PUBLISH`, `DESTRUCTIVE`. LLM tool calls never bypass server approval gates.
- **Sandbox fail-closed:** CLI agent execution is blocked by default if no OS/container sandbox is available.

## CLI Agents, Backup & Recovery

```bash
# Authenticate an isolated per-user CLI agent
./akes cli-login --config akes.yaml --user <username> <codex|claude|opencode|agy|pi|omp>

# Reset user password and revoke all active sessions/streams
./akes set-password --config akes.yaml --user <username>

# Online SQLite backup & offline restore
./akes backup --config akes.yaml ./data/backups/manual.db
./akes restore --config akes.yaml ./data/backups/manual.db
```

## Documentation

Technical documentation under `docs/`: [architecture.md](docs/architecture.md), [execution-runtime.md](docs/execution-runtime.md), [memory.md](docs/memory.md), [security.md](docs/security.md), [providers.md](docs/providers.md), [agents.md](docs/agents.md), [capabilities-pipeline.md](docs/capabilities-pipeline.md), [deployment.md](docs/deployment.md), [development.md](docs/development.md), [state.md](docs/state.md).

---

<div align="center">
<sub>AVPdev · Software Development &amp; Automation · <a href="https://avpdev.com/">avpdev.com</a></sub>
</div>
