// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// Safe DOM-only Markdown renderer (Marked 18 + KaTeX 0.19 MathML + citations + Mermaid + sandboxed HTML).

import { openUnit, previewLink } from "./components/float-card.js";
import { copyText, el, svgNode } from "./dom-core.js";
import { _t } from "./i18n.js";

let markedLib = globalThis.marked || null;
let katexLib = globalThis.katex || null;
let markdownInstance = null;
let tagNavigator = null;

export function configureMarkdownLibs({ marked, katex } = {}) {
  if (marked) {
    markedLib = marked;
    markdownInstance = null;
  }
  if (katex) katexLib = katex;
}

export function setTagNavigator(fn) {
  tagNavigator = typeof fn === "function" ? fn : null;
}

export function mathToken(src, block) {
  const pattern = block
    ? /^ {0,3}(?:\$\$([\s\S]+?)\$\$|\\\[([\s\S]+?)\\\])(?:[ \t]*\n|[ \t]*$)/
    : /^(?:\$\$([\s\S]+?)\$\$|\\\[([\s\S]+?)\\\]|\\\(([\s\S]+?)\\\)|\$(?!\s)((?:\\[^\n]|[^$\n\\])+?)(?<!\s)\$(?!\d))/;
  const m = pattern.exec(src);
  if (!m) return undefined;
  return {
    type: "math",
    raw: m[0],
    text: m.slice(1).find((part) => part !== undefined),
    display: block || m[1] !== undefined || m[2] !== undefined,
  };
}

