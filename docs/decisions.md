# Architecture Decision Records (ADR) — AKES

## ADR-041: Effective Context Limit Resolution

**Date:** 2026-12-14

**Status:** Accepted

### Context

The context budget was derived solely from the provider connection's `context_limit`, which defaults to 32768 when empty. Modern models vary widely (128k–1M tokens), so per-connection defaults systematically under-budget long turns and reject them with an opaque context-limit error that was not persisted in history.

### Decision

- Resolve the effective limit per selected model — for any provider and any model — with the priority: that provider's catalog entry in `provider_models` > connection `context_limit` > legacy default. No per-vendor hardcoded windows; the source of truth is the provider's own `/models` response for the exact model id the user selected. Catalog parsing accepts `context_length`, `max_model_len`, `context_window`, and `max_context_length`; a successful catalog check persists the window immediately inside `CheckConnectionCatalog`, so resolution never depends on a caller remembering to save.
- New connections created without a manual limit adopt the catalog value for their model after the initial catalog check; the form field remains a manual override.
- Mandatory user text is never silently truncated by the builder. When mandatory context exceeds the effective budget, the turn fails with estimated vs. limit token counts and the error is persisted as an assistant message. Summary-based compaction of old history already exists in the builder (`NeedsSummary`); deeper token-economy optimization is deferred to a separate task.

### Consequences

(+) Long posts fit models with large windows; errors are honest and remain visible after reload.

(-) Providers that advertise a window the endpoint does not enforce may still reject oversized requests server-side; catalog values then need a manual correction on the connection.

## ADR-040: Incremental Content Streaming with Holdback Validation

**Date:** 2026-12-13

**Status:** Accepted

### Context

Assistant content was buffered server-side until the end of a model step (Response Guard), so the web UI showed only `thinking` live and the full answer arrived in one terminal `done`. Users saw a long blank wait on slow models.

### Decision

- Forward provider content deltas to the SSE client immediately, but only after the incremental `llm.ContentStreamFilter` releases a safe prefix: known `<|...|>` markers are stripped, unknown markers abort via `Invalid`, and a trailing partial marker (`<`, `<|unk...`) is held back across chunks.
- Enforce the existing 256 KiB response cap on the raw accumulation during streaming; on overflow or an unknown marker, abort the provider stream, emit `replace{""}` to reset the client buffer, and take the terminal error path. Nothing from a rejected response is persisted.
- Keep the final `SanitizeSpecialTokens` check and terminal `done{content}` as the authoritative reconciliation: the DB-stored sanitized text always wins over accumulated deltas.

### Consequences

(+) Users see the answer being written; partial-response-on-error behavior is unchanged for valid partials.

(-) A response rejected late (unknown marker / oversized) may have been briefly visible before `replace` clears it; the client never renders raw protocol markers.

## ADR-038: Provider-Bound Tool Schema Sanitization

**Date:** 2026-12-12

**Status:** Accepted

### Context

MCP servers advertise JSON Schemas with explicit `null` constraint values (`required: null`, `enum: null`, `items: null`, nested nulls). The fail-closed validator rejected the whole tool set at registration, discovery, and request time, so a single malformed third-party schema disabled the entire agent loop and surfaced provider `400` rejections (`null is not of type "array"`).

### Decision

- Sanitize provider-bound tool schemas instead of failing the turn: `llm.SanitizeToolSchema`/`SanitizeToolDefinitions` drop null keyword constraints or replace null subschemas with permissive defaults, and every repair is reported as a `ToolSchemaIssue` for diagnostics. Nested subschemas without an explicit `type` remain valid; function parameter roots must be `object` schemas.
- Registry stores sanitized parameters; `buildPayload` sends only sanitized definitions; the conversation loop sanitizes the outgoing set and logs repaired paths.
- Only unrepairable definitions fail fast (missing function name, type conflict, unsupported schema type). MCP discovery defaults a missing `inputSchema` to an empty object schema instead of aborting registration of all tools.

### Consequences

- One malformed MCP schema no longer disables unrelated tools or the agent loop. Sanitization is semantics-preserving for valid schemas: valid definitions pass through unchanged.
- Over-permissive repairs are bounded: null keywords impose no constraint by definition, so dropping them cannot widen accepted arguments beyond what the schema actually constrains.

## ADR-039: UTC Instants with Configured Timezone Interpretation

**Date:** 2026-12-13

**Status:** Accepted

### Context

Stored timestamps are already correct UTC instants (TEXT RFC3339/RFC3339Nano with `Z` in SQLite, written via `.UTC()`), so migration of existing time columns is neither needed nor desirable. The problems are interpretation: `HH:MM` schedules mean UTC wall-clock (`scheduler.ParseNextRun`), `@daily` means "+24h from creation", the LLM prompt shows the server OS local time, chat grouping ("Today") uses the server calendar date, and several templates print raw UTC strings. A timezone must therefore be a presentation/schedule-interpretation layer over UTC instants, never a storage change.

### Decision

1. **UTC stays the storage and comparison truth.** All existing time columns keep their formats; lexical SQL comparisons stay valid because each column is written in a single format. No migration in this step.
2. **One effective-zone resolver** (`internal/timezone`), returning `Resolution{Location, IANAName, Source, Err}` so callers can distinguish "explicitly configured" from "inherited". Priority: (future per-user `users.timezone`, migration `027`) → `ui.timezone` (config YAML / `AKES_TIMEZONE` env / runtime override) → host `time.Local` → UTC. The resolver interface is `LocationForUser(ctx, userID) (Resolution)`; the MVP implementation ignores `userID` and reads the live config, so adding the column later changes only the implementation. Explicitly configured zones are validated hard at startup (`LoadLocation` failure is a fatal config error, never a silent fallback); resolver errors are logged, not swallowed.
3. **Schedule interpretation in the effective zone.** `ParseNextRunIn`: `HH:MM` is wall-clock in the zone, `@daily` is the next local midnight, `@hourly` aligns to the next hour boundary, `@every` stays relative. All calendar arithmetic happens in `loc`; instants convert to UTC only at the end. DST policy is deterministic: nonexistent wall times (spring gap) resolve to the first valid instant after the gap, ambiguous times (fall fold) to the first occurrence; the day-scan search is bounded (max 5 days ahead, then error) so exotic zones cannot loop forever. Stored `next_run_at` remains a UTC instant.
4. **Zone changes recalculate future wall-clock schedules without duplicates.** On a timezone change, only enabled jobs whose `next_run_at` is strictly in the future and with no queued/running occurrence are recomputed from base `max(now, last queued/running scheduled_at)`; already-due jobs run once as-is and captured run records are never rewritten.
5. **Browser timezone is advisory only.** If no zone is explicitly configured, the browser-detected zone may be offered as a one-click suggestion. If a zone is set and the browser disagrees (travel/VPN/second device), AKES shows a soft prompt and never silently overwrites the setting.
6. **Behaves as documented upgrade:** on a desktop with no explicit zone, `HH:MM` changes from UTC wall-clock to host-local wall-clock once this lands. On a UTC server (VPS/container) nothing changes. The embedded tzdata (`import _ "time/tzdata"`) guarantees zone lookup in minimal containers without system zoneinfo.

### Reserved future step (migration 027)

When real multi-user deployment needs it: add `users.timezone TEXT NOT NULL DEFAULT ''` (empty = inherit), a profile selector, and per-user resolution in the same resolver interface. No scheduler or prompt call-site changes are expected.

### Invariants

Sessions, grants, TTLs, retention and all instant/duration logic are untouched — they are zone-independent. The LLM is never the authority for time; the prompt date string is advisory context only.

### Consequences

(+) "Every day at 09:00" means 09:00 where the owner lives, across DST; the LLM sees local date+time+zone next to full UTC and stops erring at day boundaries; no data migration, no storage format change.
(-) Until migration 027, all users share the single configured zone. Zone changes require posting a settings update (no process restart).

## ADR-037: Durable Automation Runs and Telegram Notifications

**Date:** 2026-12-10

**Status:** Accepted

Store scheduled occurrences and advance their schedules in one SQLite transaction. Drain queued occurrences after restart. Mark an already-started occurrence interrupted after process loss because tools may have produced side effects. Run different jobs with bounded concurrency, with at most one unfinished occurrence per job. Store the result reference and the notification outbox item in the same completion transaction. Retry notification delivery independently with a finite retry budget. Telegram has no idempotency key for sends, so an ambiguous response can result in a duplicate message.

Pair an authenticated AKES account with a Telegram private chat using an expiring one-time code. Pairing grants notification delivery only. The existing inbound Telegram allowlist retains its authority over chat and approval commands. Notification delivery is opt-in per automation, with a choice of status only or a short redacted excerpt. A disconnected destination cannot receive queued messages. Preserve existing job definitions and UTC schedule semantics. This follows the design manifest's SQLite source of truth and interruption policy for work with possible external side effects.

## ADR-036: Server Update Recovery and macOS Release Signing

**Date:** 2026-12-10

**Status:** Accepted

### Context

The server could replace its executable without a usable rollback copy, and a replacement process could fail during startup. The macOS updater previously re-signed the archive after extraction, discarding the release publisher's signature.

### Decision

- Require the previous executable to be copied and synced before replacement. Treat the first start as a trial until the listener binds, SQLite responds, and application startup completes. Recover from an OS launch error or a reported trial startup error by restoring and relaunching the previous executable.
- On a trial startup error, compare the SQLite migration ledger with its pre-update value before relaunching the previous executable. Recovery never rewrites the database. A changed schema requires a compatible backup and deliberate restore.
- Suspend automatic upgrade retries in the recovered process. Keep manual retry available.
- Support Developer ID signing and notarization in the macOS release job when configured. Verify and preserve the extracted application signature in the updater.

### Consequences

- This keeps the standalone server update path usable without an external supervisor. Recovering a process killed or hung during startup still requires external supervision.
- The signed macOS release path requires Apple credentials provisioned on the release runner. Ad hoc packages remain supported.

## ADR-035: Chat-First Workspace Areas, Agent Runs, and Visible Automations

**Date:** 2026-12-08
**Status:** Accepted

### Context

AKES is primarily a personal remote workbench operated through conversation, not a collection of unrelated CRUD pages. The user needs to create or clone projects into named Work/Personal/Experiment areas, continue in the activated project, supervise background coding runs, and manage recurring automations without conflating these with coding tasks. Existing primitives partially cover this flow (`project.create`, `project.clone`, conversation project binding, isolated task execution, and a SQLite scheduler), but workspace grouping and scheduler management are not cohesive or sufficiently visible.

### Decision

1. Keep chat as the primary entry point for questions, project setup, task creation, and automation authoring. `/tasks` is a run monitor, not the preferred task-entry form; retain manual task creation only as a secondary/fallback path.
2. Represent user areas (for example Work, Personal, Experiments) as actual named directories under that user's existing repository root. In the first implementation, derive project grouping from the canonical path relative to the user root instead of introducing a duplicate project category field. Existing projects at the root appear in an ungrouped/default area. Never infer or create arbitrary host roots; use the validated per-user root or a user-named path that passes current project/policy checks.
3. Keep each project as an independently registered repository/folder. Chat-created projects must be registered and explicitly bound to the conversation after creation/clone; only then should project tools and instructions apply. Project bootstrapping from a selected GitHub template/repository is explicit; existing contents are never overwritten silently.
4. Add a dedicated, user-scoped automation management view over the existing scheduler: create/edit or pause/delete jobs, show schedule, next/last run and status, and provide links to generated conversations/tasks. Unattended jobs never inherit attended direct-user intent, cannot mint grants, and retain current policy/approval/sandbox boundaries. A durable per-run record is required before claiming full execution history.
5. Keep code-agent runs distinct from scheduled automations. Runs expose task status, executor, progress/evidence, diff, logs, cancellation, and any pending user action. A user clarification must not silently become an execution grant; durable pause/resume-on-reply is a separate task-state design and must be specified/tested before changing the task FSM.
6. Make memory/history lifecycle understandable and user-scoped: show provenance and lifecycle status, default memory browsing to active items, make archive reversible, and distinguish it from deletion. Any bulk-clear action must be explicit, scoped to the current user, auditable, and confirm the exact target before execution; retain the existing soft-delete/no-auto-restore semantics unless a separate data-retention decision changes them.
7. Keep settings centralized for system/provider/integration configuration; project pages manage project placement and repository/account selection rather than duplicating global credentials. Explain that CLI executable discovery and per-user isolated CLI authentication are separate states.
8. Do not pass CLI “YOLO”, bypass-permissions, or equivalent blanket flags to obtain unattended execution. CLI-specific permission behavior remains subordinate to AKES' spec-bound approval, verified worktree, fail-closed OS/container sandbox, and separately gated publication. A non-interactive adapter may avoid redundant prompts only within those server-enforced limits.

