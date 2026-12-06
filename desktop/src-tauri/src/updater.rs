use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Mutex;
use std::thread;
use std::time::Duration;

use serde::{Deserialize, Serialize};
use tauri::{AppHandle, Emitter, Manager};
use tauri_plugin_notification::NotificationExt;

use crate::profiles::load_profiles;
use crate::AppState;

const GITHUB_LATEST_URL: &str = "https://api.github.com/repos/AVP-Dev/akes/releases/latest";

#[derive(Debug, Clone, Serialize)]
pub struct DesktopUpdateStatus {
    pub current_version: String,
    pub latest_version: String,
    pub update_available: bool,
    pub asset_available: bool,
    pub asset_name: String,
    pub release_url: String,
    pub can_self_update: bool,
    pub auto_update: bool,
    pub installing: bool,
    pub error: Option<String>,
    pub status_note: String,
}

#[derive(Debug, Deserialize)]
struct GitHubRelease {
    tag_name: String,
    #[serde(default)]
    html_url: String,
    #[serde(default)]
    assets: Vec<GitHubAsset>,
}

#[derive(Debug, Deserialize)]
struct GitHubAsset {
    name: String,
    browser_download_url: String,
}

struct ResolvedRelease {
    status: DesktopUpdateStatus,
    tar_url: Option<String>,
    sums_url: Option<String>,
    app_bundle: Option<PathBuf>,
}

static NOTIFIED_VERSION: Mutex<Option<String>> = Mutex::new(None);
static UPDATE_IN_PROGRESS: AtomicBool = AtomicBool::new(false);
static FAILED_VERSION: Mutex<Option<String>> = Mutex::new(None);
static ATTEMPTED_VERSION: Mutex<Option<String>> = Mutex::new(None);

fn update_attempt_marker_path() -> PathBuf {
    std::env::temp_dir().join("akes-desktop-update-attempt.json")
}

fn mark_update_attempt(version: &str) {
    let payload = serde_json::json!({"version": version, "ts_unix": std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_secs()).unwrap_or(0)});
    let _ = fs::write(update_attempt_marker_path(), payload.to_string());
    *ATTEMPTED_VERSION.lock().unwrap() = Some(version.to_string());
}

fn attempted_update_recently(version: &str, max_age_secs: u64) -> bool {
    if ATTEMPTED_VERSION.lock().unwrap().as_deref() == Some(version) {
        return true;
    }
    let path = update_attempt_marker_path();
    let Ok(raw) = fs::read_to_string(path) else { return false; };
    let Ok(v) = serde_json::from_str::<serde_json::Value>(&raw) else { return false; };
    let Some(ver) = v.get("version").and_then(|x| x.as_str()) else { return false; };
    if ver != version { return false; }
    let now = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_secs()).unwrap_or(0);
    let ts = v.get("ts_unix").and_then(|x| x.as_u64()).unwrap_or(0);
    now.saturating_sub(ts) <= max_age_secs
}

fn clear_update_attempt_marker() {
    let _ = fs::remove_file(update_attempt_marker_path());
    *ATTEMPTED_VERSION.lock().unwrap() = None;
}

pub fn desktop_asset_name() -> Option<&'static str> {
    if cfg!(all(target_os = "macos", target_arch = "aarch64")) {
        Some("akes-desktop-darwin-arm64.tar.gz")
    } else if cfg!(all(target_os = "macos", target_arch = "x86_64")) {
        Some("akes-desktop-darwin-amd64.tar.gz")
    } else {
        None
    }
}

pub fn parse_semver(raw: &str) -> Option<(u64, u64, u64)> {
    let trimmed = raw.trim().trim_start_matches('v');
    let core = trimmed.split(['-', '+']).next()?.trim();
    let mut parts = core.split('.');
    let major = parts.next()?.parse::<u64>().ok()?;
    let minor = parts.next().unwrap_or("0").parse::<u64>().ok()?;
    let patch = parts.next().unwrap_or("0").parse::<u64>().ok()?;
    if parts.next().is_some() {
        return None;
    }
    Some((major, minor, patch))
}

