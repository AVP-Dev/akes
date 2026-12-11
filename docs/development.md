# Development & Verification

## Stack & Requirements

- Go `1.27.5+`
- `git` CLI
- Pure-Go SQLite: `modernc.org/sqlite` (`CGO_ENABLED=0`)

## Single Acceptance Gate

```bash
./scripts/verify-project.sh
```

The `scripts/verification-profile.tsv` profile runs:
1. `gofmt-check`: `test -z "$(gofmt -l cmd internal tests)"` (no auto-rewrite).
2. `go-vet`: `go vet ./...`
3. `go-test`: `go test -count=1 ./...` (using mock LLM, mock GitHub, and test CLI executors — no paid APIs required).
4. `go-test-race`: `go test -race -count=1 ./internal/... ./cmd/... ./tests/...`
5. `security-secrets`: `./scripts/security-scan.sh`
6. `build-linux-amd64`: `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ...`
7. `build-linux-arm64`: `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build ...`

## Useful CLI Commands

```bash
go run ./cmd/akes doctor --config configs/akes.example.yaml
go run ./cmd/akes health --config configs/akes.example.yaml
go run ./cmd/akes backup --config configs/akes.example.yaml
```
