# G8 — Capabilities Pipeline & Provider Presets

## G7 Audit and Implementation Order

| Stage | Reusable Components | Changes and Acceptance |
| --- | --- | --- |
| 1. Settings and Transport | Personal connections, Vault, role profiles, SQLite `user_settings`, budget reservation, SSRF client, Settings, and Onboarding | `internal/app/capability_handlers.go`, `internal/capabilities/settings.go`, versioned JSON, and `internal/providerhttp`. Explicit opt-in, user isolation, edit persistence, shared NVIDIA rate limiting, and wait cancellation. |
| 2. Attachments | `attachments.Store`, G7 ASR, OpenAI-compatible Chat adapter, Context Builder | `internal/attachments/extract.go`, `internal/capabilities/parse.go`, `internal/conversation/service.go`. Local extraction first, then assigned executor, single fixed primary model per request. |
| 3. Tools and History | Registry, server-side tool authorization, SSE, conversation history, Audit, Usage | `internal/capabilities/turn.go`, migration 009, localized forms and statuses. Cache, re-analysis, cleanup of linked results, real model ID verification, limits, and tool visibility control. |
| 4. Additional Operations | Chat completions and existing ASR normalization | Translation integration for an explicit task and an independent normalization slot. Memory continues using FTS5. Introducing a vector index, reranker, and speech synthesis requires a separate application scenario. |

Before G8, image analysis could replace the final response provider, and hiding a tool did not restrict its execution in the conversation loop. G8 locks the allowed tool definitions per request, validates calls against them, and passes extracted data to the primary model. ADR-016 describes settings migration and compatibility boundaries.

## Settings

1. Add a personal connection in **Models and Providers**. Set the primary model separately in the conversation profile.
2. After saving the NVIDIA key, select **Use NVIDIA Free Pipeline** in Settings or in step 3 of Onboarding. Checks send only generated data, consume quota, and are subject to personal budgets. An active slot requires a successful response in its expected format. Connections marked Paid are excluded from the preset.
3. In the **Capabilities Pipeline** card, select the connection and exact model ID for the desired slot. To change the model, use **Save and check**. Manually configured assignments may belong to different providers. Compatibility is verified at the slot level, so the same model ID can be used in multiple slots if each passes verification. The revision field distinguishes cache entries when a model is updated behind an unchanged model ID.
4. **Enabled** controls the entire pipeline. **Enable by default in chats** sets the inherited mode. The toggle in chat changes the next request. The global switch takes precedence and preserves assignments and history. **Web Search** separately controls conversation web tools.
5. **Reset slot** restores the recommendation or existing G7 assignment. **Reset entire profile** re-checks the catalog, restores recommendations, and clears manual G8 settings. Updating the preset version via a separate action preserves manual settings. Slots linked to a disabled or deleted connection require selecting an available connection. When manually selecting a paid provider, its rates and configured budgets apply.

For existing users, explicit G7 assignments for `vision`, `asr`, and `text_norm` remain manual. Automatic use requires global opt-in and adapter verification. Previously available explicitly triggered voice input works via the G7 ASR profile. Regular non-project chat without tools calls only the primary model. History fits within the context window using the local context builder. G7 memory and summary processing is preserved for project conversations with an explicitly assigned `memory` role.

When the Decision Service marks a request as requiring current web information, AKES runs `web.search` on the server when the user's Web Search setting permits it and supplies the results to the primary model as untrusted evidence. This works even when the selected model does not support tool calling. There is no keyword-based override when the Decision Service misses a request. An explicit positive web-search route retains `web.search`/`web.fetch` despite a negative general `tool_required` hint. When no positive tool route is available and the general hint says no tool is needed, AKES omits tool schemas to conserve prompt budget. Tool-capable models receive a general instruction to verify changing external facts and cite retrieved sources when web search is available. A model response with no visible text is retried once without streaming; if it is still empty, the user sees an explicit fallback instead of a blank bubble. The browser uses the terminal event's server content as the authoritative response, so missed stream deltas do not leave a truncated final bubble. Slow Decision Service startup is surfaced as a routing status. If the SSE connection drops, the chat shows a visible interruption state and syncs persisted/live conversation state so the response can recover or the user sees that the stream ended.

**Local-only mode** requires an admin-approved local chat connection and blocks public connections for auxiliary slots, web tools, remote processing, and background memory extraction for the conversation. The mode applies to chat, attachment processing, and personal voice input. Separate operations in the tasks section and connection management retain their own policies. Local processing still extracts text. In normal mode, chat sends selected excerpts to the primary model, while enabled specialized slots may receive the original file, page, or frame.

## NVIDIA Free v1

Public contracts were verified on 2026-11-29. The **Free Endpoint** status refers to the NVIDIA catalog. Individual availability, terms, and limits are subject to change. The checks below are split into documentation verification and execution with a key.

