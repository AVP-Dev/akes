# AKES — G7: Providers, Authentication & Usage Management

**Status:** G7 implementation specification following prior stabilization. Lightweight Multi-User + Providers, Authentication & Usage Management.

**Baseline:** `4e733bc97c6dc79d6291341127d024dcd3488c2e`; CI 46195044628 success. DEF-011 remains an open platform and integration acceptance item. Check the current SHA before making changes; do not treat previous reports as independent code verification.

**Repository:** https://github.com/AVP-Dev/akes

**Proposed path:** `docs/provider-management.md`.

## 1. Work Order

1. Inspect the current codebase, Agent Starter Kit instructions, Git/CI state, previous audits, and fixes. Spot-check DEF-008/009/010, including restore crash recovery (not merely returning an error), absence of false success, and preservation of invariants. Fix confirmed blocking defects before extending the affected subsystem.
2. Execute G7 sequentially according to Section 12. Implement user isolation and migration first, followed by connections. Do not duplicate already implemented functionality. Record ADRs, tests, and documentation at each stage.
3. A sequential G7 implementation cycle is permitted within the described scope, with atomic commits and pushes to master with CI verification. Stop if scope expands substantially, a mandatory security mechanism is unavailable, or external irreversible actions are required. Do not cut tags/releases, and do not implement G4b/G6. Do not use paid resources without permission. Do not consider DEF-011 closed based on mocks or cross-builds.

## 2. Goal and Invariants

A unified interface for managing cloud APIs, user subscriptions, external CLIs, and local models, with independent model configuration per role and tracking of availability, costs, and limits.

AKES becomes a lightweight multi-user self-hosted application with two human roles, Admin and User, while remaining a standalone Go monolith with SQLite, an embedded UI, and Native Executor. External CLIs and local model servers are optional. Do not introduce a separate proxy service, message broker, Redis, or a new database without proven necessity. Do not create a mandatory dependency on a single vendor. Support Linux AMD64/ARM64 and keep resource consumption minimal.

Separate entities cleanly: provider (protocol/endpoint), connection (specific account and authentication method), model (identifier and capabilities), executor (native or CLI), role profile (selection of connection and model), and budget policy. A single provider may have multiple connections; a single profile may use one of them. A subscription is not equivalent to API credits, and a CLI is not equivalent to a general-purpose LLM API.

## 3. UI Settings

Use the existing Settings section and AKES design (RU/EN, mobile-first). Provide dedicated subsections:

| Section | Contents |
|---|---|
| API Providers | Cloud APIs, endpoints, models, separate credentials, connection check |
| Subscriptions | Officially supported accounts/subscriptions and available authentication methods |
| CLI Agents | Detection, version, authentication, capabilities, and CLI status |
| Local Models | Ollama, LM Studio, llama.cpp, and compatible local/network endpoints |
| Speech & Vision | Independent ASR, Vision, and optional text formatter |
| Model Routing | Assignment of models and executors by role, project, and task |
| Usage & Limits | Measured usage, available quotas, limits, reset times, and budgets |

For a connection: create, rename, enable/disable, test, update credentials, and delete with a warning about dependent profiles. Display connection type, endpoint, model, authentication, availability, last check time, and known limitations. Mask secrets. Do not display a success status without factual evidence. Connection testing must not trigger a paid request without a clear policy/warning; separate configuration validation from a live probe.

### 3.1. First Launch (Setup Wizard)

For a fresh installation, do not activate any provider, including NVIDIA, and do not preselect a specific model. NVIDIA remains a regular preset. Migrate existing installations while preserving explicitly configured connections and profiles.

Reuse the existing setup/auth flow and the same connection management forms/APIs as in Settings. Steps: create the first administrator account (username and password) → connect a Cloud API, Subscription, Local Model, or detected CLI → choose default conversation model and executor → optional profiles for Critic, Vision, ASR, and others. Allow skipping AI configuration, returning to a previous step, re-testing, and resuming setup after a restart. When no suitable model is configured, the UI, settings, and available work with local data remain accessible; AI actions display a clear "Not configured" status. A CLI alone does not guarantee conversational model availability.

