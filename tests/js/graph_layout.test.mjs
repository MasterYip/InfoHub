// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { describe, it } from "node:test";

const { GRAPH_DEF, GRAPH_RANGE, graphControl } = await import("../../web/js/state.js");
const { createGraphPointerController, graphLabelLayout, graphPhysicsStep, graphWrapTitle, messageRadius, renderGraph } = await import("../../web/js/views/graph.js");

const makeNode = (id, x, y, extra = {}) => ({
  id,
  title: `Unit ${id}`,
  kind: "topic",
  status: "open",
  seed: true,
  n_messages: 5,
  r: 10,
  p: { x, y, vx: 0, vy: 0, pinned: false },
  ...extra,
});

describe("graphControl presets & inversion", () => {
  it("matches InfoHub default presets (59 / 0 / 95 / 30)", () => {
    const presets = { repulsion: 59, distance: 0, gravity: 95, damping: 30 };
    for (const [key, pct] of Object.entries(presets)) {
      const expected = graphControl(key, pct);
      assert.ok(Math.abs(GRAPH_DEF[key] - expected) < 1e-12, `${key}: ${GRAPH_DEF[key]} !== ${expected}`);
      const inv = graphControl(key, GRAPH_DEF[key], true);
      assert.ok(Math.abs(inv - pct) < 1e-6, `${key} inverse: ${inv} !== ${pct}`);
    }
  });

  it("clamps boundaries and stays strictly monotonic across 0..100", () => {
    for (const [key, [min, max]] of Object.entries(GRAPH_RANGE)) {
      assert.equal(graphControl(key, -10), min);
      assert.equal(graphControl(key, 0), min);
      assert.equal(graphControl(key, 100), max);
      assert.equal(graphControl(key, 120), max);

      let prev = -Infinity;
      for (let pct = 0; pct <= 100; pct += 10) {
        const val = graphControl(key, pct);
        assert.ok(val >= prev, `${key} not monotonic at ${pct}: ${val} < ${prev}`);
        const back = graphControl(key, val, true);
        assert.ok(Math.abs(back - pct) < 0.01, `${key} round-trip failed at ${pct}: ${back}`);
        prev = val;
      }
    }
  });
});

describe("messageRadius", () => {
  it("scales node area linearly with total message count", () => {
    const r0 = messageRadius(0, 100);
    const r50 = messageRadius(50, 100);
    const r100 = messageRadius(100, 100);
    assert.equal(r0, 5);
    assert.equal(r100, 26);
    const diffLow = r50 ** 2 - r0 ** 2;
    const diffHigh = r100 ** 2 - r50 ** 2;
    assert.ok(Math.abs(diffLow - diffHigh) < 1e-9);
  });
});

