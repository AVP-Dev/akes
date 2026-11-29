# Текущее состояние проекта (Session Ledger) — AKES

## G8 — Capabilities Pipeline & Provider Presets

- Этап 1: независимые назначения, Settings/Onboarding, версионированный пресет NVIDIA Free, общий лимитер, резервирование HTTP-попыток в Usage.
- Этап 2: локальное извлечение, Vision/Parse/ASR, модель чата фиксируется на запрос и получает текстовое свидетельство.
- Этап 3: Tool Calling из истории, кеш SQLite, привязка к вложению и операции, ограничения и SSE.
- Этап 4: перевод и форматирование ASR. Векторный поиск, реранкер и TTS отложены до подходящего сценария.
- Acceptance Gate: 7/7 обязательных проверок, включая race, security scan и Linux amd64/arm64. Отдельно проверены локальный режим, отказ от платного подключения для пресета, RU/EN и CSRF, а также получение метаданных и PNG-кадра из синтетического MP4.
- Целевой аудит G8 закрыт по локальным тестам: повторный Acceptance Gate **7/7**, 0 предупреждений. Реальные Poppler и FFmpeg подтвердили покрытие 16-страничного PDF, доступ к поздним страницам и выбор кадров по времени. Mock HTTP подтвердил один запрос обычного чата, Vision и Tool Calling, кеш, режимы, отсутствие автопроверок при запуске, статусы и общий лимитер. Ввод в эксплуатацию требует проверки с персональным ключом NVIDIA и smoke-теста целевого сервера. [Отчёт по 12 пунктам](g8-readiness-audit.md).
- Контракты NVIDIA сверены по публичной документации. Проверка с личным ключом остаётся отдельной. См. [инструкцию и протокол G8](capabilities-pipeline.md) и [ADR-016](decisions.md).

## Предыдущая итерация G7

Дата: 2026-11-29 (Статус: завершена итерация **G7 (G7.0–G7.7)** — Lightweight Multi-User, RBAC, персональные подключения провайдеров, локальные модели, Onboarding/Settings, переключение моделей/исполнителей в чате, подписки и изолированный CLI HOME, независимые ASR/Vision, учёт Usage и бюджеты, а также crash recovery для Backup/Restore; `DEF-011` остаётся открытым обязательством платформенной/live-приёмки)

**Ключевые результаты последней сессии:**
1. **G7.0:** Проверены `DEF-008`, `DEF-009`, `DEF-010`; добавлен crash-safe журнал восстановления (`.restore-journal.json` + `RecoverInterruptedRestore` в `storage.Open` и `RestoreFullBackup`), зафиксированы `ADR-014` и `ADR-015` в [docs/decisions.md](decisions.md), спецификация сохранена в [docs/provider-management.md](provider-management.md).
2. **G7.1 (Multi-User & RBAC):** Миграция `005_multi_user.sql`, пакет `internal/users/`, роли `admin` и `user`, защита последнего активного администратора, минимальная длина пароля 15 символов, идемпотентная миграция Single-User -> Multi-User, `/account` и минимальная `/admin` панель, строгая изоляция `user_id` в SQL/FTS5/SSE/вложениях/worktrees/artifacts/sandbox `cli_home/<user_id>` (проверено `tests/multiuser_test.go`).
3. **G7.2–G7.3 (Подключения, Vault, SSRF, Настройки, Чат):** Миграция `006_providers_and_profiles.sql`, `internal/providers/`, `internal/security/vault.go` (AES-256-GCM с мастер-ключом отдельно от SQLite/бэкапов), `internal/security/ssrf.go`, удаление преднастройки NVIDIA из `config.Default()`, онбординг и секции `/settings`, селекторы модели и исполнителя в чате с иерархией `Task -> Conversation -> Project -> User`.
4. **G7.4–G7.6 (Подписки, CLI Auth, ASR/Vision, Usage & Budgets):** Матрица подписок (`internal/providers/subscriptions.go`), изолированный `user_cli_agents` (`internal/agents/user_auth.go`), независимые профили `asr`/`text_norm`/`vision`, миграция `007_usage_and_quotas.sql` и `internal/usage/`.
5. **G7 Remediation (DEF-G7-001–DEF-G7-015 & NEW-G7-001–008):** Устранены все P0/P1/P2 замечания повторной приёмки: проверка владельца в `Runner.CancelTask`, сохранение `user_id` и отмены в `StartTurnAsync`/`ProposeFromTurn`, подключение роли `supervisor`, отказ без глобального fallback при пустом `user_id`, перепроверка `ValidateUserLocalPath` в `resolveRepoDir`/`prepareWorkspace`, проверка `AllowedLocalEndpoints` при connect/redirect и в `github.Client`, полная синхронизация `currentConfig()` и удаление web-бэкапа `POST /settings/backup`, SQLite-резервирование бюджетов (`008_budget_reservations_and_auth_version.sql`) с совместным учётом user/connection и external CLI usage, cross-process отзыв по `auth_version`, allowlist адаптеров в `cli-login`, per-user квота вложений и атомарный `MaxConcurrentTasks`, 6-шаговый Setup Wizard (`/onboarding`), редактирование подключений (`POST /providers/{id}/update`) и актуализация `README.md`.

6. **G7 Final Patch:** В `meteredProvider` подключена предварительная оценка токенов при резервировании бюджета (`CheckAndReserve`); добавлен фоновый `authWatcher` (`auth_version`) для межпроцессного отзыва сессий/операций независимо от открытого SSE; исправлено отображение `max_storage_mb` в `/admin` (`bytesToMB`) и учёт суммарного пользовательского хранилища (`attachments`, `repositories`, `workspaces`, `artifacts`); из обычного SQLite-бэкапа (`BackupSnapshot` / `CreateFullBackup` без `--include-secrets`) исключены `encrypted_credentials` с переводом `provider_connections` в `auth_required`.

**Что остаётся непроверенным / открытые обязательства (`DEF-011` + G7 live/platform):**
- Живые запросы к облачным LLM API, внешним ASR API, GitHub API (`GITHUB_TOKEN`) и мобильный HTTPS-тест с реальных iOS/Android браузеров требуют окружения с реальными API-ключами и TLS (`NOT RUN / BLOCKED`).
- Живое выполнение Linux `bwrap` и запуск бинарников на целевых `linux/amd64` и `linux/arm64` хостах вне CI-кросс-компиляции требуют Linux-окружения (локальная верификация выполнена на `darwin/arm64` с `sandbox-exec`).
- Живые платные сессии CLI-агентов (`codex`, `claude`, `opencode`, `pi`, `omp`, `agy`) остаются в списке открытых обязательств (`LiveTested=false` в матрице `/agents`).
- Этапы `G4b` (Streaming ASR) и `G6` (Preview/Remote/Parallel/Router) отложены согласно плану.
