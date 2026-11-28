# Текущее состояние проекта (Session Ledger) — AKES

###### Последнее обновление
Дата: 2026-11-29 (Статус: полностью устранены дефекты независимого аудита `DEF-001`–`DEF-010`, включая доработки повторного аудита по `DEF-008`, `DEF-009` и `DEF-010`; `DEF-011` остаётся открытым обязательством платформенной/live-приёмки)

**Ключевые результаты последней сессии:**
1. Выполнена стабилизация v0.1.0 (`cf5847f`, `e8a98dd`) и успешно завершены все согласованные этапы Growth Roadmap (`G1.1 -> G1.2 -> G1.3 -> G2.1 -> G2.2 -> G3 -> G4a -> G5`):
   - **G1** (`13513bc`, `c65861e`, `3fec27c`): стабильные ID `REQ-XX`/`AC-XX`, `RevisionSnapshot` (`RevisionID`/`PatchSHA256`), привязка публикации к живой ревизии, allowlisted проектные проверки в sandbox, Structured Review Contract и изолированный Critic (`task_reviews`), автоматический корректирующий цикл, `AutonomyBudget`, защита от стагнации/осцилляций `A->B->A`, single-writer lock, восстановление после сбоя и `SwitchExecutor`.
   - **G2** (`17ab022`, `d9b5442`): изоляция разговорного Agent Loop (`READ+PREPARE`), `WorkspaceToolbox` с `os.OpenRoot`/`AllowedScope`/`expected_sha256`/sandboxed `exec.run`, и `Native Coding Executor` с авто-fallback при отсутствии внешних CLI.
   - **G3** (`32fda31`): OS process identity (`boot_id` + PID + PGID + start time) перед завершением процессов, фильтрация опасных loader env vars в `BuildCleanEnv`, `ClaudeAdapter`, парсер JSON-событий CLI, `VerificationMatrix` в `/agents`.
   - **G4a** (`a8cdd50`): усиленный Batch ASR (валидация контейнеров и Safari MP4, retry `429`/`5xx`, RU/EN технический словарь из NYX Vox без секретов, разделение `RawText`/`NormalizedText` с проверкой сохранения чисел и отрицаний).
   - **G5**: воспроизводимый RU/EN benchmark памяти (`internal/memory/benchmark_test.go`), очистка RU/EN стоп-слов и билингвальные технические алиасы в FTS5, разделение происхождения (`user`/`verified_fact` vs `agent`/`critic` в `candidate` и в `MemorySnippet`), подтверждён 100% hit rate на оценочном наборе и `0%` утечки устаревших/удалённых записей.
   - Зафиксированы архитектурные решения `ADR-007..ADR-013` в [docs/decisions.md](decisions.md).

**Что остаётся непроверенным / открытые обязательства:**
- Живые запросы к `integrate.api.nvidia.com`, внешнему ASR API (Whisper/Groq/OpenAI), GitHub API (`GITHUB_TOKEN`) и мобильный HTTPS-тест с реальных iOS/Android браузеров требуют окружения с реальными API-ключами и TLS.
- Живое выполнение Linux `bwrap` и запуск бинарников на целевых `linux/amd64` и `linux/arm64` хостах вне CI-кросс-компиляции требуют Linux-окружения (локальная верификация выполнена на `darwin/arm64` с `sandbox-exec`).
- Живые платные сессии CLI-агентов (`codex`, `claude`, `opencode`, `pi`, `omp`, `agy`) остаются в списке открытых обязательств (`LiveTested=false` в матрице `/agents`).
- Этапы `G4b` (Streaming ASR) и `G6` (Preview/Remote/Parallel/Router) отложены согласно плану.

**Следующие шаги:**
- Подготовка к комплексному независимому аудиту всей системы перед выпуском следующих релизов/тегов.
