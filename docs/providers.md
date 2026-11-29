# Провайдеры LLM, локальные модели, подписки и ASR (G7)

## Архитектура подключений (`internal/providers/`)

AKES разделяет:
- **Пресеты провайдеров** (`cloud_api`: NVIDIA NIM, OpenAI, Gemini, DeepSeek, Qwen, GLM, Kimi/Moonshot, MiniMax, Custom; `local`: Ollama, LM Studio, llama.cpp, Custom Local).
- **Персональные подключения** (`provider_connections`, принадлежащие `user_id`): одно пользовательское подключение хранит `base_url`, `model_id`, таймауты, политику локальной сети, проверенные возможности (`capabilities_json`) и ссылку на секрет (`env:<VAR>` или `vault:<cred_id>`).
- **Профили ролей** (`role_profiles`): независимое назначение подключений и моделей для `conversation`, `supervisor`, `writer`, `critic`, `memory`, `vision`, `asr`, `text_norm`, `executor` с иерархией переопределений `Task -> Conversation -> Project -> User defaults`.

**Чистая установка:** по умолчанию не активируется ни один провайдер (включая NVIDIA NIM) и не требуется `NVIDIA_API_KEY` для запуска. Существующие single-user конфигурации мигрируются автоматически и идемпотентно для первого администратора.

## Локальные модели и SSRF-политика (`internal/security/ssrf.go`)

- Для `cloud_api` блокируются приватные/loopback адреса и plain HTTP.
- Для `local` подключений явно разрешается приватная/LAN/WireGuard адресация в пределах политики, но cloud metadata endpoints (`169.254.169.254`, `169.254.170.2`, `fd00:ec2::254`, `metadata.google.internal`) заблокированы безусловно.
- На уровне TCP dial проверяется фактически разрешённый IP (защита от DNS rebinding), а при cross-origin редиректах заголовки `Authorization` / `X-API-Key` удаляются.

## Подписки (`internal/providers/subscriptions.go`)

- Потребительские подписки (`ChatGPT/Codex`, `Claude Code`) поддерживаются только как **External Writer CLI** через официальную авторизацию в изолированном `cli_home/<user_id>` (если установлен официальный CLI). Они не выдаются за универсальный OpenAI-compatible API.
- `Google AI Pro`, `Kimi` и `GLM` web-подписки помечены как не предоставляющие серверный API (`api_separate` — требуется отдельный API-ключ соответствующего провайдера).

## ASR и Vision (`internal/speech/`, `internal/app/providers_handlers.go`)

- Профили `asr`, `text_norm` и `vision` настраиваются независимо. Отключение одного профиля не ломает другие.
- При недоступности `text_norm` возвращается `RawText` (`FormattingFallback=true`).
- Изображения никогда не отправляются модели с `Capabilities.Vision == unsupported` (`ErrVisionUnsupported`).

## G8 — Capabilities Pipeline

Инструкция по пресету NVIDIA Free, назначениям слотов, ограничениям и локальному режиму находится в [документации G8](capabilities-pipeline.md).
