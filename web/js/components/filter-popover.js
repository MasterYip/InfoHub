// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// Adjustable panel filter popover implementing docs/panel-filter-redesign.md (D-0887).

import { el, iconSvg, kColor } from "../dom-core.js";
import { _t, kindName, wordName } from "../i18n.js";
import {
  ALL_KINDS,
  ALL_STATUSES,
  countActiveFilters,
  getPanelFilter,
  resetPanelFilter,
  setPanelFilter,
} from "../state.js";

const FILTER_ICON = ["M22 3H2l8 9.46V19l4 2v-8.54L22 3z"];
const WINDOWS = [
  [1, "1d"],
  [7, "7d"],
  [14, "14d"],
  [30, "30d"],
  [0, "All"],
];
const SORT_OPTIONS = [
  ["due", "Due / date"],
  ["activity", "Recent activity"],
  ["oldest", "Oldest activity"],
  ["created", "Newest"],
  ["messages", "Most messages (all subtopics)"],
  ["title", "Title A–Z"],
];
const PAGE_SIZES = [20, 30, 50, 100, 200, 400];

let openPopover = null;
let openPanelId = null;
let openResizeObserver = null;
let dismissBound = false;

function findLiveTrigger(panelId) {
  if (!panelId || typeof document === "undefined") return null;
  const nodes = document.querySelectorAll(".fp-trigger[data-filter-panel]");
  for (const node of nodes) {
    if (node.dataset?.filterPanel === panelId) return node;
  }
  return null;
}

export function closeFilterPopover() {
  openResizeObserver?.disconnect();
  openResizeObserver = null;
  openPopover?.remove();
  openPopover = null;
  if (openPanelId) {
    findLiveTrigger(openPanelId)?.setAttribute("aria-expanded", "false");
    openPanelId = null;
  }
}

export function refreshFilterPopoverMeta(panelId, shown, total) {
  if (!openPopover || openPanelId !== panelId) return;
  if (shown != null && total != null) {
    openPopover.dataset.shown = String(shown);
    openPopover.dataset.total = String(total);
    let meta = openPopover.querySelector(".fp-meta");
    if (!meta) {
      meta = el("span", { class: "fp-meta" });
      openPopover.querySelector(".fp-head")?.appendChild(meta);
    }
    meta.textContent = _t("Showing {shown} / matching {total}", { shown, total });
  }
  const trigger = findLiveTrigger(panelId);
  if (trigger) {
    trigger.setAttribute("aria-expanded", "true");
    positionPopover(openPopover, trigger);
  }
}

function bindDismiss() {
  if (dismissBound || typeof document === "undefined") return;
  dismissBound = true;
  document.addEventListener("pointerdown", (e) => {
    if (!openPopover) return;
    if (e.target?.closest?.(".fp-popover") || e.target?.closest?.(".fp-trigger")) return;
    closeFilterPopover();
  }, true);
  addEventListener("keydown", (e) => {
    if (e.key === "Escape" && openPopover) closeFilterPopover();
  });
  addEventListener("resize", closeFilterPopover);
}

function positionPopover(popover, anchor) {
  if (!popover || !anchor || !anchor.isConnected) return;
  const rect = anchor.getBoundingClientRect();
  const pw = popover.offsetWidth || 340;
  const ph = popover.offsetHeight || 380;
  const vw = document.documentElement.clientWidth || globalThis.innerWidth || 1024;
  const vh = document.documentElement.clientHeight || globalThis.innerHeight || 768;
  const left = Math.max(8, Math.min(rect.right - pw, vw - pw - 8));
  const below = rect.bottom + 6;
  const top = below + ph > vh - 8 && rect.top - ph - 6 > 8 ? rect.top - ph - 6 : Math.max(8, Math.min(below, vh - ph - 8));
  popover.style.left = `${left}px`;
  popover.style.top = `${top}px`;
}

/**
 * Create a compact panel filter trigger button + popover.
 * Supports independent kind multi-select, status multi-select, scope inherit/override,
 * activity window vs due window (1d/7d/14d/30d/All/Custom), sort, pageSize,
 * "Showing N / matching M" status readout, and Reset.
 */