function getMarkdown() {
  if (markdownInstance) return markdownInstance;
  const lib = markedLib || globalThis.marked;
  if (!lib?.Marked) return null;
  markdownInstance = new lib.Marked({
    gfm: true,
    breaks: true,
    tokenizer: {
      url(src) {
        const token = lib.Tokenizer.prototype.url.call(this, src);
        if (!token || !/^(?:https?:\/\/|www\.)/i.test(token.raw)) return token;
        // Stop bare URLs at CJK punctuation while keeping explicit Markdown links intact.
        const end = token.raw.search(/[\u3000-\u303f\uff00-\uffef\u2018-\u201f]/);
        if (end < 0) return token;
        const raw = token.raw.slice(0, end);
        return {
          ...token,
          raw,
          text: raw,
          href: /^www\./i.test(raw) ? `http://${raw}` : raw,
          tokens: [{ type: "text", raw, text: raw }],
        };
      },
    },
    extensions: [
      {
        name: "citation",
        level: "inline",
        start: (src) => src.indexOf("[["),
        tokenizer(src) {
          const m = /^\[\[([ugp]):([^\]\n]+)\]\]/.exec(src);
          if (m) return { type: "citation", raw: m[0], kind: m[1], value: m[2] };
          return undefined;
        },
      },
      {
        name: "math",
        level: "block",
        start: (src) => src.search(/^ {0,3}(?:\$\$|\\\[)/m),
        tokenizer: (src) => mathToken(src, true),
      },
      {
        name: "math",
        level: "inline",
        start: (src) => src.search(/\$|\\[([]/),
        tokenizer: (src) => mathToken(src, false),
      },
    ],
  });
  return markdownInstance;
}

export function refChip(kind, val, label) {
  if (kind === "u") {
    if (!/^\d+$/.test(String(val))) return document.createTextNode(`[[u:${val}]]`);
    const id = Number(val);
    return el("button", {
      type: "button",
      class: "chip ref",
      title: _t("Open unit {id}", { id }),
      onclick: (e) => {
        e.stopPropagation();
        const rect = e.currentTarget.getBoundingClientRect();
        openUnit(id, { x: rect.left, y: rect.bottom });
      },
    }, label || `▸ unit ${id}`);
  }
  if (kind === "g") {
    return el("span", {
      class: "chip ref",
      title: _t("Show this group"),
      onclick: () => tagNavigator?.(`channel:${val}`),
    }, `👥 ${val}`);
  }
  return el("span", {
    class: "chip ref",
    title: _t("Show this person"),
    onclick: () => tagNavigator?.(`person:${val}`),
  }, `@ ${val}`);
}

export function renderMath(text, display = false) {
  const node = el("span", { class: `md-math${display ? " display" : ""}` });
  const katex = katexLib || globalThis.katex;
  try {
    if (!katex?.render) throw new Error("katex unavailable");
    katex.render(text, node, {
      displayMode: display,
      output: "mathml",
      throwOnError: true,
      trust: false,
      strict: "ignore",
      maxExpand: 1000,
      maxSize: 20,
    });
  } catch {
    node.appendChild(el("code", { class: "math-error" }, String(text)));
  }
  return node;
}

export function renderMermaid(code) {
  const box = el("div", { class: "md-mermaid" });
  const raw = String(code || "").split("\n");
  const direction = ((raw[0] || "").match(/(?:graph|flowchart)\s+(LR|RL|TB|TD|BT)/i) || [])[1] || "TD";
  const nodes = new Map();
  const edges = [];

  const shapeFor = (tok) => (tok === "(" ? "round" : tok === "{" ? "diamond" : "rect");
  const addNode = (id, label, shape) => {
    if (!id) return;
    if (!nodes.has(id)) nodes.set(id, { id, label: label || id, shape: shape || "rect" });
    else if (label) nodes.get(id).label = label;
  };
  const nodeToken = "([A-Za-z0-9_:-]+)(?:\\s*([\\[\\(\\{])([^\\]\\)\\}]+)[\\]\\)\\}])?";
  const edgeRe = new RegExp(`^${nodeToken}\\s*(?:-->|-.->|==>)(?:\\|([^|]*)\\|)?\\s*${nodeToken}`);
  const defRe = new RegExp(`^${nodeToken}$`);

  for (const source of raw.slice(1)) {
    const line = source.replace(/%%.*$/, "").trim();
    if (!line) continue;
    const edge = line.match(edgeRe);
    if (edge) {
      addNode(edge[1], edge[3], shapeFor(edge[2]));
      addNode(edge[5], edge[7], shapeFor(edge[6]));
      edges.push({ from: edge[1], to: edge[5], label: edge[4] || "" });
      continue;
    }
    const def = line.match(defRe);
    if (def) addNode(def[1], def[3], shapeFor(def[2]));
  }

  if (!nodes.size || !edges.length) {
    box.appendChild(el("div", { class: "mermaid-fallback" }, String(code || "")));
    return box;
  }

  const ids = [...nodes.keys()];
  const incoming = new Map(ids.map((id) => [id, 0]));
  const next = new Map(ids.map((id) => [id, []]));
  for (const e of edges) {
    incoming.set(e.to, incoming.get(e.to) + 1);
    next.get(e.from).push(e.to);
  }
  const level = new Map();
  const queue = ids.filter((id) => !incoming.get(id));
  queue.forEach((id) => level.set(id, 0));
  for (let i = 0; i < queue.length; i++) {
    for (const to of next.get(queue[i])) {
      level.set(to, Math.max(level.get(to) || 0, (level.get(queue[i]) || 0) + 1));
      if (!queue.includes(to)) queue.push(to);
    }
  }
  ids.forEach((id) => {
    if (!level.has(id)) level.set(id, 0);
  });

  const buckets = {};
  ids.forEach((id) => (buckets[level.get(id)] ||= []).push(id));
  const horizontal = direction === "LR" || direction === "RL";
  const gapX = horizontal ? 190 : 180;
  const gapY = horizontal ? 78 : 120;
  const positions = new Map();
  let maxCross = 1;
  for (const [lev, bucket] of Object.entries(buckets)) {
    maxCross = Math.max(maxCross, bucket.length);
    bucket.forEach((id, idx) => {
      positions.set(
        id,
        horizontal ? { x: Number(lev) * gapX + 90, y: idx * gapY + 42 } : { x: idx * gapX + 90, y: Number(lev) * gapY + 42 },
      );
    });
  }
  const maxLev = Math.max(...Object.keys(buckets).map(Number));
  const width = horizontal ? (maxLev + 1) * gapX : maxCross * gapX;
  const height = horizontal ? maxCross * gapY : (maxLev + 1) * gapY;

  const svg = svgNode("svg", {
    viewBox: `0 0 ${Math.max(width, 320)} ${Math.max(height, 100)}`,
    role: "img",
    "aria-label": _t("Mermaid diagram"),
  });
  const defs = svgNode("defs");
  const marker = svgNode("marker", {
    id: "md-arrow",
    markerWidth: 8,
    markerHeight: 8,
    refX: 7,
    refY: 3,
    orient: "auto",
    markerUnits: "strokeWidth",
  });
  marker.appendChild(svgNode("path", { d: "M0,0 L0,6 L7,3 z", fill: "currentColor" }));
  defs.appendChild(marker);
  svg.appendChild(defs);

  for (const e of edges) {
    const a = positions.get(e.from);
    const b = positions.get(e.to);
    svg.appendChild(svgNode("line", {
      x1: a.x,
      y1: a.y,
      x2: b.x,
      y2: b.y,
      stroke: "currentColor",
      "stroke-opacity": ".55",
      "marker-end": "url(#md-arrow)",
    }));
    if (e.label) {
      svg.appendChild(svgNode("text", {
        x: (a.x + b.x) / 2,
        y: (a.y + b.y) / 2 - 5,
        "text-anchor": "middle",
        fill: "currentColor",
        "font-size": "11",
      }, e.label));
    }
  }

  for (const node of nodes.values()) {
    const p = positions.get(node.id);
    const w = Math.max(86, Math.min(170, node.label.length * 8 + 22));
    const h = 32;
    const group = svgNode("g");
    if (node.shape === "diamond") {
      group.appendChild(svgNode("polygon", {
        points: `${p.x},${p.y - h / 2} ${p.x + w / 2},${p.y} ${p.x},${p.y + h / 2} ${p.x - w / 2},${p.y}`,
        fill: "var(--chip-bg)",
        stroke: "currentColor",
        "stroke-opacity": ".7",
      }));
    } else {
      group.appendChild(svgNode("rect", {
        x: p.x - w / 2,
        y: p.y - h / 2,
        width: w,
        height: h,
        rx: node.shape === "round" ? 16 : 5,
        fill: "var(--chip-bg)",
        stroke: "currentColor",
        "stroke-opacity": ".7",
      }));
    }
    group.appendChild(svgNode("text", {
      x: p.x,
      y: p.y + 4,
      "text-anchor": "middle",
      fill: "currentColor",
      "font-size": "12",
    }, node.label.slice(0, 28)));
    svg.appendChild(group);
  }

  box.appendChild(svg);
  box.appendChild(el("details", { style: "margin-top:6px" }, el("summary", { class: "status" }, "source"), el("pre", {}, el("code", {}, String(code || "")))));
  return box;
}

export function renderCodeFence(lang, code) {
  const normalized = String(lang || "").toLowerCase();
  const str = String(code ?? "");
  const copyBtn = el("button", {
    type: "button",
    class: "b code-copy",
    onclick: (e) => copyText(str, e.currentTarget, { ok: _t("✓ copied"), fail: _t("Copy failed") }),
  }, "copy");
  const pre = el("pre", {}, copyBtn, el("code", {}, str));
  if (normalized === "mermaid") return renderMermaid(str);
  if (normalized !== "html" && normalized !== "htm" && normalized !== "svg") return pre;
  const frame = el("iframe", { title: _t("HTML preview"), sandbox: "" });
  frame.srcdoc = str;
  const source = el("details", {}, el("summary", { class: "status" }, "source"), pre);
  return el(
    "div",
    { class: "md-html" },
    el("div", { class: "md-html-bar" }, el("span", {}, _t("HTML preview")), el("span", { class: "status" }, _t("sandboxed"))),
    frame,
    source,
  );
}

export function markdownNodes(tokens) {
  const frag = document.createDocumentFragment();
  for (const tok of tokens || []) {
    const kids = () => markdownNodes(tok.tokens || []);
    switch (tok.type) {
      case "space":
        break;
      case "citation":
        frag.appendChild(refChip(tok.kind, tok.value));
        break;
      case "math":
        frag.appendChild(renderMath(tok.text, tok.display));
        break;
      case "code":
        frag.appendChild(renderCodeFence((tok.lang || "").split(/\s/)[0], tok.text));
        break;
      case "codespan":
        frag.appendChild(el("code", {}, tok.text));
        break;
      case "strong":
        frag.appendChild(el("b", {}, kids()));
        break;
      case "em":
        frag.appendChild(el("i", {}, kids()));
        break;
      case "del":
        frag.appendChild(el("del", {}, kids()));
        break;
      case "br":
        frag.appendChild(el("br"));
        break;
      case "hr":
        frag.appendChild(el("hr"));
        break;
      case "heading":
        frag.appendChild(el(tok.depth <= 2 ? "h4" : "h5", {}, kids()));
        break;
      case "paragraph":
        frag.appendChild(el("p", {}, kids()));
        break;
      case "blockquote":
        frag.appendChild(el("blockquote", {}, kids()));
        break;
      case "link":
        frag.appendChild(previewLink(tok.href, tok.text));
        break;
      case "image":
        frag.appendChild(previewLink(tok.href, tok.text || tok.href));
        break;
      case "list": {
        const list = el(tok.ordered ? "ol" : "ul", tok.ordered ? { start: tok.start } : {});
        for (const item of tok.items || []) {
          const check = item.task ? el("input", { type: "checkbox", disabled: true, checked: !!item.checked }) : null;
          list.appendChild(el("li", {}, check, markdownNodes(item.tokens)));
        }
        frag.appendChild(list);
        break;
      }
      case "table": {
        const makeRow = (cells, tag) => el(
          "tr",
          {},
          cells.map((cell, idx) => el(tag, { style: `text-align:${tok.align?.[idx] || "left"}` }, markdownNodes(cell.tokens))),
        );
        frag.appendChild(
          el(
            "div",
            { class: "md-table-wrap" },
            el(
              "table",
              { class: "md-table" },
              el("thead", {}, makeRow(tok.header || [], "th")),
              el("tbody", {}, (tok.rows || []).map((cells) => makeRow(cells, "td"))),
            ),
          ),
        );
        break;
      }
      case "html":
        // Raw HTML is strictly escaped as literal text.
        frag.appendChild(document.createTextNode(tok.raw || tok.text || ""));
        break;
      default:
        frag.appendChild(tok.tokens ? kids() : document.createTextNode(tok.text || tok.raw || ""));
        break;
    }
  }
  return frag;
}

export function mdInline(text) {
  const md = getMarkdown();
  const str = String(text ?? "");
  if (!md) return document.createTextNode(str);
  const parsed = md.lexer(str);
  return markdownNodes(parsed[0]?.tokens || [{ type: "text", text: str }]);
}

export function renderMarkdown(source) {
  const md = getMarkdown();
  const str = String(source ?? "");
  if (!md) return el("div", { class: "md" }, str);
  return el("div", { class: "md" }, markdownNodes(md.lexer(str)));
}
