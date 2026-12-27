// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Global search results view across Units, Messages, People, Chats, and Tags.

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

function filterSearchUnits(units, cfg, nowTs) {
  const kindSet = new Set(cfg.kinds || []);
  const statusSet = new Set(cfg.statuses || []);
  const scope = effectiveScope(cfg);
  const cutoff = cfg.activityDays > 0 ? nowTs - cfg.activityDays * 86400 : 0;

  return (units || []).filter((u) => {
    if (kindSet.size > 0 && kindSet.size < ALL_KINDS.length && !kindSet.has(u.kind)) return false;
    if (kindSet.size === 0) return false;
    if (statusSet.size > 0 && !statusSet.has(u.status)) return false;
    if (scope === "mine" && !u.for_me) return false;
    if (cutoff && (u.last_activity_at || u.updated_at || u.created_at || 0) < cutoff) return false;
    return true;
  });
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
  const q = String(ctx.query ?? state.searchQuery ?? "").trim();
  if (!q) {
    container.replaceChildren(
      el(
        "div",
        { class: "grid g2" },
        ctx.lane(ctx.t("Search"), 0, [], ctx.t("Nothing here.")),
        ctx.lane(ctx.t("Units"), 0, [], ctx.t("No matching units.")),
      ),
    );
    return;
  }

  const d = await ctx.api(`/api/search?q=${encodeURIComponent(q)}`, undefined, { signal: ctx.signal });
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

  const cfg = getPanelFilter(PANEL_ID);
  const activeCount = countActiveFilters(PANEL_ID, cfg);
  const units = activeCount > 0 ? filterSearchUnits(rawUnits, cfg, ctx.now()) : rawUnits;
  const pageLimit = Math.max(1, Number(cfg.pageSize || 60));
  const shownUnits = units.slice(0, pageLimit);
  const shownMessages = rawMessages.slice(0, pageLimit);

  const filterBtn = ctx.createFilterButton({
    panelId: PANEL_ID,
    title: `${ctx.t("Search")} · ${ctx.t("Panel filters")}`,
    shown: shownUnits.length,
    total: units.length,
    kinds: ALL_KINDS,
    showDue: false,
    onChange: () => ctx.render(true),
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
            resetPanelFilter(PANEL_ID);
            ctx.render(true);
          },
        }, ctx.t("Reset"))
      : null,
  );

  const leftNodes = [
    summaryBar,
    ...(facetNodes.length ? facetNodes : [el("div", { class: "empty" }, ctx.t("No people, chats or tags matched."))]),
  ];

  const leftLane = ctx.lane(
    ctx.t("Matches for “{q}”", { q }),
    people.length + channels.length + tags.length,
    leftNodes,
    { headerRight: filterBtn },
  );

  const unitNodes = shownUnits.map((u) => ctx.unitCard(u, { highlightMine: effectiveScope(cfg) === "all" && !!u.for_me }));
  const messageNodes = shownMessages.map((m) => ctx.msgCard(m, {
    teach: !state.viewerMode,
    extra: m.unit_id
      ? el("button", {
          type: "button",
          class: "b",
          onclick: (e) => ctx.openUnit(m.unit_id, { x: e.clientX, y: e.clientY }),
        }, ctx.t("View details"))
      : null,
  }));

  const rightCol = el(
    "div",
    { class: "grid", style: "grid-template-columns:1fr" },
    ctx.lane(
      ctx.t("Units"),
      activeCount > 0 ? `${shownUnits.length}/${units.length}` : shownUnits.length,
      unitNodes,
      ctx.t("No matching units."),
    ),
    ctx.lane(
      ctx.t("Messages"),
      rawMessages.length,
      messageNodes,
      ctx.t("No matching messages."),
    ),
  );

  container.replaceChildren(el("div", { class: "grid g2" }, leftLane, rightCol));
}
