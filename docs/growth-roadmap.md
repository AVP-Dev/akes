# AKES — Stabilization and Incremental Development

## 0. Current Project State

**AKES — Personal AI Harness**

Repository: https://github.com/AVP-Dev/akes

Initial v0.1.0 implementation is complete. Stabilization has been carried out, and P0/P1 defects have been identified and fixed.

Before further development:

1. Commit the applied fixes to Git.
2. Push the changes to the repository.
3. Verify CI passes on the new commit SHA.
4. Update documentation, CHANGELOG, and project state.
5. Close remaining mandatory checks on the target platform.
6. Do not treat missing credentials or missing required environments as a passed check.
7. Do not move the existing `v0.1.0` tag.
8. Release the patched `v0.1.1` version only after successful final acceptance and separate approval.

If part of the checks cannot be run in the current environment, record specific blockers and prepare reproducible instructions to close them.

Do not start implementing new functionality before stabilization is complete and the next stage is approved.

This document is the single roadmap for further AKES development. Save it at `docs/growth-roadmap.md`.

Throughout development, follow the engineering standards, instructions, and workflows of the Agent Starter Kit.

---

# 1. Future Development Concept

AKES must evolve as a standalone personal intelligent assistant equipped with long-term memory and its own tools for research, architectural analysis, software development, and execution management.

The user interacts directly with AKES.

AKES combines the roles of:

- Personal assistant.
- Architect.
- Analyst.
- Planner.
- Technical lead.
- Critic.
- Execution controller.
- Custodian of user and project context.
- Autonomous executor of engineering tasks.

The system must support two independent execution modes:

1. **Native Executor** — AKES's own agent, executing tasks via an LLM API and built-in tools.
2. **External Executor** — external CLI agents such as Codex, Antigravity, OpenCode, Pi, OMP, Claude Code, and others.

External CLIs are alternative executors, not mandatory system dependencies.

When no CLI agents are installed, AKES must retain the ability to independently explore projects, write code, create files, fix bugs, run checks, and implement approved tasks.

The primary control context, memory, permissions, task state, and verification results must belong to AKES rather than to any specific executor.

---

# 2. Architectural Principles

- KISS, YAGNI, DRY, separation of concerns.
- Modular Go monolith.
- Single User, Single Binary, Single Database.
- SQLite as the single source of persistent application state.
- Minimal system resource consumption.
- Hardware independence.
- LLM provider independence.
- External CLI agent independence.
- Controlled autonomy.
- Secure by default.
- Action transparency.
- Verifiability of results.
- Ease of operation and migration between servers.
- Linux AMD64 and ARM64 support.

Do not add without practical necessity:

- Microservices.
- Kubernetes.
- PostgreSQL.
- Redis.
- External message brokers.
- Separate vector databases.
- Heavy agent frameworks.
- Distributed executor clusters.
- Mandatory local LLMs.
- Complex subagent hierarchies.

Do not create new subsystems if the required functionality can be implemented by extending existing components.

Before implementing each area, map requirements against the actual code:

- Existing — already implemented.
- Partial — partially implemented.
- Missing — absent.
- Not applicable — not required.

Do not duplicate existing functionality.

---

# 3. Leveraging Existing Engineering Work

Use the following projects as sources of proven approaches:

- TALOS: https://github.com/AVP-Dev/talos
- Pair-mailbox: https://github.com/AVP-Dev/pair-mailbox
- NYX Vox: https://github.com/AVP-Dev/nyx-vox

These projects contain prior art in:

- CLI agent management.
- Independent review.
- Revision control.
- Result verification.
- Obligation tracking.
- Autonomy bounds.
- Process isolation.
- Crash recovery.
- Audio processing.
- Technical speech recognition.
- ASR provider integration.

AKES is an independent project.

Do not add the listed projects as mandatory runtime dependencies.

Do not port subsystems wholesale in Rust or Python.

Adopt:

- Algorithms.
- Architectural decisions.
- Interaction contracts.
- Engineering invariants.
- Regression tests.
- Proven defect fixes.

Adapt them to Go and the existing AKES architecture.

Before porting each component:

1. Inspect the current source code.
2. Record the source commit SHA.
3. Check the license.
4. Preserve required attributions.
5. Check whether an equivalent mechanism already exists in AKES.
6. Review related tests and previously discovered defects.
7. Justify the need for porting.

Do not modify the source repositories TALOS, pair-mailbox, or NYX Vox.

---

# 4. G1 — Supervisor, Architect, and Critic

## 4.1. Purpose

AKES must become the persistent intelligent control layer with which the user interacts.

Executors perform the hands-on work.

AKES is responsible for:

- Understanding the user request.
- Restoring context.
- Exploring the project.
- Analyzing architecture.
- Discussing solutions.
- Identifying constraints.
- Formulating requirements.
- Decomposing tasks when needed.
- Defining acceptance criteria.
- Handing off the task to an executor.
- Checking implementation completeness.
- Detecting deviations.
- Preventing scope drift.
- Independent review.
- Generating corrective tasks.
- Re-verification.
- Providing execution evidence.

AKES must control the entire task lifecycle regardless of the selected executor.

## 4.2. Interaction Model

```text
User
  |
  v
AKES Core
  |
  +-- Discussion
  +-- Research
  +-- Memory
  +-- Architecture
  +-- Planning
  +-- Approval
  |
  v
Approved specification
  |
  v
Execution Manager
  |
  +-- Native Executor
  |
  +-- External CLI Executor
  |
  v
Revision snapshot
  |
  v
Deterministic verification
  |
  v
AKES Critic
  |
  +-- Approve
  +-- Request changes
  +-- Blocked
  |
  v
Final report
  |
  v
Separate publication approval
```

When defects are found, AKES must generate concrete findings and pass them to the executor for fixing.

