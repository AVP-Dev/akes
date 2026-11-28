# Провайдеры LLM и ASR (v0.1.0)

## LLM Provider Manager (`internal/llm/`)

AKES использует единый интерфейс `llm.Provider` с OpenAI-compatible HTTP/SSE адаптером (`OpenAIClient`).

Поддерживаются три независимых профиля:
- `llm.chat` — основной диалог и цикл инструментов. По умолчанию настроен на NVIDIA NIM (`https://integrate.api.nvidia.com/v1`, ключ в `NVIDIA_API_KEY`, модель `meta/llama-3.3-70b-instruct`).
- `llm.vision` — опциональный профиль для анализа изображений (`supports_vision: true`). Если `chat`-модель не поддерживает изображения и `vision`-профиль не настроен, система возвращает явную ошибку `ErrVisionUnsupported`, не имитируя анализ текста.
- `llm.memory` — опциональная лёгкая модель для извлечения кандидатов памяти и суммаризации (по умолчанию используется `chat`).

**Ограничения и устойчивость:**
- Ограниченные повторы (до 3 попыток) при HTTP `429` (с учётом заголовка `Retry-After`) и `5xx`.
- Флаг `allow_paid_auto_fallback: false` по умолчанию: автоматического переключения на платного провайдера нет.

## ASR Provider (`internal/speech/`)

Голосовой ввод настраивается отдельно от основной LLM через OpenAI-compatible `POST /audio/transcriptions` (например, OpenAI Whisper, Groq Whisper или self-hosted Whisper endpoint).

*Примечание:* облачный каталог NVIDIA NIM (`integrate.api.nvidia.com`) не предоставляет единый drop-in REST `/v1/audio/transcriptions` для произвольных браузерных WebM/Ogg-файлов, поэтому в AKES ASR выделен в отдельный независимый провайдер (`asr.base_url`, `asr.api_key_env`, `asr.model_id`).
Распознанный голос всегда попадает сначала в поле ввода для проверки пользователем и не считается подтверждением опасных операций.
