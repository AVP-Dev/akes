# LLM Providers, Local Models, Subscriptions & ASR (G7–G8)

## Connection Architecture (`internal/providers/`)

AKES separates:
- **Provider Presets** (`cloud_api`: NVIDIA NIM, OpenAI, Gemini, DeepSeek, Qwen, GLM, Kimi/Moonshot, MiniMax, Custom; `local`: Ollama, LM Studio, llama.cpp, Custom Local).
- **Personal Connections** (`provider_connections`, owned by `user_id`): stores `base_url`, `model_id`, timeouts, local network policy, probed capabilities (`capabilities_json`), and secret reference (`env:<VAR>` or `vault:<cred_id>`).
- **Role Profiles** (`role_profiles`): independent connection and model assignments for `conversation`, `supervisor`, `writer`, `critic`, `memory`, `vision`, `asr`, `text_norm`, and `executor` with `Task -> Conversation -> Project -> User` override hierarchy.
- **Automatic Fallback (`FallbackProvider` & `ResolveRoleFallbacks`):** switches to secondary enabled user connections on transient upstream errors (429, 5xx, timeouts) before stream tokens are emitted, strictly respecting `local_only` and `allow_paid_auto_fallback`.
- **Streaming timeout:** the connection/header timeout does not cap total streamed response duration. SSE reads remain bounded by the idle-stream timeout and the conversation's overall turn deadline.

**Clean Install:** no provider (including NVIDIA NIM) is pre-activated by default, and `NVIDIA_API_KEY` is not required to start. Existing single-user configurations migrate automatically and idempotently to the first admin.

## Local Models & SSRF Policy (`internal/security/ssrf.go`)

- `cloud_api` connections block private/loopback addresses and plain HTTP.
- `local` connections allow private/LAN/WireGuard endpoints within admin-configured `execution.allowed_local_endpoints`, while cloud metadata endpoints (`169.254.169.254`, `169.254.170.2`, `fd00:ec2::254`, `metadata.google.internal`) remain unconditionally blocked.
- Resolved IPs are validated at TCP dial time (DNS rebinding protection), and `Authorization` / `X-API-Key` headers are stripped on cross-origin redirects.

## Subscriptions (`internal/providers/subscriptions.go`)

- Consumer subscriptions (`ChatGPT/Codex`, `Claude Code`) are supported only as **External Writer CLI** via official authentication inside isolated `cli_home/<user_id>` when the official CLI is installed. They are never misrepresented as generic OpenAI-compatible APIs.
- `Google AI Pro`, `Kimi`, and `GLM` web subscriptions are marked as not providing a server API (`api_separate` — separate API key required).

## ASR & Vision (`internal/speech/`, `internal/app/providers_handlers.go`)

- `asr`, `text_norm`, and `vision` profiles are configured independently; disabling one does not affect others.
- When `text_norm` is unavailable, `RawText` is returned (`FormattingFallback=true`).
- Images are never sent to a model with `Capabilities.Vision == unsupported` (`ErrVisionUnsupported`).

## G8 — Capabilities Pipeline

See [Capabilities Pipeline](capabilities-pipeline.md) for NVIDIA Free presets, slot assignments, rate limiting, and local-only mode.
