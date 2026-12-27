// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// Shared application state, localStorage persistence & D-0887 panel filter resolver.

import { KIND_COLOR, readPref, readRawPref, writePref } from "./dom-core.js";

export const ALL_KINDS = Object.freeze(Object.keys(KIND_COLOR));
export const ALL_STATUSES = Object.freeze(["open", "done", "dropped"]);
export const RECENT_WINDOWS = Object.freeze([1, 7, 30, 0]);
export const PAGE_STEP = 30;
export const PANEL_FILTER_KEY = "panelFilters.v1";

export const GRAPH_RANGE = Object.freeze({
  repulsion: [0, 16000],
  distance: [0, 320],
  gravity: [0, 0.02],
  damping: [0, 1],
});

export function graphControl(key, value, inverse = false) {
  const [min, max] = GRAPH_RANGE[key];
  const offset = max / 124;
  const transform = (x) => (
    key === "repulsion" ? Math.cbrt(x) : key === "gravity" ? -Math.cbrt(1 / (x + offset)) : x
  );
  const restore = (x) => (
    key === "repulsion" ? x ** 3 : key === "gravity" ? -1 / (x ** 3) - offset : x
  );
  const lo = transform(min);
  const hi = transform(max);
  if (inverse) {
    return (100 * (transform(Math.max(min, Math.min(max, value))) - lo)) / (hi - lo);
  }
  if (value <= 0) return min;
  if (value >= 100) return max;
  return Math.max(min, Math.min(max, restore(lo + ((hi - lo) * value) / 100)));
}

export const GRAPH_DEF = Object.freeze(
  Object.fromEntries(
    Object.entries({ repulsion: 59, distance: 0, gravity: 95, damping: 30 }).map(([k, v]) => [k, graphControl(k, v)]),
  ),
);

/**
 * Default per-panel filters per docs/panel-filter-redesign.md (D-0887).
 * Every panel keeps its own independent kind, status, scope mode, activity window,
 * due window, sort, and page size.
 */
export const PANEL_DEFAULTS = Object.freeze({
  "today:todo": {
    schema: 1,
    kinds: ["todo", "question", "decision"],
    statuses: ["open"],
    scopeMode: "inherit",
    activityDays: 7,
    activitySince: "",
    activityUntil: "",
    dueDays: 7,
    dueSince: "",
    dueUntil: "",
    includeOverdue: true,
    includeUndated: true,
    sort: "due",
    pageSize: 30,
  },
  "today:schedule": {
    schema: 1,
    kinds: ["event"],
    statuses: ["open"],
    scopeMode: "inherit",
    activityDays: 0,
    activitySince: "",
    activityUntil: "",
    dueDays: 7,
    dueSince: "",
    dueUntil: "",
    includeOverdue: true,
    includeUndated: true,
    sort: "due",
    pageSize: 30,
  },
  "today:recent": {
    schema: 1,
    kinds: [...ALL_KINDS],
    statuses: ["open"],
    scopeMode: "inherit",
    activityDays: 7,
    activitySince: "",
    activityUntil: "",
    dueDays: 0,
    dueSince: "",
    dueUntil: "",
    includeOverdue: false,
    includeUndated: true,
    sort: "activity",
    pageSize: 30,
  },
  "explore:list": {
    schema: 1,
    kinds: [...ALL_KINDS],
    statuses: ["open", "done"],
    scopeMode: "inherit",
    activityDays: 0,
    activitySince: "",
    activityUntil: "",
    dueDays: 0,
    dueSince: "",
    dueUntil: "",
    includeOverdue: true,
    includeUndated: true,
    sort: "activity",
    pageSize: 400,
  },
  "search:results": {
    schema: 1,
    kinds: [...ALL_KINDS],
    statuses: ["open", "done"],
    scopeMode: "inherit",
    activityDays: 0,
    activitySince: "",
    activityUntil: "",
    dueDays: 0,
    dueSince: "",
    dueUntil: "",
    includeOverdue: true,
    includeUndated: true,
    sort: "activity",
    pageSize: 60,
  },
  "groups:cards": {
    schema: 1,
    kinds: [...ALL_KINDS],
    statuses: ["open"],
    scopeMode: "all",
    activityDays: 3,
    activitySince: "",
    activityUntil: "",
    dueDays: 0,
    dueSince: "",
    dueUntil: "",
    includeOverdue: false,
    includeUndated: true,
    sort: "activity",
    pageSize: 60,
  },
  "live:segments": {
    schema: 1,
    kinds: [...ALL_KINDS],
    statuses: ["open"],
    scopeMode: "all",
    activityDays: 0,
    activitySince: "",
    activityUntil: "",
    dueDays: 0,
    dueSince: "",
    dueUntil: "",
    includeOverdue: false,
    includeUndated: true,
    sort: "activity",
    pageSize: 40,
  },
  "status:runs": {
    schema: 1,
    kinds: [],
    statuses: ["ok", "waiting", "error"],
    scopeMode: "all",
    activityDays: 0,
    activitySince: "",
    activityUntil: "",
    dueDays: 0,
    dueSince: "",
    dueUntil: "",
    includeOverdue: false,
    includeUndated: true,
    sort: "activity",
    pageSize: 150,
  },
  "settings:chats": {
    schema: 1,
    kinds: [],
    statuses: ["watch", "store", "digest", "ignore"],
    scopeMode: "all",
    activityDays: 0,
    activitySince: "",
    activityUntil: "",
    dueDays: 0,
    dueSince: "",
    dueUntil: "",
    includeOverdue: false,
    includeUndated: true,
    sort: "activity",
    pageSize: 400,
  },
});

