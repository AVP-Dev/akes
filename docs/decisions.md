# Архитектурные решения (ADR) — AKES

> Реестр ключевых инженерных решений проекта AKES (Personal AI Harness v0.1.0).
> Формат: Контекст → Решение → Инварианты → Последствия (+/-).

---

### [2026-11-28] ADR-001: Pure-Go SQLite (`modernc.org/sqlite`) с WAL и FTS5
**Статус:** Принято
**Контекст:** AKES должен поставляться как единый бинарник для `linux/amd64` и `linux/arm64` (а также `darwin/arm64` для разработки) с минимальными системными зависимостями и без CGO cross-compilation боли.
**Решение:** Использовать `modernc.org/sqlite` (pure-Go транспиляция SQLite с поддержкой FTS5, `CGO_ENABLED=0`), включить `PRAGMA journal_mode=WAL`, `PRAGMA foreign_keys=ON`, `PRAGMA busy_timeout=5000`, `PRAGMA synchronous=NORMAL`, `SetMaxOpenConns(1)` для writer-сериализации или контролируемый пул с WAL + версионируемые SQL-миграции.
**Инварианты:** Все таблицы состояния, долговременная память и оригинальная история сообщений индексируются в одной SQLite БД; FTS5 работает без CGO на `linux/amd64`, `linux/arm64` и `darwin/arm64`; API-ключи не хранятся открытым текстом в БД.
**Последствия:**
(+) Простая кросс-компиляция `CGO_ENABLED=0` без C-тулчейнов.
(-) Чуть выше потребление CPU на сложные SQL-запросы по сравнению с native CGO, что несущественно для single-user нагрузки.

---

### [2026-11-28] ADR-002: Модульный монолит (Skeleton + Pluggable Modules) на Go stdlib + HTMX
**Статус:** Принято
**Контекст:** Требуется быстрый, ресурсоэффективный single-binary сервер с responsive Web UI / PWA и стримингом событий без тяжёлой JS-сборки, Node.js runtime или микросервисов.
**Решение:** Использовать `net/http` (Go 1.22+ method/path routing), `html/template`, `embed.FS`, SSE для стриминга ответов и событий исполнения, и минимальный JS + локально встроенный (или vendored) HTMX 2.0 + семантические CSS-токены для светлой/тёмной тем и i18n (RU/EN).
**Инварианты:** Все компоненты работают в одном процессе; UI не зависит от внешнего CDN для базовой работоспособности (HTMX встроен локально в `web/static/`); i18n-ключи централизованы.
**Последствия:**
(+) Нулевые внешние runtime-зависимости, быстрый старт, работа за VPN/reverse proxy.
(-) Сложные клиентские взаимодействия строятся аккуратными серверными HTML-фрагментами и минимальным Vanilla JS.

---

### [2026-11-28] ADR-003: Серверная модель разрешений, конечный автомат задач и защита от prompt injection
**Статус:** Принято
**Контекст:** Управляющая LLM и внешние CLI-агенты обрабатывают недоверенные данные (код, GitHub issues/PR, изображения, веб-контент). Доверять LLM принятие решений о записи, исполнении или публикации недопустимо.
**Решение:** Реализовать жёсткую серверную модель уровней доступа (`READ`, `PREPARE`, `EXECUTE`, `PUBLISH`, `DESTRUCTIVE`), привязку каждого `approval` к `task_id`, `task_version` (хеш постановки), `project_id`, `action_type`, `allowed_scope` и `created_at`, а также строгий конечный автомат состояний задачи (`draft -> awaiting_approval -> approved -> queued -> running -> verifying -> completed`, плюс `blocked`, `failed`, `cancelled`, `interrupted`).
**Инварианты:** Изменение постановки задачи сбрасывает старое согласование; текст из репозитория/инструмента/изображения никогда не принимается как user approval; недопустимые переходы состояний отклоняются сервером; повторный запуск идемпотентно защищён claim-транзакцией в SQLite.
**Последствия:**
(+) Полный контроль пользователя над любыми мутациями и внешними публикациями.
(-) Дополнительный шаг явного подтверждения перед выполнением.

---

