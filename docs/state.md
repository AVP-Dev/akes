# Текущее состояние проекта (Session Ledger) — AKES

###### Последнее обновление
Дата: 2026-11-28 (Статус: G2 полностью выполнен [G2.1, G2.2]; далее G3 — зрелость CLI и идентичность процессов)

**Ключевые результаты последней сессии:**
1. Выполнена стабилизация v0.1.0 (`cf5847f`, `e8a98dd`) и завершён контур **G1** (`13513bc`, `c65861e`, `3fec27c`).
2. Завершён весь контур **G2 — Native Coding Executor** ([docs/growth-roadmap.md](growth-roadmap.md)):
   - **G2.1** (`17ab022`): изоляция разговорного Agent Loop (`DefinitionsForAccess(READ, PREPARE)`), `WorkspaceToolbox` (`os.OpenRoot`, `AllowedScope`, `.git`/секреты, `expected_sha256`, sandboxed `exec.run/status/cancel`).
   - **G2.2**: `internal/execution/native.go` (`runNativeAttempt`, проверка `SupportsTools`, контекстная компакция без потери `REQ-XX`/`AC-XX`, loop guard, учёт LLM/token бюджета), `Runner.resolveExecutor` (`native`, `PreferredAgent`, `DefaultExecutor`, auto-fallback на Native при отсутствии CLI), единая верификация/Critic/корректировка/Switch (`Native <-> CLI`), Web UI настройки/карточка на `/agents`/`/settings`/`/tasks`, и тесты `g2_native_test.go` при 0 установленных CLI.
   - Зафиксированы `ADR-010`, `ADR-011` в [docs/decisions.md](decisions.md).

**Что остаётся непроверенным / ограничения окружения:**
- Живые запросы к `integrate.api.nvidia.com`, внешнему ASR API, GitHub API (`GITHUB_TOKEN`) и мобильный HTTPS-тест по частной сети требуют окружения с ключами и TLS.
- Живое выполнение Linux `bwrap` и запуск бинарников на целевых `linux/amd64` и `linux/arm64` хостах вне CI-сборки требуют Linux-окружения (локально проверка выполнена на `darwin/arm64` с `sandbox-exec`).
- Живые платные прогоны CLI-агентов (`codex`, `opencode`, `pi`, `omp`, `agy`) классифицируются согласно отчёту приёмки.

**Следующие шаги:**
- Реализовать последовательно `G3` (зрелость CLI-адаптеров, JSON-события, матрица возможностей и Process Identity) -> `G4a` (Batch ASR + RU/EN словарь) -> `G5` (Memory benchmark & tuning).