After fixing, re-verify the actual result.

Do not create a mandatory separate persistent CLI critic.

AKES must run the control-plane LLM in a separate review context.

The Critic context must not depend solely on the executor's claims.

Using a separate model profile for the Critic or a second independent reviewer is permitted when practically needed.

Using a separate context alone does not guarantee model independence or infallibility.

## 4.3. Engineering Design Sources

TALOS:

- https://github.com/AVP-Dev/talos/blob/master/docs/critic-review-contract.md
- https://github.com/AVP-Dev/talos/blob/master/src/review.rs
- https://github.com/AVP-Dev/talos/blob/master/src/revision.rs
- https://github.com/AVP-Dev/talos/blob/master/src/checks.rs

Pair-mailbox:

- https://github.com/AVP-Dev/pair-mailbox/blob/master/mcp/pair_mailbox/obligations.py
- https://github.com/AVP-Dev/pair-mailbox/blob/master/mcp/pair_mailbox/review_gate.py
- https://github.com/AVP-Dev/pair-mailbox/blob/master/mcp/pair_mailbox/budget.py
- https://github.com/AVP-Dev/pair-mailbox/blob/master/docs/PROTOCOL.md

Adopt:

- Structured Review Contract.
- Evidence-based Acceptance.
- Revision Identity.
- Single Writer.
- Autonomy Budget.
- Execution Boundary.
- Ground Truth.
- Obligation tracking.
- Stagnation detection.
- Corrective iteration control.

Do not port:

- MCP mailbox.
- File-based message bus.
- TUI.
- tmux orchestration.
- Mandatory symmetric communication between two CLIs.
- Complex hierarchies of control-plane agents.

## 4.4. Immutable Task Specification

Use the existing `spec_hash` mechanism.

An approved task must contain:

- Goal.
- Requirements.
- Constraints.
- Permitted change scope.
- Prohibited actions.
- Acceptance criteria.
- Base commit SHA.
- Related architectural decisions.
- Required checks.

Each mandatory requirement and acceptance criterion must have a stable identifier.

For example:

```text
REQ-01
REQ-02
AC-01
AC-02
```

Do not build a separate complex knowledge base for requirements tracking.

Use the existing SQLite database and minimal necessary structured records.

On substantial changes to the approved scope of work, create a new revision of the specification and obtain corresponding approval.

The executor must not expand the task scope on its own.

## 4.5. Revision Identity

Adapt the revision verification mechanism from TALOS.

Every executor output must be bound to a concrete snapshot of changes.

Account for:

- Base commit SHA.
- Staged changes.
- Unstaged changes.
- Untracked files.
- Deleted files.
- Binary changes.
- Actual list of modified paths.

Build a canonical change snapshot and compute SHA-256.

Do not compute the identifier solely from a truncated diff.

If the full artifact exceeds the allowed size, split the review into chunks or explicitly record the inability to perform full verification.

Do not present a partial check as a full check.

Do not include secrets or sensitive internal data in the LLM context.

At the same time, deterministic verification must detect unauthorized changes even when their contents cannot be passed to the model.

After review completes, re-verify the Revision ID.

If the output changed after review, the prior approval becomes invalid.

Before publication, re-verify that the approved revision matches the actual result.

Prevent race conditions between review and publication via locking or by publishing a specific immutable commit SHA.

## 4.6. Deterministic Verification

Do not treat executor claims as sufficient proof of completion.

Verify:

- Actual exit code.
- Process state.
- Git diff.
- Modified files.
- Compliance with the permitted change scope.
- Build results.
- Test results.
- Linter results.
- Static analysis.
- Mandatory project checks.
- Dependency changes.
- Configuration changes.
- Test and CI changes.

Do not allow tests to be weakened to obtain a passing result.

Tests, builds, and other commands must run under appropriate security restrictions.

Do not execute untrusted code with the privileges of the control-plane server.

Do not treat unrun tests as passed.

## 4.7. Intelligent Review

AKES Critic must evaluate:

- Implementation completeness.
- Compliance with requirements.
- Compliance with acceptance criteria.
- Architectural correctness.
- Logic bugs.
- Potential regressions.
- Violations of existing invariants.
- Unjustified complexity.
- Duplicated functionality.
- Unnecessary dependencies.
- Deviations from the task.
- Missed edge cases.
- Security.
- Error handling.

Do not limit review to analyzing the executor's report.

Use the actual files, diffs, tests, and project rules.

For large changes, support chunked review with a shared revision identity and requirement coverage tracking.

Incomplete coverage of mandatory requirements must block automatic approval.

## 4.8. Structured Review Contract

Provide a structured review output.

Proposed format:

```json
{
  "schema_version": 1,
  "task_id": "...",
  "spec_hash": "sha256:...",
  "revision_id": "sha256:...",
  "decision": "request_changes",
  "criteria": [
    {
      "id": "AC-01",
      "status": "failed",
      "evidence": "..."
    }
  ],
  "findings": [
    {
      "id": "F-01",
      "severity": "major",
      "path": "internal/example.go",
      "line": 42,
      "reason": "...",
      "criterion_id": "AC-01"
    }
  ],
  "summary": "..."
}
```

The format is a reference guideline and must be adapted to the existing data model.

Allowed decisions:

- approve
- request_changes
- blocked

Criterion statuses:

- passed
- failed
- not_verified
- not_applicable

`not_applicable` requires justification.

Severity levels:

- blocker
- major
- minor
- note

The server must validate:

- Schema version.
- Task identifier.
- Spec hash.
- Revision ID.
- Verdict validity.
- Severity.
- File paths.
- Requirement references.
- Completeness of mandatory criteria.

Parse errors, missing evidence, stale revisions, failed mandatory checks, or incomplete coverage must not result in automatic approval.

## 4.9. Automatic Correction Loop

