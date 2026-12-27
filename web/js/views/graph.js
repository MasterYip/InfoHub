// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Interactive force-directed HTML5 Canvas graph with pure testable layout & physics helpers.

import { closeUnitCards } from "../components/float-card.js";
import { KIND_COLOR, el, kColor } from "../dom-core.js";
import { GRAPH_DEF, exploreQuery, graphControl, saveGraphCfg, state } from "../state.js";

export { graphControl };

export function messageRadius(total, maximum) {
  return Math.sqrt(25 + (26 * 26 - 25) * Math.max(0, total || 0) / Math.max(1, maximum || 1));
}

function posOf(node) {
  return node && node.p ? node.p : node;
}

/**
 * Pure single-step force-directed physics integrator.
 * Preserves InfoHub's wake/settle timer (alpha is a stop threshold, not a force scale).
 */
export function graphPhysicsStep(nodes, edges, cfg, width, height, alpha, pinned = null) {
  if (!Array.isArray(nodes) || !nodes.length || alpha < 0.02) return nodes;
  const cx = width / 2;
  const cy = height / 2;
  const repulsion = Number(cfg?.repulsion ?? GRAPH_DEF.repulsion);
  const distance = Number(cfg?.distance ?? GRAPH_DEF.distance);
  const gravity = Number(cfg?.gravity ?? GRAPH_DEF.gravity);
  const damping = Math.max(0, Math.min(1, Number(cfg?.damping ?? GRAPH_DEF.damping)));

  const byId = new Map();
  for (const n of nodes) {
    if (n && n.id !== undefined) byId.set(n.id, n);
  }

  for (let i = 0; i < nodes.length; i++) {
    const a = nodes[i];
    const pa = posOf(a);
    for (let j = i + 1; j < nodes.length; j++) {
      const b = nodes[j];
      const pb = posOf(b);
      let dx = pa.x - pb.x;
      let dy = pa.y - pb.y;
      let d = Math.hypot(dx, dy);
      if (d < 0.001) {
        const angle = (i * 31 + j) * 2.399963;
        dx = Math.cos(angle);
        dy = Math.sin(angle);
        d = 1;
      }
      const f = repulsion / Math.max(64, d * d);
      const fx = (dx / d) * f;
      const fy = (dy / d) * f;
      pa.vx += fx;
      pa.vy += fy;
      pb.vx -= fx;
      pb.vy -= fy;
    }
    pa.vx += (cx - pa.x) * gravity;
    pa.vy += (cy - pa.y) * gravity;
  }

  for (const e of edges || []) {
    const a = e.a || byId.get(e.source);
    const b = e.b || byId.get(e.target);
    if (!a || !b || a === b) continue;
    const pa = posOf(a);
    const pb = posOf(b);
    const dx = pb.x - pa.x;
    const dy = pb.y - pa.y;
    const d = Math.hypot(dx, dy) || 1;
    const f = (d - distance) * 0.02;
    const fx = (dx / d) * f;
    const fy = (dy / d) * f;
    pa.vx += fx;
    pa.vy += fy;
    pb.vx -= fx;
    pb.vy -= fy;
  }

  for (const n of nodes) {
    const pn = posOf(n);
    if (n === pinned || pn.pinned) {
      pn.vx = 0;
      pn.vy = 0;
      continue;
    }
    pn.vx = Math.max(-30, Math.min(30, pn.vx * (1 - damping)));
    pn.vy = Math.max(-30, Math.min(30, pn.vy * (1 - damping)));
    pn.x += pn.vx;
    pn.y += pn.vy;
  }
  return nodes;
}

function defaultMeasure(text) {
  let width = 0;
  for (const ch of String(text || "")) {
    width += ch.charCodeAt(0) > 0x7f ? 12 : 7;
  }
  return width;
}

export function graphWrapTitle(text, measure, width) {
  const lines = [];
  let line = "";
  const cleaned = String(text || "").replace(/\s+/g, " ").trim();
  for (const char of cleaned) {
    if (line && measure(line + char) > width) {
      const split = line.lastIndexOf(" ");
      if (split > line.length / 3) {
        lines.push(line.slice(0, split).trimEnd());
        line = line.slice(split + 1);
      } else {
        lines.push(line.trimEnd());
        line = "";
      }
      if (!line && char === " ") continue;
    }
    line += char;
  }
  if (line.trim()) lines.push(line.trim());
  return lines;
}