pub fn is_newer_version(latest: &str, current: &str) -> bool {
    match (parse_semver(latest), parse_semver(current)) {
        (Some(l), Some(c)) => l > c,
        _ => false,
    }
}

pub fn extract_checksum_for_asset(sums_text: &str, asset_name: &str) -> Option<String> {
    for line in sums_text.lines() {
        let trimmed = line.trim();
        if trimmed.is_empty() || trimmed.starts_with('#') {
            continue;
        }
        let mut parts = trimmed.split_whitespace();
        let digest = parts.next()?;
        let file = parts.next().map(|s| s.trim_start_matches('*'))?;
        let base = Path::new(file)
            .file_name()
            .and_then(|n| n.to_str())
            .unwrap_or(file);
        if base == asset_name && digest.len() == 64 && digest.chars().all(|c| c.is_ascii_hexdigit())
        {
            return Some(digest.to_ascii_lowercase());
        }
    }
    None
}

pub fn resolve_app_bundle_root(exe_path: &Path) -> Option<PathBuf> {
    let macos_dir = exe_path.parent()?;
    if macos_dir.file_name().and_then(|n| n.to_str()) != Some("MacOS") {
        return None;
    }
    let contents_dir = macos_dir.parent()?;
    if contents_dir.file_name().and_then(|n| n.to_str()) != Some("Contents") {
        return None;
    }
    let app_dir = contents_dir.parent()?;
    if app_dir.extension().and_then(|e| e.to_str()) == Some("app") {
        Some(app_dir.to_path_buf())
    } else {
        None
    }
}

fn resolve_desktop_release(app: &AppHandle) -> ResolvedRelease {
    let current_ver = env!("CARGO_PKG_VERSION").to_string();
    let auto_update = {
        let st = app.state::<AppState>();
        load_profiles(&st.profiles_path).desktop_auto_update
    };
    let asset_opt = desktop_asset_name();
    let asset_name = asset_opt.unwrap_or("unsupported").to_string();
    let app_bundle = std::env::current_exe()
        .ok()
        .and_then(|exe| resolve_app_bundle_root(&exe));

    let base_err = |msg: String| ResolvedRelease {
        status: DesktopUpdateStatus {
            current_version: current_ver.clone(),
            latest_version: String::new(),
            update_available: false,
            asset_available: false,
            asset_name: asset_name.clone(),
            release_url: String::new(),
            can_self_update: false,
            auto_update,
            installing: false,
            error: Some(msg.clone()),
            status_note: msg,
        },
        tar_url: None,
        sums_url: None,
        app_bundle: app_bundle.clone(),
    };

    let rel_json = match curl_text(GITHUB_LATEST_URL) {
        Ok(body) => body,
        Err(err) => return base_err(format!("GitHub check failed: {err}")),
    };
    let release: GitHubRelease = match serde_json::from_str(&rel_json) {
        Ok(rel) => rel,
        Err(err) => return base_err(format!("Failed to parse GitHub release: {err}")),
    };

    let latest_version = release.tag_name.trim().trim_start_matches('v').to_string();
    let update_available = is_newer_version(&release.tag_name, &current_ver);
    let tar_url = asset_opt.and_then(|want| {
        release
            .assets
            .iter()
            .find(|a| a.name == want)
            .map(|a| a.browser_download_url.clone())
    });
    let sums_url = release
        .assets
        .iter()
        .find(|a| a.name == "akes-desktop-SHA256SUMS.txt")
        .or_else(|| release.assets.iter().find(|a| a.name == "SHA256SUMS.txt"))
        .map(|a| a.browser_download_url.clone());

    let asset_available = tar_url.is_some() && sums_url.is_some();
    let can_self_update = update_available && asset_available && app_bundle.is_some();

    let (error, status_note) = if !update_available {
        (None, format!("Up to date (v{current_ver})"))
    } else if asset_opt.is_none() {
        let msg = "Desktop self-update is not supported on this OS/architecture yet.".to_string();
        (Some(msg.clone()), msg)
    } else if !asset_available {
        let msg = format!(
            "Release v{latest_version} is available on GitHub, but package {asset_name} is missing from release assets."
        );
        (Some(msg.clone()), msg)
    } else if app_bundle.is_none() {
        let msg = format!(
            "Update v{latest_version} is available, but automatic replacement only works from an installed macOS .app bundle."
        );
        (None, msg)
    } else {
        (
            None,
            format!("AKES Desktop v{latest_version} is ready to install."),
        )
    };

    ResolvedRelease {
        status: DesktopUpdateStatus {
            current_version: current_ver,
            latest_version,
            update_available,
            asset_available,
            asset_name,
            release_url: release.html_url,
            can_self_update,
            auto_update,
            installing: false,
            error,
            status_note,
        },
        tar_url,
        sums_url,
        app_bundle,
    }
}