### Invariants

- Per-user filesystem roots, project ownership, policy checks, worktrees, task/spec approvals, and fail-closed sandboxing remain authoritative.
- Direct chat intent may authorize only the exact, bounded attended action supported by a typed adapter. Scheduler, delegated, retrieved, or project-sourced content never supplies fresh user authority.
- Project creation/clone/activation are separate observable steps; failure or ambiguity must not leave the chat silently bound to the wrong project.
- Clearing memory/history never crosses user boundaries; publication, external writes, and irreversible actions retain their existing explicit gates.

### Consequences

(+) One chat-first workflow covers project bootstrap and implementation, while run and automation views serve supervision rather than duplicate task authoring.
(+) Existing project paths and scheduler data can be reused; filesystem-derived areas avoid a redundant category migration initially.
(-) Area rename/move and project relocation semantics need careful path validation and must not silently move repositories.
(-) Full automation history and durable clarification/resumption need additional persisted lifecycle records and dedicated regression/security coverage.

> Registry of key engineering decisions for the AKES project (Personal AI Harness v0.1.0).
> Format: Context → Decision → Invariants → Consequences (+/-).

## ADR-026: Embedded Build Identity and Evidence-Based Host Diagnostics

**Date:** 2026-12-01
**Status:** Accepted

### Context

The application version exposed by CLI and `/healthz` did not identify the binary's source revision. Host facts were split among tools, some required read-only checks could not inspect the AKES user service, and the model could present unsupported resource or hostname claims.

### Decision

1. Keep the existing application version unchanged and expose one shared build identity containing version, source commit, UTC build timestamp, and VCS modified state. Read commit/modified state from Go's embedded VCS metadata, permit explicit linker values for commit and build timestamp, and return `unknown` when a field is unavailable. Do not equate VCS commit time with build time.
2. Surface the identity in `akes health`, `akes doctor`, `/healthz`, and service startup logs. Project build pipelines must enable Go VCS stamping and inject commit plus UTC build timestamp.
3. Add one `host.diagnostics` read-only tool for the current host and AKES process. It returns bounded structured resource, filesystem, systemd user-service, PID/start time, embedded identity, local health endpoint, SQLite integrity, and recent application error-count evidence. Unsupported or unavailable values are explicit.
4. Do not return log messages, prompts, credentials, or arbitrary filesystem content. Error diagnostics report counts and timestamps only. Probe `/healthz` only through a local loopback address derived from the configured listener.
5. On server-health requests, the assistant must use this tool and report only observed values; unavailable fields remain unknown. For public-source checks, read-only GET is a read operation; claims about current repository/CI/release state require fetched evidence.

### Invariants

The build version is not changed by this decision. Diagnostics are read-only and bounded. A model cannot turn absent metrics into a healthy status. VCS dirty state remains visible so a commit label cannot imply that the binary came from a pristine checkout.

### Consequences

(+) Operators can compare the running executable's build identity to GitHub without relying on repository descriptions or version tags.
(+) One factual snapshot makes host checks easier to complete and review while avoiding raw log disclosure.
(-) Build date is `unknown` for binaries built outside project build commands that do not provide the linker value.

## ADR-022: Event-Driven Decision Feedback and Dynamic Tool Routing

**Date:** 2026-12-01
**Status:** Accepted

### Context

Conversation decisions were batched at turn start. The `tool_routing` profile used a fixed category list, so it could not distinguish the tools actually registered and available after access, user-setting, and capability filters. Tool results then returned to the primary model without a Decision Service recommendation for the next iteration.

### Decision

1. Keep the versioned profile catalog, typed request/result contract, provider adapters, confidence thresholds, and fallback behavior provider-neutral.
2. Build `tool_routing` candidates from the current turn's already-filtered Tool Registry definitions. Rank the complete available inventory by lexical relevance and send at most 18 concrete tools plus `none` and `primary_model`, respecting the model adapters' 20-option limit. The `primary_model` option delegates selection to the normal LLM with its full current tool list when the relevant integration is outside the shortlist. This shortlist is recomputed per turn, so new tools and MCP integrations need no profile edit.
3. Give this routing request only the bounded current turn context, concise available tool names/descriptions, and existing permission summary. Do not send tool arguments, execution outputs, credentials, or the full registry. Local and Cloudflare providers receive the same typed candidate contract; Cloudflare's existing sensitive-data guard remains active.
4. Apply an accepted `tool_required=false` result by omitting tool schemas from an ordinary primary-model turn. An approved action continuation retains its granted tools and omits the contradictory `tool_required=false` hint so execution can resume. If the profile is uncertain, below threshold, or unavailable, retain the current filtered tool set as fallback. An accepted exact `tool_routing` result moves the selected available tool to the front of the primary model's definitions; it does not grant authorization or hide tools.
5. After an executed tool batch, batch `execution_strategy` with `step_completeness` over the same bounded, redacted result summary. Skip `step_completeness` when approval is still pending. Above-threshold results are exposed as advisory hints to the next primary-model iteration and as compact per-profile stage diagnostics. No additional inference round trip is added.
6. Tool Registry filtering, server-side authorization, deterministic command checks, task evidence, and completion gates remain authoritative. If the service is unavailable or uncertain, continue through existing primary-model behavior.

### Consequences

(+) Newly registered integrations enter routing automatically when relevant and available to the current turn. Tool-result feedback is visible and can inform continuation.
(+) Candidate count and context are bounded; ordinary turns without available tools omit tool routing, and no extra post-result inference runs when a tool loop did not execute.
(-) The Decision Model's recommendation remains advisory; the primary model and deterministic Core still decide whether/how to proceed.

## ADR-023: Scoped Terminal Grants and Execution-Stage Decisions

**Date:** 2026-12-01
**Status:** Accepted

### Context

Approval modes previously shared insufficiently distinct identity and lifetime semantics, and a single command grant could not safely cover a bounded group of filesystem operations. In addition, `tool_routing` had a fixed candidate catalog cap that could exclude relevant tools, and post-tool feedback did not use the existing step completeness profile.

### Decision

1. Keep final authorization in the Go Policy Engine. Decision Service output may inform the user-facing proposed scope but cannot issue or broaden a grant.
2. Persist `once` as no grant; scope `task` to an actual task ID or one conversation execution-scope ID; scope `session` to one conversation; scope `always` to the user and only operations accepted by `CanAlwaysAllow`. Persist finite mode-specific expiry, allowed commands, operation keys, resource roots, exclusions, and approved risk ceiling.
3. Revoke ordinary-chat task grants when their agent execution scope closes. Revoke real-task grants transactionally when the task enters completed, cancelled, failed, or interrupted status.
4. Support grouped grants only for the existing constrained filesystem command set. Require explicit resource roots, reject protected roots, symlink traversal, unsupported shell options, scope escapes, and attempts to remove the root itself. Execute grouped filesystem operations with `os.Root` without invoking a shell.
5. Shortlist at most 18 tools plus the `none` and `primary_model` candidates. The latter preserves reachability via the primary LLM's full filtered tool list for arbitrarily large registries.
6. After executed tool batches, batch `execution_strategy` with `step_completeness`; omit the latter while approval is pending. Both remain advisory and retain threshold/fallback handling and profile-level diagnostics.
7. Retain other currently unused profile contracts only where they would duplicate deterministic mechanisms or create unsafe authority: `context_relevance` duplicates bounded context selection; `memory_type`/`memory_durability` are unnecessary because memory proposals remain user-reviewed; `task_complexity` has no separate execution path; `approval_recommendation` duplicates shadow risk advice while Go policy decides; `evidence_relevance`/`acceptance_readiness` cannot replace artifact-backed task gates. Their contracts are reserved, not called speculatively on every turn.

### Invariants

Task/user identity, expiry, command set, risk ceiling, exclusions, and canonical resource root checks are evaluated by Go. Neural recommendations never grant permissions, authorize execution, or count as evidence that an action succeeded.

### Consequences

(+) Approval lifetime and scope are explicit, bounded, and distinct; grouped file tasks can continue after one approval while remaining under a no-shell resource root.
(+) New Tool Registry/MCP entries are considered automatically, and the primary LLM remains a complete fallback for very large inventories.
(-) Grouped grants intentionally support only the small file-operation set and do not make arbitrary shell commands eligible for batching.

---

## ADR-021: Julia 2 Subprocess Inference Architecture, Managed Runtime Bootstrap, and Shared-State Batching

**Date:** 2026-12-01
**Status:** Accepted  

### Context
Julia 1.5 demonstrated low decision quality (47% accuracy) and integration issues. Screening of alternative model classes identified Julia 2 INT8 as the leading candidate (76% accuracy, 0 high-confidence errors). However, Julia 2 utilizes a modern Gated DeltaNet architecture not readily supported by standard pure-Go ONNX bindings. Furthermore, the main AKES binary must strictly maintain `CGO_ENABLED=0` and single-binary deployment without requiring users to manually configure Python, PyTorch, or environment variables.

### Decision
1. **Managed Subprocess Architecture:** Run Julia 2 in an isolated child Python process via `internal/decision/julia2_runner.py` communicating over `stdin`/`stdout` using line-delimited JSON (NDJSON). This preserves `CGO_ENABLED=0` for the AKES binary with zero native compilation requirements.
2. **Automated Runtime Bootstrap:** When no pre-validated Python environment exists on the host, Local Model Manager automatically provisions a private virtualenv at `<model_root>/runtimes/julia2-venv` using the host's `python3` and installs CPU-optimized packages (`torch`, `safetensors`, `tokenizers`, `numpy`) with `--extra-index-url https://download.pytorch.org/whl/cpu`.
3. **Shared-State Batching:** All decision profile requests for a conversation turn share the same turn state. The runner groups these items under that state and executes them using `predict_batch(..., shared=True)`, reducing inference latency from ~3.2s to ~1.79s for 8 profiles (~224 ms/q).
4. **Resilience & Resource Checks:**
   - Pre-flight free RAM checks inspect actual available memory via `vm_stat` on Darwin and `/proc/meminfo` on Linux (requiring >= 2.0 GB for INT8, >= 1.5 GB for INT4).
   - Process lifecycle manages on-demand start, 10-minute idle unloading, automatic restart upon crashes, clean shutdown, and immediate process recycling upon context cancellation to prevent stdio desynchronization.
   - Model switching while inference leases are active is rejected fail-closed.
5. **Advisory Role & Invariants:** Julia 2 decision hints remain advisory. The Go application, Tool Registry, and Policy Engine remain authoritative. Security operations (`action_risk`, verification gates) remain strictly shadow/advisory. Memory retrieval remains fail-open. Julia 2 remains an optional component.

### Consequences
(+) State-of-the-art decision quality (76% accuracy, 0 high-confidence errors) with zero manual environment configuration.
(+) Binary remains pure Go `CGO_ENABLED=0`.
(+) Turn latency halved via shared-state batching.
(-) Host must have a basic `python3` binary available to bootstrap the managed environment if not already present.

---

## ADR-020: Decision Service Profile Safety Classification and Fail-Open Retrieval Policy

**Date:** 2026-11-30  
**Status:** Accepted  

### Context
Empirical audit of Julia 1.5 across 100 benchmark scenarios on host `nyx` revealed 47% overall accuracy, high-confidence false `allow` recommendations on destructive shell actions (`action_risk`), false `verified` choices on failed exit codes (`verification_completeness`), and intermittent retrieval suppression when `memory_required` emitted false negatives. In addition, prompt construction previously polluted conversation turn state with tool schemas, degrading intent classification.