When blocking defects are detected within the approved task, AKES builds a correction packet.

The packet must contain:

- Task identifier.
- Current revision.
- Original requirements.
- Open findings.
- Concrete evidence of the issue.
- Permitted change scope.
- Prohibited actions.
- Required checks.

Do not pass the entire conversation history or full internal AKES context to the executor.

Workflow loop:

```text
Writer
  |
  v
Verification
  |
  v
Critic
  |
  +-- Approve --> Finish
  |
  +-- Request changes
          |
          v
      Correction
          |
          v
        Writer
```

Fixes within the approved task may run automatically according to the configured autonomy policy.

Substantial requirement expansion requires new approval.

Publication, merge, and deployment require separate approvals.

## 4.10. Autonomy Budget

Prevent infinite loops between Writer and Critic.

Suggested initial limit:

- Maximum of three automatic corrective iterations per task.

The value must be configurable.

Additionally track:

- Execution duration.
- Restart count.
- LLM request count.
- Token budget.
- Cost of paid calls, where applicable.

Once the budget is exhausted, transition the task to a blocked state and provide a report to the user.

Do not automatically increase the budget without an explicit policy or approval.

## 4.11. Stagnation and Drift Detection

Detect:

- Unchanged patch hash after correction.
- Repeated findings.
- Oscillating changes A → B → A.
- Repeated identical actions without new results.
- Unjustified scope expansion.
- Lack of measurable progress.
- Fixing minor issues instead of the primary task.
- Violation of architectural constraints.

Do not repeat identical attempts without new grounds.

Move out-of-scope findings and non-blocking improvements to the backlog.

Prevent a small task from turning into an endless project-wide refactor.

## 4.12. Executor Replacement

AKES must preserve:

- Approved specification.
- Base commit SHA.
- Current diff.
- Open findings.
- Check results.
- Attempt history.
- Current budget.
- Actual workspace state.

The user must be able to replace the executor, including switching:

- Native Executor → External Executor.
- External Executor → Native Executor.
- External Executor A → External Executor B.

The new executor receives the minimal necessary restored context.

Do not run two writer processes in the same workspace.

Do not switch automatically to a paid provider without corresponding authorization.

## 4.13. Interaction During Execution

AKES must remain available for conversation while background server tasks are running.

The user must be able to:

- Check current status.
- View progress.
- Inspect Critic findings.
- Discuss an encountered issue.
- Request an explanation of a decision.
- Stop execution.
- Approve a task modification.
- Replace the executor.
- Inspect execution evidence.

Status inquiries must not modify the approved task specification.

Substantial new instructions are formalized as a specification update rather than silently modifying already approved requirements.

## 4.14. G1 Acceptance Criteria

Prepare automated test scenarios:

- Missed mandatory requirement.
- Change outside the permitted scope.
- False claim by the executor that tests passed.
- Logic defect despite a passing build.
- File modifications after a passing review.
- Invalid structured Critic response.
- Lack of progress after correction.
- Repeated finding.
- Budget exhaustion.
- Execution cancellation.
- AKES restart during a correction loop.
- Attempted double launch of Writer.
- Defect discovered outside the current task.

A successful scenario must run from approval to a verified result with evidence for every mandatory criterion.

Result publication is not performed by default.

---

# 5. G2 — Native Coding Executor

## 5.1. Purpose

AKES must be able to perform engineering tasks independently without third-party CLIs installed.

Native Executor uses a configured LLM via API and its own tool loop.

Supported scenarios:

- Creating a new project.
- Writing code.
- Fixing bugs.
- Modifying existing files.
- Creating new files.
- Writing tests.
- Refactoring within approved boundaries.
- Preparing documentation.
- Running builds.
- Running tests.
- Analyzing errors.
- Fixing Critic findings.

When external CLIs are absent, the system must remain functionally self-sufficient.

At the same time, Native Executor is not required to match every capability of mature coding agents immediately.

## 5.2. Architecture

Use existing components:

- Agent Loop.
- Tool Registry.
- Context Manager.
- LLM Provider Manager.
- Task Manager.
- Approval Manager.
- Execution Manager.
- Git integration.
- SQLite queue.
- Sandbox.
- Verification.
- Critic.

Do not build a second independent agent execution system.

Native Executor must be another executor type within the shared architecture.

```text
Execution Manager
  |
  +-- Native Executor
  |     |
  |     +-- LLM API
  |     +-- Read tools
  |     +-- Write tools
  |     +-- Patch tools
  |     +-- Command execution
  |
  +-- External Executor
        |
        +-- Codex
        +-- OpenCode
        +-- AGY
        +-- Pi
        +-- OMP
        +-- Claude Code
        +-- Generic CLI
```

Both executor types share the same task, permission, workspace, verification, and publication model.

## 5.3. Native Executor Tools

Extend the existing Tool Registry with the minimal necessary tools.

Exploration:

```text
fs.list
fs.read
fs.search
fs.metadata
git.status
git.diff
git.log
git.show
```

File modification:

```text
fs.create
fs.write
fs.apply_patch
fs.mkdir
fs.move
fs.delete
```

Execution:

```text
exec.run
exec.status
exec.cancel
```

Names are preliminary.

Do not duplicate tools already implemented in AKES.

Prefer targeted edits and patch application over full rewrites of large files.

Write tools must support checking an expected file version or hash to prevent overwriting unexpectedly modified content.

Deleting files within an approved task must be controlled by the permission policy.

Deleting workspaces, user data, Git branches, and other potentially irreversible objects requires separate explicit approvals.

## 5.4. Native Execution Loop

```text
Approved task
  |
  v
Load execution context
  |
  v
LLM request
  |
  v
Tool call validation
  |
  v
Permission check
  |
  v
Execute tool
  |
  v
Process result
  |
  v
Continue / Finish / Blocked
  |
  v
Revision snapshot
  |
  v
Verification and Critic
```

