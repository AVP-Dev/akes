# AKES Execution Runtime

The Execution Runtime provides native, local, sandboxed code execution for **Python 3**, **Go**, and **Bash** directly within the AKES conversation Tool Loop—without extra LLM/API calls.

## Architecture

Implemented in `internal/execruntime/`:

- **Execution Service (`service.go`):** Validates execution requests, enforces configuration limits and user storage quotas, runs background cleanup, records metadata in SQLite (`exec_workspaces`, `code_executions`, `execution_artifacts`), and binds generated artifacts to conversation messages.
- **Workspace Manager (`workspace.go`):** Manages opaque-ID workspaces under `<data_dir>/workspaces/{temporary,conversations,projects}/<user_id>/<workspace_id>`, stages conversation attachments into `inputs/`, enforces `os.Root` + `security.SafeJoin` + `security.IsSensitivePath`, and performs TTL expiration cleanup exclusively on temporary workspaces.
- **Sandbox Runner (`sandbox.go`, `capabilities.go`, `limits_unix.go`):** Probes host capabilities by executing a live sandbox probe, applies scrubbed minimal environments (no AKES secrets or host loader vars), sets `GOMEMLIMIT` (80% soft GC hint for Go) while enforcing memory and process limits via Docker (`--memory`, `--memory-swap`, `--pids-limit`), Linux `systemd-run --user --scope` cgroups when available, and a cross-platform 100ms host-side descendant RSS/process-count watchdog, terminates entire process trees (`Setpgid` + `killProcessTree` with `SIGKILL`) on limit overflow, timeout, or cancellation, and refuses execution fail-closed when required sandboxing is unavailable. On macOS, `probePython` resolves `/usr/bin/python3` via `xcrun --find python3` to avoid shim cache noise under strict Seatbelt.
- **Artifact Manager (`artifacts.go`):** Snapshots workspaces before execution, registers new/modified regular files under `<data_dir>/artifacts/<user_id>/`, computes SHA-256 and MIME types, and exposes authenticated download endpoints (`GET /artifacts/{id}` with `Content-Security-Policy: default-src 'none'`, `X-Content-Type-Options: nosniff`, and forced `attachment` disposition for non-raster-image files).

## Workspace Types

| Type | Persistence | Binding | Cleanup Policy |
|---|---|---|---|
| `temporary` | Ephemeral | Optional `conversation_id` | Automatically removed after `temporary_workspace_ttl_hours` |
| `conversation` | Persistent across turns | Required `conversation_id` (reused per conversation) | Removed when conversation is deleted |
| `project` | Persistent | Required `project_id` (ownership + project root verified) | Never removed by temporary cleanup |

## Tool API

All five tools are registered in `internal/tools.Registry`:

1. `workspace_create` (`PREPARE`): `type` (`temporary`|`conversation`|`project`), optional `conversation_id`, optional `project_id`. Returns `workspace_id`, `workspace_type`, `workspace_status`, and `staged_files` (when conversation attachments are staged into `inputs/`).
2. `file_read` (`READ`): `workspace_id`, `path`, optional `offset` (1-based line), optional `limit` (default 500, max 2000).
3. `file_write` (`PREPARE`): `workspace_id`, `path`, `content`, optional `encoding` (`utf-8` or `base64`).
4. `code_execute` (`PREPARE`): `workspace_id`, `language` (`python`|`go`|`bash`), `code` or `script_path`, optional `timeout_seconds`, optional `arguments`. Returns `execution_id`, `exit_code`, `stdout`, `stderr`, `duration_ms`, `sandbox_backend`, and `generated_artifacts`.
5. `workspace_list` (`READ`): `workspace_id`, optional `path`, optional `recursive`.

## Configuration Reference

```yaml
execution:
  enabled: true
  default_timeout_seconds: 30
  max_timeout_seconds: 300
  code_max_memory_mb: 512
  max_processes: 32
  max_output_bytes: 1048576
  max_workspace_bytes: 104857600
  max_artifact_bytes: 26214400
  network_access: false
  temporary_workspace_ttl_hours: 24
  cleanup_interval_minutes: 30

sandbox:
  required: true
  backend: "auto" # auto | bwrap | sandbox-exec | docker | none
```

Environment overrides: `AKES_EXECUTION_ENABLED`, `AKES_SANDBOX_BACKEND`, `AKES_SANDBOX_REQUIRED`.

## Installation Requirements & Platform Support

| Platform | Sandbox Backend | Runtime Dependencies | Verification Status |
|---|---|---|---|
| macOS ARM64 (`darwin/arm64`) | `sandbox-exec` (Seatbelt) | `python3`, `go`, `bash` | Verified in unit, security, and end-to-end integration tests |
| Linux AMD64 (`linux/amd64`) | `bwrap` (Bubblewrap) or `docker` | `bubblewrap`, `python3`, `go`, `bash` | Cross-compiled (`CGO_ENABLED=0`); runtime probe requires Linux host |
| Linux ARM64 (`linux/arm64` / Orange Pi) | `bwrap` (Bubblewrap) or `docker` | `bubblewrap`, `python3`, `go`, `bash` | Cross-compiled (`CGO_ENABLED=0`); live Orange Pi hardware run pending |