const FALLBACK_PANEL = Object.freeze({
  schema: 1,
  kinds: [...ALL_KINDS],
  statuses: ["open", "done"],
  scopeMode: "inherit",
  activityDays: 0,
  activitySince: "",
  activityUntil: "",
  dueDays: 0,
  dueSince: "",
  dueUntil: "",
  includeOverdue: true,
  includeUndated: true,
  sort: "activity",
  pageSize: 60,
});

function loadGraphCfg() {
  const old = readPref("graphCfg", {});
  const previousDefaults = { repulsion: 5000, distance: 110, gravity: 0.0022, damping: 0.14 };
  const usedPrev = Object.entries(previousDefaults).every(([k, v]) => old[k] === v);
  return Object.fromEntries(
    Object.entries(GRAPH_DEF).map(([k, fallback]) => {
      const val = usedPrev ? undefined : old[k];
      const clamped = typeof val === "number" && Number.isFinite(val)
        ? Math.max(GRAPH_RANGE[k][0], Math.min(GRAPH_RANGE[k][1], val))
        : fallback;
      return [k, clamped];
    }),
  );
}

function loadExploreFilters() {
  const oldGraph = readPref("graphCfg", {});
  const saved = readPref("exploreFilters", {});
  const merged = {
    query: "",
    kinds: Array.isArray(oldGraph.kinds) ? oldGraph.kinds : [],
    kindsMode: "all",
    days: Number(oldGraph.days || 0),
    status: "",
    roots: false,
    context: false,
    tags: [],
    ...saved,
  };
  if (!Array.isArray(merged.kinds)) merged.kinds = [];
  if (!Object.prototype.hasOwnProperty.call(saved, "kindsMode")) {
    merged.kindsMode = merged.kinds.length ? "custom" : "all";
  }
  if (merged.kindsMode !== "all" && merged.kindsMode !== "custom") merged.kindsMode = "all";
  merged.tags = Array.isArray(merged.tags) ? merged.tags.filter((t) => typeof t === "string") : [];
  return merged;
}

function loadRecentDays() {
  const raw = Number(readRawPref("recentDays", "7"));
  return RECENT_WINDOWS.includes(raw) ? raw : 7;
}

