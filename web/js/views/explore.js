// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Explore view (also hosts saved views) with shared sidebar, tag search, and List/Graph/Gantt modes.

import { el, kColor } from "../dom-core.js";
import {
  ALL_KINDS,
  exploreQuery,
  resetExploreFilters,
  saveExploreFilters,
  setExploreSort,
  setExploreView,
  state,
} from "../state.js";

const TAG_PREVIEW_LIMIT = 40;
const TAG_CACHE_TTL_MS = 60_000;
const EXPLORE_LIMIT = 400;
const ORDER_LABELS = {
  activity: "Recent activity",
  oldest: "Oldest activity",
  due: "Due / date",
  created: "Newest",
  messages: "Most messages (all subtopics)",
  descendants: "Most subtopics (all levels)",
  children: "Most direct subtopics",
  title: "Title A–Z",
};
const tagCache = new Map();
let syncListenerBound = false;
let tagSearchQuery = "";
const expandedNamespaces = new Set();

export function invalidateTagCache() {
  tagCache.clear();
}

function bindSyncInvalidation() {
  if (syncListenerBound || typeof document === "undefined") return;
  const pollBtn = document.getElementById("poll");
  if (!pollBtn?.addEventListener) return;
  syncListenerBound = true;
  pollBtn.addEventListener("click", () => tagCache.clear());
}

async function fetchTagsCached(ctx, days) {
  bindSyncInvalidation();
  const key = `${state.viewerMode ? "v" : "live"}:${Number(days || 0)}`;
  const cached = tagCache.get(key);
  const nowMs = Date.now();
  if (cached && cached.api === ctx.api && nowMs - cached.ts < TAG_CACHE_TTL_MS) {
    return cached.tags;
  }
  const tagUrl = `/api/tags${days ? `?days=${days}` : ""}`;
  const rawTags = await ctx.api(tagUrl, undefined, { signal: ctx.signal });
  if (!ctx.signal?.aborted && Array.isArray(rawTags)) {
    tagCache.set(key, { api: ctx.api, ts: Date.now(), tags: rawTags });
  }
  return rawTags;
}

function captureExploreFocus() {
  const active = typeof document !== "undefined" ? document.activeElement : null;
  if (!active || (active.id !== "explore-tag-search" && active.id !== "explore-keywords")) return null;
  return {
    id: active.id,
    start: typeof active.selectionStart === "number" ? active.selectionStart : null,
    end: typeof active.selectionEnd === "number" ? active.selectionEnd : null,
  };
}

function restoreExploreFocus(snap) {
  if (!snap || typeof document === "undefined") return;
  const node = document.getElementById(snap.id);
  if (!node) return;
  node.focus?.({ preventScroll: true });
  if (snap.start != null && snap.end != null && typeof node.setSelectionRange === "function") {
    try {
      const max = String(node.value || "").length;
      node.setSelectionRange(Math.min(snap.start, max), Math.min(snap.end, max));
    } catch {
      // ignore inputs that disallow selection ranges
    }
  }
}

function savedViewQuery(view, overrides = {}) {
  const tags = overrides.tags ?? view.tags ?? [];
  const kind = overrides.kind ?? view.kind ?? "";
  const status = overrides.status ?? view.status ?? "";
  const order = overrides.order ?? view.order ?? "activity";
  const mine = overrides.mine ?? (view.mine ? "1" : "0");
  const params = new URLSearchParams({
    tags: Array.isArray(tags) ? tags.join(",") : String(tags || ""),
    kind: String(kind || ""),
    q: String(overrides.q || "").trim(),
    days: String(overrides.days || 0),
    status: String(status || ""),
    roots: overrides.roots ? "1" : "0",
    mine: mine === "1" || mine === true ? "1" : "0",
    order: String(order || "activity"),
    limit: "400",
  });
  return params.toString();
}

function makeSelect(id, options, value, onChange) {
  const control = el("select", { id, class: "graph-sel", style: "width:100%" });
  for (const [val, label] of options) {
    control.appendChild(el("option", { value: String(val), selected: String(val) === String(value) }, label));
  }
  control.onchange = () => onChange(control.value);
  return control;
}