Display only real connection capabilities. Do not require a live paid request to complete the wizard. Do not enable a paid fallback automatically. Do not store entered secrets in browser persistent storage. After completion, all parameters remain accessible in Settings without re-running the wizard.

### 3.2. Quick Selection Directly in Conversation

In the chat header (or a compact bar above the input field on mobile), display two independent selectors: "Conversation Model" (connection/provider + model) and "Executor" (Native or a specific external CLI). For Native, task/executor settings allow selecting the Writer model; for CLI, model selection is shown only if the adapter officially supports it. A separate Critic profile remains configurable via task/role settings; the absence of a Critic does not bypass mandatory review.

The selectors use the same catalog of connections and models as Settings; they do not create a separate key store or independent routing. Show the connected account by a safe display name, model, availability, and capability limitations; distinguish unavailable options, unknown capabilities, and missing configuration. A "Manage Connections" link navigates to Settings, where a connection can be added and the user can return to the current conversation.

By default, changing a selector in chat applies to the current conversation (or task draft for the executor) rather than modifying personal settings. Provide explicit "Set as Default" and "Use Default Settings" actions. Personal defaults, role profiles, and available project settings are stored in Settings. Selection precedence: explicit task override > applicable conversation override > project profile > personal role profile; an active attempt always uses its pinned configuration. If no override is set, a profile inherits personal settings according to the role rules. Do not force a single model across all roles.

Switching the model does not create a new conversation or delete history/memory. The next request is constructed from existing context, respecting the new model's capabilities and context window. Do not send history, attachments, or code to a new provider in violation of the data transfer policy; when crossing trust boundaries, display a warning and obtain required consent. If a model is unavailable, do not silently substitute another one.

During generation, switching the model applies to the next request without altering the active stream. The user may explicitly stop generation and retry the request on the new model; do not automatically replay already executed tool actions. Changing the executor in chat affects new tasks/drafts, and for an already started task applies only through the existing controlled `SwitchExecutor` preserving budget, specification, and workspace. Do not silently alter approved specifications or active attempts. Record the actually used model in messages/attempts without exposing credentials.

### 3.3. Settings and Single Source of State

Settings provides persistent management of connections, keys, defaults, role profiles, limits, and policies. Chat provides quick selection from already available connections without re-entering keys. The Wizard performs initial configuration using the same mechanisms. All three surfaces use a shared server-side service and SQLite / the existing consistent configuration mechanism; do not introduce three independent configuration systems.

Saving settings must be validated and consistent: on error, do not show success, do not apply invalid data to the running application, and preserve the previous working configuration. Verify behavior when disabling a selected connection, changing defaults in another window, and restarting the server. Restore selector state and conversation overrides after page refresh. Keep the UI minimalist, RU/EN, and mobile-first; advanced settings must not clutter the chat.

## 4. Cloud APIs

Retain the current OpenAI-compatible adapter and extend it only for verified protocol differences. Initial candidate list for research: NVIDIA NIM, OpenAI, Google Gemini, DeepSeek, Qwen, GLM, MiniMax, Kimi/Moonshot, Custom API; add others as needed. This is a candidate list, not a promise of ready-made integrations. If a provider is incompatible with the existing protocol, evaluate a minimal separate adapter.

For each connection: unique ID, human-readable name, adapter type, base URL, credential reference, selected model, timeouts, generation parameters, and limits where supported. Allow multiple connections to the same or different providers simultaneously. Do not require a single global API key. Allow manual entry of a model ID when no model catalog is available; do not mark such an ID as verified.

Check capabilities of a specific model: chat, streaming, tool calling, structured output, vision, context window, and usage metadata. Clearly distinguish unknown vs. unsupported capabilities. Do not treat OpenAI API compatibility as a guarantee of support for all features.

## 5. Subscriptions and Accounts

Target scenarios for investigation: ChatGPT/Codex, Google AI Pro/Gemini (including available official CLIs), Kimi, GLM, and other subscriptions, including Anthropic only within officially permitted access. The list is open-ended.

