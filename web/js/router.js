// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// Lazy dynamic-import view router with scroll preservation & standardized view context.

import { api, apiStream } from "./api.js";
import { $, dayKey, el, fmt, fmtTime, now, safeLink, srcBadge, copyText } from "./dom-core.js";
import { LOCALE, _t, arkError, arkWord, getLang, kindName, viewName, wordName } from "./i18n.js";
import { linkedText, openUnit, previewLink } from "./components/float-card.js";
import { createFilterButton } from "./components/filter-popover.js";
import {
  agentTaskStatus,
  byDay,
  createSkeleton,
  enhanceGrids,
  lane,
  msgCard,
  setCardTagHandler,
  setRefreshHandler,
  teachButton,
  unitCard,
} from "./components/unit-card.js";
import { editUnit, setEditSaveHandler } from "./components/unit-edit.js";
import { setMenuRefreshHandler, showUnitMenu } from "./components/unit-menu.js";
import { mdInline, refChip, renderMarkdown, setTagNavigator } from "./markdown.js";
import {
  buildUnitQuery,
  countActiveFilters,
  effectiveScope,
  getPanelFilter,
  resetPanelFilter,
  saveExploreFilters,
  scopeNow,
  setExploreSort,
  setExploreView,
  setPanelFilter,
  setScope,
  setTab,
  state,
} from "./state.js";
import { DENSITIES, PRESETS, getDensity, getPreset, getTheme, setDensity, setPreset, setTheme, toggleTheme } from "./theme.js";
import { setStatusText, showToast } from "./toast.js";

const VIEW_LOADERS = {
  today: () => import("./views/today.js"),
  explore: () => import("./views/explore.js"),
  graph: () => import("./views/graph.js"),
  gantt: () => import("./views/gantt.js"),
  groups: () => import("./views/groups.js"),
  live: () => import("./views/live.js"),
  chat: () => import("./views/chat.js"),
  status: () => import("./views/status.js"),
  settings: () => import("./views/settings.js"),
  search: () => import("./views/search.js"),
};

let renderVersion = 0;
let activeAbort = null;
let chromeSync = null;

export function setChromeSync(fn) {
  chromeSync = typeof fn === "function" ? fn : null;
}

function captureScroll() {
  const main = $("main");
  const tab = main?.dataset.tab || state.tab;
  const lanes = {};
  main?.querySelectorAll(".lane").forEach((node, idx) => {
    if (node.scrollTop) lanes[`${tab}:${idx}`] = node.scrollTop;
  });
  return { tab, lanes, page: globalThis.scrollY || 0 };
}

function restoreScroll(snapshot) {
  const main = $("main");
  if (!snapshot || !main || snapshot.tab !== state.tab) return;
  main.querySelectorAll(".lane").forEach((node, idx) => {
    const top = snapshot.lanes[`${state.tab}:${idx}`];
    if (top != null) {
      node.scrollTop = top;
      if (node.scrollTop !== top) requestAnimationFrame(() => { node.scrollTop = top; });
    }
  });
  globalThis.scrollTo?.(0, snapshot.page);
}

function buildContext(tab, view, signal) {
  return {
    tab,
    view,
    query: state.searchQuery,
    api,
    apiStream,
    state,
    scopeNow,
    setScope,
    t: _t,
    locale: LOCALE,
    lang: getLang,
    kindName,
    wordName,
    arkWord,
    arkError,
    fmt: (ts) => fmt(ts, LOCALE()),
    fmtTime: (ts) => fmtTime(ts, LOCALE()),
    dayKey: (ts) => dayKey(ts, LOCALE()),
    now,
    safeLink,
    srcBadge,
    copyText: (text, btn) => copyText(text, btn, { ok: _t("✓ copied"), fail: _t("Copy failed") }),
    render: (keepScroll = true) => renderCurrent(keepScroll),
    navigate,
    goTag,
    showCompleted,
    openUnit,
    editUnit: (id) => editUnit(id, { onSaved: () => renderCurrent(true) }),
    showUnitMenu: (e, u) => showUnitMenu(e, u, { onRefresh: () => renderCurrent(true) }),
    unitCard: (u, opts) => unitCard(u, opts),
    msgCard: (m, opts) => msgCard(m, opts),
    lane,
    teachButton,
    agentTaskStatus,
    byDay,
    createSkeleton,
    createFilterButton,
    renderMarkdown,
    mdInline,
    linkedText,
    previewLink,
    refChip,
    getPanelFilter,
    setPanelFilter,
    resetPanelFilter,
    effectiveScope,
    buildUnitQuery,
    countActiveFilters,
    theme: { getTheme, setTheme, toggleTheme, getPreset, setPreset, getDensity, setDensity, PRESETS, DENSITIES },
    toast: showToast,
    setStatus: setStatusText,
    enhanceGrids: (root) => enhanceGrids(root || $("main"), tab),
    signal,
  };
}

