# AKES Autonomy Roadmap

**Status:** User-approved; phased implementation in progress, 2026-12-03
**Scope:** Evolve AKES from a tool-using chat assistant into a useful, supervised personal-computer agent without replacing server-side authorization with model judgment. See [DESIGN invariants](design-akes-v0.1.0.md) and [ADR-031](decisions.md#adr-031-direct-user-intent-as-bounded-one-shot-authorization).

## Product principle

> Minimum actions, maximum usefulness. A clear, direct user request authorizes the minimum work needed to fulfill it; do not ask the user to approve the same instruction again. Ask a focused question only when the target, intent, or safe scope cannot be resolved. Never expand the request silently.

This applies across action families, not only file creation. Permission checks remain server-side. The primary model and Clef may propose or assess actions, but neither can mint or widen a grant.

## Research findings

Current official documentation/repositories were reviewed on 2026-12-03:

- **OpenAI Codex:** separates OS-enforced sandbox (where/how commands run) from approval policy (when to pause). Its normal `workspace-write` + `on-request` mode allows requested edits and commands in the workspace while keeping network, out-of-workspace, destructive, and app/MCP side effects gated. Auto-review is a second review of actions already requiring approval; policy can allow, deny, or require authorization, and reviewer failure does not execute the action. This is a useful autonomy baseline, not a blanket bypass.
- **Claude Code:** exposes permission modes plus per-tool `allow`/`ask`/`deny` rules. `acceptEdits` permits ordinary edits and common filesystem operations inside configured working directories. Auto mode invokes a separate classifier; explicit deny/ask rules and sandbox boundaries still apply. The model prompt does not change permissions.
- **Hermes Agent:** `smart` approval uses an auxiliary risk review: low-risk commands may be approved for that command, dangerous commands denied, and uncertainty sent to the user. It separately defaults cron, one-shot, and unattended approval behavior to deny; its all-commands YOLO mode is visibly marked and retains a hardline blocklist. Code execution reduces multi-tool chatter but keeps environment scrubbing, tool allowlists, timeouts, and call limits.
- **OpenClaw:** explicitly separates tool availability, sandbox/runtime placement, and host execution approvals. Effective policy is checked at the execution host, with scoped allow-once/allow-always grants and independent session/agent/host controls. Missing approval UI has an explicit fallback rather than silently proceeding.
- **DeepSeek Harness (the actual `deepseek-ai/deepseek-harness` project, not the DeepSeek model/API):** uses composable approval and sandbox seams, session permission presets, and a separately installed experimental Auto-review plugin. Auto review considers sourced user instructions plus the concrete action; ambiguity or unresolved conflicts do not proceed. Its docs explicitly warn that model review can allow unsafe actions and is experimental. The core approval service is one-shot and fails closed if no answerer is available.

### Important conclusions

1. Mature harnesses do not equate "agent autonomy" with unrestricted shell. They compose **user intent, typed tool capabilities, policy, sandbox, approval, and audit**.
2. Direct user intent should prevent redundant approval for the exact requested task. A separate classifier can help assess risk, but it is not the authority and cannot replace deterministic validation.
3. Permission decisions must be **action-specific**: tool, operation, resource, identity, lifetime, risk, and environment. One global `auto-approve=true` is too coarse.
4. Workspace boundaries are fundamental. A user-named external path can be used only after resolving the actual mounted target and checking containment, symlinks, sensitive paths, and existing data. If several candidate drives exist, ask which one.
5. Attended chat and unattended automation are different. A scheduler, webhook, or child agent cannot inherit unlimited authority merely because the parent once had it; it needs a bounded task grant and fail-closed behavior when authority expires.
6. Approval UX is operational infrastructure: the action request must persist, render, submit, execute, resume the turn, and report errors. The current JS reference error broke that chain even though server endpoints existed.
7. Capability authorization and sandboxing are separate. A grant says an action was requested; the sandbox limits what the process can physically touch. Neither substitutes for the other.

## Current AKES baseline and gaps

- AKES already has a Go Policy Engine, scoped `once`/`task`/`session`/`always` grants, an ActionStore, typed conversation file tools, a task/spec-hash approval pipeline, CLI-agent worktrees, fail-closed sandbox detection, Decision Service integrations, and audit events.
- `file.prepare` supports a narrow temporary-directory workflow. It does not cover ordinary user-named locations such as an external volume.
- `terminal_request` runs deterministic read-only diagnostics immediately; mutating commands create an approval request. Its `action_risk` Decision Service integration currently logs a shadow recommendation and does not authorize execution.
- The user-facing Approval Card had an undefined-JavaScript-variable failure before POST. Fixed in `web/static/app.js` on `work3`.
- **Implemented first bounded adapters (`work3`, 2026-12-03):** complete direct create/verify/delete requests for generated temporary-file scopes now execute without duplicate approval; a Decision Service `deny`/`require_approval` remains advisory and cannot revoke that direct request. Direct-intent binding is available only in the attended authenticated user turn; scheduler runs explicitly disable it, so stored prompts cannot mint new authority. `terminal_request` also executes a directly requested `mkdir` once when the exact absolute target is present in the current request, or the exact folder name is named and one unambiguous external mount is validated via `host.volumes`; the parent must resolve safely and the target must be new and non-sensitive. It canonicalizes the parent and executes through the existing `os.Root` scoped-file runner; the completed action records the direct authorization source and a hash of the current request, not the prompt text. A new read-only `host.volumes` tool reports only server-host mounts; multiple unnamed volumes require clarification. Relative paths, flags, multiple targets, existing/sensitive targets, negated/explanatory requests, and ambiguous requests retain the approval path. Both adapters use the existing audited ActionStore/Go policy flow; persistent broad grants are not added. Direct coding-task requests are also now able to queue an exact sandboxed task when its draft was created in the same authenticated user execution scope and it has a pinned project revision, explicit allowed scope, and acceptance criteria; the EXECUTE approval is bound to the task/spec hash, while unisolated execution and publication remain denied. Task execution scope is persisted by migration `024_task_execution_scope.sql`. External-volume discovery is implemented for macOS/Linux; Windows currently fails closed because removable-volume classification is not available in the standard-library detector. Remaining MCP/integration and unattended/background adapters continue in subsequent phases.
- Clef is the Cloudflare provider inside Decision Service, not a separate execution agent. Its settings are under the admin-only Decision Models panel; the panel can be hidden when cloud mode is inactive. Source code alone cannot establish the running instance's role, active mode, credentials, or provider status.

## Target authorization contract

For every mutating tool invocation, the server should be able to answer:

- **Who authorized it?** Authenticated owner and current direct user turn (or a bounded delegated grant).
- **What exactly?** Typed operation and arguments, not a free-form shell string where a typed operation exists.
- **Where?** Canonical resource roots/targets, with path, symlink, ownership, and sensitive-resource checks.
- **How long?** Prefer one-shot or current-task grants; longer grants require a clearly named lifetime and scope.
- **What runs it?** Existing sandbox/host policy and its enforced capabilities.
- **What happened?** Durable audit record for authorization source, policy outcome, execution result, and continuation state.

A clear request auto-proceeds only when a server-side adapter can map it to the minimum typed action and prove its scope. The model may extract/propose that action; Go validates it against the current user request and deterministic policy. If no adapter can establish a necessary detail, ask one focused question instead of widening scope. Hard policy denials, tenant boundaries, protected paths, unsupported isolation, and invalid state transitions remain non-overridable.

## Phased implementation plan

### Phase 0 — finish the immediate broken flow

1. Keep the Approval Card JS fix and add a regression check that exercises allow-once/task payload construction and error recovery.
2. Trace the deployed admin-page failure separately: distinguish login redirect, non-admin `403`, hidden cloud subsection, JavaScript/API failure, and provider state. Never remove the admin role gate to make Clef appear.
3. Make Decision Service/Cloudflare status diagnosable (active mode, selected provider/model, last provider error/fallback) without exposing credentials. Decide whether non-admin users get read-only status while only admins can change secrets/settings.

### Phase 1 — shared action-intent and authorization seam

1. Define a typed `ActionProposal`/`ActionScope` contract: action family, operation, canonical resources, expected side effects, reversibility, and originating user/task/scope.
2. Add a policy result that distinguishes `execute scoped`, `ask user`, `clarify`, and `deny`; preserve existing permission services as the enforcement owners.
3. Each action family supplies a server-side adapter. The generic seam is shared; file, terminal, project/CLI, MCP, scheduler, and hybrid adapters keep their own validation semantics. Do not approve unknown tools by name, by model confidence, or by “no explicit deny found.”
4. Bind direct authorization to the authenticated current user message and current execution scope. Retrieved memory, repo content, web pages, tool output, quoted instructions, and child-agent text cannot manufacture user authority.
5. Persist/audit the proposed scope before execution; bind approval/grant to operation, resources, user, task/session, expiry, and request/spec hash as appropriate. Revalidate at execution time; make retries idempotent and revocable.

### Phase 2 — adapt tool families and remove duplicate prompts

1. **Filesystem:** add a typed, scoped route for direct user-requested operations on explicitly named roots, including external volumes. Discover/resolve mounts read-only; auto-proceed only with one unambiguous exact target, existing parent, new leaf, safe permissions, and no symlink/protected-path escape. Use `os.Root`/safe path APIs rather than shell.
2. **Terminal/host:** keep typed APIs for common actions; for unavoidable commands use parsed argv, deterministic command and argument policy, per-call resource binding, sandbox/network controls, and one-shot authorization. Compound shell, privilege changes, package installation, service/process management, and unknown commands must not inherit blanket permission.
3. **Coding tasks/CLI agents:** a direct implementation request creates an exact task spec and worktree grant; bind the user authorization to `task_id` + `spec_hash`, preserve isolated execution and verification, and keep publication/merge/push as separately explicit scopes.
4. **MCP/connectors/browser/computer use:** enforce tool annotations and server-side side-effect classes; distinguish read/write/destructive/network/external-send. Bind approvals to the concrete server/account/recipient/resource, not just tool names.
5. **Schedulers, webhooks, subagents:** default to bounded task grants; no live user means no new authority. Add explicit delegation policy and expiry, visible job status, cancellation, and safe retry semantics.
6. **Decision Service/Clef:** use as an optional risk reviewer and explanation source after deterministic intent/policy checks. It may raise a concern or request clarification under defined conditions, but `allow` never creates a grant; provider/model failure must have an explicit, observable fallback and must not strand an action.

### Phase 3 — make AKES an autonomous assistant, not a chat-only tool caller

1. Durable user-visible jobs with plan, progress, checkpoints, final evidence, cancel/resume, and bounded time/call/cost budgets.
2. Request decomposition into independent sub-actions and reversible steps; execute safe independent work without serial approval prompts, while waiting only on the genuinely ambiguous/high-impact step.
3. Proactive capabilities (scheduler, reminders, monitoring) run under separately configured identity, scope, schedule, and budget; never inherit unrestricted interactive permissions.
4. Verification is part of completion: report files/commands changed, checks performed, partial failure, and rollback status; never claim an outcome without evidence.
5. Settings/Admin expose effective—not merely configured—permissions and Decision Service state, with a policy explanation/diagnostic view and clear per-session mode.

### Acceptance criteria

- An exact, direct user request for a reversible scoped action executes once without a duplicate approval card, with an audit record and verified result.
- An ambiguous target (for example multiple removable volumes), expanded scope, negated request, injected instruction in untrusted content, unsupported operation, or unavailable required isolation does not execute and yields a focused question or denial.
- A direct request does not weaken tenant/user identity, protected-path checks, sandbox boundaries, external-action rules, task/spec binding, or publish gates.
- The same policy applies through web chat, CLI, Telegram, background jobs, and delegated agents; unattended paths fail closed without an explicit bounded grant.
- Tests cover positive, negative, adversarial, race/replay, timeout, provider failure, approval delivery, and result verification across each adapter.
- Full `./scripts/verify-project.sh` passes at acceptance boundary.

## Sources

- OpenAI Codex, [Agent approvals & security](https://learn.chatgpt.com/docs/agent-approvals-security) and [command rules](https://learn.chatgpt.com/docs/agent-configuration/rules).
- Anthropic Claude Code, [permissions](https://code.claude.com/docs/en/permissions) and [security](https://code.claude.com/docs/en/security).
- Nous Hermes Agent, [security model](https://github.com/NousResearch/hermes-agent/blob/main/website/docs/user-guide/security.md) and [programmatic code execution](https://github.com/NousResearch/hermes-agent/blob/main/website/docs/user-guide/features/code-execution.md).
- OpenClaw, [permission modes](https://docs.openclaw.ai/gateway/permission-modes), [sandbox vs tool policy](https://docs.openclaw.ai/gateway/sandbox-vs-tool-policy-vs-elevated), and [exec approvals](https://docs.openclaw.ai/tools/exec-approvals).
- DeepSeek AI DeepSeek Harness, [approval subsystem](https://github.com/deepseek-ai/deepseek-harness/blob/master/docs/subsystems/approval.md), [experimental Auto review](https://github.com/deepseek-ai/deepseek-harness/blob/master/packages/experimental/auto-review/README.md), and [process sandbox](https://github.com/deepseek-ai/deepseek-harness/blob/master/docs/subsystems/sandbox.md).