### [2026-11-28] ADR-004: Fail-closed изоляция CLI-агентов и Git worktree
**Статус:** Принято
**Контекст:** Git worktree изолирует рабочее дерево от основной копии репозитория, но не ограничивает доступ процесса к ФС, сети, переменным окружения и секретам.
**Решение:** Запускать CLI-агентов в отдельном Git worktree с привязкой к `base_commit_sha`, передавая промпт через аргумент/файл/stdin без shell-конкатенации (`exec.CommandContext`), с очищенным окружением (allowlist env vars, без серверных секретов AKES) и обёртыванием в доступный OS/container sandbox (`bwrap` на Linux, `sandbox-exec` на macOS, `docker` при настройке). При отсутствии надёжного sandbox запуск блокируется по умолчанию, пока пользователь явно не разрешит неизолированный режим (`allow_unisolated` в конфиге и явное подтверждение).
**Инварианты:** Основная ветка/копия проекта не модифицируется исполнителем; при отсутствии sandbox исполнение не запускается молча.
**Последствия:**
(+) Защита от случайного или индуцированного prompt injection доступа к системе.
(-) На окружениях без `bwrap`/`sandbox-exec`/`docker` пользователю нужно осознанно включить или установить sandbox.

---

### [2026-11-28] ADR-005: Двуязычный поиск FTS5 (RU/EN) по памяти и истории сообщений
**Статус:** Принято
**Контекст:** Стандартный FTS5 `unicode61` не умеет лемматизировать русский язык (разные падежи/окончания) и иногда режет составные технические идентификаторы.
**Решение:** Использовать в SQLite FTS5 комбинацию:
1. Основной индекс `unicode61 remove_diacritics 2` для точного BM25 ранжирования по словам/идентификаторам (EN + RU точные формы) и префиксному поиску (`term*`).
2. Дополнительный `trigram` FTS5-индекс (доступен в современном SQLite >= 3.34 в `modernc.org/sqlite`) для морфологически-инвариантного и подстрочного поиска по русским словоформам, путям файлов и camelCase/snake_case идентификаторам, с комбинированным ранжированием и фильтрацией по `project_id`, `category`, `status`, времени.
**Инварианты:** Поиск работает без векторных БД и embeddings; удалённые пользователем записи (`deleted` / физически удалённые) не возвращаются и не восстанавливаются из истории автоматически; устаревшие решения (`superseded`) не выдаются за активные факты.
**Последствия:**
(+) Надёжный поиск на русском и английском по разным словоформам и техническим токенам без внешних зависимостей.
(-) Несколько больший размер индекса FTS5 в SQLite (триграммы), что незначительно для персональной БД.

---

### [2026-11-28] ADR-006: Заменяемые OpenAI-compatible адаптеры для LLM (NVIDIA API) и ASR
**Статус:** Принято
**Контекст:** Потребность в независимости от конкретного провайдера при поддержке chat completions, streaming SSE, tool calling, vision и speech-to-text, при этом NVIDIA NIM (`https://integrate.api.nvidia.com/v1`) совместим с OpenAI Chat Completions, но не предоставляет drop-in `/v1/audio/transcriptions` REST на облачном каталоге.
**Решение:**
- LLM Provider Manager: единый интерфейс с OpenAI-compatible HTTP/SSE адаптером (профили: `chat`, `vision`, `memory`), преднастроенный шаблон NVIDIA API (`https://integrate.api.nvidia.com/v1`), таймауты, обработка `429 Retry-After` и backoff, учёт токенов, явная проверка capability `vision`/`tools` (без имитации анализа изображений текстовой моделью).
- ASR Provider Manager: отдельный интерфейс `SpeechProvider` с OpenAI-compatible `/v1/audio/transcriptions` multipart REST адаптером (совместим с OpenAI, Groq Whisper, self-hosted Whisper/Speaches) и чёткой конфигурацией, без автопереключения на платных провайдеров.
**Инварианты:** Бизнес-логика не привязана к конкретному model ID; секреты провайдеров берутся из env/файла конфигурации с правами `0600`, маскируются в UI и логах.
**Последствия:**
(+) Чистое подключение любого OpenAI-compatible LLM/ASR провайдера через YAML/Settings.
(-) Для голосового ввода пользователю требуется указать отдельный ASR-эндпоинт/ключ (например, Groq/OpenAI/локальный Whisper endpoint), так как облачный NVIDIA API каталог не даёт универсальный `/v1/audio/transcriptions`.

