// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Today view: 3-column workspace (To do, Schedule, Recent) with D-0887 per-lane filters.

import { refreshFilterPopoverMeta } from "../components/filter-popover.js";
import { el } from "../dom-core.js";
import {
  ALL_KINDS,
  PAGE_STEP,
  PANEL_DEFAULTS,
  buildUnitQuery,
  countActiveFilters,
  effectiveScope,
  getPanelFilter,
  resetPanelFilter,
  resolvePanelFilter,
  saveTodayOpen,
  setServerScope,
  state,
} from "../state.js";

const RANGES = [
  ["week", "Within 7 days", 7],
  ["future", "Future", Infinity],
];
const SORT_LABELS = {
  due: "Due / date",
  activity: "Recent activity",
  oldest: "Oldest activity",
  created: "Newest",
  messages: "Most messages (all subtopics)",
  title: "Title A–Z",
};

function byRange(list, when, nowTs = Date.now() / 1000) {
  const midnight = new Date();
  midnight.setHours(0, 0, 0, 0);
  const past = { key: "past", label: "Past", items: [] };
  const out = RANGES.map(([key, label]) => ({ key, label, items: [] }));
  for (const unit of list || []) {
    const ts = when(unit);
    if (!ts) {
      out[out.length - 1].items.push(unit);
      continue;
    }
    const day = new Date(ts * 1000);
    day.setHours(0, 0, 0, 0);
    const offset = Math.round((day - midnight) / 86400000);
    if (offset < 0 || (unit.status && unit.status !== "open" && ts < nowTs)) {
      past.items.push(unit);
      continue;
    }
    const idx = RANGES.findIndex(([, , upTo]) => offset < upTo);
    out[idx >= 0 ? idx : out.length - 1].items.push(unit);
  }
  return [past, ...out].filter((r) => r.items.length);
}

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

function applyPanelFilterToUnits(units, panelCfg, nowTs, { applyDue = true } = {}) {
  const kindSet = new Set(panelCfg.kinds || []);
  const statusSet = new Set(panelCfg.statuses || []);
  const hasDueWindow = applyDue && (panelCfg.dueDays > 0 || !!panelCfg.dueSince || !!panelCfg.dueUntil);
  const hasActWindow = panelCfg.activityDays > 0 || !!panelCfg.activitySince || !!panelCfg.activityUntil;
  const filtered = [];

  for (const u of units || []) {
    if (kindSet.size === 0 || !kindSet.has(u.kind)) continue;
    if (statusSet.size > 0 && !statusSet.has(u.status)) continue;

    const dueTs = Number(u.due_at || u.start_at || 0);
    const actStart = Number(u.first_activity_at || u.created_at || u.last_activity_at || 0);
    const actEnd = Number(u.last_evidence_at || u.last_activity_at || actStart || 0);

    if (applyDue) {
      const isOverdue = dueTs > 0 && dueTs < nowTs && u.status === "open";
      const isUndated = !dueTs;
      if (isOverdue && !panelCfg.includeOverdue) continue;
      if (isUndated && !panelCfg.includeUndated) continue;

      if (hasDueWindow || hasActWindow) {
        const dueOk = dueTs > 0 && (
          panelCfg.dueSince || panelCfg.dueUntil
            ? matchesTimeWindow(dueTs, dueTs, 0, panelCfg.dueSince, panelCfg.dueUntil, nowTs)
            : (panelCfg.dueDays > 0 ? dueTs <= nowTs + panelCfg.dueDays * 86400 && (dueTs >= nowTs - 3600 || panelCfg.includeOverdue) : false)
        );
        const actOk = hasActWindow && matchesTimeWindow(actStart, actEnd, panelCfg.activityDays, panelCfg.activitySince, panelCfg.activityUntil, nowTs);
        const overdueOk = isOverdue && panelCfg.includeOverdue;
        if (!dueOk && !actOk && !overdueOk) continue;
      }
    } else if (hasActWindow) {
      if (!matchesTimeWindow(actStart, actEnd, panelCfg.activityDays, panelCfg.activitySince, panelCfg.activityUntil, nowTs)) {
        continue;
      }
    }

    filtered.push(u);
  }

  const sortKey = panelCfg.sort || "activity";
  filtered.sort((a, b) => {
    if (sortKey === "title") return String(a.title || "").localeCompare(String(b.title || ""));
    if (sortKey === "messages") return (b.n_messages || 0) - (a.n_messages || 0) || a.id - b.id;
    if (sortKey === "created") return (b.created_at || 0) - (a.created_at || 0) || a.id - b.id;
    if (sortKey === "oldest") return (a.last_activity_at || a.updated_at || Infinity) - (b.last_activity_at || b.updated_at || Infinity) || a.id - b.id;
    if (sortKey === "due") return (a.due_at || a.start_at || Infinity) - (b.due_at || b.start_at || Infinity) || a.id - b.id;
    return (b.last_activity_at || b.updated_at || 0) - (a.last_activity_at || a.updated_at || 0) || a.id - b.id;
  });

  const limit = Math.max(1, Number(panelCfg.pageSize || PAGE_STEP));
  return {
    total: filtered.length,
    items: filtered.slice(0, limit),
  };
}

