// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT

import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { afterEach, beforeEach, describe, it } from "node:test";
import { fileURLToPath } from "node:url";

const TEST_DIR = path.dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = path.resolve(TEST_DIR, "../..");
const WEB_JS_DIR = path.join(REPO_ROOT, "web", "js");
const VIEWS_DIR = path.join(WEB_JS_DIR, "views");

const OWNED_VIEWS = ["groups", "live", "chat", "status", "settings"];
const ALL_VIEWS = ["today", "explore", "graph", "gantt", "groups", "live", "chat", "status", "settings", "search"];

function createDomShim() {
  class FakeNode {
    constructor(nodeType, tagName = "") {
      this.nodeType = nodeType;
      this.tagName = String(tagName).toUpperCase();
      this.children = [];
      this.parentNode = null;
      this.attributes = new Map();
      this.dataset = {};
      this.style = {};
      this.className = "";
      this.hidden = false;
      this.disabled = false;
      this.checked = false;
      this.selected = false;
      this.open = false;
      this.value = "";
      this._text = "";
      this.isConnected = true;
      this.scrollTop = 0;
      this.scrollHeight = 100;
      this.clientHeight = 100;
      this.listeners = new Map();
    }

    get textContent() {
      if (this.nodeType === 3) return this._text;
      return this.children.map((c) => c.textContent).join("");
    }

    set textContent(val) {
      this.children = [];
      this._text = val == null ? "" : String(val);
    }

    get classList() {
      const self = this;
      const getSet = () => new Set(String(self.className || "").split(/\s+/).filter(Boolean));
      const write = (set) => { self.className = [...set].join(" "); };
      return {
        add: (...names) => { const s = getSet(); names.forEach((n) => s.add(n)); write(s); },
        remove: (...names) => { const s = getSet(); names.forEach((n) => s.delete(n)); write(s); },
        toggle: (name, force) => {
          const s = getSet();
          const on = force === undefined ? !s.has(name) : !!force;
          if (on) s.add(name); else s.delete(name);
          write(s);
          return on;
        },
        contains: (name) => getSet().has(name),
      };
    }

    appendChild(child) {
      if (!child) return child;
      if (child.nodeType === 11) {
        const list = [...child.children];
        child.children = [];
        for (const item of list) this.appendChild(item);
        return child;
      }
      child.parentNode = this;
      this.children.push(child);
      return child;
    }

    append(...items) {
      for (const item of items) {
        if (item == null || item === false) continue;
        this.appendChild(item instanceof FakeNode ? item : createTextNode(String(item)));
      }
    }

    replaceChildren(...items) {
      this.children = [];
      this._text = "";
      this.append(...items);
    }

    setAttribute(key, val) {
      this.attributes.set(key, String(val));
      if (key === "class") this.className = String(val);
      if (key === "value") this.value = String(val);
      if (key === "type") this.type = String(val);
      if (key === "id") this.id = String(val);
    }

    getAttribute(key) {
      return this.attributes.has(key) ? this.attributes.get(key) : null;
    }

    removeAttribute(key) {
      this.attributes.delete(key);
    }

    addEventListener(type, fn) {
      if (!this.listeners.has(type)) this.listeners.set(type, []);
      this.listeners.get(type).push(fn);
    }

    removeEventListener(type, fn) {
      const list = this.listeners.get(type);
      if (!list) return;
      this.listeners.set(type, list.filter((x) => x !== fn));
    }

    remove() {
      if (this.parentNode) {
        this.parentNode.children = this.parentNode.children.filter((c) => c !== this);
        this.parentNode = null;
      }
    }

    matches(selector) {
      const sel = String(selector).trim();
      const attrMatch = sel.match(/^\[([a-z0-9-]+)(?:="([^"]*)")?\]$/i);
      if (attrMatch) {
        const [, attr, expected] = attrMatch;
        const rawKey = attr.startsWith("data-")
          ? attr.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase())
          : null;
        if (rawKey && Object.prototype.hasOwnProperty.call(this.dataset, rawKey)) {
          return expected === undefined || String(this.dataset[rawKey]) === expected;
        }
        return this.attributes.has(attr) && (expected === undefined || this.attributes.get(attr) === expected);
      }
      if (sel.startsWith("#")) return this.id === sel.slice(1);
      if (sel.startsWith(".")) return this.classList.contains(sel.slice(1));
      if (sel.includes("[")) {
        const tagPart = sel.slice(0, sel.indexOf("["));
        const attrPart = sel.slice(sel.indexOf("["));
        return (!tagPart || this.tagName === tagPart.toUpperCase()) && this.matches(attrPart);
      }
      return this.tagName === sel.toUpperCase();
    }

    querySelectorAll(selector) {
      const out = [];
      const visit = (node) => {
        for (const child of node.children) {
          if (child.nodeType === 1 && child.matches(selector)) out.push(child);
          visit(child);
        }
      };
      visit(this);
      return out;
    }

    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    }

    getBoundingClientRect() {
      return { left: 0, top: 0, right: 100, bottom: 24, width: 100, height: 24 };
    }

    focus() {}
  }

  const createTextNode = (text) => {
    const n = new FakeNode(3);
    n._text = String(text);
    return n;
  };

  const doc = {
    hidden: false,
    documentElement: new FakeNode(1, "html"),
    body: new FakeNode(1, "body"),
    createElement: (tag) => new FakeNode(1, tag),
    createElementNS: (_ns, tag) => new FakeNode(1, tag),
    createTextNode,
    createDocumentFragment: () => new FakeNode(11),
    getElementById: (id) => doc.body.querySelector(`#${id}`),
    querySelector: (sel) => doc.body.querySelector(sel),
    querySelectorAll: (sel) => doc.body.querySelectorAll(sel),
  };

  return { doc, FakeNode };
}

