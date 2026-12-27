// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { describe, it } from "node:test";

const require = createRequire(import.meta.url);
const markedLib = require("../../web/vendor/marked.umd.js");
const katexLib = require("../../web/vendor/katex.min.js");

function installMiniDom() {
  class MiniNode {
    constructor(nodeType) {
      this.nodeType = nodeType;
      this.childNodes = [];
    }
    appendChild(child) {
      this.childNodes.push(child);
      return child;
    }
    append(...kids) {
      for (const k of kids) {
        if (k == null || k === false) continue;
        this.appendChild(typeof k === "string" ? new MiniText(k) : k);
      }
    }
    get textContent() {
      return this.childNodes.map((c) => c.textContent).join("");
    }
    set textContent(val) {
      this.childNodes = val ? [new MiniText(String(val))] : [];
    }
  }
  class MiniText extends MiniNode {
    constructor(text) {
      super(3);
      this.data = text;
    }
    get textContent() {
      return this.data;
    }
  }
  class MiniFrag extends MiniNode {
    constructor() {
      super(11);
    }
  }
  class MiniElement extends MiniNode {
    constructor(tag, ns = null) {
      super(1);
      this.tagName = tag.toUpperCase();
      this.namespaceURI = ns;
      this.attrs = {};
      this.style = {};
      this.className = "";
    }
    setAttribute(k, v) {
      this.attrs[k] = String(v);
    }
    getAttribute(k) {
      return this.attrs[k] ?? null;
    }
    set innerHTML(val) {
      // KaTeX MathML output writes into the math span; store as marker text in unit test stub.
      this.rawMathMarkup = String(val);
      this.childNodes = [new MiniText(String(val))];
    }
    get innerHTML() {
      return this.rawMathMarkup || "";
    }
  }
  globalThis.Node = MiniNode;
  globalThis.document = {
    documentElement: { lang: "en", clientWidth: 1024, clientHeight: 768 },
    createElement: (tag) => new MiniElement(tag),
    createElementNS: (ns, tag) => new MiniElement(tag, ns),
    createTextNode: (text) => new MiniText(text),
    createDocumentFragment: () => new MiniFrag(),
    querySelectorAll: () => [],
    addEventListener: () => {},
  };
  globalThis.location = { href: "http://localhost:8765/", origin: "http://localhost:8765" };
}

function walk(node, visit) {
  visit(node);
  for (const child of node.childNodes || []) walk(child, visit);
}

installMiniDom();
const md = await import("../../web/js/markdown.js");
md.configureMarkdownLibs({ marked: markedLib, katex: katexLib });

describe("markdown", () => {
  it("renders [[u:]], [[g:]], and [[p:]] citations as safe chips", () => {
    const tagged = [];
    md.setTagNavigator((tag) => tagged.push(tag));
    const root = md.renderMarkdown("See [[u:42]], [[u:bad]], [[g:Robotics]], and [[p:Alice]].");
    const buttons = [];
    const spans = [];
    walk(root, (n) => {
      if (n.tagName === "BUTTON" && n.className === "chip ref") buttons.push(n);
      if (n.tagName === "SPAN" && n.className === "chip ref") spans.push(n);
    });
    assert.equal(buttons.length, 1);
    assert.equal(buttons[0].textContent, "▸ unit 42");
    assert.ok(root.textContent.includes("[[u:bad]]"));
    assert.equal(spans.length, 2);
    spans[0].onclick();
    spans[1].onclick();
    assert.deepEqual(tagged, ["channel:Robotics", "person:Alice"]);
  });

  it("renders valid KaTeX MathML and falls back cleanly on invalid LaTeX", () => {
    const ok = md.renderMath("E = mc^2", false);
    assert.equal(ok.className, "md-math");
    const mathNodes = [];
    walk(ok, (n) => {
      if (n.tagName === "MATH") mathNodes.push(n);
    });
    assert.ok(mathNodes.length > 0 || ok.textContent.includes("E"), `expected MathML output, got: ${JSON.stringify(ok)}`);
    assert.ok(mathNodes.length > 0, "expected <math> element in KaTeX output");
    assert.equal(ok.childNodes[0].className === "math-error", false);

    const bad = md.renderMath("\\nonexistentcommand{", true);
    assert.equal(bad.className, "md-math display");
    const errNode = bad.childNodes[0];
    assert.equal(errNode.tagName, "CODE");
    assert.equal(errNode.className, "math-error");
    assert.equal(errNode.textContent, "\\nonexistentcommand{");
  });

  it("stops bare URLs at CJK punctuation", () => {
    const root = md.renderMarkdown("查看 https://example.com/path?a=1，然后继续。");
    const links = [];
    walk(root, (n) => {
      if (n.tagName === "A") links.push(n);
    });
    assert.equal(links.length, 1);
    assert.equal(links[0].getAttribute("href"), "https://example.com/path?a=1");
  });

  it("escapes raw HTML instead of executing or parsing tags (XSS safety)", () => {
    const root = md.renderMarkdown('<script>alert(1)</script>\n\n<img src=x onerror="alert(2)">');
    const badTags = [];
    walk(root, (n) => {
      if (n.tagName === "SCRIPT" || n.tagName === "IMG") badTags.push(n.tagName);
    });
    assert.deepEqual(badTags, []);
    assert.ok(root.textContent.includes("<script>alert(1)</script>"));
    assert.ok(root.textContent.includes('<img src=x onerror="alert(2)">'));
  });

  it("sandboxes html and svg code fences without allow-scripts", () => {
    const node = md.renderCodeFence("html", "<p>hello</p>");
    const frames = [];
    walk(node, (n) => {
      if (n.tagName === "IFRAME") frames.push(n);
    });
    assert.equal(frames.length, 1);
    assert.equal(frames[0].getAttribute("sandbox"), "");
    assert.equal(frames[0].srcdoc, "<p>hello</p>");
  });

  it("renders simple Mermaid flowcharts as SVG and falls back when empty", () => {
    const svgBox = md.renderMermaid("graph LR\nA[Start] --> B{Check}");
    const svgs = [];
    walk(svgBox, (n) => {
      if (n.tagName === "SVG") svgs.push(n);
    });
    assert.equal(svgs.length, 1);
    assert.equal(svgs[0].namespaceURI, "http://www.w3.org/2000/svg");

    const fallback = md.renderMermaid("not a valid diagram");
    assert.ok(fallback.childNodes[0].className.includes("mermaid-fallback"));
  });

  it("renders copy button on standard code fences", () => {
    const pre = md.renderCodeFence("js", "console.log(1);");
    assert.equal(pre.tagName, "PRE");
    const copyBtns = [];
    walk(pre, (n) => {
      if (n.tagName === "BUTTON" && n.className.includes("code-copy")) copyBtns.push(n);
    });
    assert.equal(copyBtns.length, 1);
  });
});