| Operation | Contract | Decision |
| --- | --- | --- |
| Vision | `nvidia/nemotron-3-nano-omni-30b-a3b-reasoning`, `POST https://integrate.api.nvidia.com/v1/chat/completions`, `image_url` with data URI. [API reference](https://build.nvidia.com/nvidia/nemotron-3-nano-omni-30b-a3b-reasoning/apireference) | v1 recommendation. Verified with a separate call. |
| Parse | `nvidia/nemotron-3.5-parse`, `POST https://ai.api.nvidia.com/v1/retrieval/nvidia/nemotron-3.5-parse/parse`, single PNG/JPEG in multipart `document`, JSON `options`, `content` response. Catalog specifies a 100 MiB limit. [API reference](https://build.nvidia.com/nvidia/nemotron-3.5-parse/apireference) | v1 recommendation. Scanned PDFs are rendered locally per page. Compatible self-hosted Parse uses `<base_url>/parse`. |
| Translation | `nvidia/riva-translate-4b-instruct-v2`, same Chat Completions endpoint. 37 languages declared, including English and Russian. [API reference](https://build.nvidia.com/nvidia/riva-translate-4b-instruct-v2/apireference) | v1 recommendation for `translate_text`. |
| ASR | For example, Nemotron ASR Streaming is documented with gRPC and English language support. [Try API](https://build.nvidia.com/nvidia/nemotron-asr-streaming/api) | Slot is available via a manually verified OpenAI-compatible `/audio/transcriptions` connection. The preset does not assign ASR. |
| Embeddings | The catalog offers Nemotron 3.5 Embed 1B. [Nemotron Catalog](https://build.nvidia.com/models?q=Nemotron) | No active assignment. Existing memory works with FTS5. |
| Reranking | `nvidia/nemotron-3.5-rerank-8b`, model route `/v1/retrieval/nvidia/nemotron-3.5-rerank-8b/reranking`. [Model card](https://build.nvidia.com/nvidia/nemotron-3_5-rerank-8b/modelcard) | No active assignment without a separate reranking scenario. |
| TTS | The catalog includes Magpie with a separate synthesis format. [NVIDIA Speech](https://build.nvidia.com/explore/speech) | No active assignment without a user playback path. |

15 RPM is an observation from the task specification. Configure the actual limit in the server-side `akes.yaml` and restart AKES:

```yaml
llm:
  nvidia_rpm: 12
  nvidia_concurrency: 1
```

These are parameters of a single per-process limiter. Requests to recognized NVIDIA Catalog and Cloud Functions hosts sharing the same bearer credential use a shared queue, including different connections with the same key. RPM sets the interval between starts, and concurrency counts in-flight streams until the response body is closed. The queue is bounded to 32 waiting requests. Already waiting interactive operations take priority over background memory extraction. HTTP 429 pauses dispatch across the entire credential from the time the Retry-After header is received; both seconds and HTTP-date are supported. Each retry reserves budget. Multiple processes have separate queues.

## Files and Results

TXT, Markdown, source files, CSV, JSON, and XML are read locally. DOCX/XLSX are supported with limits on ZIP contents and extraction volume. PDF requires Poppler `pdfinfo` and `pdftotext`. Scan OCR also requires `pdftoppm`. Video requires `ffprobe` and `ffmpeg` with the `fd:` protocol. Utilities are launched without a shell and without key environment variables. MP4/WebM are read via a temporarily opened file descriptor that supports seeking by timestamp. `analyze_video` accepts `timestamp_seconds` and passes Vision a single frame at or immediately after that timestamp. The result includes the requested timestamp and the `single_video_frame` marker. The automatic path receives metadata only.

PDF preview requests the first four pages and may use OCR for one sheet. Both the model and cache store total page count, requested and processed pages, OCR pages, text-layer extraction completeness, and a text truncation flag. `parse_document` accepts any existing page number. Local access to a PDF page remains available when the pipeline is disabled, while OCR obeys slot settings. Context and results are size-bounded. For each attachment, SQLite stores up to 16 results per operation per conversation. The key includes the source SHA-256, operation type, connection, adapter, model, revision, parameters, and question where applicable. Historical extraction can be reused without calling the provider. Deleting a conversation deletes associated results, and deleting messages deletes results for attachments no longer referenced in the conversation. Originals use existing attachment deduplication and are retained independently of results.

Excerpts sent to models are marked as untrusted data. Only user attachments from the conversation are accessible to tools. Audit records the operation, model, connection, cache hit, duration, number of HTTP attempts, and rate-limit wait time without private data. Usage records responses and errors, and token consumption based on provider-reported information. Operation progress is streamed to the UI via SSE.

## Verification

Scenarios, evidence levels, and remaining production readiness conditions are documented in the [G8 target audit](g8-readiness-audit.md).
