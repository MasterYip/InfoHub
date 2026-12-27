// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// Floating unit detail cards, hover link previews & linked plain-text parser.

import { api } from "../api.js";
import { el, isHttpUrl } from "../dom-core.js";
import { _t } from "../i18n.js";
import { setStatusText } from "../toast.js";

const MOUSE = { x: 400, y: 160 };
let unitCardVersion = 0;
let previewTimer = null;
let cardObserver = null;
let unitRenderer = null;
let listenersBound = false;

export function setUnitRenderer(fn) {
  unitRenderer = typeof fn === "function" ? fn : null;
}

function ensureGlobalListeners() {
  if (listenersBound || typeof document === "undefined" || typeof addEventListener !== "function") return;
  listenersBound = true;
  MOUSE.x = (globalThis.innerWidth || 800) / 2;
  addEventListener("mousemove", (e) => {
    MOUSE.x = e.clientX;
    MOUSE.y = e.clientY;
  }, { passive: true });
  addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
      closeUnitCards();
      closeHoverWebsite();
    }
  });
  for (const event of ["pointerdown", "focusin", "wheel"]) {
    document.addEventListener(event, (e) => {
      if (!e.target?.closest?.(".float-card")) closeUnitCards();
      if (!e.target?.closest?.(".preview-link") || event === "wheel") closeHoverWebsite();
    }, { capture: true, passive: true });
  }
  addEventListener("blur", closeUnitCards);
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) {
      closeUnitCards();
      closeHoverWebsite();
    }
  });
  addEventListener("resize", () => {
    document.querySelectorAll(".float-card").forEach((card) => fitUnitCard(card));
  });
  if (typeof ResizeObserver !== "undefined") {
    cardObserver = new ResizeObserver((entries) => {
      for (const { target } of entries) {
        if (target.isConnected) fitUnitCard(target);
      }
    });
  }
}

export function fitUnitCard(card, left = parseFloat(card.style.left) || 8, top = parseFloat(card.style.top) || 8) {
  const bounds = card.getBoundingClientRect();
  const width = document.documentElement.clientWidth || globalThis.innerWidth || 1024;
  const height = document.documentElement.clientHeight || globalThis.innerHeight || 768;
  card.style.left = `${Math.max(8, Math.min(left, width - bounds.width - 8))}px`;
  card.style.top = `${Math.max(8, Math.min(top, height - bounds.height - 8))}px`;
}

export function closeUnitCards() {
  clearTimeout(previewTimer);
  ++unitCardVersion;
  cardObserver?.disconnect();
  if (typeof document !== "undefined") {
    document.querySelectorAll(".float-card").forEach((card) => card.remove());
  }
}

export function closeHoverWebsite() {
  globalThis.window?.pywebview?.api?.close_hover_preview?.().catch(() => {});
}

export async function openWebsite(url, hover = null) {
  let parsed;
  try {
    parsed = url instanceof URL ? url : new URL(url, globalThis.location?.href || "http://localhost");
  } catch {
    return;
  }
  if ((parsed.protocol !== "http:" && parsed.protocol !== "https:") || parsed.username || parsed.password) return;
  closeUnitCards();
  if (globalThis.window?.pywebview?.api?.open_preview) {
    try {
      const result = await globalThis.window.pywebview.api.open_preview(parsed.href, hover);
      if (!result?.ok) setStatusText(_t("Could not open preview window."));
    } catch {
      setStatusText(_t("Could not open preview window."));
    }
    return;
  }
  globalThis.window?.open?.(parsed.href, "_blank", "popup=yes,width=1000,height=760,resizable=yes,scrollbars=yes,noopener,noreferrer");
}

