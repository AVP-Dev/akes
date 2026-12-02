# Deployment & Migration

## Target Platforms

The Go Core binary builds without CGO (`CGO_ENABLED=0`) for `linux/amd64`, `linux/arm64` (including Orange Pi / Raspberry Pi / VPS), `darwin/arm64`, `darwin/amd64`, and `windows/amd64`.

The Tauri 2 Desktop Shell (`desktop/`) embeds the same Go Core binary as a managed `externalBin` sidecar for macOS (`.app`/`.dmg`), Linux (`.deb`, `.rpm`, `AppImage`), and Windows (`.msi`, NSIS installer). See [desktop/README.md](../desktop/README.md).

Desktop mode (`akes serve --mode desktop`) stores user configuration and SQLite state in OS-standard user directories (`~/Library/Application Support/AKES` on macOS, `$XDG_CONFIG_HOME/akes` + `$XDG_DATA_HOME/akes` on Linux, `%APPDATA%\AKES` + `%LOCALAPPDATA%\AKES` on Windows), integrates OS Keychain / Secret Service / Windows DPAPI vault wrapping with automatic legacy `.akes.master.key` migration and `AKES_MASTER_KEY` recovery, and uses a per-launch loopback-only `AKES_DESKTOP_HANDOFF_TOKEN` for zero-password local session startup. Server upgrades run an automatic `VACUUM INTO` pre-migration snapshot in `<db_dir>/backups/` before applying pending SQLite migrations.

## Windows Isolation & Hybrid Mode

- **Windows Sandbox (`ADR-028`):** Docker Desktop (`docker`) is the required isolation backend for `code_execute` and sandboxed CLI runs on Windows (`sandbox.required: true` stays enforced; missing/stopped Docker fails closed).
- **Hybrid Mode Client Bridge (`ADR-029`):** Desktop users can pair with a remote AKES server (`POST /api/client/bridges`) and run `akes bridge --server https://... --root work=/path --allow-cmd git --enable-fs-read ...` (with `AKES_BRIDGE_TOKEN` in env, or managed automatically by the Tauri shell) while keeping all local capabilities disabled by default and gated by local `os.Root` confinement and interactive user confirmation.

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

## Updating an Existing Installation

1. Confirm the service unit, executable path, architecture, and active health endpoint on the target host.
2. Build for the target platform with `CGO_ENABLED=0` and stage the new binary beside the installed executable. Preserve the service account and executable permissions.
3. Create and verify a SQLite backup with the currently installed binary before replacing it. Preserve the configuration, attachments, artifacts, repositories, and other data directories.
4. Stop the service, keep the current executable as a rollback copy, atomically move the staged binary into place, and start the service.
5. Confirm the service is active and `/healthz` reports healthy. If startup or health verification fails, stop the service and restore the previous executable.

Database migrations may not be reversible by restoring only the executable. Keep the pre-update database backup until the new build and migrated database have been verified.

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