pub fn inspect_desktop_update(app: &AppHandle) -> DesktopUpdateStatus {
    let resolved = resolve_desktop_release(app);
    let _ = app.emit("akes-desktop-update-status", &resolved.status);
    resolved.status
}

pub fn spawn_background_updater(app: AppHandle) {
    if !cfg!(target_os = "macos") {
        return;
    }
    thread::spawn(move || {
        thread::sleep(Duration::from_secs(12));
        loop {
            let resolved = resolve_desktop_release(&app);
            let _ = app.emit("akes-desktop-update-status", &resolved.status);
            if resolved.status.update_available && resolved.status.can_self_update {
                let latest = resolved.status.latest_version.clone();
                let failed_same = FAILED_VERSION
                    .lock()
                    .unwrap()
                    .as_deref()
                    == Some(latest.as_str());
                let attempted_same = attempted_update_recently(&latest, 6 * 60 * 60);
                if attempted_same {
                    // Same target version was already installed/launched recently but
                    // the app version is still unchanged after restart: stop retry loop.
                    let msg = format!(
                        "Desktop update v{} was already applied but the app is still v{}. Automatic retries are paused; reinstall the desktop bundle manually.",
                        latest, resolved.status.current_version
                    );
                    eprintln!("akes-desktop updater: {msg}");
                    let mut failed = resolved.status.clone();
                    failed.error = Some(msg.clone());
                    failed.status_note = msg.clone();
                    *FAILED_VERSION.lock().unwrap() = Some(latest.clone());
                    let _ = app.emit("akes-desktop-update-status", &failed);
                } else if failed_same {
                    // Previous attempt for this exact version failed; avoid restart loop.
                } else if resolved.status.auto_update {
                    let mut installing = resolved.status.clone();
                    installing.installing = true;
                    installing.status_note = format!(
                        "Automatically installing AKES Desktop v{}…",
                        installing.latest_version
                    );
                    let _ = app.emit("akes-desktop-update-status", &installing);
                    mark_update_attempt(&latest);
                    if let Err(err) = apply_resolved_update(&app, &resolved, true) {
                        eprintln!("akes-desktop updater: {err}");
                        *FAILED_VERSION.lock().unwrap() = Some(latest.clone());
                        let mut failed = resolved.status.clone();
                        failed.error = Some(err.clone());
                        failed.status_note = format!("Desktop app update failed: {err}");
                        let _ = app.emit("akes-desktop-update-status", &failed);
                        let _ = app
                            .notification()
                            .builder()
                            .title("AKES Desktop Update Failed")
                            .body(err)
                            .show();
                    }
                } else {
                    let should_notify = {
                        let mut seen = NOTIFIED_VERSION.lock().unwrap();
                        if seen.as_deref() != Some(resolved.status.latest_version.as_str()) {
                            *seen = Some(resolved.status.latest_version.clone());
                            true
                        } else {
                            false
                        }
                    };
                    if should_notify {
                        let _ = app
                            .notification()
                            .builder()
                            .title("AKES Desktop Update Available")
                            .body(format!(
                                "Version v{} is available (installed: v{}). Open Servers → Check Desktop Update… to update.",
                                resolved.status.latest_version, resolved.status.current_version
                            ))
                            .show();
                    }
                }
            } else if !resolved.status.update_available {
                *FAILED_VERSION.lock().unwrap() = None;
                clear_update_attempt_marker();
            }
            thread::sleep(Duration::from_secs(15 * 60));
        }
    });
}

