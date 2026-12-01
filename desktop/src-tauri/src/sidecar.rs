use serde::Deserialize;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};
use tauri::{AppHandle, Emitter};
use tauri_plugin_shell::process::{CommandChild, CommandEvent};
use tauri_plugin_shell::ShellExt;

#[derive(Debug, Clone, Deserialize)]
pub struct ReadyEvent {
    pub event: String,
    #[allow(dead_code)]
    pub listen_addr: String,
    pub url: String,
    pub pid: u32,
    pub version: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum SidecarStatus {
    Starting,
    Running,
    Stopped,
    Failed(String),
}

pub struct SidecarInner {
    pub status: SidecarStatus,
    pub local_url: Option<String>,
    pub pid: Option<u32>,
    pub version: Option<String>,
    pub child: Option<CommandChild>,
}

impl Default for SidecarInner {
    fn default() -> Self {
        Self {
            status: SidecarStatus::Stopped,
            local_url: None,
            pid: None,
            version: None,
            child: None,
        }
    }
}

#[derive(Clone, Default)]
pub struct SidecarManager {
    pub inner: Arc<Mutex<SidecarInner>>,
}

pub fn parse_ready_line(line: &str) -> Option<ReadyEvent> {
    let trimmed = line.trim();
    if !trimmed.starts_with('{') {
        return None;
    }
    let parsed: ReadyEvent = serde_json::from_str(trimmed).ok()?;
    if parsed.event == "listening" && !parsed.url.is_empty() {
        Some(parsed)
    } else {
        None
    }
}

impl SidecarManager {
    pub fn start(&self, app: &AppHandle) -> Result<(), String> {
        {
            let guard = self.inner.lock().map_err(|_| "sidecar lock poisoned".to_string())?;
            if matches!(guard.status, SidecarStatus::Running | SidecarStatus::Starting) && guard.child.is_some() {
                return Ok(());
            }
        }

        let cmd = app
            .shell()
            .sidecar("akes-core")
            .map_err(|e| format!("locate akes-core sidecar: {e}"))?
            .args([
                "serve",
                "--mode",
                "desktop",
                "--listen",
                "127.0.0.1:0",
                "--ready-json",
                "--shutdown-on-stdin-eof",
            ]);

        let (mut rx, child) = cmd
            .spawn()
            .map_err(|e| format!("spawn akes-core sidecar: {e}"))?;

        let child_pid = child.pid();
        {
            let mut guard = self.inner.lock().map_err(|_| "sidecar lock poisoned".to_string())?;
            guard.status = SidecarStatus::Starting;
            guard.local_url = None;
            guard.pid = Some(child_pid);
            guard.child = Some(child);
        }

        let mgr = self.clone();
        let app_handle = app.clone();
        tauri::async_runtime::spawn(async move {
            while let Some(ev) = rx.recv().await {
                match ev {
                    CommandEvent::Stdout(bytes) => {
                        let text = String::from_utf8_lossy(&bytes);
                        for line in text.lines() {
                            if let Some(ready) = parse_ready_line(line) {
                                if let Ok(mut guard) = mgr.inner.lock() {
                                    guard.status = SidecarStatus::Running;
                                    guard.local_url = Some(ready.url.clone());
                                    guard.pid = Some(ready.pid);
                                    guard.version = Some(ready.version.clone());
                                }
                                let _ = app_handle.emit("akes-core-ready", ready.url.clone());
                            }
                        }
                    }
                    CommandEvent::Stderr(bytes) => {
                        let line = String::from_utf8_lossy(&bytes);
                        eprint!("[akes-core] {line}");
                    }
                    CommandEvent::Error(err) => {
                        if let Ok(mut guard) = mgr.inner.lock() {
                            guard.status = SidecarStatus::Failed(err.clone());
                            guard.child = None;
                        }
                        let _ = app_handle.emit("akes-core-error", err);
                    }
                    CommandEvent::Terminated(payload) => {
                        if let Ok(mut guard) = mgr.inner.lock() {
                            if !matches!(guard.status, SidecarStatus::Stopped) {
                                let msg = format!("akes-core exited (code={:?}, signal={:?})", payload.code, payload.signal);
                                guard.status = if payload.code == Some(0) {
                                    SidecarStatus::Stopped
                                } else {
                                    SidecarStatus::Failed(msg)
                                };
                            }
                            guard.local_url = None;
                            guard.child = None;
                        }
                        break;
                    }
                    _ => {}
                }
            }
        });

        Ok(())
    }

    pub fn shutdown(&self) {
        // Dropping CommandChild closes the child's stdin pipe, triggering
        // `--shutdown-on-stdin-eof` graceful shutdown + SQLite WAL checkpoint in AKES Core.
        let child_opt = {
            if let Ok(mut guard) = self.inner.lock() {
                guard.status = SidecarStatus::Stopped;
                guard.local_url = None;
                guard.child.take()
            } else {
                None
            }
        };

        if let Some(child) = child_opt {
            drop(child);
            // Wait briefly for the async monitor loop to observe Terminated if still running.
            let deadline = Instant::now() + Duration::from_secs(3);
            while Instant::now() < deadline {
                if let Ok(guard) = self.inner.lock() {
                    if guard.pid.is_none() || matches!(guard.status, SidecarStatus::Stopped | SidecarStatus::Failed(_)) {
                        break;
                    }
                }
                std::thread::sleep(Duration::from_millis(50));
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_valid_ready_json_and_ignores_logs() {
        assert!(parse_ready_line("2026-12-02 INFO starting").is_none());
        let ev = parse_ready_line(
            r#"{"event":"listening","listen_addr":"127.0.0.1:54321","url":"http://127.0.0.1:54321","pid":4242,"version":"0.4.1"}"#,
        )
        .expect("should parse ready event");
        assert_eq!(ev.url, "http://127.0.0.1:54321");
        assert_eq!(ev.pid, 4242);
    }
}
