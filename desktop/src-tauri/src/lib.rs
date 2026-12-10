mod bridge;
mod profiles;
mod sidecar;
mod updater;

use bridge::{load_bridge_token, save_bridge_token, BridgeManager};
use profiles::{
    load_profiles, save_profiles, validate_server_url, BridgeRoot, HybridBridgeConfig,
    ServerProfile,
};
use serde::Serialize;
use sidecar::{SidecarManager, SidecarStatus};
use std::collections::HashSet;
use std::path::PathBuf;
use std::sync::{Arc, Mutex};
use tauri::menu::{Menu, MenuBuilder, MenuItemBuilder, SubmenuBuilder};
use tauri::plugin::Builder as PluginBuilder;
use tauri::tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent};
use tauri::{AppHandle, Manager, RunEvent};
use tauri_plugin_dialog::DialogExt;
use tauri_plugin_global_shortcut::{Code, GlobalShortcutExt, Modifiers, Shortcut, ShortcutState};
use tauri_plugin_notification::NotificationExt;
use tauri_plugin_opener::OpenerExt;
use url::Url;

pub struct AppState {
    pub sidecar: SidecarManager,
    pub bridge: BridgeManager,
    pub config_dir: PathBuf,
    pub profiles_path: PathBuf,
    pub active_origin: Arc<Mutex<Option<String>>>,
    pub granted_notify_origins: Arc<Mutex<HashSet<String>>>,
}

#[derive(Serialize)]
pub struct DesktopStatePayload {
    pub local_status: String,
    pub local_url: Option<String>,
    pub local_error: Option<String>,
    pub bridge_status: String,
    pub bridge_profile_id: Option<String>,
    pub bridge_error: Option<String>,
    pub profiles: Vec<ServerProfile>,
    pub active_profile_id: String,
    pub profiles_configured: bool,
    pub desktop_auto_update: bool,
    pub os: String,
    pub arch: String,
    pub version: String,
}

fn same_origin(a: &Url, b: &Url) -> bool {
    a.scheme() == b.scheme()
        && a.host_str() == b.host_str()
        && a.port_or_known_default() == b.port_or_known_default()
}

fn focus_main_window(app: &AppHandle) {
    if let Some(win) = app.get_webview_window("main") {
        let _ = win.unminimize();
        let _ = win.show();
        let _ = win.set_focus();
    }
}

fn toggle_main_window(app: &AppHandle) {
    if let Some(win) = app.get_webview_window("main") {
        if win.is_visible().unwrap_or(false) && win.is_focused().unwrap_or(false) {
            let _ = win.hide();
        } else {
            focus_main_window(app);
        }
    }
}

fn open_launcher(app: &AppHandle) {
    if let Some(win) = app.get_webview_window("main") {
        if let Ok(url) = Url::parse("tauri://localhost/index.html?launcher=1") {
            let _ = win.navigate(url);
        }
    }
    focus_main_window(app);
}

fn should_hide_on_close(os: &str, window_label: &str) -> bool {
    os == "macos" && window_label == "main"
}

fn origin_capability_pattern(origin_url: &str) -> Result<(String, String), String> {
    let clean = validate_server_url(origin_url)?;
    let parsed = Url::parse(&clean).map_err(|e| format!("Invalid origin URL: {e}"))?;
    let host = parsed
        .host_str()
        .ok_or_else(|| "Origin URL missing host".to_string())?;
    let formatted_host = if host.contains(':') && !host.starts_with('[') {
        format!("[{host}]")
    } else {
        host.to_string()
    };
    let mut base = format!("{}://{}", parsed.scheme(), formatted_host);
    if let Some(port) = parsed.port() {
        base.push(':');
        base.push_str(&port.to_string());
    }
    let pattern = format!("{base}/*");
    Ok((base, pattern))
}