The executor must be able to:

- Explore the existing implementation.
- Determine necessary changes.
- Read related files.
- Apply changes.
- Run checks.
- Analyze compilation and test errors.
- Fix identified issues.
- Complete the task when readiness criteria are met.

The LLM is not the source of truth for permissions, file state, or execution results.

All actions are controlled by server-side code.

## 5.5. Context and Privilege Separation

Separate contexts:

- Conversation / Supervisor.
- Native Writer.
- Critic.

Supervisor discusses and approves tasks.

Native Writer executes approved work.

Critic verifies the actual result.

Using a single LLM model for all roles is allowed.

However, the roles must have separate system instructions, contexts, and sets of available tools.

Write and command-execution tools must not automatically become available to the main conversational Agent Loop.

Critic must not be granted permission to modify source code.

Do not allow Native Writer to grant approvals on its own, alter acceptance criteria, or approve its own work.

## 5.6. Native Execution Security

Native Executor must use the existing permission model:

- READ.
- PREPARE.
- EXECUTE.
- PUBLISH.
- DESTRUCTIVE / DEPLOY.

File operations are restricted to the approved workspace.

Ensure:

- Path validation.
- Path traversal protection.
- Symlink escape protection.
- TOCTOU protection.
- Change scope validation.
- Restricted access to secrets.
- Controlled process environment.
- CPU and RAM limits.
- Timeouts.
- Output size limits.
- Cancellation.
- Operation logging.

Do not grant the model unrestricted access to the control-plane server's filesystem.

Do not run commands outside the sandbox.

File modification tools must also enforce their own strict workspace boundary checks.

Do not run commands with elevated privileges.

Do not pass the entire control-plane process environment to child processes.

Network access, dependency installation, and calls to external services must be governed by the execution policy.

Prevent sandbox bypass via Git tools, shell, interpreters, build scripts, and child processes.

Fail-closed remains the default behavior.

## 5.7. Executor Context Management

Provide Native Writer with:

- Approved task specification.
- Permitted change scope.
- Acceptance criteria.
- Architectural decisions.
- Project instructions.
- Relevant code regions.
- Tool outputs.
- Open findings.

Do not send the entire repository on every LLM request.

Use the existing dynamic context and token budget mechanisms.

When context is exhausted, preserve essential state about the current work and continue within the configured budget.

Do not lose the original requirements during context compaction.

## 5.8. Providers and Models

Native Executor must work with OpenAI-compatible LLM APIs.

Preserve support for connecting:

- NVIDIA API.
- DeepSeek.
- Qwen.
- GLM.
- Other compatible providers.

Do not hardcode the implementation to a specific model identifier.

Before selecting a model, verify:

- Tool calling support.
- Context window.
- Correctness of structured calls.
- API limitations.
- Engineering task performance.

Do not assume all OpenAI-compatible APIs are completely identical.

Do not assume free APIs are unlimited.

Do not automatically fail over to a paid provider without permission.

## 5.9. Executor Management

In application settings, provide selection for:

- Native Executor.
- A specific external CLI.
- Preferred executor per project.

In the UI, display:

- Executor type.
- Model or CLI in use.
- Availability.
- Current status.
- Known limitations.

If external CLIs are absent, Native Executor remains available whenever a suitable LLM is configured.

Automatic executor selection based on task complexity may be added later under an agreed policy.

Do not build a complex model and executor routing system in the initial Native Executor implementation.

## 5.10. Autonomy Bounds

Use the shared G1 limits.

Additionally bound:

- Number of tool calls.
- Number of consecutive LLM iterations.
- Size of created files.
- Patch size.
- Command duration.
- Number of check re-runs.
- Token consumption.

Prevent infinite bug-fix loops.

When a task cannot be completed within the configured budget, return the actual state and clear diagnostics.

Do not report a partially implemented task as completed.

## 5.11. G2 Acceptance Criteria

Verify operation without external CLIs installed.

Mandatory scenarios:

1. Creating a simple project from scratch.
2. Creating multiple related files.
3. Modifying an existing project.
4. Fixing an intentionally introduced bug.
5. Creating an automated test.
6. Analyzing a build error.
7. Applying corrections after a Critic finding.
8. Controlled test execution.
9. Producing a verifiable Git diff.
10. Attempted write outside the workspace.
11. Attempted access to secrets.
12. Attempted modification outside the permitted change scope.
13. Attempted execution of a forbidden command.
14. Cancellation of a long-running process.
15. Budget exhaustion.
16. Application restart mid-task.
17. Replacing Native Executor with an external CLI.
18. Replacing an external CLI with Native Executor.

A successful scenario must complete the full cycle without external CLIs:

```text
User request
  → Discussion
  → Approved task
  → Native execution
  → Verification
  → Critic
  → Correction if required
  → Verified result
```

Do not claim Native Executor can perform arbitrary engineering tasks regardless of model quality.

---

# 6. G3 — Execution and External CLI Adapter Maturity

## 6.2. CLI Adapters

Study:

- https://github.com/AVP-Dev/talos/tree/master/src/adapter
- https://github.com/AVP-Dev/talos/blob/master/src/process_identity.rs
- https://github.com/AVP-Dev/talos/blob/master/src/process_group.rs
- https://github.com/AVP-Dev/talos/blob/master/src/supervisor.rs
- https://github.com/AVP-Dev/pair-mailbox/blob/master/cli-profiles.json
- https://github.com/AVP-Dev/pair-mailbox/blob/master/mcp/pair_mailbox/linux_sandbox.py
- https://github.com/AVP-Dev/pair-mailbox/blob/master/docs/THREAT_MODEL.md

## 6.2. CLI Adapters

Compare existing AKES adapters against the TALOS implementation.