function collectJsFiles(dir) {
  const results = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) results.push(...collectJsFiles(full));
    else if (entry.isFile() && /\.(?:m?js)$/.test(entry.name)) results.push(full);
  }
  return results;
}

function parseStaticImports(source) {
  const specs = [];
  const re = /(?:^|[\n;])\s*(?:import|export)\s+(?:[\s\S]*?\s+from\s+)?["'](\.[^"']+)["']/g;
  let match;
  while ((match = re.exec(source)) !== null) {
    specs.push(match[1]);
  }
  return specs;
}

function findStaticCycles(files) {
  const graph = new Map();
  for (const file of files) {
    const source = fs.readFileSync(file, "utf8");
    const deps = [];
    for (const spec of parseStaticImports(source)) {
      const target = path.resolve(path.dirname(file), spec);
      if (fs.existsSync(target)) deps.push(target);
    }
    graph.set(file, deps);
  }

  const color = new Map();
  const stack = [];
  const cycles = [];

  const dfs = (node) => {
    color.set(node, 1);
    stack.push(node);
    for (const dep of graph.get(node) || []) {
      const st = color.get(dep) || 0;
      if (st === 1) {
        const idx = stack.indexOf(dep);
        cycles.push([...stack.slice(idx), dep].map((f) => path.relative(REPO_ROOT, f)));
      } else if (st === 0) {
        dfs(dep);
      }
    }
    stack.pop();
    color.set(node, 2);
  };

  for (const file of graph.keys()) {
    if ((color.get(file) || 0) === 0) dfs(file);
  }
  return cycles;
}