For each subscription, separately verify current documentation, license terms, permissibility of headless/server usage, official sign-in method, regional and account restrictions, available models, capabilities, and limit data sources. Record verification results and verification date.

Support only official OAuth/device login, authorization via the native CLI, SDK, or other documented methods if they permit the intended scenario. Do not extract internal browser tokens, cookies, or subscription credentials to impersonate a third-party API, do not bypass plan limits, and do not promise compatibility for arbitrary subscriptions. Do not rely on unverified internal endpoints as a hard dependency.

Separately determine whether a subscription can be used:

- As an external Writer via an authorized CLI.
- As a control-plane model (Conversation, Supervisor, Critic, Native Writer) — only if a permitted interface with the required capabilities is available; running a CLI alone does not guarantee this.
- As a source of authoritative quotas/usage — only if a supported mechanism exists.

If an account supports only the first scenario, display this in the UI. If none are supported, show an Unsupported status with an explanation. Do not automatically convert a subscription into a paid API. Do not mix subscription billing with API billing.

Sign-in, status check, re-authorization, and connection revocation must be available in a secure manner. When an official CLI exists, prefer delegating authorization to it without copying its tokens into AKES. For official OAuth, implement state/PKCE protection and refresh/revocation handling according to the protocol.

## 6. CLI Agents

Reuse existing adapters and G3 results. Codex, AGY/Antigravity, OpenCode, Pi, OMP, Claude Code, Kilo, and Generic CLI are candidates depending on actual support.

Display executable, version, detection status, auth status (if reliably determinable), capabilities, selected launch profile, and last live check. Distinguish installed, authenticated, mock-tested, live-tested, platform-verified, unavailable, and unknown. Do not assume a detected binary is authenticated.

Do not modify personal CLI settings without explicit agreement. Isolation and official authorization must be compatible; grant an executor only the necessary access and do not expose the entire home directory. If secure authorization is not possible, block execution and explain why.

## 7. Local Models

Connections to Ollama, LM Studio, llama.cpp, and other compatible model servers. Models may run on the AKES host, another PC on the local network, or a separate server over a trusted network/WireGuard. AKES is not required to load models itself or manage GPUs.

Support a separate endpoint, model ID, optional key/auth, timeout, capabilities, and availability status. Do not require a cloud API key for a server that does not need one. Check the endpoint and model separately. If the local machine goes offline, do not hang and do not fall back to the cloud without an allowed data transfer policy.

Explicitly distinguish access to permitted private model addresses from arbitrary outbound requests. Configuring a custom endpoint is an operation by an authenticated user within an administrator-approved network policy; restrict SSRF, redirects, DNS rebinding, and access to metadata and internal service endpoints. Do not block all of RFC1918, since local models are an intended scenario. Require TLS for remote connections, with no insecure certificate verification bypass by default.

## 8. ASR, Vision, and Other Capabilities

Build on G4 results; do not create a second speech processing system. Separate ASR credentials, endpoint, model, language, and parameters. Candidates from NYX Vox: Groq, Speechmatics, Deepgram, ElevenLabs, Azure Speech, NVIDIA, Gemini, GigaChat; support for any specific API requires verification. Local ASR endpoints are allowed where practically needed.

Vision may use the main multimodal model or a separate connection and key. Do not send images to a model without confirmed vision capability. The transcript formatter is an optional separate profile; when unavailable, preserve the raw transcript. Do not send sensitive attachments to a fallback provider without an appropriate policy.

## 9. Model Routing and Role Profiles

Provide independent connection/model assignment for Conversation, Supervisor/Planning, Critic, Native Writer, Memory, Vision, ASR, and Text Normalization. Do not require a separate model for every role: inherit a shared profile by default. Allow overrides per project and per specific approved task. Separately select Native or External Executor; the CLI, its account, and model may only be specified within actually supported capabilities.

Record the actual model and connection in every task/review attempt. Role separation and authority boundaries remain in force even when using a single model. Changing settings must not silently alter an already approved task or active attempt; substantial changes require re-pinning context and approval where needed.