function loadGanttZoom() {
  const raw = Number(readRawPref("ganttZoom", "1"));
  return Number.isFinite(raw) ? Math.max(0.5, Math.min(3, raw)) : 1;
}

const initialExploreFilters = loadExploreFilters();
const initialViewer = typeof globalThis.window !== "undefined" ? (globalThis.window.__INFOHUB_VIEWER__ || null) : null;

export const state = {
  viewerData: initialViewer,
  viewerMode: !!initialViewer,
  tab: initialViewer ? "explore" : "today",
  views: [],
  scope: initialViewer ? "all" : (readRawPref("scope", "") || ""),
  serverScope: "mine",
  exploreSort: readRawPref("exploreSort", "activity") || "activity",
  exploreView: readRawPref("exploreView", "list") || "list",
  exploreFilters: initialExploreFilters,
  selectedTags: new Set(initialExploreFilters.tags),
  graphCfg: loadGraphCfg(),
  graphPos: {},
  ganttZoom: loadGanttZoom(),
  recentDays: loadRecentDays(),
  todayPage: { units: PAGE_STEP, messages: PAGE_STEP },
  todayOpen: readPref("todaySections.v2", {}),
  todayHide: { todo: [], schedule: [], recent: [], ...readPref("todayHide", {}) },
  groupsState: {
    query: "",
    hours: 72,
    source: "all",
    kind: "all",
    policy: "all",
    expanded: new Set(),
    messages: new Map(),
  },
  chat: [],
  chatBusy: false,
  chatDraft: "",
  searchQuery: "",
  panelFilters: readPref(PANEL_FILTER_KEY, {}),
};

const listeners = new Set();

