use crate::profiles::ServerProfile;
use serde::Deserialize;
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};
use tauri::{AppHandle, Emitter};
use tauri_plugin_dialog::{DialogExt, MessageDialogButtons, MessageDialogKind};
use tauri_plugin_shell::process::{CommandChild, CommandEvent};
use tauri_plugin_shell::ShellExt;

#[derive(Debug, Clone, Deserialize)]
struct BridgeEvent {
    event: String,
    id: Option<String>,
    operation: Option<String>,
    root_alias: Option<String>,
    rel_path: Option<String>,
    command: Option<String>,
    args: Option<Vec<String>>,
    cwd_alias: Option<String>,
    reason: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum BridgeStatus {
    Disconnected,
    Connecting,
    Connected,
    Failed(String),
}

pub struct BridgeInner {
    pub status: BridgeStatus,
    pub profile_id: Option<String>,
    pub child: Option<Arc<Mutex<Option<CommandChild>>>>,
}

impl Default for BridgeInner {
    fn default() -> Self {
        Self {
            status: BridgeStatus::Disconnected,
            profile_id: None,
            child: None,
        }
    }
}

#[derive(Clone, Default)]
pub struct BridgeManager {
    pub inner: Arc<Mutex<BridgeInner>>,
}

pub fn token_file_path(config_dir: &Path, profile_id: &str) -> PathBuf {
    let safe_id: String = profile_id
        .chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || c == '-' || c == '_' {
                c
            } else {
                '_'
            }
        })
        .collect();
    config_dir.join("bridge-tokens").join(format!("{safe_id}.token"))
}

pub fn save_bridge_token(config_dir: &Path, profile_id: &str, token: &str) -> Result<(), String> {
    let clean = token.trim();
    let path = token_file_path(config_dir, profile_id);
    if clean.is_empty() {
        let _ = fs::remove_file(&path);
        return Ok(());
    }
    if let Some(parent) = path.parent() {
        fs::create_dir_all(parent).map_err(|e| format!("create token dir: {e}"))?;
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let _ = fs::set_permissions(parent, fs::Permissions::from_mode(0o700));
        }
    }
    let tmp = path.with_extension("token.tmp");
    fs::write(&tmp, clean).map_err(|e| format!("write bridge token: {e}"))?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = fs::set_permissions(&tmp, fs::Permissions::from_mode(0o600));
    }
    fs::rename(&tmp, &path).map_err(|e| format!("commit bridge token: {e}"))?;
    Ok(())
}

pub fn load_bridge_token(config_dir: &Path, profile_id: &str) -> Option<String> {
    let path = token_file_path(config_dir, profile_id);
    fs::read_to_string(path)
        .ok()
        .map(|s| s.trim().to_string())
        .filter(|s| !s.is_empty())
}

pub fn build_bridge_args(profile: &ServerProfile) -> Vec<String> {
    let mut args = vec![
        "bridge".to_string(),
        "--confirm-stdio-json".to_string(),
        "--server".to_string(),
        profile.url.clone(),
        "--name".to_string(),
        profile.name.clone(),
    ];
    if profile.bridge.fs_read {
        args.push("--enable-fs-read".to_string());
    }
    if profile.bridge.fs_write {
        args.push("--enable-fs-write".to_string());
    }
    if profile.bridge.cli_exec {
        args.push("--enable-cli-exec".to_string());
    }
    for root in &profile.bridge.roots {
        let a = root.alias.trim();
        let p = root.path.trim();
        if !a.is_empty() && !p.is_empty() {
            args.push("--root".to_string());
            args.push(format!("{a}={p}"));
        }
    }
    for cmd in &profile.bridge.allowed_commands {
        let c = cmd.trim();
        if !c.is_empty() {
            args.push("--allow-cmd".to_string());
            args.push(c.to_string());
        }
    }
    args
}

impl BridgeManager {
    pub fn status_snapshot(&self) -> (String, Option<String>, Option<String>) {
        if let Ok(guard) = self.inner.lock() {
            let pid = guard.profile_id.clone();
            match &guard.status {
                BridgeStatus::Disconnected => ("disconnected".to_string(), pid, None),
                BridgeStatus::Connecting => ("connecting".to_string(), pid, None),
                BridgeStatus::Connected => ("connected".to_string(), pid, None),
                BridgeStatus::Failed(msg) => ("failed".to_string(), pid, Some(msg.clone())),
            }
        } else {
            ("disconnected".to_string(), None, None)
        }
    }

