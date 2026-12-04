# AKES Desktop (Tauri 2 Shell)

AKES Desktop wraps the single `CGO_ENABLED=0` Go `akes` Core binary as a managed `externalBin` sidecar inside a native Tauri 2 application for macOS (`arm64`, `amd64`), Linux (`amd64`, `arm64`), and Windows (`amd64`).

## Prerequisites

- Go `1.26+` (`CGO_ENABLED=0`)
- Rust `1.77+` (`cargo`, `rustc`)
- Tauri CLI (`cargo install tauri-cli` or `npx @tauri-apps/cli@2`)
- **Linux only:** `libwebkit2gtk-4.1-dev`, `libappindicator3-dev`, `librsvg2-dev`, `patchelf`

## Local Build & Test

1. Build the sidecar binary for your host triple:
   - macOS / Linux:
     ```bash
     ./desktop/scripts/prepare-sidecar.sh
     ```
   - Windows (PowerShell):
     ```powershell
     .\desktop\scripts\prepare-sidecar.ps1
     ```
2. Run Rust unit tests & build:
   ```bash
   cd desktop/src-tauri && cargo test && cargo build
   ```
3. Build OS installer bundle (`.dmg`, `.deb`/`.rpm`/`.AppImage`, `.msi`/NSIS):
   ```bash
   cd desktop && cargo tauri build
   ```

## Architecture Notes

- **macOS window lifecycle:** Closing the main window hides it instead of quitting AKES, leaving the app running in the Dock/menu bar; selecting the Dock icon restores and focuses the window. Use **Quit AKES** from the app/tray menu (or `Cmd+Q`) to stop the bridge and local Core explicitly. Windows/Linux retain their normal close behavior.
- **Update boundaries:** `AKES Desktop App Updates...` from the tray or app menu opens the existing launcher window and updates only the desktop `.app`; it never opens a second updater dialog/window. Desktop update status, auto-update preference, progress, and errors live in the launcher. AKES Core server updates remain in the connected server's web Settings → Updates and replace only that server binary. Desktop app menu and tray handlers use disjoint menu IDs to prevent duplicate dispatch. macOS swap failures are shown after shutdown and preserve/restore the previous bundle where possible.
- **Sidecar lifecycle:** Launches `akes-core serve --mode desktop --listen 127.0.0.1:0 --ready-json --shutdown-on-stdin-eof` with a per-launch `AKES_DESKTOP_HANDOFF_TOKEN` passed exclusively to the local sidecar environment (never to remote profiles). Dropping the stdin handle on app quit triggers graceful HTTP shutdown and SQLite WAL checkpointing.
- **Hybrid Mode bridge:** Remote server profiles keep all local capabilities (`fs.read`, `fs.write`, `cli.exec`) disabled by default. When explicitly enabled per profile with folder roots, allowed commands, and a pairing token (`akes_br_...`), Tauri supervises `akes-core bridge --confirm-stdio-json` and displays a native OS Confirmation Gate dialog before any remote file write or CLI execution.
- **OS data directories:** `--mode desktop` stores config and SQLite data in OS-standard user directories (`~/Library/Application Support/AKES`, `$XDG_DATA_HOME/akes`, `%LOCALAPPDATA%\AKES`).
- **Security isolation:** Tauri capabilities in `src-tauri/capabilities/default.json` are restricted to the local launcher window (`tauri://localhost`); remote AKES servers never receive direct Tauri shell/filesystem IPC access.
