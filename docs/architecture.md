# Архитектура AKES (v0.1.0)

AKES построен как модульный монолит на Go (`Lightweight Multi-User, Single Binary, Single Database`) по принципам KISS, YAGNI, DRY и строгого разделения исследования и исполнения.

## Карта пакетов (`internal/` и `cmd/`)

- `cmd/akes/main.go` — точка входа CLI (`serve`, `health`, `backup`, `restore`, `doctor`, `set-password`).
- `internal/app/` — композиционный корень (`Application`), связывающий подсистемы и HTTP-маршруты.
- `internal/config/` — загрузка и валидация `akes.yaml` и `AKES_*` env overrides.
- `internal/domain/` — общие доменные перечисления (`AccessLevel`, `TaskStatus`, `MemoryScope`, `MemoryStatus`), correlation IDs.
- `internal/storage/` — единая SQLite БД (`modernc.org/sqlite`, `CGO_ENABLED=0`, WAL, FK, `busy_timeout`), версионируемые миграции (`migrations/001..007`), `VACUUM INTO` и `.tar.gz` бэкапы с crash-safe журналом восстановления, аудит (`audit_events`).
- `internal/users/` — аккаунты пользователей (`admin` / `user`), идемпотентная миграция Single-User -> Multi-User, управление статусом и паролями.
- `internal/providers/` + `internal/usage/` — персональные подключения провайдеров (`cloud_api`, `local`, `subscription`), иерархия `role_profiles`, учёт usage, квот и бюджетов.
- `internal/observability/` — структурированный JSON-логгер на `log/slog` с ротацией файлов и автоматической редакцией секретов.
- `internal/security/` — аутентификация (PBKDF2-SHA256, rate limiter, CSRF), `Redactor`, `SafeJoin`, фильтр чувствительных файлов, детектор и обёртка OS/container sandbox (`bwrap`, `sandbox-exec`, `docker`).
- `internal/llm/` — интерфейс `Provider`, OpenAI-compatible HTTP/SSE адаптер (`NVIDIA NIM` по умолчанию), профили `chat`/`vision`/`memory`.
- `internal/context/` — динамический сборщик контекста с токен-бюджетом и защитным преамбулом от prompt injection.
- `internal/conversation/` — хранение диалогов и сообщений (с FTS5 индексацией), SSE-брокер и Core Agent Loop.
- `internal/tools/` — серверный Tool Registry с валидацией JSON Schema, проверкой прав, таймаутами, обрезкой вывода и аудитом.
- `internal/memory/` — долговременная память на SQLite FTS5 (`unicode61` + `trigram`), дедупликация, замена решений (`supersedes_id`), защита удалённых записей.
- `internal/git/` + `internal/github/` + `internal/projects/` — безопасная работа с Git, GitHub REST API, реестр проектов и read-only инструменты `fs.*`.
- `internal/approvals/` + `internal/tasks/` + `internal/agents/` + `internal/execution/` — конечный автомат задач, `spec_hash`-согласования, атомарная очередь на SQLite, Git worktrees, CLI-адаптеры и проверка diff/scope.
- `internal/attachments/` + `internal/speech/` — безопасные вложения (magic bytes + SHA-256) и OpenAI-compatible ASR провайдер.
- `internal/web/` + `web/` — встроенный (`embed.FS`) HTTP/SSE сервер, локализация RU/EN, адаптивный интерфейс и PWA.

## Разделение исследования и исполнения

1. **Исследование (`READ` / `PREPARE`):** поиск по памяти, синхронизация remote refs с фиксацией commit SHA, чтение/поиск файлов. Исходный код не изменяется.
2. **Исполнение (`EXECUTE`):** доступно только после явного подтверждения человеком задачи с неизменным `spec_hash`, выполняется в отдельном Git worktree и OS/контейнерном sandbox.
3. **Публикация (`PUBLISH`):** коммит, push ветки и создание PR/репозитория требуют отдельного подтверждения пользователя.