fn grant_origin_notifications(app: &AppHandle, state: &AppState, origin_url: &str) {
    let Ok((origin_key, pattern)) = origin_capability_pattern(origin_url) else {
        return;
    };
    if let Ok(mut granted) = state.granted_notify_origins.lock() {
        if !granted.insert(origin_key) {
            return;
        }
        let cap_id = format!("notify-origin-{}", granted.len());
        let cap = tauri::ipc::CapabilityBuilder::new(cap_id)
            .window("main")
            .remote(pattern)
            .permission("notification:default");
        if let Err(err) = app.add_capability(cap) {
            eprintln!("akes-desktop: failed to register notification capability: {err}");
        }
    }
}

fn navigate_window(
    app: &AppHandle,
    state: &AppState,
    origin_url: &str,
    target_url: &str,
) -> Result<(), String> {
    let validated_origin = validate_server_url(origin_url)?;
    let _validated_target = validate_server_url(target_url)?;
    let parsed = Url::parse(target_url).map_err(|e| format!("Invalid URL: {e}"))?;
    grant_origin_notifications(app, state, &validated_origin);
    if let Ok(mut origin) = state.active_origin.lock() {
        *origin = Some(validated_origin);
    }
    if let Some(win) = app.get_webview_window("main") {
        win.navigate(parsed)
            .map_err(|e| format!("Failed to navigate WebView: {e}"))?;
    }
    Ok(())
}

#[tauri::command]
fn get_desktop_state(app: AppHandle, state: tauri::State<'_, AppState>) -> DesktopStatePayload {
    let store = load_profiles(&state.profiles_path);
    let (status_str, local_url, local_err) = if let Ok(guard) = state.sidecar.inner.lock() {
        match &guard.status {
            SidecarStatus::Starting => ("starting".to_string(), guard.local_url.clone(), None),
            SidecarStatus::Running => ("running".to_string(), guard.local_url.clone(), None),
            SidecarStatus::Stopped => ("stopped".to_string(), None, None),
            SidecarStatus::Failed(msg) => ("failed".to_string(), None, Some(msg.clone())),
        }
    } else {
        (
            "failed".to_string(),
            None,
            Some("sidecar state unavailable".to_string()),
        )
    };

    let (bridge_status, bridge_profile_id, bridge_error) = state.bridge.status_snapshot();

    DesktopStatePayload {
        local_status: status_str,
        local_url,
        local_error: local_err,
        bridge_status,
        bridge_profile_id,
        bridge_error,
        profiles: store.profiles,
        active_profile_id: store.active_profile_id,
        profiles_configured: state.profiles_path.exists(),
        desktop_auto_update: store.desktop_auto_update,
        os: std::env::consts::OS.to_string(),
        arch: std::env::consts::ARCH.to_string(),
        version: app.package_info().version.to_string(),
    }
}

#[tauri::command]
async fn check_desktop_update(app: AppHandle) -> Result<updater::DesktopUpdateStatus, String> {
    tauri::async_runtime::spawn_blocking(move || updater::inspect_desktop_update(&app))
        .await
        .map_err(|e| format!("desktop update check failed: {e}"))
}

#[tauri::command]
async fn apply_desktop_update(app: AppHandle) -> Result<bool, String> {
    tauri::async_runtime::spawn_blocking(move || updater::check_and_apply_update(&app, true))
        .await
        .map_err(|e| format!("desktop update failed: {e}"))?
}

#[tauri::command]
fn set_desktop_auto_update(
    state: tauri::State<'_, AppState>,
    enabled: bool,
) -> Result<bool, String> {
    let mut store = load_profiles(&state.profiles_path);
    store.desktop_auto_update = enabled;
    save_profiles(&state.profiles_path, &store)?;
    Ok(store.desktop_auto_update)
}