/**
 * Pure zoom-budgeted, 4-candidate collision-free label placement for graph nodes.
 */
export function graphLabelLayout(nodes, opts = {}) {
  const {
    view = { tx: 0, ty: 0, s: 1 },
    width = 800,
    height = 600,
    measure = defaultMeasure,
    reserved = [],
    focus = null,
    neighbors = new Set(),
  } = opts;

  const overlap = (a, b) => a.x < b.x + b.w && a.x + a.w > b.x && a.y < b.y + b.h && a.y + a.h > b.y;
  const visible = (nodes || [])
    .map((n) => {
      const pn = posOf(n);
      const r = Number(n.r ?? 10);
      return {
        n,
        x: pn.x * view.s + view.tx,
        y: pn.y * view.s + view.ty,
        r: r * view.s + 3,
      };
    })
    .filter((p) => p.x + p.r >= 0 && p.x - p.r <= width && p.y + p.r >= 0 && p.y - p.r <= height);

  const neighborSet = neighbors instanceof Set ? neighbors : new Set(neighbors || []);
  const rank = (n) => (n === focus ? 0 : neighborSet.has(n) ? 1 : 2);
  visible.sort((a, b) => rank(a.n) - rank(b.n) || (b.n.n_messages || 0) - (a.n.n_messages || 0) || (a.n.id || 0) - (b.n.id || 0));

  const placed = [];
  const occupied = [...reserved];
  const maxWidth = Math.max(40, Math.min(200, width - 24));
  const budget = Math.max(1, Math.ceil(12 * view.s ** 2));
  let normalCount = 0;

  for (const p of visible) {
    const focused = rank(p.n) < 2;
    if (!focused && normalCount >= budget) continue;
    const isSeed = p.n.seed !== false;
    const title = String(p.n.title || "") + (isSeed ? "" : " (context)");
    const cacheKey = `${title}\u0000${maxWidth}`;
    if (p.n.labelKey !== cacheKey) {
      p.n.labelKey = cacheKey;
      p.n.labelLines = graphWrapTitle(title, measure, maxWidth);
      p.n.labelWidth = Math.max(0, ...p.n.labelLines.map(measure));
    }
    const lines = p.n.labelLines;
    if (!lines.length) continue;

    const w = p.n.labelWidth + 8;
    const h = lines.length * 15 + 6;
    const candidates = [
      { x: p.x - w / 2, y: p.y + p.r + 3, w, h },
      { x: p.x - w / 2, y: p.y - p.r - h - 3, w, h },
      { x: p.x + p.r + 3, y: p.y - h / 2, w, h },
      { x: p.x - p.r - w - 3, y: p.y - h / 2, w, h },
    ];
    const box = candidates.find(
      (b) => b.x >= 4 && b.y >= 4 && b.x + b.w <= width - 4 && b.y + b.h <= height - 4 && !occupied.some((o) => overlap(b, o)),
    );
    if (box) {
      occupied.push(box);
      placed.push({
        node: p.n,
        lines,
        opacity: !focus || p.n === focus ? 1 : neighborSet.has(p.n) ? 0.5 : 0.25,
        ...box,
      });
      if (!focused) normalCount++;
    }
  }
  return placed;
}

function readThemePalette() {
  const root = document.documentElement;
  const styles = getComputedStyle(root);
  const isLight = root.getAttribute("data-theme") === "light";
  const ink = styles.getPropertyValue("--ink").trim() || (isLight ? "#1e293b" : "#e5e7eb");
  const bg = styles.getPropertyValue("--bg2").trim() || (isLight ? "#eef1f5" : "#0b0e14");
  const edge = isLight ? "rgba(15,23,42,.16)" : "rgba(226,232,240,.15)";
  const halo = isLight ? "rgba(255,255,255,.88)" : "rgba(11,16,23,.72)";
  return { isLight, ink, bg, edge, halo };
}