In the first phase, use manual selection and simple inheritance. Optional fallback chains only after verifying actual need. Distinguish unavailability, rate limit, auth error, unsupported capability, and budget exhaustion. Do not switch to a paid, less-trusted, cloud, or different account without an allowed policy. Do not replay potentially non-idempotent tool calls when switching. Do not introduce a complex intelligent router prematurely.

## 10. Usage & Limits

### 10.1. Observed Data

Track APIs and subscriptions separately, broken down by user, connection/account, model, role, project, and task (within available data): request count, input/output/cached/reasoning tokens, ASR duration, errors, rate limits, Retry-After, elapsed time, and cost. Store aggregates and bounded history in SQLite; apply retention. Do not store request contents for statistics unnecessarily.

Record units, currency, source, and update timestamp. Aggregate only comparable quantities. Separate cost into provider-confirmed, tariff-estimated, and unknown; missing usage does not mean zero cost. An estimated tariff must carry a date/version and must not be presented as a vendor invoice.

### 10.2. Subscription and API Quotas

Where official data is available, show separate windows: 5-hour, daily, weekly, monthly, and others actually supported by the vendor. For each window, record limit type, total/used/remaining or percentage, unit, `reset_at`, source, and `checked_at`. Do not assume all subscriptions share identical windows or a fixed reset. Do not compute an authoritative subscription remainder solely from AKES tokens: other devices, dynamic limits, and opaque rules may apply.

Data statuses: `provider-reported`, `locally-observed`, `estimated`, `unknown`, `stale`, `unsupported`. If a CLI or official API does not report remaining quota, honestly show "unknown" rather than fabricating a percentage. Linking to the official account screen is acceptable. Do not scrape private pages or call undocumented endpoints for metrics.

### 10.3. Budgets and Limits

Use the existing Autonomy Budget and retry mechanisms. Configurable limits for requests, tokens, duration, and estimated cost per connection/task. Soft warning and hard stop according to user policy. When cost is unknown, do not promise strict enforcement of a monetary ceiling; under a strict policy, block calls with unknown pricing. Do not promise zero overspend due to delayed usage reporting or concurrent calls; reserve budget and limit concurrency where necessary.

Refresh quotas on demand or at a reasonable cadence, respect `Retry-After` and backoff, and do not continuously poll all providers. Reaching a limit produces a clear blocked/deferred status rather than an infinite retry loop. Do not resume external actions without verifying idempotency and validity of approvals.

## 11. Credentials and Security

Reuse the existing security/config layer. Store credential references in config and SQLite rather than plaintext keys in regular settings. Support env references and secure server-side secret storage where justified. If an encrypted vault is added, store the master key separately from the database and backups; document the threat model, rotation, access permissions, and recovery procedure. Do not claim that encryption protects against compromise of a running host.

Never return keys to the browser or include them in SSE, logs, audit payloads, diffs, exports, LLM prompts, or diagnostic errors. The UI accepts a secret over HTTPS and displays only a masked state. Prevent cross-provider leakage of `Authorization` headers across redirects. Enforce least-privilege token scopes, separate credentials per connection, and revocation/update without displaying the old secret. Use server-side authorization and CSRF/Origin protection for settings changes.

Do not pass all credentials to a CLI or Native Writer. Tool Registry enforces permissions server-side; the LLM does not manage keys. For external transmission of code, history, images, and audio, enforce the provider trust policy. A local connection does not automatically imply absence of external data transfer — verify the actual configuration.

When disabling or deleting a connection, define the outcome for active tasks, fallbacks, and dependent profiles. Do not delete an official CLI's credentials from its global store without separate explicit permission. Verify backup/restore contains no plaintext secrets and document the re-authorization procedure.

### 11.1. Authentication and User Management

AKES is a single self-hosted installation with multiple independent users; one SQLite database, one binary, without organizations, teams, SSO, public registration, an AKES cloud account, complex RBAC, or mandatory MFA. A single account is also a normal scenario. The first account is Admin; subsequent accounts are User by default. Admin may use their own AI Harness, but must not read other users' data. Public source code does not imply public access to an instance.

