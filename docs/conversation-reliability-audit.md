# Conversation Reliability, Accuracy, and Control UX Audit

## Executive summary

This audit follows the user-visible conversation path through chat controls, routing, provider streaming, fallback, persistence, SSE replay, frontend rendering, and usage telemetry. It is not a full security or whole-repository audit.

The supplied transcripts show repeated timeouts/truncated replies, a raw tool-call fragment, unsupported claims about current models and prices, a blank answer, and a file action whose execution is asserted without visible evidence in the transcript. Source review confirms several architectural defects that can produce or conceal these symptoms. In particular, text-format tool markup can be emitted before final cleanup; a stream failure after the first token is intentionally terminal; fallback telemetry lies about the actual model; and the browser removes an empty terminal answer instead of showing an explicit failure.

A remediation pass has now fixed several confirmed defects: generic text tool envelopes are withheld before live rendering; terminal SSE content is authoritative over locally accumulated deltas; empty terminal responses remain visible; fallback responses retain their actual model ID; keyword-based web/recall/script routing triggers were removed; explicit positive web, recall, and action routes retain their relevant tools, while a negative `tool_required` hint with no positive route omits schemas to bound prompt cost; and reported cached/reasoning token categories are mapped where the provider supplies them. Structured, prompt-free stream timing diagnostics were added. Remaining gated or unverified items are listed below. The focused Go suites and frontend suite passed after the changes; these results do not prove model factuality or live-provider behavior.

## Scope and evidence boundaries

Reviewed:

- Chat tool/mode controls: `web/templates/chat.html`, `web/templates/admin.html`.
- Browser live-turn/SSE rendering and recovery: `web/static/app.js`.
- Conversation routing, web-search decisions, retry and persistence: `internal/conversation/service.go`.
- OpenAI-compatible streaming and tool-call recovery: `internal/llm/openai.go`.
- Provider fallback and usage metering: `internal/llm/fallback.go`, `internal/llm/manager.go`, `internal/llm/types.go`.
- SSE event buffering/replay: `internal/conversation/service.go`, `internal/app/routes.go`.
- Focused tests in `internal/llm`, `internal/conversation`, `internal/app`, and `tests/frontend_test.js`.

The transcript alone does not provide request IDs, provider logs, exact timestamps per turn, raw HTTP response metadata, or a record of the approval-card event. Therefore, findings below distinguish confirmed code defects from observed transcript failures and unverified attribution.

## Findings

### CR-01 — Internal tool-call syntax can leak into the live answer

**Severity:** High · **Status:** Fixed; regression test added.

`parseSSEStream` emits content deltas while parsing the provider stream (`internal/llm/openai.go`). The live suppressor recognizes DeepSeek-style DSML markers, but generic `<|tool_call|>…` markup is only stripped/recovered during final response processing. By then the delta may already have reached the browser. The transcript contains a literal `<tool_call>…web_search…` fragment.

Existing tests cover DSML suppression/recovery and some non-stream cleanup, but do not assert that generic leaked tool syntax is never emitted to the live callback.

**Change:** Added a streaming filter for the generic `<tool_call>…</tool_call>` envelope as well as final-content stripping. The filter only withholds text; it never converts untrusted textual markup into an executable tool call. Added a fragmented-stream regression test. Provider-native structured tool calls remain the only execution path.

**Remaining:** Provider-specific DSML recovery remains in the OpenAI-compatible adapter and should eventually be isolated behind explicit adapter capabilities, rather than expanded with model-name special cases.

### CR-02 — Mid-stream provider failures are deliberately returned as partial answers

**Severity:** High · **Status:** Partial answer behavior confirmed; existing manual retry retained.

`internal/llm/openai.go` retries stream setup only before content has been emitted. `FallbackProvider.Stream` refuses to switch provider after any delta, to avoid mixing two generations. `internal/conversation/service.go` then stores the partial text with an interruption notice and finishes the turn (`done`, `Partial=true`); it does not resume or transparently regenerate the missing answer. `internal/llm/fallback_test.go` explicitly requires that fallback not run after a partial delta, and `internal/conversation/loop_test.go` tests preserving the partial answer.

This policy avoids mixing providers mid-sentence but leaves the user with an incomplete response. A generic retry action is attached to completed assistant messages, including partial ones; automatic continuation is intentionally not added because it can duplicate paid generation and mix inconsistent context. The transcript does not show whether the user had a usable retry action.