    pub fn start_for_profile(
        &self,
        app: &AppHandle,
        profile: &ServerProfile,
        token: &str,
    ) -> Result<(), String> {
        if profile.kind != "remote" {
            return Err("Hybrid bridge only connects remote server profiles".to_string());
        }
        if !profile.bridge.enabled {
            return Err("Hybrid bridge is disabled for this server profile".to_string());
        }
        if token.trim().is_empty() {
            return Err("Bridge pairing token is not configured for this profile".to_string());
        }

        self.stop();

        let args = build_bridge_args(profile);
        let cmd = app
            .shell()
            .sidecar("akes-core")
            .map_err(|e| format!("locate akes-core sidecar: {e}"))?
            .env("AKES_BRIDGE_TOKEN", token.trim())
            .args(args);

        let (mut rx, child) = cmd
            .spawn()
            .map_err(|e| format!("spawn akes-core bridge: {e}"))?;

        let shared_child = Arc::new(Mutex::new(Some(child)));
        {
            let mut guard = self.inner.lock().map_err(|_| "bridge lock poisoned".to_string())?;
            guard.status = BridgeStatus::Connecting;
            guard.profile_id = Some(profile.id.clone());
            guard.child = Some(shared_child.clone());
        }

        let mgr = self.clone();
        let app_handle = app.clone();
        let profile_name = profile.name.clone();
        tauri::async_runtime::spawn(async move {
            while let Some(ev) = rx.recv().await {
                match ev {
                    CommandEvent::Stdout(bytes) => {
                        let text = String::from_utf8_lossy(&bytes);
                        for line in text.lines() {
                            let trimmed = line.trim();
                            if !trimmed.starts_with('{') {
                                continue;
                            }
                            if let Ok(bev) = serde_json::from_str::<BridgeEvent>(trimmed) {
                                match bev.event.as_str() {
                                    "bridge_connecting" => {
                                        if let Ok(mut guard) = mgr.inner.lock() {
                                            guard.status = BridgeStatus::Connected;
                                        }
                                        let _ = app_handle.emit("akes-bridge-status", "connected");
                                    }
                                    "confirm_request" => {
                                        let Some(req_id) = bev.id else { continue };
                                        let op = bev.operation.unwrap_or_else(|| "unknown".into());
                                        let detail = format!(
                                            "Remote server \"{profile_name}\" requests local permission:\n\nOperation: {op}\nRoot: {}\nPath: {}\nCommand: {} {}\nReason: {}\n\nApprove this local action?",
                                            bev.root_alias.or(bev.cwd_alias).unwrap_or_else(|| "-".into()),
                                            bev.rel_path.unwrap_or_else(|| "-".into()),
                                            bev.command.unwrap_or_default(),
                                            bev.args.unwrap_or_default().join(" "),
                                            bev.reason.unwrap_or_else(|| "No reason provided".into()),
                                        );
                                        let dlg_app = app_handle.clone();
                                        let approved = tauri::async_runtime::spawn_blocking(move || {
                                            dlg_app
                                                .dialog()
                                                .message(detail)
                                                .title("AKES Hybrid Confirmation Gate")
                                                .kind(MessageDialogKind::Warning)
                                                .buttons(MessageDialogButtons::OkCancelCustom(
                                                    "Approve".to_string(),
                                                    "Deny".to_string(),
                                                ))
                                                .blocking_show()
                                        })
                                        .await
                                        .unwrap_or(false);

                                        let ack = serde_json::json!({
                                            "id": req_id,
                                            "approved": approved,
                                        })
                                        .to_string()
                                            + "\n";
                                        if let Ok(mut cguard) = shared_child.lock() {
                                            if let Some(ch) = cguard.as_mut() {
                                                let _ = ch.write(ack.as_bytes());
                                            }
                                        }
                                    }
                                    _ => {}
                                }
                            }
                        }
                    }
                    CommandEvent::Stderr(bytes) => {
                        let line = String::from_utf8_lossy(&bytes);
                        eprint!("[akes-bridge] {line}");
                    }
                    CommandEvent::Error(err) => {
                        if let Ok(mut guard) = mgr.inner.lock() {
                            guard.status = BridgeStatus::Failed(err.clone());
                            guard.child = None;
                        }
                        let _ = app_handle.emit("akes-bridge-status", "failed");
                    }
                    CommandEvent::Terminated(payload) => {
                        if let Ok(mut guard) = mgr.inner.lock() {
                            if !matches!(guard.status, BridgeStatus::Disconnected) {
                                guard.status = if payload.code == Some(0) {
                                    BridgeStatus::Disconnected
                                } else {
                                    BridgeStatus::Failed(format!(
                                        "bridge exited (code={:?}, signal={:?})",
                                        payload.code, payload.signal
                                    ))
                                };
                            }
                            guard.child = None;
                        }
                        let _ = app_handle.emit("akes-bridge-status", "disconnected");
                        break;
                    }
                    _ => {}
                }
            }
        });

        Ok(())
    }

    pub fn stop(&self) {
        let holder = if let Ok(mut guard) = self.inner.lock() {
            guard.status = BridgeStatus::Disconnected;
            guard.profile_id = None;
            guard.child.take()
        } else {
            None
        };
        if let Some(shared) = holder {
            if let Ok(mut cguard) = shared.lock() {
                if let Some(child) = cguard.take() {
                    let _ = child.kill();
                }
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::profiles::{BridgeRoot, HybridBridgeConfig};

    #[test]
    fn build_bridge_args_keeps_disabled_capabilities_off_by_default() {
        let p = ServerProfile {
            id: "srv-1".into(),
            name: "Remote Box".into(),
            kind: "remote".into(),
            url: "https://akes.example.com".into(),
            bridge: HybridBridgeConfig::default(),
        };
        let args = build_bridge_args(&p);
        assert!(!args.iter().any(|a| a.starts_with("--enable-")));
        assert!(args.contains(&"--confirm-stdio-json".to_string()));
    }

    #[test]
    fn build_bridge_args_emits_explicit_flags_roots_and_commands() {
        let p = ServerProfile {
            id: "srv-1".into(),
            name: "Remote Box".into(),
            kind: "remote".into(),
            url: "https://akes.example.com".into(),
            bridge: HybridBridgeConfig {
                enabled: true,
                fs_read: true,
                fs_write: false,
                cli_exec: true,
                roots: vec![BridgeRoot {
                    alias: "work".into(),
                    path: "/Users/dev/project".into(),
                }],
                allowed_commands: vec!["git".into()],
                token_configured: true,
            },
        };
        let args = build_bridge_args(&p);
        assert!(args.contains(&"--enable-fs-read".to_string()));
        assert!(!args.contains(&"--enable-fs-write".to_string()));
        assert!(args.contains(&"--enable-cli-exec".to_string()));
        assert!(args.contains(&"work=/Users/dev/project".to_string()));
        assert!(args.contains(&"git".to_string()));
    }
}