- First launch: username and password for the first Admin. Setup is available only before initialization and is protected against race conditions and remote hijacking; local/private setup or a one-time bootstrap token issued locally, never in URLs/logs. Setup becomes invalid after completion. Each new user gets a personal wizard with the option to skip connections; another user's settings are never inherited.
- Admin creates accounts, blocks/unblocks users, resets passwords, and revokes sessions; it must not be possible to delete or block the last active Admin or accidentally lock out system administration. Creating an additional Admin, if needed, must be an explicit operation with no automatic role escalation. Password reset does not reveal the old password, creates a temporary password / one-time local mechanism requiring a change on login, and revokes old sessions. Do not log into another user's account as Admin via impersonation. The host administrator and anyone controlling password reset technically hold high trust; do not claim cryptographic data inaccessibility against them.
- Reuse PBKDF2-SHA256, verify parameters against current recommendations, use a random salt, constant-time verification, and support rehash. Minimum 15 characters for single-factor authentication, long passphrases allowed, reasonable upper bound without truncation, request size limit, no arbitrary composition rules, and no mandatory periodic rotation. Sign in, sign out, change own password requiring current password, and revoke own sessions. Local emergency reset via TTY/stdin without argv; explicitly select the account. No email recovery by default.
- Sessions are bound to `user_id`, use random IDs, rotate after login, enforce server-side expiry/revocation, `HttpOnly`, `Secure` over HTTPS, `SameSite`, CSRF/Origin checks, rate limiting by account and source, and bootstrap protection. Blocking or password reset revokes sessions, including SSE/long-lived connections; define a safe policy for stopping active tasks of a blocked user and preventing new launches. Do not trust arbitrary `X-Forwarded-*` headers; trusted reverse proxies are configured explicitly. Do not cache sensitive data in the PWA.
- Bind loopback by default; remote access via an explicitly configured interface/private network or HTTPS reverse proxy. WireGuard/LAN and HTTPS for mobile browsers; a private network does not replace auth. MFA/TOTP/passkeys are deferred options, not mandatory dependencies.

### 11.2. Human Account RBAC and Agent Permissions

| Action | Admin | User |
|---|---|---|
| Own AI Harness, settings, connections, projects, memory, tasks | Yes | Yes |
| Create/block users, reset passwords, revoke sessions | Yes | No |
| Aggregate CPU/RAM/disk statistics, uptime, queues, aggregate load | Yes | No |
| System diagnostics, safe operational settings, and maintenance | Yes | No |
| Other users' conversations, memory, projects, artifacts, keys, tokens, task/log contents | No | No |
| Other users' approvals, publications, executor changes, tool execution on another's behalf | No | No |

Minimal admin panel: Users (username, role, status, created/last login timestamp if present, reset/block/revoke); System (CPU, RAM, disk, uptime, version, health, active processes, and overall queues); Usage (aggregate request/task counts, resource load, errors, and per-user counters if needed without model names, project names, prompts, or secrets); Maintenance (diagnostics and backup status, safe maintenance). Do not expose raw private data or DB downloads via the admin UI: full system backup/restore is a trusted local host operation producing protected files. Do not grant Admin arbitrary shell or filesystem access. Managing shared resource and network limits does not grant access to private objects.

Supervisor, Writer, Critic, CLI, and provider adapter are software principals with restricted privileges, not user accounts:

| Principal | Allowed | Denied by Default |
|---|---|---|
| Authenticated user | Own resources, profiles, approvals, tasks | Other users' resources, bypassing mandatory Critic |
| Supervisor | READ/PREPARE in the current user's context | Reading/exposing secrets, granting EXECUTE/PUBLISH |
| Native Writer / CLI | EXECUTE an approved task within an isolated area | Access to other users' resources, settings, DB, granting approvals, self-publishing |
| Critic | Reading the permitted revision and evidence, review | Writing code, arbitrary shell, user approvals |
| Provider adapter | Using a specific credential for an authorized call | Exposing the secret, sending the key to another endpoint |
| Anonymous | Login, restricted bootstrap, minimal health | Private HTTP/API/SSE endpoints and files |