function makeModeToggle(ctx, onSwitch) {
  const pick = (value, label) => el("button", {
    type: "button",
    class: `chip${state.exploreView === value ? " on" : ""}`,
    "aria-pressed": String(state.exploreView === value),
    onclick: () => {
      setExploreView(value);
      onSwitch();
    },
  }, label);
  return el(
    "span",
    { class: "mode-toggle" },
    pick("list", ctx.t("☰ List")),
    pick("graph", ctx.t("⚹ Graph")),
    pick("gantt", ctx.t("▥ Gantt")),
  );
}

function buildTagBrowser(ctx, rawTags, selectedSet, onToggleTag) {
  const groups = {};
  for (const item of Array.isArray(rawTags) ? rawTags : []) {
    if (!item?.tag) continue;
    const colon = item.tag.indexOf(":");
    const ns = colon > 0 ? item.tag.slice(0, colon) : "other";
    (groups[ns] ||= []).push(item);
  }

  const listWrap = el("div", { class: "explore-tag-groups" });

  const paintGroups = () => {
    const needle = tagSearchQuery.trim().toLocaleLowerCase();
    const sections = [];

    for (const [ns, list] of Object.entries(groups)) {
      const matched = needle
        ? list.filter((item) => item.tag.toLocaleLowerCase().includes(needle))
        : list;
      if (!matched.length) continue;

      const isExpanded = !!needle || expandedNamespaces.has(ns);
      const visible = isExpanded ? matched : matched.slice(0, TAG_PREVIEW_LIMIT);
      const hiddenCount = matched.length - visible.length;

      sections.push(
        el(
          "div",
          { class: "chips" },
          el("span", {
            class: "status",
            title: ns === "source" ? ctx.t("Includes sources of linked subtopics at every level") : "",
          }, `${ns}:`),
          ...visible.map((item) => el(
            "button",
            {
              type: "button",
              class: `chip${selectedSet.has(item.tag) ? " on" : ""}`,
              "aria-pressed": String(selectedSet.has(item.tag)),
              onclick: () => onToggleTag(item.tag),
            },
            item.tag.includes(":") ? item.tag.slice(ns.length + 1) : item.tag,
            " ",
            el("i", {}, item.n),
          )),
          !needle && matched.length > TAG_PREVIEW_LIMIT
            ? el("button", {
                type: "button",
                class: "btn ghost sm",
                onclick: () => {
                  if (expandedNamespaces.has(ns)) expandedNamespaces.delete(ns);
                  else expandedNamespaces.add(ns);
                  paintGroups();
                },
              }, expandedNamespaces.has(ns) ? ctx.t("Collapse") : `${ctx.t("All")} (+${hiddenCount})`)
            : null,
        ),
      );
    }

    if (!sections.length) {
      sections.push(el("div", { class: "empty" }, ctx.t("Nothing here.")));
    }
    listWrap.replaceChildren(...sections);
  };

  const searchInp = el("input", {
    id: "explore-tag-search",
    type: "search",
    value: tagSearchQuery,
    placeholder: `${ctx.t("Search")} ${ctx.t("Tags").toLocaleLowerCase()}…`,
    style: "width:100%;margin-bottom:8px",
    oninput: (e) => {
      tagSearchQuery = e.target.value;
      paintGroups();
    },
  });

  paintGroups();
  return el("div", {}, searchInp, listWrap);
}