### Linux Setup (Debian / Ubuntu / Armbian on Orange Pi)

```bash
sudo apt-get update
sudo apt-get install -y bubblewrap python3 bash
# Optional for Go execution: install Go 1.26+ in /usr/local/go
./akes doctor --config akes.yaml
```

## Security & Sandbox Guarantees

- **Fail-closed:** `ProbeCapabilities` executes a real minimal sandboxed probe before reporting readiness; if sandboxing is required and unavailable (e.g., `bwrap` missing or blocked by user-namespace restrictions), execution returns `blocked` without falling back to unisolated execution.
- **Explicit Allowlist Filesystem Isolation:**
  - `os.Root`, `security.SafeJoin`, and `security.IsSensitivePath` block traversal, symlink escapes, reserved internal filenames (`akes_exec_*`, `.akes_exec_*`), and sensitive filenames (`.env`, `.git`, keys, `akes.yaml`).
  - **Linux (`bwrap`):** Does **not** mount `--ro-bind / /`. Mounts only explicit OS binary/library roots (`/usr`, `/bin`, `/sbin`, `/lib*` preserving merged-usr symlinks), minimal non-secret `/etc` entries (linker, SSL/CA certs, `nsswitch.conf`, `hosts`, `resolv.conf`, `localtime`, `passwd`/`group`), validated `ExtraROPaths` (such as `GOROOT`), `/dev`, `/proc`, `/tmp`, `/var/tmp`, an isolated sandbox `HOME`, authorized workspace, and per-user Go cache. Host `/home`, `/root`, `data_dir`, and `akes.yaml` remain unmounted even when `$HOME` is empty or unset.
  - **macOS (`sandbox-exec`):** Enforces Seatbelt `(deny default)` with explicit read allowlists for macOS system frameworks/libraries/toolchains (`/System`, `/usr`, `/bin`, `/sbin`, `/Library/...`, `/opt/homebrew`, validated `ExtraROPaths`), metadata lookup, IPC/sysctl/exec/fork primitives, and explicit read-write grants scoped strictly to the authorized workspace, per-execution temp/home directories, and per-user Go cache. User home directories (`/Users`, `$HOME`), host temp dirs (`/tmp`, sibling `/var/folders`), `data_dir`, and `akes.yaml` remain denied even when `$HOME` is empty.
- **Scrubbed environment:** Host secrets and loader variables (`LD_PRELOAD`, `DYLD_INSERT_LIBRARIES`, `PYTHONPATH`, `GOFLAGS`, `BASH_ENV`) are never passed to child processes.
- **Network off by default:** `bwrap --unshare-net`, Seatbelt `(deny network*)`, or Docker `--network=none` unless `execution.network_access: true`. For Go, `GOPROXY=off`, `GOSUMDB=off`, and `GOTOOLCHAIN=local` prevent external toolchain/module downloads.
- **Resource Limits & Platform Caveats:**
  - **Linux:** Enforces cgroups v2 (`MemoryMax`, `MemorySwapMax=0`, `TasksMax`, `CPUQuota=100%`) via `systemd-run --user --scope` when systemd user scopes are available, Docker flags (`--memory`, `--memory-swap`, `--pids-limit`) when running under Docker, `ulimit -t`/`-f`/`-v` (virtual address limit omitted for Go), and the 100ms `/proc` descendant RSS/process watchdog backstop.
  - **macOS:** Seatbelt does not enforce memory/PID quotas natively; enforcement relies on `ulimit -t`/`-f` plus the 100ms host-side `ps` descendant RSS and process-count watchdog (hard kills process tree when RSS exceeds `code_max_memory_mb` or process count exceeds `max_processes`). For Go, `GOMEMLIMIT` is configured solely as an 80% cooperative runtime GC target, never as a hard OS memory boundary.
- **Process-tree termination:** `Setpgid: true` combined with `killProcessTree` (`kill(-pid, SIGKILL)` plus descendant PID termination) cleans up full process trees on resource overflow, timeout, cancellation, or workspace size overflow.
- **Duplicate Conversation Attachments:** Attachments sharing a filename with distinct SHA-256 content are preserved in `inputs/` with `<attachment_id>_<safe_name>` disambiguation instead of silently overwriting or dropping files.

## Troubleshooting

- **`sandbox isolation is required but unavailable on this host`:** Check `./akes doctor` or `GET /api/execution/capabilities`. On Linux, install `bubblewrap` (`bwrap`) and ensure unprivileged user namespaces are enabled (`sysctl kernel.unprivileged_userns_clone=1` or AppArmor `bwrap` profile on Ubuntu 24.04+).
- **`Go` execution fails with `cannot find GOROOT`:** Ensure system Go is installed outside `$HOME` (e.g., `/usr/local/go/bin/go`). AKES enforces `GOTOOLCHAIN=local` and resolves system `GOROOT` so sandboxes hiding `$HOME` do not break Go compilation.
- **Large outputs:** Inline `stdout`/`stderr` above 20 KiB are automatically written to `logs/<exec_id>_stdout.log` / `logs/<exec_id>_stderr.log` inside the workspace and can be inspected with `file_read`.
