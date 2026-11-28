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

# Copy example config and customize
cp configs/akes.example.yaml akes.yaml
chmod 600 akes.yaml

# Set admin password via interactive TTY prompt (no echo) or stdin (never pass password in argv)
./akes set-password --config akes.yaml

# Export provider keys (example for NVIDIA NIM & GitHub)
export NVIDIA_API_KEY="nvapi-..."
export GITHUB_TOKEN="ghp_..."

# Run diagnostics and start server (listens on 127.0.0.1:8080 by default)
./akes doctor --config akes.yaml
./akes serve --config akes.yaml
```

Open `http://127.0.0.1:8080` in your browser.

## Configuration

See [configs/akes.example.yaml](configs/akes.example.yaml). Key sections:

- `server`: `listen_addr` (`127.0.0.1:8080`), `trust_proxy`, `cookie_secure`, `session_ttl_hours`
- `auth`: `username`, `password_hash`, `max_login_attempts`, `lockout_seconds`
- `storage`: `data_dir` (`./data` holding `akes.db`, `attachments/`, `repositories/`, `workspaces/`, `artifacts/`, `logs/`, `backups/`), size limits
- `llm`: `chat` (defaults to NVIDIA NIM `https://integrate.api.nvidia.com/v1` and `meta/llama-3.3-70b-instruct`), optional `vision`, optional `memory`, `allow_paid_auto_fallback: false`
- `asr`: `enabled`, `base_url`, `api_key_env`, `model_id` (OpenAI-compatible `/audio/transcriptions`)
- `github`: `api_base_url`, `token_env`, `default_visibility`
- `execution`: `max_concurrent_tasks` (default `1`), `sandbox_mode` (`auto`), `allow_unisolated` (`false`)
- `ui`: `default_language` (`ru` / `en`), `default_theme` (`dark` / `light`)

## Connecting NVIDIA API, GitHub, and CLI Agents

- **NVIDIA API:** Generate an API key at NVIDIA Build (`nvapi-...`), set `NVIDIA_API_KEY`, and select a model supporting tool calling (and optionally a `vision` profile for images). Note: NVIDIA's hosted catalog uses OpenAI Chat Completions (`/v1/chat/completions`), while voice ASR uses a separate OpenAI-compatible `/v1/audio/transcriptions` endpoint.
- **GitHub:** Set `GITHUB_TOKEN` (fine-grained PAT with `repo` scope as needed). Use `Projects -> GitHub Repository` or chat tools to inspect/clone repos. Creating repos/PRs and pushing branches require explicit `PUBLISH` approval.
- **CLI Agents:** Install any supported CLI (`codex`, `opencode`, `pi`, `omp`, `agy`) or configure custom `execution.generic_agents` entries in `akes.yaml`, then verify on the `Agents` page.

## Private Access (WireGuard + Reverse Proxy)

Bind `server.listen_addr` to `127.0.0.1:8080` or your WireGuard interface IP, place Caddy/Nginx with HTTPS in front (required for mobile browser microphone/PWA APIs), set `server.trust_proxy: true`, and keep AKES single-user authentication enabled.

## Backup & Restore

```bash
# Consistent online SQLite snapshot (VACUUM INTO; verifies integrity, refuses overwrite without --force)
./akes backup --config akes.yaml ./data/backups/manual.db

# Note: Back up ./data/attachments, ./data/repositories, ./akes.yaml, and secret env vars separately.

# Restore verified snapshot (refuses if server is running via akes.lock)
./akes restore --config akes.yaml ./data/backups/manual.db
```

## Security Model & Limitations

- Access tiers: `READ`, `PREPARE`, `EXECUTE`, `PUBLISH`, `DESTRUCTIVE`. LLM tool calls cannot bypass server approval checks.
- Untrusted inputs (repos, tool outputs, images, agent logs) are fenced in system instructions and never treated as approvals.
- CLI execution is **blocked by default** if no OS/container sandbox (`bwrap`, `sandbox-exec`, `docker`) is available.
- **Known v0.1.0 limitations:** Single-user only; local CLI executors only (no remote SSH/cluster scheduling); no vector embeddings (FTS5 BM25 only); offline PWA caches static shell only; live external NVIDIA/ASR API tests require user-supplied credentials.

## Usage Examples

1. **Investigate a bug:** Select a registered project in Chat and ask: `"Inspect auth middleware and find why sessions expire early."` AKES pins the commit SHA, reads files read-only, and cites exact file paths and line numbers without altering source code.
2. **Approve & execute fix:** Create/submit the task draft in `Tasks`, click **Approve & Run**, and inspect the isolated worktree diff and log upon completion. Separately confirm **Commit & Push** if ready to publish.
3. **Resume prior context:** Ask `"What did we decide earlier about the database?"` AKES searches FTS5 memory and original conversation history to restore decisions and open questions.

See Russian documentation under `docs/`: [architecture.md](docs/architecture.md), [memory.md](docs/memory.md), [security.md](docs/security.md), [providers.md](docs/providers.md), [agents.md](docs/agents.md), [deployment.md](docs/deployment.md), [development.md](docs/development.md).