#[tauri::command]
fn connect_profile(
    app: AppHandle,
    state: tauri::State<'_, AppState>,
    profile_id: String,
    lang: Option<String>,
) -> Result<(), String> {
    let mut store = load_profiles(&state.profiles_path);
    let target = store
        .profiles
        .iter()
        .find(|p| p.id == profile_id)
        .cloned()
        .ok_or_else(|| format!("Profile {profile_id:?} not found"))?;

    let (origin_url, target_url) = if target.kind == "local" {
        state.sidecar.take_local_navigation_url(lang.as_deref())?
    } else {
        (target.url.clone(), target.url.clone())
    };

    if target.kind == "local" {
        state.bridge.stop();
    } else if target.bridge.enabled {
        if let Some(tok) = load_bridge_token(&state.config_dir, &target.id) {
            let _ = state.bridge.start_for_profile(&app, &target, &tok);
        }
    } else {
        state.bridge.stop();
    }

    store.active_profile_id = profile_id;
    save_profiles(&state.profiles_path, &store)?;
    navigate_window(&app, &state, &origin_url, &target_url)
}

#[tauri::command]
fn add_remote_profile(
    state: tauri::State<'_, AppState>,
    name: String,
    url: String,
) -> Result<ServerProfile, String> {
    let clean_name = name.trim();
    if clean_name.is_empty() {
        return Err("Profile name is required".to_string());
    }
    let clean_url = validate_server_url(&url)?;
    let mut store = load_profiles(&state.profiles_path);
    let id = format!(
        "srv-{}",
        clean_name
            .to_lowercase()
            .chars()
            .map(|c| if c.is_ascii_alphanumeric() { c } else { '-' })
            .collect::<String>()
            .trim_matches('-')
    );
    let profile = ServerProfile {
        id: if id == "srv-" || id == "local" {
            format!("srv-{}", store.profiles.len() + 1)
        } else {
            id
        },
        name: clean_name.to_string(),
        kind: "remote".to_string(),
        url: clean_url,
        bridge: HybridBridgeConfig::default(),
    };
    store.profiles.push(profile.clone());
    save_profiles(&state.profiles_path, &store)?;
    Ok(profile)
}

#[tauri::command]
fn configure_profile_bridge(
    app: AppHandle,
    state: tauri::State<'_, AppState>,
    profile_id: String,
    enabled: bool,
    fs_read: bool,
    fs_write: bool,
    cli_exec: bool,
    roots: Vec<BridgeRoot>,
    allowed_commands: Vec<String>,
    bridge_token: Option<String>,
) -> Result<ServerProfile, String> {
    if profile_id == "local" {
        return Err("Local AKES Core does not use a Hybrid bridge".to_string());
    }
    let mut store = load_profiles(&state.profiles_path);
    let idx = store
        .profiles
        .iter()
        .position(|p| p.id == profile_id)
        .ok_or_else(|| format!("Profile {profile_id:?} not found"))?;

    if let Some(tok) = bridge_token.as_deref() {
        let trimmed = tok.trim();
        if !trimmed.is_empty() {
            save_bridge_token(&state.config_dir, &profile_id, trimmed)?;
        }
    }
    let token_present = load_bridge_token(&state.config_dir, &profile_id).is_some();

    store.profiles[idx].bridge = HybridBridgeConfig {
        enabled,
        fs_read,
        fs_write,
        cli_exec,
        roots,
        allowed_commands,
        token_configured: token_present,
    };
    let updated = store.profiles[idx].clone();
    save_profiles(&state.profiles_path, &store)?;

    if !enabled {
        state.bridge.stop();
    } else if token_present {
        if let Some(tok) = load_bridge_token(&state.config_dir, &profile_id) {
            state.bridge.start_for_profile(&app, &updated, &tok)?;
        }
    }
    Ok(updated)
}

#[tauri::command]
fn start_profile_bridge(
    app: AppHandle,
    state: tauri::State<'_, AppState>,
    profile_id: String,
) -> Result<(), String> {
    let store = load_profiles(&state.profiles_path);
    let target = store
        .profiles
        .iter()
        .find(|p| p.id == profile_id)
        .cloned()
        .ok_or_else(|| format!("Profile {profile_id:?} not found"))?;
    let tok = load_bridge_token(&state.config_dir, &profile_id)
        .ok_or_else(|| "Bridge token is not saved for this profile".to_string())?;
    state.bridge.start_for_profile(&app, &target, &tok)
}

