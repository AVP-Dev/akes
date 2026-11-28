# Текущее состояние проекта (Session Ledger) — AKES

###### Последнее обновление
Дата: 2026-11-28 (Статус: G4a выполнен; далее G5 — benchmark и улучшение памяти)

**Ключевые результаты последней сессии:**
1. Выполнена стабилизация v0.1.0 (`cf5847f`, `e8a98dd`), завершены **G1** (`13513bc`, `c65861e`, `3fec27c`), **G2** (`17ab022`, `d9b5442`) и **G3** (`32fda31`).
2. Реализован этап **G4a — улучшенный Batch ASR и RU/EN словарь** ([docs/growth-roadmap.md](growth-roadmap.md)):
   - `internal/speech/prompts.go` (из NYX Vox `8665230`): RU/EN технический словарь `BuildTechnicalASRPrompt` (с санированием без секретов) и опциональный `NormalizeTranscript` с детерминированной проверкой сохранения чисел, отрицаний и длины (иначе безопасный fallback на `RawText`).
   - `internal/speech/asr.go`: серверная проверка непустого размера (<=25 MiB) и разрешённых аудиоформатов (включая `m4a`/`mp4` для iOS Safari), передача `prompt`, retry при `429`/`5xx`, разделение `RawText` / `NormalizedText`.
   - `internal/app/routes.go` + `web/static/app.js`: передача безопасного контекста проекта в ASR, выбор поддерживаемого кодека (`MediaRecorder.isTypeSupported`), 5-мин таймаут записи, `AbortController`, сохранение записи для повторной отправки.
   - Зафиксирован `ADR-013` в [docs/decisions.md](decisions.md).

**Что остаётся непроверенным / ограничения окружения:**
- Живые запросы к `integrate.api.nvidia.com`, внешнему ASR API (Whisper/Groq/OpenAI), GitHub API (`GITHUB_TOKEN`) и мобильный HTTPS-тест с реальных iOS/Android браузеров требуют окружения с ключами и TLS.
- Живое выполнение Linux `bwrap` и запуск бинарников на целевых `linux/amd64` и `linux/arm64` хостах вне CI-сборки требуют Linux-окружения (локально проверка выполнена на `darwin/arm64` с `sandbox-exec`).
- Живые платные прогоны CLI-агентов (`codex`, `claude`, `opencode`, `pi`, `omp`, `agy`) остаются в списке открытых обязательств (`LiveTested=false` в матрице `/agents`).

**Следующие шаги:**
- Реализовать `G5` (RU/EN benchmark долговременной памяти и точечные улучшения FTS5-извлечения) -> провести финальную проверку и выдать сводный отчёт перед комплексным аудитом (`G4b` и `G6` отложены).
