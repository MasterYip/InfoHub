// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// Modal dialog editor for InfoHub units.

import { api, saveUnit } from "../api.js";
import { KIND_COLOR, el } from "../dom-core.js";
import { _t, kindName } from "../i18n.js";
import { state } from "../state.js";
import { showToast } from "../toast.js";
import { closeUnitCards } from "./float-card.js";

let afterSaveHandler = null;
let opening = false;

export function setEditSaveHandler(fn) {
  afterSaveHandler = typeof fn === "function" ? fn : null;
}

function toLocalDateTimeInput(ts) {
  if (ts == null) return "";
  const d = new Date(ts * 1000);
  return new Date(d.getTime() - d.getTimezoneOffset() * 60000).toISOString().slice(0, 19);
}

export async function editUnit(id, { onSaved } = {}) {
  if (state.viewerMode || opening) return;
  const existing = document.querySelector(".unit-dialog");
  if (existing) {
    existing.focus();
    return;
  }
  opening = true;
  try {
    const health = await api("/api/health");
    if (health?.unit_edit !== 1) throw new Error(_t("Restart Info Hub to enable detailed editing."));
    const unit = await api(`/api/unit/${id}?depth=0`);
    if (!unit || unit.error) throw new Error(unit?.error || _t("Unit not found"));
    closeUnitCards();

  const dialog = el("dialog", { class: "unit-dialog", "aria-labelledby": "unit-edit-title" });
  const form = el("form");
  const fields = el("div", { class: "unit-fields" });
  const inputs = {};

  const addField = (key, title, node, wide = false) => {
    inputs[key] = node;
    node.setAttribute("aria-label", title);
    fields.appendChild(el("label", { class: wide ? "wide" : "" }, title, node));
    return node;
  };
  const makeSelect = (options, value) => {
    const sel = el("select");
    for (const [val, label] of options) sel.appendChild(el("option", { value: val }, label));
    sel.value = value ?? "";
    return sel;
  };

  addField("title", _t("Title"), el("input", { value: unit.title || "", required: true, maxlength: 1000 }), true);
  const summary = addField("summary", _t("Summary"), el("textarea"), true);
  summary.value = unit.summary || "";
  addField("kind", _t("Kind"), makeSelect(Object.keys(KIND_COLOR).map((k) => [k, kindName(k)]), unit.kind));
  addField("status", _t("Status"), makeSelect([["open", _t("Open")], ["done", _t("Done")], ["dropped", _t("Ignored")]], unit.status));
  addField(
    "priority",
    _t("Priority"),
    makeSelect([
      ["", _t("None")],
      ["P0", _t("P0 · Urgent")],
      ["P1", _t("P1 · High")],
      ["P2", _t("P2 · Normal")],
      ["P3", _t("P3 · Low")],
    ], unit.priority),
  );
  for (const [key, label] of [["start_at", _t("Start")], ["end_at", _t("End")], ["due_at", _t("Due")]]) {
    addField(key, label, el("input", { type: "datetime-local", step: "1", value: toLocalDateTimeInput(unit[key]) }));
  }

  const editableTags = (unit.tags || []).filter((t) => !t.startsWith("source:") && !t.startsWith("type:"));
  const tagsInput = addField("tags", _t("Tags"), el("textarea", { rows: "2", style: "min-height:64px" }), true);
  tagsInput.value = editableTags.join("\n");

  const original = Object.fromEntries(Object.entries(inputs).map(([k, node]) => [k, node.value]));
  const errorBox = el("div", { class: "unit-error", role: "alert" });
  const saveBtn = el("button", { class: "primary-btn", type: "submit" }, _t("Save"));

  form.append(
    el("h2", { id: "unit-edit-title" }, _t("Edit unit")),
    fields,
    errorBox,
    el("footer", {}, el("button", { class: "ghost-btn", type: "button", onclick: () => dialog.close() }, _t("Cancel")), saveBtn),
  );

  form.onsubmit = async (ev) => {
    ev.preventDefault();
    errorBox.textContent = "";
    saveBtn.disabled = true;
    try {
      const body = {};
      for (const [key, node] of Object.entries(inputs)) {
        if (key === "tags" || node.value === original[key]) continue;
        if (key.endsWith("_at")) {
          body[key] = node.value ? Math.floor(new Date(node.value).getTime() / 1000) : null;
        } else if (key === "priority") {
          body[key] = node.value || null;
        } else {
          body[key] = node.value;
        }
      }
      if ("start_at" in body || "end_at" in body) {
        const start = "start_at" in body ? body.start_at : unit.start_at;
        const end = "end_at" in body ? body.end_at : unit.end_at;
        if (start != null && end != null && end < start) {
          throw new Error(_t("End must be on or after start"));
        }
      }
      if (tagsInput.value !== original.tags) {
        const next = [...new Set(tagsInput.value.split(/[\n,，]+/).map((t) => t.trim()).filter(Boolean))];
        body.add_tags = next.filter((t) => !editableTags.includes(t) && !/^(source|type):/i.test(t));
        body.remove_tags = editableTags.filter((t) => !next.includes(t));
      }
      if (Object.keys(body).length) {
        await saveUnit(id, body);
        closeUnitCards();
        dialog.close();
        showToast(_t("Saved"), { tone: "ok", duration: 1500 });
        try {
          await (onSaved || afterSaveHandler)?.();
        } catch (refreshErr) {
          showToast(refreshErr?.message || String(refreshErr), { tone: "error" });
        }
      } else {
        dialog.close();
      }
    } catch (err) {
      errorBox.textContent = err.message;
      saveBtn.disabled = false;
    }
  };

    dialog.onclose = () => dialog.remove();
    dialog.appendChild(form);
    document.body.appendChild(dialog);
    dialog.showModal();
    inputs.title.focus();
  } finally {
    opening = false;
  }
}