#[tauri::command]
fn stop_profile_bridge(state: tauri::State<'_, AppState>) -> Result<(), String> {
    state.bridge.stop();
    Ok(())
}

#[tauri::command]
async fn pick_directory(app: AppHandle) -> Result<Option<String>, String> {
    let picked =
        tauri::async_runtime::spawn_blocking(move || app.dialog().file().blocking_pick_folder())
            .await
            .map_err(|e| format!("directory picker failed: {e}"))?;
    Ok(picked.map(|fp| fp.to_string()))
}

#[tauri::command]
fn remove_profile(state: tauri::State<'_, AppState>, profile_id: String) -> Result<(), String> {
    if profile_id == "local" {
        return Err("Local AKES Core profile cannot be removed".to_string());
    }
    let mut store = load_profiles(&state.profiles_path);
    store.profiles.retain(|p| p.id != profile_id);
    if store.active_profile_id == profile_id {
        store.active_profile_id = "local".to_string();
    }
    save_profiles(&state.profiles_path, &store)
}

#[tauri::command]
fn restart_local_core(app: AppHandle, state: tauri::State<'_, AppState>) -> Result<(), String> {
    state.sidecar.shutdown();
    state.sidecar.start(&app)
}

fn parse_external_http_url(raw: &str) -> Result<Url, String> {
    let url = Url::parse(raw).map_err(|e| format!("invalid external URL: {e}"))?;
    if !matches!(url.scheme(), "http" | "https")
        || url.host_str().is_none()
        || !url.username().is_empty()
        || url.password().is_some()
    {
        return Err(
            "only HTTP(S) links without embedded credentials can be opened externally".to_string(),
        );
    }
    Ok(url)
}

#[tauri::command]
fn notify_user(app: AppHandle, title: String, body: String) -> Result<(), String> {
    app.notification()
        .builder()
        .title(title)
        .body(body)
        .show()
        .map_err(|e| format!("notification failed: {e}"))
}

