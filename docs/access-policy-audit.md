# Access Policy Audit — Managed Autonomy (2026-12-06)

## Scope

Audit of file/path/terminal/git access controls, confirmation gates, and "access denied" feedback paths for the managed-autonomy task (modes `safe/autonomous/unrestricted`, impact classes `INSPECT/ADDITIVE/MODIFY/DESTRUCTIVE`, trusted/denied roots, one-shot grants).

## Current Enforcement Points

### 1. Host file browsing / disk tools (`internal/hosttools/tools.go`)

- `RegisterTools(...)` registers `host.info`, `host.browse`, `host.disk_usage`, `host.cleanup_plan`.
- `resolveAllowedPath(ctx, rawPath, repoDir, rootsFn)`:
  - expands configured `execution.allowed_project_roots` via `expandRoots()` and adds `<repositories_dir>/<user_id>`;
  - resolves `~`, `filepath.Abs`, `filepath.EvalSymlinks` for the target;
  - rejects when `!isInsideAnyRoot(absTarget, roots)`.
- Denial message (exact):
  - `path is outside allowed_project_roots; add the parent directory in Settings -> allowed_project_roots`
- Properties:
  - no execution mode (`safe/autonomous/unrestricted`);
  - no impact classification;
  - no denied-roots list / hard-deny system paths beyond the implicit allowlist;
  - no one-shot path grant;
  - sensitive names (`.env`, `.ssh`, etc.) hidden from listing; cleanup plan refuses sensitive paths.
- User-facing symptom: read/list requests outside configured roots fail with a generic boundary error, even for harmless INSPECT operations.

### 2. Terminal read-only execution (`internal/terminal/tools.go`)

- `RegisterTools(reg, workDir, mode)` registers `terminal_exec`, `terminal_status`, `terminal_stop`.
- `mode` comes from `execution.terminal_access_mode` (`disabled` / `read-only` / `full-access`).
- Read-only gate: `allowed(cmd, argv)` allowlist (ls/find/stat/file/df/du/ps/uptime/uname/docker read-only/systemctl status etc.).
- Denials:
  - `terminal execution is disabled`
  - `command %q with args %v is not permitted in read-only mode; ask the user for explicit permission or use host.disk_usage / read-only diagnostics`
  - `blocked by pre-execution security filter: ...` (from `security.InspectExecCommand`)
- Properties:
  - no trusted/denied root policy for command path arguments;
  - no ADDITIVE/MODIFY allowance in autonomous mode (e.g. `mkdir`, `git clone`, writing files) — everything non-allowlisted is denied in read-only mode;
  - `InspectExecCommand` already hard-denies destructive/pipe-to-interpreter/obfuscation/credential-exfil/homograph URL patterns.
- User-facing symptom: "создай каталог / сделай git clone / запиши файл" fails as not permitted in read-only mode, with no path/mode/grant guidance.

### 3. Approval-gated terminal actions (`internal/terminal/actions.go`, `scoped_files.go`, `conversation_files.go`)

- `terminal_request` (`RegisterActionTool`) classifies risk via `ClassifyCommandRisk` (safe/medium/high/blocked), runs safe commands immediately, checks active grants via `EvaluatePolicyAndGrants`, else creates a pending action (`awaiting_user_approval`).
- Existing grant model (`terminal_permission_grants`, migration 019): modes `once/task/session/always`, allowed commands/ops, resource roots, exclusions, risk ceiling, expiry; scoped file commands executed via `os.Root` without shell.
- Direct-intent one-shot exists only for narrow cases (`resolveDirectMkdirTarget` for exact mkdir target named by user).
- Denials/errors:
  - `blocked by security policy: ...`
  - `blocked by exclusion policy: ...`
  - `action approval request has expired (> 15 minutes)` / `action is not pending or unauthorized`
  - `execute directly requested directory creation: ...` / `cannot create directory ... not writable ...`
- Properties:
  - rich but terminal-specific; not a general path policy for hosttools/project paths/execution toolbox;
  - no `safe/autonomous/unrestricted` execution mode;
  - no trusted/denied roots concept;
  - no structured "policy decision" object returned to LLM.

### 4. Execution runtime workspace confinement (`internal/execruntime/*`)

- Workspaces are under `data_dir/workspaces/{temporary,conversations,projects}/<user_id>/<workspace_id>`.
- `WorkspaceManager` validates user ownership, workspace status, managed dir boundary, and path via `validateWorkspaceRelPath` + `openRootNoFollow`.
- Errors: `workspace not found`, `workspace is expired or deleted`, `conversation not found or access denied`, `project access denied`, `path traversal` / `ErrPathTraversal`.
- Sandbox runner is fail-closed (`ErrSandboxBlocked`, `ErrDisabled`) and has resource limits.
- This is a separate confinement domain; it must remain fail-closed.

### 5. Task execution toolbox / runner (`internal/execution/toolbox.go`, `runner.go`, `approvals`)

- Native writer tool policy (`TaskPermissionPolicy`) allows READ; allows EXECUTE only with server-side approval bound to `task_id + spec_hash`; denies PUBLISH/DESTRUCTIVE.
- File/path guards: `validateWorkspaceRelPath`, `ErrOutOfAllowedScope`, `ErrGitMetadataAccess`, sensitive path checks.
- Runner verifies EXECUTE approval before execution and runs in isolated worktree/sandbox.
- Correct server-side enforcement; not the source of conversational "mkdir/git clone denied" complaints but relevant for consistency.