**Recommendation:** Keep provider switching out of an already-visible stream. Make the interrupted state durable and actionable: preserve the partial answer, clearly expose retry/continue, bind the retry to the same user turn, and prevent duplicate or conflicting final answers. Test the whole browser→SSE→storage→retry path, including a disconnect after partial content.

### CR-03 — An empty terminal event can make the answer disappear from the UI

**Severity:** High · **Status:** Fixed; localized empty-response rendering and frontend regression assertion added.

In `web/static/app.js`, the `done` handler selects accumulated deltas or `ev.content`. If neither produces visible answer text, it removes the assistant message element and closes the stream. That turns a server-side empty completion into an apparent unanswered user message rather than an explicit error/retry state.

The server has fallback text for some empty model responses (`internal/conversation/service.go`), but the frontend behavior is still unsafe if an empty terminal event reaches it or event/replay state omits the fallback.

**Recommendation:** A terminal turn must never silently erase its visible assistant status. Render an explicit localized failure/empty-response state with retry, while retaining message/run identity and syncing persisted state. Add executable frontend tests with synthetic empty `done`, `error`, `idle`, partial and replayed SSE events; source-string checks are insufficient.

### CR-04 — Fallback responses are attributed to the wrong model

**Severity:** High for transparency; **Status:** Fixed for response/history model attribution; regression expectations updated.

`internal/llm/fallback.go` previously overwrote `resp.Model` with the configured primary model after a fallback provider served the request. `internal/llm/manager.go` meters each candidate through its own metadata wrapper, so the per-attempt usage record can retain the actual fallback model; the returned response and persisted assistant message were the misleading parts. The implementation now preserves the actual response model and fills it from the winning provider profile only when the upstream response omits it. Regression tests now assert the actual fallback model.

This makes chat/history/diagnostic attribution misleading and prevents a user from understanding which model generated the visible answer. Do not infer from this finding that all usage-ledger model attribution is wrong; that path is candidate-specific.

**Recommendation:** Track configured route and actual attempt/provider/model as distinct fields. Preserve the actual winner in the response and assistant message; keep per-attempt usage records linked to that winner and expose the fallback reason. Show a fallback notice when it changes the responder.

### CR-05 — Current-information and task routing relies on hard-coded phrase lists

**Severity:** High for answer correctness; **Status:** Keyword trigger lists removed; provider-router coverage remains dependent on configured structured Decision Service and/or model tool calling.

The implementation used fixed multilingual substring lists in `requiresCurrentWebSearch`, `responseClaimsNoWebAccess`, `looksLikeScriptOrFileRequest`, and `looksLikeRecallTrigger`. These have been removed. The conversation now uses the structured Decision Service result for server-side pre-search; an explicit positive web route retains web tools even alongside a general `tool_required=false` hint. A negative `tool_required` hint without a positive route omits tool schemas to avoid consuming prompt budget on unrelated tools. Structured action/file/recall routes retain their corresponding tools. The prompt receives a general evidence/citation instruction when web search is available. Tests cover both the no-route case and explicit structured web-search routing.

**Remaining limitation:** When the model cannot call tools and the Decision Service does not mark web search required, AKES cannot safely infer a search from keywords; no hard-coded fallback trigger remains. The Decision Service's quality is not a guarantee of correct current-fact routing. The supplied transcript does not establish which route ran.

**Recommendation:** Improve the structured router from evidence/benchmark results and expose its decision/reason. Require users/model outputs to distinguish retrieved facts from inference. Do not restore keyword lists as a fallback.

### CR-06 — Natural-language model output is allowed to present unsupported prices/models as facts

**Severity:** High for trust; **Status:** Transcript-observed failure; enforcement gap identified, precise runtime cause unverified.

The responses assert future-dated releases, unsupported model IDs/prices, hypothetical cached-token splits, and precise cost estimates from an aggregate token count without demonstrated provider usage or verified sources. The flow may provide web results to the model, but there is no evidence in this path that factual price/model claims are validated against those sources before presentation. The answer even exposes a raw tool-call fragment where the requested search should have been an internal operation.

**Change:** The response prompt now asks for retrieved source citations when web search is available; actual fallback model identity is preserved, and standard reported cache/reasoning token fields are normalized.

