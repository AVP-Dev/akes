# Managed Autonomy / Access Policy (2026-12-06)

## Summary

AKES now has a Go-side policy layer (`internal/policy`) for file/terminal path decisions. It keeps enforcement server-side and fail-closed for hard-denied paths while making normal work less obstructive.

The LLM/decision layer (`internal/decision`, including Cloudflare Workers AI router) remains advisory and does not authorize execution. Tool handlers call Go policy before mutating operations.

## Modes

Configured in `configs/*.yaml` under `policy.mode` (or `AKES_POLICY_MODE`):

- `safe` — INSPECT/read-only operations allowed; ADDITIVE/MODIFY/DESTRUCTIVE require mode change or explicit approval/grant.
- `autonomous` (default) — INSPECT allowed; ADDITIVE/MODIFY allowed inside `trusted_roots`/workspace roots; DESTRUCTIVE or outside trusted roots require explicit approval or one-shot grant.
- `unrestricted` — same as autonomous for path classes, but still **never** bypasses hard denies, sandbox fail-closed, user isolation, or server-side approvals. Outside trusted roots and destructive actions still require explicit approval/grant.

`policy.allow_unrestricted: false` disables unrestricted mode.

## Impact Classes

- `INSPECT` — read/list/diagnostics (`ls`, `find`, `df`, `du`, `stat`, `cat`, `git status`, `git diff`, etc.). No confirmation, no mutation.
- `ADDITIVE` — creates new paths without overwriting existing user data (`mkdir`, `git clone` to a new target, new file create). Allowed automatically in `autonomous` inside trusted roots.
- `MODIFY` — edits/moves/copies/chmod/git pull/checkout/commit etc. Allowed automatically in `autonomous` inside trusted roots.
- `DESTRUCTIVE` — delete/reset/force-push/cleanup (`rm`, `rmdir`, `git reset --hard`, `git clean`, `git push --force`, `docker rm/prune`, etc.). Requires explicit approval or a one-shot grant for the exact path(s).

Classification is implemented in `internal/policy/impact.go` (`ClassifyShellCommand`, `ExtractShellPaths`).

## Path Boundaries

`internal/policy/policy.go` canonicalizes paths with:

- `filepath.Clean` + `filepath.Abs`
- `filepath.EvalSymlinks` for existing targets
- nearest-existing-ancestor resolution for not-yet-existing targets (prevents symlink escape through a missing tail)
- `~` expansion

Checks:

- `trusted_roots` (config) + `execution.allowed_project_roots` (legacy fallback, merged) + per-user repo/workspace roots where applicable.
- `denied_roots` (config) — explicit deny.
- hard deny for critical system paths (`/etc`, `/bin`, `/usr/bin`, `/System`, `/proc`, `/dev`, `/root`, etc.) and AKES secret/config files. Hard deny cannot be bypassed by mode or grant.
- sensitive path handling remains in existing components (`security.IsSensitivePath`, file scope guards).

## One-Shot / Scoped Grants

SQLite migration `migrations/025_policy_grants.sql` stores path grants (`policy_grants`) with:

- user scope (`user_id`) and optional `conversation_id` / `task_id` / `execution_scope_id`
- `impact` ceiling, `operation`, `canonical_path`
- one-time consumption (`max_uses`, default 1), expiry (`expires_at`), status (`active/used/revoked/expired`)

`internal/policy/store.go` consumes a matching grant atomically (`MatchAndConsume`). Grants are only considered for path/approval denials; hard denies are never grantable.

## Enforcement Wiring

- `internal/hosttools/tools.go`: `host.browse` / `host.disk_usage` / `host.cleanup_plan` resolve paths through policy (INSPECT). Denials include mode/impact/path/rule/required action.
- `internal/terminal/tools.go`: `terminal_exec` blocks hard-denied/invalid policy paths; allows INSPECT commands in autonomous/unrestricted without legacy allowlist-only refusal; blocks mutating commands without explicit target paths or when policy denies.
- `internal/terminal/actions.go`: `terminal_request` evaluates policy before execution. ADDITIVE/MODIFY inside trusted roots can execute in autonomous mode; DESTRUCTIVE/outside-root returns structured `awaiting_user_approval` with concrete policy reason and required action. Hard denies return an error (not auto-executable).
- `internal/projects/service.go`: `ValidateUserLocalPath` uses policy-aware canonicalization and trusted-root checks while preserving user-repo/allowed-root boundaries.
- `internal/app/app.go`: constructs `policy.Service` and injects resolver into hosttools/terminal/projects/terminal actions.

## Denial Format

Policy denials use a concrete, LLM-readable message:

```text
ACCESS_DENIED: <reason>. mode=<safe|autonomous|unrestricted> impact=<inspect|additive|modify|destructive> path="<canonical>" rule=<rule>. What to do: <required_action>.
```

This replaces generic "no access"/allowlist-only messages in the wired paths.

## Safety Invariants Preserved

- Sandbox fail-closed and runtime isolation unchanged (`internal/execruntime`, `internal/security/sandbox*`).
- `security.InspectExecCommand` hard blocks remain before terminal execution.
- Server-side permission/approval checks remain authoritative in Go; no LLM/Cloudflare path can authorize execution.
- User isolation (`user_id`) is required for scoped grants and path-bound project operations.
- Task approval binding (`task_id + spec_hash`) and workspace confinement remain unchanged.

## Tests

Added `internal/policy/policy_test.go` and `internal/policy/store_test.go` covering:

- canonicalization for non-existent nested targets;
- symlink escape resolution;
- mode/impact decisions;
- destructive actions requiring approval;
- hard-denied system paths;
- denied roots;
- one-shot grant consumption;
- concrete denial formatting.