### 6. Project path validation (`internal/projects/service.go`)

- `ValidateUserLocalPath` allows paths inside `<repositories_dir>/<user_id>` or configured `allowed_project_roots`; otherwise returns path traversal/boundary error.
- No policy mode, no one-shot grant, no denied-roots hard deny beyond sensitive-path rules elsewhere.

### 7. Conversation / tool result surfacing (`internal/tools/registry.go`, `internal/conversation/service.go`)

- Registry returns tool errors as `ERROR: <redacted message>` and audits them.
- Conversation loop forwards tool output/errors to model; no structured policy denial payload.
- Decision layer (`internal/decision/*`) is advisory only and does not authorize execution; router has sensitive-state cloud guard. No blocking of Go-policy-allowed local operations found.

### 8. Config / schema

- Config has `execution.allowed_project_roots`, `execution.terminal_access_mode`, sandbox settings; no `trusted_roots`/`denied_roots`, no autonomy mode.
- No policy table for path one-shot grants outside terminal grants.
- Recent migrations end at `024_task_execution_scope.sql`.

## Gaps vs Requested Behavior

1. No explicit autonomy modes (`safe/autonomous/unrestricted`).
2. No impact-class model (`INSPECT/ADDITIVE/MODIFY/DESTRUCTIVE`) applied consistently across hosttools/terminal/project ops.
3. No trusted/denied roots policy with nearest-existing-ancestor symlink-safe resolution for non-existent targets.
4. No one-shot path grant flow for outside-root or destructive operations with explicit candidate paths.
5. Denials are often generic ("not permitted in read-only mode", "outside allowed_project_roots") and do not include mode/rule/required action.
6. Terminal read-only mode blocks harmless/additive commands even when they would be safe inside trusted roots under autonomous mode.

## Implemented (2026-12-06)

- Added `internal/policy` as a pure Go policy evaluator (modes, impact classes, symlink-safe canonicalization, trusted/denied roots, hard denies, one-shot grants, structured decisions/reasons).
- Extended config with `policy` block (`mode`, `trusted_roots`, `denied_roots`, `allow_unrestricted`) and kept legacy `allowed_project_roots` as trusted roots fallback.
- Added `migrations/025_policy_grants.sql` (`policy_grants`) for one-shot path grants (user-scoped, optional conversation/task/scope, expiry, one-time consume).
- Wired policy into hosttools path resolution, terminal_exec/terminal_request classification, and project local-path validation; execution runtime sandbox/workspace confinement and task approvals remain intact.
- Tool denials now return concrete `ACCESS_DENIED` messages (reason + mode/impact/path/rule + required action).
- `sandbox fail-closed`, `InspectExecCommand` hard blocks, sensitive-path protections, and user isolation remain enforced.

## Completion — Gaps Closed (2026-12-07)

The following completes the managed-autonomy wiring; gaps 1–6 above are now closed.

- **Typed host FS tools (`internal/hostfs`, `fs.*`):** `fs.mkdir`, `fs.write`, `fs.delete`, `fs.copy`, `fs.move` (`PREPARE`) and `fs.list`, `fs.stat` (`READ`). Each mutation canonicalizes the path, evaluates `policy.EvaluatePath`, and applies the following:
  - allowed by policy (trusted root, or `unrestricted`) → executes silently;
  - denied but the user **explicitly named the exact path** in the attended current turn → a one-shot grant is created automatically (`direct_user_request`) and the operation runs with no extra prompt;
  - denied and the path was not explicitly named (agent-proposed/ambiguous) → a pending approval is queued through the standard confirmation card (`terminal_pending_actions`), or a `needs_approval` directive is returned for content-bearing writes;
  - `CodeDeniedHard`/`CodeDeniedInvalidPath` → always rejected, never grantable.
  Executors anchor on the nearest existing ancestor via `os.Root` (no shell), rejecting symlink escapes for not-yet-existing targets.
- **`policy.grant_path` reachable in chat:** reclassified from `EXECUTE` to `PREPARE`, so the conversation loop can expose it. Its guards (attended direct intent, hard-deny rejection, one-use, short expiry) are unchanged.
- **`project.clone`:** new `PREPARE` tool that validates the destination via policy and clones+registers inside trusted roots; reconciles the system-prompt reference that previously had no tool.
- **Policy editable + hot-reloaded:** `admin.html` exposes `policy_mode`, `policy_trusted_roots`, `policy_denied_roots`, `policy_allow_unrestricted`; `handleUpdateSettings` persists them (`akes.runtime.yaml`) and rebuilds `app.Policy` without restart. Existing resolvers read `appRef.Policy` per call.
- **ENV fix:** `AKES_POLICY_*` overrides now apply independently of `AKES_SANDBOX_REQUIRED`.
- **OS read-only mounts:** unchanged and correct — `host.volumes`/`preflightWritableParent`/`humanizeScopedFSExecError` keep surfacing actionable chown/chmod/remount guidance; no attempt is made to bypass a genuinely read-only mount.
- **Explicit-path matching is token-exact (`policy.PathNamedInText`):** a one-shot grant is auto-issued only when the exact path appears in the user turn as a whole path token. `"/data/backup"` is NOT authorized by a request that names `"/data/backup2"` (prefix/sibling/sub-path matches fall back to the approval card). `policy.grant_path` additionally rejects any path the user did not name in the current turn, so a prompt injection cannot mint authority for an unnamed path.
