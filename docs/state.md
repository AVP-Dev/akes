# Текущее состояние проекта (Session Ledger) — AKES

###### Последнее обновление
Дата: 2026-11-29 (Статус: завершена итерация **G7 (G7.0–G7.7)** — Lightweight Multi-User, RBAC, персональные подключения провайдеров, локальные модели, Onboarding/Settings, переключение моделей/исполнителей в чате, подписки и изолированный CLI HOME, независимые ASR/Vision, учёт Usage и бюджеты, а также crash recovery для Backup/Restore; `DEF-011` остаётся открытым обязательством платформенной/live-приёмки)

**Ключевые результаты последней сессии:**
1. **G7.0:** Проверены `DEF-008`, `DEF-009`, `DEF-010`; добавлен crash-safe журнал восстановления (`.restore-journal.json` + `RecoverInterruptedRestore` в `storage.Open` и `RestoreFullBackup`), зафиксированы `ADR-014` и `ADR-015` в [docs/decisions.md](decisions.md), спецификация сохранена в [docs/provider-management.md](provider-management.md).
2. **G7.1 (Multi-User & RBAC):** Миграция `005_multi_user.sql`, пакет `internal/users/`, роли `admin` и `user`, защита последнего активного администратора, минимальная длина пароля 15 символов, идемпотентная миграция Single-User -> Multi-User, `/account` и минимальная `/admin` панель, строгая изоляция `user_id` в SQL/FTS5/SSE/вложениях/worktrees/artifacts/sandbox `cli_home/<user_id>` (проверено `tests/multiuser_test.go`).
3. **G7.2–G7.3 (Подключения, Vault, SSRF, Настройки, Чат):** Миграция `006_providers_and_profiles.sql`, `internal/providers/`, `internal/security/vault.go` (AES-256-GCM с мастер-ключом отдельно от SQLite/бэкапов), `internal/security/ssrf.go`, удаление преднастройки NVIDIA из `config.Default()`, онбординг и секции `/settings`, селекторы модели и исполнителя в чате с иерархией `Task -> Conversation -> Project -> User`.
4. **G7.4–G7.6 (Подписки, CLI Auth, ASR/Vision, Usage & Budgets):** Матрица подписок (`internal/providers/subscriptions.go`), изолированный `user_cli_agents` (`internal/agents/user_auth.go`), независимые профили `asr`/`text_norm`/`vision`, миграция `007_usage_and_quotas.sql` и `internal/usage/`.

**Что остаётся непроверенным / открытые обязательства (`DEF-011` + G7 live/platform):**
- Живые запросы к облачным LLM API, внешним ASR API, GitHub API (`GITHUB_TOKEN`) и мобильный HTTPS-тест с реальных iOS/Android браузеров требуют окружения с реальными API-ключами и TLS (`NOT RUN / BLOCKED`).
- Живое выполнение Linux `bwrap` и запуск бинарников на целевых `linux/amd64` и `linux/arm64` хостах вне CI-кросс-компиляции требуют Linux-окружения (локальная верификация выполнена на `darwin/arm64` с `sandbox-exec`).
- Живые платные сессии CLI-агентов (`codex`, `claude`, `opencode`, `pi`, `omp`, `agy`) остаются в списке открытых обязательств (`LiveTested=false` в матрице `/agents`).
- Этапы `G4b` (Streaming ASR) и `G6` (Preview/Remote/Parallel/Router) отложены согласно плану.