Deny by default. Verify role, resource ownership, and operation permission server-side on every HTTP/API/tool call and background action. Do not rely on UI hiding. Changing a password, revoking sessions, resetting another user's password, modifying/deleting a credential, or relaxing a policy requires re-authentication of the corresponding user/Admin. The model cannot perform these actions on their behalf. PUBLISH is separate, with mandatory approval for `spec_hash`/`revision_id`. Do not weaken previously fixed invariants.

### 11.2a. Data Isolation and Migration (Mandatory Foundation Before Connections)

- Introduce a minimal users/accounts layer with stable `user_id`, role/status, password hash, timestamps, and account-bound sessions. Use SQLite, existing migrations, and services — not a separate DB per user and not a general-purpose IAM. The server derives the principal from the verified session rather than a request field; for a worker, from the stored task owner. Reject missing or invalid user context.
- Inventory and isolate all user-owned tables, related entities, and files: conversations/messages/history, memory (including global memory — it is global only per specific user), FTS5 and retrieval, projects/GitHub identities, tasks/specs/approvals/executions/reviews/events/budgets, attachments/artifacts, repositories/worktrees, logs, provider connections/credentials, model profiles/defaults/overrides, CLI auth/state, and usage. Use `owner_id`/`user_id` and verified FKs/joins/owner-scoped unique keys. It is not mandatory to duplicate `user_id` in every child row if ownership is guaranteed through the relationship and enforced in queries. Never leak another user's results via IDs, search indexes, caches, SSE, pagination, exports, diagnostics, or the tool registry. Cross-user deduplication must not reveal the existence of another user's files or records.
- Allocate local paths by immutable `user_id` rather than username; disallow arbitrary host paths and a shared writable workspace. For CLI, isolate `HOME`/config/cache/session/auth per user and, where necessary, per connection; do not use a globally authenticated host CLI as a shared account. Prevent one user from reading or writing another user's data even during untrusted builds and scripts. Shared application storage, keys, and other users' directories are hidden in the sandbox; real Linux isolation is mandatory acceptance. Do not treat a shared Unix UID, `os.OpenRoot`, or SQL filtering alone as a complete sandbox. Account for Git metadata, hooks, submodules, symlinks, hardlinks, subprocesses, and permitted network endpoints. Native Writer and checks must not receive CLI credentials.
- The queue is shared, each task/event is bound to its owner, and budgets persist across restarts and `SwitchExecutor`. Keep the conservative global concurrency limit (one task by default), add simple per-user limits/quotas, and protect against queue, disk, CPU, and RAM monopolization. Do not introduce a complex scheduler. Limit upload volume, request volume, and concurrent generations. Admin sees load metrics without private content.
- Migration of an existing single-user installation: create/map the first Admin account to the previous owner, preserve the password hash (or provide a safe explicit local reset), and assign its `user_id` to all existing user data, settings, and files, including FTS, approval history, task budgets, and repository/worktree paths. Revoke old sessions when the identity model changes. Do not automatically import host-global CLI secrets; migrate only via an official secure method or require re-authorization. Leave no unowned rows or files. Verify transactionality, idempotency, re-run after failure, backup/rollback, and preservation of revisions and paths. Run migration before allowing new logins or tasks. Do not destroy source data until verification succeeds. Clean install and upgrade must have separate tests.
- Blocking a user: prohibit login and new tasks, revoke sessions, perform controlled stop/blocking of active tasks, and prevent publication after revocation. Account deletion as an irreversible operation is not required in the first version; if implemented, require separate explicit confirmation and an agreed cleanup policy. Do not add shared projects, shared memory, or key sharing.
- Security acceptance: two users A/B and Admin, including the case where Admin is a normal owner of their own project. Test cross-access attempts against IDs, FTS, memory, tasks, approvals, SSE, attachments, artifacts, Git, profiles, usage, credentials, CLI `HOME`, backup/restore, and direct API/tool calls. Verify no leakage across session switches, restarts, caches, and concurrent execution. Admin cannot read other users' objects via UI/API. Test negative scenarios with synthetic secrets, including subprocess access to other users' directories. Do not claim full production-ready multi-user isolation before platform checks are confirmed.