async function renderModePanel(container, ctx, sidebarLane, filterQ, { days = 0, context = false, titlePrefix = null, scope = null, onShellMounted = null } = {}) {
  const modeToggle = makeModeToggle(ctx, () => ctx.render(true));
  const resolvedScope = scope || (typeof ctx.scopeNow === "function" ? ctx.scopeNow() : "mine");
  const showMine = resolvedScope === "all";

  if (state.exploreView === "graph") {
    const panel = el("section", { class: "lane explore-view-frame" });
    panel.appendChild(
      el("div", { class: "lane-head" }, el("span", { class: "lane-title-group" }, titlePrefix || ctx.t("Info-unit graph")), el("div", { class: "lane-head-right" }, modeToggle)),
    );
    container.replaceChildren(el("div", { class: "grid g2" }, sidebarLane, panel));
    ctx.enhanceGrids?.(container);
    onShellMounted?.();
    const graphMod = await import("./graph.js");
    if (ctx.signal?.aborted) return;
    await graphMod.renderGraph(panel, ctx, { query: filterQ, context, embedded: true });
    return;
  }

  if (state.exploreView === "gantt") {
    const panel = el("section", { class: "lane explore-view-frame" });
    const loading = el("div", { class: "status", style: "padding:12px 14px" }, ctx.t("Loading timeline…"));
    panel.append(
      el("div", { class: "lane-head" }, el("span", { class: "lane-title-group" }, titlePrefix || ctx.t("Topic timeline")), el("div", { class: "lane-head-right" }, modeToggle)),
      loading,
    );
    container.replaceChildren(el("div", { class: "grid g2" }, sidebarLane, panel));
    ctx.enhanceGrids?.(container);
    onShellMounted?.();
    const units = await ctx.api(`/api/units?${filterQ}`, undefined, { signal: ctx.signal });
    if (ctx.signal?.aborted) return;
    const list = Array.isArray(units) ? units : (units?.items || []);
    loading.remove();
    const ganttMod = await import("./gantt.js");
    if (ctx.signal?.aborted) return;
    await ganttMod.renderGantt(panel, ctx, list, { days, embedded: true, showMine });
    return;
  }

  const listPanel = el("section", { class: "lane" });
  const listLoading = el("div", { class: "status", style: "padding:12px 14px" }, ctx.t("Loading…"));
  listPanel.append(
    el("div", { class: "lane-head" }, el("span", { class: "lane-title-group" }, titlePrefix || ctx.t("Matching units")), el("div", { class: "lane-head-right" }, modeToggle)),
    listLoading,
  );
  container.replaceChildren(el("div", { class: "grid g2" }, sidebarLane, listPanel));
  ctx.enhanceGrids?.(container);
  onShellMounted?.();

  const units = await ctx.api(`/api/units?${filterQ}`, undefined, { signal: ctx.signal });
  if (ctx.signal?.aborted) return;
  const list = Array.isArray(units) ? units : (units?.items || []);
  const totalCount = typeof units?.total === "number" ? units.total : null;
  const truncated = (totalCount != null && totalCount > list.length) || list.length >= EXPLORE_LIMIT;
  const truncNotice = truncated
    ? el(
        "div",
        {
          class: "status",
          style: "padding:6px 10px;margin-bottom:8px;border:1px solid var(--line);border-radius:var(--radius-sm);background:var(--card)",
        },
        totalCount != null
          ? ctx.t("Showing {shown} / matching {total}", { shown: list.length, total: totalCount })
          : ctx.t("Showing first {n} matches — narrow filters to see more.", { n: EXPLORE_LIMIT }),
      )
    : null;
  const countLabel = truncated ? (totalCount != null ? `${list.length}/${totalCount}` : `${list.length}+`) : list.length;
  const cards = list.map((u) => ctx.unitCard(u, { highlightMine: showMine && !!u.for_me }));
  const ulane = ctx.lane(
    titlePrefix || ctx.t("Matching units"),
    countLabel,
    truncNotice ? [truncNotice, ...cards] : cards,
    {
      empty: ctx.t("Nothing here."),
      headerRight: modeToggle,
    },
  );
  listLoading.remove();
  if (listPanel.parentNode?.replaceChild) {
    listPanel.parentNode.replaceChild(ulane, listPanel);
  } else {
    container.replaceChildren(el("div", { class: "grid g2" }, sidebarLane, ulane));
  }
}