function needsServerRefetch(panelCfg, serverScope, baseDays, { checkDue = true, defaultKinds = null } = {}) {
  if (effectiveScope(panelCfg) !== serverScope) return true;
  if ((panelCfg.statuses || []).some((s) => s !== "open")) return true;
  if (Array.isArray(defaultKinds) && (panelCfg.kinds || []).some((k) => !defaultKinds.includes(k))) return true;
  if (Number(panelCfg.pageSize || 0) > Number(state.todayPage.units || PAGE_STEP)) return true;
  if (panelCfg.activitySince || panelCfg.activityUntil) return true;
  if (baseDays > 0 && (panelCfg.activityDays === 0 || panelCfg.activityDays > baseDays)) return true;
  if (checkDue) {
    if (panelCfg.dueSince || panelCfg.dueUntil) return true;
    if (panelCfg.dueDays === 0 || panelCfg.dueDays > 7) return true;
  }
  return false;
}

function summarizeWindow(ctx, days, since, until) {
  if (since || until) return `${since || "…"} → ${until || "…"}`;
  if (!days) return ctx.t("All");
  return ctx.t(`${days}d`);
}

function activeFilterSummary(ctx, panelId, panelCfg, { showDue = true } = {}) {
  const base = resolvePanelFilter(panelId, { saved: {} });
  const parts = [];
  if (panelCfg.scopeMode !== base.scopeMode) {
    parts.push(`${ctx.t("Scope")}: ${ctx.t(panelCfg.scopeMode === "all" ? "Everything" : "For me")}`);
  }
  const sameSet = (a, b) => a.length === b.length && a.every((v) => b.includes(v));
  if (!sameSet(panelCfg.kinds || [], base.kinds || [])) {
    const ks = panelCfg.kinds || [];
    const label = ks.length === 0 ? ctx.t("None") : ks.length <= 2 ? ks.map((k) => ctx.kindName(k)).join(", ") : `${ks.length}`;
    parts.push(`${ctx.t("Types")}: ${label}`);
  }
  if (!sameSet(panelCfg.statuses || [], base.statuses || [])) {
    const ss = panelCfg.statuses || [];
    parts.push(`${ctx.t("Statuses")}: ${ss.length ? ss.map((s) => ctx.wordName(s)).join(", ") : ctx.t("None")}`);
  }
  if (panelCfg.activityDays !== base.activityDays || panelCfg.activitySince !== base.activitySince || panelCfg.activityUntil !== base.activityUntil) {
    parts.push(`${ctx.t("Activity")}: ${summarizeWindow(ctx, panelCfg.activityDays, panelCfg.activitySince, panelCfg.activityUntil)}`);
  }
  if (showDue && (panelCfg.dueDays !== base.dueDays || panelCfg.dueSince !== base.dueSince || panelCfg.dueUntil !== base.dueUntil)) {
    parts.push(`${ctx.t("Due")}: ${summarizeWindow(ctx, panelCfg.dueDays, panelCfg.dueSince, panelCfg.dueUntil)}`);
  }
  if (showDue && panelCfg.includeOverdue !== base.includeOverdue) {
    parts.push(panelCfg.includeOverdue ? ctx.t("Include overdue") : `${ctx.t("No")} ${ctx.t("overdue")}`);
  }
  if (showDue && panelCfg.includeUndated !== base.includeUndated) {
    parts.push(panelCfg.includeUndated ? ctx.t("Include undated") : `${ctx.t("No")} ${ctx.t("undated")}`);
  }
  if (panelCfg.sort !== base.sort) parts.push(`${ctx.t("Sort")}: ${ctx.t(SORT_LABELS[panelCfg.sort] || panelCfg.sort)}`);
  if (panelCfg.pageSize !== base.pageSize) parts.push(`${ctx.t("Page size")}: ${panelCfg.pageSize}`);
  return parts;
}