---

## ADR-007: Неизменяемые ID требований, каноническая идентичность ревизий (Revision ID) и привязка публикации (G1.1)

**Дата:** 2026-11-28  
**Статус:** Принято

### Контекст
В v0.1.0 публикация (`PublishTask`) опиралась на `spec_hash`, не проверяя криптографически, что состояние worktree к моменту коммита/push не изменилось после верификации; кроме того, требования и критерии приёмки не имели стабильных идентификаторов, а `tasks` не хранила запрещённые действия и связанные ADR.

### Решение
1. Добавлена миграция `migrations/002_growth_g1.sql` (расширение `tasks`: `forbidden_actions_json`, `linked_decisions_json`, `approved_revision_id`, `latest_revision_id`, `max_corrections`, `correction_count`; `task_executions`: `revision_id`, `patch_sha256`; `projects`: `checks_json`; таблица `task_reviews` для G1.2).
2. `internal/tasks` нормализует требования (`REQ-XX`) и критерии приёмки (`AC-XX`) при сохранении черновика, включает `ForbiddenActions` и `LinkedDecisions` в `spec_hash` и сбрасывает `approved_revision_id` при изменении постановки.
3. Адаптирован паттерн `TALOS` (`AVP-Dev/talos`, commit `e08b8192ce094a39531daa2447014c2609af459d`, `src/revision.rs`): `internal/git/revision.go` строит канонический `RevisionSnapshot` (`--binary --no-ext-diff --no-renames` + отсортированные `--no-index` diff untracked-файлов, `PatchSHA256`, `RevisionID = sha256(manifest)`), с fail-closed остановкой (`ErrPatchTooLarge`) при превышении лимита захвата.
4. `PublishTask` в `internal/execution` повторно снимает `RevisionSnapshot` перед коммитом/push и отклоняет публикацию (`ErrRevisionMismatch`), если live-ревизия не совпадает с верифицированной/одобренной.

### Последствия
(+) Исключена гонка/подмена worktree между проверкой и публикацией (TOCTOU).  
(+) Требования и критерии приёмки адресуются стабильными ID (`REQ-01`, `AC-01`) без отдельной внешней базы знаний.  
(-) Очень крупные диффы свыше лимита (`2 MiB` по умолчанию) требуют разбиения задачи или изменения лимита, а не молчаливого усечения.

---

## ADR-008: Изолированные проектные проверки (Allowlist) и Structured Review Contract для Critic (G1.2)

**Дата:** 2026-11-28  
**Статус:** Принято

### Контекст
Обычный exit code `0` CLI-агента и проверка области изменений недостаточны: необходимы запуск детерминированных проверок проекта (сборка, тесты, линтеры) внутри sandbox без секретов AKES и независимая проверка результата через AKES Critic по строгому контракту.

### Решение
1. В `internal/projects/checks.go` введён белый список разрешённых инструментов (`AllowedCheckTools`: `go`, `cargo`, `npm`, `pnpm`, `bun`, `yarn`, `npx`, `node`, `python3`, `pytest`, `ruff`, `make`, `cmake`, `ctest`, `mvn`, `gradle`, `dotnet`, `true`, `false`) без shell-интерпретаторов, с проверкой относительного `working_dir` внутри worktree.
2. `internal/execution/checks.go` (адаптировано из TALOS `e08b8192ce094a39531daa2447014c2609af459d`, `src/checks.rs`) запускает проверки через `security.WrapCommand` (без сети и без секретов окружения, с `Setpgid` и SHA-256 хэшированием stdout/stderr); падение любой обязательной проверки блокирует завершение задачи.
3. Адаптирован Structured Review Contract из TALOS (`docs/critic-review-contract.md`, `src/review.rs`): пакет `internal/review` валидирует строгий JSON (`DisallowUnknownFields`), точное совпадение `task_id`/`spec_hash`/`revision_id`, покрытие всех обязательных `REQ-XX`/`AC-XX`, относительность путей, перенос вне-скоупных замечаний в `backlog_notes`, и запрет `approve` при провале детерминированных проверок или наличии `blocker`/`major`.
4. Critic запускается в отдельном чистом контексте `llm.Manager`, сохраняет ревью в `task_reviews` (просмотр в UI: `/tasks/{id}/review`), а `Runner` повторно сверяет live `RevisionID` после завершения ревью перед тем, как зафиксировать `approved_revision_id` и `PublishTask`.

