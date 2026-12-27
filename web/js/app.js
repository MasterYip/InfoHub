// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// Info Hub application shell: topbar, appearance popover, sync loop, health banner, shortcuts.

import { api, checkHealth, getSyncState, triggerSync } from "./api.js";
import { $, el } from "./dom-core.js";
import { _t, getLang, setLang, viewName } from "./i18n.js";
import { openUnit } from "./components/float-card.js";
import { navigate, renderCurrent, setChromeSync } from "./router.js";
import { scopeNow, setExploreView, setScope, setTab, state } from "./state.js";
import { DENSITIES, PRESETS, getDensity, getPreset, getTheme, initTheme, setDensity, setPreset, setTheme, toggleTheme } from "./theme.js";
import { setStatusText, showToast } from "./toast.js";

let syncTimer = null;
let syncVersion = 0;
let webBuild = null;
let appearancePop = null;

function drawTabs() {
  const tabsEl = $("tabs");
  if (!tabsEl) return;
  const items = state.viewerMode
    ? [["explore", _t("Explore")]]
    : [
        ["today", _t("Today")],
        ["explore", _t("Explore")],
        ["groups", _t("Groups")],
        ["live", _t("Live")],
        ...state.views.map((v, i) => [`view${i}`, viewName(v)]),
      ];
  tabsEl.replaceChildren(
    ...items.map(([key, label]) => el("button", {
      type: "button",
      role: "tab",
      class: `tab${state.tab === key ? " on" : ""}`,
      "aria-selected": String(state.tab === key),
      onclick: () => navigate(key, { keepScroll: false }),
    }, label)),
  );
  document.querySelectorAll("#navIcons [data-tab]").forEach((btn) => {
    const active = btn.dataset.tab === state.tab;
    btn.classList.toggle("on", active);
    if (active) btn.setAttribute("aria-current", "page");
    else btn.removeAttribute("aria-current");
  });
}

function drawScope() {
  const host = $("scopeToggle");
  if (!host) return;
  if (state.viewerMode || !["today", "explore"].includes(state.tab)) {
    host.replaceChildren();
    host.style.display = "none";
    return;
  }
  host.style.display = "";
  const makeBtn = (value, label, title) => el("button", {
    type: "button",
    class: scopeNow() === value ? "on" : "",
    title,
    "aria-pressed": String(scopeNow() === value),
    onclick: () => {
      setScope(value);
      drawScope();
      renderCurrent(true);
    },
  }, label);
  host.replaceChildren(
    makeBtn("mine", _t("For me"), _t("Only what concerns you: @mentions, direct chats, your own messages, your names, homework and deadlines, and anything you marked as for me")),
    makeBtn("all", _t("Everything"), _t("Every chat you follow")),
  );
}

function positionAppearance(pop, anchor) {
  if (!pop || !anchor || !anchor.isConnected) return;
  const rect = anchor.getBoundingClientRect();
  const pw = pop.offsetWidth || 320;
  const ph = pop.offsetHeight || 280;
  const vw = document.documentElement.clientWidth || globalThis.innerWidth || 1024;
  const vh = document.documentElement.clientHeight || globalThis.innerHeight || 768;
  const left = Math.max(8, Math.min(rect.right - pw, vw - pw - 8));
  const below = rect.bottom + 8;
  pop.style.left = `${left}px`;
  pop.style.top = `${Math.max(8, Math.min(below, vh - ph - 8))}px`;
}

function closeAppearance() {
  appearancePop?.remove();
  appearancePop = null;
  $("paletteBtn")?.setAttribute("aria-expanded", "false");
}

function openAppearance(anchor) {
  if (appearancePop) {
    closeAppearance();
    return;
  }
  const pop = el("div", { class: "appearance-popover popover", role: "dialog", "aria-label": _t("Appearance") });
  const paint = () => {
    const curTheme = getTheme();
    const curPreset = getPreset();
    const curDensity = getDensity();
    pop.replaceChildren(
      el("div", { class: "fp-head" }, el("span", { class: "fp-title" }, _t("Appearance")), el("button", { type: "button", class: "btn ghost sm", onclick: closeAppearance }, _t("Close"))),
      el(
        "div",
        { class: "fp-group" },
        el("div", { class: "fp-label" }, _t("Theme")),
        el(
          "div",
          { class: "fp-row" },
          ...[["light", "Light"], ["dark", "Dark"]].map(([val, lbl]) => el("button", {
            type: "button",
            class: `chip${curTheme === val ? " on" : ""}`,
            onclick: () => { setTheme(val); paint(); },
          }, _t(lbl))),
        ),
      ),
      el(
        "div",
        { class: "fp-group" },
        el("div", { class: "fp-label" }, _t("Style preset")),
        el(
          "div",
          { class: "preset-grid" },
          ...PRESETS.map((preset) => el("button", {
            type: "button",
            class: `preset-btn${curPreset === preset.id ? " on" : ""}`,
            onclick: () => { setPreset(preset.id); paint(); },
          }, el("strong", {}, _t(preset.label)), el("span", {}, _t(preset.desc)))),
        ),
      ),
      el(
        "div",
        { class: "fp-group", style: "margin-bottom:0" },
        el("div", { class: "fp-label" }, _t("Density")),
        el(
          "div",
          { class: "fp-row" },
          ...DENSITIES.map((d) => el("button", {
            type: "button",
            class: `chip${curDensity === d ? " on" : ""}`,
            onclick: () => { setDensity(d); paint(); },
          }, _t(d[0].toUpperCase() + d.slice(1)))),
        ),
      ),
    );
  };
  paint();
  document.body.appendChild(pop);
  positionAppearance(pop, anchor);
  appearancePop = pop;
  anchor.setAttribute("aria-expanded", "true");
}