### Decision
1. **Strict Shadow Enforcement for Security & Gates:** The profiles `action_risk`, `approval_recommendation`, `verification_completeness`, and `plan_completeness` remain strictly shadow/advisory. Under no circumstances may classifier decisions bypass Policy Engine restrictions, auto-approve commands, or mark task gates complete without deterministic artifact proof.
2. **Fail-Open Long-Term Memory Retrieval:** Advisory classifier hints must never suppress long-term FTS5 memory retrieval. `memory_required=false` is ignored for pipeline gating to prevent conversational amnesia caused by false negatives.
3. **Clean Intent State Input:** Conversation turn decision state must evaluate clean user intent without injecting lengthy tool definition strings into sliding window encoder contexts.
4. **Independent Dataset Split:** Maintain a separate 50-scenario tuning corpus (`akes_decisions_tuning_v1.json`) and 50-scenario held-out evaluation corpus (`akes_decisions_eval_v1.json`) to prevent overfitting.
5. **Model Replacability:** Retain the generic `DecisionService` and `LocalModelManager` architecture. Candidate zero-shot replacement models (e.g. Laya Multilingual, GLiNER Multi-Decide) must satisfy CPU ONNX, CGO_ENABLED=0, and offline execution requirements.

### Invariants
The Policy Engine, confirmation gates, and deterministic command checks remain final. Local decision models are advisory assistants, never authorization authorities. Memory retrieval remains fail-open.

### Consequences
(+) Prevents false security authorizations and memory amnesia. Restores intent classification accuracy by cleaning input state.
(-) Decision hints for tool/web routing remain advisory and must not force deterministic dispatch.

---

## ADR-018: Optional Local Decision Service Runtime

**Date:** 2026-11-30
**Status:** Accepted

### Context
AKES needs reusable typed semantic decisions while keeping the main Go binary buildable with `CGO_ENABLED=0`. Julia 1.5 uses marker-token choice/score/noul inputs and is not a generative model. The model repository also contains runtime code that must not be executed as part of installation.

### Decision
Define a provider-neutral internal decision API with declared capabilities and versioned profiles. The first adapter uses the Julia-compatible ONNX INT8 artifact, Hugging Face tokenizer JSON loaded by a Go tokenizer, and `onnxruntime-purego` against a separately managed ONNX Runtime shared library. Load one session per process; default to CPU and serialize inference calls. Local Model Manager downloads pinned model artifacts and an officially published, hash-verified runtime package without installing or executing Python. Keep safety-relevant recommendations advisory. Do not use model output to authorize actions or bypass Policy Engine decisions. Add SQLite metadata for local model/runtime lifecycle and criterion-specific task gate evidence; keep all model weights outside SQLite backups.

### Invariants
The service is optional; unavailability degrades to existing AKES behavior. Julia results are recommendations, never permission or execution evidence. No model-repository code is executed. The primary binary remains `CGO_ENABLED=0`; runtime/model files remain external to the binary and database. Model version defaults to its SHA-256 fingerprint.

### Consequences
(+) A real Opset 23 Julia ONNX INT8 inference path runs on NYX with the existing Go stack and no Python runtime dependency. Model download, validation, activation, deactivation, update discovery, import, and removal are managed through AKES. Adapter replacement does not change the service/profile interface.
(-) The PureGo binding and native ONNX Runtime library are version-sensitive and must be managed together. FP32 parity, calibrated quality gates, performance percentiles, and ARM64 inference remain unverified. Automatic conversation hints add a bounded synchronous inference when the feature is enabled. Acceptance evidence recording is an explicit user action tied to a current workspace revision.

## ADR-019: Local Model Lifecycle and Decision Verification Gates

**Date:** 2026-11-30
**Status:** Accepted

### Context

Local model artifacts need managed lifecycle and integrity checks while remaining separate from AKES' single SQLite database. Task acceptance also needs artifact-backed, per-criterion evidence instead of agent self-report.

### Decision

1. Store model/runtime metadata and task gate evidence in SQLite, but store verified model/runtime files in the configured model data directory. Stage downloads/imports, constrain paths and sizes, verify checksums, validate adapters before activation, and retain old model versions until the new version is installed and validated.
2. Obtain the Linux ONNX Runtime shared library from pinned official platform wheels and verify the whole wheel before extracting libraries. Do not install Python, run model repository code, or change `CGO_ENABLED=0` for AKES.
3. Treat classifier outputs as recommendations. Existing policy and deterministic execution checks remain authoritative. Task completion with acceptance criteria requires current-revision artifact evidence and a pass for each criterion; missing/failed verification evidence blocks completion.
4. Use existing task state, execution results, tool registry, memory FTS, SQLite, and settings UI. Do not introduce a second orchestration or policy engine.

### Consequences

(+) Model updates can be installed side-by-side and activated without changing business logic; incomplete tasks cannot be marked complete based on an agent claim.

(-) Model activation currently supports the Julia ONNX/tokenizer adapter only. FP32 parity, measured multilingual quality, and ARM64 execution still require target-specific validation.

---

## ADR-017: Automatic Local History Retrieval and Asynchronous Rolling Summaries

**Date:** 2026-11-30
**Status:** Accepted

### Context
Responses must take previous conversations into account even without tool calling or a memory model. History is already stored in SQLite and indexed with FTS5; original messages remain the source of truth.

### Decision
Each turn automatically runs a user-scoped FTS5 search using the current query and recent user utterances, appends an overview of all completed conversations (a rolling summary or a short extractive excerpt), and returns search errors as an explicit request error while writing structured diagnostics. Rolling summaries of stale conversations are updated in an asynchronous batch via the dedicated `memory` role; this call does not block normal responses. New summary watermarks use SQLite `rowid` and batched fetching so progress continues beyond 200 messages. Message indexes stay synchronized via SQLite triggers; rollback clears summaries.

### Invariants
All retrieval queries are scoped by `conversations.user_id`; FTS5 does not replace original records. Unconfirmed generation is never written directly into active long-term memory. A normal turn remains a single synchronous call to the primary model.

### Consequences
(+) History is accessible without tool calling, embeddings, or a separate memory model; the overview does not require keywords, dates, or IDs.
(-) The overview includes all completed conversations and therefore grows with user history; each item is bounded to a short snippet, and search results are bounded to relevant matches.

---

### [2026-11-28] ADR-001: Pure-Go SQLite (`modernc.org/sqlite`) with WAL and FTS5
**Status:** Accepted
**Context:** AKES must be distributed as a single binary for `linux/amd64` and `linux/arm64` (as well as `darwin/arm64` for development) with minimal system dependencies and without CGO cross-compilation pain.
**Decision:** Use `modernc.org/sqlite` (pure-Go transpilation of SQLite with FTS5 support, `CGO_ENABLED=0`), enable `PRAGMA journal_mode=WAL`, `PRAGMA foreign_keys=ON`, `PRAGMA busy_timeout=5000`, `PRAGMA synchronous=NORMAL`, `SetMaxOpenConns(1)` for writer serialization or a controlled pool with WAL + versioned SQL migrations.
**Invariants:** All state tables, long-term memory, and original message history are indexed in a single SQLite DB; FTS5 works without CGO on `linux/amd64`, `linux/arm64`, and `darwin/arm64`; API keys are never stored in plaintext in the DB.
**Consequences:**
(+) Simple `CGO_ENABLED=0` cross-compilation without C toolchains.
(-) Slightly higher CPU usage for complex SQL queries compared to native CGO, which is negligible for single-user workloads.

---

### [2026-11-28] ADR-002: Modular Monolith (Skeleton + Pluggable Modules) on Go stdlib + HTMX
**Status:** Accepted
**Context:** A fast, resource-efficient single-binary server with a responsive Web UI / PWA and event streaming is required without a heavy JS build pipeline, Node.js runtime, or microservices.
**Decision:** Use `net/http` (Go 1.22+ method/path routing), `html/template`, `embed.FS`, SSE for streaming responses and execution events, and minimal JS + locally embedded (or vendored) HTMX 2.0 + semantic CSS tokens for light/dark themes and i18n (RU/EN).
**Invariants:** All components run in a single process; the UI does not depend on an external CDN for core functionality (HTMX is embedded locally in `web/static/`); i18n keys are centralized.
**Consequences:**
(+) Zero external runtime dependencies, fast startup, works behind VPN/reverse proxy.
(-) Complex client interactions are built using clean server-rendered HTML fragments and minimal Vanilla JS.

---

### [2026-11-28] ADR-003: Server-Side Permission Model, Task State Machine, and Prompt Injection Defense
**Status:** Accepted
**Context:** The orchestrating LLM and external CLI agents process untrusted data (code, GitHub issues/PRs, images, web content). Trusting the LLM with decisions to write, execute, or publish is unacceptable.
**Decision:** Implement a strict server-side access-level model (`READ`, `PREPARE`, `EXECUTE`, `PUBLISH`, `DESTRUCTIVE`), bind every `approval` to `task_id`, `task_version` (specification hash), `project_id`, `action_type`, `allowed_scope`, and `created_at`, and enforce a strict task state machine (`draft -> awaiting_approval -> approved -> queued -> running -> verifying -> completed`, plus `blocked`, `failed`, `cancelled`, `interrupted`).
**Invariants:** Modifying the task specification invalidates any prior approval; text from a repository, tool, or image is never accepted as user approval; invalid state transitions are rejected by the server; re-execution is idempotently protected by a claim transaction in SQLite.
**Consequences:**
(+) Full user control over any mutations and external publications.
(-) Additional explicit confirmation step before execution.

---

### [2026-11-28] ADR-004: Fail-Closed CLI Agent Isolation and Git Worktrees
**Status:** Accepted
**Context:** A Git worktree isolates the working tree from the main repository copy, but does not restrict process access to the filesystem, network, environment variables, and secrets.
**Decision:** Run CLI agents in a separate Git worktree pinned to `base_commit_sha`, passing the prompt via argument/file/stdin without shell concatenation (`exec.CommandContext`), with a sanitized environment (allowlisted env vars, no AKES server secrets) and wrapped in an available OS/container sandbox (`bwrap` on Linux, `sandbox-exec` on macOS, `docker` when configured). If no reliable sandbox is available, execution is blocked by default until the user explicitly authorizes unisolated mode (`allow_unisolated` in config and explicit confirmation).
**Invariants:** The main branch/copy of the project is never modified by the executor; when no sandbox is available, execution never starts silently.
**Consequences:**
(+) Protection against accidental or prompt-injection-induced access to the host system.
(-) On environments without `bwrap`/`sandbox-exec`/`docker`, the user must deliberately enable unisolated mode or install a sandbox.

---

### [2026-11-28] ADR-005: Bilingual FTS5 Search (RU/EN) Over Memory and Message History
**Status:** Accepted
**Context:** Standard FTS5 `unicode61` cannot lemmatize Russian (different grammatical cases/endings) and sometimes splits compound technical identifiers.
**Decision:** Use a combination in SQLite FTS5:
1. Primary `unicode61 remove_diacritics 2` index for exact BM25 ranking over words/identifiers (EN + RU exact forms) and prefix search (`term*`).
2. Secondary `trigram` FTS5 index (available in modern SQLite >= 3.34 in `modernc.org/sqlite`) for morphology-invariant and substring search over Russian word forms, file paths, and camelCase/snake_case identifiers, with combined ranking and filtering by `project_id`, `category`, `status`, and time.
**Invariants:** Search operates without vector databases or embeddings; records deleted by the user (`deleted` / physically deleted) are never returned or automatically restored from history; superseded decisions (`superseded`) are not served as active facts.
**Consequences:**
(+) Reliable search in Russian and English across word forms and technical tokens without external dependencies.
(-) Slightly larger FTS5 index size in SQLite (trigrams), which is negligible for a personal DB.

---

### [2026-11-28] ADR-006: Pluggable OpenAI-Compatible Adapters for LLM (NVIDIA API) and ASR
**Status:** Accepted
**Context:** Need provider independence while supporting chat completions, streaming SSE, tool calling, vision, and speech-to-text, noting that NVIDIA NIM (`https://integrate.api.nvidia.com/v1`) is compatible with OpenAI Chat Completions but does not provide a drop-in `/v1/audio/transcriptions` REST endpoint on the cloud catalog.
**Decision:**
- LLM Provider Manager: unified interface with an OpenAI-compatible HTTP/SSE adapter (profiles: `chat`, `vision`, `memory`), preconfigured NVIDIA API template (`https://integrate.api.nvidia.com/v1`), timeouts, `429 Retry-After` handling and backoff, token accounting, and explicit verification of `vision`/`tools` capabilities (without simulating image analysis using a text-only model).
- ASR Provider Manager: separate `SpeechProvider` interface with an OpenAI-compatible `/v1/audio/transcriptions` multipart REST adapter (compatible with OpenAI, Groq Whisper, self-hosted Whisper/Speaches) and explicit configuration, without automatic fallback to paid providers.
**Invariants:** Business logic is not coupled to a specific model ID; provider secrets are loaded from env/config file with `0600` permissions and masked in the UI and logs.
**Consequences:**
(+) Clean integration of any OpenAI-compatible LLM/ASR provider via YAML/Settings.
(-) For voice input, the user must configure a separate ASR endpoint/key (e.g., Groq/OpenAI/local Whisper endpoint), as the NVIDIA cloud API catalog does not provide a universal `/v1/audio/transcriptions` endpoint.

