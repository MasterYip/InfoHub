// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Horizontal newest-left dual-tick Gantt timeline view grouped by kind into non-overlapping lanes.

import { closeUnitCards } from "../components/float-card.js";
import { el, kColor } from "../dom-core.js";
import { ALL_KINDS, exploreQuery, setGanttZoom, state } from "../state.js";

function normalizeItems(rawUnits, windowDays, nowTs) {
  const windowEnd = Math.floor(nowTs);
  const windowStart = windowDays > 0 ? windowEnd - windowDays * 86400 : 0;
  return (Array.isArray(rawUnits) ? rawUnits : [])
    .map((u) => {
      const rawStart = Number(u.first_activity_at || u.created_at || u.last_activity_at || 0);
      const evidenceEnd = Number(u.last_evidence_at || 0);
      const rawEnd = evidenceEnd > rawStart ? evidenceEnd : rawStart;
      const start = windowStart ? Math.max(rawStart, windowStart) : rawStart;
      const end = windowStart ? Math.min(rawEnd, windowEnd) : rawEnd;
      return { u, start, end, point: !(evidenceEnd > rawStart) };
    })
    .filter((item) => item.start > 0 && item.end >= item.start)
    .sort((a, b) => a.start - b.start || a.end - b.end || (a.u.id || 0) - (b.u.id || 0));
}

