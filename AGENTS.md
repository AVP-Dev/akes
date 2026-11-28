# AKES — Personal AI Harness

Self-hosted single-user, single-binary, single-database Personal AI Harness (v0.1.0) with long-term memory, repository exploration, task orchestration, and sandboxed CLI agent execution.

Этот файл содержит рабочие соглашения проекта согласно Agent Starter Kit ([протокол онбординга](docs/onboarding-protocol.md)).

## Контекст проекта

- **Стек и версии:** Go 1.26+, pure-Go SQLite (`modernc.org/sqlite`, `CGO_ENABLED=0`, WAL + FTS5), HTML + Go `html/template` + HTMX 2.0 + minimal JS (embedded via `embed.FS`), YAML (`gopkg.in/yaml.v3`), OpenAI-compatible HTTP LLM/ASR clients, Git CLI + GitHub REST API, isolated CLI agent subprocesses + Git worktrees.
- **Структура и владельцы модулей:**
  - `cmd/akes/` — CLI entrypoint (`serve`, `health`, `backup`, `restore`, `doctor`).
  - `internal/config/` — YAML config loading, env overrides, validation, startup checks.
  - `internal/domain/` — shared domain types, enums, state transitions, correlation IDs.
  - `internal/storage/` — SQLite connection pool (WAL, FK, busy_timeout), versioned migrations (`migrations/`), backup/restore, audit journal.
  - `internal/security/` — single-user auth (PBKDF2/scrypt/HMAC sessions, CSRF, login rate limiting), secret redaction, path traversal guards, OS/container sandbox detection & enforcement.
  - `internal/llm/` — LLM provider interface, OpenAI-compatible adapter (streaming, tool calling, vision, rate-limit/retry, NVIDIA API defaults).
  - `internal/context/` — dynamic context builder with token budgeting and message summarization.
  - `internal/memory/` — long-term memory store, SQLite FTS5 + BM25 + bilingual (RU/EN) search, deduplication, superseding, candidate proposal.
  - `internal/projects/` + `internal/git/` + `internal/github/` — project registry, safe Git sync (commit SHA pinning, dirty-tree protection), GitHub REST API client, read-only repo exploration.
  - `internal/tools/` — structured Tool Registry with schema validation, permission gates, timeouts, output truncation, audit logging.
  - `internal/tasks/` + `internal/approvals/` + `internal/execution/` + `internal/agents/` — task state machine, explicit approval binding, persistent SQLite queue + worker pool, Git worktrees, CLI agent adapters (`codex`, `opencode`, `pi`, `omp`, `agy`, `generic`), output verification.
  - `internal/attachments/` + `internal/speech/` — safe file/image uploads (magic-byte sniffing, SHA-256 deduplication) and ASR provider (`OpenAI-compatible /audio/transcriptions`).
  - `internal/conversation/` + `internal/web/` — conversations, agent loop, HTTP/SSE server, i18n (RU/EN), embedded templates/PWA static assets.
- **Команды разработки и проверки:**
  - `./scripts/verify-project.sh` — полный Acceptance Gate (`gofmt` check, `go vet`, `go test`, `go test -race`, `security-scan.sh`, `build linux/amd64`, `build linux/arm64`).
  - `go test ./...` — unit and integration tests (uses mock LLM and mock CLI executor; no paid APIs required).
- **Стадия эксплуатации и триггеры пересмотра:** `Prototype / MVP -> Production-ready single-user self-hosted binary (v0.1.0)`. Безопасность, транзакционная целостность SQLite, защита от prompt injection, изоляция CLI-исполнителей и контроль секретов действуют по Production-требованиям с первого дня. Триггеры пересмотра: добавление remote executors, смена схемы БД, добавление новых внешних провайдеров.

## Обязательные границы

| Зона | Полномочия |
|---|---|
| Zone 1 | Агент реализует обратимые изменения внутри принятого контракта и проверяет их тестами. |
| Zone 2 | Изменения схемы БД, API-контрактов, модели разрешений, sandbox-политики и состояния задач согласуются с DESIGN-манифестом и фиксируются в ADR. |
| Zone 3 | Необратимые внешние действия (push в удалённый GitHub-репозиторий, создание PR/репозиториев, merge, deployment, удаление данных, запуск неизолированных агентов) выполняются только с явного разрешения пользователя. |

- Никогда не изменять исходный код целевых проектов без явного разрешения пользователя (`approvals`).
- LLM не является источником истины для разрешений, переходов состояний или результатов исполнения — всё проверяется серверным кодом.
- Секреты (API-ключи, GitHub токены, session secrets) не хранятся в исходном коде, не сохраняются открытым текстом в SQLite и не попадают в логи, UI или LLM-контекст.
- Если надёжная OS/контейнерная изоляция недоступна, запуск CLI-агентов блокируется по умолчанию; неизолированный режим возможен только при явном разрешении пользователя.
- Форматирование проверяется без автоматической перезаписи в CI (`gofmt -l`).

## Проверка результата

1. Каждый этап разработки завершается тестами (positive, negative, security, regression), `go vet`, `gofmt -l`, `./scripts/security-scan.sh` и обновлением `docs/state.md`.
2. Используйте `./scripts/verify-project.sh` как единый Acceptance Gate перед коммитами и релизом.
3. Подробная политика проверок: [docs/verification.md](docs/verification.md), архитектура: [docs/architecture.md](docs/architecture.md), решения: [docs/decisions.md](docs/decisions.md), дизайн-манифест: [docs/design-akes-v0.1.0.md](docs/design-akes-v0.1.0.md).
