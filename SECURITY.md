# Security Policy

## Architectural Security Guarantees

1. **Multi-User Authentication, Bootstrap & CSRF:** No default passwords exist. Initial `/setup` requires a single-use cryptographic bootstrap token written to `data_dir/.akes.bootstrap.token` (`0600`). Passwords (minimum 15 chars) are hashed with PBKDF2-SHA256 (210,000 iterations, random 16-byte salt) with automatic rehash on login. All state-changing HTTP endpoints require an authenticated session cookie (`HttpOnly`, `SameSite=Lax`) and a per-session HMAC CSRF token. Login attempts are rate-limited per IP and username.
2. **Role-Based Access & Data Isolation:** Human roles are strictly `admin` and `user`. Every user-owned resource (`projects`, `conversations`, `messages`, `memory_entries` + FTS5, `tasks`, `approvals`, `task_executions`, `task_reviews`, `attachments`, `provider_connections`, `role_profiles`, `usage_events`, `user_budgets`, `cli_home/<user_id>`) is isolated by `user_id` at SQL, filesystem, and HTTP layers. Admin cannot access other users' private content or credentials.
3. **Server-Side Permission Enforcement:** The LLM is never trusted for access control or task state transitions. `EXECUTE`, `PUBLISH`, and `DESTRUCTIVE` operations require explicit human approval bound to `task_id`, `spec_hash`, `project_id`, and `action_type`.
4. **Fail-Closed Execution Sandbox:** CLI agents execute in isolated Git worktrees wrapped in OS/container sandboxing (`bwrap`, `sandbox-exec`, or `docker`) with a scrubbed allowlisted environment, isolated `HOME`/`XDG_*` per user (`cli_home/<user_id>`), masked host secret directories (`.ssh`, `.aws`, `.gnupg`, `.kube`, `data_dir`, `akes.yaml`), and process-group termination on cancel/timeout.
5. **Credential Vault & SSRF Protection:** User-supplied API keys are encrypted with AES-256-GCM bound to `user_id:cred_id` (`internal/security/vault.go`) using a separate `0600` master key (excluded from standard backups). All outbound LLM, ASR, and model-discovery HTTP clients use `security.NewSafeHTTPClient` (connect-time IP validation against DNS rebinding, cloud metadata blocking, cross-origin redirect `Authorization` stripping, and admin-governed `allowed_local_endpoints`).
6. **Prompt Injection Defense:** Repository contents, file excerpts, GitHub responses, images, and external agent output are treated as untrusted data and cannot authorize actions or modify task specifications.

## Reporting a Vulnerability

Do not open public issues with live credentials or exploit details against deployed servers. Report vulnerabilities privately via GitHub Security Advisories (`https://github.com/AVP-Dev/akes/security/advisories/new`).