**Remaining:** No server-side pricing/factuality verifier guarantees the model obeys this instruction. Unsupported releases/prices and cost estimates from aggregate totals remain possible. A robust fix needs a trusted source-backed pricing/usage presentation path; the current Decision Service response-verification profile is advisory and not reliable enough to authorize factual claims. Do not claim this finding is fully resolved.

### CR-07 — Token telemetry cannot currently support the requested cache-aware breakdown

**Severity:** Medium · **Status:** Partial fix; cache/reasoning fields mapped, missing-vs-zero remains unrepresented.

`internal/llm/types.go` now contains cached and reasoning token categories; the OpenAI-compatible adapter maps standard `prompt_tokens_details.cached_tokens` and `completion_tokens_details.reasoning_tokens`, and the usage hook stores these values. However, the existing schema has no flag distinguishing “provider reported zero” from “provider did not report this field.” Provider-specific usage formats may also expose different fields. Do not interpret an absent field as proof there were no cache hits.

**Remaining:** Distinguishing reported zero from unavailable requires a usage-contract/storage migration and corresponding API/UI changes. This is a Confirmation-Gate schema/API change and is not included without separate approval. Continue to treat cost/cache details as unknown when the provider did not report them.

### CR-08 — Runtime autonomy mode is global/admin-only, not a quick chat/session control

**Severity:** Product blocker for the requested workflow · **Status:** Confirmed UI/code scope.

`web/templates/admin.html` exposes global `policy_mode`, trusted roots and denied roots. `web/templates/chat.html` exposes Web/Host tool toggles, not a per-chat autonomy mode. Existing path grants can be scoped to a conversation/execution scope, and actions can show approval cards, but the reviewed UI does not offer a clear quick selector for session-level safe/autonomous behavior. Therefore the user must not be expected to navigate Admin to authorize a current chat task.

**Status:** Not implemented. This changes permission-model scope and must pass the Confirmation Gate, including an explicit scope/default/revocation decision, DESIGN alignment and ADR before implementation.

**Recommendation:** Design a visible chat-level control with explicit scope (this action / this conversation or session / global policy), duration, affected capabilities and revocation path. Keep global defaults separate. Any change to permission scope/policy is Confirmation-Gate work and should be designed/approved before implementation; this audit does not authorize relaxing policy.

### CR-09 — Event replay is bounded; overload can omit non-terminal events

**Severity:** Medium · **Status:** Final-text loss fixed; non-terminal event loss under extreme backpressure remains a risk.

`emitChecked` retains up to `maxActiveEventsCap` active events and sends live events to subscriber channels non-blockingly. On overflow, non-terminal events (including deltas) can be dropped, while terminal events are preferentially retained. Cursor/SSE reconnect can replay only events still retained. The browser previously preferred accumulated deltas over the server's full terminal content; it now treats terminal `ev.content` as authoritative, repairing missing text deltas when `done` arrives. Other dropped progress/tool/approval events under extreme backpressure are not repaired.

**Recommendation:** Keep authoritative terminal content and add end-to-end tests for dropped deltas. A new gap/reset SSE event or persisted in-flight checkpoints would change the event contract/storage and should be considered only if stress tests show remaining user-visible event loss; do not expand the contract speculatively.

## Hard-coded behavior inventory relevant to this audit

The concern is not that every constant is inherently wrong. Security invariants and resource ceilings must be explicit. The defect is using undocumented fixed guesses for model behavior, language, route selection or recovery without observable decisions/configuration.

- Removed: multilingual substring lists for web-search need, no-web claims, script/file requests, and recall triggers (`internal/conversation/service.go`). A general evidence/citation instruction remains conditional on Web being available; it is guidance, not a factuality guarantee.
- Remaining: regex/markup recovery for textual tool calls and DeepSeek DSML (`internal/llm/openai.go`). The generic tool-call envelope is now withheld from live/final user text and is never executed from text. DSML recovery remains provider-format compatibility code with focused tests.
- Remaining: fixed default first-token/idle timeouts and retry budgets (`internal/llm/openai.go`, `internal/conversation/service.go`). Structured per-model stream timing is now logged, without prompt content; arbitrary timeout changes were not made without evidence.
- Remaining: a generic retry instruction for empty answers (`internal/conversation/service.go`); phrase-specific no-web retry logic was removed.
- Updated: fallback tests now require the winning model ID. The no-midstream-provider-switch invariant remains; partial answers have an existing user-triggered retry action.

## Verification performed

