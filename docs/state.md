# Текущее состояние проекта (Session Ledger) — AKES

###### Последнее обновление
Дата: 2026-11-28 (Статус: v0.1.0 — Этапы 1–7 завершены)

**Ключевые результаты последней сессии:**
1. Реализованы все 7 этапов v0.1.0:
   - Stage 1 (Foundation): `config`, `domain`, `storage` (SQLite WAL + FK + FTS5 `unicode61`/`trigram`), `observability`, `security` (PBKDF2, CSRF, rate limiting, redactor, sandbox), `web` auth/shell, CI.
   - Stage 2 (Intelligence): `llm` (OpenAI-compatible / NVIDIA NIM, streaming SSE, retry/429, vision guard), `tools` (schema validation, permission gates, timeouts, truncation, audit), `context` (token budgeting, prompt-injection boundary), `conversation` (Agent Loop, duplicate-tool guard, SSE, message FTS5).
   - Stage 3 (Memory): `memory` (6 scopes, RU/EN FTS5+BM25, canonical dedup, `supersedes_id`, deletion protection).
   - Stage 4 (Projects): `git`, `github`, `projects` (safe sync, SHA pinning, dirty/diverged checks, read-only `fs.*` blocking `.env`/keys).
   - Stage 5 (Execution): `approvals` (`spec_hash`-bound), `tasks` (FSM, atomic claim, crash recovery), `agents` (`codex`, `opencode`, `pi`, `omp`, `agy`, `generic`), `execution` (Git worktrees, fail-closed OS/container sandbox, diff/scope verification, gated publish).
   - Stage 6 (Mobile & Multimodal): `attachments` (magic bytes, SHA-256 dedup, vision parts), `speech` (OpenAI-compatible ASR), `app` composition, full responsive Web UI + PWA.
   - Stage 7 (Hardening & Docs): `README.md`, `CHANGELOG.md`, `SECURITY.md`, `docs/*`, `release.yml`, binary CLI smoke checks, full `./scripts/verify-project.sh`.

**Что сломано / Непроверенные внешние интеграции:**
- Живые запросы к `integrate.api.nvidia.com`, внешнему ASR API и реальный запуск платных LLM-сессий `codex`/`opencode`/`pi`/`omp`/`agy` не выполнялись в автоматическом прогоне, т.к. в окружении отсутствуют `NVIDIA_API_KEY` и `ASR_API_KEY`. Все протоколы проверены через mock HTTP/CLI серверы и `--help` установленных бинарников.
- `govulncheck` не установлен локально в офлайн-окружении; включён в `.github/workflows/ci.yml`.
- На хосте macOS для запуска CLI-агентов обнаружен `sandbox-exec` и `docker`; Linux `bwrap` проверяется в Linux-среде.

**Следующие шаги:**
1. Настроить `NVIDIA_API_KEY`, `GITHUB_TOKEN`, при необходимости `ASR_API_KEY` и выполнить живую проверку на целевом Linux-сервере.
2. Запустить `akes doctor` и `akes serve` с HTTPS reverse proxy (WireGuard).