pub fn check_and_apply_update(app: &AppHandle, notify_on_apply: bool) -> Result<bool, String> {
    let resolved = resolve_desktop_release(app);
    if !resolved.status.update_available {
        clear_update_attempt_marker();
        return Ok(false);
    }
    if let Some(err) = resolved.status.error.clone() {
        return Err(err);
    }
    if !resolved.status.can_self_update {
        return Err(resolved.status.status_note.clone());
    }
    let latest = resolved.status.latest_version.clone();
    // Manual action: allow explicit retry, but clear stale marker first.
    clear_update_attempt_marker();
    *FAILED_VERSION.lock().unwrap() = None;
    mark_update_attempt(&latest);
    match apply_resolved_update(app, &resolved, notify_on_apply) {
        Ok(v) => Ok(v),
        Err(err) => {
            *FAILED_VERSION.lock().unwrap() = Some(latest);
            Err(err)
        }
    }
}

struct UpdateGuard;

impl UpdateGuard {
    fn acquire() -> Result<Self, String> {
        UPDATE_IN_PROGRESS
            .compare_exchange(false, true, Ordering::AcqRel, Ordering::Acquire)
            .map(|_| Self)
            .map_err(|_| "A desktop update is already in progress. Please wait.".to_string())
    }
}

impl Drop for UpdateGuard {
    fn drop(&mut self) {
        UPDATE_IN_PROGRESS.store(false, Ordering::Release);
    }
}

