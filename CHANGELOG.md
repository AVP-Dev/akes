# Changelog

## [0.9.19] - 2026-12-15

### Fixed
- iOS/iPadOS PWA sidebar backdrop lifecycle: the backdrop is hidden when the drawer is closed, becomes visible before opening, and is hidden only after the 240 ms opacity transition completes. Reopening cancels pending hide operations; drawer gestures and sidebar positioning are unchanged.
- GitHub OAuth refresh single-flight: callers that reach the refresh lock after another refresh has completed now re-read the persisted token expiry and rotated credentials before deciding to refresh, preventing a second exchange with an already-consumed refresh token.

### Release
- Core and Desktop application versions aligned at 0.9.19.

## [0.9.18] - 2026-12-14

### Fixed
- Cross-device sync fidelity: the 3-second `/api/sync` reconcile now also removes messages deleted on another device and refreshes bodies edited elsewhere (previously sync was append-only, so stale bubbles lingered until reload). Live/optimistic bubbles without a server id are preserved; returning to a tab still triggers an immediate sync via `visibilitychange`.
- Chat action feedback and long-message expand: "Show more" is now delegated on the message list and expanded state is kept by message id, so expanding survives cross-device sync re-renders and no longer snaps back. Expanded long own messages stay inside a bounded, internally scrollable bubble (~24 lines) instead of stretching into a screen-high canvas, with "Show less" always visible below. Regenerate now shows an immediate spinning state on the button, disables sibling actions, renders a "Regenerating…" typing indicator right away, and surfaces the server's JSON error text (e.g. conversation already running) instead of a bare HTTP status.
- Model context limits are resolved per selected model from the provider's own catalog, for any provider and any model: `/models` parsing accepts `context_length` / `max_model_len` / `context_window` / `max_context_length`, a successful catalog check persists the window immediately, and the effective limit priority is catalog > connection value > legacy default (`ResolveContextLimit`). No per-vendor hardcoded windows. Smart history compaction (summary-based) already exists in the builder; deeper token-economy work is deferred. Context-budget failures now report estimated vs. limit tokens and are persisted in history instead of vanishing after reload.
- iOS/iPadOS PWA top safe-area: the header height token now folds in the system inset (`--header-content-h: 48px`, `--header-h: calc(var(--header-content-h) + env(safe-area-inset-top))`); workspace, panel and inspector heads use border-box inset padding, the duplicated mobile `calc(48px + env(...))` and the double inset in the mobile drawer / bottom-sheet inspector were removed, and chat scroll containers get `scroll-padding-top` so anchored content is not hidden. The opaque, blur-free header contract is unchanged; real-device standalone/Safari verification on iOS 26/27 remains pending.
- Agent loop anti-stall: promise-only corrective steering and honest wrap-up now also apply after tools have been used (previously gated by `!usedTools`), so post-approval "doing it myself" narration with no tool call or final answer is nudged once and then wrapped up instead of ending the run unfulfilled; added RU/EN action-promise markers. Read/search and `code_execute`/`exec.run` loop state is invalidated after successful file mutations so edit→rerun cycles are not blocked, while identical write/action loops stay guarded.
- Native executor reliability: context compaction (`compactNativeMessages`) now keeps each assistant `tool_calls` message paired with its `role=tool` results instead of truncating mid-batch, fixing provider HTTP 400 `No function call found for function call output with call_id ...` that failed delegated tasks with zero workspace changes.
- `web.search` zero-result handling: long verbose queries are retried once with shortened keywords and every empty result returns explicit guidance (shorten further, check spelling/merged words, do not guess URLs); additive `fallback_used` / `fallback_query` / `guidance` fields preserve the existing `query` / `count` / `results` contract.

### Release
- Core and Desktop application versions aligned at 0.9.18.
- Verified with `scripts/verify-project.sh`: 8 required checks passed, 0 warnings (gofmt, vet, unit tests, race tests, secret scan, linux amd64/arm64 builds).

## [0.9.17] - 2026-12-13

### Added
- Long own messages (pasted walls of text) collapse to ~9 lines with a fade and a "Show more / Show less" control, in history and for freshly sent messages alike — no more 20-screen bubbles.
- Quick-jump rail scaling for long chats: tick density steps down (`many`/`dense`) instead of overflowing off-screen, and the rail offsets by the measured native scrollbar width so it never sits on the scroll thumb/track.

### Release
- Core and Desktop application versions are aligned at 0.9.17.
- Aligns code and shipped artifacts: the rail/collapse fixes were previously uncommitted working-tree changes while dietpi and the `v0.9.16` release already reported a newer version. This release supersedes both with a single source of truth.

## [0.9.16] - 2026-12-13

### Fixed
- Decision tool stripping (production incident): action turns misclassified as `intent=discuss` + `tool_required=false` previously removed every tool schema (`tools_offered=0`), so models could only narrate intent ("Проверяю…", raw `{"action":"schedule_list"}`) without acting. Authorized tools are now preserved when intent is uncertain, the request carries action markers, or the conversation already used tools.
- Chat polish fixes: reasoning/progress collapsed by default (live, on answer start, on done, and in history); own-message actions strictly below the bubble with working hover/edit/retry/delete; neat compact message editor without an empty bubble; Gemini-style quick-jump rail over own messages.
- Tool-call recovery: JSON action leaks (`{"action":"schedule_list"}`) are converted to real structured calls; promise-only replies force one corrective round instead of looping.

### Release
- Core and Desktop application versions are aligned at 0.9.16.
- Supersedes the manually deployed `2ec5b0a` hotfix on dietpi (server binary was replaced without a version bump, so browser cache `?v=` and the desktop updater did not pick up the fixes).

## [0.9.15] - 2026-12-13

### Added
- Live assistant content streaming (ADR-040): provider deltas are forwarded to the web UI immediately through an incremental special-token filter with tail holdback — known `<|...|>` markers are stripped, unknown markers abort the stream with a client buffer reset, and nothing rejected is persisted. The 256 KiB cap is enforced on the fly; terminal `done` remains the authoritative sanitized text.
- Chat polish: auto-opening readable turn-progress pill (wrapped status text, scrollable step list), message timestamps/durations in the header, styled stream-error cards instead of muted text, typing overlay over arrived content, deterministic markdown code-block ids (no `Math.random`), rAF paint deduplication, touch-visible message actions, user actions outside the message bubble, and a wide message editor.

### Fixed
- Windows CI: `host.cleanup_plan` now requires targets strictly inside allowed roots — on Windows a unix-style `/etc/passwd` canonicalizes under the cwd volume and previously slipped past the outside-root check (this broke `verify-windows` for v0.9.14, so its release never published; v0.9.15 supersedes it with the fix included).

### Release
- Core and Desktop application versions are aligned at 0.9.15.

## [0.9.14] - 2026-12-13

### Fixed
- Security hardening pass: duplicate tool registrations now fail fast at startup (dynamic MCP discovery rejects duplicates without crashing), host filesystem tools (`fs.*`, `host.*`, `terminal_*`, `file.*`) are admin-only at execution time, hostfs/hosttools fail closed without a policy service, and `ApproveAndRun` revalidates command filter/policy/grants immediately before execution (TOCTOU) with audit on denial. The projects `fs.list` tool is renamed to `project.fs_list` to resolve the name collision with host `fs.list`.
- Python dependencies for the Julia 2 decision runner are pinned (`julia2_requirements.txt`: torch 2.15.0+cpu, safetensors 0.8.0, tokenizers 0.23.3, numpy 2.0.0); bootstrapped environments must match the pin, and a world-writable or symlinked `<model_dir>/runtime` is refused before code import.

### Removed
- Deprecated Julia 1.5 ONNX adapter and its `onnxruntime-purego`/`hostfog/tokenizer` dependencies, julia15 model-manager branches and ONNX Runtime management endpoints. Julia 2 is the only local decision backend; unsupported adapters now fail explicitly.

### Changed
- Unified workspace path/process primitives in `internal/security` (`OpenRootNoFollow`, `ValidateWorkspaceRelPath` with git/scope/reserved-prefix options and symlink-target checks for all consumers) and removed duplicated wrappers in `execruntime` in favor of direct `oscompat` calls.

### Release
- Core and Desktop application versions are aligned at 0.9.14.

## [0.9.13] - 2026-12-13

### Added
- Configurable timezone layer (ADR-039): stored timestamps remain UTC instants, while wall-clock schedules (`HH:MM`, `@daily` midnight, `@hourly` boundary), UI dates, the LLM prompt date, and chat "Today" grouping interpret in the effective zone — `ui.timezone` (YAML / `AKES_TIMEZONE` / Settings override), else the host zone. Explicit zone typos fail hard at startup; browser-detected zones are only offered as a one-click hint, never silently applied. Changing the zone recalculates future wall-clock schedules without duplicate runs (DST: spring gap → first valid instant, fall fold → first occurrence). Per-user `users.timezone` is reserved for migration 027.

### Release
- Core and Desktop application versions are aligned at 0.9.13.

## [0.9.12] - 2026-12-13

### Fixed
- Disabled web search no longer leaves the model free to invent current facts: when `web.search` is unavailable for the turn, the prompt now always carries a server-side guard (no Julia router or provider-specific behavior required) forbidding unverified weather/news/prices and invented sources or timestamps.

### Release
- Core and Desktop application versions are aligned at 0.9.12.

## [0.9.11] - 2026-12-13

### Removed
- Web article reader: chat links now open directly in a new tab (`target="_blank"`). The inspector reader section, standalone `GET /reader` page, and in-page article fetching are gone. Backend reader APIs (`POST /api/reader/fetch|translate|summarize`) remain for agent/CLI use.

### Release
- Core and Desktop application versions are aligned at 0.9.11.

## [0.9.10] - 2026-12-13

### Fixed
- Prompt prefix-cache hygiene: byte-stable prompt core (instructions, security preamble, user rules, project identity) is now a standalone system message, identical across agent-loop steps; all volatile per-turn context (summary, task, memory, retrieved history, skills, todo, UI focus, decision hints, web evidence, current date) ships as a second system message, so provider prefix caching keeps hitting the stable core instead of breaking at ~3.3K tokens.
- Stale tool outputs are now pruned on every turn, not only under budget pressure: the 2 newest tool batches stay intact, older results keep head + tail (status/error lines survive) around an explicit marker — multi-step loops no longer re-send full historic `host.diagnostics` dumps on each step.
- Skills index (`FormatIndexForPrompt`) sorted by name: deterministic ordering within a session, no cache invalidation from recency-based shuffling.

### Release
- Core and Desktop application versions are aligned at 0.9.10.

## [0.9.9] - 2026-12-13

### Fixed
- Topbar popovers (model picker) no longer overflow past the right edge: right-anchored CSS plus JS viewport clamp on open.
- Reader «В чат» returns via history with conversation fallback; external links explicitly open in a new tab.

### Release
- Core and Desktop application versions are aligned at 0.9.9.

## [0.9.8] - 2026-12-13