export function createFilterButton({
  panelId,
  title = _t("Panel filters"),
  shown = null,
  total = null,
  kinds = ALL_KINDS,
  statuses = ALL_STATUSES,
  allowDropped = true,
  showKinds = true,
  showStatuses = true,
  showScope = true,
  showActivity = true,
  showDue = true,
  showSort = true,
  showPageSize = true,
  onChange,
} = {}) {
  bindDismiss();
  const cfg = getPanelFilter(panelId);
  const activeCount = countActiveFilters(panelId, cfg);
  const visibleStatuses = Array.isArray(statuses)
    ? (allowDropped ? statuses : statuses.filter((st) => st !== "dropped"))
    : ALL_STATUSES;

  const btn = el(
    "button",
    {
      type: "button",
      class: `fp-trigger${activeCount > 0 ? " has-active" : ""}`,
      title: _t("Panel filters"),
      "aria-haspopup": "dialog",
      "aria-expanded": String(openPopover != null && openPanelId === panelId),
      dataset: { filterPanel: panelId },
    },
    iconSvg(FILTER_ICON, "icon sm"),
    el("span", {}, _t("Filter")),
    activeCount > 0 ? el("span", { class: "fp-badge" }, String(activeCount)) : null,
  );

  const syncTrigger = (count) => {
    const target = findLiveTrigger(panelId) || btn;
    target.classList.toggle("has-active", count > 0);
    const oldBadge = target.querySelector(".fp-badge");
    if (count > 0) {
      if (oldBadge) oldBadge.textContent = String(count);
      else target.appendChild(el("span", { class: "fp-badge" }, String(count)));
    } else {
      oldBadge?.remove();
    }
    return target;
  };

  const open = () => {
    if (openPopover && openPanelId === panelId) {
      closeFilterPopover();
      return;
    }
    closeFilterPopover();
    const pop = el("div", { class: "fp-popover", role: "dialog", "aria-label": title });
    if (shown != null && total != null) {
      pop.dataset.shown = String(shown);
      pop.dataset.total = String(total);
    }
    let draft = getPanelFilter(panelId);

    const commit = (patch) => {
      draft = setPanelFilter(panelId, patch);
      const target = syncTrigger(countActiveFilters(panelId, draft));
      paint();
      positionPopover(pop, target);
      onChange?.(draft);
    };

    const windowRow = (label, daysKey, sinceKey, untilKey) => {
      const isCustom = !!(draft[sinceKey] || draft[untilKey]);
      const customBox = el(
        "div",
        { class: "fp-dates", hidden: !isCustom },
        el("input", {
          type: "date",
          value: draft[sinceKey] || "",
          "aria-label": `${label} ${_t("From")}`,
          onchange: (e) => commit({ [daysKey]: 0, [sinceKey]: e.target.value }),
        }),
        el("input", {
          type: "date",
          value: draft[untilKey] || "",
          "aria-label": `${label} ${_t("To")}`,
          onchange: (e) => commit({ [daysKey]: 0, [untilKey]: e.target.value }),
        }),
      );
      return el(
        "div",
        { class: "fp-group" },
        el("div", { class: "fp-label" }, label),
        el(
          "div",
          { class: "fp-row" },
          ...WINDOWS.map(([val, tag]) => {
            const on = !isCustom && draft[daysKey] === val;
            return el("button", {
              type: "button",
              class: `chip${on ? " on" : ""}`,
              onclick: () => commit({ [daysKey]: val, [sinceKey]: "", [untilKey]: "" }),
            }, _t(tag));
          }),
          el("button", {
            type: "button",
            class: `chip${isCustom ? " on" : ""}`,
            onclick: () => {
              customBox.hidden = !customBox.hidden;
              const trigger = findLiveTrigger(panelId);
              if (openPopover && trigger) positionPopover(openPopover, trigger);
            },
          }, _t("Custom")),
        ),
        customBox,
      );
    };

    const paint = () => {
      const sections = [];
      const curShown = pop.dataset.shown ?? shown;
      const curTotal = pop.dataset.total ?? total;
      const countText = curShown != null && curTotal != null
        ? _t("Showing {shown} / matching {total}", { shown: curShown, total: curTotal })
        : "";
      sections.push(
        el("div", { class: "fp-head" }, el("span", { class: "fp-title" }, title), countText ? el("span", { class: "fp-meta" }, countText) : null),
      );

      if (showScope) {
        sections.push(
          el(
            "div",
            { class: "fp-group" },
            el("div", { class: "fp-label" }, _t("Scope")),
            el(
              "div",
              { class: "fp-row" },
              ...[["inherit", "Inherit default"], ["mine", "For me"], ["all", "Everything"]].map(([mode, lbl]) => el(
                "button",
                {
                  type: "button",
                  class: `chip${draft.scopeMode === mode ? " on" : ""}`,
                  onclick: () => commit({ scopeMode: mode }),
                },
                _t(lbl),
              )),
            ),
          ),
        );
      }

      if (showKinds && kinds.length) {
        const selected = new Set(draft.kinds);
        const allOn = kinds.every((k) => selected.has(k));
        sections.push(
          el(
            "div",
            { class: "fp-group" },
            el(
              "div",
              { class: "fp-label" },
              _t("Types"),
              el("button", {
                type: "button",
                class: "btn ghost sm",
                onclick: () => commit({ kinds: allOn ? [] : [...kinds] }),
              }, _t(allOn ? "Clear" : "All")),
            ),
            el(
              "div",
              { class: "fp-row" },
              ...kinds.map((k) => el(
                "button",
                {
                  type: "button",
                  class: `chip kind-chip${selected.has(k) ? " on" : ""}`,
                  "aria-pressed": String(selected.has(k)),
                  onclick: () => {
                    const next = new Set(draft.kinds);
                    if (next.has(k)) next.delete(k);
                    else next.add(k);
                    commit({ kinds: [...next] });
                  },
                },
                el("i", { class: "dot", style: `background:${kColor(k)}` }),
                kindName(k),
              )),
            ),
          ),
        );
      }

      if (showStatuses && visibleStatuses.length) {
        sections.push(
          el(
            "div",
            { class: "fp-group" },
            el("div", { class: "fp-label" }, _t("Statuses")),
            el(
              "div",
              { class: "fp-row" },
              ...visibleStatuses.map((st) => {
                const on = draft.statuses.includes(st);
                return el("button", {
                  type: "button",
                  class: `chip${on ? " on" : ""}`,
                  "aria-pressed": String(on),
                  onclick: () => {
                    const next = new Set(draft.statuses);
                    if (next.has(st)) next.delete(st);
                    else next.add(st);
                    commit({ statuses: [...next] });
                  },
                }, wordName(st));
              }),
            ),
          ),
        );
      }

      if (showActivity) sections.push(windowRow(_t("Activity window"), "activityDays", "activitySince", "activityUntil"));
      if (showDue) {
        sections.push(windowRow(_t("Due window"), "dueDays", "dueSince", "dueUntil"));
        sections.push(
          el(
            "div",
            { class: "fp-checks fp-group" },
            el(
              "label",
              { class: "fp-check" },
              el("input", {
                type: "checkbox",
                checked: !!draft.includeOverdue,
                onchange: (e) => commit({ includeOverdue: e.target.checked }),
              }),
              _t("Include overdue"),
            ),
            el(
              "label",
              { class: "fp-check" },
              el("input", {
                type: "checkbox",
                checked: !!draft.includeUndated,
                onchange: (e) => commit({ includeUndated: e.target.checked }),
              }),
              _t("Include undated"),
            ),
          ),
        );
      }

      if (showSort || showPageSize) {
        const sortSel = el(
          "select",
          {
            "aria-label": _t("Sort"),
            onchange: (e) => commit({ sort: e.target.value }),
          },
          ...SORT_OPTIONS.map(([val, lbl]) => el("option", { value: val, selected: draft.sort === val }, _t(lbl))),
        );
        const sizeSel = el(
          "select",
          {
            "aria-label": _t("Page size"),
            onchange: (e) => commit({ pageSize: Number(e.target.value) }),
          },
          ...PAGE_SIZES.map((n) => el("option", { value: String(n), selected: draft.pageSize === n }, String(n))),
        );
        sections.push(
          el(
            "div",
            { class: "fp-grid2 fp-group" },
            showSort ? el("label", { class: "fp-label", style: "flex-direction:column;align-items:stretch;gap:4px" }, _t("Sort"), sortSel) : el("div"),
            showPageSize ? el("label", { class: "fp-label", style: "flex-direction:column;align-items:stretch;gap:4px" }, _t("Page size"), sizeSel) : el("div"),
          ),
        );
      }

      sections.push(
        el(
          "div",
          { class: "fp-foot" },
          el("button", {
            type: "button",
            class: "btn ghost sm",
            onclick: () => {
              draft = resetPanelFilter(panelId);
              const target = syncTrigger(countActiveFilters(panelId, draft));
              paint();
              positionPopover(pop, target);
              onChange?.(draft);
            },
          }, _t("Reset")),
          el("button", { type: "button", class: "btn primary sm", onclick: closeFilterPopover }, _t("Close")),
        ),
      );

      pop.replaceChildren(...sections);
    };

    paint();
    document.body.appendChild(pop);
    const liveTrigger = findLiveTrigger(panelId) || btn;
    positionPopover(pop, liveTrigger);
    openPopover = pop;
    openPanelId = panelId;
    liveTrigger.setAttribute("aria-expanded", "true");
    if (typeof ResizeObserver === "function") {
      openResizeObserver = new ResizeObserver(() => {
        if (!openPopover || openPopover !== pop) return;
        const trigger = findLiveTrigger(panelId);
        if (trigger) positionPopover(pop, trigger);
      });
      openResizeObserver.observe(pop);
    }
  };

  btn.addEventListener("click", (e) => {
    e.stopPropagation();
    open();
  });

  return btn;
}
