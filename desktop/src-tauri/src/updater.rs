use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::thread;
use std::time::Duration;

use serde::Deserialize;
use tauri::{AppHandle, Manager};
use tauri_plugin_notification::NotificationExt;

use crate::profiles::load_profiles;
use crate::AppState;

const GITHUB_LATEST_URL: &str = "https://api.github.com/repos/AVP-Dev/akes/releases/latest";

#[derive(Debug, Deserialize)]
struct GitHubRelease {
    tag_name: String,
    #[serde(default)]
    assets: Vec<GitHubAsset>,
}

#[derive(Debug, Deserialize)]
struct GitHubAsset {
    name: String,
    browser_download_url: String,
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
        if base == asset_name
            && digest.len() == 64
            && digest.chars().all(|c| c.is_ascii_hexdigit())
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

pub fn spawn_background_updater(app: AppHandle) {
    if !cfg!(target_os = "macos") {
        return;
    }
    thread::spawn(move || {
        thread::sleep(Duration::from_secs(12));
        loop {
            let auto_enabled = {
                let st = app.state::<AppState>();
                load_profiles(&st.profiles_path).desktop_auto_update
            };
            if auto_enabled {
                if let Err(err) = check_and_apply_update(&app, true) {
                    eprintln!("akes-desktop updater: {err}");
                }
            }
            thread::sleep(Duration::from_secs(15 * 60));
        }
    });
}

pub fn check_and_apply_update(app: &AppHandle, notify_on_apply: bool) -> Result<bool, String> {
    let asset_name = desktop_asset_name()
        .ok_or_else(|| "unsupported OS/arch for desktop self-update".to_string())?;
    let exe_path = std::env::current_exe().map_err(|e| format!("current_exe: {e}"))?;
    let app_bundle = resolve_app_bundle_root(&exe_path)
        .ok_or_else(|| "not running from a macOS .app bundle; skipping self-update".to_string())?;

    let rel_json = curl_text(GITHUB_LATEST_URL)?;
    let release: GitHubRelease =
        serde_json::from_str(&rel_json).map_err(|e| format!("parse github release: {e}"))?;
    let current_ver = env!("CARGO_PKG_VERSION");
    if !is_newer_version(&release.tag_name, current_ver) {
        return Ok(false);
    }

    let tar_asset = match release.assets.iter().find(|a| a.name == asset_name) {
        Some(a) => a,
        None => return Ok(false),
    };
    let sums_asset = release
        .assets
        .iter()
        .find(|a| a.name == "akes-desktop-SHA256SUMS.txt")
        .or_else(|| release.assets.iter().find(|a| a.name == "SHA256SUMS.txt"))
        .ok_or_else(|| "release missing SHA256SUMS asset".to_string())?;

    let sums_body = curl_text(&sums_asset.browser_download_url)?;
    let expected_sha = extract_checksum_for_asset(&sums_body, asset_name)
        .ok_or_else(|| format!("checksum for {asset_name} not found in release"))?;

    let staging = std::env::temp_dir().join(format!("akes-desktop-upd-{}", std::process::id()));
    let _ = fs::remove_dir_all(&staging);
    fs::create_dir_all(&staging).map_err(|e| format!("create staging dir: {e}"))?;

    let result = (|| -> Result<(), String> {
        let tar_path = staging.join(asset_name);
        curl_download(&tar_asset.browser_download_url, &tar_path)?;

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
        if !new_app.join("Contents/MacOS/akes-desktop").exists() {
            return Err("extracted bundle missing Contents/MacOS/akes-desktop".to_string());
        }

        let sign_status = Command::new("codesign")
            .args(["--force", "--deep", "--sign", "-", &new_app.to_string_lossy()])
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
                    "Updating AKES Desktop to {} and restarting...",
                    release.tag_name
                ))
                .show();
        }

        let st = app.state::<AppState>();
        st.bridge.stop();
        st.sidecar.shutdown();

        spawn_swap_and_relaunch(&app_bundle, &new_app, &staging)?;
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
while kill -0 "$pid" 2>/dev/null; do
  sleep 0.2
done
rm -rf "$backup"
if [ -d "$target" ]; then
  mv "$target" "$backup" || exit 1
fi
if mv "$new_app" "$target"; then
  rm -rf "$backup" "$staging"
  touch "$target"
  open -a "$target"
else
  [ -d "$backup" ] && mv "$backup" "$target"
  rm -rf "$staging"
  exit 1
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
        assert!(is_newer_version("v0.4.11", "0.4.10"));
        assert!(is_newer_version("0.5.0", "0.4.10"));
        assert!(!is_newer_version("v0.4.10", "0.4.10"));
        assert!(!is_newer_version("v0.4.9", "0.4.10"));
        assert!(!is_newer_version("invalid", "0.4.10"));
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
    fn resolves_macos_app_bundle_root() {
        let p = Path::new("/Applications/AKES.app/Contents/MacOS/akes-desktop");
        assert_eq!(
            resolve_app_bundle_root(p).as_deref(),
            Some(Path::new("/Applications/AKES.app"))
        );
        assert!(resolve_app_bundle_root(Path::new("/usr/local/bin/akes-desktop")).is_none());
    }
}
