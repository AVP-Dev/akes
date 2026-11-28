# Текущее состояние проекта (Session Ledger) — AKES

###### Последнее обновление
Дата: 2026-11-28 (Статус: G3 выполнен; далее G4a — Batch ASR + RU/EN словарь)

**Ключевые результаты последней сессии:**
1. Выполнена стабилизация v0.1.0 (`cf5847f`, `e8a98dd`), завершены **G1** (`13513bc`, `c65861e`, `3fec27c`) и **G2** (`17ab022`, `d9b5442`).
2. Реализован этап **G3 — зрелость исполнения и CLI-адаптеров** ([docs/growth-roadmap.md](growth-roadmap.md)):
   - Миграция `migrations/003_growth_g3.sql`: поля `process_fingerprint` и `cli_session_id` в `task_executions`.
   - `internal/security/process_identity*.go` (из TALOS `e08b819`): OS fingerprint (`boot_id` + `pid` + `pgid` + start time) и проверка перед `SIGKILL`; усиление `BuildCleanEnv` блокировкой `LD_PRELOAD`/`DYLD_INSERT_LIBRARIES`/`PYTHONPATH`/`NODE_OPTIONS` и т.п. (из `pair-mailbox/docs/THREAT_MODEL.md`).
   - `internal/agents`: добавлен `ClaudeAdapter`, парсер `ParseStructuredLine` (JSONL события, `session_id`, auth/rate-limit классификация) с трансляцией в `task_events` (`Runner`), а также честная `VerificationMatrix` на `/agents`.
   - Зафиксирован `ADR-012` в [docs/decisions.md](decisions.md).

**Что остаётся непроверенным / ограничения окружения:**
- Живые запросы к `integrate.api.nvidia.com`, внешнему ASR API, GitHub API (`GITHUB_TOKEN`) и мобильный HTTPS-тест по частной сети требуют окружения с ключами и TLS.
- Живое выполнение Linux `bwrap` и запуск бинарников на целевых `linux/amd64` и `linux/arm64` хостах вне CI-сборки требуют Linux-окружения (локально проверка выполнена на `darwin/arm64` с `sandbox-exec`).
- Живые платные прогоны CLI-агентов (`codex`, `claude`, `opencode`, `pi`, `omp`, `agy`) остаются в списке открытых обязательств (`LiveTested=false` в матрице `/agents`).

**Следующие шаги:**
- Реализовать последовательно `G4a` (Batch ASR hardening + RU/EN словарь и нормализация из NYX Vox) -> `G5` (Memory benchmark & tuning).