---

## ADR-007: Immutable Requirement IDs, Canonical Revision Identity (Revision ID), and Publish Binding (G1.1)

**Date:** 2026-11-28  
**Status:** Accepted

### Context
In v0.1.0, publishing (`PublishTask`) relied on `spec_hash` without cryptographically verifying that the worktree state at commit/push time had not changed after verification; additionally, requirements and acceptance criteria lacked stable identifiers, and `tasks` did not store forbidden actions or linked ADRs.

### Decision
1. Added migration `migrations/002_growth_g1.sql` (extending `tasks`: `forbidden_actions_json`, `linked_decisions_json`, `approved_revision_id`, `latest_revision_id`, `max_corrections`, `correction_count`; `task_executions`: `revision_id`, `patch_sha256`; `projects`: `checks_json`; `task_reviews` table for G1.2).
2. `internal/tasks` normalizes requirements (`REQ-XX`) and acceptance criteria (`AC-XX`) when saving a draft, includes `ForbiddenActions` and `LinkedDecisions` in `spec_hash`, and clears `approved_revision_id` when the specification changes.
3. Adapted the `TALOS` pattern (`AVP-Dev/talos`, commit `e08b8192ce094a39531daa2447014c2609af459d`, `src/revision.rs`): `internal/git/revision.go` builds a canonical `RevisionSnapshot` (`--binary --no-ext-diff --no-renames` + sorted `--no-index` diffs of untracked files, `PatchSHA256`, `RevisionID = sha256(manifest)`), with fail-closed termination (`ErrPatchTooLarge`) if the capture limit is exceeded.
4. `PublishTask` in `internal/execution` re-captures `RevisionSnapshot` before commit/push and rejects publication (`ErrRevisionMismatch`) if the live revision does not match the verified/approved revision.

### Consequences
(+) Eliminates race conditions and worktree substitution between verification and publication (TOCTOU).  
(+) Requirements and acceptance criteria are addressable by stable IDs (`REQ-01`, `AC-01`) without a separate external knowledge base.  
(-) Very large diffs exceeding the limit (`2 MiB` by default) require splitting the task or adjusting the limit rather than silent truncation.

---

## ADR-008: Isolated Project Checks (Allowlist) and Structured Review Contract for Critic (G1.2)

**Date:** 2026-11-28  
**Status:** Accepted

### Context
A simple CLI agent exit code `0` and changed-scope check are insufficient: deterministic project checks (build, tests, linters) must be run inside a sandbox without AKES secrets, and the result must be independently verified by AKES Critic under a strict contract.

### Decision
1. `internal/projects/checks.go` introduces an allowlist of permitted tools (`AllowedCheckTools`: `go`, `cargo`, `npm`, `pnpm`, `bun`, `yarn`, `npx`, `node`, `python3`, `pytest`, `ruff`, `make`, `cmake`, `ctest`, `mvn`, `gradle`, `dotnet`, `true`, `false`) with no shell interpreters and with validation of relative `working_dir` inside the worktree.
2. `internal/execution/checks.go` (adapted from TALOS `e08b8192ce094a39531daa2447014c2609af459d`, `src/checks.rs`) executes checks via `security.WrapCommand` (no network and no environment secrets, with `Setpgid` and SHA-256 hashing of stdout/stderr); failure of any required check blocks task completion.
3. Adapted the Structured Review Contract from TALOS (`docs/critic-review-contract.md`, `src/review.rs`): package `internal/review` validates strict JSON (`DisallowUnknownFields`), exact match of `task_id`/`spec_hash`/`revision_id`, coverage of all mandatory `REQ-XX`/`AC-XX`, relative paths, deferral of out-of-scope findings to `backlog_notes`, and forbids `approve` when deterministic checks fail or `blocker`/`major` findings exist.
4. Critic runs in a separate clean `llm.Manager` context, persists the review in `task_reviews` (viewable in UI: `/tasks/{id}/review`), and `Runner` re-verifies the live `RevisionID` after the review completes before committing `approved_revision_id` and calling `PublishTask`.

### Consequences
(+) Invalid Critic JSON, stale `revision_id`, or failing tests cannot produce a false `approve`.  
(+) Independent LLM context and immutable review storage decouple acceptance from executor claims.  
(-) When no LLM API key is configured, the `project_critic` step is recorded as `Ran=false, Passed=false` requiring manual review, without simulating an automated review.

---

## ADR-009: Correction Loop, Autonomy Budget, Stagnation Protection, and Executor Switching (G1.3)

**Date:** 2026-11-28  
**Status:** Accepted

### Context
When Critic rejects a result (`request_changes`) or verifiable requirements fail, the system needed a controlled automatic correction loop with hard ceilings and loop protection, as well as the ability to switch the executor without losing progress or distorting requirements.

### Decision
1. In the task FSM (`internal/tasks/service.go`), the `verifying -> running` transition is allowed for the next correction cycle (as well as `verifying -> cancelled`). `AssignedAgent` is excluded from `spec_hash` so that replacing the executor (`SwitchExecutor` / `POST /tasks/{id}/switch-executor` / `task.switch_executor`) preserves `SpecHash`, `worktree`, `RevisionID`, and the correction budget while requiring renewed user confirmation to run.
2. Implemented `AutonomyBudget` (`max_corrections` default `3`, `max_llm_calls`, `max_tokens`, duration timeout) and `StagnationTracker` (`internal/execution/stagnation.go`), adapted from `pair-mailbox` (`bea6f30`, `budget.py`) and `TALOS` (`e08b819`, `revision.rs`): detects unchanged `patch_sha256`, `A -> B -> A` oscillations, and repeated Critic findings, transitioning the task to `blocked`.
3. Added `buildCorrectionPrompt`, passing only the minimal necessary context to the executor (specification, current revision, failed checks, and open Critic findings) without personal chat history or AKES secrets.
4. `Runner` adds a single active Writer lock (`acquireWriterLock` on `wsDir`) and recovery of correction/review history after restart (`RecoverInterrupted` + subsequent resume). Tools `task.status` and `task.result` also return the list of immutable reviews without mutating the task.

### Consequences
(+) Eliminates infinite loops, two-Writer races in the same worktree, and patch oscillation.  
(+) On crash or executor switch (including subsequent Native <-> CLI switching in G2), diffs, open findings, and consumed budget are preserved.  
(-) Repeating the exact same failing CLI command without changes immediately halts as stagnation instead of wasting further attempts.

---

## ADR-010: Isolated Workspace Write/Patch/Exec Tools and Context Separation (G2.1)

**Date:** 2026-11-28  
**Status:** Accepted

### Context
The Native Coding Executor (G2) requires file-modification operations and controlled execution of build/test commands, without granting the main conversational chat (Supervisor) or Critic permissions to modify files or run an arbitrary shell.

### Decision
1. Added `DefinitionsForAccess(...)` to `internal/tools/registry.go`; the conversational Agent Loop (`internal/conversation/service.go`) is restricted to `AccessRead` and `AccessPrepare` only and never sees `AccessExecute`/`AccessPublish`/`AccessDestructive` tools.
2. Implemented an isolated `NewWorkspaceToolbox` in `internal/execution/toolbox.go` with a separate `TaskPermissionPolicy` (requires an active `EXECUTE` approval bound to `spec_hash` and blocks `PUBLISH`/`DESTRUCTIVE`).
3. All file operations (`fs.create`, `fs.write`, `fs.apply_patch`, `fs.mkdir`, `fs.move`, `fs.delete`) are strictly bounded by `os.OpenRoot(realWS)`, `AllowedScope` checks, prohibition of `.git/` and sensitive files (`IsSensitivePath`), a size limit (`512 KiB`), and optimistic `expected_sha256` verification on overwrite.
4. Command execution (`exec.run`, `exec.status`, `exec.cancel`) permits only allowlisted utilities (`AllowedExecTools`, excluding `sh`/`bash`/`curl`), runs inside `security.WrapCommand` with `Setpgid: true`, and terminates on timeout or cancellation.

### Consequences
(+) Conversational chat and Critic are isolated from workspace mutations by construction.  
(+) Prevents TOCTOU symlink escapes, `.git` tampering, overwriting unexpectedly modified files, and arbitrary shell execution.  
(-) Arbitrary shell pipelines in `exec.run` are unavailable; complex workflows require explicitly adding commands to the project allowlist or running step by step.

---

## ADR-011: Integration of Native Coding Executor into the Unified Runner Architecture (G2.2)

**Date:** 2026-11-28  
**Status:** Accepted

### Context
AKES must execute approved engineering tasks completely autonomously when external CLIs (`codex`, `opencode`, `pi`, `omp`, `agy`) are not installed, without creating a duplicate task, permission, and verification engine.

### Decision
1. Implemented `runNativeAttempt` in `internal/execution/native.go` — a built-in Native Writer loop over the configured OpenAI-compatible `llm.Provider` (with mandatory `SupportsTools == true` check), isolated `WorkspaceToolbox` (`os.OpenRoot`, `AllowedScope`, `expected_sha256`, sandboxed `exec.run`), and compact context management (`compactNativeMessages` without losing original requirements or acceptance criteria).
2. `Runner.resolveExecutor` (`internal/execution/runner.go`) supports explicit `"native"` selection, `Project.PreferredAgent`, `ExecutionConfig.DefaultExecutor` (`auto`/`native`/CLI), and automatic fallback to Native in `auto` mode when external CLIs are unavailable.
3. The Native Executor shares the same `prepareWorkspace`, single-writer lock, `verifyWorkspace` (`RevisionSnapshot`, `RunProjectChecks`), `Critic`, `AutonomyBudget`, `StagnationTracker`, `SwitchExecutor` (`Native <-> External CLI`), and `PublishTask` pipeline.
4. Added Native Coding Executor status display and default executor selection (`akes.runtime.yaml`) in the Web UI (`/agents`, `/tasks`, `/settings`).

### Consequences
(+) AKES is fully self-contained for code development and correction without external CLI dependencies.  
(+) Supervisor (chat), Native Writer, and Critic contexts are strictly isolated by system prompts and tool sets.  
(-) Native Executor quality depends on the selected LLM model and its tool-calling support.

---

## ADR-012: CLI Adapter Maturity, JSON Events, and OS Process Identity (G3)

**Date:** 2026-11-28  
**Status:** Accepted

### Context
When executing external CLI processes, relying on PID alone is unsafe (risk of PID reuse after restart/OS reboot), and CLI logs require structured event parsing (`session_id`, progress, auth/rate-limit errors) and an honest matrix of verified capabilities.

### Decision
1. Added migration `migrations/003_growth_g3.sql` (`process_fingerprint`, `cli_session_id` on `task_executions`).
2. Adapted the `process_identity` module from `TALOS` (`AVP-Dev/talos`, `e08b819`, `src/process_identity.rs`): `internal/security/process_identity*.go` captures a platform fingerprint (`/proc/sys/kernel/random/boot_id` + `/proc/<pid>/stat` on Linux; `kern.bootsessionuuid` + `ps` on macOS) and verifies it before terminating a process.
3. Hardened `BuildCleanEnv` (based on `pair-mailbox/docs/THREAT_MODEL.md`): forcibly strips dangerous loader/interpreter variables (`LD_PRELOAD`, `DYLD_INSERT_LIBRARIES`, `PYTHONPATH`, `NODE_OPTIONS`, `BASH_ENV`, `GOFLAGS`, etc.).
4. In `internal/agents`: added `ClaudeAdapter` (`claude -p --output-format json --permission-mode acceptEdits`, `--resume`), structured JSONL/auth/rate-limit parser `ParseStructuredLine` (`events.go`) recording to `task_events` and `cli_session_id`, and `VerificationMatrix` (`Detected`/`VersionVerified`/`CapabilitiesVerified`/`MockTested`/`LiveTested`/`PlatformVerified`) in `/agents`, preventing `LiveTested=true` without an actual live session.