### Fixed
- Article reader is now a server-rendered same-origin page (`GET /reader?url=`): no JavaScript click interception at all, so neither the desktop WebView opener nor PJAX can steal the click into an external browser.
- Chat links point to `/reader?url=…` (with conversation id); external hosts open directly in a new tab with a ↗ marker.
- Reader page: title, source, date, full markdown text, Translate/Summarize working via form POST (JSON and form-encoded), honest «Открыть в браузере» native exit, «← В чат» back link.

### Release
- Core and Desktop application versions are aligned at 0.9.8.

## [0.9.7] - 2026-12-12

### Fixed
- Article links are navigation-free buttons: no `<a href>` in chat output, so the desktop WebView opener and PJAX can no longer hijack the click into an external browser.
- Reader panel header gains history stack (Back), «В контекст» action, and an honest «Открыть в браузере» native exit.
- Article body renders full markdown (headings, lists, quotes, code) with junk-line filtering; external hosts show an explicit panel with an exit button instead of a silent redirect.

### Release
- Core and Desktop application versions are aligned at 0.9.7.

## [0.9.6] - 2026-12-12

### Fixed
- Article links always open the in-panel reader on plain click: capture-phase interception with stopImmediatePropagation, so the desktop external-link handler can no longer steal the click into the system browser. Modifiers (Ctrl/Cmd/Shift/middle-click) still open a new tab.

### Release
- Core and Desktop application versions are aligned at 0.9.6.

## [0.9.5] - 2026-12-12

### Added
- Article reader panel in the chat inspector: click any link in chat to read the cleaned article text beside the conversation, with title, source, date, and action buttons: Translate, Summarize, Open original, close.
- One-click Translate (target language follows UI) and fixed-format Summarize (Essence → Key facts → Conclusion, short/detailed) via the current conversation LLM provider.
- External hosts (video, socials, messengers) open directly in the system browser instead of the reader.
- Agent context: the open article and last digest link list travel with every message (`ui_focus`), so «дай саммари», «о чём третья», «переведи эту» resolve without re-pasting links. Digest buttons (`summary-all`, per-article) fill and send the chat input.
- New read-only API: `POST /api/reader/fetch|translate|summarize` (SSRF-safe, capped, per-user).

### Release
- Core and Desktop application versions are aligned at 0.9.5.

## [0.9.4] - 2026-12-12

### Improved
- Sidebar chat list flags background conversations with new replies: unread dot, highlighted row, and a counter badge on the Chats tab; opening the conversation clears it. A desktop notification fires once per reply when the tab is hidden. Seen-state prunes removed conversations; the open history modal refreshes live.
- Full conversation history moved into a «Вся история» modal with title search; the sidebar keeps recent chats.
- «Очистить историю чатов» moved from the chat sidebar to Settings → assistant → Data (same action and confirm text).

### Fixed
- Template rendering no longer aborts the whole page when the client disconnects mid-render: buffer first, log disconnects as warnings. Sidebar and header tolerate missing conversation data.
- Tool schema dump moved to debug level (`AKES_LOG_LEVEL=debug` enables it); default logs keep only `tool + sha256 + bytes`.
- User-cancelled memory retrieval no longer logs as an error.

### Release
- Core and Desktop application versions are aligned at 0.9.4.

## [0.9.3] - 2026-12-12