function placeholderNode(tab, err) {
  return el(
    "div",
    { class: "view-placeholder" },
    el("h2", {}, _t("View not available yet")),
    el("p", {}, _t("The view module “{name}” is not loaded yet.", { name: tab })),
    err ? el("p", { class: "status", style: "margin-top:10px" }, String(err.message || err)) : null,
  );
}

async function renderSavedView(container, view, ctx) {
  const params = new URLSearchParams({
    tags: (view.tags || []).join(","),
    kind: view.kind || "",
    status: view.status || "",
    order: view.order || "activity",
    limit: "300",
  });
  if (view.mine) params.set("mine", "1");
  const units = await api(`/api/units?${params}`, undefined, { signal: ctx.signal });
  const list = Array.isArray(units) ? units : (units?.items || []);
  container.replaceChildren(
    el("div", { class: "grid g2" }, lane(viewName(view), list.length, list.map((u) => unitCard(u)))),
  );
  enhanceGrids(container, ctx.tab);
}

export async function renderCurrent(keepScroll = true) {
  const main = $("main");
  if (!main) return;
  if (state.tab === "chat" && state.chatBusy && main.dataset.tab === "chat") return;

  const active = document.activeElement;
  const keepChatFocus = !!(active && active.id === "chat-input");
  const draft = keepChatFocus ? active.value : state.chatDraft;

  const version = ++renderVersion;
  activeAbort?.abort();
  const controller = new AbortController();
  activeAbort = controller;

  const tab = state.tab;
  const savedView = tab.startsWith("view") ? state.views[Number(tab.slice(4))] || null : null;
  const isDifferentTab = main.dataset.tab !== tab;
  const scrollSnap = keepScroll && !isDifferentTab ? captureScroll() : null;

  chromeSync?.();

  if (isDifferentTab) {
    main.replaceChildren(createSkeleton(tab === "today" ? 3 : 2, tab === "today"));
  }

  const ctx = buildContext(tab, savedView, controller.signal);
  try {
    if (savedView) {
      await renderSavedView(main, savedView, ctx);
    } else {
      const loader = VIEW_LOADERS[tab] || VIEW_LOADERS.today;
      const mod = await loader();
      if (version !== renderVersion) return;
      if (typeof mod?.render === "function") {
        await mod.render(main, ctx);
      } else {
        main.replaceChildren(placeholderNode(tab));
      }
    }
  } catch (err) {
    if (err?.name === "AbortError" || version !== renderVersion) return;
    main.replaceChildren(placeholderNode(tab, err));
  }

  if (version !== renderVersion) return;
  main.dataset.tab = tab;
  enhanceGrids(main, tab);

  const chatInput = $("chat-input");
  if (chatInput && (keepChatFocus || draft)) {
    chatInput.value = draft || "";
    state.chatDraft = chatInput.value;
    if (keepChatFocus) {
      chatInput.focus();
      chatInput.setSelectionRange(chatInput.value.length, chatInput.value.length);
    }
  }

  if (scrollSnap) restoreScroll(scrollSnap);
  setStatusText(_t("updated {time}", { time: new Date().toLocaleTimeString(LOCALE()) }));
}

export function navigate(tab, { query = null, keepScroll = false } = {}) {
  const next = tab === "todos" || tab === "calendar" ? "today" : tab;
  if (query !== null) state.searchQuery = String(query);
  setTab(next);
  return renderCurrent(keepScroll);
}

export function goTag(tag) {
  const keepScroll = state.tab === "explore";
  state.selectedTags = new Set([tag]);
  saveExploreFilters();
  const qEl = $("q");
  if (qEl) qEl.value = "";
  setTab("explore");
  return renderCurrent(keepScroll);
}

export function showCompleted(kinds = ["todo", "question"]) {
  Object.assign(state.exploreFilters, {
    query: "",
    kinds: [...kinds],
    kindsMode: "custom",
    days: 30,
    status: "done",
    roots: false,
    context: false,
  });
  state.selectedTags.clear();
  saveExploreFilters();
  setExploreView("list");
  setExploreSort("activity");
  setTab("explore");
  return renderCurrent(false);
}

// Wire cycle-free callbacks into components.
setRefreshHandler(() => renderCurrent(true));
setCardTagHandler(goTag);
setEditSaveHandler(() => renderCurrent(true));
setMenuRefreshHandler(() => renderCurrent(true));
setTagNavigator(goTag);