describe("graphPhysicsStep", () => {
  it("is a no-op when alpha < 0.02", () => {
    const nodes = [makeNode(1, 100, 100), makeNode(2, 110, 100)];
    graphPhysicsStep(nodes, [], GRAPH_DEF, 800, 600, 0.019);
    assert.equal(nodes[0].p.x, 100);
    assert.equal(nodes[1].p.x, 110);
  });

  it("separates coincident nodes without NaN or Infinity", () => {
    const nodes = [makeNode(1, 400, 300), makeNode(2, 400, 300)];
    graphPhysicsStep(nodes, [], { repulsion: 4000, distance: 0, gravity: 0, damping: 0.2 }, 800, 600, 1);
    const dist = Math.hypot(nodes[0].p.x - nodes[1].p.x, nodes[0].p.y - nodes[1].p.y);
    assert.ok(Number.isFinite(dist) && dist > 0, `expected separation, got ${dist}`);
  });

  it("applies symmetric repulsion between unconnected nodes", () => {
    const a = makeNode(1, 380, 300);
    const b = makeNode(2, 420, 300);
    graphPhysicsStep([a, b], [], { repulsion: 4000, distance: 0, gravity: 0, damping: 0 }, 800, 600, 1);
    assert.ok(a.p.x < 380 && b.p.x > 420);
    assert.ok(Math.abs((380 - a.p.x) - (b.p.x - 420)) < 1e-9);
  });

  it("applies spring attraction when stretched and repulsion when compressed", () => {
    const farA = makeNode(1, 200, 300);
    const farB = makeNode(2, 600, 300);
    graphPhysicsStep([farA, farB], [{ a: farA, b: farB }], { repulsion: 0, distance: 100, gravity: 0, damping: 0 }, 800, 600, 1);
    assert.ok(farA.p.x > 200 && farB.p.x < 600);

    const nearA = makeNode(3, 390, 300);
    const nearB = makeNode(4, 410, 300);
    graphPhysicsStep([nearA, nearB], [{ a: nearA, b: nearB }], { repulsion: 0, distance: 100, gravity: 0, damping: 0 }, 800, 600, 1);
    assert.ok(nearA.p.x < 390 && nearB.p.x > 410);
  });

  it("applies gravity, damping, velocity clamping, and pinned nodes", () => {
    const pinned = makeNode(1, 100, 100);
    const free = makeNode(2, 100, 300, { p: { x: 100, y: 300, vx: 100, vy: 0, pinned: false } });
    graphPhysicsStep([pinned, free], [], { repulsion: 0, distance: 0, gravity: 0.01, damping: 0.5 }, 800, 600, 1, pinned);
    assert.equal(pinned.p.x, 100);
    assert.equal(pinned.p.y, 100);
    assert.equal(pinned.p.vx, 0);
    assert.equal(free.p.vx, 30, "velocity should clamp at +30");

    const fast = makeNode(3, 400, 300, { p: { x: 400, y: 300, vx: 20, vy: 0, pinned: false } });
    graphPhysicsStep([fast], [], { repulsion: 0, distance: 0, gravity: 0, damping: 0.4 }, 800, 600, 1);
    assert.ok(Math.abs(fast.p.vx - 12) < 1e-9);
  });

  it("remains stable and finite over 120 steps", () => {
    const nodes = Array.from({ length: 12 }, (_, i) => makeNode(i + 1, 200 + i * 25, 250 + (i % 3) * 40));
    const edges = nodes.slice(1).map((n, i) => ({ a: nodes[i], b: n }));
    for (let step = 0; step < 120; step++) {
      graphPhysicsStep(nodes, edges, GRAPH_DEF, 800, 600, 1);
    }
    for (const n of nodes) {
      assert.ok(Number.isFinite(n.p.x) && Number.isFinite(n.p.y));
      assert.ok(Math.abs(n.p.x - 400) < 1000 && Math.abs(n.p.y - 300) < 1000);
    }
  });
});