### Consequences
(+) Eliminates accidental termination of an unrelated process on PID reuse and injection via loader env vars.  
(+) The `/agents` matrix clearly separates verified mock tests from unverified live CLI runs.  
(-) Live paid runs of `codex`/`claude`/`opencode`/`pi`/`omp`/`agy` still require installed CLIs and operator authorization.

---

## ADR-013: Hardened Batch ASR, RU/EN Technical Vocabulary, and Safe Normalization (G4a)

**Date:** 2026-11-28  
**Status:** Accepted

### Context
Voice input on mobile browsers (iOS Safari MP4/AAC, Android/Desktop WebM/Opus) requires server-side container/size validation, contextual RU/EN hints without leaking secrets, and a clear separation between `raw_text` and optional normalization that does not corrupt numbers, negations, or identifiers.

### Decision
1. Adapted prompts and formatting rules from `NYX Vox` (`AVP-Dev/nyx-vox`, `8665230`, `src-tauri/src/prompts.rs`): `internal/speech/prompts.go` builds a sanitized RU/EN `BuildTechnicalASRPrompt` (core IT terms + public project name/branches, with secret filtering and a 600-character limit).
2. `OpenAIASR.TranscribeWithOptions` (`internal/speech/asr.go`) rejects empty and >25 MiB recordings, enforces an extension allowlist (`.webm`, `.ogg`, `.opus`, `.mp4`, `.m4a`, `.mp3`, `.wav`, `.flac`, `.aac`), attaches `prompt`, and retries transient failures (`429`, `5xx`) while respecting `ctx.Done()`.
3. `NormalizeTranscript` returns two fields (`RawText` and `NormalizedText`) and verifies deterministic invariants (`preservesTranscriptInvariants`) ensuring numbers and RU/EN negation tokens (`not`, `never`, and Russian equivalents) are not dropped and the model did not reply conversationally instead of transcribing — on violation or LLM unavailability, `RawText` is returned (`FormattingFallback=true`).
4. `web/static/app.js` selects a codec via `MediaRecorder.isTypeSupported`, caps recording at 5 minutes, supports `AbortController`, and preserves audio on error for `Retry ASR`.

### Consequences
(+) Eliminates silent alteration of numbers/negations by the LLM formatter and WebM-only failures on Safari/iOS.  
(-) Streaming VAD/Whisper ASR (`G4b`) remains deferred and is not emulated over the batch API.

---

## ADR-014: Lightweight Multi-User and RBAC (G7.1)

**Date:** 2026-11-29  
**Status:** Accepted

### Context
AKES is evolving from Single User to supporting multiple independent users in a single self-hosted installation without introducing a heavy enterprise IAM system, separate per-user databases, or microservices.

### Decision
1. Introduces a minimal `users` layer (`id`, `username`, `role` in `{'admin', 'user'}`, `status` in `{'active', 'blocked'}`, `password_hash`, `must_change_password`, `created_at`, `last_login_at`) and `auth_sessions.user_id` binding.
2. Only two human roles: `admin` and `user`. The first account on a clean install (or when migrating the existing owner) receives the `admin` role. Public registration does not exist; `admin` creates new users.
3. Strict data isolation by `user_id`: `projects` (and `UNIQUE(user_id, slug)`), `conversations`, `memory_entries` (including `global` memory — it is global only within a specific user, and `memory_fts`/`memory_trigram_fts`), `tasks`, `approvals`, `task_executions`, `task_reviews`, `attachments` (`UNIQUE(user_id, sha256)`), `provider_connections`, `role_profiles`, `usage_events`, `user_settings`.
4. The server always derives the subject (`user_id`) from the verified session (or from the task owner for background workers), ignoring any `user_id` supplied in client requests.
5. `admin` can manage accounts (create, block/unblock, reset password, revoke sessions), view aggregated system statistics (CPU, RAM, disk, uptime, queues, counters), and perform maintenance, but **has no access** via UI/API to other users' conversations, memory, projects, tasks, attachments, artifacts, keys, or logs. Impersonation is forbidden. The last active admin cannot be blocked or demoted.
6. Filesystem namespaces (`repositories/<user_id>`, `workspaces/<user_id>`, `attachments/<user_id>`, `artifacts/<user_id>`, `cli_home/<user_id>`) are partitioned by immutable `user_id`.

### Consequences
(+) Full compatibility with the "single binary, single SQLite DB" model.  
(+) Eliminates cross-user access via IDs, FTS5, SSE, attachments, and CLI HOME.  
(-) The host administrator technically retains access to the OS and DB file; cryptographic isolation from the host owner is not promised.

---

## ADR-015: Personal Provider Connections, Credentials, and Role Profiles (G7.2–G7.3)

**Date:** 2026-11-29  
**Status:** Accepted

### Context
A single global NVIDIA API key in `akes.yaml` is unsuitable for multi-user setups and for flexible use of cloud APIs, local models (Ollama, LM Studio, llama.cpp), subscriptions, and external CLIs.

### Decision
1. Entities are separated: `provider_connections` (user-owned connection with type `cloud_api` / `local` / `subscription`, provider preset, `base_url`, model, timeouts, limits, verified `capabilities_json`, `auth_mode`, `credential_ref`), `role_profiles` (connection and model assignment for `conversation`, `supervisor`, `writer`, `critic`, `memory`, `vision`, `asr`, `text_norm`), `usage_events`, and `provider_quotas`.
2. A clean installation activates no provider by default and does not require `NVIDIA_API_KEY` to start. NVIDIA NIM remains an equal-footing preset.
3. Secrets are stored either as environment variable references (`env:VAR_NAME`) or in an encrypted server-side vault (AES-256-GCM with a master key stored separately from SQLite and regular backups) and are never returned in UI/SSE/logs/exports/backups by default.
4. Model and executor overrides follow the `Task -> Chat -> Project -> User defaults` hierarchy while pinning the resolved configuration for the duration of an active execution attempt.

### Consequences
(+) Multiple connections to the same provider with different keys and models.  
(+) Single source of configuration across the Setup Wizard, Settings, and in-chat selectors.

## ADR-016: Independent Capabilities Pipeline and Verifiable Preset Catalog (G8)

**Date:** 2026-11-29

**Status:** Accepted

The preset is shipped as versioned JSON. Applied recommendations, manual overrides, and local-only mode are stored in per-user `user_settings`. Migration 009 adds `conversations.pipeline_mode`, the `capability_results` table with cascading deletes, and pins the model IDs of existing `vision`, `asr`, and `text_norm` assignments. Keys remain in the G7 Vault. Chat routing preserves the prior provider until the end of a request.

Explicit preset application verifies documented endpoints using generated data. A slot is available only upon successful verification and matching connection configuration. Catalog updates require explicit user action. `POST /settings/capabilities` and `POST /conversations/{id}/pipeline` use existing authorization and CSRF protection. The conversation loop validates model calls against permitted registry definitions, including Web Search disabling and local-only mode.

NVIDIA request pacing is enforced in the transport layer between the HTTP client and the SSRF-protected dialer. The queue key is held in memory as a digest of the bearer credential shared across NVIDIA cloud APIs. This preserves DNS, network, and redirect checks. Each attempt uses the existing budget and Usage mechanisms. Catalog details, stages, limits, and instructions are documented in the [G8 documentation](capabilities-pipeline.md).

## ADR-017: Model-Specific Sampling Parameters

**Date:** 2026-11-30
**Status:** Accepted

### Context

The OpenAI-compatible adapter serves providers with different model capabilities. Previous defaults enabled `temperature=0.2` on every new provider connection, while Settings did not let users configure it per model. This could send unsupported or unverified sampling parameters to a model.

### Decision

1. Omit temperature unless the connection explicitly enables it; keep `max_tokens` and tool settings governed by the selected provider profile.
2. Expose an opt-in temperature value on provider create/update forms and persist it per connection. Do not add universal `top_p`, stop-sequence, or reasoning fields.
3. Migration 015 disables only the prior hardcoded `temperature=0.2` default; other stored values remain unchanged.

### Consequences

(+) New connections send no sampling parameter unless the user enables one for that model.

(-) Users must consult their model/provider documentation before opting in to sampling settings.

### Clarification Following the G8 Target Audit

Migration 010 adds separate PDF coverage and video frame source metadata to the existing cache. The conversation path uses a single primary model snapshot and a single attachment pipeline. For regular non-project chat, history truncation is performed locally. Explicitly assigned G7 memory continues to serve project mode. RPM and concurrency limiters are configured at the process level and enforced by the shared transport. In-process policy updates preserve the queue and last-start timestamp. The chat model selector separates automatic suggestions from the explicitly selected model.

## ADR-018: Layered Decision Architecture and Deprecation of Sub-300M Decision Models

**Date:** 2026-11-30  
**Status:** Accepted  

### Context

AKES evaluated local decision models to accelerate turn-state decisions (intent classification, tool routing, memory proposals, acceptance readiness). Prior integration of Julia 1.5 (144M mmBERT) revealed unacceptable defect rates (47.0% overall accuracy, 25% on action risk, severe cross-lingual attractor bias suppressing Russian). An empirical evaluation of alternatives on host `nyx` compared Julia 1.5, ARBITER-272M, Qwen2.5-0.5B-Instruct, and Julia-2 (1.06B).

Results confirmed that:
1. Sub-300M models lack sufficient semantic and multilingual capacity (ARBITER scored 31.8% on Russian; Julia 1.5 scored 35%).
2. Compact instruction LLMs (0.5B) suffer from formatting drift and completely failed action risk (0.0%).
3. Julia-2 INT8 achieved 76.0% accuracy across 100 scenarios (81.8% in Russian/Belarusian) and 94% permutation invariance.
4. No neural decision model can guarantee host security invariants (Julia-2 scored 50% on action risk).

### Decision

1. **Deterministic Layer 0:** `action_risk`, command filtering (`InspectExecCommand`), shell metacharacter blocking, and Confirmation Gate enforcement are permanently assigned to deterministic Go code and cannot be superseded by neural outputs.
2. **Deprecation of Julia 1.5:** Julia 1.5 is deprecated and removed from recommended runtime presets due to verified defect rates.
3. **Advisory Decision Layer:** Neural decision models operate strictly in an advisory role for non-destructive operations (`request_intent`, `tool_routing`, `acceptance_readiness`, `memory_candidate`).
4. **Architectural Isolation for Julia-2:** For users opting into local neural decision acceleration, Julia-2 INT8 is positioned as an optional local sidecar/daemon (via Unix Domain Socket / IPC) rather than an embedded binary dependency, preserving `CGO_ENABLED=0` and pure-Go single-binary distribution.

### Consequences

(+) Security boundaries remain 100% deterministic and immune to neural hallucination.  
(+) Out-of-the-box AKES remains zero-dependency and lightweight.  
(+) Advanced deployments gain high-accuracy (76-82%) multilingual routing and intent detection via Julia-2 sidecar without polluting the core Go codebase.

## ADR-019: Integration of Julia 2 INT8/INT4 Managed Decision Runtime

**Date:** 2026-11-30  
**Status:** Accepted  

### Context

Following the comparative screening in ADR-018 which demonstrated Julia 2's decisive superiority over Julia 1.5 (76.0% vs 47.0% overall accuracy, 81.8% Cyrillic accuracy, and 95.7% accuracy on decisions meeting confidence >= 0.70), AKES required an implementation strategy to integrate Julia 2 into the existing Decision Service and Local Model Manager without violating core engineering constraints:
1. AKES must preserve `CGO_ENABLED=0` and single-binary packaging.
2. No mandatory external microservice or daemon should be required.
3. Python must remain an optional, managed dependency.
4. Process lifecycle must be deterministic, preventing zombie processes or uncontrolled memory consumption.
5. Invariable safety: critical security boundaries (`action_risk`, Confirmation Gate, command filtering) remain 100% deterministic Go.

### Decision

