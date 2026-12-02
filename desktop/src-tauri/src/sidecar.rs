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
    pub handoff_token: Option<String>,
    pub last_stderr: Option<String>,
    pub pid: Option<u32>,
    pub version: Option<String>,
    pub child: Option<CommandChild>,
}

impl Default for SidecarInner {
    fn default() -> Self {
        Self {
            status: SidecarStatus::Stopped,
            local_url: None,
            handoff_token: None,
            last_stderr: None,
            pid: None,
            version: None,
            child: None,
        }
    }
}

fn fill_csprng(buf: &mut [u8]) -> Result<(), String> {
    #[cfg(unix)]
    {
        use std::io::Read;
        let mut f = std::fs::File::open("/dev/urandom")
            .map_err(|e| format!("open /dev/urandom: {e}"))?;
        f.read_exact(buf)
            .map_err(|e| format!("read /dev/urandom: {e}"))?;
        return Ok(());
    }
    #[cfg(windows)]
    {
        const BCRYPT_USE_SYSTEM_PREFERRED_RNG: u32 = 0x00000002;
        #[link(name = "bcrypt")]
        extern "system" {
            fn BCryptGenRandom(
                hAlgorithm: *mut core::ffi::c_void,
                pbBuffer: *mut u8,
                cbBuffer: u32,
                dwFlags: u32,
            ) -> i32;
        }
        let status = unsafe {
            BCryptGenRandom(
                core::ptr::null_mut(),
                buf.as_mut_ptr(),
                buf.len() as u32,
                BCRYPT_USE_SYSTEM_PREFERRED_RNG,
            )
        };
        if status != 0 {
            return Err(format!("BCryptGenRandom failed: status=0x{status:x}"));
        }
        return Ok(());
    }
}

pub fn generate_handoff_token() -> Result<String, String> {
    let mut bytes = [0u8; 32];
    fill_csprng(&mut bytes)?;
    let mut out = String::with_capacity(64);
    for b in bytes {
        use std::fmt::Write as _;
        let _ = write!(&mut out, "{b:02x}");
    }
    Ok(out)
}

fn is_loopback_base_url(raw: &str) -> bool {
    if let Ok(parsed) = url::Url::parse(raw) {
        if parsed.scheme() != "http" {
            return false;
        }
        if let Some(host) = parsed.host_str() {
            let h = host.to_ascii_lowercase();
            return h == "127.0.0.1" || h == "localhost" || h == "::1" || h == "[::1]";
        }
    }
    false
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

        let handoff_token = generate_handoff_token()?;

        let cmd = app
            .shell()
            .sidecar("akes-core")
            .map_err(|e| format!("locate akes-core sidecar: {e}"))?
            .env("AKES_DESKTOP_HANDOFF_TOKEN", &handoff_token)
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
            guard.handoff_token = Some(handoff_token);
            guard.last_stderr = None;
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
                        let trimmed = line.trim();
                        if !trimmed.is_empty() {
                            if let Ok(mut guard) = mgr.inner.lock() {
                                let truncated: String = trimmed.chars().take(280).collect();
                                guard.last_stderr = Some(truncated);
                            }
                        }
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
                                let stderr_note = guard
                                    .last_stderr
                                    .as_deref()
                                    .map(|s| format!(": {s}"))
                                    .unwrap_or_default();
                                let msg = format!(
                                    "akes-core exited (code={:?}, signal={:?}){stderr_note}",
                                    payload.code, payload.signal
                                );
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

    pub fn take_local_navigation_url(&self, lang: Option<&str>) -> Result<(String, String), String> {
        let mut guard = self
            .inner
            .lock()
            .map_err(|_| "sidecar lock poisoned".to_string())?;
        let base = guard
            .local_url
            .clone()
            .ok_or_else(|| "Local AKES Core is still starting".to_string())?;
        if !is_loopback_base_url(&base) {
            guard.handoff_token = None;
            return Err("Refusing local desktop handoff to non-loopback URL".to_string());
        }
        let clean_base = base.trim_end_matches('/').to_string();
        if let Some(tok) = guard.handoff_token.take() {
            let lang_q = match lang.map(|s| s.trim().to_ascii_lowercase()).as_deref() {
                Some("en") => "&lang=en",
                Some("ru") => "&lang=ru",
                _ => "",
            };
            let handoff_url = format!("{clean_base}/auth/desktop-handoff?token={tok}{lang_q}");
            return Ok((clean_base, handoff_url));
        }
        Ok((clean_base.clone(), clean_base))
    }

    pub fn shutdown(&self) {
        // Dropping CommandChild closes the child's stdin pipe, triggering
        // `--shutdown-on-stdin-eof` graceful shutdown + SQLite WAL checkpoint in AKES Core.
        let child_opt = {
            if let Ok(mut guard) = self.inner.lock() {
                guard.status = SidecarStatus::Stopped;
                guard.local_url = None;
                guard.handoff_token = None;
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

    #[test]
    fn generates_high_entropy_token_and_enforces_single_use_loopback_handoff() {
        let tok = generate_handoff_token().expect("generate token");
        assert_eq!(tok.len(), 64);
        assert!(tok.chars().all(|c| c.is_ascii_hexdigit()));

        let mgr = SidecarManager::default();
        {
            let mut guard = mgr.inner.lock().unwrap();
            guard.local_url = Some("http://127.0.0.1:54321".to_string());
            guard.handoff_token = Some(tok.clone());
        }

        let (base1, nav1) = mgr.take_local_navigation_url(Some("en")).expect("first navigation");
        assert_eq!(base1, "http://127.0.0.1:54321");
        assert_eq!(
            nav1,
            format!("http://127.0.0.1:54321/auth/desktop-handoff?token={tok}&lang=en")
        );

        let (base2, nav2) = mgr.take_local_navigation_url(None).expect("second navigation");
        assert_eq!(base2, "http://127.0.0.1:54321");
        assert_eq!(nav2, "http://127.0.0.1:54321");

        // Never allow handoff token delivery to a non-loopback URL.
        {
            let mut guard = mgr.inner.lock().unwrap();
            guard.local_url = Some("https://remote.example.com".to_string());
            guard.handoff_token = Some(tok);
        }
        assert!(mgr.take_local_navigation_url(None).is_err());
    }
}