### 11.3. Connection and Secret Protection for Public Distribution

- Validate SSRF, DNS rebinding, redirects, protocols, ports, and the actual destination address on every outbound connection. By default, block cloud/service metadata endpoints, arbitrary `file://`, and other unapproved protocols. Permit local/private LLM endpoints explicitly per specific connection and administrative network policy, not by globally disabling protection. Do not forward `Authorization` to a different origin; account for DNS and proxies. Do not give models a tool to arbitrarily change endpoints.
- Validate connection settings before saving and applying; rotating or revoking a key must not expose the old value. Bound request sizes, response sizes, retry counts, and concurrent requests. Separately protect OAuth callbacks (`state`, PKCE where supported, exact redirect URI), refresh tokens, and authorization expiration. Do not add a custom OAuth implementation unnecessarily.
- Exclude credentials from backups by default; if secret export is explicitly permitted, use a protected format and document recovery. Do not copy entire CLI home directories into backups; prevent leakage from workspaces/artifacts. Restrict file and directory permissions to the owner. On store or encryption errors, do not silently fall back to plaintext.
- Maintain minimal auditing of sensitive operations: login/logout, failed authentication, settings changes, connection creation/revocation, approval grants, publication, and export/restore. Record timestamp, principal, operation, safe resource ID, and outcome without secrets; bound log growth.
- Before public release, verify secure defaults, absence of test credentials in examples/artifacts, threat model documentation, vulnerability reporting channel (`SECURITY.md`), dependencies, and licenses. Do not promise protection against the host administrator or OS compromise.

### 11.4. Additional Security Acceptance Criteria

- Clean install: bootstrap cannot be hijacked remotely, repeated setup is impossible; AI setup may be skipped only after creating the first administrator.
- An unauthenticated client has no access to settings, chats, SSE, files, or tasks via direct requests; CSRF, Origin, session fixation, rate limiting, session expiration, and revocation are verified.
- Password change and local password reset revoke prior sessions; passwords, tokens, and keys are absent from logs, URLs, argv, browser persistent storage, and regular backups.
- Verify the permission matrix for Supervisor/Writer/Critic and direct API/tool calls: prohibition on modifying credentials, defaults, budgets, or granting approvals; no unauthorized publication.
- Verify separate credentials across two connections, cross-origin redirects, SSRF to metadata, DNS rebinding, an explicitly permitted local endpoint, and CLI isolation in a real Linux sandbox. Record unavailable live checks separately as `BLOCKED`/`NOT RUN`.
- Verify failure handling when saving settings and secrets, revoking a connection mid-task, restoring a backup without secrets, and inability to bypass mandatory Critic review.

## 12. G7 Implementation Sequence

| Step | Deliverable |
|---|---|
| G7.0 | Baseline verification, spot-check of recent fixes, data and trust-boundary inventory, ADR, Existing/Partial/Missing/Not applicable matrix; verification of official protocols and terms |
| G7.1 | Multi-user foundation: accounts, Admin/User, sessions, migration of existing data, isolation of SQL/FTS/HTTP/SSE/tools/workers/files/CLI auth, minimal Admin panel, negative A/B/Admin tests |
| G7.2 | Per-user connection model, credential references, API and local endpoints, capabilities and role profiles; settings migration |
| G7.3 | Setup Wizard and personal defaults, model/executor switching in Chat/Settings/Project/Task |
| G7.4 | Subscriptions, official CLI auth/status, account isolation; verified scenarios only |
| G7.5 | ASR/Vision/formatter, existing adapters |
| G7.6 | Usage, quotas, budgets, simple fallback rules, system metrics, and resource limits |
| G7.7 | E2E, security regression, migration/backup/restore, live checks where conditions allow, resource measurements and documentation, final CI and report |

Start with G7.1, then expand credentials. Do not implement all integrations simultaneously: existing API, one additional API, one local endpoint, and one officially supported subscription scenario if access is available; additional integrations as needed. Do not mark unverified candidates as supported. Each stage requires testing, ADR where necessary, atomic commit, and regression checks. Do not create new tags/releases. Stop after G7 for independent acceptance.

