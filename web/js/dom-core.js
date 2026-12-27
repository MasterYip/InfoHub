// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// Leaf DOM & utility helpers — zero relative imports.

export const SRC_LABEL = Object.freeze({
  lark: "LK",
  linkedin: "in",
  x: "X",
  instagram: "IG",
  whatsapp: "WA",
  slack: "SL",
  telegram: "TG",
});

export const KIND_COLOR = Object.freeze({
  topic: "#3b82f6",
  todo: "#ef4444",
  event: "#a855f7",
  decision: "#f59e0b",
  question: "#eab308",
  announcement: "#14b8a6",
  resource: "#10b981",
  digest: "#64748b",
  note: "#94a3b8",
});

export function kColor(kind) {
  return KIND_COLOR[kind] || "#94a3b8";
}

export function $(id) {
  return document.getElementById(id);
}

/**
 * Safe hyperscript element builder. Text is always appended as Text nodes,
 * never parsed as HTML.
 */
export function el(tag, attrs = {}, ...kids) {
  const node = document.createElement(tag);
  if (attrs && typeof attrs === "object") {
    for (const [key, val] of Object.entries(attrs)) {
      if (val == null || val === false) continue;
      if (key === "class") {
        node.className = val;
      } else if (key === "dataset" && typeof val === "object") {
        for (const [dk, dv] of Object.entries(val)) {
          if (dv != null && dv !== false) node.dataset[dk] = String(dv);
        }
      } else if (key === "style" && typeof val === "object") {
        Object.assign(node.style, val);
      } else if (key.startsWith("on") && typeof val === "function") {
        node[key.toLowerCase()] = val;
      } else if (val === true && (key === "checked" || key === "disabled" || key === "selected" || key === "open" || key === "hidden" || key === "required" || key === "readonly")) {
        node[key] = true;
      } else {
        node.setAttribute(key, String(val));
      }
    }
  }
  appendChildren(node, kids);
  return node;
}

export const h = el;

function appendChildren(parent, items) {
  for (const item of items) {
    if (item == null || item === false) continue;
    if (Array.isArray(item)) {
      appendChildren(parent, item);
    } else if (typeof Node !== "undefined" && item instanceof Node) {
      parent.appendChild(item);
    } else if (item && typeof item === "object" && "nodeType" in item) {
      parent.appendChild(item);
    } else {
      parent.appendChild(document.createTextNode(String(item)));
    }
  }
}

export function svgNode(tag, attrs = {}, text = null) {
  const node = document.createElementNS("http://www.w3.org/2000/svg", tag);
  if (attrs && typeof attrs === "object") {
    for (const [key, val] of Object.entries(attrs)) {
      if (val != null && val !== false) node.setAttribute(key, String(val));
    }
  }
  if (text != null) node.appendChild(document.createTextNode(String(text)));
  return node;
}

export function iconSvg(paths, cls = "icon") {
  const svg = svgNode("svg", { viewBox: "0 0 24 24", class: cls, "aria-hidden": "true" });
  for (const spec of paths) {
    const [tag, attrs] = typeof spec === "string" ? ["path", { d: spec }] : spec;
    svg.appendChild(svgNode(tag, attrs));
  }
  return svg;
}

export function safeLink(url) {
  if (typeof url !== "string") return null;
  const trimmed = url.trim();
  return /^(https?:|lark:|feishu:)/i.test(trimmed) ? trimmed : null;
}

export function isHttpUrl(url) {
  try {
    const parsed = new URL(url, globalThis.location?.href || "http://localhost");
    return (parsed.protocol === "http:" || parsed.protocol === "https:") && !parsed.username && !parsed.password;
  } catch {
    return false;
  }
}

export function now() {
  return Date.now() / 1000;
}

export function fmt(ts, locale = "en-US") {
  if (!ts) return "";
  return new Date(ts * 1000).toLocaleString(locale, {
    month: "numeric",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
}

export function fmtTime(ts, locale = "en-US") {
  if (!ts) return "";
  return new Date(ts * 1000).toLocaleTimeString(locale, {
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}

export function dayKey(ts, locale = "en-US") {
  if (!ts) return "";
  return new Date(ts * 1000).toLocaleDateString(locale, {
    weekday: "short",
    month: "numeric",
    day: "numeric",
  });
}

export function srcCode(source) {
  const key = String(source || "").split(":")[0];
  return SRC_LABEL[key] || key.slice(0, 2).toUpperCase();
}

export function srcBadge(source, account) {
  const cls = String(source || "").split(":")[0];
  const label = srcCode(source) + (account ? `:${account}` : "");
  return el("span", { class: cls ? `src ${cls}` : "src" }, label);
}

export function readPref(key, fallback = null) {
  try {
    const raw = globalThis.localStorage?.getItem(key);
    if (raw == null) return fallback;
    const parsed = JSON.parse(raw);
    return parsed && typeof parsed === "object" ? parsed : fallback;
  } catch {
    return fallback;
  }
}

export function readRawPref(key, fallback = null) {
  try {
    const val = globalThis.localStorage?.getItem(key);
    return val == null ? fallback : val;
  } catch {
    return fallback;
  }
}

export function writePref(key, value) {
  try {
    const serialized = typeof value === "string" ? value : JSON.stringify(value);
    globalThis.localStorage?.setItem(key, serialized);
    return true;
  } catch {
    return false;
  }
}

export async function copyText(text, btn, labels = {}) {
  let copied = false;
  const str = String(text ?? "");
  try {
    if (globalThis.navigator?.clipboard?.writeText) {
      await globalThis.navigator.clipboard.writeText(str);
      copied = true;
    }
  } catch {
    copied = false;
  }
  if (!copied && typeof document !== "undefined") {
    const focused = document.activeElement;
    const field = el("textarea", {
      readonly: true,
      style: "position:fixed;inset:0 auto auto 0;opacity:0",
    });
    field.value = str;
    document.body.appendChild(field);
    field.select();
    try {
      copied = document.execCommand("copy");
    } catch {
      copied = false;
    } finally {
      field.remove();
      focused?.focus?.({ preventScroll: true });
    }
  }
  if (btn) {
    const prev = btn.textContent;
    btn.textContent = copied ? (labels.ok || "✓ copied") : (labels.fail || "Copy failed");
    setTimeout(() => {
      btn.textContent = prev;
    }, 1200);
  }
  return copied;
}