fn apply_resolved_update(
    app: &AppHandle,
    resolved: &ResolvedRelease,
    notify_on_apply: bool,
) -> Result<bool, String> {
    let _update_guard = UpdateGuard::acquire()?;
    let asset_name = resolved.status.asset_name.as_str();
    let app_bundle = resolved
        .app_bundle
        .as_ref()
        .ok_or_else(|| "not running from a macOS .app bundle; skipping self-update".to_string())?;
    let tar_url = resolved
        .tar_url
        .as_deref()
        .ok_or_else(|| format!("release missing desktop asset {asset_name}"))?;
    let sums_url = resolved
        .sums_url
        .as_deref()
        .ok_or_else(|| "release missing SHA256SUMS asset".to_string())?;

    let sums_body = curl_text(sums_url)?;
    let expected_sha = extract_checksum_for_asset(&sums_body, asset_name)
        .ok_or_else(|| format!("checksum for {asset_name} not found in release"))?;

    let staging = std::env::temp_dir().join(format!("akes-desktop-upd-{}", std::process::id()));
    let _ = fs::remove_dir_all(&staging);
    fs::create_dir_all(&staging).map_err(|e| format!("create staging dir: {e}"))?;

    let result = (|| -> Result<(), String> {
        let tar_path = staging.join(asset_name);
        curl_download(tar_url, &tar_path)?;

        let actual_sha = compute_sha256(&tar_path)?;
        if actual_sha != expected_sha {
            return Err(format!(
                "SHA-256 mismatch: expected {expected_sha}, got {actual_sha}"
            ));
        }

        let extract_dir = staging.join("extracted");
        fs::create_dir_all(&extract_dir).map_err(|e| format!("create extract dir: {e}"))?;
        let tar_status = Command::new("tar")
            .args([
                "-xzf",
                &tar_path.to_string_lossy(),
                "-C",
                &extract_dir.to_string_lossy(),
            ])
            .status()
            .map_err(|e| format!("run tar: {e}"))?;
        if !tar_status.success() {
            return Err(format!("tar extraction failed ({tar_status})"));
        }

        let new_app = find_extracted_app(&extract_dir)
            .ok_or_else(|| "AKES.app bundle not found in archive".to_string())?;
        if !new_app.join("Contents/MacOS/akes-desktop").exists()
            || !new_app.join("Contents/Info.plist").exists()
        {
            return Err("extracted bundle missing AKES.app executable or Info.plist".to_string());
        }

        let sign_status = Command::new("codesign")
            .args([
                "--force",
                "--deep",
                "--sign",
                "-",
                &new_app.to_string_lossy(),
            ])
            .status()
            .map_err(|e| format!("run codesign: {e}"))?;
        if !sign_status.success() {
            return Err(format!("codesign failed ({sign_status})"));
        }
        let verify_status = Command::new("codesign")
            .args(["--verify", "--deep", "--strict", &new_app.to_string_lossy()])
            .status()
            .map_err(|e| format!("run codesign verify: {e}"))?;
        if !verify_status.success() {
            return Err(format!("codesign verification failed ({verify_status})"));
        }

        if notify_on_apply {
            let _ = app
                .notification()
                .builder()
                .title("AKES Desktop")
                .body(format!(
                    "AKES Desktop v{} is ready; verifying and installing the update, then restarting.",
                    resolved.status.latest_version
                ))
                .show();
        }

        let st = app.state::<AppState>();
        st.bridge.stop();
        st.sidecar.shutdown();

        spawn_swap_and_relaunch(app_bundle, &new_app, &staging)?;
        app.exit(0);
        Ok(())
    })();

    if result.is_err() {
        let _ = fs::remove_dir_all(&staging);
    }
    result.map(|_| true)
}

fn curl_text(url: &str) -> Result<String, String> {
    let out = Command::new("curl")
        .args([
            "-fsSL",
            "--max-time",
            "20",
            "-H",
            concat!("User-Agent: AKES-Desktop/", env!("CARGO_PKG_VERSION")),
            url,
        ])
        .output()
        .map_err(|e| format!("curl text failed: {e}"))?;
    if !out.status.success() {
        return Err(format!(
            "curl HTTP error ({}): {}",
            out.status,
            String::from_utf8_lossy(&out.stderr).trim()
        ));
    }
    String::from_utf8(out.stdout).map_err(|e| format!("utf8 response: {e}"))
}

fn curl_download(url: &str, dest: &Path) -> Result<(), String> {
    let status = Command::new("curl")
        .args([
            "-fsSL",
            "--max-time",
            "120",
            "-H",
            concat!("User-Agent: AKES-Desktop/", env!("CARGO_PKG_VERSION")),
            "-o",
            &dest.to_string_lossy(),
            url,
        ])
        .status()
        .map_err(|e| format!("curl download failed: {e}"))?;
    if !status.success() {
        return Err(format!("curl download exited with {status}"));
    }
    Ok(())
}

fn compute_sha256(path: &Path) -> Result<String, String> {
    let out = Command::new("shasum")
        .args(["-a", "256", &path.to_string_lossy()])
        .output()
        .map_err(|e| format!("run shasum: {e}"))?;
    if !out.status.success() {
        return Err(format!("shasum failed ({})", out.status));
    }
    let stdout = String::from_utf8_lossy(&out.stdout);
    stdout
        .split_whitespace()
        .next()
        .filter(|s| s.len() == 64)
        .map(|s| s.to_ascii_lowercase())
        .ok_or_else(|| "unexpected shasum output".to_string())
}