Supported and candidate executors:

- Codex.
- Antigravity / AGY.
- OpenCode.
- Pi.
- OMP.
- Claude Code.
- Kilo.
- Generic CLI.

Evaluate adopting:

- Installed CLI detection.
- Version detection.
- Capability probing.
- Authentication checks.
- Headless execution.
- JSON event handling.
- Session ID extraction.
- Process group management.
- Graceful cancellation.
- Output limiting.
- Timeouts.
- Error diagnostics.
- Rate limit handling.
- Execution recovery.

Before using any specific flag, check the documentation and the actually installed CLI version.

Do not treat the existence of an adapter as proof that it works.

Maintain a matrix for each executor:

```text
Detected
Version verified
Capabilities verified
Mock tested
Live tested
Platform verified
Known limitations
```

Preserve support for the generic CLI adapter.

Do not require an identical protocol from all executors.

Do not emulate unsupported capabilities with fake implementations.

Support official authentication methods and subscription usage when provided by the respective CLI and permitted by the provider's terms.

Do not extract user subscription tokens to bypass official access mechanisms.

## 6.3. Process Identity and Recovery

Study TALOS prior art:

- Boot ID.
- PID.
- Process group ID.
- Process start time.
- Process fingerprint.

Do not trust a bare PID after a system reboot.

Prevent killing an unrelated process when the OS reuses a PID.

Use reliable OS primitives without unjustified dependency growth.

When process identity cannot be confirmed, do not automatically perform potentially dangerous actions.

Ensure:

- Queue state recovery.
- Detection of interrupted tasks.
- Prevention of double execution.
- Controlled cancellation.
- Clean termination of child processes.
- Diagnostics for orphaned/lost processes.
- Preservation of evidence from previous attempts.

## 6.4. CLI Session Resumption

Use resume of an existing CLI session only when documented and practically verified support exists.

If safe resumption is not possible, start a new execution with restored task context.

Do not automatically replay potentially non-idempotent external actions.

## 6.5. Executor Security

Use the stabilization results of the existing AKES sandbox.

Port useful isolation and bypass-prevention test scenarios from pair-mailbox.

Do not mechanically copy pair-mailbox's permission model: AKES's primary Critic is not a separate CLI process.

Verify:

- Writer isolation.
- Workspace access.
- Access to secrets.
- Access to application configuration.
- Access to other projects.
- Child process spawning.
- Network restrictions.

Fail-closed remains the default behavior.

## 6.6. Execution Observability

Provide unified internal events:

```text
Task started
Agent started
Agent progress
Agent output
Agent error
Verification started
Verification completed
Review started
Review completed
Correction requested
Task blocked
Task completed
Task cancelled
```

Use the existing event store and SSE.

Do not build a separate message broker or distributed event infrastructure.

The UI must display progress for native and external executors consistently within available capabilities.

## 6.7. G3 Acceptance Criteria

Each declared supported executor must have:

- Verified detection.
- Verifiable launch parameters.
- Documented capabilities.
- Controlled cancellation.
- Result verification.
- Error handling.
- Known limitations.
- Mock and live test results, where available.

Do not implement remote executors over SSH yet without practical necessity.

---

# 7. G4 — Voice Input Development

## 7.1. Purpose

AKES must provide convenient technical dictation from mobile phones and desktop computers.

Leverage experience gained from developing NYX Vox.

Do not port NYX Vox as a separate desktop application.

Basic ASR is already present in AKES. Verify its practical operation before extending it.

## 7.2. Sources

Study:

- https://github.com/AVP-Dev/nyx-vox/blob/main/src-tauri/src/prompts.rs
- https://github.com/AVP-Dev/nyx-vox/blob/main/src-tauri/src/cloud_stt.rs
- https://github.com/AVP-Dev/nyx-vox/blob/main/src-tauri/src/utils.rs
- https://github.com/AVP-Dev/nyx-vox/blob/main/docs/TRANSCRIPTION_PIPELINE.md
- https://github.com/AVP-Dev/nyx-vox/blob/main/docs/STT_PROVIDERS_AUDIT.md
- https://github.com/AVP-Dev/nyx-vox/tree/main/src-tauri/src

Pay special attention to:

- Technical Russian-English speech.
- Context prompts.
- Pause handling.
- Audio normalization.
- Protection against clipping speech start and end.
- Network failure handling.
- Segment deduplication.
- Separating transcription from formatting.

Do not modify frozen NYX Vox subsystems.

## 7.3. G4a — Improved Batch ASR

Initially focus on reliable recognition of a completed voice recording.

Verify browsers:

- Safari / iOS.
- Chrome / Android.
- Desktop browsers.

Account for actual MIME and audio codec support.

Do not assume all devices record WebM.

Ensure:

- Recording duration limits.
- Recording size limits.
- Correct MIME transmission.
- Server-side validation.
- Retry on transient errors.
- Cancellation support.
- Controlled audio retention.
- Provider error diagnostics.

On failed transcription, do not discard the recording until retry succeeds or the user cancels, within the configured retention policy.

Do not promise zero loss on browser or device crashes.

API keys must remain on the server.

## 7.4. Technical RU/EN Speech

Adapt prompts from NYX Vox for mixed technical speech recognition.

Include names of:

- Projects.
- Repositories.
- Programming languages.
- Libraries.
- Frameworks.
- CLI agents.
- Technologies.
- Git branches.

Where supported by the ASR provider, build a dynamic vocabulary from permitted context.

For example:

```text
AKES
TALOS
Pravia
NYX Vox
Codex
OpenCode
Go
HTMX
SQLite
PostgreSQL
GitHub
worktree
pull request
main
master
dev
```

Do not include secrets, private data, or full project contents in ASR prompts.

## 7.5. Separating Transcription and Formatting

Provide two independent outputs:

