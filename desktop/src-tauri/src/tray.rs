// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
//! System tray icon, menu actions, and close-to-tray behavior for InfoHub desktop.

use std::sync::atomic::Ordering;
use std::thread;
use std::time::Duration;

use tauri::menu::{Menu, MenuItem, PredefinedMenuItem};
use tauri::tray::{MouseButton, MouseButtonState, TrayIcon, TrayIconBuilder, TrayIconEvent};
use tauri::{AppHandle, Manager, Runtime, Window, WindowEvent};

use crate::{sidecar, AppState};

pub const MENU_OPEN: &str = "open";
pub const MENU_SYNC: &str = "sync";
pub const MENU_QUIT: &str = "quit";
pub const MAIN_WINDOW_LABEL: &str = "main";

/// Show, unminimize, and focus the main InfoHub window.
pub fn show_main_window<R: Runtime>(app: &AppHandle<R>) {
    if let Some(window) = app.get_webview_window(MAIN_WINDOW_LABEL) {
        let _ = window.unminimize();
        let _ = window.show();
        let _ = window.set_focus();
    }
}

/// Intercept window close requests so closing hides InfoHub to the system tray.
pub fn handle_window_event(window: &Window, event: &WindowEvent) {
    if let WindowEvent::CloseRequested { api, .. } = event {
        let quitting = window
            .app_handle()
            .try_state::<AppState>()
            .map(|state| state.quitting.load(Ordering::SeqCst))
            .unwrap_or(false);
        if !quitting {
            api.prevent_close();
            let _ = window.hide();
        }
    }
}

fn trigger_sync_async(port: u16) {
    thread::spawn(move || {
        let _ = sidecar::loopback_request_ok("POST", port, "/api/sync", Duration::from_secs(5));
    });
}

fn quit_app<R: Runtime>(app: &AppHandle<R>) {
    if let Some(state) = app.try_state::<AppState>() {
        state.quitting.store(true, Ordering::SeqCst);
        if let Ok(mut guard) = state.sidecar.lock() {
            if let Some(mut proc_handle) = guard.take() {
                proc_handle.stop();
            }
        }
    }
    app.exit(0);
}

/// Create and register the InfoHub system tray icon and context menu.
pub fn build_tray<R: Runtime>(app: &AppHandle<R>) -> tauri::Result<TrayIcon<R>> {
    let open_item = MenuItem::with_id(app, MENU_OPEN, "Open InfoHub", true, None::<&str>)?;
    let sync_item = MenuItem::with_id(app, MENU_SYNC, "Sync now", true, None::<&str>)?;
    let sep = PredefinedMenuItem::separator(app)?;
    let quit_item = MenuItem::with_id(app, MENU_QUIT, "Quit InfoHub", true, None::<&str>)?;
    let menu = Menu::with_items(app, &[&open_item, &sync_item, &sep, &quit_item])?;

    let icon = match app.default_window_icon() {
        Some(icon) => icon.clone(),
        None => tauri::image::Image::from_bytes(include_bytes!("../icons/icon.png"))?,
    };

    TrayIconBuilder::with_id("infohub-tray")
        .icon(icon)
        .tooltip("InfoHub")
        .menu(&menu)
        .show_menu_on_left_click(false)
        .on_menu_event(|app, event| match event.id().as_ref() {
            MENU_OPEN => show_main_window(app),
            MENU_SYNC => {
                if let Some(state) = app.try_state::<AppState>() {
                    trigger_sync_async(state.port);
                }
            }
            MENU_QUIT => quit_app(app),
            _ => {}
        })
        .on_tray_icon_event(|tray, event| {
            if let TrayIconEvent::Click {
                button: MouseButton::Left,
                button_state: MouseButtonState::Up,
                ..
            } = event
            {
                show_main_window(tray.app_handle());
            }
        })
        .build(app)
}