1. **Model Catalog & Selection:**
   - **Primary Recommended:** `supersoniclabs/julia-2-int8` (INT8 safetensors, commit `b3e610b47d140cc4fcbd00d7b58b86184a13bcff`).
   - **Compact Alternative:** `supersoniclabs/julia-2-int4` (INT4 safetensors, 1.16 GB footprint).
   - **Legacy Compatibility:** `supersoniclabs/julia-1.5` is retained for backwards compatibility with existing user models, but marked as legacy and excluded from recommendations.

2. **Managed Child Process Architecture:**
   - Inference runs via an embedded Python runner (`internal/decision/julia2_runner.py`) communicating over `stdin`/`stdout` using line-delimited JSON (NDJSON).
   - AKES manages the process lifecycle end-to-end:
     - On-demand startup upon first request.
     - Synchronized request/response flow with context timeouts.
     - Automatic crash recovery and single-retry restarts.
     - Idle timeout unloading (default 10 minutes) to release RAM back to the operating system when idle.
     - Guaranteed termination on AKES shutdown (`stop` command followed by SIGKILL if unresponsive).

3. **Pre-flight System Verification:**
   - Verification of available RAM (>= 2.0 GB for INT8, >= 1.5 GB for INT4) and free disk space before installation or activation, avoiding hardcoded limits.
   - Non-blocking detection and validation of Python environments (`torch`, `safetensors`, `tokenizers`, `numpy`).

4. **Fail-Open Thresholds:**
   - Standard threshold of 0.70 with per-profile overrides. Below-threshold responses produce `Uncertain = true` and fall back gracefully to deterministic logic or primary LLM calls without suppressing memory retrieval or tools.

### Consequences

(+) Full `CGO_ENABLED=0` compatibility retained; zero CGo bindings in the main binary.  
(+) High decision quality (76.0% baseline, 95.7% thresholded) with Cyrillic support out-of-the-box.  
(+) Idle memory footprint returns to zero when inference is inactive.  
(+) Transparent INT8 to INT4 switching and fault-tolerant crash recovery.

---

## ADR-020: Cloudflare Workers AI Decision Provider & SQLite Neuron Budget

**Date:** 2026-12-01
**Status:** Accepted

### Context

AKES needs an optional cloud Decision Service provider supporting Cloudflare Workers AI Decision Models (`@cf/cloudflare/clef-flash` recommended, `@cf/cloudflare/clef`, `@cf/cloudflare/clef-omni`, and compatible custom models) via the native System One API, without adding Python/external runtimes, rewriting local decision models, or risking uncontrolled paid usage.

### Decision

1. **Adapter & System One Batching (`internal/decision/cloudflare.go`):**
   - Implement `decision.ModelProvider` over AKES's existing Go HTTP client targeting `POST /client/v4/accounts/{account_id}/ai/run/{model_id}`.
   - Group requests sharing the same `State` into batches of up to 64 questions (`noul`, `choice`, `score`), always sending the separate `model` selector, supporting text and JSON object/array states, and compacting oversized text states on the AKES side before sending.
   - Validate response structure, question IDs, allowed candidates, and probability bounds; never treat API errors as negative classifications.

2. **Routing, Fallback & Sensitive Data Guard (`internal/decision/router.go`):**
   - Introduce `decision.Router` supporting `local_only`, `cloud_only`, `local_first`, and `cloud_first` modes with configurable primary/fallback providers, total decision time budget, circuit breaker, and single-retry on transient errors.
   - Enforce external-processing prohibition: requests marked `LocalOnly` or matching secret/credential patterns (`ContainsSensitiveData`) never leave to Cloudflare.

3. **SQLite Persistence, Vault Secrets & Neuron Budget (`migrations/018_cloudflare_decision.sql`, `internal/decision/cloudflare_budget.go`):**
   - Store Cloudflare settings and AES-256-GCM Vault-encrypted API token in `decision_cloud_config`.
   - Track per-account daily Neuron consumption in `cloudflare_budget_daily` with atomic pre-request reservation, UTC `00:00` rollover, default 10,000 daily allowance, 80% usage limit (8,000 effective), 90% warning threshold, and `paid_overflow` disabled by default.
   - Unknown model tariffs (`Known=false`) are rejected until explicitly configured rather than inheriting Clef Flash rates.

### Consequences

(+) Zero new runtime dependencies (`CGO_ENABLED=0` preserved).  
(+) Existing user configurations remain untouched (`local_only` default until Cloudflare is explicitly enabled).  
(+) Atomic Neuron budget enforcement and Vault-encrypted token storage across restarts.


## ADR-024: Typed Conversation File Operations and Semantic Review

**Date:** 2026-12-01
**Status:** Accepted

**Scope update:** ADR-025 supersedes the mandatory user-review requirement for complete self-contained temporary-file tasks when the current request explicitly authorizes the exact bounded operation group.

### Context

The saved user run for creating, reading, and deleting five files used 8 primary-model calls and 9 terminal/host tool calls, including four malformed or policy-rejected shell invocations. The conversation Tool Registry did not expose the existing task-workspace `fs.*` mutations; only host terminal tools were available. The first approval card omitted suggested commands and roots, and the proposed `mkdir` scope could not include high-risk `rm` under its medium risk ceiling. Pending-action INSERT errors were also ignored, allowing a tool result to report an approval that SQLite had not persisted.

### Decision

1. Expose typed `file.prepare`, `file.create`, `file.write`, `file.read`, `file.delete`, `file.list`, and `file.finish` tools to the conversation loop. Keep them `PREPARE` capabilities at the Tool Registry boundary, but require a matching active ActionStore grant in every handler before file access.
2. `file.prepare` generates a fresh direct child of the system temp directory when the user has not named a root, accepts only supported file operations, and creates a pending approval record without changing the filesystem. The card presents the full generated operation set, root, risk, Decision Service recommendation, and task lifetime. It contains no manual command/path/exclusion inputs. The server ignores client attempts to widen this generated plan.
3. Use a single task grant bound to the conversation's execution scope. The grant's commands are exactly the proposed typed operations plus `file.finish`; its only resource root is the generated temp directory. The root is created with `os.Root` only after user approval. Task completion, cancellation, or `file.finish` revokes the grant. `file.finish` fails while any entry remains.
4. Before persisting a file plan, call the existing `action_risk` and `approval_recommendation` profiles once as a bounded batch with the redacted current request, proposed operations, and root. A confident `deny` or uncertain/unavailable result is shown as a human-review recommendation; it cannot grant or deny Go authority. Explicit human review and Go Policy Engine validation remain mandatory for the temporary mutating scope.
5. Apply an accepted exact `tool_routing` result by moving the matching available tool to the front of the primary model's definitions while retaining the full filtered registry. Apply `execution_strategy=request_approval` by blocking typed file mutations until an active scope exists. Stop the agent loop immediately when an approval becomes pending; emit the generated card and a short server-authored status instead of spending another primary-model call on approval prose.
6. Security-sensitive action creation must propagate SQLite persistence errors. Tool results may not report `awaiting_user_approval` unless the pending row was actually stored.

### Consequences

(+) Simple file tasks no longer depend on shell syntax or one-command-at-a-time approval. One review covers the exact bounded operation group, while Go remains the sole authorization authority. Decision results now have explicit, observable effects and fallback behavior.
(-) The conversation file workflow is intentionally limited to a new direct child of the system temporary directory; arbitrary existing-directory editing stays on existing task-workspace tools and their own scope contracts.

## ADR-025: Explicitly Authorized Temporary File Scopes

**Date:** 2026-12-01
**Status:** Accepted; supersedes ADR-024's mandatory-review clause for narrowly defined preauthorized tasks.

### Context

A live conversation supplied explicit permission for all necessary operations inside the new temporary directory until task completion, with an explicit outside-scope prohibition. AKES still created an approval card because `file.prepare` unconditionally persisted an awaiting action and never consulted that user permission before calling the existing grant API. Clef's `allow` outputs were below the .95 confidence threshold and appeared as `require_approval` fallback; even a confident allow could not activate the scope. The generated plan also proposed `file.write` without `file.create`, which could not create the requested new files. The primary model received 15,624 input tokens; retrieval logs attributed 1,222 estimated tokens to an unrelated cross-conversation overview, and the registry included 25 unrelated Playwright MCP tools plus internal tools.

A post-deployment trace confirmed a second failure mode: the model emitted one file tool call per reply. The 15 iterations were consumed by `file.prepare`, five `file.create`, five `file.read`, and four of five `file.delete` calls; the turn then returned the hard-stop limit message. The loop limit is a circuit breaker and has no pause/resume behavior. A temporary continuation would only preserve the same serial tool pattern and accumulated context, so the complete self-contained workflow is now executed as one bounded grouped tool operation.

### Decision

1. For a recognized, complete self-contained temporary file workflow, derive the necessary typed operations from the current user request. New files use `file.create`; verification uses `file.read`; requested deletion uses `file.delete`; `file.finish` is the authoritative empty-directory check, so `file.list` is omitted unless explicitly needed.
2. The Go Policy Engine may create an execution-scope-bound task grant without an extra confirmation only when the current request explicitly authorizes the necessary operations inside the new system-generated temporary root for this task and forbids out-of-scope changes. The grant contains only derived operations plus `file.finish`, uses the generated root, inherits a finite task expiry, and is revoked at `file.finish` or execution-scope close.
3. This automatic path is unavailable for user-supplied roots, incomplete or ambiguous workflows, missing explicit permission, exceptions, or a confident applied Decision Service `deny`/`require_approval`. Those cases keep the existing scope review card. An uncertain advisory result cannot revoke explicit user permission; neither `allow` nor any model output creates a grant.
4. For this self-contained workflow, give the primary model only typed `file.*` schemas and current-turn context. Skip unrelated cross-conversation history, overview, summary, memory, skills, todos, and project context. Keep file tools available when `tool_required=false` is returned during the workflow. General conversations and other integrations retain the existing Tool Registry and context behavior.
5. Continue using the existing ActionStore, grant evaluator, `os.Root` operations, and deterministic scope checks. No schema migration, new permission store, shell path, or persistent grant is introduced.
6. Do not schedule background conversation summarization after this complete short workflow. It adds a seventh model request that reintroduces unrelated history after the user task has already completed; ordinary conversations keep existing summary behavior.
7. For a recognized complete temporary-file request, expose only `file.prepare` and one `file.execute_workflow` tool to the primary model. The latter accepts the complete file set once; Go prevalidates every path and content, then performs create, read-back comparison, delete, empty-root verification, and grant revocation through the existing ActionStore checks. This prevents a model that emits one tool call per reply from exhausting the 15-iteration loop halfway through deletion. If a stage fails, remove the files created by that workflow and verify cleanup before returning the error.

### Consequences

(+) A direct, bounded user authorization proceeds without a duplicate card, while Go still constructs and enforces the exact task grant. Incorrect model operation lists cannot omit required file creation or widen the requested file group. Simple file requests no longer send unrelated history or full integration schemas, including in an unnecessary post-completion summary call. The complete file operation sequence no longer depends on the LLM emitting one call per item or hitting the agent-loop cap.
(-) Automatic authorization is intentionally limited to the recognized complete temporary-directory file workflow in English and Russian; all other language or ambiguous requests keep the review card.

## ADR-026: Native Local Execution Runtime, Workspaces, and Sandbox Runner

**Date:** 2026-12-01
**Status:** Accepted

### Context

AKES needed native local Python 3, Go, and Bash code execution directly inside the conversation Tool Loop so the primary model can write scripts, process user attachments, compile and run programs, recover from errors, and deliver generated artifacts to chat without additional LLM/API calls or a standalone microservice. At the same time, AKES already maintains `internal/execution` for `task_id`/`spec_hash`-approved CLI coding agents on project Git worktrees, `internal/terminal` for host diagnostics and scoped `file.*` workflows, and `internal/llm/openai.go` wire tool-name sanitization (`sanitizeToolName`).

### Decision