### Последствия
(+) Недостоверный JSON критика, устаревший `revision_id` или падение тестов не могут привести к ложному `approve`.  
(+) Независимый LLM-контекст и неизменяемое хранение ревью отвязывают приёмку от заявлений исполнителя.  
(-) При отсутствии настроенного LLM API ключа шаг `project_critic` фиксируется как `Ran=false, Passed=false` с требованием ручной проверки, без имитации автоматического ревью.

---

## ADR-009: Цикл корректировок, Autonomy Budget, защита от стагнации и смена исполнителя (G1.3)

**Дата:** 2026-11-28  
**Статус:** Принято

### Контекст
При отклонении результата Critic (`request_changes`) или падении проверяемых требований системе требовался управляемый автоматический цикл исправлений с жёсткими потолками и защитой от зацикливания, а также возможность переключить исполнителя без потери прогресса и без искажения требований.

### Решение
1. В FSM задач (`internal/tasks/service.go`) разрешён переход `verifying -> running` для очередного корректирующего цикла (и `verifying -> cancelled`). `AssignedAgent` исключён из `spec_hash`, чтобы замена исполнителя (`SwitchExecutor` / `POST /tasks/{id}/switch-executor` / `task.switch_executor`) сохраняла `SpecHash`, `worktree`, `RevisionID` и бюджет корректировок, требуя повторного подтверждения запуска пользователем.
2. Реализованы `AutonomyBudget` (`max_corrections` по умолчанию `3`, `max_llm_calls`, `max_tokens`, таймаут длительности) и `StagnationTracker` (`internal/execution/stagnation.go`), адаптированные из `pair-mailbox` (`bea6f30`, `budget.py`) и `TALOS` (`e08b819`, `revision.rs`): обнаружение неизменившегося `patch_sha256`, осцилляций `A -> B -> A` и повторяющихся замечаний Critic с переводом задачи в `blocked`.
3. Добавлен `buildCorrectionPrompt`, передающий исполнителю только минимально необходимый контекст (спецификация, текущая ревизия, упавшие проверки и открытые замечания Critic) без истории личного чата и секретов AKES.
4. В `Runner` добавлена блокировка одного активного Writer (`acquireWriterLock` по `wsDir`) и восстановление истории корректировок/ревью после перезапуска (`RecoverInterrupted` + последующее возобновление). Инструменты `task.status` и `task.result` возвращают также список неизменяемых ревью без мутации задачи.

### Последствия
(+) Исключены бесконечные циклы, гонка двух Writer в одном worktree и осцилляция патчей.  
(+) При аварии или смене исполнителя (включая дальнейшее переключение Native <-> CLI в G2) не теряются diff, открытые замечания и использованный бюджет.  
(-) Повторное выполнение той же ошибочной команды CLI без изменений немедленно останавливается как стагнация вместо повторной траты попыток.

---

## ADR-010: Изолированные инструменты записи/патчей/исполнения для рабочей области и разделение контекстов (G2.1)

**Дата:** 2026-11-28  
**Статус:** Принято

### Контекст
Для Native Coding Executor (G2) требуются операции изменения файлов и контролируемого запуска сборочных/тестовых команд, но без предоставления основному разговорному чату (Supervisor) и Critic прав на модификацию файлов или запуск произвольного shell.

