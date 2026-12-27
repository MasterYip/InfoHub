// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// Unit tag chips and in-place tag / kind / importance editor.

import { api } from "../api.js";
import { KIND_COLOR, el } from "../dom-core.js";
import { _t, kindName } from "../i18n.js";
import { showToast } from "../toast.js";

export const IMPORTANCE = Object.freeze([
  ["high", "⭐ High"],
  ["medium", "● Medium"],
  ["low", "○ Low"],
]);

export function tagChips(tags, onTagClick) {
  return (tags || [])
    .filter((t) => !String(t).startsWith("source:"))
    .map((tag) => el("span", {
      class: "tag",
      onclick: onTagClick ? () => onTagClick(tag) : undefined,
    }, tag));
}

export function createTagEditor(unit, { onTagsChanged, onKindChanged } = {}) {
  const editor = el("div", { class: "tag-editor", hidden: true });
  const patchUnit = async (body) => {
    const res = await api(`/api/unit/${unit.id}`, body);
    if (!res || res.error) throw new Error(res?.error || _t("no response"));
    return res;
  };

  const setKind = async (kind) => {
    if (kind === unit.kind) return true;
    try {
      await patchUnit({ kind });
      unit.kind = kind;
      onKindChanged?.(kind);
      return true;
    } catch (err) {
      showToast(err?.message || String(err), { tone: "error" });
      paint();
      return false;
    }
  };

  const addTag = async (raw) => {
    const tag = String(raw || "").trim();
    if (!tag) return false;
    const match = tag.toLowerCase().match(/^(?:type:)?([a-z]+)$/);
    if (match && Object.prototype.hasOwnProperty.call(KIND_COLOR, match[1])) {
      return await setKind(match[1]);
    }
    try {
      await patchUnit({ add_tags: [tag] });
      if (!unit.tags.includes(tag)) unit.tags = [...unit.tags, tag].sort();
      onTagsChanged?.(unit.tags);
      paint();
      return true;
    } catch (err) {
      showToast(err?.message || String(err), { tone: "error" });
      return false;
    }
  };

  const removeTag = async (tag) => {
    try {
      await patchUnit({ remove_tags: [tag] });
      unit.tags = unit.tags.filter((t) => t !== tag);
      onTagsChanged?.(unit.tags);
      paint();
    } catch (err) {
      showToast(err?.message || String(err), { tone: "error" });
    }
  };

  const setImportance = async (level) => {
    const current = unit.tags.filter((t) => t.startsWith("importance:"));
    const want = `importance:${level}`;
    const off = current.includes(want);
    try {
      await patchUnit({ remove_tags: current, add_tags: off ? [] : [want] });
      unit.tags = unit.tags.filter((t) => !t.startsWith("importance:"));
      if (!off) unit.tags = [...unit.tags, want].sort();
      onTagsChanged?.(unit.tags);
      paint();
    } catch (err) {
      showToast(err?.message || String(err), { tone: "error" });
    }
  };

  function paint() {
    const kindSel = el("select", { class: "graph-sel", title: _t("Change this unit's kind") });
    for (const k of Object.keys(KIND_COLOR)) {
      const opt = el("option", { value: k, selected: k === unit.kind }, kindName(k));
      kindSel.appendChild(opt);
    }
    kindSel.onchange = () => setKind(kindSel.value);

    const removable = (unit.tags || []).filter((t) => !t.startsWith("source:") && t !== `type:${unit.kind}`);
    const chips = removable.length
      ? removable.map((t) => el("span", { class: "tag rm", title: _t("Remove tag"), onclick: () => removeTag(t) }, t, " ✕"))
      : [el("span", { class: "status" }, _t("no custom tags yet"))];

    const inp = el("input", {
      placeholder: _t("add tag — e.g. project:x, importance:high"),
      list: "tagsuggest",
    });
    inp.onkeydown = async (e) => {
      if (e.key === "Enter") {
        e.preventDefault();
        const ok = await addTag(inp.value);
        if (ok) inp.value = "";
      }
    };

    editor.replaceChildren(
      el("div", { class: "chips", style: "margin-bottom:6px" }, el("span", { class: "status" }, _t("kind:")), kindSel),
      el("div", { class: "chips", style: "margin-bottom:6px" }, ...chips),
      el(
        "div",
        { class: "chips", style: "margin-bottom:6px" },
        el("span", { class: "status" }, _t("importance:")),
        ...IMPORTANCE.map(([val, label]) => el("span", {
          class: `chip${unit.tags.includes(`importance:${val}`) ? " on" : ""}`,
          onclick: () => setImportance(val),
        }, _t(label))),
      ),
      el(
        "div",
        { class: "tag-editor-row" },
        inp,
        el("button", {
          type: "button",
          class: "b",
          onclick: async () => {
            const ok = await addTag(inp.value);
            if (ok) inp.value = "";
          },
        }, _t("Add")),
      ),
    );
  }

  return {
    element: editor,
    toggle() {
      if (editor.hidden) {
        paint();
        editor.hidden = false;
      } else {
        editor.hidden = true;
      }
    },
    paint,
  };
}