async function renderSavedViewMode(container, ctx, view) {
  const title = ctx.lang() === "zh" ? (view.name_zh || ctx.t(view.name || "")) : (view.name || "");
  const tags = Array.isArray(view.tags) ? view.tags : [];
  const filterQ = savedViewQuery(view);
  const orderKey = view.order || "activity";
  const orderLabel = ctx.t(ORDER_LABELS[orderKey] || orderKey);
  const kindLabel = view.kind
    ? String(view.kind).split(",").map((k) => k.trim()).filter(Boolean).map((k) => ctx.kindName(k)).join(", ")
    : ctx.t("All kinds");
  const statusLabel = !view.status
    ? ctx.t("Open + done")
    : view.status === "all"
      ? ctx.t("All statuses")
      : String(view.status).split(",").map((s) => s.trim()).filter(Boolean).map((s) => ctx.wordName(s)).join(", ");

  const kvRow = (label, val) => (val ? el("tr", {}, el("td", {}, label), el("td", {}, val)) : null);
  const table = el(
    "table",
    { class: "filter-kv" },
    kvRow(ctx.t("Scope"), view.mine ? ctx.t("For me") : ctx.t("Everything")),
    kvRow(ctx.t("Sort"), orderLabel),
    kvRow(ctx.t("Kind"), kindLabel),
    kvRow(ctx.t("Status"), statusLabel),
  );

  const tagChips = tags.length
    ? el("div", { class: "chips" }, ...tags.map((tag) => el("button", {
        type: "button",
        class: "chip on",
        onclick: () => ctx.goTag(tag),
      }, tag)))
    : el("div", { class: "status" }, ctx.t("All"));

  const sidebar = ctx.lane(
    title || ctx.t("Explore"),
    null,
    [
      table,
      el("div", { class: "day" }, ctx.t("Tags")),
      tagChips,
      el("div", { class: "acts", style: "margin-top:10px" }, el("button", {
        type: "button",
        class: "btn primary",
        onclick: () => {
          Object.assign(state.exploreFilters, {
            query: "",
            kinds: view.kind ? String(view.kind).split(",").filter(Boolean) : [],
            kindsMode: view.kind ? "custom" : "all",
            days: 0,
            status: view.status || "",
            roots: false,
            context: false,
          });
          state.selectedTags = new Set(tags);
          if (view.order) setExploreSort(view.order);
          saveExploreFilters();
          ctx.navigate("explore");
        },
      }, ctx.t("Explore"))),
    ],
  );

  await renderModePanel(container, ctx, sidebar, filterQ, {
    days: 0,
    context: false,
    titlePrefix: title,
    scope: view.mine ? "mine" : "all",
  });
}

