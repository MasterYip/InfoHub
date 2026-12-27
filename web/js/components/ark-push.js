// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// ARK push status chip and inline menu action with optional note box.

import { api } from "../api.js";
import { el, safeLink } from "../dom-core.js";
import { _t, arkError, arkWord } from "../i18n.js";
import { showToast } from "../toast.js";

export function arkLink(url) {
  const href = safeLink(url);
  if (!href) return null;
  return el("a", { href, target: "_blank", rel: "noopener noreferrer", style: "margin-left:8px" }, _t("Open in ARK"));
}

export function arkState(unit) {
  if (!unit?.ark || unit.ark.status !== "pushed") return null;
  const stateLabel = el("span", { class: "status", style: "margin-left:6px" });
  const paint = () => {
    stateLabel.textContent = unit.ark.ark_status
      ? _t("ARK status: {status}", { status: arkWord(unit.ark.ark_status) })
      : "";
  };
  paint();
  const refresh = el("button", {
    type: "button",
    class: "b",
    title: _t("Refresh ARK status"),
    "aria-label": _t("Refresh ARK status"),
    style: "margin-left:6px;padding:0 7px;height:22px",
    onclick: async () => {
      refresh.disabled = true;
      try {
        const res = await api("/api/ark/status", { unit_id: unit.id });
        if (!res || res.error) throw new Error(res?.error ? arkError(res.error) : "no response");
        unit.ark = { ...unit.ark, ...res.push };
        paint();
      } catch (err) {
        stateLabel.textContent = err.message;
      } finally {
        refresh.disabled = false;
      }
    },
  }, "↻");
  return el(
    "div",
    { class: "msg", "data-ark-unit": unit.id },
    el("span", { class: "src s-ok" }, _t("Pushed to ARK")),
    stateLabel,
    refresh,
    arkLink(unit.ark.web_url),
  );
}

export function arkMenuItem(menu, unit, { onLayoutChange } = {}) {
  const note = el("div", { class: "unit-note", role: "status" });
  const pushed = unit.ark?.status === "pushed" || (unit.tags || []).includes("ark:pushed");
  const box = el("div", { class: "ark-note-box", hidden: true });
  const input = el("textarea", {
    class: "ark-note-input",
    rows: "3",
    placeholder: _t("Add your note (optional)"),
    "aria-label": _t("Add your note (optional)"),
  });
  const send = el("button", { type: "button", class: "btn primary sm" }, _t("Send"));
  const cancel = el("button", { type: "button", class: "btn ghost sm" }, _t("Cancel"));
  box.append(input, el("div", { class: "ark-note-actions" }, cancel, send));

  const trigger = el("button", {
    type: "button",
    role: "menuitem",
    onclick: () => {
      box.hidden = !box.hidden;
      onLayoutChange?.();
      if (!box.hidden) input.focus({ preventScroll: true });
    },
  }, `${_t(pushed ? "Push to ARK again" : "Push to ARK")}…`);

  const push = async () => {
    send.disabled = true;
    trigger.disabled = true;
    note.style.color = "";
    note.textContent = _t("Pushing to ARK…");
    onLayoutChange?.();
    try {
      const result = await api("/api/ark/push", { unit_id: unit.id, note: input.value.trim() });
      if (!result || result.error) throw new Error(result?.error ? arkError(result.error) : "no response");
      unit.ark = result.push;
      if (!(unit.tags || []).includes("ark:pushed")) unit.tags = [...(unit.tags || []), "ark:pushed"];
      note.replaceChildren(
        _t(result.duplicate ? "Already pushed to ARK" : "Pushed to ARK"),
        result.push?.ark_status ? ` · ${_t("ARK status: {status}", { status: arkWord(result.push.ark_status) })}` : "",
        arkLink(result.push?.web_url) || "",
      );
      trigger.textContent = `${_t("Push to ARK again")}…`;
      input.value = "";
      box.hidden = true;
      onLayoutChange?.();
      showToast(_t(result.duplicate ? "Already pushed to ARK" : "Pushed to ARK"), { tone: "ok" });
    } catch (err) {
      note.style.color = "var(--sem-error)";
      note.textContent = _t("ARK push failed: {error}", { error: err.message });
      onLayoutChange?.();
    } finally {
      send.disabled = false;
      trigger.disabled = false;
    }
  };

  send.addEventListener("click", push);
  cancel.addEventListener("click", () => {
    box.hidden = true;
    input.value = "";
    onLayoutChange?.();
  });
  input.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter" && (ev.ctrlKey || ev.metaKey)) {
      ev.preventDefault();
      push();
    }
    if (ev.key === "Escape") {
      ev.preventDefault();
      ev.stopPropagation();
      box.hidden = true;
      onLayoutChange?.();
    }
  });
  menu.append(trigger, box, note);
}