function showSyncState(job = {}) {
  const btn = $("poll");
  const lbl = $("pollLabel");
  if (!btn) return;
  const running = job.status === "running";
  btn.disabled = running;
  btn.classList.toggle("is-syncing", running);
  const text = _t(running ? "Syncing..." : "Sync now");
  const title = _t(running ? "Sync is running in the background" : "Sync messages");
  if (lbl) lbl.textContent = text;
  btn.title = title;
  btn.setAttribute("aria-label", title);
  if (running) setStatusText(_t("syncing…"));
  else if (job.status === "failed") setStatusText(_t("sync failed: {error}", { error: job.error || "" }));
  else if (job.status === "completed") setStatusText(_t("sync complete — current view kept"));
  clearTimeout(syncTimer);
  if (running) syncTimer = setTimeout(pollSyncStatus, 1000);
}

async function pollSyncStatus() {
  const version = ++syncVersion;
  try {
    const job = await getSyncState();
    if (version !== syncVersion) return;
    if (job?.error && !job.status) throw new Error(job.error);
    showSyncState(job);
  } catch (err) {
    if (version !== syncVersion) return;
    setStatusText(_t("sync status unavailable: {error}", { error: err.message }));
    syncTimer = setTimeout(pollSyncStatus, 3000);
  }
}

async function checkDashboardBuild() {
  if (state.viewerMode) return;
  try {
    const health = await checkHealth();
    if (!health?.web) return;
    if (!webBuild) {
      webBuild = health.web;
      return;
    }
    if (health.web === webBuild || $("update-banner")) return;
    const banner = el(
      "div",
      { id: "update-banner", class: "update-banner", role: "alert" },
      el("span", {}, _t("Info Hub was updated.")),
      el("button", { type: "button", class: "btn primary sm", onclick: () => location.reload() }, _t("Reload")),
      el("button", { type: "button", class: "btn ghost sm", title: _t("Dismiss"), onclick: () => banner.remove() }, "✕"),
    );
    document.body.appendChild(banner);
  } catch {
    // ignore transient offline checks
  }
}

