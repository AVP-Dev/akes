# Targeted G8 Readiness Audit

Audit date 2026-11-29. Scope is limited to the accepted G8, including fixes before stage closure.

| Check | Result and Evidence |
| --- | --- |
| 1. Single primary model request | Verified by local mock HTTP test `TestG8PlainChatAndToolPolicyMatrix`, including long history and explicit Memory assignment. Plain non-project chat uses a single successful call. Context is compacted via local selection. An explicitly assigned memory model continues to serve G7 project conversations. |
| 2. Vision and re-analysis | Two local mock HTTP endpoints in `TestPipelineUsesSeparateModelsCachesAndKeepsSnapshot`. Vision completes first, and chat receives text. Tool Calling triggers re-analysis. Switching the primary model during Vision takes effect on the next request. The legacy chat-switching-to-Vision branch has been removed. |
| 3. Multi-page PDF | Real Poppler 26.11.0 `pdfinfo`, `pdftotext`, and `pdftoppm`. `TestPDFCoverageAndPageBeyondPreview` verifies 16 pages, partial preview, pages 15 and 16 individually, out-of-range handling, completeness of a short PDF, and the truncation flag in context. Rasterization is real; the OCR response is mocked. |
| 4. Video | Real FFmpeg/FFprobe 8.1.2. `TestVideoTimestampAndFrameCache` shows distinct frames at 0 and 1.25 s of a regular MP4, confirms first-step metadata, and verifies the timestamp in the tool result. Vision is mocked. |
| 5. Cache | Repeated question, new question via Tool Calling, PDF and video cache hits, and invalidation on model ID, version, limit, and timestamp changes. Uses real SQLite, test attachments, and mocked specialized calls. |
| 6. NVIDIA Rate Limiter | Transport tests with fake HTTP responses confirm a shared key across hosts, separate keys, cancellation, streaming slot holding, 429 with Retry-After in seconds and HTTP-date, interactive queue priority, retry reservation, configurable RPM, and concurrency. The limiter is installed in a single shared HTTP transport. |
| 7. Capability checks | Creating a conversation and issuing GET on Settings, Onboarding, and the chat page make no requests to the mock provider. Reading settings and initial list loading use local data. Capability checks are triggered by an explicit action. |
| 8. Mode matrix | Pipeline and Web Search enabled, Web Search disabled, Pipeline disabled with independent Web Search, Local-only, primary model from another provider with NVIDIA slot assignment, and manual reassignment. Verified via mock HTTP and actual tool definitions in the request. In local-only mode, a remote primary model is rejected before any network call. |
| 9. Chat model list | Verified server-side markup, local GET of the list, and explicit refresh of the mock catalog. Slot assignments and recognizable specialized IDs are excluded from automatic suggestions. An already explicitly selected primary model remains available. |
| 10. Statuses | Settings rendering is verified with active, unverified, disabled, and unavailable assignments. Verified slots separately report a disabled Pipeline and the per-conversation opt-in mode. |
| 11. G7 architecture | Preserved provider connection/Vault, usage reservations, SSRF client, registry, SSE, history, and SQLite. Removed the legacy model-switching branch for attachments. Migration 010 adds coverage JSON to the existing cache. |
| 12. Acceptance | Model responses, NVIDIA catalog, tool calls, and 429 responses are verified with mock tests. Local utilities, SQLite, server rendering, authorization, CSRF, and the model HTTP loop are verified with executable tests. The final Acceptance Gate passed 7 out of 7 required checks, including go vet, tests, race detector, secret scan, and Linux amd64/arm64 builds. See [state log](state.md). |

## API-Key and Server-Side Checks

- A personal NVIDIA API key is required to verify actual availability and terms for Vision, Parse, and Translation. For end-to-end verification, use a chat model from another provider, enable NVIDIA Free, process an image and a scan, then re-analyze via tool call. Account limits and the Retry-After returned in a real response are verified separately from mocks.
- On the target server, verify that Poppler and FFmpeg with the `fd:` protocol are accessible to the process user. Run a short smoke test with a PDF containing text and a scan, a video with timestamp selection, and a restart while preserving settings. Cross-compilation verifies Linux builds; the server environment is verified separately.
- Embeddings, vector memory, Reranking, TTS, and additional models remain out of scope.
