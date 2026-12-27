// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// Context menu for InfoHub unit cards & graph/gantt nodes.

import { saveUnit } from "../api.js";
import { copyText, el, safeLink } from "../dom-core.js";
import { _t } from "../i18n.js";
import { state } from "../state.js";
import { showToast } from "../toast.js";
import { arkMenuItem } from "./ark-push.js";
import { closeUnitCards, openUnit } from "./float-card.js";
import { editUnit } from "./unit-edit.js";

let activeMenu = null;
let activeResizeObserver = null;
let afterActionHandler = null;
let listenersBound = false;

export function clampFixedRect({ x, y, width, height, viewportWidth, viewportHeight, pad = 8 }) {
  const maxLeft = Math.max(pad, viewportWidth - width - pad);
  const maxTop = Math.max(pad, viewportHeight - height - pad);
  return {
    left: Math.max(pad, Math.min(x, maxLeft)),
    top: Math.max(pad, Math.min(y, maxTop)),
  };
}

function clampMenuToViewport(menu, anchorX = null, anchorY = null) {
  if (!menu) return;
  const bounds = menu.getBoundingClientRect();
  const vw = document.documentElement.clientWidth || globalThis.innerWidth || 1024;
  const vh = document.documentElement.clientHeight || globalThis.innerHeight || 768;
  const x = anchorX ?? (Number.isFinite(parseFloat(menu.style.left)) ? parseFloat(menu.style.left) : bounds.left);
  const y = anchorY ?? (Number.isFinite(parseFloat(menu.style.top)) ? parseFloat(menu.style.top) : bounds.top);
  const { left, top } = clampFixedRect({
    x,
    y,
    width: bounds.width,
    height: bounds.height,
    viewportWidth: vw,
    viewportHeight: vh,
    pad: 8,
  });
  menu.style.left = `${left}px`;
  menu.style.top = `${top}px`;
}

export function setMenuRefreshHandler(fn) {
  afterActionHandler = typeof fn === "function" ? fn : null;
}

export function closeUnitMenu() {
  activeResizeObserver?.disconnect();
  activeResizeObserver = null;
  activeMenu?.remove();
  activeMenu = null;
}

function bindGlobalDismiss() {
  if (listenersBound || typeof document === "undefined" || typeof addEventListener !== "function") return;
  listenersBound = true;
  document.addEventListener("pointerdown", (e) => {
    if (!e.target?.closest?.(".unit-menu")) closeUnitMenu();
  }, true);
  document.addEventListener("scroll", (e) => {
    if (!e.target?.closest?.(".unit-menu")) closeUnitMenu();
  }, true);
  addEventListener("blur", closeUnitMenu);
  addEventListener("resize", closeUnitMenu);
}

export function showUnitMenu(e, unit, { onRefresh } = {}) {
  bindGlobalDismiss();
  if (state.viewerMode || e.target?.closest?.("input,textarea,[contenteditable=true]")) return;
  e.preventDefault();
  e.stopPropagation();
  closeUnitMenu();

  const refresh = onRefresh || afterActionHandler;
  const mutate = async (changes) => {
    await saveUnit(unit.id, changes);
    closeUnitCards();
    await refresh?.();
  };

  const menu = el("div", { class: "unit-menu", role: "menu", "aria-label": _t("Unit actions") });
  activeMenu = menu;
  const errorBox = el("div", { class: "unit-error", role: "alert" });

  const addItem = (label, fn) => {
    menu.appendChild(el("button", {
      type: "button",
      role: "menuitem",
      onclick: async (ev) => {
        const btn = ev.currentTarget;
        btn.disabled = true;
        try {
          await fn();
          closeUnitMenu();
        } catch (err) {
          errorBox.textContent = err.message;
          btn.disabled = false;
        }
      },
    }, label));
  };

  addItem(_t("Edit"), () => editUnit(unit.id, { onSaved: refresh }));
  addItem(_t("View details"), () => openUnit(unit.id, { x: e.clientX, y: e.clientY }));
  menu.appendChild(el("div", { class: "unit-menu-sep" }));
  addItem(_t(unit.status === "open" ? "Mark done" : "Reopen"), () => mutate({ status: unit.status === "open" ? "done" : "open" }));
  if (unit.status !== "dropped") addItem(_t("Ignore"), () => mutate({ status: "dropped" }));
  addItem(_t(unit.for_me ? "Not for me" : "Mark as for me"), () => mutate({ for_me: !unit.for_me }));
  if (unit.for_me_pinned != null) {
    addItem(_t('Detect "for me" automatically'), () => mutate({ for_me: null }));
  }
  menu.appendChild(el("div", { class: "unit-menu-sep" }));
  const reposition = () => clampMenuToViewport(menu);
  arkMenuItem(menu, unit, { onLayoutChange: reposition });
  menu.appendChild(el("div", { class: "unit-menu-sep" }));
  addItem(_t("Copy link"), async () => {
    const url = new URL(globalThis.location.href);
    url.search = "";
    url.searchParams.set("unit", String(unit.id));
    const ok = await copyText(url.href);
    showToast(_t(ok ? "✓ copied" : "Copy failed"), { tone: ok ? "ok" : "error", duration: 1500 });
  });
  const sourceLink = safeLink(unit.open_link);
  if (sourceLink) {
    addItem(_t("Open source"), () => {
      globalThis.window?.open?.(sourceLink, "_blank", "noopener,noreferrer");
    });
  }
  menu.appendChild(errorBox);
  document.body.appendChild(menu);

  clampMenuToViewport(menu, e.clientX, e.clientY);
  if (typeof ResizeObserver === "function") {
    activeResizeObserver = new ResizeObserver(() => clampMenuToViewport(menu));
    activeResizeObserver.observe(menu);
  }
  menu.querySelector("button")?.focus();

  menu.onkeydown = (ev) => {
    const buttons = [...menu.querySelectorAll("button:not(:disabled)")].filter((b) => (
      b.offsetParent !== null && !b.closest?.("[hidden]")
    ));
    if (!buttons.length) return;
    const idx = buttons.indexOf(document.activeElement);
    if (["ArrowDown", "ArrowUp", "Home", "End"].includes(ev.key)) {
      ev.preventDefault();
      const target = ev.key === "Home"
        ? 0
        : ev.key === "End"
          ? buttons.length - 1
          : (idx + (ev.key === "ArrowDown" ? 1 : -1) + buttons.length) % buttons.length;
      buttons[target]?.focus();
    } else if (ev.key === "Escape") {
      closeUnitMenu();
    }
  };
}
