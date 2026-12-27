// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
import assert from "node:assert/strict";
import { beforeEach, describe, it } from "node:test";

function installMiniDom() {
  class MiniNode {
    constructor(nodeType) {
      this.nodeType = nodeType;
      this.parentNode = null;
      this.childNodes = [];
    }
    appendChild(child) {
      child.parentNode = this;
      this.childNodes.push(child);
      return child;
    }
    append(...kids) {
      for (const k of kids) {
        if (typeof k === "string") this.appendChild(new MiniText(k));
        else this.appendChild(k);
      }
    }
    get textContent() {
      return this.childNodes.map((c) => c.textContent).join("");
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
  class MiniElement extends MiniNode {
    constructor(tag, ns = null) {
      super(1);
      this.tagName = tag.toUpperCase();
      this.namespaceURI = ns;
      this.attrs = {};
      this.style = {};
      this.dataset = {};
      this.className = "";
    }
    setAttribute(k, v) {
      this.attrs[k] = String(v);
    }
    getAttribute(k) {
      return this.attrs[k] ?? null;
    }
  }
  const store = new Map();
  globalThis.Node = MiniNode;
  globalThis.document = {
    createElement: (tag) => new MiniElement(tag),
    createElementNS: (ns, tag) => new MiniElement(tag, ns),
    createTextNode: (text) => new MiniText(text),
    getElementById: () => null,
  };
  globalThis.localStorage = {
    getItem: (k) => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => store.set(k, String(v)),
    removeItem: (k) => store.delete(k),
    clear: () => store.clear(),
  };
  return store;
}

const storage = installMiniDom();
const dom = await import("../../web/js/dom-core.js");

describe("dom-core", () => {
  beforeEach(() => storage.clear());

  it("creates safe elements without parsing HTML strings", () => {
    const payload = '<img src=x onerror="alert(1)">';
    const node = dom.el("div", { class: "card", "data-id": 7, onclick: () => {} }, [payload, null, false, dom.h("span", {}, "ok")]);
    assert.equal(node.tagName, "DIV");
    assert.equal(node.className, "card");
    assert.equal(node.getAttribute("data-id"), "7");
    assert.equal(node.childNodes.length, 2);
    assert.equal(node.childNodes[0].nodeType, 3);
    assert.equal(node.childNodes[0].textContent, payload);
    assert.equal(node.childNodes[1].tagName, "SPAN");
    assert.equal(node.childNodes[1].textContent, "ok");
    assert.equal(typeof node.onclick, "function");
  });

  it("handles boolean attributes, dataset, and style objects", () => {
    const input = dom.el("input", { type: "checkbox", checked: true, disabled: false, dataset: { panelId: "today:todo" }, style: { width: "20px" } });
    assert.equal(input.checked, true);
    assert.equal(input.disabled, undefined);
    assert.equal(input.dataset.panelId, "today:todo");
    assert.equal(input.style.width, "20px");
  });

  it("validates safe links and http URLs", () => {
    assert.equal(dom.safeLink("https://example.com/a"), "https://example.com/a");
    assert.equal(dom.safeLink("lark://open/123"), "lark://open/123");
    assert.equal(dom.safeLink("feishu://msg/1"), "feishu://msg/1");
    assert.equal(dom.safeLink("javascript:alert(1)"), null);
    assert.equal(dom.safeLink("data:text/html,<script>"), null);
    assert.equal(dom.isHttpUrl("https://example.com"), true);
    assert.equal(dom.isHttpUrl("https://user:pass@example.com"), false);
    assert.equal(dom.isHttpUrl("javascript:void(0)"), false);
  });

  it("maps source labels and kind colors", () => {
    assert.equal(dom.srcCode("slack:team"), "SL");
    assert.equal(dom.srcCode("lark"), "LK");
    assert.equal(dom.srcCode("custom"), "CU");
    assert.equal(dom.kColor("todo"), "#ef4444");
    assert.equal(dom.kColor("unknown"), "#94a3b8");
  });

  it("builds SVG elements in the SVG namespace", () => {
    const icon = dom.iconSvg(["M0 0h24v24", ["circle", { cx: 12, cy: 12, r: 4 }]], "icon sm");
    assert.equal(icon.namespaceURI, "http://www.w3.org/2000/svg");
    assert.equal(icon.childNodes.length, 2);
    assert.equal(icon.childNodes[1].getAttribute("cx"), "12");
  });

  it("reads and writes JSON preferences safely", () => {
    dom.writePref("k1", { a: 1, b: true });
    assert.deepEqual(dom.readPref("k1", {}), { a: 1, b: true });
    storage.set("broken", "{not-json");
    assert.deepEqual(dom.readPref("broken", { ok: false }), { ok: false });
    assert.equal(dom.readRawPref("missing", "fallback"), "fallback");
  });
});