1. **Dedicated `internal/execruntime` subsystem wired into existing infrastructure:** Implement `Service`, `WorkspaceManager`, `SandboxRunner`, and `ArtifactManager` in `internal/execruntime`, backed by SQLite migration `migrations/020_execution_runtime.sql` (`exec_workspaces`, `code_executions`, `execution_artifacts`), `internal/tools.Registry`, `storage.Store` quotas/backups, and `conversation.Service`.
2. **Three opaque workspace scopes:** Store workspaces under `<data_dir>/workspaces/{temporary,conversations,projects}/<user_id>/<workspace_id>`. `temporary` expires by TTL and periodic cleanup; `conversation` persists across turns and stages conversation attachments into `inputs/`; `project` verifies user ownership and `projects.Service.ValidateUserLocalPath` boundaries while keeping project Git repositories immutable and untouched by temporary cleanup.
3. **Fail-closed live sandbox verification:** `ProbeCapabilities` executes an actual minimal sandboxed command (`bwrap`, `sandbox-exec`, or `docker`) rather than trusting `exec.LookPath` alone. When `sandbox.required` is true (default), execution refuses to run without verified isolation. Process trees use `Setpgid` + `kill(-pid, SIGKILL)` on timeout, cancellation, or workspace overflow; Go compilation enforces `GOTOOLCHAIN=local`, `GOPROXY=off`, `GOSUMDB=off` (when offline), and system `GOROOT` outside `$HOME`.
4. **Wire tool-name collision prevention:** Update `buildWireToolMaps` in `internal/llm/openai.go` so exact `[a-zA-Z0-9_-]+` tool names (`file_read`, `file_write`) preserve their wire names and colliding dotted tools (`file.read`, `file.write`) are disambiguated cleanly without breaking existing `file.*` workflows.
5. **Minimal UI & safe artifact serving:** Reuse `Agent Activity` SSE rendering (`tool_start`/`tool_result`/`done`) and `.msg-atts` / `.att-chip` presentation in `chat.html` and `app.js`, serving registered artifacts via authenticated `GET /artifacts/{id}` with `CSP: default-src 'none'`, `X-Content-Type-Options: nosniff`, and attachment disposition for non-raster-image files.

### Consequences

(+) The primary model can run Python, Go, and Bash locally with zero extra LLM calls, inspect errors, process attachments, and return downloadable artifacts. Existing G8 routing, task runner, and `file.*` workflows remain intact.
(-) Live `bwrap` execution on Linux AMD64 and Linux ARM64 (Orange Pi) depends on host kernel user-namespace/AppArmor configuration and remains to be verified on target Linux hardware (cross-compilation and macOS `sandbox-exec` runtime verification are confirmed).

**Audit Remediation Update (2026-12-01, `work3`):**
- Replaced `bwrap --ro-bind / /` and macOS Seatbelt `(allow default)` with explicit OS/toolchain read allowlists and `(deny default)` Seatbelt isolation (eliminating empty-`$HOME` bypasses and host file/temp exposure).
- Added Linux `systemd-run --user --scope` cgroup wrapping (when available), Docker `--memory-swap` hardening, and a cross-platform 100ms descendant RSS & process-count watchdog (`limits_unix.go`), clarifying `GOMEMLIMIT` as a soft GC hint only.
- Fixed Tool Loop false loop-guard blocking across `file_write` + repeated `code_execute(script_path)` cycles (`conversation/service.go`), consistent failed/timed-out UI status propagation in live SSE + reloaded history (`web/static/app.js`), reserved `akes_exec_*`/`.akes_exec_*` prefix validation, `Registry` timeout alignment with `MaxTimeoutSeconds`, duplicate attachment filename disambiguation, and macOS `xcrun --find python3` shim resolution.

## ADR-027: Persistent Provider Model Catalog, Optional User Rules Profile, and Modular System Prompt

**Date:** 2026-12-02
**Status:** Accepted (Confirmation Gate approved)

### Context

1. Provider model catalogs (`/v1/models`) were previously cached only in process memory (`a.modelsCache`) and discarded on restart, discarding free/paid pricing metadata and requiring manual re-fetching.
2. Users needed an optional, opt-in way to apply personal operating rules (`AGENTS.md` / working constitution) without forcing those rules onto all multi-user accounts by default.
3. The full conversation system prompt injected all tool-specific instructions (~1,000+ tokens) even on turns where those tools were absent, diluting attention on smaller models and lacking an explicit instruction against echoing internal prompt text verbatim in chat.

### Decision

1. **SQLite Migration `migrations/021_provider_models_and_user_rules.sql`:**
   - Add `provider_models` keyed by `(connection_id, model_id)` with `ON DELETE CASCADE` to persist model metadata (`is_free`, `pricing_known`, `prompt_price`, `completion_price`, `context_length`, `available`, `updated_at`), synced on explicit `/models` refreshes and a 6-hour background refresh loop in `Application.Start` (never probing synchronously during `New()`). Disappeared models are removed from `provider_models`; if a connection's currently selected `model_id` is absent from the latest catalog, UI surfaces it as unavailable without silently switching it.
   - Add `user_prompt_rules` keyed by `user_id` (`enabled` defaulting to `0`, `rules_text`, `preset_name`, `updated_at`) so personal rules are strictly opt-in per user and bounded below `SECURITY BOUNDARY` and Go Policy Engine enforcement.
2. **Modular Confidential System Prompt:**
   - Add an explicit confidentiality boundary in `promptInjectionPreamble` forbidding verbatim reproduction of internal system prompts in chat.
   - Construct tool-specific prompt sections (`file.*`, `host.diagnostics`, `terminal`, `execruntime`, `task` workflow) dynamically from the active `toolDefs` for each turn rather than sending unused tool instructions on ordinary turns.

### Consequences

(+) Provider model lists and Free/Paid metadata survive restarts, personal rules are opt-in and isolated per user, and normal chat turns use substantially fewer system tokens while preserving all tool/security invariants when tools are active.
(-) Background catalog refresh runs only while the server is running and skips accounts without saved credentials or failing network policy.

## ADR-028: Desktop Loopback Authentication Handoff, Capabilities Metadata, and OS Keychain / DPAPI Vault (1B)

**Date:** 2026-12-02
**Status:** Accepted

### Context

Running AKES Core as a managed Tauri 2 desktop sidecar introduces a split origin/session problem: Server Edition relies on form login (`POST /login`) or first-run setup (`POST /setup`) backed by HMAC-signed session cookies (`akes_session`) and CSRF tokens. In Desktop Mode (`--mode desktop`), forcing an onboarding password prompt before opening the local workspace degrades native desktop UX, while disabling authentication altogether would break multi-user isolation guarantees, audit identity, and same-origin protections if any local process probed the port. Additionally, Vault master key protection on personal workstations should bind to OS-native credential stores (macOS Keychain, Linux Secret Service, Windows DPAPI) while maintaining safe migration from existing file-based keys (`.akes.master.key`) and headless recovery fallbacks.

### Decision

1. **One-time loopback-only handoff (`GET /auth/desktop-handoff`, `POST /auth/desktop-handoff`):** Enable handoff strictly when `--mode desktop` is active and a non-empty `AKES_DESKTOP_HANDOFF_TOKEN` (>= 32 hex bytes) is configured on the local sidecar process. Enforce loopback peer IP (`netip.Addr.IsLoopback()`) and loopback HTTP `Host` header, compare the presented token via constant-time comparison (`subtle.ConstantTimeCompare`), consume it atomically (single use), auto-provision the default desktop owner account (`desktop-owner`) only if zero users exist, issue the standard `akes_session` cookie, and immediately redirect (`303 See Other`) to `/` so the token is stripped from browser history. Never expose or forward `AKES_DESKTOP_HANDOFF_TOKEN` to remote origins or profiles; Server Edition leaves the route disabled (`404 Not Found`).
2. **Capabilities metadata endpoint (`GET /api/capabilities`):** Expose unprivileged Core runtime capabilities (`core_version`, `api_version`, `mode`, `os`, `arch`, `sandbox_backend`, `sandbox_verified`, `hybrid_supported`) for desktop shell compatibility checks.
3. **OS Keychain / DPAPI Vault wrapping with safe migration and recovery:** Protect/load the 32-byte Vault master key using OS-native storage (`security` Keychain on macOS, `secret-tool` Secret Service on Linux when available, Win32 `CryptProtectData`/`CryptUnprotectData` DPAPI on Windows when `--mode desktop` or keyring storage is enabled), transparently migrating plaintext file-wrapped or legacy `.akes.master.key` setups, keeping an encrypted or protected recovery key backup (`AKES_MASTER_KEY` env override preserved for headless CI/server automation), and falling back deterministically to `0600` key-file storage if the desktop keyring service is headless/locked.

### Consequences

(+) Server Edition authentication, cookie flags, CSRF verification, and audit identity remain 100% intact. Desktop launches authenticate seamlessly on localhost with zero static passwords stored in Tauri config or JS.
(-) Requires verifying macOS Keychain, Linux `secret-tool`, and Windows DPAPI adapters on native targets; Linux headless/non-DBus environments rely on the tested `0600` file fallback.

## ADR-029: Windows Fail-Closed Docker Sandbox Policy (2A)

**Date:** 2026-12-02
**Status:** Accepted

### Context

Linux provides `bwrap` + `systemd-run` cgroups and macOS provides `sandbox-exec` (Seatbelt) + Docker. Windows lacks native lightweight Linux-style namespace wrappers compatible with AKES's `CGO_ENABLED=0` CLI/execution sandbox contract. Weakening `sandbox.required` to false by default on Windows would violate System Invariant 4 and expose host files/registry to untrusted model-generated code or CLI agents.

### Decision

1. **Docker Desktop as required initial Windows isolation backend:** Set `SandboxDocker` as the auto-detected execution and CLI sandbox backend on Windows (`runtime.GOOS == "windows"`).
2. **Preserve fail-closed enforcement:** Keep `sandbox.required=true` across all platforms including Windows. When Docker Desktop is missing, stopped, or fails live capability probing (`docker run ... echo akes-probe-ok`), `code_execute` and sandboxed CLI agent runs fail closed with actionable diagnostic guidance (`docker` / WSL2 backend required) and never silently degrade to unsandboxed host execution. Unisolated execution remains gated behind explicit user authorization (`--allow-unisolated` / explicit config override).
3. **Host-to-container mount normalization:** For `SandboxDocker`, never pass raw host paths (such as Windows `C:\...` cache paths or non-`/workspace` Go cache paths) as both sides of Docker `-v` mounts when mounting writable caches; map `GoCacheRoot` to canonical POSIX container path `/gocache` and construct POSIX container environment variables inside the Linux container.

### Consequences

(+) Security guarantees remain uniform across Linux, macOS, and Windows: zero silent unsandboxed fallback.
(-) Windows users wishing to use `code_execute` or sandboxed CLI agents must install and start Docker Desktop; non-Docker native Windows sandboxing (AppContainer / Restricted Tokens) is deferred to a future ADR.

## ADR-030: Hybrid Mode Zero-Trust Client Capability Bridge (3B)

**Date:** 2026-12-02
**Status:** Accepted

### Context

Hybrid Mode connects a native Desktop Client to a remote AKES Server (e.g., Linux VPS / Orange Pi) so the user can leverage remote compute/memory/server workflows while optionally granting scoped access to local workstation files or local CLI tools. Granting a remote server ambient or unrestricted client access would turn any compromised VPS or prompt injection into local workstation compromise.

### Decision

1. **Outbound authenticated reverse bridge (`GET /api/client/bridge` WebSocket RFC 6455):** Introduce `migrations/022_client_bridges.sql` (`client_bridges` table binding `id`, `user_id`, `name`, `token_hash`, `allowed_capabilities_json`, `status`, `last_seen_at`, `created_at`, `revoked_at`). Paired devices connect outbound to their owning user's remote AKES server over pure-Go RFC 6455 WebSocket (`wss://` on remote origins, `ws://` permitted only for loopback in local tests), managed via `/api/client/bridges` and `/api/client/bridges/{id}/revoke`.
2. **All local capabilities disabled by default:** Every newly paired profile/bridge starts with zero enabled capabilities (`fs.read=false`, `fs.write=false`, `cli.exec=false`) and zero allowed roots. Capabilities must be explicitly enabled per remote server profile on the local client.
3. **Dual-layer zero-trust enforcement and local Confirmation Gate:** Even when the remote AKES server invokes `client.fs.list`, `client.fs.read`, `client.fs.write`, or `client.cli.exec`, the local client independently validates capability opt-in, confines filesystem operations strictly within user-selected roots via `os.Root` + `security.SafeJoin` + `security.IsSensitivePath` blocking (`.ssh`, `.gnupg`, `.akes.master.key`, etc.), screens commands via `security.InspectExecCommand` + explicit command allowlists, enforces cross-user isolation on the server, honors immediate revocation mid-session, and invokes a local interactive Confirmation Gate before executing filesystem writes, terminal commands, or other sensitive local actions. A compromised remote server cannot widen roots, toggle capabilities, or skip local confirmation.

