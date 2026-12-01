# AKES Execution Runtime

The Execution Runtime provides native, local, sandboxed code execution for **Python 3**, **Go**, and **Bash** directly within the AKES conversation Tool Loop—without extra LLM/API calls.

## Architecture

Implemented in `internal/execruntime/`:

- **Execution Service (`service.go`):** Validates execution requests, enforces configuration limits and user storage quotas, runs background cleanup, records metadata in SQLite (`exec_workspaces`, `code_executions`, `execution_artifacts`), and binds generated artifacts to conversation messages.
- **Workspace Manager (`workspace.go`):** Manages opaque-ID workspaces under `<data_dir>/workspaces/{temporary,conversations,projects}/<user_id>/<workspace_id>`, stages conversation attachments into `inputs/`, enforces `os.Root` + `security.SafeJoin` + `security.IsSensitivePath`, and performs TTL expiration cleanup exclusively on temporary workspaces.
- **Sandbox Runner (`sandbox.go`, `capabilities.go`):** Probes host capabilities by executing a live sandbox probe, applies scrubbed minimal environments (no AKES secrets or host loader vars), enforces CPU/file-size/memory/timeout/output limits, terminates process trees (`Setpgid` + `SIGKILL`) on timeout or cancellation, and refuses execution fail-closed when required sandboxing is unavailable.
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
- **Filesystem isolation:** `os.Root`, `security.SafeJoin`, and `security.IsSensitivePath` block traversal, symlink escapes, and sensitive filenames (`.env`, `.git`, keys, `akes.yaml`). Inside `bwrap` / `sandbox-exec` / `docker`, `$HOME`, `data_dir` (`akes.db`, `.akes.master.key`), and `akes.yaml` are hidden/denied.
- **Scrubbed environment:** Host secrets and loader variables (`LD_PRELOAD`, `DYLD_INSERT_LIBRARIES`, `PYTHONPATH`, `GOFLAGS`, `BASH_ENV`) are never passed to child processes.
- **Network off by default:** `bwrap --unshare-net`, Seatbelt `(deny network*)`, or Docker `--network=none` unless `execution.network_access: true`. For Go, `GOPROXY=off`, `GOSUMDB=off`, and `GOTOOLCHAIN=local` prevent external toolchain/module downloads.
- **Process-tree termination:** `Setpgid: true` + `kill(-pid, SIGKILL)` terminates the entire child process group on timeout, cancellation, or workspace size overflow.

## Troubleshooting

- **`sandbox isolation is required but unavailable on this host`:** Check `./akes doctor` or `GET /api/execution/capabilities`. On Linux, install `bubblewrap` (`bwrap`) and ensure unprivileged user namespaces are enabled (`sysctl kernel.unprivileged_userns_clone=1` or AppArmor `bwrap` profile on Ubuntu 24.04+).
- **`Go` execution fails with `cannot find GOROOT`:** Ensure system Go is installed outside `$HOME` (e.g., `/usr/local/go/bin/go`). AKES enforces `GOTOOLCHAIN=local` and resolves system `GOROOT` so sandboxes hiding `$HOME` do not break Go compilation.
- **Large outputs:** Inline `stdout`/`stderr` above 20 KiB are automatically written to `logs/<exec_id>_stdout.log` / `logs/<exec_id>_stderr.log` inside the workspace and can be inspected with `file_read`.