export async function renderGantt(container, ctx, itemsInput, opts = {}) {
  container.addEventListener("pointerdown", closeUnitCards, true);
  container.addEventListener("wheel", closeUnitCards, { capture: true, passive: true });
  container.addEventListener("input", closeUnitCards);

  const isObj = itemsInput && !Array.isArray(itemsInput) && typeof itemsInput === "object";
  const rawUnits = Array.isArray(itemsInput)
    ? itemsInput
    : (Array.isArray(itemsInput?.items) ? itemsInput.items : null);
  const windowDays = Number(opts.days ?? (isObj ? itemsInput.days : state.exploreFilters.days) ?? 0);

  let units = rawUnits;
  if (!units) {
    const query = opts.query || (isObj ? itemsInput.query : exploreQuery());
    const loading = el("div", { class: "gantt-host" }, el("div", { class: "status" }, ctx.t("Loading timeline…")));
    container.appendChild(loading);
    const res = await ctx.api(`/api/units?${query}`, undefined, { signal: ctx.signal });
    if (ctx.signal?.aborted) return;
    loading.remove();
    units = Array.isArray(res) ? res : (res?.items || []);
  }

  const items = normalizeItems(units, windowDays, ctx.now());
  let zoom = state.ganttZoom || 1;
  const host = el("div", { class: "gantt-host" });
  const controls = el("div", { class: "graph-row", style: "margin-bottom:10px" });
  const zoomValue = el("span", { class: "status" }, `${Math.round(zoom * 100)}%`);
  const zoomInput = el("input", {
    type: "range",
    min: 50,
    max: 300,
    step: 10,
    value: Math.round(zoom * 100),
    title: ctx.t("Timeline zoom"),
    "aria-label": ctx.t("Timeline zoom"),
  });
  const chart = el("div", { class: "gantt-chart" });
  const scroll = el("div", { class: "gantt-scroll" }, chart);

  const locale = ctx.locale();

  const draw = () => {
    zoom = setGanttZoom(Number(zoomInput.value) / 100);
    chart.replaceChildren();

    if (!items.length) {
      zoomValue.textContent = `${Math.round(zoom * 100)}%`;
      chart.appendChild(el("div", { class: "gantt-empty" }, ctx.t("No units with time evidence.")));
      return;
    }

    let minT = Math.min(...items.map((x) => x.start));
    let maxT = Math.max(...items.map((x) => x.end));
    if (maxT - minT < 3600) {
      const center = (minT + maxT) / 2;
      minT = center - 1800;
      maxT = center + 1800;
    }
    const span = maxT - minT;
    const minWindow = Math.min(span, 3600);
    const zoomRatio = (zoom - 0.5) / 2.5;
    const windowSpan = span <= 3600 ? span : span * (1 - zoomRatio) + minWindow * zoomRatio;
    const trackWidth = Math.max(560, Math.round((720 * span) / Math.max(1, windowSpan)));
    const grid = `220px ${trackWidth}px`;
    const minBarDuration = (span * 28) / trackWidth;
    const minPointDuration = (span * 12) / trackWidth;

    const groups = new Map(ALL_KINDS.map((kind) => [kind, []]));
    for (const item of items) {
      const bucket = groups.get(item.u.kind) || groups.get("topic");
      bucket.push(item);
    }

    const rows = [];
    for (const [kind, group] of groups) {
      if (!group.length) continue;
      const kindRows = [];
      for (const item of group) {
        const occupiedUntil = item.point ? item.start + minPointDuration : Math.max(item.end, item.start + minBarDuration);
        const row = kindRows.find((r) => r.end <= item.start);
        if (row) {
          row.items.push(item);
          row.end = occupiedUntil;
        } else {
          kindRows.push({ items: [item], end: occupiedUntil });
        }
      }
      kindRows
        .sort((a, b) => Math.max(...b.items.map((x) => x.end - x.start)) - Math.max(...a.items.map((x) => x.end - x.start)));
      for (const row of kindRows) rows.push({ kind, ...row });
    }

    const stamp = (ts) => {
      const dt = new Date(ts * 1000);
      return span < 3 * 86400
        ? dt.toLocaleString(locale, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })
        : dt.toLocaleDateString(locale, { month: "short", day: "numeric" });
    };

    zoomValue.textContent = windowSpan >= 86400
      ? ctx.t("{n}d window", { n: Math.round(windowSpan / 86400) })
      : ctx.t("{n}h window", { n: Math.max(1, Math.round(windowSpan / 3600)) });

    const step = windowSpan <= 2 * 3600
      ? 3600
      : windowSpan <= 12 * 3600
        ? 2 * 3600
        : windowSpan <= 48 * 3600
          ? 6 * 3600
          : 86400;

    const dateScale = el("div", { class: "gantt-scale-row date" });
    const hourScale = el("div", { class: "gantt-scale-row hour" });
    const minHourPx = 68;
    const minDatePx = 76;
    let lastDate = "";
    let lastHourX = -minHourPx;
    let lastDateX = -minDatePx;
    for (let ts = maxT, i = 0; ts >= minT - step; ts -= step, i++) {
      const t = Math.max(minT, ts);
      const frac = (maxT - t) / span;
      const left = frac * 100;
      const x = frac * trackWidth;
      if (x > trackWidth - 28 && i > 0) {
        if (t === minT) break;
        continue;
      }
      const dt = new Date(t * 1000);
      const dateText = dt.toLocaleDateString(locale, { month: "short", day: "numeric" });
      if (x - lastHourX >= minHourPx) {
        hourScale.appendChild(
          el("span", { class: "gantt-tick", style: `left:${left}%` }, dt.toLocaleTimeString(locale, { hour: "2-digit", minute: "2-digit" })),
        );
        lastHourX = x;
      }
      if ((dateText !== lastDate || i === 0) && x - lastDateX >= minDatePx) {
        dateScale.appendChild(el("span", { class: "gantt-tick", style: `left:${left}%` }, dateText));
        lastDate = dateText;
        lastDateX = x;
      }
      if (t === minT) break;
    }

    const axis = el(
      "div",
      { class: "gantt-axis", style: `grid-template-columns:${grid}` },
      el("div", { class: "gantt-axis-label" }, ctx.t("{n} units · {lanes} parallel lanes", { n: items.length, lanes: rows.length })),
      el("div", { class: "gantt-scale" }, dateScale, hourScale),
    );
    chart.appendChild(axis);

    for (const row of rows) {
      const labelText = `${ctx.kindName(row.kind)} · ${row.items.length === 1 ? row.items[0].u.title : ctx.t("{n} overlapping topics", { n: row.items.length })}`;
      const track = el("div", { class: "gantt-track" });
      for (const item of row.items) {
        const left = ((maxT - item.end) / span) * 100;
        const right = ((maxT - item.start) / span) * 100;
        const cls = `gantt-bar${item.point ? " gantt-point" : ""}${item.u.for_me ? " mine" : ""}`;
        const style = item.point
          ? `left:${left}%;background:${kColor(item.u.kind)}`
          : `left:${left}%;width:${Math.max(0.8, right - left)}%;background:${kColor(item.u.kind)}`;
        const bar = el("button", {
          type: "button",
          class: cls,
          title: `${item.u.title || ""} · ${stamp(item.start)}${item.point ? "" : ` – ${stamp(item.end)}`}`,
          style,
          oncontextmenu: (e) => ctx.showUnitMenu(e, item.u),
          onclick: (e) => {
            e.stopPropagation();
            ctx.openUnit(item.u.id, { x: e.clientX, y: e.clientY });
          },
        }, item.point ? null : (item.u.title || ""));
        track.appendChild(bar);
      }
      chart.appendChild(
        el(
          "div",
          { class: "gantt-line", style: `grid-template-columns:${grid}` },
          el("div", { class: "gantt-row-label", title: row.items.map((x) => x.u.title || "").join(" · ") }, labelText),
          track,
        ),
      );
    }
  };

  zoomInput.oninput = draw;
  scroll.onwheel = (e) => {
    if (!e.ctrlKey && !e.metaKey) return;
    e.preventDefault();
    const next = Math.max(50, Math.min(300, Number(zoomInput.value) + (e.deltaY < 0 ? 10 : -10)));
    zoomInput.value = String(next);
    draw();
  };

  controls.append(
    el("b", {}, ctx.t("Timeline")),
    el("span", { class: "status" }, ctx.t("Zoom")),
    zoomInput,
    zoomValue,
    el("span", { class: "status" }, ctx.t("Newest left · separate lanes by kind and overlap")),
  );
  host.append(controls, scroll);
  container.appendChild(host);
  draw();
}

export async function render(container, ctx) {
  const panel = el("section", { class: "lane explore-view-frame" });
  panel.appendChild(el("div", { class: "lane-head" }, el("span", { class: "lane-title-group" }, ctx.t("Topic timeline"))));
  container.replaceChildren(panel);
  await renderGantt(panel, ctx, null, { query: exploreQuery(), days: state.exploreFilters.days });
}
