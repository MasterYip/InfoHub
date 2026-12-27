// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Horizontal newest-left dual-tick Gantt timeline view grouped by kind into non-overlapping lanes.

import { closeUnitCards } from "../components/float-card.js";
import { el, kColor } from "../dom-core.js";
import { ALL_KINDS, exploreQuery, setGanttZoom, state } from "../state.js";

const MAX_TRACK_WIDTH = 24000;
const LABEL_COL_PX = 220;
const LIGHT_BAR_KINDS = new Set(["question", "decision", "announcement", "resource"]);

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
  const sig = ctx.signal;
  container.addEventListener("pointerdown", closeUnitCards, { capture: true, signal: sig });
  container.addEventListener("wheel", closeUnitCards, { capture: true, passive: true, signal: sig });
  container.addEventListener("input", closeUnitCards, { signal: sig });

  const isObj = itemsInput && !Array.isArray(itemsInput) && typeof itemsInput === "object";
  const rawUnits = Array.isArray(itemsInput)
    ? itemsInput
    : (Array.isArray(itemsInput?.items) ? itemsInput.items : null);
  const windowDays = Number(opts.days ?? (isObj ? itemsInput.days : state.exploreFilters.days) ?? 0);
  const showMine = typeof opts.showMine === "boolean"
    ? opts.showMine
    : (typeof ctx.scopeNow === "function" ? ctx.scopeNow() === "all" : false);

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
  const zoomValue = el("span", { class: "status" }, "");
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
  let currentLayout = null;

  const draw = () => {
    zoom = setGanttZoom(Number(zoomInput.value) / 100);
    chart.replaceChildren();

    if (!items.length) {
      currentLayout = null;
      zoomValue.textContent = windowDays > 0
        ? ctx.t("{n}d window", { n: windowDays })
        : ctx.t("All time");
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
    const minWindow = Math.min(span, Math.max(3600, span / 32));
    const zoomRatio = (zoom - 0.5) / 2.5;
    const windowSpan = span <= 3600 ? span : span * (1 - zoomRatio) + minWindow * zoomRatio;
    const trackWidth = Math.max(560, Math.min(MAX_TRACK_WIDTH, Math.round((720 * span) / Math.max(1, windowSpan))));
    currentLayout = { minT, maxT, span, trackWidth };
    const grid = `${LABEL_COL_PX}px ${trackWidth}px`;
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

    let step = windowSpan <= 2 * 3600
      ? 3600
      : windowSpan <= 12 * 3600
        ? 2 * 3600
        : windowSpan <= 48 * 3600
          ? 6 * 3600
          : 86400;
    if (step === 86400) {
      const minDayStep = Math.max(1, Math.ceil(span / 400 / 86400));
      step = minDayStep * 86400;
    }

    const dateScale = el("div", { class: "gantt-scale-row date" });
    const hourScale = el("div", { class: "gantt-scale-row hour" });
    const minHourPx = 68;
    const minDatePx = 76;
    if (step >= 86400) {
      const dayStep = Math.max(1, Math.round(step / 86400));
      const cursor = new Date(maxT * 1000);
      cursor.setHours(0, 0, 0, 0);
      let lastDateX = -minDatePx;
      let lastSubX = -minHourPx;
      for (let i = 0; i < 500; i++) {
        const ts = cursor.getTime() / 1000;
        if (ts < minT) break;
        const frac = (maxT - ts) / span;
        const left = frac * 100;
        const x = frac * trackWidth;
        if (x >= 0 && x <= trackWidth - 28) {
          const dt = new Date(ts * 1000);
          if (x - lastDateX >= minDatePx) {
            dateScale.appendChild(el("span", { class: "gantt-tick", style: `left:${left}%` }, dt.toLocaleDateString(locale, { month: "short", day: "numeric" })));
            lastDateX = x;
          }
          if (x - lastSubX >= minHourPx) {
            const subText = dayStep <= 7
              ? dt.toLocaleDateString(locale, { weekday: "short" })
              : dt.toLocaleDateString(locale, { year: "numeric" });
            hourScale.appendChild(el("span", { class: "gantt-tick", style: `left:${left}%` }, subText));
            lastSubX = x;
          }
        }
        cursor.setDate(cursor.getDate() - dayStep);
      }
    } else {
      let lastDate = "";
      let lastHourX = -minHourPx;
      let lastDateX = -minDatePx;
      for (let ts = maxT, i = 0; ts >= minT - step && i < 500; ts -= step, i++) {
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
        const useLightInk = !item.point && LIGHT_BAR_KINDS.has(item.u.kind);
        const cls = `gantt-bar${item.point ? " gantt-point" : ""}${showMine && item.u.for_me ? " mine" : ""}${useLightInk ? " light-ink" : ""}`;
        const style = item.point
          ? `left:${left}%;background:${kColor(item.u.kind)}`
          : `left:${left}%;width:${Math.max(0, right - left)}%;background:${kColor(item.u.kind)}${useLightInk ? ";color:#0f172a" : ""}`;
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
  scroll.addEventListener("wheel", (e) => {
    if (!e.ctrlKey && !e.metaKey) return;
    e.preventDefault();
    const curVal = Number(zoomInput.value);
    const next = Math.max(50, Math.min(300, curVal + (e.deltaY < 0 ? 10 : -10)));
    if (next === curVal) return;

    let anchorTs = null;
    let cursorOffsetX = 0;
    if (currentLayout && typeof scroll.getBoundingClientRect === "function") {
      const rect = scroll.getBoundingClientRect();
      cursorOffsetX = e.clientX - rect.left;
      if (cursorOffsetX > LABEL_COL_PX) {
        const trackX = scroll.scrollLeft + cursorOffsetX - LABEL_COL_PX;
        const frac = Math.max(0, Math.min(1, trackX / Math.max(1, currentLayout.trackWidth)));
        anchorTs = currentLayout.maxT - frac * currentLayout.span;
      }
    }

    zoomInput.value = String(next);
    draw();

    if (anchorTs != null && currentLayout) {
      const nextFrac = (currentLayout.maxT - anchorTs) / Math.max(1, currentLayout.span);
      const targetTrackX = nextFrac * currentLayout.trackWidth;
      scroll.scrollLeft = Math.max(0, targetTrackX + LABEL_COL_PX - cursorOffsetX);
    }
  }, { passive: false, signal: sig });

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
