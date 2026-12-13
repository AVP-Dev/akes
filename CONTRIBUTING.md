# Contributing to AKES

Thank you for your interest in contributing to AKES! We welcome bug reports, security feedback, architectural discussions, and pull requests.

## Guiding Principles

1. **Security & Fail-Closed Defaults:** Host-level tools (`fs.*`, `host.*`, `terminal_*`, `file.*`) are restricted to trusted admin operators. Never bypass `internal/security`, `internal/policy`, or `ContentStreamFilter`, and never introduce fail-open fallbacks.
2. **Architectural Discipline:** Follow `AGENTS.md`. High-impact changes (permission model, sandbox boundaries, streaming contracts, or database schema) require a short ADR in `docs/decisions.md` before implementation.
3. **Zero-Build Web UI:** The web frontend in `web/static/` is embedded directly into the Go binary via `go:embed` without a Node/bundler pipeline. Keep it dependency-free.
4. **Verification First:** Every pull request must pass the full backend, race, and frontend check suite before merge.

## Development Workflow

### Prerequisites

- **Go** (version specified in `go.mod`)
- **Node.js** (for running `tests/frontend_test.js`)
- **Rust & Tauri 2** (optional — only required if working on `desktop/`)

### Local Run

```bash
# Run the Go server locally
go run ./cmd/akes
```

### Local Checks

Run the full verification gate before opening a PR:

```bash
# Backend formatting, vet, unit & race tests, security checks, cross-platform build
./scripts/verify-project.sh

# Frontend tests
node tests/frontend_test.js

# Optional security scan
./scripts/security-scan.sh
```

## Pull Request Guidelines

* Create a focused branch from `master` (`git checkout -b feature/your-feature-name` or `fix/your-fix-name`).
* Keep changes scoped to a single logical slice.
* Add or update unit tests together with your code changes (never weaken existing security or policy assertions).
* Include verification output (`verify-project.sh` and `frontend_test.js`) in your PR description.

## Reporting Issues

* Open an issue in the [Issue Tracker](https://github.com/AVP-Dev/akes/issues).
* Include your OS/architecture, Go version, active LLM/decision provider setup, steps to reproduce, and relevant logs (redact any tokens or secrets).
* For security vulnerabilities, follow the reporting process in `SECURITY.md` instead of opening a public issue.