function bindDesktopShell() {
  const TAURI_RESIZE = {
    n: "North",
    s: "South",
    e: "East",
    w: "West",
    ne: "NorthEast",
    nw: "NorthWest",
    se: "SouthEast",
    sw: "SouthWest",
  };
  const tauriInvoke = () => globalThis.window?.__TAURI_INTERNALS__?.invoke;

  const setMaximizedUI = (maximized) => {
    document.documentElement.toggleAttribute("data-maximized", !!maximized);
    const maxBtn = document.querySelector('[data-window-action="maximize"]');
    if (maxBtn) {
      const lbl = _t(maximized ? "Restore" : "Maximize");
      maxBtn.title = lbl;
      maxBtn.setAttribute("aria-label", lbl);
    }
  };

  const syncTauriMaximized = async () => {
    const invoke = tauriInvoke();
    if (!invoke) return;
    try {
      const maximized = await invoke("plugin:window|is_maximized", { label: "main" });
      setMaximizedUI(!!maximized);
    } catch {
      // ignore if window is closing or IPC unavailable
    }
  };

  const desktopWindowAction = async (action) => {
    const invoke = tauriInvoke();
    if (invoke) {
      try {
        if (action === "minimize") {
          await invoke("plugin:window|minimize", { label: "main" });
        } else if (action === "maximize") {
          await invoke("plugin:window|toggle_maximize", { label: "main" });
          await syncTauriMaximized();
        } else if (action === "close") {
          await invoke("plugin:window|close", { label: "main" });
        } else if (action === "drag") {
          await invoke("plugin:window|start_dragging", { label: "main" });
        } else if (action.startsWith("resize-")) {
          const dir = TAURI_RESIZE[action.slice(7)];
          if (dir) await invoke("plugin:window|start_resize_dragging", { label: "main", value: dir });
        }
      } catch {
        // ignore transient window IPC errors
      }
      return;
    }
    const result = await globalThis.window?.pywebview?.api?.window_action?.(action).catch(() => null);
    if (!result?.ok) return;
    setMaximizedUI(!!result.maximized);
  };

  const mountResizeEdges = () => {
    if (document.querySelector(".window-edge")) return;
    for (const edge of Object.keys(TAURI_RESIZE)) {
      const grip = el("div", { class: "window-edge", dataset: { edge } });
      grip.onmousedown = (e) => {
        if (e.button === 0) {
          e.preventDefault();
          desktopWindowAction(`resize-${edge}`);
        }
      };
      document.body.appendChild(grip);
    }
  };

  const isDragTarget = (target) => {
    if (!target || typeof target.matches !== "function") return false;
    if (target.closest?.("button,input,select,textarea,a,.window-controls,#scopeToggle,#searchWrap,#navIcons,#langSwitch,.logout-form")) return false;
    return !!target.closest?.("#app-brand") || target.matches("#topbar,#tabs,.top-spacer,#status,.hdr-sep");
  };

  document.querySelector(".window-controls")?.addEventListener("click", (e) => {
    const action = e.target.closest("[data-window-action]")?.dataset.windowAction;
    if (action) desktopWindowAction(action);
  });

  const topbar = $("topbar");
  let pendingBrandDrag = null;
  let suppressBrandClick = false;
  topbar?.addEventListener("mousedown", (e) => {
    if (e.button !== 0 || !document.documentElement.hasAttribute("data-desktop")) return;
    if (!isDragTarget(e.target)) return;
    if (e.detail === 2) {
      e.preventDefault();
      pendingBrandDrag = null;
      desktopWindowAction("maximize");
      return;
    }
    if (e.target.closest?.("#app-brand")) {
      // Allow clicking #app-brand to go Home; start native drag only after moving >3px.
      pendingBrandDrag = { x: e.clientX, y: e.clientY };
      return;
    }
    e.preventDefault();
    desktopWindowAction("drag");
  });
  addEventListener("mousemove", (e) => {
    if (!pendingBrandDrag) return;
    if ((e.buttons & 1) === 0) {
      pendingBrandDrag = null;
      return;
    }
    if (Math.hypot(e.clientX - pendingBrandDrag.x, e.clientY - pendingBrandDrag.y) > 3) {
      pendingBrandDrag = null;
      suppressBrandClick = true;
      desktopWindowAction("drag");
    }
  });
  addEventListener("mouseup", () => {
    pendingBrandDrag = null;
    if (suppressBrandClick) {
      setTimeout(() => { suppressBrandClick = false; }, 0);
    }
  });
  $("app-brand")?.addEventListener("click", (e) => {
    if (suppressBrandClick) {
      e.preventDefault();
      e.stopImmediatePropagation();
      suppressBrandClick = false;
    }
  }, true);

  if (tauriInvoke()) {
    document.documentElement.setAttribute("data-desktop", "true");
    mountResizeEdges();
    syncTauriMaximized();
    let resizeTimer = 0;
    addEventListener("resize", () => {
      clearTimeout(resizeTimer);
      resizeTimer = setTimeout(syncTauriMaximized, 80);
    });
  }

  addEventListener("pywebviewready", () => {
    document.documentElement.setAttribute("data-desktop", "true");
    globalThis.window?.pywebview?.api?.set_theme?.(getTheme()).catch(() => {});
    mountResizeEdges();
  });
}

function seedDemoChat() {
  state.chat = [
    { role: "user", content: "What are my deadlines this week, and what's the main thing happening in MimicNet?" },
    {
      role: "assistant",
      cost: 0.0094,
      changes: [],
      content:
        "**This week's deadline**\n- Submit the workshop paper draft [[u:34]] — flagged as high importance in [[g:Robotics RL & Control]].\n\n"
        + "**MimicNet right now**\nThe big active thread is *MimicNet reproduction and cross-domain transfer* [[u:7]] — the group is reproducing the "
        + "motion-imitation method and checking where it transfers. Two concrete follow-ups:\n"
        + "1. Compare the two retargeting implementations and note the trade-offs [[u:12]] ([[p:Diego]])\n"
        + "2. The merge decision was made: fold the RGMT-style variant into the main repo.\n\n"
        + "Also worth a look: the action-plan-then-distill idea [[u:6]] from the world-model thread.",
    },
  ];
}