## 13. Acceptance Criteria

- Multi-user: clean install, secure bootstrap of first Admin, User creation/blocking/unblocking, password reset and session revocation, personal onboarding/settings, no public registration, no Admin access to other users' content.
- Migration of an existing single-user installation without data loss, verifying FTS, links, Git, artifacts, settings, budgets, password preservation, and rollback/recovery.
- Two users and Admin: all negative checks from §11.2a, isolated API and CLI credentials, no cross-user access via native/CLI sandbox, SSE, tools, or search; quotas/load/queue do not disclose private content.
- Full backup/restore includes all user data and ownership, preserves unique local repositories, and excludes secrets by default; normal rollback and crash recovery verified.
- Clean install starts with no active provider and no NVIDIA keys; the wizard can be skipped and completed later in Settings. A previously configured installation preserves its connections.
- Model and executor selection in chat operates independently; switching models preserves the conversation and applies to the next request. Provider switching, unavailable model, missing tool calling, and switching between local and cloud connections are verified.
- Personal defaults and local overrides do not mix; explicit default save, override reset, page refresh, restart, model change during SSE, and executor change on an active task without resetting budget or bypassing review are verified.
- Wizard, Settings, and Chat use shared server operations and a single settings source; save errors are visible and the previous working configuration is preserved.
- Legacy configurations migrate without losing settings or functionality; repeated migration is idempotent. Settings persist and restore across restarts.
- Two API connections with different keys and models work simultaneously without mixing keys. Two connections for the same provider are also isolated.
- Native Executor operates via a configured API or suitable local endpoint without installed coding CLIs. Separate Writer and Critic configuration does not break the shared review loop.
- Tested both a model that supports tool calling and a model that does not. No fake capability emulation.
- Separate ASR and Vision credentials; disabling one does not break independent profiles.
- An authorized external CLI executes a bounded test task via an official sign-in method if account and terms permit. A subscription without confirmed API access is not offered as a regular API.
- Usage is aggregated in accurate units; a provider without metadata is shown as `unknown`; confirmed vs. estimated data are distinguished. Windows and resets are shown only from authoritative data.
- Rate limit, expired token, unreachable endpoint, exhausted budget, and unsupported capability produce accurate statuses. No unauthorized paid or cloud fallback.
- Security: tests for key leakage in UI/logs/LLM/backup, cross-provider headers, SSRF/DNS rebinding/redirect, CSRF, modifying settings during a task, CLI credential isolation, and key revocation.
- UI is usable on mobile and desktop, RU/EN; displays real status rather than fake successful checks.
- CI, unit/integration/E2E/race/security gates, and Linux AMD64/ARM64 builds pass. Live checks are separated from mocks; missing credentials are marked `BLOCKED`/`NOT RUN`. Compare RSS, DB size, log volume, and network load against the current baseline.

Maintain a matrix for each provider: connection type, auth method, capabilities, official support, mock/live/platform status, usage/quota availability, limitations, verification date, and links to primary sources. Do not treat G7 as fully accepted until all mandatory agreed scenarios are factually verified.

## 14. Documentation and Limitations

Update existing `docs/providers.md`, `docs/agents.md`, `docs/security.md`, `docs/architecture.md`, `docs/state.md`, ADRs, and CHANGELOG after implementation. Document secret-free configuration examples, flows for adding an API/local server/subscription, key rotation, diagnostics, and recovery procedures.

This document captures discussed requirements and design proposals; it does not confirm the current technical feasibility of connecting the listed subscriptions or reading their limits. Proposed entities, steps, and storage layouts are finalized after auditing. Do not treat this document as verification of official APIs or the existing AKES codebase. Do not modify TALOS, pair-mailbox, or NYX Vox.

**Summary:** deliver baseline/final SHAs, commit list, requirements matrix, results of all checks, open DEF-011 and G7 limitations, resource metrics, CI status, and readiness for separate independent acceptance. Do not claim public release readiness until platform isolation, migration, and real integrations are verified.