### Решение
1. В `internal/tools/registry.go` добавлен метод `DefinitionsForAccess(...)`; разговорный Agent Loop (`internal/conversation/service.go`) ограничен только `AccessRead` и `AccessPrepare` и никогда не видит инструменты `AccessExecute`/`AccessPublish`/`AccessDestructive`.
2. В `internal/execution/toolbox.go` реализован изолированный `NewWorkspaceToolbox` с отдельной политикой `TaskPermissionPolicy` (требует актуального `EXECUTE`-одобрения, привязанного к `spec_hash`, и блокирует `PUBLISH`/`DESTRUCTIVE`).
3. Все файловые операции (`fs.create`, `fs.write`, `fs.apply_patch`, `fs.mkdir`, `fs.move`, `fs.delete`) жёстко ограничены `os.OpenRoot(realWS)`, проверкой `AllowedScope`, запретом `.git/` и чувствительных файлов (`IsSensitivePath`), лимитом размера (`512 KiB`) и проверкой оптимистичного хеша `expected_sha256` при перезаписи.
4. Запуск команд (`exec.run`, `exec.status`, `exec.cancel`) допускает только allowlist-утилиты (`AllowedExecTools`, без `sh`/`bash`/`curl`), запускается внутри `security.WrapCommand` с `Setpgid: true` и завершается по таймауту или отмене.

### Последствия
(+) Разговорный чат и Critic изолированы от мутаций рабочей области по конструкции.  
(+) Предотвращены TOCTOU-побеги через симлинки, обход `.git`, перезапись неожиданно изменённых файлов и произвольный shell.  
(-) Произвольные shell-пайплайны в `exec.run` недоступны; при необходимости сложных сценариев команды нужно явно добавлять в allowlist проекта или исполнять по шагам.

---

## ADR-011: Интеграция Native Coding Executor в единую архитектуру Runner (G2.2)

**Дата:** 2026-11-28  
**Статус:** Принято

### Контекст
AKES должен выполнять согласованные инженерные задачи полностью самостоятельно при отсутствии установленных внешних CLI (`codex`, `opencode`, `pi`, `omp`, `agy`), не создавая дублирующего движка задач, разрешений и верификации.

### Решение
1. В `internal/execution/native.go` реализован `runNativeAttempt` — встроенный цикл Native Writer поверх настроенного OpenAI-compatible `llm.Provider` (с обязательной проверкой `SupportsTools == true`), изолированного `WorkspaceToolbox` (`os.OpenRoot`, `AllowedScope`, `expected_sha256`, sandboxed `exec.run`) и компактного управления контекстом (`compactNativeMessages` без потери исходных требований и критериев приёмки).
2. `Runner.resolveExecutor` (`internal/execution/runner.go`) поддерживает явный выбор `"native"`, `Project.PreferredAgent`, настройку `ExecutionConfig.DefaultExecutor` (`auto`/`native`/CLI) и автоматический fallback на Native при режиме `auto`, если внешние CLI недоступны.
3. Native Executor разделяет тот же цикл `prepareWorkspace`, single-writer lock, `verifyWorkspace` (`RevisionSnapshot`, `RunProjectChecks`), `Critic`, `AutonomyBudget`, `StagnationTracker`, `SwitchExecutor` (`Native <-> External CLI`) и `PublishTask`.
4. В Web UI (`/agents`, `/tasks`, `/settings`) добавлено отображение статуса Native Coding Executor и выбор исполнителя по умолчанию (`akes.runtime.yaml`).

### Последствия
(+) AKES полностью самодостаточен для разработки и корректировки кода без внешних CLI-зависимостей.  
(+) Контексты Supervisor (чат), Native Writer и Critic строго изолированы по системным промптам и наборам инструментов.  
(-) Качество работы Native Executor зависит от выбранной LLM-модели и её поддержки tool calling.

---

## ADR-012: Зрелость CLI-адаптеров, JSON-события и идентификация процессов OS (G3)

**Дата:** 2026-11-28  
**Статус:** Принято

### Контекст
При исполнении внешних CLI-процессов нельзя полагаться на один PID (риск повторного использования PID после рестарта/перезагрузки ОС), а логи CLI требуют структурированного разбора событий (`session_id`, прогресс, ошибки авторизации/rate-limit) и честной матрицы подтверждённых возможностей.