function bindEvents() {
  $("app-brand")?.addEventListener("click", () => navigate(state.viewerMode ? "explore" : "today"));
  $("app-brand")?.addEventListener("keydown", (e) => {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      navigate(state.viewerMode ? "explore" : "today");
    }
  });

  $("tabs")?.addEventListener("wheel", (e) => {
    const tabs = $("tabs");
    if (e.deltaY && tabs.scrollWidth > tabs.clientWidth) {
      tabs.scrollLeft += e.deltaY;
      e.preventDefault();
    }
  }, { passive: false });

  $("navIcons")?.addEventListener("click", (e) => {
    const tab = e.target.closest("[data-tab]")?.dataset.tab;
    if (tab) navigate(tab);
  });

  $("langSwitch")?.addEventListener("click", (e) => {
    const lang = e.target.closest("[data-lang]")?.dataset.lang;
    if (lang && lang !== getLang()) {
      setLang(lang);
      drawTabs();
      drawScope();
      renderCurrent(true);
    }
  });

  $("themeBtn")?.addEventListener("click", () => toggleTheme());
  $("paletteBtn")?.addEventListener("click", (e) => {
    e.stopPropagation();
    openAppearance(e.currentTarget);
  });

  document.addEventListener("pointerdown", (e) => {
    if (appearancePop && !e.target?.closest?.(".appearance-popover") && !e.target?.closest?.("#paletteBtn")) {
      closeAppearance();
    }
  }, true);
  addEventListener("resize", () => {
    if (!appearancePop) return;
    const btn = $("paletteBtn");
    if (btn?.isConnected) positionAppearance(appearancePop, btn);
    else closeAppearance();
  });

  $("poll")?.addEventListener("click", async () => {
    const version = ++syncVersion;
    clearTimeout(syncTimer);
    const btn = $("poll");
    btn.disabled = true;
    btn.classList.add("is-syncing");
    try {
      const job = await triggerSync();
      if (version !== syncVersion) return;
      if (job?.error && !job.status) throw new Error(job.error);
      showSyncState(job);
    } catch (err) {
      if (version !== syncVersion) return;
      showToast(_t("sync request failed: {error}", { error: err.message }), { tone: "error" });
      btn.disabled = false;
      btn.classList.remove("is-syncing");
    }
  });

  $("q")?.addEventListener("keydown", (e) => {
    if (e.key !== "Enter") return;
    const q = e.currentTarget.value.trim();
    if (!q) {
      navigate(state.tab === "search" ? "today" : state.tab);
      return;
    }
    navigate("search", { query: q, keepScroll: false });
  });

  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && appearancePop) closeAppearance();
    if (e.repeat) return;
    if (e.key === "F5" || (e.ctrlKey && (e.key === "r" || e.key === "R"))) {
      e.preventDefault();
      location.reload();
      return;
    }
    if (e.key === "/" && !e.ctrlKey && !e.metaKey && !e.altKey && !state.viewerMode) {
      const tag = document.activeElement?.tagName;
      const editable = document.activeElement?.isContentEditable;
      if (tag !== "INPUT" && tag !== "TEXTAREA" && tag !== "SELECT" && !editable) {
        e.preventDefault();
        $("q")?.focus();
      }
    }
  });

  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) checkDashboardBuild();
  });
}

async function boot() {
  const params = new URLSearchParams(location.search);
  initTheme(params.get("theme"));
  setLang(getLang());

  if (state.viewerMode) {
    document.body.classList.add("viewer-mode");
    state.tab = "explore";
    state.scope = "all";
    document.title = _t("Info Hub Viewer");
  }
  if (params.get("scope")) setScope(params.get("scope"));
  const urlView = params.get("view");
  if (urlView === "graph" || urlView === "list" || urlView === "gantt") setExploreView(urlView);
  if (params.get("demo") === "chat") seedDemoChat();

  setChromeSync(() => {
    drawTabs();
    drawScope();
  });
  bindEvents();
  bindDesktopShell();

  if (!state.viewerMode) pollSyncStatus();

  try {
    const views = await api("/api/views");
    state.views = Array.isArray(views) ? views : [];
  } catch {
    state.views = [];
  }

  const tab0 = params.get("tab");
  if (tab0 && !state.viewerMode) {
    setTab(tab0 === "todos" || tab0 === "calendar" ? "today" : tab0);
  }

  await renderCurrent(false);

  const unitParam = params.get("unit");
  if (unitParam && /^\d+$/.test(unitParam) && !state.viewerMode) {
    await openUnit(Number(unitParam), { x: Math.max(8, (globalThis.innerWidth || 800) / 2 - 200), y: 100 });
  }

  setInterval(() => {
    if (document.hidden || state.tab === "settings") return;
    if (document.activeElement?.closest?.("input,textarea,select,[contenteditable=true],.tag-editor,.unit-menu,.unit-dialog,.fp-popover,.float-card")) {
      return;
    }
    renderCurrent(true);
  }, 120000);

  checkDashboardBuild();
  setInterval(checkDashboardBuild, 20000);
}

boot();