#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    let active_origin: Arc<Mutex<Option<String>>> = Arc::new(Mutex::new(None));
    let nav_origin = active_origin.clone();

    let nav_plugin = PluginBuilder::<tauri::Wry, ()>::new("akes-nav")
        .on_navigation(move |window, url| {
            let scheme = url.scheme();
            if scheme == "tauri" || scheme == "about" || scheme == "blob" || scheme == "data" {
                return true;
            }
            if let Ok(guard) = nav_origin.lock() {
                if let Some(active) = guard.as_deref() {
                    if let Ok(active_url) = Url::parse(active) {
                        if same_origin(url, &active_url) {
                            return true;
                        }
                    }
                }
            }
            if scheme == "http" || scheme == "https" {
                match parse_external_http_url(url.as_str()) {
                    Ok(external_url) => {
                        if let Err(err) = window
                            .app_handle()
                            .opener()
                            .open_url(external_url.as_str(), None::<&str>)
                        {
                            eprintln!("akes-desktop: failed to open external URL: {err}");
                        }
                    }
                    Err(err) => eprintln!("akes-desktop: rejected external URL: {err}"),
                }
            }
            false
        })
        .build();

    let builder = tauri::Builder::default()
        .plugin(tauri_plugin_shell::init())
        .plugin(tauri_plugin_dialog::init())
        .plugin(tauri_plugin_notification::init())
        .plugin(tauri_plugin_opener::init());
    #[cfg(feature = "updater")]
    let builder = builder.plugin(tauri_plugin_updater::Builder::new().build());
    let builder = builder
        .plugin(nav_plugin)
        .plugin(
            tauri_plugin_global_shortcut::Builder::new()
                .with_handler(|app, _shortcut, event| {
                    if event.state() == ShortcutState::Pressed {
                        toggle_main_window(app);
                    }
                })
                .build(),
        )
        .setup(move |app| {
            let cfg_dir = app
                .path()
                .app_config_dir()
                .unwrap_or_else(|_| std::env::temp_dir().join("akes-desktop"));
            let profiles_path = cfg_dir.join("profiles.json");
            let sidecar = SidecarManager::default();
            if let Err(err) = sidecar.start(app.handle()) {
                eprintln!("akes-desktop: failed to start local Core sidecar: {err}");
            }

            app.manage(AppState {
                sidecar,
                bridge: BridgeManager::default(),
                config_dir: cfg_dir,
                profiles_path,
                active_origin: active_origin.clone(),
                granted_notify_origins: Arc::new(Mutex::new(HashSet::new())),
            });

            // System Tray / macOS Menu Bar
            let show_i = MenuItemBuilder::with_id("tray_show", "Show AKES").build(app)?;
            let local_i =
                MenuItemBuilder::with_id("tray_connect_local", "Open Local Core").build(app)?;
            let switcher_i =
                MenuItemBuilder::with_id("tray_launcher", "Switch Server...").build(app)?;
            let update_i =
                MenuItemBuilder::with_id("tray_check_desktop_update", "Desktop App Updates...")
                    .build(app)?;
            let quit_i = MenuItemBuilder::with_id("tray_quit", "Quit AKES").build(app)?;
            let menu = MenuBuilder::new(app)
                .items(&[&show_i, &local_i, &switcher_i, &update_i, &quit_i])
                .build()?;

            // Application menu bar; app and tray items use distinct IDs so the global app
            // handler cannot also dispatch the tray action.
            if let Ok(app_menu) = Menu::default(app.handle()) {
                let win_switcher = MenuItemBuilder::with_id("app_launcher", "Switch Server...")
                    .accelerator("CmdOrCtrl+Shift+L")
                    .build(app)?;
                let win_local =
                    MenuItemBuilder::with_id("app_connect_local", "Open Local AKES Core")
                        .build(app)?;
                let win_update =
                    MenuItemBuilder::with_id("app_check_desktop_update", "Desktop App Updates...")
                        .build(app)?;
                if let Ok(ws_sub) = SubmenuBuilder::new(app, "Servers")
                    .items(&[&win_switcher, &win_local, &win_update])
                    .build()
                {
                    let _ = app_menu.append(&ws_sub);
                    let _ = app.set_menu(app_menu);
                }
            }
            app.on_menu_event(|app, event| match event.id().as_ref() {
                "app_connect_local" => {
                    let st = app.state::<AppState>();
                    if let Ok((origin_url, target_url)) = st.sidecar.take_local_navigation_url(None)
                    {
                        let _ = navigate_window(app, &st, &origin_url, &target_url);
                    }
                    focus_main_window(app);
                }
                "app_launcher" | "app_check_desktop_update" => open_launcher(app),
                _ => {}
            });

            let mut tray_builder = TrayIconBuilder::new().menu(&menu);
            if let Some(icon) = app.default_window_icon() {
                tray_builder = tray_builder.icon(icon.clone());
            }
            let _tray = tray_builder
                .on_menu_event(|app, event| match event.id().as_ref() {
                    "tray_show" => focus_main_window(app),
                    "tray_connect_local" => {
                        let st = app.state::<AppState>();
                        if let Ok((origin_url, target_url)) =
                            st.sidecar.take_local_navigation_url(None)
                        {
                            let _ = navigate_window(app, &st, &origin_url, &target_url);
                        }
                        focus_main_window(app);
                    }
                    "tray_launcher" | "tray_check_desktop_update" => open_launcher(app),
                    "tray_quit" => {
                        let st = app.state::<AppState>();
                        st.bridge.stop();
                        st.sidecar.shutdown();
                        app.exit(0);
                    }
                    _ => {}
                })
                .on_tray_icon_event(|tray, event| {
                    if let TrayIconEvent::Click {
                        button: MouseButton::Left,
                        button_state: MouseButtonState::Up,
                        ..
                    } = event
                    {
                        focus_main_window(tray.app_handle());
                    }
                })
                .build(app)?;

            // Global shortcut: Cmd/Ctrl + Shift + A
            let shortcut = Shortcut::new(Some(Modifiers::SUPER | Modifiers::SHIFT), Code::KeyA);
            #[cfg(not(target_os = "macos"))]
            let shortcut = Shortcut::new(Some(Modifiers::CONTROL | Modifiers::SHIFT), Code::KeyA);
            let _ = app.global_shortcut().register(shortcut);
            updater::spawn_background_updater(app.handle().clone());
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            get_desktop_state,
            connect_profile,
            add_remote_profile,
            remove_profile,
            configure_profile_bridge,
            start_profile_bridge,
            stop_profile_bridge,
            pick_directory,
            restart_local_core,
            notify_user,
            check_desktop_update,
            apply_desktop_update,
            set_desktop_auto_update,
        ]);

    let app = builder
        .build(tauri::generate_context!())
        .expect("error while building AKES Desktop");

    app.run(|app_handle, event| match event {
        RunEvent::WindowEvent {
            event: tauri::WindowEvent::CloseRequested { api, .. },
            label,
            ..
        } if should_hide_on_close(std::env::consts::OS, &label) => {
            api.prevent_close();
            if let Some(win) = app_handle.get_webview_window(&label) {
                let _ = win.hide();
            }
        }
        #[cfg(target_os = "macos")]
        RunEvent::Reopen {
            has_visible_windows: false,
            ..
        } => focus_main_window(app_handle),
        RunEvent::Exit => {
            let st = app_handle.state::<AppState>();
            st.bridge.stop();
            st.sidecar.shutdown();
        }
        _ => {}
    });
}