- Raw transcript.
- Normalized transcript.

Raw transcript — original ASR output.

Normalized transcript may include:

- Corrected punctuation.
- Capitalization.
- Paragraph breaks.
- Correct spelling of technical terms.
- Removal of obvious speech disfluencies according to user policy.

Formatting must be optional.

Silently altering the following is prohibited:

- Request meaning.
- Numbers.
- Negations.
- File names.
- Branch names.
- Identifiers.
- Commands.
- Project names.
- Technical requirements.

The formatter must not answer the user's request instead of transcribing it.

When the formatter is unavailable, return the raw ASR output.

Do not claim guaranteed 100% meaning preservation when using an LLM.

## 7.6. User Control

After transcription, the result is placed into an editable input field.

The user can:

- Review the text.
- Correct errors.
- Expand the request.
- Re-record.
- Send the message.
- Cancel sending.

A voice command alone is not confirmation for a dangerous operation.

Do not automatically trigger execution based solely on recognized speech without the required approval mechanism.

## 7.7. ASR Providers

Preserve an independent ASR Provider interface.

Evaluate NYX Vox cloud provider integrations:

- Groq.
- Speechmatics.
- Deepgram.
- ElevenLabs.
- Azure Speech.
- NVIDIA.
- Gemini.
- GigaChat.

Do not implement all providers simultaneously.

Expand support based on:

- Availability.
- Cost.
- Russian speech quality.
- Mixed RU/EN support.
- Latency.
- Reliability.
- Free-tier limits.
- Data transfer policy.

Before implementing, check current provider documentation and terms of use.

Do not automatically fail over to a paid provider without an explicit user policy.

## 7.8. G4b — Streaming ASR

Where a confirmed need exists, evaluate porting streaming recognition principles from NYX Vox.

Candidate mechanisms:

- Voice Activity Detection.
- Pre-speech buffer.
- Post-speech padding.
- Rolling Commit.
- Tail Finalization.
- Acoustic Overlap.
- Suffix-Prefix Deduplication.
- Interim transcription.
- Batch fallback.
- Network disconnect handling.

Do not copy NYX Vox parameters without verifying applicability to browser audio and the specific provider.

Do not re-process already committed segments unnecessarily.

Prevent text duplication at audio segment boundaries.

Deduplication must not delete intentional repetitions by the user.

On streaming recognition failure, full batch fallback is permitted while preserving the agreed data handling policy.

Do not port:

- Tauri.
- Desktop hotkeys.
- HID injection.
- System clipboard.
- Native macOS/Windows APIs.
- Heavy local ASR models as mandatory dependencies.

## 7.9. G4 Acceptance Criteria

Prepare a test suite covering:

- Short Russian dictation.
- Long Russian dictation.
- English speech.
- Mixed RU/EN speech.
- Technical terms.
- Project names.
- Numbers.
- Negations.
- Commands.
- Long pauses.
- Silence.
- Repeated words.
- Network failure.
- Resubmission.
- Invalid MIME.
- Formatter error.
- Tab closure.

Measure:

- Time to editable text.
- ASR latency.
- Transcription quality.
- Word drop rate.
- Technical term distortion rate.

Do not promise zero latency or absolute accuracy.

---

# 8. G5 — Memory and Control Context Development

## 8.1. General Approach

Evolve memory based on practical usage results.

Do not add embeddings, a separate vector DB, or a complex knowledge system solely for architectural completeness.

Keep SQLite as the single source of persistent state.

## 8.2. Evaluation Scenarios

Prepare a reproducible query set:

- "We discussed this project earlier."
- "Why did we choose this architecture?"
- "What decision did we make on this issue?"
- "Which options did we consider?"
- "What remains to be done?"
- "We changed our previous decision."
- "Which errors have occurred before?"
- "Find the discussion from a few months ago."
- "Do not use previously deleted information."

Verify:

- Exact technical term lookup.
- Lookup by project names.
- Different phrasings of the same query.
- Mixed RU/EN queries.
- Project memory isolation.
- Original conversation lookup.
- Currency/validity of decisions.
- Information sources.
- Record deletion.
- Ensuring deleted information is not restored without confirmation.

## 8.3. Retrieval Improvements

If FTS5 quality proves insufficient, evaluate sequentially:

- Query normalization.
- Project aliases.
- Query expansion.
- Alternative spellings of technical terms.
- Mixed RU/EN terminology.
- Search result merging.
- Ranking improvements.
- Filtering by time and project.

Do not introduce vector search without proven necessity and quality benchmarks.

## 8.4. Supervisor Context

The control-plane context must include:

- Current user requirements.
- Approved architectural decisions.
- Current task specification.
- Relevant project memory.
- Base commit SHA.
- Current revision.
- Open findings.
- Actual check results.
- Remaining autonomy budget.

Do not pass all executor logs and the full discussion history on every request.

## 8.5. Separating Information Types

Do not mix:

- User decisions.
- Model assumptions.
- Model recommendations.
- Verified facts.
- Test results.
- Critic findings.
- Unimplemented ideas.

Do not automatically turn every Critic finding into long-term truth.

Preserve provenance of significant facts and decision change history.

## 8.6. Accumulating Engineering Experience

AKES must gradually accumulate knowledge about:

- Recurring project issues.
- Successful solutions.
- Failed approaches.
- Architectural specifics.
- Project invariants.
- Typical executor mistakes.
- Verified build and test commands.
- User preferences.

Use this experience when formulating new tasks and checks.

Do not turn a single outcome into a universal rule without sufficient justification.

Do not self-modify AKES source code or its own system rules based on accumulated experience.

Self-learning in this context means improving available working context and memory, not training model weights.

## 8.7. Quality Measurement

Measure:

