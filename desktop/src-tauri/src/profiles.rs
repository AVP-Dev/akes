use serde::{Deserialize, Serialize};
use std::fs;
use std::path::PathBuf;
use url::Url;

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct BridgeRoot {
    pub alias: String,
    pub path: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq, Eq)]
pub struct HybridBridgeConfig {
    #[serde(default)]
    pub enabled: bool,
    #[serde(default)]
    pub fs_read: bool,
    #[serde(default)]
    pub fs_write: bool,
    #[serde(default)]
    pub cli_exec: bool,
    #[serde(default)]
    pub roots: Vec<BridgeRoot>,
    #[serde(default)]
    pub allowed_commands: Vec<String>,
    #[serde(default)]
    pub token_configured: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct ServerProfile {
    pub id: String,
    pub name: String,
    pub kind: String, // "local" or "remote"
    pub url: String,
    #[serde(default)]
    pub bridge: HybridBridgeConfig,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct ProfileStoreData {
    pub active_profile_id: String,
    pub profiles: Vec<ServerProfile>,
}

pub fn default_local_profile() -> ServerProfile {
    ServerProfile {
        id: "local".to_string(),
        name: "Local AKES Core".to_string(),
        kind: "local".to_string(),
        url: String::new(),
        bridge: HybridBridgeConfig::default(),
    }
}

/// Validates that a remote AKES URL uses HTTPS, or plain HTTP strictly on loopback for local development.
pub fn validate_server_url(raw: &str) -> Result<String, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Err("Server URL is required".to_string());
    }
    let parsed = Url::parse(trimmed).map_err(|e| format!("Invalid URL: {e}"))?;
    if !parsed.username().is_empty() || parsed.password().is_some() {
        return Err("Credentials in URL are forbidden".to_string());
    }
    let host = parsed
        .host_str()
        .ok_or_else(|| "URL host is missing".to_string())?
        .to_ascii_lowercase();
    let is_loopback = host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "[::1]";
    match parsed.scheme() {
        "https" => {}
        "http" if is_loopback => {}
        "http" => {
            return Err("Remote servers must use https:// (plain http is allowed only for localhost/127.0.0.1)".to_string());
        }
        other => {
            return Err(format!("Unsupported URL scheme {other:?}"));
        }
    }
    Ok(parsed.as_str().trim_end_matches('/').to_string())
}

pub fn load_profiles(path: &PathBuf) -> ProfileStoreData {
    if let Ok(raw) = fs::read_to_string(path) {
        if let Ok(mut data) = serde_json::from_str::<ProfileStoreData>(&raw) {
            if !data.profiles.iter().any(|p| p.id == "local") {
                data.profiles.insert(0, default_local_profile());
            }
            if data.active_profile_id.is_empty() {
                data.active_profile_id = "local".to_string();
            }
            return data;
        }
    }
    ProfileStoreData {
        active_profile_id: "local".to_string(),
        profiles: vec![default_local_profile()],
    }
}

pub fn save_profiles(path: &PathBuf, data: &ProfileStoreData) -> Result<(), String> {
    if let Some(parent) = path.parent() {
        fs::create_dir_all(parent).map_err(|e| format!("create config dir: {e}"))?;
    }
    let payload = serde_json::to_string_pretty(data).map_err(|e| format!("serialize profiles: {e}"))?;
    let tmp = path.with_extension("json.tmp");
    fs::write(&tmp, payload).map_err(|e| format!("write temp profiles: {e}"))?;
    fs::rename(&tmp, path).map_err(|e| format!("commit profiles: {e}"))?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn validates_remote_urls_safely() {
        assert_eq!(
            validate_server_url("https://akes.example.com/").unwrap(),
            "https://akes.example.com"
        );
        assert_eq!(
            validate_server_url("http://127.0.0.1:8080").unwrap(),
            "http://127.0.0.1:8080"
        );
        assert!(validate_server_url("http://192.168.1.50:8080").is_err());
        assert!(validate_server_url("javascript:alert(1)").is_err());
        assert!(validate_server_url("https://user:pass@akes.example.com").is_err());
    }
}