#[cfg(test)]
mod tests {
    use super::{origin_capability_pattern, parse_external_http_url, should_hide_on_close};

    #[test]
    fn external_url_validation_accepts_http_and_https_and_rejects_other_schemes_or_credentials() {
        assert_eq!(
            parse_external_http_url("https://github.com/login/device")
                .unwrap()
                .as_str(),
            "https://github.com/login/device"
        );
        assert!(parse_external_http_url("http://example.com/path").is_ok());
        assert!(parse_external_http_url("javascript:alert(1)").is_err());
        assert!(parse_external_http_url("file:///etc/passwd").is_err());
        assert!(parse_external_http_url("https://user:pass@example.com").is_err());
    }

    #[test]
    fn only_macos_main_window_close_is_intercepted_for_hide_to_dock() {
        assert!(should_hide_on_close("macos", "main"));
        assert!(!should_hide_on_close("macos", "settings"));
        assert!(!should_hide_on_close("windows", "main"));
        assert!(!should_hide_on_close("linux", "main"));
    }

    #[test]
    fn builds_exact_origin_capability_patterns_for_loopback_and_remote_hosts() {
        assert_eq!(
            origin_capability_pattern("http://127.0.0.1:54321/auth/desktop-handoff?token=abc")
                .unwrap(),
            (
                "http://127.0.0.1:54321".to_string(),
                "http://127.0.0.1:54321/*".to_string()
            )
        );
        assert_eq!(
            origin_capability_pattern("https://nyxos.tailnet.ts.net:8443/settings").unwrap(),
            (
                "https://nyxos.tailnet.ts.net:8443".to_string(),
                "https://nyxos.tailnet.ts.net:8443/*".to_string()
            )
        );
        assert_eq!(
            origin_capability_pattern("http://192.168.1.50:8080").unwrap(),
            (
                "http://192.168.1.50:8080".to_string(),
                "http://192.168.1.50:8080/*".to_string()
            )
        );
        assert!(origin_capability_pattern("javascript:alert(1)").is_err());
    }
}