- Retrieval hit rate.
- Search quality against a labeled dataset.
- Number of irrelevant results.
- Volume of injected context.
- Context assembly latency.
- Token consumption.
- SQLite growth.
- Frequency of using stale decisions.

Select further improvements based on measurements.

---

# 9. G6 — Optional Future Directions

The following capabilities are not commitments for near-term releases.

Implement them only when a practical need exists.

## 9.1. Preview Environments

Isolated previewing of developed web projects.

Define separate rules for:

- Network access.
- Ports.
- Permissions.
- Storage.
- Time-to-live.
- Resource cleanup.

For most engineering tasks, Git diff, tests, artifacts, and PRs are sufficient.

## 9.2. Remote Executor

If needed, support running executors on other servers over SSH or another approved mechanism.

Before implementation, define:

- Trust model.
- Authentication.
- Task delivery.
- Artifact delivery.
- Process identity.
- Cancellation.
- Recovery.
- Secret protection.
- Behavior on connection loss.

Do not build a distributed cluster without an actual need.

## 9.3. Parallel Tasks

Running multiple independent tasks in separate workspaces is permissible.

Before implementation, verify:

- Concurrent SQLite access.
- Worktree isolation.
- CPU/RAM limits.
- Change conflicts.
- Independence of approvals.
- Queue correctness.

Do not introduce a complex Team Mode or subagent hierarchies without a concrete user scenario.

## 9.4. Separate Model Profiles

Where confirmed necessary, provide separate profiles for:

- Conversation.
- Planning.
- Native Writer.
- Critic.
- Memory.
- Vision.
- Text normalization.

Do not require a separate model for every role by default.

Preserve the ability to operate with a single suitable LLM model.

Do not tie AKES exclusively to NVIDIA.

## 9.5. Automatic Executor Selection

In the future, AKES may recommend or select an executor depending on:

- Task complexity.
- Available models.
- CLI capabilities.
- Context window.
- History of successful runs.
- Available budget.
- Cost.
- Project constraints.

Simple tasks may be handled by the native agent.

Complex tasks may be delegated to specialized external CLIs.

Do not assume external CLIs are automatically higher quality in all scenarios.

Do not switch to a paid executor without corresponding authorization.

Do not introduce a complex routing system until sufficient experience using both executor types has been accumulated.

---

# 10. Overall Post-Evolution Architecture

```text
Web / Mobile PWA
        |
     HTTP / SSE
        |
     AKES Core
        |
        +-- Conversation Manager
        +-- Context Manager
        +-- Memory Manager
        +-- Project Manager
        +-- Tool Registry
        +-- Task Manager
        +-- Approval Manager
        +-- Provider Manager
        +-- Attachment Manager
        +-- Event Journal
        |
        +-- Supervisor
        |     |
        |     +-- Research
        |     +-- Architecture
        |     +-- Planning
        |     +-- Requirements
        |     +-- Critic
        |     +-- Correction
        |
        +-- Execution Manager
        |     |
        |     +-- Native Executor
        |     |     +-- LLM API
        |     |     +-- File tools
        |     |     +-- Patch tools
        |     |     +-- Command tools
        |     |
        |     +-- External Executor
        |           +-- Codex
        |           +-- AGY
        |           +-- OpenCode
        |           +-- Pi
        |           +-- OMP
        |           +-- Other CLI
        |
        +-- Verification
        |     +-- Revision Identity
        |     +-- Scope validation
        |     +-- Build
        |     +-- Tests
        |     +-- Review
        |
        +-- Speech / ASR
        +-- Vision
        |
        +-- SQLite
        +-- File Storage
        +-- Git / GitHub
```

This diagram reflects functional boundaries rather than a mandatory Go package layout.

Do not create separate managers and interfaces solely to match the diagram.

Use existing components and simple internal implementations wherever sufficient.

---

# 11. Sequencing of Future Development

| Package | Priority | Precondition |
|---|---|---|
| S — Stabilization | Mandatory | Completion of current fixes |
| G1 — Supervisor / Critic | Top priority | Stable baseline version |
| G2 — Native Coding Executor | High | Shared Writer–Critic lifecycle |
| G3 — External Execution | High | Real CLI verification results |
| G4a — Batch ASR | High user priority | Working baseline ASR |
| G4b — Streaming ASR | Conditional | Confirmed necessity |
| G5 — Memory / Context | Usage-driven | Real scenarios and measurements |
| G6 — Extensions | Deferred | Concrete practical need |

Do not implement all packages simultaneously.

Do not assign future version numbers in advance.

The sequence of small independent tasks may be refined based on actual system state and technical dependencies.

Before each package:

1. Check the actual state of AKES.
2. Study related prior art.
3. Identify missing functionality.
4. Record architectural decisions.
5. Define a small, verifiable scope of changes.
6. Define acceptance criteria.
7. Obtain approval to implement the corresponding stage.

After each package:

1. Verify compliance with requirements.
2. Run automated tests.
3. Verify absence of regressions.
4. Verify security.
5. Measure resource consumption.
6. Update documentation.
7. Record actual results.
8. Record known limitations.
9. Deliver a report to the user.

Do not start the next package while open blocking defects exist.

---

# 12. Resource Consumption Control

Keeping AKES lightweight is one of the core requirements.

After each significant stage, measure:

- Idle RSS.
- RSS during active conversation.
- RSS during native execution.
- RSS during external CLI execution.
- Idle CPU.
- Active CPU.
- Binary size.
- SQLite growth.
- WAL size.
- Log size.
- Workspace size.
- LLM request count.
- Token consumption.
- Latency of core operations.

Track resources separately for:

- AKES itself.
- Native Executor.
- External CLIs.
- Child processes.
- Build tools.

Use prior stabilization measurements as a baseline, accounting for platform and measurement differences:

