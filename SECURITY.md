# Security Policy

## Architectural Security Guarantees

1. **Single-User Authentication & CSRF:** No default passwords exist. Passwords are hashed with PBKDF2-SHA256 (210,000 iterations, random 16-byte salt). All state-changing HTTP endpoints require an authenticated session cookie (`HttpOnly`, `SameSite=Lax`) and a per-session HMAC CSRF token. Login attempts are rate-limited per client IP.
2. **Server-Side Permission Enforcement:** The LLM is never trusted for access control or task state transitions. `EXECUTE`, `PUBLISH`, and `DESTRUCTIVE` operations require explicit human approval bound to `task_id`, `spec_hash`, `project_id`, and `action_type`.
3. **Fail-Closed Execution Sandbox:** CLI agents execute in isolated Git worktrees wrapped in OS/container sandboxing (`bwrap`, `sandbox-exec`, or `docker`) with a scrubbed allowlisted environment, masked host secret directories (`.ssh`, `.aws`, `.gnupg`, `.kube`, `data_dir`, `akes.yaml`), and process-group termination on cancel/timeout. If no reliable sandbox is available, execution is blocked by default unless explicitly permitted in configuration and per task.
4. **Secret Handling:** API keys and GitHub tokens are resolved from environment variables or restricted `0600` YAML config, never persisted in SQLite, excluded from `fs.*` tool reads (`.env`, keys, `.git`, symlink escapes via `os.OpenRoot`), and redacted from logs, tool outputs, diffs, and UI responses. `akes set-password` rejects passwords passed in `argv` and reads only via no-echo TTY or `--stdin`.
5. **Prompt Injection Defense:** Repository contents, file excerpts, GitHub responses, images, and external agent output are treated as untrusted data and cannot authorize actions or modify task specifications.

## Reporting a Vulnerability

Do not open public issues with live credentials or exploit details against deployed servers. Report issues privately to the repository maintainer.