describe("graphLabelLayout", () => {
  const monoMeasure = (s) => [...String(s)].reduce((acc, ch) => acc + (ch.charCodeAt(0) > 0x7f ? 12 : 7), 0);

  it("wraps EN titles on word boundaries and CJK titles per character", () => {
    const enLines = graphWrapTitle("Robotics reward design discussion thread", monoMeasure, 100);
    assert.ok(enLines.length >= 2);
    for (const line of enLines) {
      assert.ok(monoMeasure(line) <= 100, `EN line overflowed: "${line}"`);
      assert.equal(line, line.trim());
    }

    const cjkLines = graphWrapTitle("机器人强化学习奖励函数设计与实验复盘", monoMeasure, 72);
    assert.ok(cjkLines.length >= 3);
    for (const line of cjkLines) {
      assert.ok(monoMeasure(line) <= 72, `CJK line overflowed: "${line}"`);
    }
  });

  it("enforces zoom label budget while prioritizing focus and neighbors", () => {
    const nodes = Array.from({ length: 20 }, (_, i) =>
      makeNode(i + 1, 80 + (i % 5) * 160, 80 + Math.floor(i / 5) * 110, { n_messages: i + 1 }),
    );
    const zoomedOut = graphLabelLayout(nodes, { view: { tx: 0, ty: 0, s: 0.5 }, width: 900, height: 600, measure: monoMeasure });
    assert.ok(zoomedOut.length <= Math.ceil(12 * 0.5 ** 2), `got ${zoomedOut.length} labels`);

    const focus = nodes[0];
    const neighbor = nodes[1];
    const withFocus = graphLabelLayout(nodes, {
      view: { tx: 0, ty: 0, s: 0.4 },
      width: 900,
      height: 600,
      measure: monoMeasure,
      focus,
      neighbors: new Set([neighbor]),
    });
    assert.equal(withFocus[0].node.id, focus.id);
    assert.equal(withFocus[0].opacity, 1);
    const nbLabel = withFocus.find((l) => l.node.id === neighbor.id);
    assert.ok(nbLabel);
    assert.equal(nbLabel.opacity, 0.5);
  });

  it("avoids overlaps between labels and reserved overlays and tries alternate candidates", () => {
    const overlap = (a, b) => a.x < b.x + b.w && a.x + a.w > b.x && a.y < b.y + b.h && a.y + a.h > b.y;
    const node = makeNode(1, 300, 300, { title: "Blocked below", r: 10 });
    const reserved = [{ x: 200, y: 310, w: 200, h: 40 }];
    const placed = graphLabelLayout([node], { width: 600, height: 600, measure: monoMeasure, reserved });
    assert.equal(placed.length, 1);
    assert.ok(placed[0].y < 300, "should move above when below is blocked");
    assert.ok(!overlap(placed[0], reserved[0]));

    const cluster = [
      makeNode(1, 300, 300, { title: "Alpha", n_messages: 20 }),
      makeNode(2, 305, 302, { title: "Beta", n_messages: 15 }),
      makeNode(3, 300, 305, { title: "Gamma", n_messages: 10 }),
      makeNode(4, 308, 298, { title: "Delta", n_messages: 5, seed: false }),
    ];
    const all = graphLabelLayout(cluster, { width: 800, height: 600, measure: monoMeasure });
    for (let i = 0; i < all.length; i++) {
      const a = all[i];
      assert.ok(a.x >= 4 && a.y >= 4 && a.x + a.w <= 796 && a.y + a.h <= 596);
      for (let j = i + 1; j < all.length; j++) {
        assert.ok(!overlap(a, all[j]), `overlap between ${a.node.id} and ${all[j].node.id}`);
      }
    }
    const ctxLabel = all.find((l) => l.node.id === 4);
    if (ctxLabel) assert.ok(ctxLabel.lines.join(" ").includes("(context)"));
  });
});

describe("F-0349 parity regressions (graph pin, gantt tokens, desktop brand drag)", () => {
  const root = path.resolve(import.meta.dirname, "../..");

  it("P1-1: graph drag never writes permanent pinned=true and node moves after release", () => {
    const graphSrc = fs.readFileSync(path.join(root, "web/js/views/graph.js"), "utf8");
    assert.ok(!graphSrc.includes(".pinned = true"), "graph.js must not permanently pin dragged nodes");

    const dragged = makeNode(1, 100, 100);
    const other = makeNode(2, 200, 100);
    // While dragging, passing `dragged` as the frame pin locks it.
    graphPhysicsStep([dragged, other], [], GRAPH_DEF, 800, 600, 1, dragged);
    assert.equal(dragged.p.x, 100);
    assert.equal(dragged.p.y, 100);
    // After mouseup (pinned=null), physics resumes moving the released node.
    for (let i = 0; i < 5; i++) {
      graphPhysicsStep([dragged, other], [], GRAPH_DEF, 800, 600, 1, null);
    }
    assert.ok(dragged.p.x !== 100 || dragged.p.y !== 100, "released node should resume moving under physics");
  });

  it("P1-2: Gantt chart and sticky row label use original --input-bg and color-mix grid tokens", () => {
    const css = fs.readFileSync(path.join(root, "web/css/views.css"), "utf8");
    assert.match(css, /\.gantt-chart\s*\{[^}]*background:\s*var\(--input-bg\)/);
    assert.match(css, /\.gantt-row-label\s*\{[^}]*background:\s*var\(--input-bg\)/);
    assert.match(css, /\.gantt-line\s*\{[^}]*color-mix\(in srgb,\s*var\(--line\) 65%,\s*transparent\)/);
    assert.match(css, /\.gantt-track\s*\{[^}]*color-mix\(in srgb,\s*var\(--line\) 65%,\s*transparent\)/);
  });

  it("P2-1: app.js keeps #app-brand draggable/maximizable with 3px threshold to preserve click", () => {
    const appSrc = fs.readFileSync(path.join(root, "web/js/app.js"), "utf8");
    assert.match(appSrc, /target\.closest\?\.\("#app-brand"\)/);
    assert.match(appSrc, /pendingBrandDrag/);
    assert.ok(!appSrc.includes('closest?.("#app-brand,button'), "#app-brand must not be excluded from drag targets");
  });
});

