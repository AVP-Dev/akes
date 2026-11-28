# Текущее состояние проекта (Session Ledger) — AKES

###### Последнее обновление
Дата: 2026-11-28 (Статус: G2.1 выполнен; далее G2.2 — Native Coding Executor)

**Ключевые результаты последней сессии:**
1. Выполнена стабилизация v0.1.0 (`cf5847f`, `e8a98dd`) и завершён контур **G1** (`13513bc`, `c65861e`, `3fec27c`).
2. Реализован этап **G2.1** ([docs/growth-roadmap.md](growth-roadmap.md)):
   - `internal/tools/registry.go`: добавлена фильтрация `DefinitionsForAccess`; `internal/conversation/service.go` принудительно ограничен уровнем `READ+PREPARE`.
   - `internal/execution/toolbox.go`: изолированный per-task `WorkspaceToolbox` с `TaskPermissionPolicy`, файловыми инструментами (`fs.list/read/search/metadata/create/write/apply_patch/mkdir/move/delete`, `git.status/diff/log/show`), `os.OpenRoot`, проверкой `AllowedScope`, блокировкой `.git`/секретов и оптимистичным хешем `expected_sha256`, а также sandboxed `exec.run/status/cancel` с `AllowedExecTools` и `Setpgid`.
   - Покрытие тестами: `internal/execution/toolbox_test.go` (положительные, traversal/symlink/`.git`/секреты/scope/hash mismatch/cancel/isolation).
   - Зафиксирован `ADR-010` в [docs/decisions.md](decisions.md).

**Что остаётся непроверенным / ограничения окружения:**
- Живые запросы к `integrate.api.nvidia.com`, внешнему ASR API, GitHub API (`GITHUB_TOKEN`) и мобильный HTTPS-тест по частной сети требуют окружения с ключами и TLS.
- Живое выполнение Linux `bwrap` и запуск бинарников на целевых `linux/amd64` и `linux/arm64` хостах вне CI-сборки требуют Linux-окружения (локально проверка выполнена на `darwin/arm64` с `sandbox-exec`).
- Живые платные прогоны CLI-агентов (`codex`, `opencode`, `pi`, `omp`, `agy`) классифицируются согласно отчёту приёмки.

**Следующие шаги:**
- Реализовать последовательно `G2.2` (Native Coding Executor без внешних CLI) -> `G3` -> `G4a` -> `G5`.
