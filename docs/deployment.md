# Deployment & Migration (`v0.2.2`)

## Target Platforms

The binary builds without CGO (`CGO_ENABLED=0`) for `linux/amd64`, `linux/arm64` (including Orange Pi / Raspberry Pi / VPS), and `darwin/arm64`.

## Linux Installation

```bash
sudo useradd --system --home /opt/akes --shell /usr/sbin/nologin akes
sudo mkdir -p /opt/akes/data
sudo cp akes-linux-arm64 /opt/akes/akes
sudo cp configs/akes.example.yaml /opt/akes/akes.yaml
sudo chmod 600 /opt/akes/akes.yaml
sudo chown -R akes:akes /opt/akes

# Set admin password (echo-disabled TTY or --stdin; argv rejected)
sudo -u akes /opt/akes/akes set-password --config /opt/akes/akes.yaml

# Install systemd unit
sudo cp deploy/akes.service /etc/systemd/system/akes.service
sudo systemctl daemon-reload
sudo systemctl enable --now akes
```

> Note: `deploy/akes.service` sets `ProtectSystem=strict`, `ProtectHome=true`, and `NoNewPrivileges=true`. Ensure `bwrap`, `python3`, `bash`, optional `go` (under `/usr/local/go/bin`), and any CLI binaries are accessible outside `$HOME`. When using `/setup` via the web UI, ensure `/opt/akes/akes.yaml` is writable or pre-configure the password via `akes set-password`. For Execution Runtime details and Orange Pi ARM64 notes, see [execution-runtime.md](execution-runtime.md).

## Private Access (WireGuard + HTTPS Reverse Proxy)

1. Keep `server.listen_addr: "127.0.0.1:8080"` (or the WireGuard interface IP).
2. Configure Caddy or Nginx with TLS (HTTPS is required for microphone access and PWA Service Workers on mobile browsers).
3. Enable `server.trust_proxy: true` in `akes.yaml` when running behind a reverse proxy.

## Backup & Restore

```bash
# Create a consistent SQLite snapshot (VACUUM INTO + integrity_check; --force to overwrite)
./akes backup --config /opt/akes/akes.yaml /opt/akes/data/backups/akes-snap.db

# Also back up /opt/akes/data/attachments, /opt/akes/data/artifacts,
# /opt/akes/data/repositories, /opt/akes/akes.yaml, and secret environment variables

# Restore (protected by akes.lock if the server is running)
./akes restore --config /opt/akes/akes.yaml /opt/akes/data/backups/akes-snap.db
```