export async function render(container, ctx) {
  if (ctx.view) {
    await renderSavedViewMode(container, ctx, ctx.view);
    return;
  }

  const focusSnap = captureExploreFocus();
  const f = state.exploreFilters;
  const rawTags = await fetchTagsCached(ctx, f.days);
  if (ctx.signal?.aborted) return;

  const apply = () => {
    saveExploreFilters();
    return ctx.render(true);
  };

  const keyword = el("input", {
    id: "explore-keywords",
    value: f.query || "",
    placeholder: ctx.t("Title / summary; spaces = AND"),
    style: "flex:1;min-width:0",
  });
  const searchForm = el(
    "form",
    {
      style: "display:flex;gap:6px;align-items:center;margin-bottom:10px",
      onsubmit: (e) => {
        e.preventDefault();
        f.query = keyword.value.trim();
        apply();
      },
    },
    keyword,
    el("button", { class: "btn primary", type: "submit" }, ctx.t("Apply")),
  );

  const sortSel = makeSelect(
    "explore-sort",
    [
      ["activity", ctx.t("Recent activity")],
      ["oldest", ctx.t("Oldest activity")],
      ["due", ctx.t("Due / date")],
      ["created", ctx.t("Newest")],
      ["messages", ctx.t("Most messages (all subtopics)")],
      ["descendants", ctx.t("Most subtopics (all levels)")],
      ["children", ctx.t("Most direct subtopics")],
      ["title", ctx.t("Title A–Z")],
    ],
    state.exploreSort,
    (val) => {
      setExploreSort(val);
      ctx.render(true);
    },
  );

  const daysSel = makeSelect(
    "explore-days",
    [
      [0, ctx.t("All time")],
      [1, ctx.t("Last 24h")],
      [3, ctx.t("Last 3 days")],
      [7, ctx.t("Last 7 days")],
      [14, ctx.t("Last 14 days")],
      [30, ctx.t("Last 30 days")],
    ],
    f.days,
    (val) => {
      f.days = Number(val);
      apply();
    },
  );

  const statusSel = makeSelect(
    "explore-status",
    [
      ["", ctx.t("Open + done")],
      ["open", ctx.t("Open")],
      ["done", ctx.t("Done")],
      ["dropped", ctx.t("Ignored")],
      ["all", ctx.t("All statuses")],
    ],
    f.status,
    (val) => {
      f.status = val;
      apply();
    },
  );

  const checkbox = (id, label, key) => {
    const input = el("input", {
      id,
      type: "checkbox",
      checked: !!f[key],
      style: "width:auto",
      onchange: (e) => {
        f[key] = e.target.checked;
        apply();
      },
    });
    return el("label", { style: "display:flex;align-items:center;gap:6px;margin:6px 0;font-size:var(--fs-sm);cursor:pointer" }, input, label);
  };

  const allKindsOn = f.kindsMode === "all";
  const kindsRow = el(
    "div",
    { id: "explore-kinds", class: "chips" },
    el("button", {
      type: "button",
      class: `chip kind-chip${allKindsOn ? " on" : ""}`,
      "aria-pressed": String(allKindsOn),
      title: ctx.t("Show every kind"),
      onclick: () => {
        f.kindsMode = allKindsOn ? "custom" : "all";
        f.kinds = [];
        apply();
      },
    }, ctx.t("All kinds")),
    ...ALL_KINDS.map((k) => {
      const on = allKindsOn || f.kinds.includes(k);
      return el("button", {
        type: "button",
        class: `chip kind-chip${on ? " on" : ""}`,
        "aria-pressed": String(on),
        onclick: () => {
          if (f.kindsMode === "all") {
            f.kindsMode = "custom";
            f.kinds = ALL_KINDS.filter((x) => x !== k);
          } else {
            const next = [...f.kinds];
            const idx = next.indexOf(k);
            if (idx < 0) next.push(k);
            else next.splice(idx, 1);
            if (next.length === ALL_KINDS.length) {
              f.kindsMode = "all";
              f.kinds = [];
            } else {
              f.kinds = next;
            }
          }
          apply();
        },
      }, el("i", { class: "dot", style: `background:${kColor(k)}` }), ctx.kindName(k));
    }),
  );

  const selectedTagsRow = state.selectedTags.size
    ? el("div", { class: "chips" }, ...[...state.selectedTags].map((tag) => el("button", {
        type: "button",
        class: "chip on",
        onclick: () => {
          state.selectedTags.delete(tag);
          apply();
        },
      }, `${tag} ×`)))
    : null;

  const kvRow = (label, control) => el("tr", {}, el("td", {}, label), el("td", {}, control));
  const table = el(
    "table",
    { class: "filter-kv" },
    kvRow(ctx.t("Sort"), sortSel),
    kvRow(ctx.t("Activity"), daysSel),
    kvRow(ctx.t("Status"), statusSel),
  );

  const clearBtn = el("button", {
    id: "explore-reset",
    type: "button",
    class: "b",
    onclick: () => {
      tagSearchQuery = "";
      expandedNamespaces.clear();
      resetExploreFilters();
      ctx.render(true);
    },
  }, ctx.t("Clear filters"));

  const tagBrowser = buildTagBrowser(ctx, rawTags, state.selectedTags, (tag) => {
    if (state.selectedTags.has(tag)) state.selectedTags.delete(tag);
    else state.selectedTags.add(tag);
    apply();
  });

  const tagLane = ctx.lane(ctx.t("Sort & filters"), null, [
    searchForm,
    table,
    el("div", { class: "day" }, ctx.t("Kinds (All kinds toggles all)")),
    kindsRow,
    checkbox("explore-roots", ctx.t("Top-level matches only"), "roots"),
    checkbox("explore-context", ctx.t("Show linked context (Graph)"), "context"),
    el("div", { class: "empty", style: "text-align:left;padding:6px 2px" }, ctx.t("Top-level keeps the outermost matches; a parent outside your filters does not hide a match. List and Graph share filters. Context adds faded neighbors only when enabled.")),
    clearBtn,
    el("div", { class: "day" }, ctx.t("Tags — OR within a namespace, AND across")),
    selectedTagsRow,
    tagBrowser,
  ]);

  const filterQ = exploreQuery();
  await renderModePanel(container, ctx, tagLane, filterQ, {
    days: f.days,
    context: !!f.context,
    onShellMounted: () => restoreExploreFocus(focusSnap),
  });
}
