# DESIGN: AKES v0.1.0 — Personal AI Harness

## 0. Контекст и границы
- **Версия:** `0.1.0`
- **Стек:** Go 1.26, `modernc.org/sqlite` (`CGO_ENABLED=0`), HTML/Go Templates/HTMX 2.0/minimal JS, YAML, Git CLI, GitHub REST API, OpenAI-compatible HTTP/SSE LLM & ASR.
- **Lifecycle stage:** `Prototype / MVP -> Production-grade single-user self-hosted binary` (безопасность, целостность данных и изоляция исполнителей — по требованиям Production с первого релиза).

## 1. Инварианты системы
1. **Неизменность кода без разрешения:** Read-only исследование не модифицирует репозитории; CLI-агенты запускаются только после явного `approval`, привязанного к конкретному `task_id`, `spec_hash` (версии постановки), `project_id`, `action_type` и `allowed_scope`.
2. **Сервер как источник истины:** LLM никогда не авторизует действия, не переводит состояния задач напрямую и не подменяет проверку результата.
3. **Изоляция данных и секретов:** API-ключи, токены GitHub и session secrets не попадают в БД открытым текстом, в логи, в LLM-контекст и в окружение дочерних CLI-процессов.
4. **Безопасность исполнения (Fail-Closed Sandbox):** Без доступной изоляции (`bwrap`, `sandbox-exec`, `docker`) запуск CLI-агентов блокируется, если пользователь явно не разрешил неизолированный режим.
5. **Целостность Git:** Автоматически никогда не выполняются `git reset --hard`, `git push --force`, откат/удаление пользовательских изменений или переключение грязного рабочего дерева.
6. **Память и история:** `SQLite` — единый источник истины; FTS5 индексирует как `memory_entries`, так и оригинальные `messages`; устаревшие решения (`superseded`) сохраняют связь `supersedes_id` и не выдаются за текущие факты; удалённая память не восстанавливается автоматически.
7. **Защита от дублей исполнения:** Воркер забирает задачу из SQLite-очереди атомарной транзакцией (`UPDATE ... WHERE status = 'queued'`); при старте после сбоя незавершённые `running` запуски переводятся в `interrupted` и не перезапускаются вслепую.

## 2. Конечный автомат задач (`tasks.status`)
```
draft -> awaiting_approval -> approved -> queued -> running -> verifying -> completed
                                                     |          |
                                                     v          v
                                                interrupted   failed / blocked
Любое активное/ожидающее состояние -> cancelled (по запросу пользователя)
blocked / failed / interrupted -> awaiting_approval / draft (после пересмотра)
```
Переходы валидируются серверной матрицей `AllowedTransitions` в `internal/tasks`.

## 3. Проверенные внешние контракты (Pre-Implementation Verification)
- **`modernc.org/sqlite`:** Pure-Go, без CGO, поддержка FTS5 (`unicode61` и `trigram`) для `linux/amd64`, `linux/arm64`, `darwin/arm64`.
- **NVIDIA API (`https://integrate.api.nvidia.com/v1`):** OpenAI-compatible `/chat/completions`, поддержка `stream: true`, `tools` / `tool_calls` (на поддерживающих моделях, например `meta/llama-3.3-70b-instruct`), vision `image_url` (на VLM моделях). Не поддерживается drop-in `/v1/audio/transcriptions` на облачном каталоге — для ASR используется отдельный настраиваемый OpenAI-compatible ASR endpoint.
- **Установленные CLI-агенты (проверены по `--help`):**
  - `codex` (0.172.0): `codex exec -C <dir> -s workspace-write --json -o <last_msg_file> [--model <m>] <prompt>`
  - `opencode` (v2.3.0): `opencode run --format json [--model <m>] [--auto] <prompt>` (cwd = workspace)
  - `pi` (0.82.1): `pi -p --mode json --no-session [--model <m>] <prompt>` (cwd = workspace)
  - `omp` (18.8.7): `omp -p --mode json --no-session --cwd <dir> [--model <m>] <prompt>`
  - `agy` (1.5.19): `agy -p --output-format stream-json --mode accept-edits [--model <m>] <prompt>` (cwd = workspace)
  - `generic`: конфигурируемый шаблон команды + аргументов (без shell-конкатенации).

## 4. Acceptance Invariants
- Все 7 этапов завершаются зелёным `./scripts/verify-project.sh`.
- Реальные тесты покрывают: миграции SQLite, конкурентную запись, FTS5 RU/EN поиск, дедупликацию и замену памяти, удаление памяти, контекст-бюджет, валидацию инструментов, проверку разрешений, конечный автомат задач, защиту от двойного запуска, восстановление после сбоя (`interrupted`), обработку ошибок LLM и rate limits, грязный Git-репозиторий, изоляцию worktree, проверку результата агента, path traversal, command injection, CSRF, auth/rate-limiting, secret redaction в логах, безопасную загрузку файлов, backup/restore.

## 5. Расширение G8 — специализированные возможности

Назначение модели чата отделено от разрешений и назначений специализированных слотов. Default pipeline включается после явного согласия. Любые результаты внешних источников поступают как недоверенные данные, а исполнение инструментов требует разрешения в конкретном запросе. Хранилище результатов и сетевой контракт описаны в [ADR-016](decisions.md#adr-016-независимый-pipeline-возможностей-и-проверяемый-каталог-пресетов-g8).
