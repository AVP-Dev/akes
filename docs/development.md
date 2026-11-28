# Разработка и проверка AKES

## Стек и требования

- Go `1.26+`
- `git` CLI
- Pure-Go SQLite: `modernc.org/sqlite` (без CGO)

## Единый Acceptance Gate

```bash
./scripts/verify-project.sh
```

Профиль `scripts/verification-profile.tsv` выполняет:
1. `gofmt-check`: `test -z "$(gofmt -l cmd internal tests)"` (без автоматической перезаписи файлов).
2. `go-vet`: `go vet ./...`
3. `go-test`: `go test -count=1 ./...` (с mock LLM, mock GitHub и тестовыми CLI-исполнителями — без платных API).
4. `go-test-race`: `go test -race -count=1 ./internal/... ./cmd/...`
5. `security-secrets`: `./scripts/security-scan.sh`
6. `build-linux-amd64`: `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ...`
7. `build-linux-arm64`: `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build ...`

## Полезные CLI-команды

```bash
go run ./cmd/akes doctor --config configs/akes.example.yaml
go run ./cmd/akes health --config configs/akes.example.yaml
go run ./cmd/akes backup --config configs/akes.example.yaml
```