describe("ARK-aligned graph right-click drag pan", () => {
  it("pans on right-drag even starting on a node and suppresses context menu after movement", () => {
    const node = makeNode(42, 100, 100);
    const view = { tx: 10, ty: 20, s: 1 };
    const opened = [];
    const menus = [];
    const cursors = [];
    const ctrl = createGraphPointerController({
      view,
      pick: () => node,
      toWorld: (e) => ({ x: e.clientX - view.tx, y: e.clientY - view.ty }),
      setCursor: (c) => cursors.push(c),
      onOpenUnit: (id) => opened.push(id),
      onShowMenu: (_e, n) => menus.push(n.id),
    });

    ctrl.onMouseDown({ button: 2, clientX: 110, clientY: 120, preventDefault() {} });
    assert.equal(ctrl.active, true);
    assert.equal(ctrl.dragNode, null);
    assert.equal(cursors.at(-1), "grabbing");
    // Simulate early Linux/Firefox contextmenu before release.
    ctrl.onContextMenu({ button: 2, clientX: 110, clientY: 120, preventDefault() {} });
    assert.equal(menus.length, 0);
    ctrl.onMouseMove({ clientX: 150, clientY: 140 });
    assert.deepEqual(view, { tx: 50, ty: 40, s: 1 });
    ctrl.onMouseUp({ button: 2, clientX: 150, clientY: 140 });
    assert.equal(ctrl.active, false);
    assert.equal(menus.length, 0, "right-drag must not open context menu");
    // Simulate Windows post-mouseup contextmenu; must be suppressed once.
    ctrl.onContextMenu({ button: 2, clientX: 150, clientY: 140, preventDefault() {} });
    assert.equal(menus.length, 0);
    assert.equal(opened.length, 0);
  });

  it("opens context menu on right-click without drag (both Linux early and Windows late event orders)", () => {
    const node = makeNode(7, 50, 50);
    const view = { tx: 0, ty: 0, s: 1 };
    const menus = [];
    const ctrl = createGraphPointerController({
      view,
      pick: () => node,
      toWorld: (e) => ({ x: e.clientX, y: e.clientY }),
      onShowMenu: (_e, n) => menus.push(n.id),
    });

    // Linux/Firefox order: mousedown -> contextmenu -> mouseup
    ctrl.onMouseDown({ button: 2, clientX: 50, clientY: 50, preventDefault() {} });
    ctrl.onContextMenu({ button: 2, clientX: 50, clientY: 50, preventDefault() {} });
    assert.equal(menus.length, 0);
    ctrl.onMouseUp({ button: 2, clientX: 51, clientY: 50 });
    assert.deepEqual(menus, [7]);

    // Windows order: mousedown -> mouseup -> contextmenu
    ctrl.onMouseDown({ button: 2, clientX: 50, clientY: 50, preventDefault() {} });
    ctrl.onMouseUp({ button: 2, clientX: 50, clientY: 51 });
    ctrl.onContextMenu({ button: 2, clientX: 50, clientY: 51, preventDefault() {} });
    assert.deepEqual(menus, [7, 7]);
  });

  it("moves node on left-drag without opening it, and opens node on left-click within threshold", () => {
    const node = makeNode(9, 100, 100);
    const view = { tx: 0, ty: 0, s: 1 };
    const opened = [];
    const dragStates = [];
    const ctrl = createGraphPointerController({
      view,
      pick: () => node,
      toWorld: (e) => ({ x: e.clientX - view.tx, y: e.clientY - view.ty }),
      onOpenUnit: (id) => opened.push(id),
      onDragChange: (n) => dragStates.push(n?.id || null),
    });

    ctrl.onMouseDown({ button: 0, clientX: 100, clientY: 100 });
    ctrl.onMouseMove({ clientX: 120, clientY: 115 });
    assert.equal(node.p.x, 120);
    assert.equal(node.p.y, 115);
    assert.equal(node.p.pinned, false);
    ctrl.onMouseUp({ button: 0, clientX: 120, clientY: 115 });
    assert.equal(opened.length, 0);
    assert.equal(dragStates.at(-1), null);

    ctrl.onMouseDown({ button: 0, clientX: 120, clientY: 115 });
    ctrl.onMouseUp({ button: 0, clientX: 121, clientY: 116 });
    assert.deepEqual(opened, [9]);
  });

  it("renderGraph populates edges and draws edge lines without ReferenceError (including drag rebind)", async () => {
    const strokes = [];
    const lines = [];
    const savedGlobals = {
      document: globalThis.document,
      window: globalThis.window,
      ResizeObserver: globalThis.ResizeObserver,
      getComputedStyle: globalThis.getComputedStyle,
      requestAnimationFrame: globalThis.requestAnimationFrame,
      cancelAnimationFrame: globalThis.cancelAnimationFrame,
    };
    const makeEl = (tag) => {
      const node = {
        nodeType: 1,
        tagName: tag.toUpperCase(),
        children: [],
        style: {},
        attrs: new Map(),
        className: "",
        textContent: "",
        isConnected: true,
        clientWidth: 800,
        clientHeight: 600,
        appendChild(c) { if (c) this.children.push(c); return c; },
        append(...items) { for (const c of items) if (c) this.appendChild(c); },
        setAttribute(k, v) {
          this.attrs.set(k, String(v));
          if (k === "class") this.className = String(v);
        },
        getAttribute(k) { return this.attrs.get(k) || null; },
        addEventListener() {},
        removeEventListener() {},
        getBoundingClientRect() { return { left: 0, top: 0, width: 800, height: 600 }; },
        getContext() {
          return {
            setTransform() {},
            clearRect() {},
            save() {},
            restore() {},
            translate() {},
            scale() {},
            beginPath() {},
            moveTo(x, y) { lines.push(["M", x, y]); },
            lineTo(x, y) { lines.push(["L", x, y]); },
            arc() {},
            fill() {},
            stroke() { strokes.push(this.strokeStyle); },
            strokeText() {},
            fillText() {},
            measureText(s) { return { width: s.length * 7 }; },
          };
        },
      };
      return node;
    };
    const fakeDoc = {
      documentElement: { getAttribute: () => "light" },
      createElement: (tag) => makeEl(tag),
      createTextNode: (t) => ({ textContent: String(t), nodeType: 3 }),
      querySelectorAll: () => [],
      hidden: false,
    };
    let capturedRaf = null;
    globalThis.document = fakeDoc;
    globalThis.window = { addEventListener() {}, removeEventListener() {} };
    globalThis.ResizeObserver = class { observe() {} disconnect() {} };
    globalThis.getComputedStyle = () => ({ getPropertyValue: () => "" });
    globalThis.requestAnimationFrame = (fn) => { capturedRaf = fn; return 1; };
    globalThis.cancelAnimationFrame = () => {};

    const ac = new AbortController();
    try {
      const container = makeEl("div");
      const graphData = {
        nodes: [
          { id: 1, title: "Parent", kind: "topic", status: "open", seed: true, n_messages: 10 },
          { id: 2, title: "Child", kind: "todo", status: "open", seed: true, n_messages: 5 },
        ],
        edges: [{ source: 1, target: 2, relation: "part_of" }],
        matched_count: 2,
        context_count: 0,
      };
      await renderGraph(container, {
        t: (s, vars = {}) => s.replace(/\{(\w+)\}/g, (_, k) => vars[k] ?? ""),
        kindName: (k) => k,
        api: async () => graphData,
        openUnit() {},
        showUnitMenu() {},
        signal: ac.signal,
      }, { query: "limit=10", context: false });

      assert.ok(capturedRaf, "renderGraph must schedule animation loop");
      capturedRaf(16);
      assert.ok(lines.some(([op]) => op === "M") && lines.some(([op]) => op === "L"), "edge moveTo/lineTo must run");
      assert.ok(strokes.includes("rgba(15,23,42,.16)"), "edge stroke must be drawn in light theme");
      const host = container.children.find((c) => c.className === "graph-host");
      const countEl = host.children.find((c) => c.className === "graph-count");
      assert.match(countEl.textContent, /2 matches · 1 links/);
    } finally {
      ac.abort();
      Object.assign(globalThis, savedGlobals);
    }
  });
});
