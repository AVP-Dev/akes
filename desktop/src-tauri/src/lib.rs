mod profiles;
mod sidecar;

use profiles::{load_profiles, save_profiles, validate_server_url, ServerProfile};
use serde::Serialize;
use sidecar::{SidecarManager, SidecarStatus};
use std::path::PathBuf;
use std::sync::{Arc, Mutex};
use tauri::menu::{MenuBuilder, MenuItemBuilder};
use tauri::plugin::Builder as PluginBuilder;
use tauri::tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent};
use tauri::{AppHandle, Manager, RunEvent};
use tauri_plugin_global_shortcut::{Code, GlobalShortcutExt, Modifiers, Shortcut, ShortcutState};
use tauri_plugin_notification::NotificationExt;
use tauri_plugin_opener::OpenerExt;
use url::Url;

pub struct AppState {
    pub sidecar: SidecarManager,
    pub profiles_path: PathBuf,
    pub active_origin: Arc<Mutex<Option<String>>>,
}

#[derive(Serialize)]
pub struct DesktopStatePayload {
    pub local_status: String,
    pub local_url: Option<String>,
    pub local_error: Option<String>,
    pub profiles: Vec<ServerProfile>,
    pub active_profile_id: String,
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

fn navigate_window(app: &AppHandle, state: &AppState, raw_url: &str) -> Result<(), String> {
    let validated = validate_server_url(raw_url)?;
    let parsed = Url::parse(&validated).map_err(|e| format!("Invalid URL: {e}"))?;
    if let Ok(mut origin) = state.active_origin.lock() {
        *origin = Some(validated.clone());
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
        ("failed".to_string(), None, Some("sidecar state unavailable".to_string()))
    };

    DesktopStatePayload {
        local_status: status_str,
        local_url,
        local_error: local_err,
        profiles: store.profiles,
        active_profile_id: store.active_profile_id,
        os: std::env::consts::OS.to_string(),
        arch: std::env::consts::ARCH.to_string(),
        version: app.package_info().version.to_string(),
    }
}

#[tauri::command]
fn connect_profile(
    app: AppHandle,
    state: tauri::State<'_, AppState>,
    profile_id: String,
) -> Result<(), String> {
    let mut store = load_profiles(&state.profiles_path);
    let target = store
        .profiles
        .iter()
        .find(|p| p.id == profile_id)
        .cloned()
        .ok_or_else(|| format!("Profile {profile_id:?} not found"))?;

    let target_url = if target.kind == "local" {
        let guard = state
            .sidecar
            .inner
            .lock()
            .map_err(|_| "sidecar lock poisoned".to_string())?;
        guard
            .local_url
            .clone()
            .ok_or_else(|| "Local AKES Core is still starting".to_string())?
    } else {
        target.url.clone()
    };

    store.active_profile_id = profile_id;
    save_profiles(&state.profiles_path, &store)?;
    navigate_window(&app, &state, &target_url)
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
    };
    store.profiles.push(profile.clone());
    save_profiles(&state.profiles_path, &store)?;
    Ok(profile)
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
                let _ = window.app_handle().opener().open_url(url.as_str(), None::<&str>);
            }
            false
        })
        .build();

    let builder = tauri::Builder::default()
        .plugin(tauri_plugin_shell::init())
        .plugin(tauri_plugin_dialog::init())
        .plugin(tauri_plugin_notification::init())
        .plugin(tauri_plugin_opener::init())
        .plugin(tauri_plugin_updater::Builder::new().build())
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
                profiles_path,
                active_origin: active_origin.clone(),
            });

            // System Tray / macOS Menu Bar
            let show_i = MenuItemBuilder::with_id("show", "Show AKES").build(app)?;
            let local_i = MenuItemBuilder::with_id("connect_local", "Open Local Core").build(app)?;
            let switcher_i = MenuItemBuilder::with_id("launcher", "Switch Server...").build(app)?;
            let quit_i = MenuItemBuilder::with_id("quit", "Quit AKES").build(app)?;
            let menu = MenuBuilder::new(app)
                .items(&[&show_i, &local_i, &switcher_i, &quit_i])
                .build()?;

            let mut tray_builder = TrayIconBuilder::new().menu(&menu);
            if let Some(icon) = app.default_window_icon() {
                tray_builder = tray_builder.icon(icon.clone());
            }
            let _tray = tray_builder
                .on_menu_event(|app, event| match event.id().as_ref() {
                    "show" => focus_main_window(app),
                    "connect_local" => {
                        let st = app.state::<AppState>();
                        let url_opt = st.sidecar.inner.lock().ok().and_then(|g| g.local_url.clone());
                        if let Some(url) = url_opt {
                            let _ = navigate_window(app, &st, &url);
                        }
                        focus_main_window(app);
                    }
                    "launcher" => {
                        if let Some(win) = app.get_webview_window("main") {
                            let _ = win.navigate(Url::parse("tauri://localhost/index.html").unwrap());
                        }
                        focus_main_window(app);
                    }
                    "quit" => {
                        let st = app.state::<AppState>();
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
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            get_desktop_state,
            connect_profile,
            add_remote_profile,
            remove_profile,
            restart_local_core,
            notify_user,
        ]);

    let app = builder
        .build(tauri::generate_context!())
        .expect("error while building AKES Desktop");

    app.run(|app_handle, event| {
        if let RunEvent::Exit = event {
            let st = app_handle.state::<AppState>();
            st.sidecar.shutdown();
        }
    });
}
