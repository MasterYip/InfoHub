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

fn resolve_port() -> u16 {
    if let Ok(raw) = std::env::var("INFOHUB_PORT") {
        if let Ok(port) = raw.trim().parse::<u16>() {
            if port > 0 {
                return port;
            }
        }
    }
    sidecar::pick_free_port().unwrap_or(8765)
}

fn resolve_config_path() -> Option<PathBuf> {
    if let Ok(raw) = std::env::var("INFOHUB_CONFIG") {
        let trimmed = raw.trim();
        if !trimmed.is_empty() {
            let p = PathBuf::from(trimmed);
            if p.is_file() {
                return Some(p);
            }
        }
    }
    let default_cfg = PathBuf::from("config/hub.local.yaml");
    if default_cfg.is_file() {
        Some(default_cfg)
    } else {
        None
    }
}

fn start_sidecar_if_available(port: u16) -> Option<Sidecar> {
    let explicit = std::env::var_os("INFOHUB_BIN").map(PathBuf::from);
    let exe_dir = std::env::current_exe()
        .ok()
        .and_then(|p| p.parent().map(PathBuf::from));
    let binary = sidecar::resolve_binary(explicit.as_deref(), exe_dir.as_deref())?;
    let cfg = SidecarConfig::new(binary, resolve_config_path(), port);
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

/// Build and run the InfoHub desktop application.
pub fn run() {
    let port = resolve_port();
    let start_hidden = std::env::args().any(|a| a == "--hidden");
    let spawned = start_sidecar_if_available(port);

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
            WebviewWindowBuilder::new(
                app,
                tray::MAIN_WINDOW_LABEL,
                WebviewUrl::External(target),
            )
            .title("InfoHub")
            .inner_size(1280.0, 840.0)
            .min_inner_size(420.0, 600.0)
            .visible(!start_hidden)
            .build()?;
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
