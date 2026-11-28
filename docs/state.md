# Текущее состояние проекта (Session Ledger) — AKES

###### Последнее обновление
Дата: 2026-11-28 (Статус: G1.2 выполнен, продолжается цикл Growth Roadmap)

**Ключевые результаты последней сессии:**
1. Выполнена стабилизация v0.1.0 (`cf5847f`, `e8a98dd`) и пройден CI run `46155720894`.
2. Реализован **G1.1** (`13513bc`): `migrations/002_growth_g1.sql`, нормализация `REQ-XX`/`AC-XX`, расширенный `spec_hash`, `internal/git/revision.go` и привязка `PublishTask` к live `RevisionID`.
3. Реализован **G1.2** ([docs/growth-roadmap.md](growth-roadmap.md)):
   - `internal/projects/checks.go` + `checks_json` + инструмент `project.set_checks`: конфигурация проектных проверок с allowlist (`AllowedCheckTools`, без `sh`/`bash`) и валидацией `working_dir`.
   - `internal/execution/checks.go`: запуск проектных проверок через `security.WrapCommand` без сети и секретов, `Setpgid`, SHA-256 stdout/stderr, фиксация `test_or_config_modified`.
   - `internal/review/`: Structured Review Contract (`contract.go`), SQLite-хранилище `task_reviews` (`store.go`), изолированный `Critic` (`critic.go` с retry при невалидном JSON), UI endpoint `GET /tasks/{id}/review` и повторная проверка `RevisionID` после ревью и перед `PublishTask`.
   - Зафиксирован `ADR-008` в [docs/decisions.md](decisions.md).

**Что остаётся непроверенным / ограничения окружения:**
- Живые запросы к `integrate.api.nvidia.com`, внешнему ASR API, GitHub API (`GITHUB_TOKEN`) и мобильный HTTPS-тест по частной сети требуют окружения с ключами и TLS.
- Живое выполнение Linux `bwrap` и запуск бинарников на целевых `linux/amd64` и `linux/arm64` хостах вне CI-сборки требуют Linux-окружения (локально проверка выполнена на `darwin/arm64` с `sandbox-exec`).
- Живые платные прогоны CLI-агентов (`codex`, `opencode`, `pi`, `omp`, `agy`) классифицируются согласно отчёту приёмки.

**Следующие шаги:**
- Реализовать последовательно `G1.3` (автоматический корректирующий цикл, Autonomy Budget, обнаружение стагнации, перезапуск/замена исполнителя и все 13 сценариев G1) -> `G2.1` -> `G2.2` -> `G3` -> `G4a` -> `G5`.