function filterStatusRow(ctx, panelId, shown, total, panelCfg, isFiltered, { showDue = true } = {}) {
  if (!isFiltered) return null;
  const reset = () => {
    resetPanelFilter(panelId);
    ctx.render(true);
  };
  const widen = () => {
    ctx.setPanelFilter(panelId, {
      activityDays: 0,
      activitySince: "",
      activityUntil: "",
      dueDays: 0,
      dueSince: "",
      dueUntil: "",
      includeOverdue: true,
      includeUndated: true,
    });
    ctx.render(true);
  };
  const summary = activeFilterSummary(ctx, panelId, panelCfg, { showDue });
  return el(
    "div",
    { class: "lane-tools", role: "status", "data-filter-summary": panelId },
    el("span", { class: "status" }, ctx.t("Showing {shown} / matching {total}", { shown, total })),
    ...summary.map((text) => el("span", { class: "chip on" }, text)),
    el("button", { type: "button", class: "btn ghost sm", onclick: reset }, ctx.t("Reset")),
    total === 0 ? el("button", { type: "button", class: "btn ghost sm", onclick: widen }, ctx.t("All time")) : null,
  );
}

function syncScopeButtons(scope) {
  const host = document.getElementById("scopeToggle");
  if (!host) return;
  host.querySelectorAll("button").forEach((btn, idx) => {
    const val = idx === 0 ? "mine" : "all";
    const on = val === scope;
    btn.classList.toggle("on", on);
    btn.setAttribute("aria-pressed", String(on));
  });
}

function todaySection(key, title, count, nodes, { open = true, alert = false } = {}) {
  if (!count) return null;
  const box = el(
    "details",
    { class: `today-sec${alert ? " alert" : ""}`, open: state.todayOpen[key] ?? open },
    el("summary", {}, title, el("span", { class: "n" }, count)),
    ...nodes.filter(Boolean),
  );
  box.ontoggle = () => {
    state.todayOpen[key] = box.open;
    saveTodayOpen();
  };
  return box;
}

function moreRow(ctx, shown, total, onMore) {
  if (total <= shown) return null;
  return el(
    "div",
    { class: "more-row" },
    ctx.t("Showing {shown} of {total}", { shown, total }),
    el("button", {
      type: "button",
      class: "b",
      onclick: (e) => {
        e.currentTarget.disabled = true;
        onMore();
      },
    }, ctx.t("Show {n} more", { n: Math.min(PAGE_STEP, total - shown) })),
  );
}

function filteredEmpty(ctx, panelId, activeCount) {
  if (!activeCount) return null;
  return el(
    "div",
    { class: "empty" },
    el("div", {}, ctx.t("Nothing matches the selected types.")),
    el(
      "div",
      { class: "acts", style: "justify-content:center;margin-top:8px" },
      el("button", {
        type: "button",
        class: "btn ghost sm",
        onclick: () => {
          resetPanelFilter(panelId);
          ctx.render(true);
        },
      }, ctx.t("Reset")),
    ),
  );
}

function completedLink(ctx, kinds) {
  return el(
    "div",
    { class: "more-row" },
    el("button", {
      type: "button",
      class: "b",
      onclick: () => ctx.showCompleted(kinds),
    }, ctx.t("Completed in the last 30 days →")),
  );
}

async function fetchOverrideUnits(ctx, panelCfg, { applyDue = true } = {}) {
  const queryCfg = {
    ...panelCfg,
    pageSize: Math.max(400, Number(panelCfg.pageSize || 0)),
    ...(applyDue ? { activityDays: 0, dueDays: 0 } : { dueDays: 0 }),
  };
  const params = buildUnitQuery(queryCfg);
  try {
    const res = await ctx.api(`/api/units?${params}`, undefined, { signal: ctx.signal });
    if (res && !Array.isArray(res) && res.error) {
      throw new Error(String(res.error));
    }
    if (Array.isArray(res)) return { items: res, error: null };
    if (Array.isArray(res?.items)) return { items: res.items, error: null };
    throw new Error(ctx.t("Unexpected response"));
  } catch (err) {
    if (err?.name === "AbortError") throw err;
    const msg = err?.message || String(err);
    ctx.toast?.(ctx.t("Failed to load filtered units: {error}", { error: msg }), { tone: "error" });
    return { items: null, error: msg };
  }
}