### Fixed
- Normalize typed nil array values in tool schemas so JSON Schema keywords (`required`, `enum`, `anyOf`) serialize as arrays instead of `null` (PR #12).
- Add regression coverage for typed nil schema arrays at schema and JSON serialization level.

### Release
- Core and Desktop application versions are aligned at 0.9.3.

## [0.9.2] - 2026-12-12

### Fixed
- Sanitize provider-bound tool schemas instead of failing the whole agent turn: null JSON Schema constraints from MCP servers are dropped or replaced with permissive defaults before any LLM call, so providers no longer reject requests with `null is not of type "array"`.
- MCP tool discovery no longer aborts on a missing or null `inputSchema`; the tool is registered with an empty object schema. Tool registry stores sanitized parameters.
- Conversation loop sanitizes the outgoing tool set and logs repaired schema paths; only unrepairable definitions (missing name, type conflict, unsupported type) still fail fast.
- Add regression coverage for sanitization at schema, payload, registry, and MCP discovery levels.

### Release
- Core and Desktop application versions are aligned at 0.9.2.

## [0.9.1] - 2026-12-12

### Fixed
- Validate nested JSON Schema structures recursively before forwarding MCP and tool definitions to LLM providers.
- Add regression coverage for nested schema validation.

### Release
- Include the recursive tool-schema validation fix merged in `4e307be`.

## [0.9.0] - 2026-12-12

### Fixed
- Reject malformed MCP and tool JSON Schemas that explicitly set supported schema constraints to `null`, preventing invalid schemas from reaching LLM providers.
- Add regression tests for null `enum`, `properties`, `items`, and `additionalProperties` values.

### Versioning
- Align the core and Desktop application versions at 0.9.0.

## [0.8.3] - 2026-12-11

### Fixed
- Remove workspace header backdrop blur to avoid suspected WebKit initial-paint artifacts; refresh the PWA static cache.

- Replace the default 15-iteration conversation limit with adaptive progress detection, corrective feedback and tool-free final synthesis. Retain the configured 420-second default timeout, cancellation and authorization controls.

## [0.8.2] - 2026-12-11

### Fixed
- Budget optional conversation context against the configured model window, preserving mandatory instructions, the newest message group and the latest user request. Bound oversized tool results in the outgoing request and reject impossible budgets rather than inventing input capacity.
- Preserve the stable/context/volatile prompt ordering and cover constrained context with regression tests.

### Security and compatibility
- Build with Go 1.27.5, including upstream standard-library security fixes. macOS 13 Ventura is now the minimum supported macOS version.

### Release
- Core and Desktop versions are aligned. A successful master CI run for an explicit release commit may initiate the existing verified release workflow; it creates an annotated tag only after the verification gate and server builds pass.
- Context-budget and toolchain changes passed PR CI #180 and master CI #181. Model-catalog and tool-selection refinements are not part of this patch release.

## [0.8.1] - 2026-12-10

### Improved
- Telegram bot setup now clearly distinguishes a validated saved token from a bot loaded by the current server process. The bot username is shown without exposing the token, and the UI explains when a restart is required.
- Added a connection check that validates an entered token or checks the saved active bot, with visible success and failure states. After saving, the secret field stays empty by design; the UI explains how to replace or test the saved token.
- Clarified Telegram account pairing and test delivery controls. Updated the README setup and security guidance.

### Verification
- `./scripts/verify-project.sh` passed all 8 required checks, 0 warnings; frontend 43/43, including race tests, secret scan, and Linux amd64/arm64 builds. Browser integration and macOS desktop release workflows completed for v0.8.0.

## [0.8.0] - 2026-12-10

### Added
- Scheduled automations now persist each run and Telegram delivery independently. Queued work survives restarts, interrupted work is reported, concurrent jobs run independently, and delivery retries do not rerun automation work.
- Added automation run history and result links, per-automation notifications, private Telegram pairing and test delivery, plus an encrypted administrator bot-token setup in the UI.
- Added a browser integration test for chat send/reload, SSE replay after disconnect, event deduplication, approvals, rejection and continued replies; CI installs Chromium and runs it against real AKES routes with stubbed model/executor services.
- Added optional macOS release signing and notarization, with signature preservation during desktop self-update.

### Fixed
- Server self-update now requires a durable rollback copy and restores the previous executable when the new binary fails before readiness. It checks database schema compatibility before rollback and suspends automatic retry after recovery.
- Admin settings now display effective default task budgets and allow `0` to mean “use default”; external desktop links use the existing native navigation handler; GitHub Device Flow errors retain actionable details.
- macOS rollback validation now handles canonical `/var` and `/private/var` paths correctly.

### Verification
- `./scripts/verify-project.sh` passed all 8 required checks, 0 warnings; frontend 43/43, including race tests, secret scan, and Linux amd64/arm64 builds. Browser integration and desktop checks passed in their respective workflows. See [verification](docs/verification.md) and [state ledger](docs/state.md).

## [0.7.6] - 2026-12-09

### Fixed
- Admin settings now display the effective default task budgets and allow `0` to mean “use default,” so saving GitHub configuration no longer fails on unrelated unset limits.
- Desktop external links route through the existing native navigation handler, avoiding an ungranted WebView IPC command while opening valid HTTP(S) links in the system browser.
- GitHub Device Flow now preserves GitHub's authorization error and description so missing Device Flow enablement or an invalid Client ID is actionable instead of appearing as an unexplained missing code.

### Verification
- Regressions cover saving GitHub Client ID with default budgets, external link routing without custom IPC, and GitHub Device Flow error details.

## [0.7.5] - 2026-12-08

### Fixed
- Desktop external HTTP(S) links now open through the computer's default browser, including links using `target="_blank"`; unsupported schemes and embedded URL credentials are rejected.
- GitHub Device Flow no longer sends an invalid built-in placeholder Client ID. When no GitHub Client ID is configured, the connection action is disabled with setup guidance and the API returns a direct configuration error.

### Verification
- Added regression coverage for external URL validation, configured GitHub Client ID requirements, and desktop link routing.

## [0.7.4] - 2026-12-08

### Fixed
- Enabling server auto-update now starts an immediate background release check instead of waiting up to 15 minutes for the next polling interval. The UI surfaces that check and the background process records unsupported/error outcomes rather than remaining silently in a checking state.

### Verification
- Regression test reproduces the former behavior (no update after enabling), then verifies the available release is fetched and applied automatically after the preference is turned on.
- `./scripts/verify-project.sh` — all 8 required checks passed, 0 warnings; frontend 43/43; race tests, secret scan, and Linux amd64/arm64 builds passed.

## [0.7.3] - 2026-12-08

### Added
- Added filesystem-backed, per-user workspace areas under each user's AKES repository root. The Projects view can create named areas, project groups are derived from canonical project paths, and chat now has `project.areas` / `project.area.create` tools for creating or cloning into a selected area without adding a separate category schema.
- Added a dedicated Automations view to create, edit, pause/resume, and delete user-owned scheduled jobs; show next/last execution and outcome; and reject project references not owned by the current user. `/tasks` now emphasizes chat as the primary task-entry point while retaining manual drafts as a fallback. Added a confirmation-gated Clear chat history action scoped to the signed-in user; it leaves projects and memory untouched.
- Added a confirmation-gated bulk archive for active/candidate memory. It is reversible, leaves other users' entries untouched, and records an audit event; individual soft-delete semantics remain unchanged.

### Fixed
- Removed duplicate Web Search and Host access quick toggles beside the composer `+`; the tools menu now shows clear localized labels for both controls.
- Selecting files closes the tools menu so the newly added attachment cards become the focus; the attachment action remains available for adding more files.
- Fixed desktop sidebar expansion snapping to full width: `min-width` changed immediately even though `width` and `flex-basis` used the 320 ms transition. The minimum width now animates with them.
- GitHub Device Flow now uses the configured GitHub App Client ID when no separate Device Client ID is set; previously the documented Client ID was silently ignored, preventing code issuance/authorization.
- Memory defaults to active entries and can filter candidates, archived, superseded, or all statuses; archived entries can be restored, and archive versus permanent delete is clearer. Source type is visible.
- Agent status now shows CLI detection errors and the separate per-user isolated-profile authentication state.
- Bumped the PWA static asset cache to `akes-static-v38`.

### Verification
- `./scripts/verify-project.sh` — all 8 required checks passed, 0 warnings; frontend suite passed 43/43.
- Full acceptance run after workspace areas, automations, scoped history clearing, and bulk memory archive — all 8 required checks passed (format, vet, Go tests, frontend 43/43, race tests, secret scan, Linux amd64/arm64 builds), 0 warnings.
- Follow-up full `./scripts/verify-project.sh` after GitHub, memory, and agent diagnostics fixes — all 8 required checks passed, 0 warnings; frontend 42/42.

## [0.7.2] - 2026-12-08

### Changed
- Merged duplicate chat entry points into one primary **New conversation** navigation action. It retains the lazy clean-draft behavior; the separate New conversation button is removed.
- Smoothed desktop sidebar hover/focus expansion by extending its motion duration to 320 ms; the shared timing also softens drawer and inspector transitions, while reduced-motion preferences remain respected.
- Bumped the PWA static asset cache to `akes-static-v37`.

### Verification
- `./scripts/verify-project.sh` — 8 required checks passed, 0 warnings; frontend suite passed 42/42 after the sidebar motion update.

## [0.7.1] - 2026-12-08

### Fixed
- Restored temporary hover/focus expansion of the collapsed desktop sidebar as an overlay so its navigation and chat history are discoverable without changing the saved collapsed state; centered the compact brand icon.
- Registered the authenticated `GET /api/version/check` route used by Settings → Updates and the update badge.
- Bumped the PWA static asset cache to `akes-static-v35`.

### Verification
- `./scripts/verify-project.sh` — 8 required checks passed, 0 warnings; frontend suite passed 42/42.

## [0.7.0] - 2026-12-08

### Added
- Chat attachments now render as clear file cards with image previews, filenames, MIME types, and human-readable sizes, both before sending and in message history. Non-image files are downloadable from their card.
- Unified the desktop/mobile navigation into one sidebar: section links at the top, contextual lists below, and Settings/account at the bottom. The compact 52px state retains shortcuts without hover pop-outs; expanded width is 252px.
- Added a persistent Chats/Tasks list switch and collapsible GitHub/Local project groups.
- Text submitted during an active response is displayed and queued as the next distinct turn instead of being silently merged as steering; one next text turn may be queued.

### Changed
- Preserve the serving fallback model ID and map provider-reported cached/reasoning token usage into metering; add prompt-free per-model stream timing diagnostics.
- Bumped the PWA static asset cache to `akes-static-v34`.

### Fixed
- Chat streaming withholds generic textual tool-call markup even when the provider also returns structured tool calls, while preserving similar literal tags such as `<tool_caller>`.
- The terminal SSE response, including an empty response, is authoritative over locally accumulated deltas; empty completions show a localized fallback instead of stale partial text or a blank bubble.
- Removed brittle phrase-based web, recall, and script/file routing triggers; structured routes retain their corresponding tools while no-tool turns avoid unrelated tool schemas.

### Verification
- `./scripts/verify-project.sh` — 8 required checks passed, 0 warnings; frontend suite passed 42/42.

## [0.6.4] - 2026-12-08

### Fixed
- Chat streaming now withholds generic textual tool-call markup even when the provider also returns structured tool calls, while preserving similar literal tags such as `<tool_caller>`.
- The terminal SSE response, including an empty response, is authoritative over locally accumulated deltas; empty completions show a localized fallback instead of stale partial text or a blank bubble.
- Removed brittle phrase-based web, recall, and script/file routing triggers; structured routes retain their corresponding tools while no-tool turns avoid unrelated tool schemas.

### Changed
- Preserve the serving fallback model ID and map provider-reported cached/reasoning token usage into metering; add prompt-free per-model stream timing diagnostics.

### Verification
- `./scripts/verify-project.sh` — 8 required checks passed, 0 warnings.

## [0.6.3] - 2026-12-07

### Added
- **Typed host filesystem tools (`internal/hostfs`):** `fs.mkdir`, `fs.write`, `fs.delete`, `fs.copy`, `fs.move` (`PREPARE`) and `fs.list`, `fs.stat` (`READ`). They enforce `internal/policy` server-side and use `os.Root` without a shell (symlink-safe for not-yet-existing targets).
- **Silent one-shot grants for explicitly named paths:** a mutation denied by policy is auto-authorized with a one-shot `policy_grants` grant when the user names the exact path in the attended current turn; agent-proposed changes on unnamed paths surface the standard approval card. Matching is token-exact (`policy.PathNamedInText`) so `/data/backup` is never authorized by a request naming `/data/backup2`.
- **`project.clone`:** policy-validated clone+register that runs silently inside trusted roots.
- **Autonomy settings UI:** Admin now exposes `policy.mode`, `trusted_roots`, `denied_roots`, and `allow_unrestricted`, persisted to `akes.runtime.yaml` and hot-reloaded without restart.

### Changed
- `policy.grant_path` is now exposed to the conversation loop (`PREPARE` instead of `EXECUTE`); it additionally requires the user to name the exact path in the current turn, so a prompt injection cannot mint authority for an unnamed path.
- System prompt guides the model to use typed `fs.*` tools, to ask for a location when none is given, and to use `policy.grant_path` only for explicitly confirmed paths.

### Fixed
- `AKES_POLICY_MODE`/`AKES_POLICY_TRUSTED_ROOTS`/`AKES_POLICY_DENIED_ROOTS`/`AKES_POLICY_ALLOW_UNRESTRICTED` were silently ignored unless `AKES_SANDBOX_REQUIRED` was also set.
- `handleSystemCheck` reported a hardcoded `0.6.2`; it now reports `buildinfo.Version`.

### Verification
- `go build ./...`, `go test ./...` (with `-race` on affected packages), and full `./scripts/verify-project.sh` (8/8 required checks, 0 warnings).

## [0.6.2] - 2026-12-07

### Added
- System check button with backend endpoint.
- Managed-autonomy policy engine (`internal/policy`) with modes, impact classes, trusted/denied roots, hard-denied paths, and one-shot grants.

### Fixed
- Permission handling and model display.

## [0.6.1] - 2026-12-07

### Fixed
- Aligned server and desktop with the release tag.

## [0.6.0] - 2026-12-07

### Added
- `project.resolve`: discover projects across registered projects, local filesystem (trusted roots + user repo dir), and GitHub without cloning.
- `project.create`: create a new project folder (optional git init) in a chosen parent and register it.
- `project.activate`: resolve a project for binding to the current conversation.
- `project.run_checks`: return configured verification checks for a project.
- `prototype.create_html`: create a quick HTML prototype/dashboard artifact in a conversation workspace.
- Prompt guidance for project find/create/activate flow to reduce trivial permission noise.

### Changed
- Project search now spans registered, local, and GitHub sources.
- System prompt instructs the model to call `project.resolve` first when a project is named.

## [0.5.10] - 2026-12-07

### Fixed
- **Chat scrollbar placement:** the message stream is now a full-width scroll pane with the reading column centered by padding, so the scrollbar sits at the far edge of the workspace instead of next to the text.
- **Chat auto-scroll:** `scrollChatToBottom`, near-bottom detection, and the mobile keyboard focus handler now target `#akes-messages` rather than the old `.main-area` scroll container.
- **Web/Host controls:** removed visible Web and Host text from the composer and the `+` tools menu; both are icon-only controls with `aria-label`/`title` and a compact 30px hit target.
- **Release/build metadata:** bumped to `v0.5.10`; PWA cache is `akes-static-v30`.

### Verification
- `node tests/frontend_test.js` — 42/42.
- `./scripts/verify-project.sh` — full Acceptance Gate.
- Playwright: scroll position at the full-width pane edge, auto-scroll to bottom, icon-only composer/tools menu, desktop and mobile layouts.

## [0.5.9] - 2026-12-07

### Fixed
- **Mobile navigation was unreachable:** the icon rail is hidden on narrow screens, but the drawer only contained chat sessions. Added the primary Chat / Projects / Tasks / Agents / Memory / Settings navigation to the mobile drawer and close it after selection.
- **Broken Settings/Admin/Projects forms:** the new sidebar row class reused the existing `.panel-item` form-card class, forcing panel forms into a horizontal flex row and squeezing inputs/buttons. Renamed sidebar rows to `.panel-row` so Settings, Admin, Projects, Tasks and Memory forms render normally.
- **Collapsed panel covered the header:** hover reveal now starts below the 48px header, so the menu/project/model controls stay visible and clickable while the overlay is open.
- **Inspector control:** removed the redundant "Inspector/Audit/Schema/Config" header text and the right-panel kicker; the inspector is now an icon-only control at the end of the header on desktop and mobile.
- **Command palette missing navigation:** icon-only rail links have no text content, so the palette skipped them. It now falls back to `aria-label`/`title`, includes Settings, avoids hidden mobile duplicates, and can navigate to every section.
- **Tablet layout:** the right inspector auto-collapses on first visit below 1180px and opens as an overlay, preventing the center scene from being crushed.
- **Task cards and queue stats:** compact approval/running/completed rows no longer clip; task actions stay horizontal instead of stacking into the content.
- **Details/disclosure markers:** removed stray bullets and double chevrons from Settings/Admin summaries.
- **Onboarding/mobile polish:** step labels align with their numbers; the chat setup banner uses a short mobile sentence; the header respects safe-area insets.
- **Settings section title:** switching tabs now updates the single-row header title.

### Verification
- `node tests/frontend_test.js` — 41/41.
- `./scripts/verify-project.sh` — full Acceptance Gate.
- Playwright smoke checks at 1440px, 1024px and 390px: rail/drawer navigation, hover panel, inspector diff, settings tabs, task/project/memory forms, command palette, theme persistence.

## [0.5.8] - 2026-12-07

### Changed
- **Spatial UI/UX redesign (Stitch package):** introduced the shared `web/static/tokens.css` token layer with instant dark/light themes, a 52px icon rail, a 224px collapsible context panel, a single-row workspace header, a 352px collapsible inspector, a floating composer, and mobile drawer/bottom-sheet adaptations. Moving project/model selectors into the header, adding live diff loading in the inspector, and keeping the existing Go/SSE/PJAX contracts intact.
- **Offline typography:** bundled Plus Jakarta Sans, Instrument Sans, JetBrains Mono and a local Cyrillic companion (Onest) as `.woff2` assets with `@font-face` declarations; the Tauri launcher now mirrors the same tokens and fonts.
- **Collapsed panels:** the 224px context panel now reveals itself as a floating overlay on hover or keyboard focus without shifting the header; the 352px right inspector remains explicitly button-driven because it is content-heavy and should not pop up unexpectedly. Mobile keeps the tap-driven drawer and bottom sheet.
- **Page coverage:** restyled Projects, Tasks, Agents & MCP, Settings, Memory, Account, Admin, About, Onboarding and Auth pages; removed duplicate page titles, localized the remaining task-page strings, and added section-level context panels and inspectors.
- **Regression coverage:** added `TestSpatialShellRendersEverySection` and updated frontend tests for the rail/panel/header/inspector contract, offline fonts, theme persistence and mobile overflow.

## [0.5.7] - 2026-12-06

### Fixed
- **Web self-update button no-op:** Fixed the "Download & update" / corner "Update to v..." action doing nothing because the click handler called an undefined `akesConfirm(...)` function. The handler now uses the existing `window.akesUI.confirm(...)` modal and shows progress/restart feedback.
- **Update badge not appearing on startup:** Forced one server-side version refresh on initial load when cached status is empty, stale, or reports no available update, and retry transient check failures once. This makes the corner update badge appear without opening Settings.
- **Update status/error handling:** Hardened version-check/update fetch JSON parsing and refresh status after a failed update attempt so errors are visible instead of silent failures.

## [0.5.6] - 2026-12-06

### Added
- **Managed autonomy policy (`internal/policy`, `migrations/025_policy_grants.sql`):** Go-enforced access modes (`safe`, `autonomous`, `unrestricted`), operation impact classes (`inspect`, `additive`, `modify`, `destructive`), trusted/denied root boundaries, symlink-safe path canonicalization (including nearest-existing-ancestor resolution for not-yet-created targets), and one-shot path grants stored in SQLite.
- **Policy-aware tool feedback:** Host/terminal/project path denials now return concrete `ACCESS_DENIED` reasons with mode, impact, canonical path, rule, and required next action (`approve`/grant/root config).

### Changed
- **Host and terminal execution policy wiring:** `host.browse`/`host.disk_usage` use policy-aware INSPECT checks; `terminal_exec` and `terminal_request` allow policy-safe inspect/additive/modify operations inside trusted roots in autonomous mode while keeping destructive or outside-root actions approval/grant-gated.
- **Project path validation:** `projects` local-path validation uses policy-aware canonicalization and trusted-root boundaries while preserving user repository isolation.
- **Config:** Added `policy` config/env (`policy.mode`, `policy.trusted_roots`, `policy.denied_roots`, `policy.allow_unrestricted`); legacy `execution.allowed_project_roots` remains supported as trusted-root fallback.

### Security
- Preserved sandbox fail-closed behavior, `InspectExecCommand` hard blocks, server-side Go permission enforcement, and user isolation. Hard-denied system/AKES secret paths remain blocked in all modes.

## [0.5.5] - 2026-12-04

### Fixed
- **Admin page responsiveness:** Removed the full SQLite integrity scan and recursive data-directory size walk from the synchronous page request. The page now shows bounded database/WAL file metadata; full integrity checking remains available through the explicit maintenance button.
- **Sidebar and quick switch:** The collapsed rail now expands smoothly on hover or keyboard focus, reveals a directional toggle, and returns to the saved collapsed state when the pointer leaves. Quick switch destinations work across pages and can route project/task searches.
- **Desktop/server update separation and feedback:** Tray and app-menu update actions now open the existing Desktop launcher instead of creating parallel native dialogs; unique menu IDs prevent duplicate dispatch. Desktop check/install progress and errors are shown in the update card, concurrent installs are rejected, and the macOS swap helper reports failures and restores the previous app. Server Core updates remain in the web Settings update panel.
- **macOS update assets:** The release workflow now publishes both arm64 and amd64 Desktop bundles, matching the updater's architecture selection.

## [0.5.4] - 2026-12-04

### Added
- **Bounded Direct-Intent Authorizations (`internal/tools`, `internal/tasks`, `internal/terminal`, `internal/hostmounts`, `migrations/024_task_execution_scope.sql`):** Authenticated attended user requests can authorize only a narrowly scoped temporary-file workflow, exact-path directory creation, or a task bound to the current user, conversation, project revision, execution scope, and acceptance criteria. Background scheduler prompts cannot mint these grants. Added read-only external-volume discovery with fail-closed platform classification and request-hash audit records.
- **Desktop and Chat UX (`web/`, `desktop/src-tauri`):** Added a keyboard/mobile command palette, sandbox verification status, clearer approval cards, and hover/focus expansion for the desktop sidebar. On macOS, closing the main window now hides it; the Dock icon restores it, while explicit Quit still stops the app.
- **Native GitHub Integration:** Added per-user vault-sealed GitHub App accounts with OAuth Device Flow, refresh lifecycle, process-scoped Git credentials, a repository browser, and guarded clone/copy/fork/pull/push/branch/worktree operations. Agent launch remains in the approval-gated task pipeline. See [GitHub App registration](docs/github-app-registration.md) and ADR-031.

### Changed
- Bumped AKES Core and Tauri Desktop to `0.5.4`; GitHub and MCP client version identifiers now follow the shared build version.

### Fixed
- **Approval Card handler (`web/static/app.js`):** Removed references to unavailable `act` and `fileScope` variables.

### Security
- Git HTTPS credentials are injected per process via `GIT_CONFIG_COUNT/KEY/VALUE` and never appear in remote URLs, `.git/config`, argv, logs, or HTTP responses (`internal/git/git.go`).

## [0.5.3] - 2026-12-03

### Fixed
- **Runtime reliability (`internal/app`, `internal/web`, `internal/storage`, `internal/scheduler`, `internal/gateway`, `internal/mcp`, `internal/execution`)**: Added bounded shutdown and stream cleanup, asynchronous MCP discovery, lightweight database health checks, session maintenance, connection and subprocess cleanup, and retry backoff for Telegram polling. Scheduler jobs remain ordered with `RunDue` completion and isolate panics while recording status.

## [0.5.2] - 2026-12-03

### Fixed
- **Native macOS / Desktop Notifications & Browser Diagnostics (`desktop/src-tauri/src/lib.rs`, `desktop/src-tauri/Cargo.toml`, `web/static/app.js`, `web/static/sw.js`)**:
  - Enabled Tauri `dynamic-acl` in `desktop/src-tauri` to grant `"notification:default"` exclusively to the validated active server origin upon navigation (`grant_origin_notifications` + `origin_capability_pattern`), leaving all sensitive launcher capabilities locked to `tauri://localhost`.
  - Wired `sendDesktopNotification` and `initDesktopNotificationsUI` in `web/static/app.js` to invoke `plugin:notification|notify` / `plugin:notification|is_permission_granted` / `plugin:notification|request_permission` when running inside AKES Desktop, added clear status messaging when a browser runs on a non-HTTPS LAN/Tailscale URL (`!window.isSecureContext`) or inside a legacy Desktop bundle, and bumped PWA static cache to `akes-static-v20`.

## [0.5.1] - 2026-12-03

### Fixed & Changed
- **Flat Settings Navigation & Admin Consolidation (`web/templates/settings.html`, `web/templates/admin.html`, `internal/app/admin.go`, `web/static/app.js`)**:
  - Collapsed the stacked 2-level navigation into a single flat bar (`Модели | Правила и приватность | Интерфейс | Обновления | Агенты | Аккаунт | Админ | О проекте`), moved server execution/folders (`POST /settings`) and `#local-decision-models` cleanly into `/admin`, and tucked optional spending limits and specialization slot controls into collapsible `<details>` blocks.
- **`AGENTS.md` Auto-Loading & PJAX Script Reliability (`internal/projects/service.go`, `internal/execution/runner.go`, `web/static/app.js`, `web/templates/onboarding.html`)**:
  - Moved `akesFillStarterRules`, `akesApplyPreset`, `akesUpdateLocalHint`, `akesLoadModels`, and `akesPickRoleModel` out of template inline `<script>` tags into `web/static/app.js` so PJAX navigation always keeps rules and preset buttons working (auto-enabling personal rules on starter template insertion).
  - Added root-jailed `os.OpenInRoot` auto-loading of `AGENTS.md` from project `LocalPath` (`EffectiveRules`) when explicit DB rules are empty, with tests in `internal/projects/projects_test.go` and `internal/app/routes_test.go`.
- **Memory UX & Localization (`web/templates/memory.html`, `internal/web/i18n.go`, `web/static/sw.js`)**:
  - Collapsed the manual add form behind a `+ Запомнить факт` toggle with plain-language scope options and localized RU/EN scope/status pills, and bumped PWA static cache to `akes-static-v19`.

## [0.5.0] - 2026-12-03

### Changed
- **Settings Architecture, Role Boundaries & Full RU/EN Localization (`web/templates/settings.html`, `web/templates/layout.html`, `web/templates/agents.html`, `web/templates/account.html`, `web/templates/admin.html`, `web/templates/onboarding.html`, `internal/web/i18n.go`, `internal/web/server.go`, `internal/app/routes.go`, `internal/app/capability_handlers.go`, `internal/app/providers_handlers.go`)**:
  - Reorganized `/settings` into 4 user-facing tabs (`models`, `assistant`, `interface`, `updates`) and a strictly `IsAdmin`-gated `system` tab matching backend `RequireAdmin` enforcement.
  - Moved `/memory` from `settings_subnav` to the primary sidebar navigation (`#ico-memory`) and eliminated duplicate ASR/Vision/Executor controls by consolidating role overrides and supported capability slots under `models`, isolating `local_only` privacy (`action=privacy`), Personal Rules, and Usage & Budgets under `assistant`, and making Default Executor configurable on `/agents`.
  - Unified provider editing and optional key rotation in `handleUpdateProvider`, added `TranslateNotice` for localized `notice.*` alerts across `/settings`, `/agents`, `/account`, and `/admin`, and bumped PWA static cache to `akes-static-v18` (`web/static/sw.js`).
- **Verified Provider Presets & Local Onboarding Hints (`internal/providers/presets.go`, `internal/providers/presets_test.go`, `internal/providers/subscriptions.go`)**:
  - Updated OpenAI-compatible preset URLs to verified current endpoints (`GLM` → `https://api.z.ai/api/paas/v4`, `Kimi` → `https://api.moonshot.ai/v1`, `MiniMax` → `https://api.minimax.io/v1`, `TokenRouter` → `https://tokenrouter.me/v1`, `llama.cpp` → `http://127.0.0.1:9931/v1`), added `vLLM Server` (`http://127.0.0.1:8000/v1`), and surfaced preset notes and local allowlist hints in the Add Provider forms.
- **GitHub Actions macOS Runner Reliability (`.github/workflows/ci.yml`, `.github/workflows/release.yml`)**:
  - Routed macOS CI and release packaging jobs onto `macos-15-intel` (cross-compiling `aarch64-apple-darwin` alongside `x86_64-apple-darwin` in `release.yml`), added `concurrency` cancellation on branch CI, and wired `node tests/frontend_test.js` into the `verify` job to eliminate `macos-15` arm64 queue-acquisition timeouts.

## [0.4.15] - 2026-12-02

### Fixed
- **macOS App Bundle Packaging (`desktop/scripts/package-darwin-release.sh`, `desktop/src-tauri/src/updater.rs`)**: Populated required `Info.plist` bundle keys (`CFBundleExecutable`, `CFBundleIdentifier`, `CFBundleName`, `CFBundleDisplayName`, `CFBundlePackageType`, `CFBundleIconFile`, `LSMinimumSystemVersion`, `NSHighResolutionCapable`), validated with `plutil -lint`, registered `/Applications/AKES.app` with `lsregister`, and launched exact bundle path on self-update swap.
- **macOS & Cross-Platform CI Verification (`internal/security/sandbox.go`, `internal/security/paths.go`, `.github/workflows/ci.yml`)**: Allowed verified read-only Go toolchain (`GOROOT`) roots under `$HOME` in Seatbelt/bwrap, rejected leading `/` and Windows volume prefixes in `SafeJoin`, avoided host Docker dependency in `TestWrapCommandDockerMountsAndEnvNormalization`, fixed Windows test helpers in `internal/agents` and `internal/hosttools`, and scoped `verify-windows` to Windows-host packages.

## [0.4.14] - 2026-12-02

### Changed
- **Standalone Server Auto-Update Enabled by Default (`internal/app/version_check.go`, `internal/app/version_check_test.go`)**: Enabled `updates.auto_update` by default for standalone server installations (while honoring explicit opt-out via `/api/version/auto-update`).
- **Desktop Sidecar Update Isolation (`internal/app/version_check.go`, `web/static/app.js`)**: Detected `desktop_bundle` mode (macOS `.app/Contents/MacOS` and `--mode desktop`) so bundled `akes-core` never overwrites itself inside a signed `.app` bundle, delegating updates cleanly to `AKES Desktop`.

## [0.4.13] - 2026-12-02

### Added
- **Unified Desktop & Cross-Platform Client Bridge on `master`**: Merged `feat/cross-platform` into `master` (`migrations/022_client_bridges.sql`, Tauri Desktop launcher + Core sidecar, Client Bridge framework, and remote mode support).
- **Independent Desktop App Updater (`desktop/src-tauri/src/updater.rs`, `desktop/src-tauri/src/lib.rs`, `desktop/ui/index.html`)**: Added a dedicated Desktop App Updates panel (`#app-update-card`) in the Desktop launcher with manual Check / Apply actions, auto-update toggle (`desktop_auto_update`), native macOS dialogs via tray/menu ("Check Desktop Update..."), background update notifications, and explicit errors when release assets are absent.
- **macOS Desktop CI Release Pipeline (`.github/workflows/release.yml`, `desktop/scripts/package-darwin-release.sh`)**: Added automated `akes-desktop-darwin-arm64.tar.gz`, `akes-desktop-darwin-amd64.tar.gz`, and `akes-desktop-SHA256SUMS.txt` packaging and GitHub Release attachment on `v*` tags without requiring paid signing secrets.

### Changed
- **Server vs. Desktop Update Disambiguation (`web/templates/settings.html`, `web/templates/layout.html`, `web/static/app.js`)**: Clearly labeled web UI update banners/settings as `AKES Core` (server) updates with guidance for `AKES Desktop` updates, and added an automatic one-shot `?refresh=1` fetch when cached release info is empty.

## [0.4.12] - 2026-12-02

### Added & Fixed
- **Resilient LLM Streaming, Agent Loop Wrap-Up & Cursor SSE Replay ([openai.go](internal/llm/openai.go), [fallback.go](internal/llm/fallback.go), [service.go](internal/conversation/service.go), [routes.go](internal/app/routes.go), [app.js](web/static/app.js)):**
  - Raised default `Execution.LoopTimeoutSeconds` from `180` to `420` (`60..3600` configurable in Admin Settings and persisted in `akes.runtime.yaml`, hot-reloaded via `Service.SetLoopTimeout`) and separated user `Stop`/shutdown cancellation (`stopCtx`) from loop deadline (`runCtx`). Added soft-deadline and `maxIter` tool-free wrap-up synthesis (`wrapUpReserve = 60s`) so long multi-tool turns still deliver a final answer instead of failing mid-stream with `read stream: context deadline exceeded`.
  - Split `OpenAIClient.Stream` first-token timeout (`90s`) from inter-chunk idle timeout (`60s`), added up to 3 pre-delta stream retries on transient errors, parsed mid-stream `data: {"error": ...}` / non-SSE HTTP-200 JSON errors / empty `HTTP 200` EOFs, and preserved accumulated `Content` and `Reasoning` on stream deadline/abort (also across `FallbackProvider.Stream` and `conversation.Service`, saving partial responses with an interruption notice and `Partial: true`).
  - Replaced drop-prone SSE buffering with monotonic `StreamEvent.Seq`, `SubscribeCursor`, 45-second `completedEvents` replay retention, `id: <seq>` SSE framing, and `Last-Event-ID` resumption in `handleStreamConversation`. Updated `web/static/app.js` with `seq` deduplication, automatic `EventSource` reconnects (up to 6 attempts) without wiping streamed output, non-destructive error banners, Test 34 in [frontend_test.js](tests/frontend_test.js), and `sw.js` cache bump (`akes-static-v15`).

## [0.4.11] - 2026-12-02

### Added & Fixed
- **Unified Top-Right Update Circle, Floating Popover & PJAX Version Sync ([layout.html](web/templates/layout.html), [settings.html](web/templates/settings.html), [app.css](web/static/app.css), [app.js](web/static/app.js)):** Replaced `#akes-update-pill` navigation link with a top-right circular progress ring button (`#akes-update-corner` / `#akes-update-pill`) and floating update popover (`#akes-update-popover`) showing live download percentage/MB, stages, background auto-update toggle, and one-click update/restart right over the active view without leaving Chat. Fixed PJAX partial navigation leaving stale sidebar footer versions (`v0.4.9` vs `v0.4.10`) by embedding `data-app-version` + `?v={{.Version}}` static asset cache-busting, performing full reloads when the server binary updates, syncing `[data-app-version-label]` / `[data-version-current]`, adding focus-throttled version checks, and reloading cleanly on completion. Expanded frontend Test 33 ([frontend_test.js](tests/frontend_test.js)) and bumped `sw.js` cache to `akes-static-v14`.

## [0.4.10] - 2026-12-02

### Added
- **Graceful Background Auto-Update & Live Progress Tracking ([version_check.go](internal/app/version_check.go), [routes.go](internal/app/routes.go), [settings.html](web/templates/settings.html), [app.js](web/static/app.js)):** Added an admin-controlled **Auto-update in background** checkbox (`updates.auto_update` stored in `settings`, `POST /api/version/auto-update`) in Settings → Updates. The background loop checks GitHub Releases every 15 minutes; when enabled on self-hosted binary installs, it downloads and SHA-256 verifies the update, waits gracefully until active conversation turns (`Conversation.ActiveRunCount()`) and execution tasks (`Runner.ActiveTaskCount()`) finish (`waiting_idle`), saves a rollback copy, swaps the executable, and restarts in place. Both manual and background updates report real-time stages (`checking`, `downloading` with MB/%, `verifying`, `waiting_idle`, `installing`, `restarting`) via `GET /api/version/check` (`update_progress`), and the 30-minute/15-minute client timer now bypasses client cache (`bypassClientCache = true`).

## [0.4.9] - 2026-12-02

### Added & Fixed
- **Cross-Conversation Recall & Inspection Tools ([tools.go](internal/conversation/tools.go), [service.go](internal/conversation/service.go)):** Added owner-scoped read-only `conversation.list` (recent conversations with titles and uploaded attachment filenames) and `conversation.read` (transcript + attachments for a specific `conversation_id`); extended `conversation.search` to also match conversation titles and uploaded attachment filenames (`SearchConversationsByMeta`, `ListConversationAttachments`); expanded `looksLikeRecallTrigger` / `isRecallPrompt` (including `RoutedTool` hints), stripped `tool_required: false` on recall turns, widened `conversationOverview` to 25 conversations on recall turns, and instructed `systemPromptForTurn` to use recall tools before claiming past chats or earlier file discussions are inaccessible.

## [0.4.8] - 2026-12-02

### Improved & Fixed
- **Provider Presets, Auto-Disambiguated Names & Endpoint Auto-Fill ([presets.go](internal/providers/presets.go), [providers_handlers.go](internal/app/providers_handlers.go), [settings.html](web/templates/settings.html), [onboarding.html](web/templates/onboarding.html)):** Added built-in presets for `Groq`, `Cerebras`, `Mistral AI`, `Together AI`, `Fireworks AI`, and `xAI (Grok)`; fixed `akesApplyPreset` to populate `Base URL` immediately on form open and whenever switching presets; automatically disambiguated blank/preset connection names (`OpenRouter (2)`, URL host fallback for custom endpoints) instead of failing with `provider connection with this name already exists`, and redirected explicit duplicate name errors cleanly to `/settings?error=...`.
- **Model Catalog Auto-Refresh, Loading Feedback & Custom Model Entry ([app.go](internal/app/app.go), [providers_handlers.go](internal/app/providers_handlers.go), [app.js](web/static/app.js), [app.css](web/static/app.css)):** Added startup stale-catalog refresh (`refreshProviderCatalogs` 15s after boot), background auto-refresh when opening stale (>5m) Chat model popovers, spinning `.model-refresh-btn.is-loading` indicator and status messages (`Updating…` / `Updated: N` / error), preserved manually entered `conn.ModelID` and conversation role models alongside `/models`, and added `+ Use model "<query>"` directly inside the model search box.
- **Personal Recall & History Search Retention ([service.go](internal/conversation/service.go)):** Expanded `looksLikeRecallTrigger` to cover personal identity/recall prompts (`кто я`, `как меня зовут`, `обо мне`, `одном из диалогов`, `who am i`, `what is my name`, etc.) and retained `memory.search` / `conversation.search` even when `tool_required=false`.

## [0.4.7] - 2026-12-02

### Fixed
- **DeepSeek DSML Tool-Call Recovery & Stream Suppression ([openai.go](internal/llm/openai.go)):** Added DSML (`<｜DSML｜ calls><｜DSML｜ invoke ...><｜DSML｜ parameter ...>`) parsing to `recoverTextToolCalls`, unified post-response cleanup (`finalizeToolCallsAndContent` / `stripLeakedToolMarkup`) across `Chat` and `Stream` so leaked DSML or `<|tool_call|>` blocks never persist to conversation history even when tools are disabled, and added `dsmlStreamSuppressor` to suppress raw DSML markup from live SSE `delta` events.
- **macOS Dock & PWA Squircle Icons ([manifest.webmanifest](web/static/manifest.webmanifest), [sw.js](web/static/sw.js), `web/static/icon-*.png`):** Regenerated `icon-192.png`, `icon-512.png`, and new `icon-1024.png` with Apple macOS Dock safe-area padding (~81% squircle tile on transparent canvas) and 4x/8x supersampled LANCZOS anti-aliasing so the installed web app icon matches native macOS Dock icon scale and smooth edges; updated `icon-180.png` and `icon-maskable-512.png`, removed full-bleed `icon.svg` from `manifest.webmanifest`, and bumped `akes-static-v11`.

## [0.4.6] - 2026-12-02

### Added
- **In-App Self-Update with SHA-256 Verification & In-Place Restart ([version_check.go](internal/app/version_check.go), [main.go](cmd/akes/main.go), [settings.html](web/templates/settings.html)):** Added admin-only, CSRF-protected `POST /api/version/update` endpoint that fetches the matching `akes-<os>-<arch>` asset and `SHA256SUMS.txt` from GitHub Releases over SSRF-safe HTTPS (`security.NewSafeHTTPClient`), verifies SHA-256 before writing, creates a `.rollback-pre-v...` backup, swaps the executable atomically, shuts down HTTP/SQLite/lock cleanly, and execs the new binary in place (`syscall.Exec` on Unix) while the UI polls `/healthz` until the new version is live.

### Improved
- **Dedicated Updates Settings Tab & Sidebar Version Placement ([layout.html](web/templates/layout.html), [settings.html](web/templates/settings.html), [app.js](web/static/app.js)):** Moved the app version badge out of the sidebar header brand into the clickable bottom footer (`AVPdev · AKES v...`) and promoted Version & Updates into its own top-level **Settings → Updates** tab (`#updates`) linked from the top-right `#akes-update-pill`.

## [0.4.5] - 2026-12-02

### Fixed
- **Live Turn Status Scroll-Pinning & Sticky Composer Clearance ([app.js](web/static/app.js), [app.css](web/static/app.css)):** Prevented live turn status pills (`Формулирую ответ…`, `user_saved` message actions, `decision_diag`) from tucking behind the sticky `.composer` input bar. Tracked actual upward scroll via `lastScrollTop` (so growing message height no longer falsely sets `userScrolledUp`), added `ResizeObserver` auto-pinning on `#akes-messages` and `#akes-chat-form`, re-pinned scroll inside `attachStream`/`user_saved`/`decision_diag`/`progress` and post-submit reset, and removed the redundant `padding-bottom` on `.content:has(.chat-main)` below the sticky composer.

## [0.4.4] - 2026-12-02

### Added
- **Background Version Check & Corner Update Pill ([version_check.go](internal/app/version_check.go), [layout.html](web/templates/layout.html), [settings.html](web/templates/settings.html)):** Periodically checks GitHub Releases (`GET /api/version/check`, 6h cache inside `Application.Start()`, strictly read-only in `New()`) via `security.NewSafeHTTPClient`; surfaces a non-intrusive top-right update badge (`#akes-update-pill`) when a newer version exists and adds a Version & Updates panel in Settings → Folders & Limits with manual live re-check (`?refresh=1`).

### Improved & Fixed
- **Collapsible Decision Service Card ([settings.html](web/templates/settings.html), [app.css](web/static/app.css)):** Converted `#local-decision-models` to a collapsible `<details>` block displaying active/fallback summary and live status badges consistently with other Settings panels.
- **Mobile Settings Editing & Scroll Stability ([app.js](web/static/app.js), [app.css](web/static/app.css)):** Scoped `initVisualViewportSync` `window.scrollTo(0, 0)` locking strictly to active chat views (stopping mobile keyboard snaps to page top while editing Settings), clamped wide inputs (`.min-w-200`, `.min-w-180`, `.grid-2 > *`) cleanly on mobile viewports, and preserved open `<details>` state across PJAX saves.

## [0.4.3] - 2026-12-02

### Fixed
- **Single-Row Reasoning & Zero Raw-Text Flash ([app.js](web/static/app.js), [app.css](web/static/app.css)):** Folded live SSE reasoning blocks (`thinking`) and saved/synced `<think>` accordions directly inside `.turn-status-pill` so model thoughts and system steps never stack into two separate rows. Added `splitInlineThink` stream buffering for inline `<think>` / `<thought>` / `<reasoning>` tags (including partial opening prefixes at chunk boundaries) and pre-render hiding (`data-md-ready`) plus PJAX pre-parsing so raw tags/markdown never flash before formatting.

## [0.4.2] - 2026-12-02

### Added
- **Persistent Provider Model Catalog & Presets (`migrations/021_provider_models_and_user_rules.sql`, ADR-027):** Persists fetched `/models` metadata (`is_free`, pricing per 1M tokens, `context_length`) in SQLite (`provider_models`), refreshes periodically every 6 hours inside `Application.Start` (read-only on `New()`), adds OpenRouter & TokenRouter presets, promotes custom Display Name & Base URL fields, and unifies searchable/filterable (`All` / `Free` / refresh) model picking across Chat, Settings, and Role profiles.
- **Opt-In Personal Rules (`POST /settings/rules`):** Adds per-user custom instructions (`user_prompt_rules`, disabled by default) with an `Agent Starter Kit` template action in Settings → Interface, injected under `SECURITY BOUNDARY` via `SetUserRulesHook`.
- **Unfocused Desktop Notifications & Live Version Badge:** Adds opt-in native OS notifications (`Notification` API) in Settings → Interface when the tab is unfocused on response completion, approval request, or error, plus live `v0.4.2` badge on About (`web/templates/about.html`).

### Improved & Fixed
- **Modular System Prompt & Memory Separation (`internal/context`, `internal/conversation`):** Added verbatim prompt-confidentiality boundary in `promptInjectionPreamble`, modularized `systemPromptForTurn` by active `toolDefs` (cutting unused instructions on pure chat and non-sandbox/non-file turns), capped `conversationOverview` to 8, and gated cross-chat retrieval in active threads behind recall triggers.
- **Decision Service & Web-Search Reliability:** Removed unused `model_routing`/`memory_required` from pre-turn batching, restricted the 25s cold-start floor to local mode, added RU/EN intent boosts for `tool_routing`, softened `tool_required=false` on non-`discuss` intents, surfaced Cloudflare `tariff_known` warnings, and scoped synthetic `requiresCurrentWebSearch` hints to turns where `web.search` is actually allowed.
- **Smooth Chat UX, Non-Blocking Scroll & PJAX Forms:** Replaced multi-box streaming activity with a clickable single-row `.turn-status-pill`, batched SSE Markdown updates via `requestAnimationFrame`, preserved upward user scroll with a floating `Scroll to bottom` button (`#akes-scroll-bottom-btn`), prevented desktop `focusin` scroll-yanking, eliminated textarea collapse jumps and welcome-submit stalls, added tactile press feedback and PJAX form submissions for Settings/Management pages, and moved `#akes-toast-stack` cleanly to top-right (top-center on narrow screens).

## [0.4.1] - 2026-12-01

### Fixed & Improved (Chat UI, Mobile PWA & Sidebar)
- **No Empty Draft Clutter in Sidebar:** Clicking `+ Новый диалог` / `New chat` opens `/` lazily without creating empty `New conversation` rows; `ListSidebarConversations` and `/api/sync` omit 0-message drafts, and `GetOrCreateEmptyDraft` reuses the latest empty non-pinned draft on direct form submissions.
- **Unified Topbar & Clean Welcome Composer:** `.chat-topbar` (project folder popover + model picker) now renders consistently in the same position across both empty welcome and active chat views, while `.composer-welcome` keeps only `+` (left) and mic/send (right) matching the active composer.
- **Compact Folder Project Trigger & Mobile Fixed Popovers:** Replaced the text `"Без проекта"` `<select>` with a `32px`-high folder popover (`#akes-project-btn`, `32x32px` icon button when unset, accent highlight + 130px ellipsis label when active). On mobile (`<= 820px`), both `.project-popover-top` and `.model-popover-top` open with `position: fixed` (`z-index: 120`) positioned below the trigger button so they are never clipped or overlapped.
- **Vertical Centering of Welcome Screen:** Centered `.chat-welcome` vertically inside `.chat-main` (`flex: 1`, `justify-content: center`, `padding-bottom: 6vh`) across desktop and mobile viewports.

## [0.4.0] - 2026-12-01

### Added
- **Native Local Execution Runtime (`internal/execruntime`):** Local Python 3, Go, and Bash code execution directly inside the conversation Tool Loop (`workspace_create`, `file_read`, `file_write`, `code_execute`, `workspace_list`) without extra LLM calls, backed by SQLite migration `migrations/020_execution_runtime.sql` (`exec_workspaces`, `code_executions`, `execution_artifacts`).
- **Scoped Workspaces & Artifact Delivery:** Supports `temporary` (TTL-cleaned), `conversation` (multi-turn persistent with SHA-256 disambiguated attachment staging in `inputs/`), and `project` workspaces protected by `os.Root`, `SafeJoin`, `IsSensitivePath`, and reserved `akes_exec_*`/`.akes_exec_*` filename guards. Registers generated files and serves them via user-isolated `GET /artifacts/{id}` (`CSP: default-src 'none'`, `nosniff`, attachment disposition).
- **Capability Diagnostics & Tool Interop:** Added `GET /api/execution/capabilities`, execution runtime readiness in `akes doctor`, live Seatbelt `xcrun --find python3` resolution on macOS, and `buildWireToolMaps` wire tool-name disambiguation in `internal/llm/openai.go`.

### Security & Fixes
- **Strict Default-Deny OS Sandboxes (`F1`):** Removed `bwrap --ro-bind / /` and macOS Seatbelt `(allow default)` in `internal/security/sandbox.go`, replacing them with explicit OS/toolchain read allowlists, minimal non-secret `/etc` mounts, and empty-`$HOME` resistance.
- **Resource Limits & Process Cleanup (`F2`):** Added Linux `systemd-run --user --scope` cgroup wrapping when available, Docker `--memory-swap` parity, and a cross-platform 100ms descendant RSS/process-count watchdog (`limits_unix.go`) with full process-tree `SIGKILL` cleanup.
- **Tool Loop & UI Status Fixes (`F3`–`F7`):** Preserved edit → re-execute `script_path` cycles in `conversation.Service` without disabling genuine infinite-loop guards; propagated non-completed / non-zero `code_execute` failures accurately across live SSE and reloaded chat history; aligned Registry timeout with `MaxTimeoutSeconds`.

## [0.2.2] - 2026-11-30

### Added
- **Core Hardening & Context Optimization:** Multi-phase context compression (zero-LLM historical tool output pruning + incremental rolling summarization preserving G8 single-request plain chat), `Stable / Context / Volatile` prompt layering with provider-aware `prompt_cache_key`, `conversation.search` tool over SQLite FTS5, and pre-execution shell content inspection (`InspectExecCommand`).
- **Skills & Reliability:** User-isolated, versioned procedural skills (`migrations/012_skills_and_todos.sql`, `skill.list`/`view`/`save`/`archive`), `FallbackProvider` + `ResolveRoleFallbacks` respecting `local_only` and `allow_paid_auto_fallback`, and `conversation.clarify` / `conversation.todo_update` tools.
- **Autonomy & Integrations:** Pure-Go SSRF-safe JSON-RPC 2.0 `MCP Client` (`mcp.servers` config, `AccessExecute` default for non-allowlisted tools), SQLite-backed `Scheduler` (`migrations/013_scheduler.sql`, `schedule.*` tools, background lifecycle in `Application`), read-only subagent (`conversation.delegate_readonly`), and fail-closed `TelegramGateway` (`telegram` config, persistent per-chat conversation).
- **Documentation & Governance:** Migrated all project, architecture, verification, and decision documentation to English aligned with `agent-starter-kit`.

## [0.2.1] - 2026-11-30

### Added
- Automatically retrieve relevant messages across the user's completed conversations on every turn, without tool calling; inject source message and conversation IDs into context.
- Include a local overview of all completed conversations, with rolling summaries or short extracts from original messages when no summary exists.
- Search Russian conversation history using character trigrams to tolerate inflections and common spelling errors.
- Batch-refresh stale conversation summaries asynchronously with a distinct configured `memory` profile; generate memory candidates in the background without treating them as confirmed facts.
- Advance rolling-summary watermarks by SQLite rowid in 200-message batches so long conversations continue past the previous window.
- Add retrieval diagnostics with source, result count, elapsed time, estimated tokens, and explicit errors.

### Fixed
- Invalidate rolling summaries on message rollback, surface technical retrieval failures, and instruct the assistant not to invent memories or claim unperformed searches.

## [0.2.0] - 2026-11-29

### Fixed (G8 readiness audit)
- Kept ordinary chat to one model call, removed the obsolete Vision model switch, and filtered specialist assignments out of automatic chat model options.
- Added PDF page coverage, arbitrary page access, seekable timestamped video frames, and persisted media evidence metadata.
- Made the shared NVIDIA RPM and concurrency configurable and applied Retry-After as soon as response headers arrive.
- Distinguished active, inactive, unverified, disabled, and unavailable slot states.

### Added (G8 — Capabilities Pipeline & Provider Presets)
- Added per-user opt-in capability settings, per-chat mode, local-only chat, and NVIDIA Free v1 with synthetic endpoint checks and independent model assignments.
- Added local-first document and video processing, dedicated Vision, Parse, ASR and translation adapters, authorized history reanalysis, and scoped SQLite caching.
- Added a shared NVIDIA credential queue with bounded retries, usage accounting and SSE progress.

### Fixed (G7 Final Patch)
- **DEF-G7-007 (Token/Cost Budget Reservation):** Wired pre-call token estimation into `meteredProvider` (`llm.UsageHook.CheckAndReserve` -> `ReserveBudgetWithEstimate`) to block concurrent `MaxTokens` overruns against real mock LLM requests.
- **DEF-G7-008/009 (SSE-Independent Revocation):** Added background `authWatcher` in `Application` polling `users.auth_version` and `status` in SQLite so cross-process `akes set-password --user` cancels active LLM/conversation/task operations even without an open browser SSE stream.
- **DEF-G7-012 (Unified User Storage Quota & UI):** Fixed `/admin` `max_storage_mb` input to render MB (`bytesToMB`) instead of raw bytes, and accounted `attachments`, `repositories`, `workspaces`, and `artifacts` per user via `storage.UserStorageBytes`.
- **Backup Policy:** Stripped `encrypted_credentials` from default SQLite backups (`BackupSnapshot` / `CreateFullBackup` without `--include-secrets`) while preserving `provider_connections` metadata with `status = 'auth_required'`.

### Fixed (G7 Final Remediation & Acceptance Gate NEW-G7-001–008)
- **P0 Isolation & Context (`NEW-G7-001`, `NEW-G7-002`, `NEW-G7-005`):** Enforced ownership in `Runner.CancelTask` before accessing `r.cancels`; preserved `user_id` and cancellation in `StartTurnAsync` and `ProposeFromTurn`; wired `supervisor` role resolution; removed global LLM/ASR fallbacks when `user_id` is empty; re-validated `ValidateUserLocalPath` in `resolveRepoDir` and `prepareWorkspace` and disabled `submodule.recurse` / `protocol.file.allow` in `git.Clone`.
- **Network, Config & Backup (`NEW-G7-003`, `NEW-G7-006`):** Enforced `AllowedLocalEndpoints` at connect time and redirect in `security.NewSafeHTTPClient`; switched `github.Client` to `NewSafeHTTPClient`; synchronized `a.Config`/`a.ASR` reads via `currentConfig()`/`getASR()`; removed `POST /settings/backup` from the web UI (host-owner CLI only).
- **Budgets, Quotas, Revocation & Limits (`NEW-G7-004`, `NEW-G7-007`, `DEF-G7-008/009`, `DEF-G7-011`):** Added migration `008_budget_reservations_and_auth_version.sql` for SQLite-persisted atomic `ReserveBudget`/`CommitReservation` enforcing user and connection budgets jointly, external CLI `usage_events` (`unknown`), and `UpsertQuota` hook; added cross-process `auth_version` revocation detection on SSE streams; allowlisted `akes cli-login` adapters; enforced per-user attachment storage quota and atomic `MaxConcurrentTasks`.
- **Setup Wizard, Connection Edit & Docs (`NEW-G7-008`, `DEF-G7-014/015`):** Added 6-step Setup Wizard (`/onboarding`), `POST /providers/{id}/update` connection editing, and updated `README.md`.

### Fixed (G7 Independent Audit Remediation DEF-G7-001–DEF-G7-015)
- **DEF-G7-001..005, DEF-G7-010 (P0 Security & Isolation):** Confined project `local_path` to `repositories/<user_id>` (`projects.Service.SetRestrictLocalPath`); fixed IDOR on `GET /tasks/{id}/diff|log|review`, `ListExecutions`, `ListEvents`, `LatestForRevision`, and `POST /api/conversations/{id}/stop`; restricted `POST /settings` and `POST /settings/backup` to Admin (disallowing sandbox disable in multi-user UI and synchronizing `a.Config`); wired `security.NewSafeHTTPClient` + userinfo rejection into `OpenAIClient` and `OpenAIASR` with admin-governed `execution.allowed_local_endpoints`; added single-use `.akes.bootstrap.token` for `/setup`.
- **DEF-G7-006..007 (Runtime Provider & Usage Integration):** Wired unified per-user `llm.Manager.ResolveForRole` + `UsageHook` (`ReserveBudget`/`CommitReservation`) across Conversation, Vision, Memory, Native Writer, Critic, and ASR without global fallbacks; added `UpsertQuota`/`ListQuotas` and retention pruning.
- **DEF-G7-008..015 (Auth, Revocation, CLI, Admin, UI & Docs):** Updated `akes set-password --user` for SQLite `users` + session revocation; added immediate SSE/LLM termination on user block/session revoke; removed host `$HOME` fallback in `sandbox.go`, added `akes cli-login --user` and `/agents/{name}/revoke`; added admin re-auth on block/revoke/limits, per-user/system limits UI, key-less LAN local model support, `NeedsRehash` on login, and updated `configs/akes.example.yaml`, `SECURITY.md`, and `docs/state.md`.

### Added (G7 — Lightweight Multi-User, Providers, Authentication & Usage Management)
- **G7.0 Preparation & Crash Recovery:** Added `docs/provider-management.md`, `ADR-014`, `ADR-015`, and crash-safe `.restore-journal.json` recovery in `internal/storage/bundle.go` + `storage.Open` (`TestRestoreFullBackupCrashRecovery`).
- **G7.1 Lightweight Multi-User & RBAC:** Added migration `005_multi_user.sql`, `internal/users/` (`admin` and `user` roles only, last-admin block protection, idempotent `MigrateSingleUser`), 15-char minimum passphrase policy, per-account+IP login rate limiting, forced password change on temp passwords, `/account` (password change + session revocation with re-auth), minimal `/admin` panel (Users, System CPU/RAM/disk/SQLite, Aggregate Usage without private content, Maintenance), and strict `user_id` isolation across `projects`, `conversations`, `messages`, `memory_entries` + FTS5, `tasks`, `approvals`, `task_executions`, `task_reviews`, `attachments` (per-user SHA-256), SSE streams, worktrees, artifacts, and isolated per-user `cli_home/<user_id>` in `bwrap`/`sandbox-exec` (`tests/multiuser_test.go`).
- **G7.2 Personal Connections, Local Models & Credential Vault:** Added migration `006_providers_and_profiles.sql`, `internal/providers/` (presets for NVIDIA NIM, OpenAI, Gemini, DeepSeek, Qwen, GLM, Kimi, MiniMax, Custom API, Ollama, LM Studio, llama.cpp), AES-256-GCM `internal/security/vault.go` (master key separate from SQLite/backups), and `internal/security/ssrf.go` (connect-time IP check against DNS rebinding, metadata endpoint block, cross-origin redirect `Authorization` strip, explicit local-network policy); removed default NVIDIA pre-activation from `config.Default()`.
- **G7.3 Onboarding, Settings & In-Chat Switching:** Added skippable personal onboarding banner, API/Local/Role Routing UI in `/settings`, and independent in-chat Model & Executor selectors (`POST /conversations/{id}/model`, `POST /conversations/{id}/executor`) with `Task -> Conversation -> Project -> User` inheritance.
- **G7.4 Subscriptions & Official CLI Auth:** Added truthful `BuiltinSubscriptions` matrix (`internal/providers/subscriptions.go`) separating `cli_only` / `api_separate` / `unsupported` without browser-cookie scraping, and per-user isolated CLI auth detection (`internal/agents/user_auth.go`, `user_cli_agents`).
- **G7.5 Independent ASR, Vision & Normalization:** Wired per-user `asr`, `text_norm`, and `vision` role profiles (`internal/app/providers_handlers.go`) with capability enforcement (`ErrVisionUnsupported`) and raw-transcript fallback.
- **G7.6 Usage & Budgets:** Added migration `007_usage_and_quotas.sql` and `internal/usage/` separating `provider_reported`, `estimated`, and `unknown` cost events, per-user/connection soft-warning and hard-stop budgets (`block_unknown_cost`), and UI in `/settings`.

### Fixed (Independent Audit Remediation DEF-001–DEF-010)
- **DEF-001 (Native Executor Budget Semantics):** Split `AutonomyBudget.ExecutionExhaustionReason()` from scheduling checks so initial execution runs even with `max_corrections=0` and the final scheduled correction (`MaxCorrections/MaxCorrections`) executes identically for Native and External CLI.
- **DEF-002 (Mandatory Critic Review & Re-review):** Blocked tasks when Critic is unavailable/missing API key or fails validation (`approved_revision_id` stays empty, `PublishTask` strictly requires a `review.DecisionApprove` record matching `spec_hash` and `revision_id` with no bypass); added `Runner.RetryReview` and `POST /tasks/{id}/retry-review` to re-run Critic without re-running Writer.
- **DEF-003 (CLI Adapter Verification):** Verified installed CLI flags (`codex`, `opencode`, `claude`, `pi`, `omp`, `agy`) and updated `Detect()` to probe `--help` dynamically before setting `CapabilitiesVerified=true`.
- **DEF-004 (Persistent Autonomy Budget):** Added migration `004_audit_fixes.sql` (`llm_calls_used`, `tokens_used`, `tokens_unknown`, `elapsed_seconds` on `tasks`) so budget consumption persists across restarts, `SwitchExecutor`, and `UpdateDraft`.
- **DEF-005 & DEF-006 (Sandbox `$HOME` & `WorkingDir` Isolation):** Replaced host `$HOME` with an isolated per-execution `HOME` in `bwrap`, `sandbox-exec`, and `docker` (denying host `$HOME` reads in Seatbelt/bwrap and exposing only explicit adapter auth subpaths for external CLIs); added validated `SandboxSpec.WorkingDir` passed to `--chdir` (`bwrap`) and `-w` (`docker`).
- **DEF-007 (Config Overrides):** Changed `RuntimeOverrides` booleans to `*bool` so omitted fields in `akes.runtime.yaml` preserve defaults/YAML values while explicit `false` overrides cleanly; added `MaxCorrectionsSet` in `tasks.DraftInput`.
- **DEF-008 (Graceful Shutdown):** Tracked background `RunTurn` and `ProposeFromTurn` goroutines in `conversation.Service` (`Shutdown(ctx)`), drained `Conversation` + `Runner` concurrently in `Application.Close()` and `runServe`, and skipped `Store.Close()` (running only a bounded `CheckpointWAL`) if background workers exceed the shutdown timeout so SQLite is not closed under active goroutines.
- **DEF-009 (Full Backup & Restore Bundle):** Added `CreateFullBackup` / `RestoreFullBackup` (`.tar.gz` with `manifest.json`, SHA-256 checksums, `akes.db`, `attachments/`, `repositories/` including local-only repos and uncommitted changes, `artifacts/`, `workspaces/`, sanitized `akes.yaml`, and `akes.runtime.yaml`), transactional staged swap + rollback on restore failure, and `.db`-only snapshot compatibility.
- **DEF-010 (Web UI Completeness):** Exposed task specification fields (`requirements`, `acceptance_criteria`, `constraints`, `forbidden_actions`, `linked_decisions`, `max_corrections`), `Retry Review`, `AutonomyBudget` & Critic verdict on `/tasks`; project `preferred_agent` & `checks_json` on `/projects`; budget & optional `vision`/`memory` profile fields on `/settings`; deduplicated `Version` in `layout.html`; validated and persisted settings atomically before applying to the running app (returning `400`/`500` and preserving prior config on error).

### Added (Growth Roadmap — Completed G1–G5; G4b & G6 Deferred)
- **G5 Memory Evaluation Benchmark & Retrieval Tuning:** Added reproducible RU/EN retrieval benchmark suite (`internal/memory/benchmark_test.go`) covering §8.2 scenarios; added RU/EN stopword filtering and bilingual technical aliases (`expandSearchTokens`), provenance/title ranking boost prioritizing user-confirmed decisions and verified facts over model assumptions, candidate defaulting for `critic`/`agent` saves, `Source`/`Status` propagation in `contextbuilder.MemorySnippet`, and `from_time`/`to_time` support in `memory.search`.
- **G4a Batch ASR Hardening & RU/EN Technical Prompting:** Added server audio size/extension guards (`.webm`/`.m4a`/`.mp4`/`.ogg`/`.wav`/`.mp3`/`.flac`/`.aac`), transient `429`/`5xx` retries, and sanitized bilingual technical vocabulary prompting (`internal/speech/prompts.go`, adapted from NYX Vox); separated `RawText` and optional `NormalizedText` with deterministic preservation checks for numbers/negations/length (`FormattingFallback` on violation/unavailability); added `MediaRecorder.isTypeSupported` codec selection, 5m auto-stop, and abort support in `web/static/app.js`.
- **G3 CLI Adapters Maturity & Process Identity:** Added migration `003_growth_g3.sql` (`process_fingerprint`, `cli_session_id` on `task_executions`); implemented platform OS process identity verification (`internal/security/process_identity*.go`, adapted from TALOS) before process kills; hardened `BuildCleanEnv` against loader/interpreter env vars (`LD_PRELOAD`, `DYLD_INSERT_LIBRARIES`, `PYTHONPATH`, `NODE_OPTIONS`, etc.); added `ClaudeAdapter`, structured JSON/auth/rate-limit CLI event parsing (`internal/agents/events.go`) into `task_events`, and honest per-executor `VerificationMatrix` on `/agents`.
- **G2.2 Native Coding Executor:** Added built-in `runNativeAttempt` writer loop (`internal/execution/native.go`) using isolated `WorkspaceToolbox`, `SupportsTools` gate, specification-preserving context compaction, loop guard, and `AutonomyBudget` accounting; added `ExecutionConfig.DefaultExecutor` (`auto`/`native`/CLI) with automatic fallback to Native when external CLIs are missing (`Runner.resolveExecutor`), Web UI executor selection on `/agents`, `/tasks`, and `/settings`, and zero-CLI E2E coverage (`g2_native_test.go`).
- **G2.1 Workspace Write, Patch & Exec Tools:** Added `DefinitionsForAccess` filtering to isolate Conversation Agent Loop (`READ+PREPARE` only) from execution tools; implemented confined `WorkspaceToolbox` (`internal/execution/toolbox.go`) with `os.OpenRoot`, `AllowedScope`, `.git`/secret blocking, `expected_sha256` optimistic concurrency (`fs.create`, `fs.write`, `fs.apply_patch`, `fs.mkdir`, `fs.move`, `fs.delete`), workspace-scoped read/git tools, and allowlisted sandboxed `exec.run`/`exec.status`/`exec.cancel` (`Setpgid`).
- **G1.3 Correction Loop, Autonomy Budget & Stagnation Guard:** Added automated bounded `Writer -> Verification -> Critic -> Correction` loop (`internal/execution/runner.go`, `stagnation.go`), scoped correction packets, `AutonomyBudget` (`max_corrections`, LLM calls, tokens, duration), `StagnationTracker` (unchanged `patch_sha256`, A->B->A oscillation, repeating findings), single-writer workspace locking, `SwitchExecutor` (`POST /tasks/{id}/switch-executor`, `task.switch_executor`) preserving spec/worktree/budget across restarts, Critic review visibility in `task.status`/`task.result`, and automated G1 acceptance tests (`g1_scenarios_test.go`).
- **G1.2 Sandboxed Project Checks & Critic Review Contract:** Added allowlisted deterministic project check execution (`internal/projects/checks.go`, `internal/execution/checks.go`, `project.set_checks`) isolated via `security.WrapCommand`; implemented `internal/review` Structured Review Contract validator (strict schema, mandatory criterion coverage, out-of-scope backlog routing, ground-truth approval blocking), isolated LLM `Critic`, immutable `task_reviews` persistence (`GET /tasks/{id}/review`), and post-review `RevisionID` verification in `Runner` & `PublishTask`.
- **G1.1 Spec & Revision Identity:** Added migration `002_growth_g1.sql`; normalized stable `REQ-XX` and `AC-XX` identifiers on task requirements/acceptance criteria; added `ForbiddenActions` and `LinkedDecisions` to task specification & `spec_hash`; implemented canonical `RevisionSnapshot` (`RevisionID` + `PatchSHA256`, fail-closed on size cap) in `internal/git/revision.go` (adapted from TALOS); bound `PublishTask` to verified live `RevisionID` (`ErrRevisionMismatch` on post-verification mutation).

### Fixed & Hardened (Post-v0.1.0 Stabilization)
- **Security:** Bumped Go toolchain baseline in `go.mod` to `1.26.11` (`govulncheck` clean); enforced `os.OpenRoot` + symlink target checks in `fs.*` tools; hardened `bwrap`, `sandbox-exec` (isolated `TMPDIR` and realpath resolution), and `docker` (`--pids-limit`); disabled Git hooks/fsmonitor (`core.hooksPath=/dev/null`, `core.fsmonitor=false`) and verified `.git` file integrity in worktrees; added `Origin` checks on state-changing HTTP requests; removed external CDN HTMX dependency; persisted auto-generated `auth.session_secret` in SQLite `settings`.
- **Execution & Memory:** Fixed `memory.RetrieveRelevant` project isolation (`GlobalOnly`); surfaced FTS5 query errors and tokenized `SearchMessagesFTS`; added process-group (`Setpgid`) termination on cancel/timeout; included untracked files in `WorktreeDiff`; prevented false `completed` on zero Git changes; diagnosed unborn `HEAD` clearly; serialized `ApproveAndEnqueue` and `PublishTask`; added `GET` retry/pagination in GitHub client.
- **Operations & UI:** Changed `akes set-password` to no-echo TTY / `--stdin` (rejected `argv`); added `akes.lock` (`flock`) to prevent `restore` while `serve` is running; made `backup` atomic via `.tmp` + `Statfs` space check + `--force` conflict guard; enforced `max_storage_bytes` quota and `workspace_retention_days` cleanup; loaded persisted `akes.runtime.yaml` on startup; added SSE auto-reconnect on page reload, MIME-aware ASR filenames with retry preservation, and `Reopen Draft` task button.
- **Docs:** Added [docs/growth-roadmap.md](docs/growth-roadmap.md) as the unified stabilization and growth plan.

## [0.1.0] - 2026-11-28

### Added
- Initial vertical slice of **AKES — Personal AI Harness**.
- Pure-Go SQLite (`modernc.org/sqlite`, `CGO_ENABLED=0`) storage with WAL, foreign keys, versioned migrations, `VACUUM INTO` backups, and restore command.
- Bilingual (RU/EN) FTS5 (`unicode61` + `trigram`) search over both `memory_entries` and original conversation `messages`.
- Single-user authentication with PBKDF2-SHA256, SQLite-backed sessions, CSRF protection, login rate limiting, and secret redaction.
- OpenAI-compatible LLM adapter with NVIDIA NIM defaults, streaming SSE, tool calling, vision routing, and bounded retry/rate-limit handling.
- Dynamic Context Manager with token budgeting, prompt-injection security boundary, and discussion summarization.
- Server-enforced Tool Registry (`memory.*`, `project.*`, `fs.*`, `git.*`, `github.*`, `task.*`, `agent.*`) with JSON schema validation, timeouts, truncation, and audit logging.
- Project Manager with safe Git sync (dirty/diverged detection, commit SHA pinning) and GitHub REST API client.
- Task finite state machine, `spec_hash`-bound approvals, atomic SQLite worker queue, crash recovery (`interrupted`), isolated Git worktrees, fail-closed OS/container sandboxing (`bwrap`, `sandbox-exec`, `docker`), CLI adapters (`codex`, `opencode`, `pi`, `omp`, `agy`, `generic`), and diff/scope verification.
- Responsive light/dark Web UI (RU/EN), PWA manifest and static-only service worker, safe attachment uploads with SHA-256 deduplication, and OpenAI-compatible ASR voice transcription.
- GitHub Actions CI (`ci.yml`) and release (`release.yml`) workflows, systemd unit (`deploy/akes.service`).