/**
 * Pointer interaction controller aligned with ARK-Studio's graph view:
 * - Right-drag anywhere (node or empty canvas) pans the view.
 * - Right-click without moving opens the node context menu (handles both
 *   Firefox/Linux early contextmenu and Windows post-mouseup contextmenu).
 * - Middle-drag also pans.
 * - Left-drag on a node moves it without permanently pinning it; left-click
 *   within threshold opens the unit. Left-drag on empty canvas still pans.
 */
export function createGraphPointerController({
  view,
  pick,
  toWorld,
  setCursor = () => {},
  onOpenUnit = () => {},
  onShowMenu = () => {},
  onHover = () => {},
  onWakeAlpha = () => {},
  onDragChange = () => {},
} = {}) {
  let drag = null;
  let pan = null;
  let suppressContextMenu = false;

  const setDrag = (next) => {
    drag = next;
    onDragChange(drag?.node || null);
  };

  const restoreCursor = (e) => {
    if (!e) {
      setCursor("grab");
      return;
    }
    const h = pick(toWorld(e));
    setCursor(h ? "pointer" : "grab");
  };

  return {
    get active() {
      return !!(drag || pan);
    },
    get dragNode() {
      return drag?.node || null;
    },
    onMouseDown(e) {
      if (e.button === 2) {
        e.preventDefault?.();
        suppressContextMenu = false;
        setDrag(null);
        pan = {
          right: true,
          middle: false,
          moved: false,
          contextMenuPending: false,
          startX: e.clientX,
          startY: e.clientY,
          ox: view.tx,
          oy: view.ty,
        };
        setCursor("grabbing");
        return;
      }
      if (e.button === 1) {
        e.preventDefault?.();
        setDrag(null);
        pan = {
          right: false,
          middle: true,
          moved: false,
          contextMenuPending: false,
          startX: e.clientX,
          startY: e.clientY,
          ox: view.tx,
          oy: view.ty,
        };
        setCursor("grabbing");
        return;
      }
      if (e.button !== 0) return;
      const w = toWorld(e);
      const n = pick(w);
      if (n) {
        pan = null;
        setDrag({
          node: n,
          moved: false,
          startX: e.clientX,
          startY: e.clientY,
          dx: n.p.x - w.x,
          dy: n.p.y - w.y,
        });
      } else {
        setDrag(null);
        pan = {
          right: false,
          middle: false,
          moved: false,
          contextMenuPending: false,
          startX: e.clientX,
          startY: e.clientY,
          ox: view.tx,
          oy: view.ty,
        };
      }
      setCursor("grabbing");
    },
    onMouseMove(e) {
      if (drag) {
        const dx = e.clientX - drag.startX;
        const dy = e.clientY - drag.startY;
        if (Math.abs(dx) + Math.abs(dy) > 3) drag.moved = true;
        const w = toWorld(e);
        drag.node.p.x = w.x + drag.dx;
        drag.node.p.y = w.y + drag.dy;
        drag.node.p.vx = 0;
        drag.node.p.vy = 0;
        onWakeAlpha(0.3);
        return;
      }
      if (pan) {
        const dx = e.clientX - pan.startX;
        const dy = e.clientY - pan.startY;
        if (Math.abs(dx) + Math.abs(dy) > 3) pan.moved = true;
        view.tx = pan.ox + dx;
        view.ty = pan.oy + dy;
        return;
      }
      const h = pick(toWorld(e));
      onHover(h);
    },
    onMouseUp(e, { cancelled = false } = {}) {
      if (!cancelled && e && e.button !== 0 && e.button !== 1 && e.button !== 2) return;
      if (pan) {
        const cur = pan;
        if (!cancelled && e && e.button === 2 && !cur.right) return;
        if (!cancelled && e && e.button === 1 && !cur.middle) return;
        if (!cancelled && e && e.button === 0 && (cur.right || cur.middle)) return;
        if (!cancelled && e && Math.abs(e.clientX - cur.startX) + Math.abs(e.clientY - cur.startY) > 5) {
          cur.moved = true;
        }
        pan = null;
        restoreCursor(e);
        if (cur.right) {
          suppressContextMenu = cur.moved || cancelled || cur.contextMenuPending;
          if (!cur.moved && !cancelled && cur.contextMenuPending && e) {
            const n = pick(toWorld(e));
            if (n) onShowMenu(e, n);
          }
          return;
        }
        if (!cur.moved && !cancelled && !cur.middle && e) {
          const n = pick(toWorld(e));
          if (n) onOpenUnit(n.id, { x: e.clientX, y: e.clientY });
        }
        return;
      }
      if (drag) {
        if (!cancelled && e && e.button !== 0) return;
        const cur = drag;
        if (!cancelled && e && Math.abs(e.clientX - cur.startX) + Math.abs(e.clientY - cur.startY) > 5) {
          cur.moved = true;
        }
        setDrag(null);
        restoreCursor(e);
        if (!cur.moved && !cancelled && e) {
          onOpenUnit(cur.node.id, { x: e.clientX, y: e.clientY });
        }
      }
    },
    onContextMenu(e) {
      e.preventDefault?.();
      if (pan?.right) {
        pan.contextMenuPending = true;
        return;
      }
      if (suppressContextMenu && (e.button === 2 || e.button === undefined)) {
        suppressContextMenu = false;
        return;
      }
      const n = pick(toWorld(e));
      if (n) onShowMenu(e, n);
    },
    onMouseLeave() {
      if (!drag && !pan) onHover(null);
    },
    cancel() {
      if (pan?.right) suppressContextMenu = true;
      pan = null;
      setDrag(null);
      setCursor("grab");
      onHover(null);
    },
  };
}