- Regression tests were first observed failing for raw generic tool markup and fallback model attribution; they pass after their fixes.
- `go test ./internal/llm ./internal/conversation -count=1` — passed after implementation.
- `node tests/frontend_test.js` — passed 42/42, including assertions for explicit empty-response rendering and authoritative terminal content.
- `./scripts/verify-project.sh` — passed after implementation (8 required checks, 0 warnings), including full Go tests, race tests, frontend suite (42/42), secret scan, and both Linux builds.
- Remaining risks are not covered by these passing tests: live provider factuality, missing-vs-zero usage status, performance under real provider delays, and tool/approval event loss under extreme backpressure.

## Remaining work / gates

1. Add a real event-sequence test for SSE terminal reconciliation and missing deltas; the full Acceptance Gate is complete.
2. Collect sanitized live timing evidence (routing duration, first-token time, stream idle/error, actual fallback) before changing timeout defaults; no arbitrary threshold changes were made.
3. Add a trustworthy source-backed path for current prices/model catalogs and an explicit estimate-vs-reported usage UI. The current model/Decision Service cannot guarantee factuality by prompt alone.
4. Add a `reported / unavailable` cache-usage state and any required storage/API migration only after Confirmation-Gate approval.
5. Design the chat/session autonomy selector (scope, default, expiry, revocation) and align DESIGN/ADR before changing permission semantics.
6. Stress-test event retention/backpressure and, only if required, propose event-gap/checkpoint contract changes through the appropriate API/schema gate.

## Independent follow-up audit (2026-12-08)

Two read-only Pi subagent reviews were run against the uncommitted changes, followed by source-level verification. No application code was changed during this audit.

**Confirmed findings:**

- **Tool markup can still leak when a response contains structured tool calls.** `finalizeToolCallsAndContent` strips leaked textual markup only when there are no structured calls (`internal/llm/openai.go`). The regression test covers markup without structured calls, not both in one response. This leaves a path for tool-call syntax/arguments to appear in the final answer.
- **Empty terminal SSE content can leave stale streamed text visible.** The client chooses `ev.content || accumulated`; when the server's authoritative final content is empty, the locally accumulated partial answer wins, so the localized empty-answer fallback is skipped (`web/static/app.js`). `Content` is omitted from JSON when empty (`internal/conversation/service.go`), and current frontend tests inspect source strings rather than simulate this sequence.
- **Cross-conversation FTS now runs on greetings/acknowledgments.** The previous trivial-turn bypass was removed; all eligible turns call `SearchMessagesFTS`, and hits may enter `relevantHistory` (`internal/conversation/service.go`). This can add retrieval work and inject irrelevant prior messages on simple turns. Impact depends on matching history; no focused test or latency measurement covers it.
- **A `<tool_caller>` prefix can suppress subsequent live deltas.** The streaming filter matches the prefix `<tool_call` without a tag boundary (`internal/llm/openai.go`). Final terminal content can restore the text, but live output may appear truncated until completion.

One additional subagent claim—that fallback usage records still charge/attribute the primary model—was **not confirmed**: `Manager.ResolveForRole` wraps each fallback provider with its own metering metadata before creating `FallbackProvider` (`internal/llm/manager.go`).

`./scripts/verify-project.sh` passed during the independent audit (8 required checks, 0 warnings); this confirmed the suite did not cover the findings.

### Remediation before v0.6.4

- `internal/llm/openai.go` now strips leaked generic tool markup from final content even when structured tool calls are also present. The streaming filter now requires a valid tag boundary, so `<tool_caller>` remains ordinary visible text.
- `web/static/app.js` now treats the `done` event's content—including an empty or omitted content field—as authoritative and displays the localized empty-answer fallback instead of retaining stale partial deltas.
- New tests were observed failing before the fixes: the Go stream test exposed markup when structured calls coexisted and suppressed `<tool_caller>`, and the frontend test found no explicit terminal-content selector. After fixes, `go test -count=1 ./internal/llm ./internal/conversation`, `node tests/frontend_test.js` (42/42), and `cargo test --manifest-path desktop/src-tauri/Cargo.toml --locked` (11/11) passed.
- Final release-candidate `./scripts/verify-project.sh` passed: 8 required checks, 0 warnings, including race tests, frontend suite, secret scan, and Linux amd64/arm64 builds.
- Cross-chat FTS on greetings/acknowledgments remains an open performance/context-relevance concern; no phrase-specific bypass was reintroduced.