- Idle RSS around 19.7 MiB on Darwin ARM64.
- Optimized binary size around 13–14 MB.
- SQLite around 18.3 MiB in a synthetic 10,000-message scenario after WAL cleanup and partial record deletion.

These figures are initial measurements, not guaranteed specifications for all future versions and platforms.

Do not set arbitrary hard limits without measurements.

Justify reasons for any significant resource growth.

Do not sacrifice security, correctness, or data integrity to reduce memory usage.

---

# 13. General Testing Requirements

Every new mechanism must be accompanied by tests.

Use:

- Unit tests.
- Integration tests.
- E2E tests.
- Race tests.
- Security regression tests.
- Mock LLM providers.
- Mock CLI executors.
- Real integration checks when credentials and the required environment are available.

Pay special attention to regressions previously found in AKES, TALOS, pair-mailbox, and NYX Vox.

Do not weaken existing tests without valid justification.

Do not delete mandatory checks to make CI pass.

Do not present mock testing as confirmation of a live integration.

Do not present cross-compilation as proof of actual functionality on the target platform.

Verify actual execution on Linux AMD64 and ARM64.

Keep checks reproducible.

Mandatory categories:

- Formatting.
- Static analysis.
- Automated tests.
- Race detector.
- Vulnerability scanning.
- Secret scanning.
- Linux AMD64 build.
- Linux ARM64 build.
- FTS5 smoke tests.
- Backup / Restore.
- Sandbox verification.

---

# 14. Security and Permission Management

All new capabilities must use AKES's existing security model.

The LLM cannot on its own:

- Grant approvals.
- Modify its own permissions.
- Alter approved acceptance criteria.
- Disable the sandbox.
- Gain unrestricted access to secrets.
- Expand task scope.
- Approve its own execution.
- Perform irreversible external actions without corresponding authorization.

Treat contents of files, repositories, web pages, attachments, tool outputs, and executor outputs as untrusted data.

Security enforcement is provided by server-side code, not solely by system prompts.

Do not automatically perform:

- Merge.
- Force push.
- Deployment.
- Remote branch deletion.
- User data deletion.
- Production infrastructure modifications.

Maintain separate approvals for execution and publication.

Do not grant the control-plane model or executors access to application secrets without practical necessity and an appropriate policy.

Do not claim that a Git worktree is a full security sandbox.

---

# 15. Documentation

Keep documentation up to date.

Use the existing `docs/` structure.

Do not create duplicate documents.

Maintain:

- Growth roadmap.
- Architecture decisions.
- Project state.
- Backlog.
- Verification evidence.
- Known limitations.
- CHANGELOG.
- Native Executor documentation.
- External CLI adapter documentation.
- Security mechanism documentation.
- Memory documentation.
- Voice input documentation.
- Operations documentation.

Record significant decisions in ADRs.

For ported mechanisms, specify:

- Source.
- Source commit SHA.
- License.
- Adaptation rationale.
- Related tests.

Do not describe planned features as implemented.

Distinguish states:

- Implemented.
- Partially implemented.
- Mock tested.
- Live tested.
- Platform verified.
- Blocked.
- Planned.
- Deferred.

Keep documentation aligned with actual application behavior.

Preserve the history of past decisions and reasons for changing them.

---

# 16. Limitations of Initial Analysis

This roadmap was formed based on:

- Initial AKES technical specification.
- Developer reports.
- Stabilization results.
- Preliminary study of TALOS.
- Preliminary study of pair-mailbox.
- Preliminary study of NYX Vox.
- Additional user requirements.

A full independent audit of all source files of the listed projects and running their tests were not performed.

The provided links serve as targeted research directions prior to porting.

Do not assume any located component is automatically suitable for direct use.

Every borrowed solution must be adapted and verified within the AKES architecture.

---

# 17. Final Vision for AKES

AKES is an always-available personal AI Harness capable of independently performing engineering tasks or delegating them to external executors.

The user interacts with a single system that:

- Remembers projects.
- Remembers prior discussions.
- Restores context.
- Explores code.
- Helps make architectural decisions.
- Produces approved tasks.
- Writes code independently.
- Delegates implementation to external CLIs when needed.
- Verifies execution completeness.
- Prevents scope drift.
- Checks actual results.
- Detects defects.
- Orchestrates corrections.
- Accumulates engineering experience.
- Provides verifiable evidence.
- Preserves user control over significant decisions.

External CLIs are replaceable executors, not owners of the workflow and not a prerequisite for AKES operation.

AKES must retain its own autonomy even when all third-party coding CLIs are absent, provided a suitable LLM and necessary system tools are configured.

The primary development criterion is reducing required manual oversight without sacrificing quality, security, transparency, or engineering discipline.

What matters is the practical utility of the system, not the number of components, agents, or technologies.

---

# 18. Guidance for the Developer Agent

At the current stage:

1. Save this document at `docs/growth-roadmap.md`.
2. Record stabilization results.
3. Commit and push approved fixes.
4. Verify current CI.
5. Record remaining final acceptance blockers.
6. Map this roadmap against the actual AKES codebase.
7. Identify existing, partially implemented, and missing functionality.
8. Prepare a sequence of small, verifiable stages for further development.
9. Do not start implementing all packages simultaneously.
10. Do not start a new functional stage without corresponding approval.

Do not rewrite the existing application from scratch.

Do not complicate architecture for architecture's sake.

Do not create fake implementations.

Do not mask errors with temporary stubs.

Do not leave non-functional interfaces behind.

Do not duplicate existing subsystems.

Do not add dependencies unnecessarily.

Do not weaken security mechanisms.

Do not modify other AVP-Dev projects.

Do not perform irreversible external operations without permission.

Conclude each stage with factual checks, documentation updates, and recorded results.

**Primary goal — deliver a standalone, reliable, lightweight, and practically usable personal AI Harness capable of operating both with external CLI agents and completely without them.**