### Решение
1. Добавлена миграция `migrations/003_growth_g3.sql` (`process_fingerprint`, `cli_session_id` на `task_executions`).
2. Адаптирован модуль `process_identity` из `TALOS` (`AVP-Dev/talos`, `e08b819`, `src/process_identity.rs`): `internal/security/process_identity*.go` снимает платформенный fingerprint (`/proc/sys/kernel/random/boot_id` + `/proc/<pid>/stat` на Linux; `kern.bootsessionuuid` + `ps` на macOS) и проверяет его перед завершением процесса.
3. Усилен `BuildCleanEnv` (на базе `pair-mailbox/docs/THREAT_MODEL.md`): принудительно блокируются опасные переменные загрузчика/интерпретаторов (`LD_PRELOAD`, `DYLD_INSERT_LIBRARIES`, `PYTHONPATH`, `NODE_OPTIONS`, `BASH_ENV`, `GOFLAGS` и др.).
4. В `internal/agents`: добавлен `ClaudeAdapter` (`claude -p --output-format json --permission-mode acceptEdits`, `--resume`), структурированный парсер JSONL/auth/rate-limit `ParseStructuredLine` (`events.go`) с записью в `task_events` и `cli_session_id`, а также `VerificationMatrix` (`Detected`/`VersionVerified`/`CapabilitiesVerified`/`MockTested`/`LiveTested`/`PlatformVerified`) в `/agents`, не допускающая отметки `LiveTested=true` без реальной сессии.

### Последствия
(+) Исключено ошибочное завершение чужого процесса при reuse PID и инъекции через loader env vars.  
(+) Матрица `/agents` чётко разделяет подтверждённую mock-проверку и неподтверждённый live CLI прогон.  
(-) Живые платные прогоны `codex`/`claude`/`opencode`/`pi`/`omp`/`agy` по-прежнему требуют наличия установленных CLI и авторизации оператора.

---

## ADR-013: Усиленный Batch ASR, RU/EN технический словарь и безопасная нормализация (G4a)

**Дата:** 2026-11-28  
**Статус:** Принято

### Контекст
Голосовой ввод на мобильных браузерах (iOS Safari MP4/AAC, Android/Desktop WebM/Opus) требует серверной валидации контейнера/размера, контекстных RU/EN подсказок без утечки секретов и чёткого разделения `raw_text` и опциональной нормализации, не искажающей числа, отрицания и идентификаторы.

### Решение
1. Адаптированы промпты и правила форматирования из `NYX Vox` (`AVP-Dev/nyx-vox`, `8665230`, `src-tauri/src/prompts.rs`): `internal/speech/prompts.go` формирует санированный RU/EN `BuildTechnicalASRPrompt` (базовые IT-термины + публичное имя/ветки проекта, с фильтрацией секретов и лимитом 600 символов).
2. `OpenAIASR.TranscribeWithOptions` (`internal/speech/asr.go`) проверяет пустые и >25 MiB записи, белый список расширений (`.webm`, `.ogg`, `.opus`, `.mp4`, `.m4a`, `.mp3`, `.wav`, `.flac`, `.aac`), добавляет `prompt` и повторяет временные сбои (`429`, `5xx`) с проверкой `ctx.Done()`.
3. `NormalizeTranscript` возвращает два поля (`RawText` и `NormalizedText`) и проверяет детерминированными инвариантами (`preservesTranscriptInvariants`), что числа и отрицания (`не`, `нет`, `not`, `never` и т.д.) не потеряны и модель не ответила диалогом вместо транскрибации — при нарушении или недоступности LLM возвращается `RawText` (`FormattingFallback=true`).
4. `web/static/app.js` подбирает кодек через `MediaRecorder.isTypeSupported`, ограничивает запись 5 минутами, поддерживает `AbortController` и сохраняет аудио при ошибке для `Retry ASR`.

### Последствия
(+) Исключены незаметная подмена чисел/отрицаний LLM-форматтером и сбои WebM-only на Safari/iOS.  
(-) Потоковый VAD/Whisper ASR (`G4b`) остаётся отложенным и не эмулируется поверх batch API.
