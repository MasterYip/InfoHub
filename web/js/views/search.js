// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Global search results view across Units, Messages, People, Chats, and Tags.

import { closeFilterPopover } from "../components/filter-popover.js";
import { el } from "../dom-core.js";
import {
  ALL_KINDS,
  countActiveFilters,
  effectiveScope,
  getPanelFilter,
  resetPanelFilter,
  state,
} from "../state.js";

const PANEL_ID = "search:results";
const SEARCH_STATUSES = ["open", "done"];

function parseDateBound(ymd, endOfDay = false) {
  if (!ymd) return 0;
  const parts = String(ymd).split("-").map(Number);
  if (parts.length !== 3 || parts.some((n) => !Number.isFinite(n))) return 0;
  const dt = new Date(parts[0], parts[1] - 1, parts[2], endOfDay ? 23 : 0, endOfDay ? 59 : 0, endOfDay ? 59 : 0);
  return dt.getTime() / 1000;
}

function matchesTimeWindow(startTs, endTs, days, since, until, nowTs) {
  const sinceTs = since ? parseDateBound(since, false) : (days > 0 ? nowTs - days * 86400 : 0);
  const untilTs = until ? parseDateBound(until, true) : 0;
  if (!sinceTs && !untilTs) return true;
  if (!startTs && !endTs) return false;
  const lo = startTs || endTs;
  const hi = Math.max(lo, endTs || lo);
  if (sinceTs && hi < sinceTs) return false;
  if (untilTs && lo > untilTs) return false;
  return true;
}

function syncSearchUrl(q) {
  if (typeof globalThis.history?.replaceState !== "function" || typeof globalThis.location === "undefined") return;
  try {
    const url = new URL(globalThis.location.href);
    const cur = url.searchParams.get("q") || "";
    const curTab = url.searchParams.get("tab") || "";
    let changed = false;
    if (q) {
      if (cur !== q) {
        url.searchParams.set("q", q);
        changed = true;
      }
      if (curTab !== "search") {
        url.searchParams.set("tab", "search");
        changed = true;
      }
    } else if (cur) {
      url.searchParams.delete("q");
      changed = true;
    }
    if (changed) globalThis.history.replaceState(null, "", `${url.pathname}${url.search}${url.hash}`);
  } catch {
    // ignore malformed location in headless test envs
  }
}

function filterSearchUnits(units, cfg, nowTs) {
  const kindSet = new Set(cfg.kinds || []);
  const statusSet = new Set(cfg.statuses || []);
  const scope = effectiveScope(cfg);
  const hasActWindow = cfg.activityDays > 0 || !!cfg.activitySince || !!cfg.activityUntil;

  const filtered = (units || []).filter((u) => {
    if (kindSet.size === 0) return false;
    if (kindSet.size < ALL_KINDS.length && !kindSet.has(u.kind)) return false;
    if (statusSet.size > 0 && !statusSet.has(u.status)) return false;
    if (scope === "mine" && !u.for_me) return false;
    if (hasActWindow) {
      const actStart = Number(u.first_activity_at || u.created_at || u.last_activity_at || 0);
      const actEnd = Number(u.last_evidence_at || u.last_activity_at || u.updated_at || actStart || 0);
      if (!matchesTimeWindow(actStart, actEnd, cfg.activityDays, cfg.activitySince, cfg.activityUntil, nowTs)) {
        return false;
      }
    }
    return true;
  });

  const sortKey = cfg.sort || "activity";
  filtered.sort((a, b) => {
    if (sortKey === "title") return String(a.title || "").localeCompare(String(b.title || ""));
    if (sortKey === "messages") return (b.n_messages || 0) - (a.n_messages || 0) || (a.id || 0) - (b.id || 0);
    if (sortKey === "created") return (b.created_at || 0) - (a.created_at || 0) || (a.id || 0) - (b.id || 0);
    if (sortKey === "oldest") return (a.last_activity_at || a.updated_at || Infinity) - (b.last_activity_at || b.updated_at || Infinity) || (a.id || 0) - (b.id || 0);
    if (sortKey === "due") return (a.due_at || a.start_at || Infinity) - (b.due_at || b.start_at || Infinity) || (a.id || 0) - (b.id || 0);
    return (b.last_activity_at || b.updated_at || 0) - (a.last_activity_at || a.updated_at || 0) || (a.id || 0) - (b.id || 0);
  });
  return filtered;
}

function facetBlock(ctx, title, items, makeNode) {
  if (!items.length) return null;
  return el(
    "div",
    {},
    el("div", { class: "day" }, ctx.t("{title} ({n})", { title, n: items.length })),
    el("div", { class: "chips" }, ...items.map(makeNode)),
  );
}