describe("views static contract & cycle freedom", () => {
  it("contains all 5 Wave 2C-2 view modules with clean headers, <=800 lines, zero innerHTML, and node --check", () => {
    for (const name of OWNED_VIEWS) {
      const file = path.join(VIEWS_DIR, `${name}.js`);
      assert.ok(fs.existsSync(file), `missing ${file}`);
      const src = fs.readFileSync(file, "utf8");
      const lines = src.split("\n").length;
      assert.ok(lines <= 800, `${name}.js has ${lines} lines (>800)`);
      assert.match(src, /SPDX-License-Identifier:\s*MIT/, `${name}.js missing SPDX MIT header`);
      assert.match(src, /export\s+(?:async\s+)?function\s+render\s*\(/, `${name}.js missing exported render()`);
      assert.doesNotMatch(src, /\b(?:innerHTML|outerHTML|insertAdjacentHTML|document\.write)\b/, `${name}.js contains forbidden HTML sink`);
      execFileSync(process.execPath, ["--check", file], { stdio: "pipe" });
    }
  });

  it("keeps groups.js free of hardcoded source-specific refresh checks", () => {
    const src = fs.readFileSync(path.join(VIEWS_DIR, "groups.js"), "utf8");
    assert.doesNotMatch(src, /c\.source\s*===\s*["'][^"']+["']/);
  });

  it("validates syntax, export render(), line limit, SPDX, and zero innerHTML across all present views", () => {
    const present = ALL_VIEWS.filter((name) => fs.existsSync(path.join(VIEWS_DIR, `${name}.js`)));
    assert.ok(present.length >= OWNED_VIEWS.length);
    for (const name of present) {
      const file = path.join(VIEWS_DIR, `${name}.js`);
      const src = fs.readFileSync(file, "utf8");
      const lines = src.split("\n").length;
      assert.ok(lines <= 800, `${name}.js has ${lines} lines (>800)`);
      assert.match(src, /export\s+(?:async\s+)?function\s+render\s*\(/, `${name}.js missing exported render()`);
      assert.doesNotMatch(src, /\b(?:innerHTML|outerHTML|insertAdjacentHTML|document\.write)\b/, `${name}.js contains forbidden HTML sink`);
      execFileSync(process.execPath, ["--check", file], { stdio: "pipe" });
    }
  });

  it("has ZERO static ES import cycles across web/js", () => {
    const files = collectJsFiles(WEB_JS_DIR);
    assert.ok(files.length > 0);
    const cycles = findStaticCycles(files);
    assert.deepEqual(cycles, [], `static import cycles detected: ${JSON.stringify(cycles)}`);
  });
});

describe("Wave 2C-2 views behavioral smoke", () => {
  const saved = {};
  let activeIntervals;
  let clearedIntervals;

  beforeEach(() => {
    const { doc, FakeNode } = createDomShim();
    saved.document = globalThis.document;
    saved.Node = globalThis.Node;
    saved.localStorage = globalThis.localStorage;
    saved.setInterval = globalThis.setInterval;
    saved.clearInterval = globalThis.clearInterval;
    saved.location = globalThis.location;

    const store = new Map();
    globalThis.document = doc;
    globalThis.Node = FakeNode;
    globalThis.localStorage = {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
      clear: () => store.clear(),
    };
    globalThis.location = { origin: "http://localhost:8765", search: "", pathname: "/", href: "http://localhost:8765/" };

    activeIntervals = new Set();
    clearedIntervals = 0;
    let nextId = 1;
    globalThis.setInterval = () => {
      const id = nextId++;
      activeIntervals.add(id);
      return id;
    };
    globalThis.clearInterval = (id) => {
      if (activeIntervals.delete(id)) clearedIntervals++;
    };
  });

  afterEach(() => {
    globalThis.document = saved.document;
    globalThis.Node = saved.Node;
    globalThis.localStorage = saved.localStorage;
    globalThis.setInterval = saved.setInterval;
    globalThis.clearInterval = saved.clearInterval;
    globalThis.location = saved.location;
  });

  it("groups.js keys message cache by source|account|channel|hours and renders cards", async () => {
    const mod = await import("../../web/js/views/groups.js");
    const sample = { source: "lark", account: "work", channel: "ch-1" };
    assert.equal(mod.channelMessageKey(sample, 24), "lark|work|ch-1|24");
    assert.equal(mod.channelMessageKey(sample, 168), "lark|work|ch-1|168");
    assert.notEqual(mod.channelMessageKey(sample, 24), mod.channelMessageKey(sample, 168));

    const container = document.createElement("main");
    await mod.render(container, {
      api: async (url) => {
        if (url.startsWith("/api/summary")) {
          return {
            digest: [{
              source: "lark",
              account: "work",
              channel: "ch-1",
              channel_name: "Robotics Lab",
              is_group: true,
              policy: "watch",
              n: 42,
              important: 3,
              highlights: [{ sender_name: "Ada", text: "Benchmarks ready" }],
              units: [{ id: 7, kind: "todo", title: "Review draft" }],
              can_refresh: true,
            }],
          };
        }
        return {};
      },
      signal: new AbortController().signal,
    });
    assert.match(container.textContent, /Robotics Lab/);
    assert.match(container.textContent, /Reload text/);
    assert.match(container.textContent, /Flag all/);
  });

  it("live.js renders open segments and handles empty state", async () => {
    const mod = await import("../../web/js/views/live.js");
    const container = document.createElement("main");
    await mod.render(container, {
      api: async () => ({
        segments: [{
          source: "slack",
          account: "",
          channel: "eng",
          channel_name: "Engineering",
          n: 2,
          start_at: 1700000000,
          end_at: 1700000300,
          messages: [{ sender_name: "Lin", text: "Deploy ready" }],
        }],
      }),
      signal: new AbortController().signal,
    });
    assert.match(container.textContent, /Engineering/);
    assert.match(container.textContent, /Organize all now/);
    assert.match(container.textContent, /Organize this now/);

    await mod.render(container, {
      api: async () => ({ segments: [] }),
      signal: new AbortController().signal,
    });
    assert.match(container.textContent, /everything is organized/);
  });

  it("chat.js renders workspace controls, scope pill, and seeded conversation", async () => {
    const stateMod = await import("../../web/js/state.js");
    stateMod.state.chat = [
      { role: "user", content: "What's happening in MimicNet?" },
      { role: "assistant", cost: 0.0094, changes: [], content: "Active thread **MimicNet** [[u:7]]." },
    ];
    stateMod.state.chatDraft = "draft text";

    const mod = await import("../../web/js/views/chat.js");
    const container = document.createElement("main");
    await mod.render(container, {
      scopeNow: () => "mine",
      signal: new AbortController().signal,
    });
    assert.match(container.textContent, /Copy Agent API/);
    assert.match(container.textContent, /Scope: For me/);
    assert.match(container.textContent, /MimicNet/);
    assert.match(container.textContent, /\$0\.0094/);
    assert.ok(container.querySelector(".chat-page"));
    const input = container.querySelector("#chat-input");
    assert.ok(input);
    assert.equal(input.value, "draft text");
  });

  it("status.js renders KPI strip, Codex panel, and cleans up polling on signal abort", async () => {
    const mod = await import("../../web/js/views/status.js");
    const container = document.createElement("main");
    const ac = new AbortController();
    await mod.render(container, {
      api: async (url) => {
        if (url.startsWith("/api/status")) {
          return {
            health: { ok: 3, waiting: 1, error: 0 },
            totals: { messages: 500, messages_24h: 25, units: 18, segments_open: 2, channels: { watch: 4 }, sources: { lark: 25 } },
            ai: { enabled: true, provider: "openai", model: "gpt-test", spent_today_usd: 0.42, budget_usd: 2, usage: [] },
            jobs: { pending: 1 },
            units: { todo: 10, topic: 8 },
            failing: [],
            runs: [{ layer: "sync", source: "lark", status: "ok", finished_at: 1700000000, seconds: 1.2, detail: '{"fetched":3}' }],
          };
        }
        return { enabled: true, sandbox: "workspace-write", counts: { running: 1 }, tasks: [], requests: [] };
      },
      signal: ac.signal,
    });
    assert.match(container.textContent, /Codex tasks/);
    assert.match(container.textContent, /\$0\.42/);
    assert.equal(activeIntervals.size, 1);
    ac.abort();
    assert.equal(clearedIntervals, 1);
    assert.equal(activeIntervals.size, 0);
  });

  it("settings.js renders all 6 presets, density selector, backups poll cleanup, and Chats manager", async () => {
    const mod = await import("../../web/js/views/settings.js");
    const container = document.createElement("main");
    const ac = new AbortController();
    const chosen = { theme: "light", preset: "linear-precision", density: "default" };
    await mod.render(container, {
      api: async (url) => {
        if (url === "/api/settings") {
          return {
            values: { "me.names": ["Alex"], "apps.today_scope": "mine", "hub.backup.enabled": true, "hub.backup.interval_days": 7 },
            restart_needed_for: ["hub.poll_minutes"],
            ark_token: { set: true, last4: "9876" },
          };
        }
        if (url.startsWith("/api/channels?days=30")) {
          return [{ source: "lark", account: "", channel: "c1", channel_name: "General", is_group: true, policy: "watch", recent: 12, total: 100 }];
        }
        if (url === "/api/schedules") return [];
        if (url === "/api/backups") return { enabled: true, copies: 2, directory: "/tmp/backups", running: false, queued: false };
        if (url === "/api/agent-tasks") return [];
        if (url.startsWith("/api/ark/pushes")) return { pushes: [] };
        if (url.startsWith("/api/people")) return { vips: [], watchers: [], people: [] };
        return {};
      },
      theme: {
        getTheme: () => chosen.theme,
        setTheme: (v) => { chosen.theme = v; },
        getPreset: () => chosen.preset,
        setPreset: (v) => { chosen.preset = v; },
        getDensity: () => chosen.density,
        setDensity: (v) => { chosen.density = v; },
        PRESETS: [
          { id: "linear-precision", label: "Linear Precision", desc: "Crisp" },
          { id: "ark-classic", label: "ARK Classic", desc: "Balanced" },
          { id: "soft-glass", label: "Soft Glass", desc: "Glass" },
          { id: "editorial-paper", label: "Editorial Paper", desc: "Paper" },
          { id: "terminal-mono", label: "Terminal Mono", desc: "Mono" },
          { id: "nordic-minimal", label: "Nordic Minimal", desc: "Minimal" },
        ],
        DENSITIES: ["compact", "default", "comfortable"],
      },
      signal: ac.signal,
    });
    for (const presetId of ["ark-classic", "linear-precision", "soft-glass", "editorial-paper", "terminal-mono", "nordic-minimal"]) {
      assert.ok(container.querySelector(`[data-preset-id="${presetId}"]`), `missing preset ${presetId}`);
    }
    assert.match(container.textContent, /Appearance/);
    assert.match(container.textContent, /Database backups/);
    assert.match(container.textContent, /General/);
    assert.equal(activeIntervals.size, 1);
    ac.abort();
    assert.equal(clearedIntervals, 1);
    assert.equal(activeIntervals.size, 0);
  });
});

describe("base input reset specificity", () => {
  it("wraps input :not(...) exclusions in :where(...) so .search-wrap .search-input and component inputs win", () => {
    const css = fs.readFileSync(path.join(REPO_ROOT, "web", "css", "app.css"), "utf8");
    assert.ok(
      css.includes('input:where(:not([type="checkbox"]):not([type="radio"]):not([type="range"]))'),
      "base input reset must use :where(...) to keep (0,0,1) specificity",
    );
    assert.ok(
      !css.includes('input:not([type="checkbox"]):not([type="radio"]):not([type="range"])'),
      "legacy (0,3,1) input:not(...) selector must not remain in app.css",
    );
    assert.match(css, /\.search-wrap\s+\.search-input\s*\{[^}]*padding:\s*0\s+28px\s+0\s+30px/);
  });
});

describe("D-0900 Today single-source-of-truth panel filters", () => {
  it("removes duplicated inline typeChips / Activity in / hide_* from today.js and includes 1d in filter-popover.js", () => {
    const todaySrc = fs.readFileSync(path.join(VIEWS_DIR, "today.js"), "utf8");
    assert.ok(!todaySrc.includes("typeChips"), "today.js must not render duplicate inline typeChips");
    assert.ok(!todaySrc.includes("todayHide"), "today.js must not read/write legacy todayHide dual state");
    assert.ok(!todaySrc.includes("hide_todo"), "today.js must not pass hide_* query params");
    assert.ok(!todaySrc.includes('"Activity in"'), "today.js must not render duplicate Activity in buttons");
    assert.ok(todaySrc.includes("data-filter-summary"), "today.js must render compact summary bar when filters are active");

    const popSrc = fs.readFileSync(path.join(WEB_JS_DIR, "components", "filter-popover.js"), "utf8");
    assert.match(popSrc, /\[1,\s*"1d"\]/, "filter-popover.js must include 1d activity window option");
  });
});

describe("unit-menu viewport clamping on expand", () => {
  it("re-clamps menu position inside viewport when Push to ARK note box expands", async () => {
    const { clampFixedRect } = await import("../../web/js/components/unit-menu.js");
    // Initial open near bottom-right fits; after note box expands height & width it shifts up/left.
    assert.deepEqual(
      clampFixedRect({ x: 800, y: 500, width: 204, height: 240, viewportWidth: 1024, viewportHeight: 768 }),
      { left: 800, top: 500 },
    );
    assert.deepEqual(
      clampFixedRect({ x: 800, y: 500, width: 270, height: 380, viewportWidth: 1024, viewportHeight: 768 }),
      { left: 746, top: 380 },
    );
    // Oversized height/width clamp to padding origin rather than negative offsets.
    assert.deepEqual(
      clampFixedRect({ x: 50, y: 400, width: 1200, height: 900, viewportWidth: 1024, viewportHeight: 768 }),
      { left: 8, top: 8 },
    );

    const menuSrc = fs.readFileSync(path.join(WEB_JS_DIR, "components", "unit-menu.js"), "utf8");
    const arkSrc = fs.readFileSync(path.join(WEB_JS_DIR, "components", "ark-push.js"), "utf8");
    assert.match(menuSrc, /new ResizeObserver/);
    assert.match(menuSrc, /onLayoutChange:\s*reposition/);
    assert.match(arkSrc, /onLayoutChange\?\.\(\)/);
    assert.match(arkSrc, /preventScroll:\s*true/);
  });
});

describe("button scale & ARK typography alignment", () => {
  it("keeps .btn.primary as a color variant so .btn.primary.sm matches .btn.ghost.sm", () => {
    const css = fs.readFileSync(path.join(REPO_ROOT, "web", "css", "app.css"), "utf8");
    const primaryIdx = css.indexOf(".btn.primary {");
    const smIdx = css.indexOf(".btn.sm {");
    assert.ok(primaryIdx > 0 && smIdx > primaryIdx, ".btn.sm must come after .btn.primary");
    const primaryBlock = css.slice(primaryIdx, css.indexOf("}", primaryIdx) + 1);
    for (const prop of ["height:", "padding:", "font-size:", "font-weight:", "border-radius:"]) {
      assert.ok(!primaryBlock.includes(prop), `.btn.primary must not override ${prop}`);
    }
    assert.match(css, /\.btn\.sm\s*\{[^}]*font-size:\s*var\(--fs-xs\)/);
  });
});

describe("status viewport layout & run log styling", () => {
  it("locks status-page to viewport height and prevents run timestamp wrapping", () => {
    const css = fs.readFileSync(path.join(REPO_ROOT, "web", "css", "views.css"), "utf8");
    const statusSrc = fs.readFileSync(path.join(VIEWS_DIR, "status.js"), "utf8");
    assert.match(css, /\.status-page\s*\{[^}]*height:\s*calc\(100dvh - var\(--topbar\) - var\(--pad-md\) - var\(--pad-lg\)\)/);
    assert.match(css, /\.status-page\s*\{[^}]*overflow:\s*hidden/);
    assert.match(css, /\.run \.t\s*\{[^}]*white-space:\s*nowrap/);
    assert.match(css, /\.run\s*\{[^}]*max-content/);
    assert.match(statusSrc, /status-page/);
    assert.match(statusSrc, /function formatUsd\(/);
  });
});

describe("F-0351 full-pages UX audit regressions", () => {
  it("preserves Gantt sticky headers, mobile live-grid, viewport math, search teach:false, and decimal budget", () => {
    const viewsCss = fs.readFileSync(path.join(REPO_ROOT, "web", "css", "views.css"), "utf8");
    const appCss = fs.readFileSync(path.join(REPO_ROOT, "web", "css", "app.css"), "utf8");
    const searchSrc = fs.readFileSync(path.join(VIEWS_DIR, "search.js"), "utf8");
    const settingsSrc = fs.readFileSync(path.join(VIEWS_DIR, "settings.js"), "utf8");
    const groupsSrc = fs.readFileSync(path.join(VIEWS_DIR, "groups.js"), "utf8");

    assert.match(viewsCss, /\.gantt-chart\s*\{[^}]*overflow:\s*clip/);
    assert.match(viewsCss, /\.gantt-host\s*\{[^}]*flex:\s*1 1 auto/);
    assert.match(viewsCss, /\.gantt-bar\.light-ink\s*\{[^}]*color:\s*#0f172a/);
    assert.match(viewsCss, /\.live-grid\s*\{[^}]*minmax\(min\(360px,\s*100%\),\s*1fr\)/);
    assert.match(viewsCss, /\.chat-page\s*\{[^}]*100dvh - var\(--topbar\) - var\(--pad-md\) - var\(--pad-lg\)/);
    assert.match(viewsCss, /\.search-page\s*\{[^}]*100dvh - var\(--topbar\) - var\(--pad-md\) - var\(--pad-lg\)/);
    assert.match(viewsCss, /\.status-page\s*\{[^}]*100dvh - var\(--topbar\) - var\(--pad-md\) - var\(--pad-lg\)/);
    assert.match(viewsCss, /\.explore-view-frame\s*\{[^}]*100dvh - var\(--topbar\) - var\(--pad-md\) - var\(--pad-lg\)/);
    assert.match(viewsCss, /\.chat-policy-sel\s*\{/);
    assert.match(appCss, /\.grid\.resizable\s*\{\s*grid-template-columns:\s*1fr !important/);
    assert.match(searchSrc, /teach:\s*false/);
    assert.match(settingsSrc, /"ai\.daily_budget_usd":\s*\{[^}]*step:\s*"any"/);
    assert.match(settingsSrc, /chat-policy-sel/);
    assert.ok(groupsSrc.indexOf("const pendingFetches = new Map()") >= 0 || groupsSrc.indexOf("const pendingFetches = new Set()") >= 0);
    assert.ok(groupsSrc.indexOf("pendingFetches") < groupsSrc.indexOf("export async function render("));
  });
});

describe("settings.js @ARK push list, retry, and reload contract (T-1131)", () => {
  const saved = {};
  beforeEach(() => {
    const { doc, FakeNode } = createDomShim();
    saved.document = globalThis.document;
    saved.Node = globalThis.Node;
    saved.localStorage = globalThis.localStorage;
    saved.location = globalThis.location;
    saved.fetch = globalThis.fetch;
    saved.setInterval = globalThis.setInterval;
    saved.clearInterval = globalThis.clearInterval;
    const store = new Map();
    globalThis.document = doc;
    globalThis.Node = FakeNode;
    globalThis.localStorage = {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
      clear: () => store.clear(),
    };
    globalThis.location = { origin: "http://localhost:8765", search: "", pathname: "/", href: "http://localhost:8765/" };
    globalThis.setInterval = () => 1;
    globalThis.clearInterval = () => {};
  });
  afterEach(() => {
    globalThis.document = saved.document;
    globalThis.Node = saved.Node;
    globalThis.localStorage = saved.localStorage;
    globalThis.location = saved.location;
    globalThis.fetch = saved.fetch;
    globalThis.setInterval = saved.setInterval;
    globalThis.clearInterval = saved.clearInterval;
  });

  it("renders pushed/failed/retry/ignored rows, retries exact IDs, and reloads list", async () => {
    const mod = await import("../../web/js/views/settings.js");
    const container = document.createElement("main");
    const ac = new AbortController();
    const rows = [
      { id: 10, source: "lark", channel_name: "Ops", sender_name: "Alice", status: "pushed", ark_status: "filed", title: "Row Pushed", text: "done", web_url: "https://ark.example/10" },
      { id: 11, source: "lark", channel_name: "Ops", sender_name: "Alice", status: "failed", title: "Row Failed", text: "boom", error: "INBOX_RATE_LIMITED" },
      { id: 12, source: "lark", channel_name: "Ops", sender_name: "Alice", status: "retry", title: "Row Retry", text: "later", error: "INBOX_TOKEN_INVALID" },
      { id: 13, source: "lark", channel_name: "Ops", sender_name: "Bob", status: "ignored", title: "Row Ignored", text: "skip" },
    ];
    let listCalls = 0;
    const retriedIds = [];
    try {
      await mod.render(container, {
        api: async (url, body) => {
          if (url === "/api/ark/retry") {
            retriedIds.push(body?.id);
            const target = rows.find((r) => r.id === body?.id);
            if (target) {
              target.status = "queued";
              target.error = "";
            }
            return { ok: true };
          }
          if (url === "/api/settings") {
            return {
              values: { "me.names": ["Alice"], "apps.today_scope": "mine", "hub.backup.enabled": true, "hub.backup.interval_days": 7 },
              restart_needed_for: ["hub.poll_minutes"],
              ark_token: { set: true, last4: "9876" },
            };
          }
          if (url.startsWith("/api/channels?days=30")) return [];
          if (url === "/api/schedules") return [];
          if (url === "/api/backups") return { enabled: true, copies: 0, directory: "/tmp/b", running: false, queued: false };
          if (url === "/api/agent-tasks") return [];
          if (url.startsWith("/api/ark/pushes")) {
            listCalls += 1;
            return { configured: true, pushes: rows.map((r) => ({ ...r })) };
          }
          if (url.startsWith("/api/people")) return { vips: [], watchers: [], people: [] };
          return {};
        },
        theme: {
          getTheme: () => "light",
          setTheme: () => {},
          getPreset: () => "linear-precision",
          setPreset: () => {},
          getDensity: () => "default",
          setDensity: () => {},
          PRESETS: [{ id: "linear-precision", label: "Linear", desc: "Crisp" }],
          DENSITIES: ["default"],
        },
        signal: ac.signal,
      });

      const arkSection = container.querySelectorAll("details").find((d) => d.textContent.includes("Recent @ARK messages"));
      assert.ok(arkSection, "expected ARK settings section");
      const getItems = () => arkSection.querySelectorAll(".it");
      const getRetryBtns = () => getItems().flatMap((it) => it.querySelectorAll("button").filter((b) => b.textContent === "Retry"));
      const listText = () => getItems().map((n) => n.textContent).join("\n");

      assert.equal(listCalls, 1);
      assert.equal(getItems().length, 4);
      assert.match(listText(), /Row Pushed/);
      assert.match(listText(), /Row Failed/);
      assert.match(listText(), /Row Retry/);
      assert.match(listText(), /Row Ignored/);
      assert.equal(getRetryBtns().length, 3, "Retry button must appear only on failed, retry, and ignored rows");

      // Click Retry sequentially on failed(11), retry(12), ignored(13).
      for (const [idx, expectedId] of [[0, 11], [1, 12], [2, 13]]) {
        const btn = getRetryBtns()[0];
        assert.ok(btn, `expected retry button for id=${expectedId}`);
        await btn.onclick({ currentTarget: btn });
        assert.deepEqual(retriedIds[idx], expectedId);
        assert.equal(listCalls, 2 + idx);
        assert.equal(getRetryBtns().length, 2 - idx);
      }
      assert.deepEqual(retriedIds, [11, 12, 13]);

      // Click manual Refresh button and verify reload picks up newly appended row.
      rows.unshift({ id: 14, source: "lark", channel_name: "Ops", sender_name: "Alice", status: "pushed", ark_status: "pending", title: "Row Reloaded", text: "new" });
      const refreshBtn = arkSection.querySelectorAll("button").find((b) => b.textContent === "Refresh");
      assert.ok(refreshBtn, "expected Refresh button in ARK section");
      await refreshBtn.onclick({ currentTarget: refreshBtn });
      assert.equal(listCalls, 5);
      assert.equal(getItems().length, 5);
      assert.match(listText(), /Row Reloaded/);
    } finally {
      ac.abort();
    }
  });
});
