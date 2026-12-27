// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// Lightweight toast notifications & topbar status line updater.

import { $, el } from "./dom-core.js";

export function setStatusText(text) {
  const node = $("status");
  if (node) node.textContent = text == null ? "" : String(text);
}

export function showToast(message, { tone = "info", duration = 2600 } = {}) {
  const stack = $("toastStack");
  if (!stack || !message) return null;
  const cls = tone === "ok" || tone === "warn" || tone === "error" ? `toast ${tone}` : "toast";
  const toast = el("div", { class: cls, role: tone === "error" ? "alert" : "status" }, String(message));
  stack.appendChild(toast);
  while (stack.children.length > 4) {
    stack.firstElementChild?.remove();
  }
  if (duration > 0) {
    setTimeout(() => {
      toast.remove();
    }, duration);
  }
  return toast;
}
