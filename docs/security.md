# AKES Security (`v0.4.0`)

## Access Levels

| Level | Purpose | Enforcement |
|---|---|---|
| `READ` | File reads, `git status/log/diff`, memory/history/skill search, read-only subagent | Allowed within configured user/project scope |
| `PREPARE` | Task drafts, project registration, `memory.propose`, `skill.save`, `schedule.create`, sync/clone, typed host FS (`fs.*`), `project.clone`, `policy.grant_path` | Allowed per project and user policy; `fs.*`/`project.clone` additionally gate on `internal/policy` (trusted roots, impact, one-shot grants) |
| `EXECUTE` | Running CLI agents or non-allowlisted MCP tools | Requires server-side `approval` bound to `task_id` and `spec_hash` |
| `PUBLISH` | Commit, branch push, PR or GitHub repository creation | Requires separate `PUBLISH` confirmation |
| `DESTRUCTIVE` | Merge, data deletion, deployment | Requires explicit user confirmation (never auto-executed) |

## Approval Binding (`approvals`)

Every execution approval is persisted in `approvals` with `task_id`, `spec_hash`, `project_id`, `action_type`, `allowed_scope_json`, `granted_by`, and `created_at`. Any change to description, requirements, constraints, or allowed scope recomputes `spec_hash`, revokes prior approvals, and returns the task to `draft`.

## CLI Agent Isolation (Fail-Closed)

Before spawning a subprocess, `execution.Runner`:
1. Creates a dedicated Git worktree (`data/workspaces/<task_id>`) without modifying the main repository copy.
2. Builds a minimal environment from `execution.allowed_env_vars` excluding AKES secrets and API keys.
3. Runs `security.InspectExecCommand` (pre-execution static filter blocking pipe-to-interpreter, obfuscation, homograph/punycode URLs, credential exfiltration, terminal escapes, and destructive patterns).
4. Wraps the command in `bwrap` (Linux), `sandbox-exec` (macOS), or `docker`.
5. If no reliable sandbox is available, execution is **blocked** (`ErrSandboxUnavailable`) unless unisolated mode is explicitly permitted in both configuration and the specific task.

## Secrets, Auth, and Prompt Injection

- Inputs from repositories, attachments, web pages, GitHub, and agent outputs are marked as untrusted data and cannot authorize tools.
- `security.Redactor` masks keys, tokens, and Telegram bot secrets in logs, tool outputs, diffs, and UI.
- `security.IsSensitivePath` and `os.OpenRoot` block `fs.*` access to `.env`, private keys, `.git`, and symlink traversal (including non-existent targets).
- Managed autonomy is Go-enforced (`internal/policy`): modes `safe/autonomous/unrestricted`, impact classes, trusted/denied roots, hard-denied system/secret paths, and one-shot grants. In `autonomous` mode, additive/modify operations inside trusted roots run without a prompt; destructive actions and out-of-root paths require approval or a one-shot grant. A one-shot grant is auto-issued only for a path the user explicitly names in the attended current turn; hard-denied paths are never grantable. Advisory Decision/model output is never authoritative.
- `git.Client` forces `-c core.hooksPath=/dev/null -c core.fsmonitor=false`, and `execution.Runner` verifies `.git` file integrity in worktrees before diff/publish.
- Authentication: strong password hashing (15-char minimum), `HttpOnly`/`SameSite=Lax` cookies, CSRF tokens, `Origin` checks, and per-IP/account rate limiting. `akes set-password` accepts passwords only via echo-disabled TTY or `--stdin` (`argv` rejected).
- **Lightweight Multi-User & RBAC:** two roles (`admin` and `user`), strict `user_id` isolation across all tables and FTS5 indexes, no admin access to private user conversations/memory/projects/keys/logs, no impersonation, last-admin protection, and isolated `cli_home/<user_id>` in OS sandbox.
- **Credential Vault (`internal/security/vault.go`, `keyring*.go`) & SSRF (`internal/security/ssrf.go`):** user API keys are encrypted with AES-256-GCM using a 32-byte master key. In Desktop mode (or with `AKES_VAULT_KEYRING=1`), the master key binds to OS-native credential storage (macOS Keychain, Linux Secret Service, Windows DPAPI) with verified legacy `.akes.master.key` migration, anti-rekeying recovery protection (`ErrVaultRecoveryRequired` / `AKES_MASTER_KEY`), and headless `0600` file fallback. Outbound HTTP clients validate resolved IPs at dial time (DNS rebinding protection), block cloud metadata endpoints, and strip `Authorization` on cross-origin redirects.
- **Desktop Loopback Authentication Handoff (`ADR-027`):** `GET/POST /auth/desktop-handoff` is enabled solely in `--mode desktop`, enforces loopback peer IP and loopback `Host`, compares the single-use `AKES_DESKTOP_HANDOFF_TOKEN` in constant time, clears the secret on redirect to `/`, and remains disabled (`404`) in Server mode.
- **Windows Fail-Closed Isolation (`ADR-028`):** Docker Desktop (`docker`) is the required Windows execution/sandbox backend with POSIX container mount normalization (`/gocache`, sanitized paths) and clean container `PATH`; `sandbox.required: true` remains enforced with zero silent unisolated fallback.
- **Hybrid Mode Zero-Trust Bridge (`internal/hybrid`, `ADR-029`):** outbound WebSocket bridges (`wss://` required off loopback) keep all local capabilities disabled by default (`fs_read`, `fs_write`, `cli_exec`), enforce per-user isolation and instant revocation server-side, and independently enforce client-side `os.Root` containment, `IsLocalSensitivePath` blocking, `InspectExecCommand` + non-shell allowlists, and mandatory local Confirmation Gate approval for writes and commands.
- **Threat Model Boundary:** a host OS administrator technically has access to the host filesystem and process; cryptographic isolation from the host owner is not claimed.