function overrideErrorRow(ctx, error) {
  if (!error) return null;
  return el("div", { class: "unit-error", role: "alert" }, ctx.t("Failed to load filtered units: {error}", { error }));
}

export async function render(container, ctx) {
  if (!container.querySelector("[data-today-grid]")) {
    container.replaceChildren(ctx.createSkeleton(3, true));
  }

  const todoCfg = getPanelFilter("today:todo");
  const schCfg = getPanelFilter("today:schedule");
  const recCfg = getPanelFilter("today:recent");

  const todoOverrides = countActiveFilters("today:todo", todoCfg);
  const schOverrides = countActiveFilters("today:schedule", schCfg);
  const recOverrides = countActiveFilters("today:recent", recCfg);

  const recDays = recCfg.activitySince || recCfg.activityUntil ? 0 : (recCfg.activityDays ?? 7);
  const q = new URLSearchParams({
    days: String(recDays),
    limit: String(state.todayPage.units),
    msg_limit: String(state.todayPage.messages),
  });
  if (state.scope) q.set("scope", state.scope);

  const d = await ctx.api(`/api/today?${q}`, undefined, { signal: ctx.signal });
  if (ctx.signal?.aborted) return;

  if (d?.error && !d.todo && !d.schedule && !d.recent) {
    container.replaceChildren(
      el("div", { class: "view-placeholder" }, el("h2", {}, ctx.t("Today")), el("p", {}, d.error)),
    );
    return;
  }

  if (!state.scope && d.scope && d.scope !== state.serverScope) {
    setServerScope(d.scope);
    syncScopeButtons(d.scope);
  }
  const activeScope = d.scope || ctx.scopeNow();
  const nowTs = ctx.now();

  const T = d.todo || { overdue: [], upcoming: [], undated: [] };
  const S = d.schedule || { now: [], upcoming: [], tbd: [], past: [] };
  const R = d.recent || { messages: [], messages_total: 0, units: [], units_total: 0 };

  const todoBaseAll = [...(T.overdue || []), ...(T.upcoming || []), ...(T.undated || [])];
  const schBaseAll = [...(S.now || []), ...(S.upcoming || []), ...(S.tbd || []), ...(S.past || [])];
  const recBaseAll = R.units || [];

  const [todoOverrideRes, schOverrideRes, recOverrideRes] = await Promise.all([
    todoOverrides > 0 && needsServerRefetch(todoCfg, activeScope, 7, { defaultKinds: PANEL_DEFAULTS["today:todo"].kinds })
      ? fetchOverrideUnits(ctx, todoCfg, { applyDue: true })
      : null,
    schOverrides > 0 && needsServerRefetch(schCfg, activeScope, 7, { defaultKinds: PANEL_DEFAULTS["today:schedule"].kinds })
      ? fetchOverrideUnits(ctx, schCfg, { applyDue: true })
      : null,
    recOverrides > 0 && needsServerRefetch(recCfg, activeScope, recDays, { checkDue: false, defaultKinds: PANEL_DEFAULTS["today:recent"].kinds })
      ? fetchOverrideUnits(ctx, recCfg, { applyDue: false })
      : null,
  ]);
  if (ctx.signal?.aborted) return;

  const todoOverrideRaw = todoOverrideRes ? (todoOverrideRes.error ? [] : todoOverrideRes.items) : null;
  const schOverrideRaw = schOverrideRes ? (schOverrideRes.error ? [] : schOverrideRes.items) : null;
  const recOverrideRaw = recOverrideRes ? (recOverrideRes.error ? [] : recOverrideRes.items) : null;

  const makeCard = (scopeVal) => (u) => ctx.unitCard(u, { highlightMine: scopeVal === "all" && !!u.for_me });

  // ---- To do lane
  const todoScope = effectiveScope(todoCfg);
  const todoCard = makeCard(todoScope);
  let todoOverdue = T.overdue || [];
  let todoUpcoming = T.upcoming || [];
  let todoUndated = T.undated || [];
  let todoShown = todoOverdue.length + todoUpcoming.length + todoUndated.length;
  let todoMatch = todoShown;

  if (todoOverrides > 0) {
    const res = applyPanelFilterToUnits(todoOverrideRaw ?? todoBaseAll, todoCfg, nowTs, { applyDue: true });
    todoShown = res.items.length;
    todoMatch = res.total;
    todoOverdue = [];
    todoUpcoming = [];
    todoUndated = [];
    for (const u of res.items) {
      const ts = Number(u.due_at || u.start_at || 0);
      if (!ts) todoUndated.push(u);
      else if (ts < nowTs && u.status === "open") todoOverdue.push(u);
      else todoUpcoming.push(u);
    }
  }

  const todoBtn = ctx.createFilterButton({
    panelId: "today:todo",
    title: `${ctx.t("Today")} · ${ctx.t("To do")}`,
    shown: todoShown,
    total: todoMatch,
    kinds: ALL_KINDS,
    onChange: () => ctx.render(true),
  });
  const todoLane = ctx.lane(
    ctx.t("To do"),
    todoOverrides > 0 ? `${todoShown}/${todoMatch}` : todoShown,
    [
      filterStatusRow(ctx, "today:todo", todoShown, todoMatch, todoCfg, todoOverrides > 0),
      overrideErrorRow(ctx, todoOverrideRes?.error),
      todaySection("todo:overdue", ctx.t("Overdue"), todoOverdue.length, todoOverdue.map(todoCard), { alert: true }),
      ...byRange(todoUpcoming, (u) => u.due_at || u.start_at, nowTs).map((r) =>
        todaySection(`todo:${r.key}`, ctx.t(r.label), r.items.length, r.items.map(todoCard)),
      ),
      todaySection("todo:undated", ctx.t("No due date"), todoUndated.length, todoUndated.map(todoCard)),
      todoShown || todoOverrideRes?.error ? null : filteredEmpty(ctx, "today:todo", todoOverrides),
    ].filter(Boolean),
    { empty: ctx.t("Nothing to do. 🎉"), headerRight: todoBtn },
  );
  todoLane.appendChild(completedLink(ctx, ["todo", "question"]));

  // ---- Schedule lane
  const schScope = effectiveScope(schCfg);
  const schCard = makeCard(schScope);
  let schNow = S.now || [];
  let schUpcoming = S.upcoming || [];
  let schTbd = S.tbd || [];
  let schPast = S.past || [];
  let schShown = schNow.length + schUpcoming.length + schTbd.length + schPast.length;
  let schMatch = schShown;

  if (schOverrides > 0) {
    const res = applyPanelFilterToUnits(schOverrideRaw ?? schBaseAll, schCfg, nowTs, { applyDue: true });
    schShown = res.items.length;
    schMatch = res.total;
    schNow = [];
    schUpcoming = [];
    schTbd = [];
    schPast = [];
    for (const u of res.items) {
      const start = Number(u.kind === "event" ? u.start_at : (u.due_at || u.start_at || 0));
      const end = Number(u.end_at || start || 0);
      if (!start) schTbd.push(u);
      else if (start <= nowTs && end >= nowTs) schNow.push(u);
      else if (end < nowTs) schPast.push(u);
      else schUpcoming.push(u);
    }
  }

  const dated = (list) => {
    const out = [];
    const seen = new Set();
    for (const u of list) {
      const ts = u.kind === "event" ? u.start_at : (u.due_at || u.start_at);
      const day = ctx.dayKey(ts);
      if (day && !seen.has(day)) {
        seen.add(day);
        out.push(el("div", { class: "day" }, day));
      }
      out.push(schCard(u));
    }
    return out;
  };

  const schBtn = ctx.createFilterButton({
    panelId: "today:schedule",
    title: `${ctx.t("Today")} · ${ctx.t("Schedule")}`,
    shown: schShown,
    total: schMatch,
    kinds: ALL_KINDS,
    onChange: () => ctx.render(true),
  });
  const scheduleLane = ctx.lane(
    ctx.t("Schedule"),
    schOverrides > 0 ? `${schShown}/${schMatch}` : schShown,
    [
      filterStatusRow(ctx, "today:schedule", schShown, schMatch, schCfg, schOverrides > 0),
      overrideErrorRow(ctx, schOverrideRes?.error),
      todaySection("sch:now", ctx.t("Happening now"), schNow.length, schNow.map(schCard), { alert: true }),
      ...byRange(schUpcoming, (u) => (u.kind === "event" ? u.start_at : (u.due_at || u.start_at)), nowTs).map((r) =>
        todaySection(`sch:${r.key}`, ctx.t(r.label), r.items.length, dated(r.items)),
      ),
      todaySection("sch:tbd", ctx.t("Time to be decided"), schTbd.length, schTbd.map(schCard)),
      todaySection("sch:past", ctx.t("Past, not closed yet"), schPast.length, schPast.map(schCard), { open: false }),
      schShown || schOverrideRes?.error ? null : filteredEmpty(ctx, "today:schedule", schOverrides),
    ].filter(Boolean),
    { empty: ctx.t("Nothing scheduled."), headerRight: schBtn },
  );
  scheduleLane.appendChild(completedLink(ctx, ["event"]));

  // ---- Recent lane
  const recScope = effectiveScope(recCfg);
  const recCard = makeCard(recScope);
  let recUnits = R.units || [];
  let recUnitsTotal = Number(R.units_total ?? recUnits.length);
  const recMsgs = R.messages || [];
  const recMsgsTotal = Number(R.messages_total ?? recMsgs.length);

  if (recOverrides > 0) {
    const res = applyPanelFilterToUnits(recOverrideRaw ?? recBaseAll, recCfg, nowTs, { applyDue: false });
    recUnits = res.items;
    recUnitsTotal = res.total;
  }

  const promote = (m) => el("button", {
    type: "button",
    class: "b",
    title: ctx.t("Turn this message into a todo"),
    onclick: async (e) => {
      const btn = e.currentTarget;
      btn.disabled = true;
      try {
        const res = await ctx.api("/api/units", { from_message: m.id, kind: "todo" });
        if (!res || res.error) throw new Error(res?.error || ctx.t("no response"));
        ctx.render(true);
      } catch (err) {
        btn.disabled = false;
        ctx.toast?.(err?.message || String(err), { tone: "error" });
      }
    },
  }, ctx.t("→ Todo"));

  const recShownCount = recUnits.length + recMsgs.length;
  const recTotalCount = recUnitsTotal + recMsgsTotal;
  const recBtn = ctx.createFilterButton({
    panelId: "today:recent",
    title: `${ctx.t("Today")} · ${ctx.t("Recent")}`,
    shown: recShownCount,
    total: recTotalCount,
    kinds: ALL_KINDS,
    showDue: false,
    onChange: () => ctx.render(true),
  });

  const recentLane = ctx.lane(
    ctx.t("Recent"),
    recOverrides > 0 ? `${recShownCount}/${recTotalCount}` : recTotalCount,
    [
      filterStatusRow(ctx, "today:recent", recShownCount, recTotalCount, recCfg, recOverrides > 0, { showDue: false }),
      overrideErrorRow(ctx, recOverrideRes?.error),
      todaySection("rec:messages", ctx.t("Flagged messages, not organized yet"), recMsgsTotal, [
        ...recMsgs.map((m) => ctx.msgCard(m, { extra: promote(m) })),
        moreRow(ctx, recMsgs.length, recMsgsTotal, () => {
          state.todayPage.messages += PAGE_STEP;
          ctx.render(true);
        }),
      ]),
      ...recUnits.map(recCard),
      recOverrides === 0
        ? moreRow(ctx, recUnits.length, recUnitsTotal, () => {
            state.todayPage.units += PAGE_STEP;
            ctx.render(true);
          })
        : moreRow(ctx, recUnits.length, recUnitsTotal, () => {
            ctx.setPanelFilter("today:recent", { pageSize: Number(recCfg.pageSize || PAGE_STEP) + PAGE_STEP });
            ctx.render(true);
          }),
      !recMsgsTotal && !recUnitsTotal && !recOverrideRes?.error
        ? (filteredEmpty(ctx, "today:recent", recOverrides) || el("div", { class: "empty" }, ctx.t("Nothing new in this period.")))
        : null,
    ].filter(Boolean),
    { headerRight: recBtn },
  );

  container.replaceChildren(
    el("div", { dataset: { todayGrid: "1" } }, el("div", { class: "grid g3" }, todoLane, scheduleLane, recentLane)),
  );
  refreshFilterPopoverMeta("today:todo", todoShown, todoMatch);
  refreshFilterPopoverMeta("today:schedule", schShown, schMatch);
  refreshFilterPopoverMeta("today:recent", recShownCount, recTotalCount);
}