export async function renderGraph(container, ctx, opts = {}) {
  const preloaded = opts && Array.isArray(opts.nodes) ? opts : null;
  const baseQ = typeof opts === "string" ? opts : (opts?.query || exploreQuery());
  const useContext = opts && typeof opts === "object" && "context" in opts ? !!opts.context : !!state.exploreFilters.context;

  container.addEventListener("pointerdown", closeUnitCards, true);
  container.addEventListener("wheel", closeUnitCards, { capture: true, passive: true });
  container.addEventListener("input", closeUnitCards);

  let nodes = [];
  let edges = [];
  const view = { tx: 0, ty: 0, s: 1 };
  let alpha = 1;
  let hover = null;
  let dragNode = null;
  let W = 0;
  let H = 0;
  const dpr = Math.max(1, globalThis.devicePixelRatio || 1);
  let layoutKey = "";
  let loadVersion = 0;
  let rafId = 0;
  let stopped = false;

  const controls = el("div", { class: "graph-controls" });
  controls.addEventListener("click", closeUnitCards);
  const sliders = {};
  const makeSlider = (label, key) => {
    const inp = el("input", {
      type: "range",
      min: 0,
      max: 100,
      step: 1,
      value: Math.round(graphControl(key, state.graphCfg[key], true)),
      "aria-label": label,
    });
    const output = el("output", { style: "width:3ch;font-variant-numeric:tabular-nums;text-align:right" });
    const sync = () => {
      const v = Math.round(graphControl(key, state.graphCfg[key], true));
      inp.value = String(v);
      output.textContent = String(v);
      inp.title = `${label}: ${state.graphCfg[key].toPrecision(3)}`;
    };
    sliders[key] = sync;
    inp.oninput = () => {
      state.graphCfg[key] = graphControl(key, Number(inp.value));
      sync();
      saveGraphCfg();
      alpha = 1;
    };
    sync();
    return el("label", { class: "gs" }, label, inp, output);
  };

  controls.appendChild(
    el(
      "div",
      { class: "graph-row" },
      el("b", {}, ctx.t("Physics")),
      makeSlider(ctx.t("repulsion"), "repulsion"),
      makeSlider(ctx.t("link length"), "distance"),
      makeSlider(ctx.t("gravity"), "gravity"),
      makeSlider(ctx.t("damping"), "damping"),
      el("button", {
        type: "button",
        class: "b",
        onclick: () => {
          Object.assign(state.graphCfg, GRAPH_DEF);
          for (const k of Object.keys(GRAPH_DEF)) sliders[k]?.();
          saveGraphCfg();
          alpha = 1;
        },
      }, ctx.t("reset")),
      el("button", {
        type: "button",
        class: "b",
        title: ctx.t("Re-layout from scratch"),
        onclick: () => {
          for (const k of Object.keys(state.graphPos)) delete state.graphPos[k];
          layoutKey = "";
          alpha = 1;
          load();
        },
      }, ctx.t("relayout")),
    ),
  );
  controls.appendChild(
    el("div", { class: "status", style: "padding-bottom:4px" }, ctx.t("Node size: total messages, including all subtopic branches")),
  );

  const countEl = el("div", { class: "graph-count" });
  const hintEl = el("div", { class: "graph-hint" }, ctx.t("right-drag to pan · scroll to zoom · drag a node to move it · click to open"));
  const legendEl = el(
    "div",
    { class: "graph-legend" },
    ...Object.keys(KIND_COLOR).map((k) => el("span", {}, el("i", { style: `background:${kColor(k)}` }), ctx.kindName(k))),
  );
  const cv = el("canvas");
  const host = el("div", { class: "graph-host" }, cv, legendEl, hintEl, countEl);
  container.append(controls, host);

  const gctx = cv.getContext("2d");

  const resize = () => {
    const nextW = host.clientWidth;
    const nextH = host.clientHeight || 420;
    if (W && (W !== nextW || H !== nextH)) alpha = 1;
    W = nextW;
    H = nextH;
    hintEl.style.display = W < 680 ? "none" : "";
    cv.width = Math.max(1, Math.round(W * dpr));
    cv.height = Math.max(1, Math.round(H * dpr));
    cv.style.width = `${W}px`;
    cv.style.height = `${H}px`;
    gctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  };
  const ro = new ResizeObserver(resize);
  ro.observe(host);
  resize();

  const applyData = (d) => {
    const rawNodes = Array.isArray(d?.nodes) ? d.nodes : [];
    const rawEdges = Array.isArray(d?.edges) ? d.edges : [];
    const nextKey = JSON.stringify([
      rawNodes.map((n) => [n.id, n.n_messages]).sort((a, b) => a[0] - b[0]),
      rawEdges.map((e) => [e.source, e.target]).sort((a, b) => a[0] - b[0] || a[1] - b[1]),
    ]);
    const present = new Set(rawNodes.map((n) => n.id));
    countEl.textContent =
      ctx.t("{n} matches", { n: d?.matched_count ?? rawNodes.length })
      + (d?.context_count ? ctx.t(" + {n} context", { n: d.context_count }) : "")
      + ctx.t(" · {n} links", { n: rawEdges.length });

    const maxMessages = Math.max(1, ...rawNodes.map((n) => n.n_messages || 0));
    nodes = rawNodes.map((n) => {
      const p = state.graphPos[n.id] || (state.graphPos[n.id] = {
        x: W / 2 + (Math.random() - 0.5) * Math.max(400, W * 0.7),
        y: H / 2 + (Math.random() - 0.5) * Math.max(300, H * 0.7),
        vx: 0,
        vy: 0,
        pinned: false,
      });
      return { ...n, p, r: messageRadius(n.n_messages || 0, maxMessages), deg: 0 };
    });
    const byId = new Map(nodes.map((n) => [n.id, n]));
    if (hover) hover = byId.get(hover.id) || null;
    if (drag) drag = byId.has(drag.node.id) ? { ...drag, node: byId.get(drag.node.id) } : null;
    edges = rawEdges
      .map((e) => ({ a: byId.get(e.source), b: byId.get(e.target), relation: e.relation }))
      .filter((e) => e.a && e.b);
    for (const e of edges) {
      e.a.deg++;
      e.b.deg++;
    }
    for (const id of Object.keys(state.graphPos)) {
      if (!present.has(Number(id))) delete state.graphPos[id];
    }
    if (layoutKey !== nextKey) alpha = 1;
    layoutKey = nextKey;
  };

  async function load(usePreloaded = false) {
    if (stopped || ctx.signal?.aborted) return;
    if (usePreloaded && preloaded) {
      applyData(preloaded);
      return;
    }
    const version = ++loadVersion;
    const qs = baseQ.includes("context=") ? baseQ : `${baseQ}&context=${useContext ? "1" : "0"}`;
    try {
      const d = await ctx.api(`/api/graph?${qs}`, undefined, { signal: ctx.signal });
      if (stopped || ctx.signal?.aborted || version !== loadVersion || !cv.isConnected) return;
      applyData(d);
    } catch (err) {
      if (err?.name === "AbortError") return;
      countEl.textContent = String(err?.message || err);
    }
  }

  const draw = () => {
    const pal = readThemePalette();
    gctx.clearRect(0, 0, W, H);
    gctx.save();
    gctx.translate(view.tx, view.ty);
    gctx.scale(view.s, view.s);

    const neighbors = hover
      ? new Set(edges.filter((e) => e.a === hover || e.b === hover).flatMap((e) => [e.a, e.b]))
      : null;

    for (const e of edges) {
      const on = hover && (e.a === hover || e.b === hover);
      gctx.strokeStyle = on ? "#f59e0b" : pal.edge;
      gctx.lineWidth = (on ? 1.6 : 0.8) / view.s;
      gctx.beginPath();
      gctx.moveTo(e.a.p.x, e.a.p.y);
      gctx.lineTo(e.b.p.x, e.b.p.y);
      gctx.stroke();
    }

    for (const n of nodes) {
      const dim = hover && n !== hover && !(neighbors && neighbors.has(n));
      const isSeed = n.seed !== false;
      gctx.globalAlpha = (dim ? 0.3 : 1) * (isSeed ? (n.status === "open" ? 1 : 0.5) : 0.3);
      gctx.beginPath();
      gctx.arc(n.p.x, n.p.y, n.r, 0, Math.PI * 2);
      gctx.fillStyle = kColor(n.kind);
      gctx.fill();
      if (!isSeed) {
        gctx.lineWidth = 1.5 / view.s;
        gctx.strokeStyle = pal.bg;
        gctx.stroke();
      }
      if (n.for_me) {
        gctx.lineWidth = 2.2 / view.s;
        gctx.strokeStyle = "#fbbf24";
        gctx.beginPath();
        gctx.arc(n.p.x, n.p.y, n.r + 2.5 / view.s, 0, Math.PI * 2);
        gctx.stroke();
      }
    }
    gctx.globalAlpha = 1;
    gctx.restore();

    gctx.font = "12px system-ui, sans-serif";
    gctx.textAlign = "center";
    gctx.fillStyle = pal.ink;
    const rect = cv.getBoundingClientRect();
    const reserved = [legendEl, hintEl, countEl]
      .filter((node) => node.style.display !== "none")
      .map((node) => {
        const b = node.getBoundingClientRect();
        return { x: b.left - rect.left - 3, y: b.top - rect.top - 3, w: b.width + 6, h: b.height + 6 };
      });
    const labels = graphLabelLayout(nodes, {
      view,
      width: W,
      height: H,
      measure: (text) => gctx.measureText(text).width,
      reserved,
      focus: hover,
      neighbors: neighbors || new Set(),
    });
    for (const label of labels) {
      gctx.globalAlpha = label.opacity * (label.node.seed !== false ? 1 : 0.45);
      gctx.save();
      gctx.strokeStyle = pal.halo;
      gctx.lineWidth = 3;
      gctx.lineJoin = "round";
      label.lines.forEach((line, i) => {
        const x = label.x + label.w / 2;
        const y = label.y + 14 + i * 15;
        gctx.strokeText(line, x, y);
        gctx.fillText(line, x, y);
      });
      gctx.restore();
    }
    gctx.globalAlpha = 1;
  };

  let timer = 0;
  let onWinMove = null;
  let onWinUp = null;
  let onWinBlur = null;
  const cleanup = () => {
    if (stopped) return;
    stopped = true;
    ro.disconnect();
    clearInterval(timer);
    if (rafId) cancelAnimationFrame(rafId);
    if (onWinMove) window.removeEventListener("mousemove", onWinMove);
    if (onWinUp) window.removeEventListener("mouseup", onWinUp);
    if (onWinBlur) window.removeEventListener("blur", onWinBlur);
  };
  ctx.signal?.addEventListener?.("abort", cleanup, { once: true });

  let lastFrame = null;
  let elapsed = 0;
  const loop = (ts) => {
    if (stopped || !cv.isConnected) {
      cleanup();
      return;
    }
    if (lastFrame !== null) elapsed += Math.min(50, ts - lastFrame);
    lastFrame = ts;
    while (elapsed >= 1000 / 60) {
      if (alpha >= 0.02) {
        graphPhysicsStep(nodes, edges, state.graphCfg, W, H, alpha, dragNode);
        alpha *= 0.985;
      }
      elapsed -= 1000 / 60;
    }
    draw();
    rafId = requestAnimationFrame(loop);
  };

  const toWorld = (e) => {
    const rect = cv.getBoundingClientRect();
    return {
      x: (e.clientX - rect.left - view.tx) / view.s,
      y: (e.clientY - rect.top - view.ty) / view.s,
    };
  };
  const pick = (w) => {
    let best = null;
    let bestDist = Infinity;
    for (const n of nodes) {
      const d = Math.hypot(n.p.x - w.x, n.p.y - w.y);
      if (d < n.r + 6 && d < bestDist) {
        bestDist = d;
        best = n;
      }
    }
    return best;
  };

  const pointer = createGraphPointerController({
    view,
    pick,
    toWorld,
    setCursor: (c) => { cv.style.cursor = c; },
    onOpenUnit: (id, anchor) => ctx.openUnit(id, anchor),
    onShowMenu: (e, n) => ctx.showUnitMenu(e, n),
    onWakeAlpha: (v) => { alpha = Math.max(alpha, v); },
    onDragChange: (n) => { dragNode = n; },
    onHover: (h) => {
      if (h === hover) return;
      hover = h;
      cv.style.cursor = h ? "pointer" : "grab";
      cv.title = h
        ? `${h.title || ""}\n`
          + ctx.t("{n} messages total · {direct} direct · {sub} subtopics", {
            n: h.n_messages || 0,
            direct: h.n_direct_messages || 0,
            sub: h.n_descendants || 0,
          })
          + (h.seed !== false ? "" : ctx.t(" · context node"))
        : "";
    },
  });

  onWinMove = (e) => { if (pointer.active) pointer.onMouseMove(e); };
  onWinUp = (e) => { if (pointer.active) pointer.onMouseUp(e); };
  onWinBlur = () => { if (pointer.active) pointer.cancel(); };
  window.addEventListener("mousemove", onWinMove);
  window.addEventListener("mouseup", onWinUp);
  window.addEventListener("blur", onWinBlur);

  cv.style.cursor = "grab";
  cv.ondragstart = (e) => e.preventDefault();
  cv.onauxclick = (e) => { if (e.button === 1 || e.button === 2) e.preventDefault(); };
  cv.onmousedown = (e) => pointer.onMouseDown(e);
  cv.onmousemove = (e) => { if (!pointer.active) pointer.onMouseMove(e); };
  cv.onmouseup = (e) => pointer.onMouseUp(e);
  cv.onmouseleave = () => pointer.onMouseLeave();
  cv.oncontextmenu = (e) => pointer.onContextMenu(e);
  cv.onwheel = (e) => {
    e.preventDefault();
    const rect = cv.getBoundingClientRect();
    const mx = e.clientX - rect.left;
    const my = e.clientY - rect.top;
    const k = Math.exp(-e.deltaY * 0.0015);
    const ns = Math.max(0.2, Math.min(4, view.s * k));
    view.tx = mx - (mx - view.tx) * (ns / view.s);
    view.ty = my - (my - view.ty) * (ns / view.s);
    view.s = ns;
  };

  if (!preloaded) {
    timer = setInterval(() => {
      if (stopped || ctx.signal?.aborted || !cv.isConnected) {
        cleanup();
        return;
      }
      if (!document.hidden) load();
    }, 15000);
  }

  await load(!!preloaded);
  if (!stopped && cv.isConnected) rafId = requestAnimationFrame(loop);
}

export async function render(container, ctx) {
  const panel = el("section", { class: "lane explore-view-frame" });
  panel.appendChild(el("div", { class: "lane-head" }, el("span", { class: "lane-title-group" }, ctx.t("Info-unit graph"))));
  container.replaceChildren(panel);
  await renderGraph(panel, ctx, { query: exploreQuery(), context: !!state.exploreFilters.context });
}
