# State Ledger — AKES

## Current Release: v0.3.1 — Production Julia 2 Decision Service, Managed Runtime Bootstrap & Shared-State Batching

- **Recent Runtime & UX Fixes (2026-11-30 / 2026-12-01):**
  - Host execution & diagnostics: fixed `terminal_exec` and `ClassifyCommandRisk` to parse space-delimited command strings (e.g. `docker ps -a`, `df -h`) when passed as single strings without pre-split `args`; listed `docker ps [-a|-q]` directly in `terminal_exec` tool description.
  - LLM system prompt & internal chatter: eliminated tool-planning monologue and retry commentary ("Проверю хост...", "Попробую еще раз...") in [internal/conversation/service.go](file:///Users/AVP-Dev/Downloads/Github/My/akes/internal/conversation/service.go) with concise instructions to deliver only synthesized user answers and use valid Markdown table format.
  - Adaptive Response Rendering & fallbacks: enhanced [web/static/app.js](file:///Users/AVP-Dev/Downloads/Github/My/akes/web/static/app.js) with robust support for borderless markdown tables, unfenced adaptive JSON blocks (`metrics`, `status`, `callout`), and pseudo-XML tag fallbacks (`<callout>`, `<status>`, `<checklist>`). Added automated tests 15–17 in [tests/frontend_test.js](file:///Users/AVP-Dev/Downloads/Github/My/akes/tests/frontend_test.js).
  - Conversation quality: clarified prompt priority (latest user turn over retrieved memory), kept ordinary discussion/planning out of tracked task workflows, and removed the rule implying read-only source inspection needs approval. Clarification, todo, project binding, and task tools now describe when their stateful action is appropriate; tool array schemas include item types. Cross-conversation search for short follow-ups uses only the immediately preceding user turn. Added an opt-in, authenticated 15-minute sanitized prompt snapshot (`diagnostics=1` on a message POST; read via `/api/conversations/{id}/debug-context`) with secret redaction, visible text parts, image payload omission, actual response model, and token/truncation counts. Temperature is opt-in per model; migration 015 disables only the prior hardcoded 0.2 default. See ADR-017.
  - Attachment coverage: aligned the picker with server-side validation for common image, audio, video, office, archive, and text/code formats; added bounded local extraction for PPTX, OpenDocument, RTF, and text members in ZIP/EPUB archives, plus configured-parser fallback for older binary Office documents.
  - Host diagnostics & exploration: exposed `ls`, `find`, `stat`, `file` in `terminal_exec` description, generalized `isAllowedLS` and `isAllowedDF` (path args in `df -h|-k|-hT`), and added logical host-inspection chaining in `systemPromptForLang`.
  - CLI agent discovery & auth hints: `resolveBinaryPath` in [internal/agents/adapter.go](file:///Users/AVP-Dev/Downloads/Github/My/akes/internal/agents/adapter.go) now probes user/local bin paths (`~/.opencode/bin`, `~/.bun/bin`, `~/.local/bin`, `~/.cargo/bin`, `~/go/bin`, `~/.npm-global/bin`) when systemd `PATH` is minimal; `agent.status` includes `login_hint` (`akes cli-login <agent>`) and `adapterAuthMarkerFiles` covers `.omp/agent/auth.json` and `.pi/agent/auth.json`.
  - Web chat UI: collapsed thinking blocks by default, deduplicated `tool_start`/`tool_result` rows in `Шаги агента`/`Agent steps`, localized stream UI for EN/RU, and added compact response duration in `.msg-actions`.
  - In-Chat Approvals & Turn Integrity: intermediate tool iterations are cleanly bundled into a 3-level collapsible `Agent Activity` widget (level 1: count summary, level 2: step list, level 3: tech details) preventing cluttered assistant bubbles; un-truncated `ActionApproval` payload restores in-chat approval cards live and across page reloads; pending actions are persisted in SQLite (`migrations/017_terminal_pending_actions.sql`) with atomic transition guarantees; safe read-only docker subcommands (`ps`, `images`, `container ls`, `image ls`, `stats --no-stream`, `version`, `info`) run without approval while `inspect` requires confirmation; explicit in-chat text confirmation («подтверждаю», «разрешаю») allows continuing turns directly with multi-action ambiguity guards and 15-minute TTL; Adaptive Response Rendering supports `metrics`, `status`, `callout`, `progress`, and `checklist` components with safe code block fallback.

- **Local Decision Service and managed models (2026-11-30):**
  - Added one typed, capability-aware decision service, versioned semantic profiles, a persistent Julia 1.5 ONNX INT8 adapter, and a pure-Go tokenizer. AKES remains `CGO_ENABLED=0`; one loaded session is shared and the optional managed ONNX Runtime library is stored outside the DB/Git tree.
  - Added a pinned model catalog, hash/size-verified downloads, progress/cancel, secure local import, adapter compatibility checks, activation/deactivation, update discovery, and guarded model/runtime removal. Settings UI exposes lifecycle and advanced CPU/timeout controls.
  - Decision hints now reach conversation intent/complexity/strategy/model/tool/web/memory routing; extracted attachment content can receive a processing recommendation; memory candidate proposals use a first-pass filter and FTS relation suggestion; terminal action risk and critic coverage are logged in shadow mode. Existing provider, tool registry, Policy Engine, approvals, and sandbox remain authoritative.
  - Added task planning/execution/verification/acceptance gates with criterion-level artifact evidence bound to the latest workspace revision. Agent prose is rejected as proof, missing/failed evidence blocks completion, and edits invalidate evidence. Existing task/execution state is reused.
  - Audit follow-up on 2026-11-30 used the managed installer on isolated NYX temp data and passed download/checksum/activation/inference/DB-reload/adapter-reload/deactivation/removal/reinstall. This is not a full AKES process restart. The 100-case, 23-profile corpus scored 47% INT8 and 46% original FP32 accuracy; FP32/INT8 argmax agreed on 99%, so model quality is inadequate for active semantic routing. Four-thread warm p50/p95 were 63/134 ms; ARM64, live primary-LLM A/B, full thread sweep, and the final Acceptance Gate remain unverified. See [audit handoff](julia-decision-audit-handoff.md), [Local Decision Service operations](local-decision-service.md), and ADR-018/019 in [docs/decisions.md](decisions.md).
  - Diagnostic and Quality Remediation (2026-11-30): Verified adapter parity with official PyTorch runtime (delta 0.0093). Identified and fixed critical state pollution bug in `internal/conversation/service.go` where tool schema dumping corrupted user intent classification. Removed retrieval suppression on `memory_required=false`, making memory retrieval fail-open. Partitioned the 100-case benchmark into 50-scenario tuning (`akes_decisions_tuning_v1.json`) and 50-scenario held-out evaluation (`akes_decisions_eval_v1.json`) sets (50% tuning / 44% eval / 47% total). Established strict shadow enforcement for critical profiles (`action_risk`, `approval_recommendation`, `verification_completeness`, `plan_completeness`) and surveyed viable zero-shot replacement models (Laya Multilingual, GLiNER Multi-Decide). All 8 required checks in `./scripts/verify-project.sh` passed cleanly. See [detailed quality audit](julia-decision-quality-audit.md) and ADR-020 in [docs/decisions.md](decisions.md).

- **Next Roadmap (v0.3.0 — Full Agent Parity):**
  1. MCP `stdio` transport (+ `resources`/`prompts` discovery) to unlock local MCP servers (Playwright, GitHub, Postgres, etc.).
  2. Mid-turn steering queue in the conversation agent loop + web UI.
  3. Core Memory Blocks (`human`, `persona`, `project`) + scheduled background memory consolidation.
  4. Interactive Telegram approval/rejection buttons for `terminal_request` / `task.request_approval`.

- **Core Optimization (Stage 1):**
  - Multi-phase context compression: zero-LLM historical `tool` output pruning (`pruneOldToolOutputs`) in [internal/context/builder.go](file:///Users/AVP-Dev/Downloads/Github/My/akes/internal/context/builder.go) + incremental rolling summarization (`GetLatestSummaryState`, `trySummarize`) in [internal/conversation/service.go](file:///Users/AVP-Dev/Downloads/Github/My/akes/internal/conversation/service.go) preserving G8 single-request plain chat.
  - `Stable / Context / Volatile` prompt layering (`CurrentDate` in volatile tail) + provider-aware `prompt_cache_key` in [internal/llm/openai.go](file:///Users/AVP-Dev/Downloads/Github/My/akes/internal/llm/openai.go).
  - `conversation.search` tool over SQLite FTS5 (`SearchMessagesFTS`) with strict `user_id` isolation.
  - Pre-execution shell content inspection (`InspectExecCommand` in [internal/security/cmdfilter.go](file:///Users/AVP-Dev/Downloads/Github/My/akes/internal/security/cmdfilter.go)) wired before `security.WrapCommand` in [internal/execution/toolbox.go](file:///Users/AVP-Dev/Downloads/Github/My/akes/internal/execution/toolbox.go).
- **Procedural Skills & Reliability (Stage 2):**
  - User-isolated, versioned procedural skills (`migrations/012_skills_and_todos.sql`, [internal/skills/](file:///Users/AVP-Dev/Downloads/Github/My/akes/internal/skills/store.go): `skill.list`, `skill.view`, `skill.save`, `skill.archive` + `skill_revisions`).
  - `FallbackProvider` ([internal/llm/fallback.go](file:///Users/AVP-Dev/Downloads/Github/My/akes/internal/llm/fallback.go)) and `ResolveRoleFallbacks` ([internal/app/providers_handlers.go](file:///Users/AVP-Dev/Downloads/Github/My/akes/internal/app/providers_handlers.go)) enforcing `local_only` and `allow_paid_auto_fallback`.
  - `conversation.clarify` and `conversation.todo_update` (`conversation_todos` table + SSE `todo` events).
- **Autonomy & Integrations (Stage 3–4 & Runtime Wiring):**
  - Pure-Go SSRF-safe JSON-RPC 2.0 MCP client ([internal/mcp/client.go](file:///Users/AVP-Dev/Downloads/Github/My/akes/internal/mcp/client.go)) wired to `mcp.servers` config; non-allowlisted tools default to `AccessExecute` without bypassing server approvals.
  - SQLite-backed recurring job scheduler (`migrations/013_scheduler.sql`, [internal/scheduler/scheduler.go](file:///Users/AVP-Dev/Downloads/Github/My/akes/internal/scheduler/scheduler.go)) wired into `Application.Start` / `Close`.
  - Read-only subagent (`conversation.delegate_readonly` in [internal/conversation/subagent.go](file:///Users/AVP-Dev/Downloads/Github/My/akes/internal/conversation/subagent.go)) inheriting parent `toolFilter` without privilege escalation.
  - Fail-closed Telegram gateway ([internal/gateway/telegram.go](file:///Users/AVP-Dev/Downloads/Github/My/akes/internal/gateway/telegram.go)) wired to `telegram` config with `AllowedChatUsers` mapping and persistent per-chat conversations.
- **Documentation & Governance:**
  - All project, architecture, verification, and decision documentation migrated to English, aligned with `agent-starter-kit`.

## Previous Milestones (G7–G8, v0.2.0–v0.2.1)

- **v0.2.1:** Automatic conversation history retrieval and host diagnostics (`terminal` tools).
- **v0.2.0 (G8):** Capabilities pipeline, NVIDIA Free preset, local-first PDF/video evidence, shared credential rate limiter, single-request plain chat invariant.
- **G7 (G7.0–G7.7):** Lightweight Multi-User & RBAC, encrypted personal provider vault, SSRF hardening, usage budgets & atomic SQLite reservations, crash-safe backup/restore.

- **Julia 2 Production Integration & Final Verification Gate (2026-12-01):**
  - **Automated Runtime Bootstrap:** Implemented `EnsurePythonRuntime` in `internal/decision/system_check.go`. If no validated Python environment is detected, Local Model Manager automatically provisions a private virtual environment at `<model_root>/runtimes/julia2-venv` using the host `python3` and installs CPU-only dependencies (`torch`, `safetensors`, `tokenizers`, `numpy`) without requiring manual user setup.
  - **Latency Benchmark & Discrepancy Resolution:** Measured un-cached Julia 2 INT8 performance on target host `nyx`: cold trunk initialization is 7.18s; warm sequential single-question forward pass on 4 CPU threads is 472 ms; multi-question evaluation with shared state groups 8 profile questions into a single state pass taking 1.79s (224 ms/question, ~2x speedup); batching across separate states takes 346 ms/item. Clarified that the prior ~30–45 ms note originated from bash mock script execution in unit tests, not neural CPU inference.
  - **Darwin RAM Calculation Fix:** Replaced inaccurate `hw.memsize` (which reported total physical RAM) with `vm_stat` parsing (`free + inactive + purgeable + speculative` multiplied by page size) in `internal/decision/system_check.go`. Added unit tests `TestParseVMStatOutput` and `TestAvailableRAMMB`.
  - **Batching & Functional Routing:** Added state-based grouping in `julia2_runner.py` with `shared=True` execution. Populated structured `Intent`, `ToolRequired`, `WebSearchRequired` hints in `conversation.DecisionHints` while preserving fail-open execution and strict shadow security policies.
  - **End-to-End A/B Verification:** Implemented 12-scenario A/B benchmark in `internal/conversation/ab_decision_test.go` covering user intent, web search routing, tool necessity, memory retrieval, task monitoring, and insufficient evidence. All 12 scenarios passed cleanly.
  - **Lifecycle, Concurrency & Cancellation Safety:** Verified graceful shutdown, context cancellation process recovery (`TestJulia2Adapter_ContextCancellation`), concurrent calls (`TestJulia2Adapter_ConcurrentCalls`), model switching rejection during active leases (`TestImportActivationLeasesAndSafeRemoval`), and complete remote lifecycle on `nyx` (`TestJulia2LifecycleNYX`, 41.83s).
  - **ADR-021 Recorded:** Formalized in [docs/decisions.md](decisions.md).

## Decision Models Comparative Evaluation (2026-11-30)

- **Prior Defect Remediation:** Committed in `152b28a` (`fix(decision): clean turn state context and enforce fail-open memory retrieval`). Tool schema context pollution removed; fail-open memory retrieval restored; regression tests passing.
- **Comparative Empirical Evaluation on `nyx`:** Evaluated Julia 1.5 (baseline), ARBITER-272M, Qwen2.5-0.5B-Instruct, and Julia-2 INT8 across screening (50 cases) and extended (100 cases, EN/RU/BE/DE) suites.
- **Winner Identified:** Julia-2 INT8 (1.06B) achieved 76.0% overall accuracy (vs 47.0% Julia 1.5), 81.8% on Russian/Belarusian, 94.0% permutation invariance, and clear error separability (0.34 confidence floor on errors).
- **Architectural Policy Accepted (ADR-018):**
  - Layer 0 (deterministic Go) permanently owns `action_risk`, command inspection, and Confirmation Gate policies.
  - Julia 1.5 is deprecated due to verified semantic defects.
  - Decision models serve in an advisory capacity only.
  - Julia-2 is positioned as an optional local sidecar daemon via UDS/IPC to preserve `CGO_ENABLED=0` and single-binary packaging.
- **Detailed Documentation:** [decision-models-evaluation.md](decision-models-evaluation.md), [local-decision-service.md](local-decision-service.md).
- **Julia 2 Decision Service Integration:**
  - Integrated **Julia 2 INT8** (`supersoniclabs/julia-2-int8`) as primary recommended local decision model and **Julia 2 INT4** (`supersoniclabs/julia-2-int4`) as compact alternative.
  - Retained Julia 1.5 as legacy compatibility provider; excluded from recommended models.
  - Implemented managed child process inference via stdio line-delimited JSON (`internal/decision/julia2_runner.py`), preserving AKES single-binary `CGO_ENABLED=0` invariant without requiring CGo or external HTTP microservices.
  - Automated full process lifecycle: lazy on-demand start, synchronized requests, crash recovery and restart, idle timeout unloading (10 min) to release memory, clean termination on shutdown.
  - Added pre-flight system checks (`decision.CheckSystemResources`) verifying free RAM (>= 2.0 GB INT8, >= 1.5 GB INT4) and disk space without arbitrary hardcoded 16 GB limits.
  - Maintained 100% deterministic Go enforcement for critical security boundaries (`action_risk`, Confirmation Gate, shell filter).
  - Enforced fail-open default confidence threshold of 0.70 with per-profile overrides, ensuring low-confidence decisions never suppress memory retrieval or tools.
  - Verified end-to-end on target Linux x86_64 host `nyx`: installation, real inference (Russian/English), simulated restart, INT8-to-INT4 switching, crash recovery, deactivation, model deletion, and operation without models. ADR-019 recorded in [docs/decisions.md](decisions.md).

## Open Platform / Live Verification Items

- Live cloud LLM APIs, external ASR APIs, GitHub API (`GITHUB_TOKEN`), real mobile iOS/Android HTTPS testing, and live paid CLI agent sessions remain environment-dependent (`NOT RUN / BLOCKED` without live credentials).
- Live Linux `bwrap` verification on target `nyxos` host pending VPN/SSH availability.
- **Unified Parallel Line Merge (v0.3.1-dev):**
  - Combined `feat/chat-approvals-and-turn` and Julia 1.5 line on `master` (`f789d31`).
  - Terminal pending actions migrated to SQLite `terminal_pending_actions` (`migrations/017_terminal_pending_actions.sql`) with atomic execution state transitions (`executing` -> `completed`/`failed`), 15-minute universal TTL, crash recovery, and Docker read-only safety hardening (`inspect` -> `medium`).
  - Single-turn Agent Activity bundling with 3-level collapsible display and Adaptive Response Rendering (SVG charts, flow diagrams, sequences, breakdowns, `data-plain-text` export/TTS).
  - Decision Service and Local Model Manager (`migrations/016_local_models_and_gate_evidence.sql`) unified with Julia 1.5 adapter retained in non-blocking shadow mode for experimental evaluation without compromising deterministic policy engines.
  - Frontend test suite (`tests/frontend_test.js`, 14 tests) integrated into `scripts/verification-profile.tsv`, verified across 8 required Acceptance Gate checks (static, vet, positive, frontend, race, security, amd64 build, arm64 build).
  - Open note retained: cross-user admin access to task gates remains recorded for future authorization review without unilateral permission model changes.