export async function openUnit(id, anchor) {
  ensureGlobalListeners();
  closeUnitCards();
  const version = unitCardVersion;
  const targetAnchor = anchor || { x: MOUSE.x, y: MOUSE.y };
  let full = null;
  let fetchErr = null;
  try {
    full = await api(`/api/unit/${id}`);
  } catch (err) {
    fetchErr = err;
  }
  if (version !== unitCardVersion) return;
  const card = el("div", { class: "float-card", tabindex: "-1" });
  const grip = el("span", { class: "fc-grip", title: _t("Drag to move") }, "⠿");
  const body = fetchErr
    ? el("div", { class: "status", role: "alert" }, _t("Unit {id} is not available.", { id }), fetchErr?.message ? ` (${fetchErr.message})` : "")
    : (full && !full.error
      ? (unitRenderer ? unitRenderer(full, { inFloat: true }) : el("div", {}, full.title || String(id)))
      : el("div", { class: "status", role: "status" }, _t("Unit {id} is not available.", { id })));
  card.append(
    el("div", { class: "fc-bar" }, grip, el("button", { type: "button", class: "b float-close", "aria-label": _t("Close"), onclick: closeUnitCards }, "✕")),
    body,
  );
  document.body.appendChild(card);
  fitUnitCard(card, targetAnchor.x + 14, targetAnchor.y - 12);
  card.focus({ preventScroll: true });
  cardObserver?.observe(card);
  grip.onmousedown = (e) => {
    e.preventDefault();
    const ox = e.clientX - card.offsetLeft;
    const oy = e.clientY - card.offsetTop;
    const onMove = (ev) => {
      if (card.isConnected) fitUnitCard(card, ev.clientX - ox, ev.clientY - oy);
      else onUp();
    };
    const onUp = () => {
      removeEventListener("mousemove", onMove);
      removeEventListener("mouseup", onUp);
      removeEventListener("blur", onUp);
    };
    addEventListener("mousemove", onMove);
    addEventListener("mouseup", onUp);
    addEventListener("blur", onUp);
  };
}

export function previewLink(value, label = value) {
  ensureGlobalListeners();
  if (!isHttpUrl(value)) return document.createTextNode(String(label ?? value ?? ""));
  const baseHref = globalThis.location?.href || "http://localhost/";
  const origin = globalThis.location?.origin || new URL(baseHref).origin;
  const url = new URL(value, baseHref);
  const localUnit = url.origin === origin
    ? (url.searchParams.get("unit") || url.pathname.match(/^\/api\/unit\/(\d+)$/)?.[1])
    : null;
  const internal = !!(localUnit && /^\d+$/.test(localUnit));
  const link = el("a", { href: url.href, target: "_blank", rel: "noopener noreferrer" }, String(label ?? value));

  const show = (hover = false) => {
    const bounds = link.getBoundingClientRect();
    const anchor = { x: bounds.left, y: bounds.bottom + 8 };
    if (internal) {
      openUnit(Number(localUnit), anchor);
    } else if (url.origin !== origin) {
      const rect = wrap.getBoundingClientRect();
      openWebsite(url, hover ? {
        left: rect.left - MOUSE.x,
        top: rect.top - MOUSE.y,
        right: rect.right - MOUSE.x,
        bottom: rect.bottom - MOUSE.y,
        scale: globalThis.devicePixelRatio || 1,
      } : null);
    }
  };

  if (internal || url.origin !== origin) {
    link.onclick = (e) => {
      if (!e.ctrlKey && !e.metaKey && !e.shiftKey && e.button === 0) {
        e.preventDefault();
        show(false);
      }
    };
  }
  if (!internal && url.origin === origin) return link;

  const wrap = el(
    "span",
    { class: "preview-link" },
    link,
    el("button", {
      type: "button",
      class: "link-preview-trigger",
      title: _t("Preview link"),
      "aria-label": _t("Preview {label}", { label }),
      onclick: () => show(false),
    }, "↗"),
  );
  wrap.onmouseenter = () => {
    if (internal && wrap.closest?.(".float-card")) return;
    if (internal || globalThis.window?.pywebview?.api?.open_preview) {
      clearTimeout(previewTimer);
      previewTimer = setTimeout(() => {
        if (wrap.isConnected && wrap.matches?.(":hover")) show(true);
      }, 450);
    }
  };
  wrap.onmouseleave = () => clearTimeout(previewTimer);
  return wrap;
}

export function linkedText(text) {
  const frag = document.createDocumentFragment();
  const str = String(text ?? "");
  const re = /https?:\/\/[^\s<>"\u3000-\u303f\uff00-\uffef\u2018-\u201f]+/gi;
  let last = 0;
  for (const match of str.matchAll(re)) {
    const cleaned = match[0].replace(/[.,;:!?\])}]+$/, "");
    frag.append(str.slice(last, match.index), previewLink(cleaned));
    last = match.index + cleaned.length;
  }
  frag.append(str.slice(last));
  return frag;
}
