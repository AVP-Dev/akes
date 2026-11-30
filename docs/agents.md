# External CLI Agents (`internal/agents/`)

AKES orchestrates external CLI agents through typed adapters without shell concatenation (`exec.CommandContext`).

## Supported Adapters

| Adapter | Command Invocation | Notes |
|---|---|---|
| `codex` | `codex exec -C <ws> -s workspace-write --json --ephemeral --skip-git-repo-check -o <file> -` | Prompt passed via stdin (`-`) |
| `opencode` | `opencode run --format json --auto --standalone <prompt>` | Working directory is the isolated worktree |
| `pi` | `pi -p --mode json --no-session <prompt>` | Avoids extra persisted sessions |
| `omp` | `omp -p --mode json --no-session --cwd <ws> <prompt>` | Supports `--cwd` |
| `agy` | `agy -p --output-format stream-json --mode accept-edits <prompt>` | Supports `stream-json` |
| `generic` | Configurable template (`{{workspace}}`, `{{model}}`, `{{prompt}}`) | For other compatible CLI tools |

## Execution Lifecycle

1. The server verifies an active `approval` matching the task's `spec_hash`.
2. A dedicated Git worktree is created from the pinned `base_commit_sha`.
3. The process runs inside an OS/container sandbox (`bwrap` / `sandbox-exec` / `docker`) with a scrubbed environment.
4. Upon completion, the server verifies: real `exit code`, `git diff`, modified file list, and `allowed_scope` boundaries.