export async function render(container, ctx) {
  let q = String(ctx.query ?? state.searchQuery ?? "").trim();
  if (!q && typeof globalThis.location !== "undefined") {
    try {
      const urlQ = new URLSearchParams(globalThis.location.search || "").get("q") || "";
      if (urlQ.trim()) {
        q = urlQ.trim();
        state.searchQuery = q;
        const qEl = document.getElementById("q");
        if (qEl && !qEl.value) qEl.value = q;
      }
    } catch {
      // ignore malformed location
    }
  }
  syncSearchUrl(q);

  if (!q) {
    container.replaceChildren(
      el(
        "div",
        { class: "search-page" },
        el(
          "div",
          { class: "grid g2 search-grid" },
          ctx.lane(ctx.t("Search"), 0, [], ctx.t("Search (Enter)")),
          ctx.lane(ctx.t("Units"), 0, [], ctx.t("No matching results.")),
        ),
      ),
    );
    return;
  }

  const cfg = getPanelFilter(PANEL_ID);
  const activeCount = countActiveFilters(PANEL_ID, cfg);
  const pageLimit = Math.max(1, Number(cfg.pageSize || 60));
  const fetchLimit = Math.max(60, Math.min(500, pageLimit));

  const d = await ctx.api(`/api/search?q=${encodeURIComponent(q)}&limit=${fetchLimit}`, undefined, { signal: ctx.signal });
  if (ctx.signal?.aborted) return;

  if (d?.error && !d.units && !d.messages) {
    container.replaceChildren(
      el("div", { class: "view-placeholder" }, el("h2", {}, ctx.t("Search")), el("p", {}, d.error)),
    );
    return;
  }

  const rawUnits = Array.isArray(d.units) ? d.units : [];
  const rawMessages = Array.isArray(d.messages) ? d.messages : [];
  const people = Array.isArray(d.people) ? d.people : [];
  const channels = Array.isArray(d.channels) ? d.channels : [];
  const tags = Array.isArray(d.tags) ? d.tags : [];

  const units = activeCount > 0 ? filterSearchUnits(rawUnits, cfg, ctx.now()) : rawUnits;
  const shownUnits = units.slice(0, pageLimit);
  const shownMessages = rawMessages.slice(0, pageLimit);

  const filterBtn = ctx.createFilterButton({
    panelId: PANEL_ID,
    title: `${ctx.t("Search")} · ${ctx.t("Panel filters")}`,
    shown: shownUnits.length,
    total: units.length,
    kinds: ALL_KINDS,
    statuses: SEARCH_STATUSES,
    showDue: false,
    onChange: () => {
      closeFilterPopover();
      ctx.render(true);
    },
  });

  const facetNodes = [
    facetBlock(ctx, ctx.t("People"), people, (p) => el(
      "button",
      {
        type: "button",
        class: "chip",
        title: ctx.t("{n} msgs", { n: p.n || 0 }),
        onclick: () => ctx.goTag(`person:${p.sender_name}`),
      },
      ctx.srcBadge(p.source),
      " ",
      p.sender_name || "",
      " ",
      el("i", {}, p.n || 0),
    )),
    facetBlock(ctx, ctx.t("Chats"), channels, (c) => el(
      "button",
      {
        type: "button",
        class: "chip",
        title: `${ctx.wordName(c.policy || "")} · ${ctx.t("{n} msgs", { n: c.n || 0 })}`,
        onclick: () => ctx.goTag(`channel:${c.channel_name || c.channel}`),
      },
      ctx.srcBadge(c.source, c.account),
      " ",
      c.channel_name || c.channel || "",
      " ",
      el("i", {}, c.n || 0),
    )),
    facetBlock(ctx, ctx.t("Tags"), tags, (tagItem) => el(
      "button",
      {
        type: "button",
        class: "chip",
        onclick: () => ctx.goTag(tagItem.tag),
      },
      tagItem.tag,
      " ",
      el("i", {}, tagItem.n || 0),
    )),
  ].filter(Boolean);

  const summaryBar = el(
    "div",
    { class: "lane-tools", style: "margin-bottom:10px" },
    el("span", { class: "status" }, ctx.t("Showing {shown} / matching {total}", { shown: shownUnits.length, total: units.length })),
    activeCount > 0
      ? el("button", {
          type: "button",
          class: "btn ghost sm",
          onclick: () => {
            closeFilterPopover();
            resetPanelFilter(PANEL_ID);
            ctx.render(true);
          },
        }, ctx.t("Reset"))
      : null,
  );

  const leftNodes = [
    summaryBar,
    ...(facetNodes.length
      ? facetNodes
      : [el("div", { class: "empty" }, units.length || rawMessages.length ? ctx.t("No people, chats or tags matched.") : ctx.t("No matching results."))]),
  ];

  const leftLane = ctx.lane(
    ctx.t("Matches for “{q}”", { q }),
    people.length + channels.length + tags.length,
    leftNodes,
    { headerRight: filterBtn },
  );

  const unitNodes = shownUnits.map((u) => ctx.unitCard(u, { highlightMine: effectiveScope(cfg) === "all" && !!u.for_me }));
  const messageNodes = shownMessages.map((m) => ctx.msgCard(m, {
    teach: false,
    extra: m.unit_id
      ? el("button", {
          type: "button",
          class: "b",
          onclick: (e) => ctx.openUnit(m.unit_id, { x: e.clientX, y: e.clientY }),
        }, ctx.t("View details"))
      : null,
  }));

  const unitCountBadge = activeCount > 0 || units.length > shownUnits.length
    ? `${shownUnits.length}/${units.length}`
    : shownUnits.length;
  const msgCountBadge = rawMessages.length > shownMessages.length
    ? `${shownMessages.length}/${rawMessages.length}`
    : rawMessages.length;

  const rightCol = el(
    "div",
    { class: "grid search-right", style: "grid-template-columns:1fr" },
    ctx.lane(
      ctx.t("Units"),
      unitCountBadge,
      unitNodes,
      ctx.t("No matching units."),
    ),
    ctx.lane(
      ctx.t("Messages"),
      msgCountBadge,
      messageNodes,
      ctx.t("No matching messages."),
    ),
  );

  container.replaceChildren(
    el("div", { class: "search-page" }, el("div", { class: "grid g2 search-grid" }, leftLane, rightCol)),
  );
}
