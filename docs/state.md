# Текущее состояние проекта (Session Ledger) — AKES

###### Последнее обновление
Дата: 2026-11-28 (Статус: G1 полностью выполнен [G1.1, G1.2, G1.3]; далее G2.1)

**Ключевые результаты последней сессии:**
1. Выполнена стабилизация v0.1.0 (`cf5847f`, `e8a98dd`) и пройден CI run `46155720894`.
2. Реализован весь контур **G1 — Supervisor, Architect и Critic** ([docs/growth-roadmap.md](growth-roadmap.md)):
   - **G1.1** (`13513bc`): `002_growth_g1.sql`, нормализация `REQ-XX`/`AC-XX`, расширенный `spec_hash`, `internal/git/revision.go`, привязка `PublishTask` к live `RevisionID`.
   - **G1.2** (`c65861e`): allowlisted проектные проверки в sandbox, `internal/review` (Structured Review Contract + `task_reviews` + изолированный Critic), `GET /tasks/{id}/review`.
   - **G1.3**: автоматический цикл `Writer -> Verification -> Critic -> Correction` в `internal/execution/runner.go` и `stagnation.go`, `AutonomyBudget` (`max_corrections`, LLM calls, tokens, duration), `StagnationTracker` (стагнация `patch_sha256`, осцилляция `A -> B -> A`, повторные замечания), `acquireWriterLock` (один Writer на workspace), `SwitchExecutor` (`POST /tasks/{id}/switch-executor`, `task.switch_executor`) с сохранением контекста после краша/остановки, ревью в `task.status`/`task.result`, и набор сценариев G1 (`g1_scenarios_test.go`, `checks_critic_test.go`, `review_test.go`, `revision_test.go`).
   - Зафиксированы `ADR-007`, `ADR-008`, `ADR-009` в [docs/decisions.md](decisions.md).

**Что остаётся непроверенным / ограничения окружения:**
- Живые запросы к `integrate.api.nvidia.com`, внешнему ASR API, GitHub API (`GITHUB_TOKEN`) и мобильный HTTPS-тест по частной сети требуют окружения с ключами и TLS.
- Живое выполнение Linux `bwrap` и запуск бинарников на целевых `linux/amd64` и `linux/arm64` хостах вне CI-сборки требуют Linux-окружения (локально проверка выполнена на `darwin/arm64` с `sandbox-exec`).
- Живые платные прогоны CLI-агентов (`codex`, `opencode`, `pi`, `omp`, `agy`) классифицируются согласно отчёту приёмки.

**Следующие шаги:**
- Реализовать последовательно `G2.1` (workspace-scoped write/patch/exec tools) -> `G2.2` (Native Coding Executor) -> `G3` -> `G4a` -> `G5`.
