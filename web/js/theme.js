// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// Theme, ARK style presets (6 light/dark), and density controller.

import { iconSvg, readRawPref, writePref } from "./dom-core.js";

export const PRESETS = Object.freeze([
  { id: "linear-precision", label: "Linear Precision", desc: "Crisp borders & tight rhythm" },
  { id: "ark-classic", label: "ARK Classic", desc: "Balanced workbench surfaces" },
  { id: "soft-glass", label: "Soft Glass", desc: "Subtle glow & layered translucency" },
  { id: "editorial-paper", label: "Editorial Paper", desc: "Warm serif headings & calm spacing" },
  { id: "terminal-mono", label: "Terminal Mono", desc: "Monospace controls & crisp frames" },
  { id: "nordic-minimal", label: "Nordic Minimal", desc: "Flat hairline borders, quiet ink" },
]);

export const DENSITIES = Object.freeze(["compact", "default", "comfortable"]);

const PRESET_IDS = new Set(PRESETS.map((p) => p.id));

const MOON_PATHS = ["M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9Z"];
const SUN_PATHS = [
  ["circle", { cx: "12", cy: "12", r: "4" }],
  "M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41",
];

export function getTheme() {
  const saved = readRawPref("theme", "light");
  return saved === "dark" ? "dark" : "light";
}

export function getPreset() {
  const saved = readRawPref("stylePreset", "linear-precision");
  return PRESET_IDS.has(saved) ? saved : "linear-precision";
}

export function getDensity() {
  const saved = readRawPref("density", "default");
  return DENSITIES.includes(saved) ? saved : "default";
}

export function applyFavicon(theme) {
  if (typeof document === "undefined") return;
  const link = document.getElementById("app-favicon");
  const svg = document.getElementById("brand-logo-svg");
  if (!link || !svg) return;
  const clone = svg.cloneNode(true);
  clone.removeAttribute("id");
  clone.style.color = theme === "light" ? "#2563eb" : "#60a5fa";
  const serialized = new XMLSerializer().serializeToString(clone);
  link.href = `data:image/svg+xml,${encodeURIComponent(serialized)}`;
}

export function setTheme(theme) {
  const next = theme === "dark" ? "dark" : "light";
  if (typeof document !== "undefined") {
    document.documentElement.setAttribute("data-theme", next);
    const btn = document.getElementById("themeBtn");
    if (btn) btn.replaceChildren(iconSvg(next === "light" ? MOON_PATHS : SUN_PATHS));
    applyFavicon(next);
  }
  writePref("theme", next);
  globalThis.window?.pywebview?.api?.set_theme?.(next).catch(() => {});
  return next;
}

export function toggleTheme() {
  const current = typeof document !== "undefined"
    ? (document.documentElement.getAttribute("data-theme") || getTheme())
    : getTheme();
  return setTheme(current === "light" ? "dark" : "light");
}

export function setPreset(presetId) {
  const next = PRESET_IDS.has(presetId) ? presetId : "linear-precision";
  if (typeof document !== "undefined") {
    document.documentElement.setAttribute("data-style-active", "1");
    document.documentElement.setAttribute("data-style-preset", next);
    if (next === "soft-glass") {
      document.documentElement.setAttribute("data-surface-blur", "on");
    } else {
      document.documentElement.removeAttribute("data-surface-blur");
    }
  }
  writePref("stylePreset", next);
  return next;
}

export function setDensity(density) {
  const next = DENSITIES.includes(density) ? density : "default";
  if (typeof document !== "undefined") {
    document.documentElement.setAttribute("data-density", next);
  }
  writePref("density", next);
  return next;
}

export function initTheme(urlTheme = null) {
  setPreset(getPreset());
  setDensity(getDensity());
  const theme = urlTheme === "dark" || urlTheme === "light" ? urlTheme : getTheme();
  return setTheme(theme);
}
