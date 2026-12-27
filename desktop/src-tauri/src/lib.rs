// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
//! InfoHub Tauri v2 desktop shell entry point.

pub mod sidecar;
pub mod tray;

use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Mutex;

use tauri::{Manager, RunEvent, WebviewUrl, WebviewWindowBuilder};
use url::Url;

use crate::sidecar::{Sidecar, SidecarConfig};

/// Shared desktop runtime state managed by Tauri.
pub struct AppState {
    pub sidecar: Mutex<Option<Sidecar>>,
    pub port: u16,
    pub quitting: AtomicBool,
}

const DEFAULT_PORT: u16 = 8765;

fn resolve_port() -> (u16, bool) {
    if let Ok(raw) = std::env::var("INFOHUB_PORT") {
        if let Ok(port) = raw.trim().parse::<u16>() {
            if port > 0 {
                let attach = sidecar::check_infohub_health_once(
                    port,
                    std::time::Duration::from_millis(250),
                );
                return (port, attach);
            }
        }
    }
    sidecar::select_port(DEFAULT_PORT)
}

fn resolve_config_path(exe_dir: Option<&std::path::Path>) -> Option<PathBuf> {
    if let Ok(raw) = std::env::var("INFOHUB_CONFIG") {
        let trimmed = raw.trim();
        if !trimmed.is_empty() {
            let p = PathBuf::from(trimmed);
            if p.is_file() {
                return Some(p);
            }
        }
    }
    let cwd_cfg = PathBuf::from("config/hub.local.yaml");
    if cwd_cfg.is_file() {
        return Some(cwd_cfg);
    }
    if let Some(dir) = exe_dir {
        let same_dir = dir.join("config").join("hub.local.yaml");
        if same_dir.is_file() {
            return Some(same_dir);
        }
        if let Some(parent) = dir.parent() {
            let parent_cfg = parent.join("config").join("hub.local.yaml");
            if parent_cfg.is_file() {
                return Some(parent_cfg);
            }
        }
    }
    None
}

fn start_sidecar_if_available(port: u16, attach_existing: bool) -> Option<Sidecar> {
    if attach_existing {
        return None;
    }
    let explicit = std::env::var_os("INFOHUB_BIN").map(PathBuf::from);
    let exe_dir = std::env::current_exe()
        .ok()
        .and_then(|p| p.parent().map(PathBuf::from));
    let binary = sidecar::resolve_binary(explicit.as_deref(), exe_dir.as_deref())?;
    let cfg = SidecarConfig::new(binary, resolve_config_path(exe_dir.as_deref()), port);
    match Sidecar::spawn_and_wait(&cfg) {
        Ok(handle) => Some(handle),
        Err(err) => {
            eprintln!("infohub-desktop: failed to start sidecar: {err}");
            None
        }
    }
}

fn stop_sidecar(app: &tauri::AppHandle) {
    if let Some(state) = app.try_state::<AppState>() {
        state.quitting.store(true, Ordering::SeqCst);
        if let Ok(mut guard) = state.sidecar.lock() {
            if let Some(mut handle) = guard.take() {
                handle.stop();
            }
        }
    }
}

#[cfg(windows)]
fn apply_borderless_dwm(window: &tauri::WebviewWindow) {
    use std::ffi::c_void;
    #[link(name = "dwmapi")]
    extern "system" {
        fn DwmSetWindowAttribute(
            hwnd: *mut c_void,
            dw_attribute: u32,
            pv_attribute: *const c_void,
            cb_attribute: u32,
        ) -> i32;
    }
    if let Ok(hwnd) = window.hwnd() {
        // Match InfoHub's original frameless chrome: rounded shadow without visible DWM border.
        let corner_round: i32 = 2; // DWMWCP_ROUND
        let border_none: i32 = -2; // DWMWA_COLOR_NONE
        unsafe {
            let _ = DwmSetWindowAttribute(
                hwnd.0,
                33, // DWMWA_WINDOW_CORNER_PREFERENCE
                (&corner_round as *const i32).cast(),
                std::mem::size_of::<i32>() as u32,
            );
            let _ = DwmSetWindowAttribute(
                hwnd.0,
                34, // DWMWA_BORDER_COLOR
                (&border_none as *const i32).cast(),
                std::mem::size_of::<i32>() as u32,
            );
        }
    }
}

/// Build and run the InfoHub desktop application.
pub fn run() {
    let (port, attach_existing) = resolve_port();
    let start_hidden = std::env::args().any(|a| a == "--hidden");
    let spawned = start_sidecar_if_available(port, attach_existing);

    let app_state = AppState {
        sidecar: Mutex::new(spawned),
        port,
        quitting: AtomicBool::new(false),
    };

    let app = tauri::Builder::default()
        .plugin(tauri_plugin_single_instance::init(|app, _args, _cwd| {
            tray::show_main_window(app);
        }))
        .plugin(tauri_plugin_window_state::Builder::default().build())
        .plugin(tauri_plugin_dialog::init())
        .plugin(tauri_plugin_opener::init())
        .plugin(tauri_plugin_notification::init())
        .manage(app_state)
        .on_window_event(tray::handle_window_event)
        .setup(move |app| {
            let _tray = tray::build_tray(app.handle())?;
            let target = Url::parse(&sidecar::app_url(port))
                .expect("loopback app URL must be valid");
            let window = WebviewWindowBuilder::new(
                app,
                tray::MAIN_WINDOW_LABEL,
                WebviewUrl::External(target),
            )
            .title("InfoHub")
            .decorations(false)
            .shadow(true)
            .inner_size(1280.0, 860.0)
            .min_inner_size(420.0, 600.0)
            .visible(!start_hidden)
            .initialization_script(
                "try{if(document.documentElement)document.documentElement.setAttribute('data-desktop','true');}catch(e){}\
                 document.addEventListener('DOMContentLoaded',function(){try{document.documentElement.setAttribute('data-desktop','true');}catch(e){}},{once:true});",
            )
            .build()?;
            #[cfg(windows)]
            apply_borderless_dwm(&window);
            #[cfg(not(windows))]
            let _ = window;
            Ok(())
        })
        .build(tauri::generate_context!())
        .expect("error while building InfoHub desktop application");

    app.run(|handle, event| match event {
        RunEvent::ExitRequested { api, .. } => {
            let quitting = handle
                .try_state::<AppState>()
                .map(|s| s.quitting.load(Ordering::SeqCst))
                .unwrap_or(true);
            if !quitting {
                api.prevent_exit();
            } else {
                stop_sidecar(handle);
            }
        }
        RunEvent::Exit => {
            stop_sidecar(handle);
        }
        _ => {}
    });
}