fn find_extracted_app(dir: &Path) -> Option<PathBuf> {
    let candidate = dir.join("AKES.app");
    if candidate.is_dir() {
        return Some(candidate);
    }
    let entries = fs::read_dir(dir).ok()?;
    for entry in entries.flatten() {
        let path = entry.path();
        if path.is_dir() && path.extension().and_then(|e| e.to_str()) == Some("app") {
            return Some(path);
        }
    }
    None
}

fn spawn_swap_and_relaunch(
    target_app: &Path,
    new_app: &Path,
    staging: &Path,
) -> Result<(), String> {
    let pid = std::process::id().to_string();
    let backup = target_app.with_extension("app.bak");
    let script = r#"
pid="$1"
target="$2"
new_app="$3"
backup="$4"
staging="$5"
log="$staging/desktop-update.log"
exec >>"$log" 2>&1
fail() {
  message="$1 (details: $log)"
  echo "$message"
  /usr/bin/osascript - "$message" <<'APPLESCRIPT' >/dev/null 2>&1 || true
on run argv
  display dialog (item 1 of argv) with title "AKES Desktop Update Failed" buttons {"OK"} default button "OK" with icon stop
end run
APPLESCRIPT
  exit 1
}
restore_previous() {
  if [ -d "$backup" ]; then
    mv "$backup" "$target" || fail "Could not restore the previous app. Its backup is at $backup"
  fi
}
while kill -0 "$pid" 2>/dev/null; do
  sleep 0.2
done
rm -rf "$backup" || fail "Could not remove the previous update backup"
if [ -d "$target" ]; then
  mv "$target" "$backup" || fail "Could not replace the app in $target. Check that you have permission to update it."
fi
if mv "$new_app" "$target"; then
  if open "$target" || open -a "$target"; then
    rm -rf "$backup" "$staging"
    exit 0
  fi
  rm -rf "$target"
  restore_previous
  fail "The new app could not be opened; the previous version was restored."
else
  restore_previous
  fail "Could not install the new app in $target. The previous version was restored."
fi
"#;
    Command::new("/bin/sh")
        .args([
            "-c",
            script,
            "akes-upd",
            &pid,
            &target_app.to_string_lossy(),
            &new_app.to_string_lossy(),
            &backup.to_string_lossy(),
            &staging.to_string_lossy(),
        ])
        .spawn()
        .map_err(|e| format!("spawn swap helper: {e}"))?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn compares_semver_versions_accurately() {
        assert!(is_newer_version("v0.4.12", "0.4.11"));
        assert!(is_newer_version("0.5.0", "0.4.11"));
        assert!(!is_newer_version("v0.4.11", "0.4.11"));
        assert!(!is_newer_version("v0.4.9", "0.4.11"));
        assert!(!is_newer_version("invalid", "0.4.11"));
    }

    #[test]
    fn extracts_sha256_for_matching_asset() {
        let sums = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa  akes-linux-amd64\n\
                    BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB *dist/akes-desktop-darwin-arm64.tar.gz\n";
        assert_eq!(
            extract_checksum_for_asset(sums, "akes-desktop-darwin-arm64.tar.gz").as_deref(),
            Some("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
        );
        assert!(extract_checksum_for_asset(sums, "missing.tar.gz").is_none());
    }

    #[test]
    fn update_install_lock_rejects_parallel_apply_and_releases_after_drop() {
        let guard = UpdateGuard::acquire().expect("first updater must acquire lock");
        assert!(
            UpdateGuard::acquire().is_err(),
            "parallel updater must be rejected"
        );
        drop(guard);
        assert!(
            UpdateGuard::acquire().is_ok(),
            "lock must release after completion"
        );
    }

    #[test]
    fn resolves_macos_app_bundle_root() {
        let p = Path::new("/Applications/AKES.app/Contents/MacOS/akes-desktop");
        assert_eq!(
            resolve_app_bundle_root(p).as_deref(),
            Some(Path::new("/Applications/AKES.app"))
        );
        assert!(resolve_app_bundle_root(Path::new("/usr/local/bin/akes-desktop")).is_none());
    }
}
