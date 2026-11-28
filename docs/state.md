# Текущее состояние проекта (Session Ledger) — AKES

###### Последнее обновление
Дата: 2026-11-28 (Статус: G1.1 выполнен, продолжается цикл Growth Roadmap)

**Ключевые результаты последней сессии:**
1. Выполнена стабилизация v0.1.0 (см. `cf5847f`, `e8a98dd`) и пройден CI run `46155720894`.
2. Реализован этап **G1.1** ([docs/growth-roadmap.md](growth-roadmap.md)):
   - Миграция `migrations/002_growth_g1.sql`: добавлены `forbidden_actions_json`, `linked_decisions_json`, `approved_revision_id`, `latest_revision_id`, `max_corrections`, `correction_count` на `tasks`, `revision_id` / `patch_sha256` на `task_executions`, `checks_json` на `projects` и таблица `task_reviews`.
   - `internal/git/revision.go` (адаптировано из TALOS `e08b8192ce094a39531daa2447014c2609af459d`): канонический `RevisionSnapshot` с SHA-256 `revision_id`/`patch_sha256`, учётом staged/unstaged/deleted/untracked/committed изменений и fail-closed отказом `ErrPatchTooLarge` при превышении лимита.
   - `internal/tasks`: нормализация `REQ-XX`/`AC-XX`, расширение `spec_hash` (включая `ForbiddenActions` и `LinkedDecisions`), `SetRevisionInfo`/`SetCorrectionState`, сброс `approved_revision_id` при изменении спеки.
   - `internal/execution`: запись `revision_id`/`patch_sha256` при проверке worktree и обязательная повторная проверка live `RevisionID` в `PublishTask` перед коммитом/push (`ErrRevisionMismatch` при подмене).
   - Зафиксирован `ADR-007` в [docs/decisions.md](decisions.md).

**Что остаётся непроверенным / ограничения окружения:**
- Живые запросы к `integrate.api.nvidia.com`, внешнему ASR API, GitHub API (`GITHUB_TOKEN`) и мобильный HTTPS-тест по частной сети требуют окружения с ключами и TLS.
- Живое выполнение Linux `bwrap` и запуск бинарников на целевых `linux/amd64` и `linux/arm64` хостах вне CI-сборки требуют Linux-окружения (локально проверка выполнена на `darwin/arm64` с `sandbox-exec`).
- Живые платные прогоны CLI-агентов (`codex`, `opencode`, `pi`, `omp`, `agy`) классифицируются согласно отчёту приёмки.

**Следующие шаги:**
- Реализовать последовательно `G1.2` (sandboxed project checks + Critic Structured Review Contract) -> `G1.3` -> `G2.1` -> `G2.2` -> `G3` -> `G4a` -> `G5`.