export function onStateChange(fn) {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

function emit(topic) {
  for (const fn of listeners) {
    try {
      fn(topic, state);
    } catch {
      // keep other subscribers alive
    }
  }
}

export function scopeNow() {
  return state.scope || state.serverScope || "mine";
}

export function setScope(next) {
  const val = next === "all" ? "all" : next === "mine" ? "mine" : "";
  state.scope = val;
  if (val) writePref("scope", val);
  emit("scope");
}

export function setServerScope(next) {
  if (next === "all" || next === "mine") {
    state.serverScope = next;
    emit("serverScope");
  }
}

export function setTab(tab) {
  state.tab = tab;
  emit("tab");
}

export function setExploreSort(sort) {
  state.exploreSort = sort;
  writePref("exploreSort", sort);
  emit("explore");
}

export function setExploreView(view) {
  if (view === "list" || view === "graph" || view === "gantt") {
    state.exploreView = view;
    writePref("exploreView", view);
    emit("explore");
  }
}

export function saveExploreFilters() {
  state.exploreFilters.tags = [...state.selectedTags];
  writePref("exploreFilters", state.exploreFilters);
  emit("exploreFilters");
}

export function resetExploreFilters() {
  Object.assign(state.exploreFilters, {
    query: "",
    kinds: [],
    kindsMode: "all",
    days: 0,
    status: "",
    roots: false,
    context: false,
    tags: [],
  });
  state.selectedTags.clear();
  writePref("exploreFilters", state.exploreFilters);
  emit("exploreFilters");
}

export function exploreQuery() {
  const f = state.exploreFilters;
  const kindValue = f.kindsMode === "all" ? "" : (f.kinds.length ? f.kinds.join(",") : "__none__");
  const q = new URLSearchParams({
    tags: [...state.selectedTags].join(","),
    kind: kindValue,
    q: String(f.query || "").trim(),
    days: String(f.days || 0),
    status: f.status || "",
    roots: f.roots ? "1" : "0",
    mine: scopeNow() === "mine" ? "1" : "0",
    order: state.exploreSort,
    limit: "400",
  });
  return q.toString();
}

export function saveGraphCfg() {
  writePref("graphCfg", state.graphCfg);
}

export function setGanttZoom(zoom) {
  const clamped = Number.isFinite(zoom) ? Math.max(0.5, Math.min(3, zoom)) : 1;
  state.ganttZoom = clamped;
  writePref("ganttZoom", String(clamped));
  return clamped;
}

export function setRecentDays(days) {
  const next = RECENT_WINDOWS.includes(Number(days)) ? Number(days) : 7;
  state.recentDays = next;
  writePref("recentDays", String(next));
  state.todayPage.units = PAGE_STEP;
  state.todayPage.messages = PAGE_STEP;
  emit("recentDays");
  return next;
}

export function saveTodayOpen() {
  writePref("todaySections.v2", state.todayOpen);
}

export function saveTodayHide() {
  writePref("todayHide", state.todayHide);
}

export function colWidthsKey(tab, count) {
  return `cols:${tab}:${count}`;
}

export function loadColWidths(tab, count) {
  try {
    const parsed = JSON.parse(globalThis.localStorage?.getItem(colWidthsKey(tab, count)) || "null");
    if (Array.isArray(parsed) && parsed.length === count && parsed.every((n) => typeof n === "number" && Number.isFinite(n))) {
      return parsed;
    }
  } catch {
    // ignore malformed values
  }
  return count === 2 ? [1, 1.35] : Array(count).fill(1);
}

export function saveColWidths(tab, count, widths) {
  writePref(colWidthsKey(tab, count), widths);
}

// ------------------------------------------------ D-0887 Panel Filter Engine

function clonePanel(cfg) {
  return {
    ...cfg,
    kinds: Array.isArray(cfg.kinds) ? [...cfg.kinds] : [],
    statuses: Array.isArray(cfg.statuses) ? [...cfg.statuses] : [],
  };
}

function sanitizePanelPatch(patch) {
  if (!patch || typeof patch !== "object") return {};
  const out = {};
  if (Array.isArray(patch.kinds)) out.kinds = [...new Set(patch.kinds.map(String))];
  if (Array.isArray(patch.statuses)) out.statuses = [...new Set(patch.statuses.map(String))];
  if (patch.scopeMode === "inherit" || patch.scopeMode === "mine" || patch.scopeMode === "all") {
    out.scopeMode = patch.scopeMode;
  }
  for (const key of ["activityDays", "dueDays", "pageSize"]) {
    if (patch[key] !== undefined && Number.isFinite(Number(patch[key]))) {
      out[key] = Math.max(key === "pageSize" ? 1 : 0, Math.round(Number(patch[key])));
    }
  }
  for (const key of ["activitySince", "activityUntil", "dueSince", "dueUntil", "sort"]) {
    if (typeof patch[key] === "string") out[key] = patch[key].trim();
  }
  for (const key of ["includeOverdue", "includeUndated"]) {
    if (typeof patch[key] === "boolean") out[key] = patch[key];
  }
  if (typeof patch.schema === "number") out.schema = patch.schema;
  return out;
}

/**
 * Resolve effective panel filter with D-0887 precedence:
 * URL explicit params > saved panel preference > user default scope > system preset.
 */
export function resolvePanelFilter(panelId, { saved = state.panelFilters, urlOverrides = null, userScope = scopeNow() } = {}) {
  const base = clonePanel(PANEL_DEFAULTS[panelId] || FALLBACK_PANEL);
  const stored = saved && typeof saved === "object" ? sanitizePanelPatch(saved[panelId]) : {};
  const url = sanitizePanelPatch(urlOverrides);
  const merged = { ...base, ...stored, ...url };
  merged.effectiveScope = merged.scopeMode === "inherit" ? (userScope === "all" ? "all" : "mine") : merged.scopeMode;
  return merged;
}

export function getPanelFilter(panelId, urlOverrides = null) {
  return resolvePanelFilter(panelId, { saved: state.panelFilters, urlOverrides, userScope: scopeNow() });
}

export function setPanelFilter(panelId, patch) {
  const current = resolvePanelFilter(panelId, { saved: state.panelFilters, userScope: scopeNow() });
  const clean = sanitizePanelPatch(patch);
  const next = { ...clonePanel(current), ...clean, schema: 1 };
  delete next.effectiveScope;
  state.panelFilters = { ...state.panelFilters, [panelId]: next };
  writePref(PANEL_FILTER_KEY, state.panelFilters);
  emit(`panelFilter:${panelId}`);
  return resolvePanelFilter(panelId);
}

export function resetPanelFilter(panelId) {
  const next = { ...state.panelFilters };
  delete next[panelId];
  state.panelFilters = next;
  writePref(PANEL_FILTER_KEY, state.panelFilters);
  emit(`panelFilter:${panelId}`);
  return resolvePanelFilter(panelId);
}

export function effectiveScope(panelCfg) {
  if (!panelCfg || panelCfg.scopeMode === "inherit") return scopeNow();
  return panelCfg.scopeMode === "all" ? "all" : "mine";
}

export function countActiveFilters(panelId, cfg) {
  const def = PANEL_DEFAULTS[panelId] || FALLBACK_PANEL;
  if (!cfg) return 0;
  let count = 0;
  const arrDiff = (a = [], b = []) => a.length !== b.length || [...a].sort().join(",") !== [...b].sort().join(",");
  if (arrDiff(cfg.kinds, def.kinds)) count++;
  if (arrDiff(cfg.statuses, def.statuses)) count++;
  if (cfg.scopeMode !== def.scopeMode) count++;
  if (cfg.activityDays !== def.activityDays || cfg.activitySince !== def.activitySince || cfg.activityUntil !== def.activityUntil) count++;
  if (cfg.dueDays !== def.dueDays || cfg.dueSince !== def.dueSince || cfg.dueUntil !== def.dueUntil) count++;
  if (cfg.includeOverdue !== def.includeOverdue) count++;
  if (cfg.includeUndated !== def.includeUndated) count++;
  if (cfg.sort !== def.sort) count++;
  if (cfg.pageSize !== def.pageSize) count++;
  return count;
}

export function buildUnitQuery(panelCfg, extra = {}) {
  const cfg = panelCfg || FALLBACK_PANEL;
  const params = new URLSearchParams();
  if (Array.isArray(cfg.kinds)) {
    if (cfg.kinds.length === 0) params.set("kind", "__none__");
    else if (cfg.kinds.length < ALL_KINDS.length) params.set("kind", cfg.kinds.join(","));
  }
  if (Array.isArray(cfg.statuses) && cfg.statuses.length === 1) {
    params.set("status", cfg.statuses[0]);
  } else if (Array.isArray(cfg.statuses) && cfg.statuses.length > 1) {
    params.set("statuses", cfg.statuses.join(","));
  }
  params.set("mine", effectiveScope(cfg) === "mine" ? "1" : "0");
  const hasDueDays = cfg.dueDays > 0;
  if (cfg.activityDays > 0 && !hasDueDays) params.set("days", String(cfg.activityDays));
  if (cfg.activitySince) params.set("activity_since", cfg.activitySince);
  if (cfg.activityUntil) params.set("activity_until", cfg.activityUntil);
  if (hasDueDays) params.set("due_days", String(cfg.dueDays));
  if (cfg.dueSince) params.set("due_since", cfg.dueSince);
  if (cfg.dueUntil) params.set("due_until", cfg.dueUntil);
  params.set("include_overdue", cfg.includeOverdue ? "1" : "0");
  params.set("include_undated", cfg.includeUndated ? "1" : "0");
  if (cfg.sort) params.set("order", cfg.sort);
  if (cfg.pageSize) params.set("limit", String(cfg.pageSize));
  for (const [k, v] of Object.entries(extra || {})) {
    if (v != null && v !== "") params.set(k, String(v));
  }
  return params;
}
