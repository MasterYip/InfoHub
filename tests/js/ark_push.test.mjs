// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT

import assert from "node:assert/strict";
import { afterEach, beforeEach, describe, it } from "node:test";

function installDomAndLocation() {
  class MiniNode {
    constructor(tag = "") {
      this.nodeType = 1;
      this.tagName = String(tag).toUpperCase();
      this.children = [];
      this.attributes = new Map();
      this.style = {};
      this.disabled = false;
      this.hidden = false;
      this._text = "";
      this.listeners = new Map();
    }
    set textContent(v) {
      this._text = String(v ?? "");
      this.children = [];
    }
    get textContent() {
      if (this.children.length === 0) return this._text;
      return this.children.map((c) => (typeof c === "string" ? c : c.textContent)).join("");
    }
    setAttribute(k, v) {
      this.attributes.set(k, String(v));
    }
    getAttribute(k) {
      return this.attributes.has(k) ? this.attributes.get(k) : null;
    }
    appendChild(node) {
      if (node !== null && node !== undefined && node !== false) this.children.push(node);
      return node;
    }
    append(...nodes) {
      for (const n of nodes) this.appendChild(n);
    }
    replaceChildren(...nodes) {
      this.children = [];
      this._text = "";
      this.append(...nodes);
    }
    addEventListener(type, fn) {
      const list = this.listeners.get(type) || [];
      list.push(fn);
      this.listeners.set(type, list);
    }
    async click() {
      if (typeof this.onclick === "function") await this.onclick({});
      for (const fn of this.listeners.get("click") || []) await fn({});
    }
  }

  const prev = {
    document: globalThis.document,
    location: globalThis.location,
    fetch: globalThis.fetch,
    localStorage: globalThis.localStorage,
  };
  const storage = new Map();
  globalThis.localStorage = {
    getItem: (k) => (storage.has(k) ? storage.get(k) : null),
    setItem: (k, v) => storage.set(k, String(v)),
    removeItem: (k) => storage.delete(k),
    clear: () => storage.clear(),
  };
  globalThis.document = {
    createElement: (tag) => new MiniNode(tag),
    createTextNode: (text) => ({ textContent: String(text) }),
    createDocumentFragment: () => new MiniNode("#fragment"),
    querySelector: () => null,
    getElementById: () => null,
  };
  globalThis.location = {
    pathname: "/",
    search: "",
    hash: "",
    href: "http://127.0.0.1:8765/",
  };
  return () => {
    globalThis.document = prev.document;
    globalThis.location = prev.location;
    globalThis.fetch = prev.fetch;
    globalThis.localStorage = prev.localStorage;
  };
}

describe("ARK frontend contract (Batch 1)", () => {
  let restore;

  beforeEach(() => {
    restore = installDomAndLocation();
  });

  afterEach(() => {
    restore();
  });

  it("arkState refresh updates status in-place from {ok, push, title} response", async () => {
    let seenUrl = "";
    let seenBody = "";
    globalThis.fetch = async (url, init) => {
      seenUrl = url;
      seenBody = init?.body || "";
      return {
        status: 200,
        headers: { get: (k) => (k.toLowerCase() === "content-type" ? "application/json" : "") },
        json: async () => ({
          ok: true,
          push: { status: "pushed", ark_status: "filed", web_url: "https://ark.example/items/1" },
          title: "Filed title",
        }),
      };
    };

    const { arkState } = await import("../../web/js/components/ark-push.js");
    const unit = {
      id: 42,
      ark: { status: "pushed", ark_status: "pending", web_url: "https://ark.example/items/1" },
    };
    const chip = arkState(unit);
    assert.ok(chip, "arkState must render chip for pushed unit");
    const refreshBtn = chip.children.find((c) => c?.tagName === "BUTTON");
    assert.ok(refreshBtn, "arkState must include refresh button");
    await refreshBtn.click();

    assert.equal(seenUrl, "/api/ark/status");
    assert.deepEqual(JSON.parse(seenBody), { unit_id: 42 });
    assert.equal(unit.ark.ark_status, "filed");
    assert.equal(refreshBtn.disabled, false);
    const label = chip.children[1];
    assert.match(label.textContent, /filed/i);
  });

  it("api() returns JSON error on HTTP 502 INBOX_TOKEN_INVALID without redirecting to /login", async () => {
    globalThis.fetch = async () => ({
      status: 502,
      headers: { get: (k) => (k.toLowerCase() === "content-type" ? "application/json" : "") },
      json: async () => ({
        error: "ARK rejected the Inbox push token.",
        code: "INBOX_TOKEN_INVALID",
        retry_after: 5,
      }),
    });

    const { api } = await import("../../web/js/api.js");
    const res = await api("/api/ark/test", {});
    assert.equal(res.code, "INBOX_TOKEN_INVALID");
    assert.equal(res.retry_after, 5);
    assert.equal(globalThis.location.href, "http://127.0.0.1:8765/");
  });

  it("api() still redirects to /login on real HTTP 401 session expiry", async () => {
    globalThis.fetch = async () => ({
      status: 401,
      headers: { get: () => "application/json" },
      json: async () => ({ error: "unauthorized" }),
    });

    const { api } = await import("../../web/js/api.js");
    await assert.rejects(() => api("/api/ark/status", { unit_id: 1 }), /login required/);
    assert.match(globalThis.location.href, /\/login\?next=/);
  });
});