## Host Terminal Access

`execution.terminal_access_mode` controls the `terminal_exec` host diagnostic tool. It defaults to `read-only`; `disabled` rejects all commands, and `full-access` accepts arbitrary argv under the AKES process identity. Set the mode in the runtime YAML configuration. `read-only` accepts only exact allowlisted command/argument combinations (disk, filesystem, memory, CPU/process, and OS diagnostics); shell syntax and command composition are rejected. Commands run in `<workspaces_dir>/terminal` with a scrubbed environment containing only `PATH` and the `C` locale. Process output and metadata are streamed through conversation SSE events and bounded by the tool output limit. `terminal_stop` can terminate an active process by PID.

External CLI status checks use `agent.status` and actual adapter probes; running arbitrary CLI agents is not exposed by this terminal tool.

## Local Code Execution Runtime (`internal/execruntime`)

- **Fail-Closed Sandbox:** `execruntime.ProbeCapabilities` verifies sandbox isolation by running an actual sandboxed probe (`bwrap`, `sandbox-exec`, or `docker`). When `sandbox.required: true` (default), execution refuses to run if no verified sandbox is available.
- **Strict Default-Deny OS Sandboxes:** `security.WrapCommand` enforces explicit allowlists: Linux `bwrap` mounts only explicit OS library/toolchain paths and minimal non-secret `/etc` entries (no `--ro-bind / /`), and macOS `sandbox-exec` enforces `(deny default)` with explicit read allowlists for macOS system/toolchain roots while denying host `$HOME`, `/Users`, `data_dir`, host `/tmp`, and `akes.yaml` even if `$HOME` is empty.
- **Workspace Containment:** Opaque workspace IDs map to `<data_dir>/workspaces/{temporary,conversations,projects}/<user_id>/<workspace_id>` with strict `user_id` ownership checks, `os.Root`, `security.SafeJoin`, reserved `akes_exec_*`/`.akes_exec_*` prefix guards, and `security.IsSensitivePath` blocking path traversal, symlink escapes, and sensitive files.
- **Scrubbed Environment & Resource Limits:** Child processes receive no AKES secrets, API keys, or dangerous loader environment variables (`LD_PRELOAD`, `DYLD_INSERT_LIBRARIES`, `PYTHONPATH`, `GOFLAGS`, `BASH_ENV`), no network access by default (`network_access: false`), Docker/systemd-user cgroup quotas where supported plus a cross-platform 100ms host-side RSS and process-count watchdog, bounded timeouts/CPU/file/output/workspace caps, and full descendant `SIGKILL` process-tree cleanup.
- **Artifact Serving:** Registered artifacts are served exclusively to their owning user via `GET /artifacts/{id}` with `Content-Security-Policy: default-src 'none'`, `X-Content-Type-Options: nosniff`, `Cache-Control: private, no-store`, and `Content-Disposition: attachment` for non-raster-image files.