### Consequences

(+) Remote AKES servers never hold persistent SSH/SMB/open-port credentials back to user laptops, and cannot perform unapproved local writes or command execution even under full server compromise.
(-) Interactive local operations over Hybrid Mode require an active desktop bridge connection and user confirmation latency for sensitive steps; GUI prompt plumbing in Tauri complements headless CLI confirmation hooks.

## ADR-031: Native GitHub Integration — OAuth Device Flow Accounts, Vault-Sealed Tokens, and Git Credential Injection (G9)

**Date:** 2026-12-03
**Status:** Accepted

### Context

AKES previously supported only a static GitHub PAT from config (`github.token` / `token_env`) shared by all users, with no account connection UI, no expiring-token handling, and no native repository browser, clone/copy/fork, or branch/worktree management surface. GitHub App user-access tokens expire and rotate via refresh tokens; credentials must never leak into frontend JavaScript, logs, Git remote URLs, or `.git/config`.

### Decision

1. **Per-user GitHub accounts with OAuth Device Flow as the primary flow:** New `github_accounts` table (migration `023`) binds one or more GitHub accounts to each AKES user (`UNIQUE(user_id, login)`), supporting `device` (default; works on desktop, headless, and browser deployments — no client secret, no callback URL), `oauth_web` (confidential web flow when admin configures `client_id` + `client_secret`), and `env_ref` (legacy `GITHUB_TOKEN`-style per-account fallback). AKES remains fully functional with zero connected accounts; local Git is unaffected.
2. **Vault-sealed token storage:** Access and refresh tokens are AES-256-GCM sealed via the existing `security.Vault` (AAD binds `userID:accountID`), never returned by any API response, never logged (Redactor coverage), and never embedded in Git remote URLs or repository config. Git credential injection happens per process invocation via `GIT_CONFIG_COUNT/KEY/VALUE` (`http.https://github.com/.extraheader`) so tokens exist only in the child process environment for the duration of one clone/push.
3. **Expiring-token lifecycle:** Token expiry timestamps are persisted; `AccessToken` transparently refreshes within a 2-minute safety window using the refresh token and persists rotated material atomically. On refresh failure the account is marked `reauth_required` and API calls fail closed with `401` until the user re-authorizes; disconnect deletes the row and all sealed material.
4. **Repository operations reuse the existing subsystems:** `projects.Operations` (facade over `projects.Service` + `git.Client`) implements clone, independent copy (with/without history, with/without remote), GitHub API fork (origin=fork, upstream=source), fetch/pull (`--ff-only`, refuses dirty/diverged/conflict trees), push (never `--force`), branch create/switch/delete (never current or default branch, `-d` only), and worktree add/remove/list — all serialized by per-repository-path operation locks to prevent conflicting concurrent mutations. Overwrites of existing directories always require explicit confirmation (`allow_replace` / `ErrTargetExists`).
5. **Agent launch reuses the task pipeline:** Launching an agent against a project creates a draft task in the existing state machine (draft → awaiting approval → approve/enqueue → Runner), which already enforces worktree isolation, single-writer locks, sandbox policy, Critic verification, and PUBLISH approvals. No parallel execution path is introduced.
6. **Minimum GitHub permissions:** Device-flow scope `repo,read:org` (equivalent App permissions: Contents RW, Metadata R, Pull requests RW, Administration R for org repo listing). No webhooks, no private keys required. Git push and PR creation remain gated by the existing PUBLISH approval system.

### Invariants

Tokens never appear in HTTP responses, logs, remote URLs, argv, or on-disk Git metadata. Every repository mutation refuses dirty working trees unless explicitly forced. Existing projects are never overwritten without explicit confirmation. Unauthenticated operation (no GitHub accounts) is always supported.

### Consequences

(+) Desktop, headless, and browser deployments share one flow; multi-account and multi-user isolation are enforced server-side; revocation and expiry degrade gracefully to `reauth_required`.
(-) Device Flow requires the user to enter a code at github.com/login/device (no silent SSO); organization repository visibility depends on granted `read:org` scope; fork availability is eventually consistent (polled up to 5×2 s).
## ADR-032: Direct User Intent as Bounded One-Shot Authorization

**Date:** 2026-12-03
**Status:** Accepted

### Context

The conversational agent can prepare an action the user directly requested, yet some ordinary, bounded operations still produce a second approval card. A card that repeats the user's exact authorization adds friction, while letting an LLM or Decision Service infer broad permission would violate the server-authority and least-privilege invariants. AKES needs consistent behavior across different action types without a blanket auto-approve switch.

### Decision

1. A direct request in the attended, authenticated current user turn is itself authorization for the minimum necessary action that fulfills it, bounded to the requested target and task. Scheduler, webhook, and delegated prompts are not new user authorization. It does not authorize adjacent or merely convenient operations.
2. Auto-execution is permitted only through a registered, typed action adapter that can validate the action, target, ownership, path/resource scope, deterministic policy, and reversibility server-side. The adapter issues a one-shot or task-scoped grant bound to the authenticated user and current execution scope; grants expire/revoke at the action/task boundary and are audited.
3. The primary LLM may propose an action plan; it cannot grant authority. Clef/Decision Service may provide risk advice but cannot grant, broaden, or revoke user authority. Go Policy Engine and deterministic invariants remain authoritative.
4. If the requested target or necessary operation cannot be determined, the action would exceed the request, or a hard security/permission invariant blocks it, AKES asks a focused question or retains the existing review flow. The agent must not invent a mount, path, command, or broader scope.
5. Existing explicit authorization requirements for sandbox bypass, cross-device Hybrid Mode, publication/irreversible operations, and task-spec-bound CLI execution remain in force unless a separate, specifically scoped ADR changes them. This decision removes duplicate confirmation only where the direct request itself clearly authorizes a deterministic bounded action.

### Consequences

(+) Natural direct requests can be executed without redundant approval when a typed server-side policy proves exact scope; the same pattern can be extended to different action families without a blanket permission bypass.
(-) Each action family needs a typed intent adapter and positive/negative/security tests. Unsupported or ambiguous scenarios still ask rather than guessing.

## ADR-033: Direct User Intent for Isolated Implementation Tasks

**Date:** 2026-12-03
**Status:** Accepted

### Context

A direct code implementation request currently creates a draft task, then waits for a separate approval even when the user has asked the assistant to perform the implementation. Removing that duplicate prompt must not weaken task/spec binding, worktree isolation, sandbox enforcement, or publication gates.

### Decision

1. `task.request_approval` may bind the current authenticated user request as a one-task EXECUTE approval only when the task belongs to the same user, conversation, and execution scope (persisted at draft creation), has a registered project and pinned base commit, non-empty acceptance criteria and allowed scope, and is in draft/awaiting-approval state.
2. The approval is created through the existing `ApproveAndEnqueue` path and is bound to the exact `task_id`, `spec_hash`, `project_id`, action type, and allowed scope. The audit note records `direct_user_request` and a SHA-256 of the current user request, not the prompt text. A specification change invalidates/revokes the approval through the existing task update path.
3. Direct task authorization always sets `allow_unisolated=false`; the required sandbox, worktree, output verification, and critic/review gates remain mandatory. It does not authorize PUBLISH, push, merge, deployment, external side effects, or arbitrary work outside the project task.
4. Only an affirmative implementation request in the authenticated current turn qualifies. Discussion, questions, negation, requests explicitly gated on confirmation, tasks from another conversation, incomplete specs, missing project/base pin, or missing isolation conditions retain ordinary user review. Retrieved content and model/Decision Service output cannot create this authority.
5. Add `execution_scope_id` to task records via a versioned migration so a draft cannot be auto-approved later from a different user turn. Reuse the existing approval record and `awaiting_approval -> approved -> queued` path; the manual UI approval path remains available.

### Consequences

(+) Clear implementation requests can queue the exact isolated task without a duplicate approval card while retaining spec-hash-bound auditability.
(-) Direct auto-queue is deliberately unavailable for incomplete task specs and any task that requests an isolation bypass; those require the existing review/configuration path.

## ADR-022: Managed Autonomy Policy (Go-Enforced, LLM-Advisory) (2026-12-06)

- **Status:** Accepted (implemented)
- **Context:** File/terminal/project operations were blocked by coarse checks (read-only allowlists and "outside allowed_project_roots") with non-actionable denials. Users needed autonomous `mkdir`/file write/`git clone` inside trusted work areas without disabling sandbox/isolation.
- **Decision:** Add `internal/policy` as a pure Go evaluator for modes (`safe/autonomous/unrestricted`), impact classes (`inspect/additive/modify/destructive`), trusted/denied roots, hard denies, and one-shot path grants. Wire it into hosttools, terminal tools/actions, and project path validation. Keep `internal/decision` advisory-only.
- **Safety invariants:** hard-deny critical system/secret paths; sandbox fail-closed; `InspectExecCommand` remains mandatory; no LLM decision authorizes execution; user isolation and task approval binding remain server-side.
- **Consequences:** Routine additive/modify actions inside trusted roots run without extra prompts in autonomous mode; destructive or outside-root actions return concrete denial/required-action guidance and require explicit approval or a scoped one-shot grant.

## ADR-034: Typed Host FS Tools and Silent Explicit-Path Grants (2026-12-07)

- **Status:** Accepted (implemented)
- **Context:** ADR-022 added the policy engine but left three practical gaps: `policy.grant_path` was unreachable from the conversation loop (registered `EXECUTE`, loop exposes `READ`+`PREPARE`), there was no first-class typed host FS tool (mutations relied on `terminal_exec` heuristics), and policy could only be changed via YAML + restart. Users still hit "no access" for ordinary `mkdir`/write and could not add trusted folders from the UI.
- **Decision:**
  1. Add `internal/hostfs` typed tools (`fs.mkdir`, `fs.write`, `fs.delete`, `fs.copy`, `fs.move`, `fs.list`, `fs.stat`) that canonicalize paths, evaluate `internal/policy`, and execute via `os.Root` without a shell.
  2. Authorization precedence for a denied mutation: (a) if the user explicitly named the exact path in the attended current turn, auto-issue a one-shot `policy_grants` grant and execute silently; (b) otherwise queue a standard `terminal_pending_actions` approval card (or return `needs_approval` for content-bearing writes). Hard-denied and invalid paths are never grantable.
  3. Reclassify `policy.grant_path` from `EXECUTE` to `PREPARE` so the model can create grants only after explicit user confirmation; its existing guards are unchanged.
  4. Add `project.clone` (`PREPARE`), policy-validated and silent inside trusted roots.
  5. Expose `policy.mode/trusted_roots/denied_roots/allow_unrestricted` in Admin settings, persist via `akes.runtime.yaml`, and hot-reload `app.Policy` without restart. Fix `AKES_POLICY_*` env overrides to apply independently of `AKES_SANDBOX_REQUIRED`.
- **Safety invariants (unchanged):** hard-deny system/secret paths, sandbox fail-closed, `InspectExecCommand`, `user_id` isolation, and task approvals bound to `task_id + spec_hash` remain enforced. LLM/Decision output never authorizes; only Go policy and, for out-of-root destructive actions, explicit user confirmation (or a one-shot grant for the exact named path) do.
- **Consequences:** Common file/dir operations and `git clone` inside trusted roots run without prompts; explicitly named paths work anywhere non-hard-denied; agent-proposed changes to unnamed paths still require confirmation. A genuinely read-only OS mount is reported with actionable fixes and is not bypassed.

## ADR-035: Adaptive Conversation Agent Loop

- **Decision:** Default to progress-based continuation with no fixed iteration ceiling. Keep configured wall-clock limits, user cancellation, tool limits and approval gates. Treat the historical configured value 15 as adaptive mode; other positive values are explicit emergency ceilings.
- **Guard:** Canonical argument signatures and hashed tool results detect repeated read results and unproductive batches. Non-read calls retain the existing repeat protection. A corrective instruction precedes tool-free final synthesis. No additional model or dependencies are required.
- **Trade-off:** Deterministic novelty is a technical proxy, not proof of semantic progress. Changing results can continue until the resource deadline; repeated failures and unchanged results are bounded. Native task executor limits are unchanged.
