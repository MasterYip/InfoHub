// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
import assert from "node:assert/strict";
import { beforeEach, describe, it } from "node:test";

const store = new Map();
globalThis.localStorage = {
  getItem: (k) => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => store.set(k, String(v)),
  removeItem: (k) => store.delete(k),
  clear: () => store.clear(),
};
Object.defineProperty(globalThis, "navigator", {
  value: { language: "zh-CN" },
  configurable: true,
});
globalThis.document = { documentElement: { lang: "en" } };

const i18n = await import("../../web/js/i18n.js");

describe("i18n", () => {
  beforeEach(() => {
    store.clear();
  });

  it("detects browser language on first visit", () => {
    assert.equal(i18n.getLang(), "zh");
    assert.equal(i18n.LOCALE(), "zh-CN");
  });

  it("translates keys and interpolates placeholders in zh and en", () => {
    i18n.setLang("zh", { root: null });
    assert.equal(i18n._t("Today"), "今日");
    assert.equal(i18n._t("Showing {shown} / matching {total}", { shown: 12, total: 48 }), "已显示 12 / 匹配 48");
    assert.equal(i18n._t("Untranslated key {x}", { x: 3 }), "Untranslated key 3");
    assert.equal(store.get("lang"), "zh");

    i18n.setLang("en", { root: null });
    assert.equal(i18n._t("Today"), "Today");
    assert.equal(i18n._t("Showing {shown} / matching {total}", { shown: 5, total: 9 }), "Showing 5 / matching 9");
    assert.equal(i18n.LOCALE(), "en-US");
    assert.equal(store.get("lang"), "en");
  });

  it("translates kinds, saved views, words, and ARK statuses", () => {
    i18n.setLang("zh", { root: null });
    assert.equal(i18n.kindName("todo"), "待办");
    assert.equal(i18n.kindName("unknown-kind"), "unknown-kind");
    assert.equal(i18n.wordName("watch"), "关注");
    assert.equal(i18n.arkWord("pushed"), "已推送");
    assert.equal(i18n.viewName({ name: "Deadlines", name_zh: "我的截止" }), "我的截止");
    assert.equal(i18n.viewName({ name: "Homework" }), "作业");
    assert.equal(i18n.arkError("Set the ARK server URL and Inbox push token in Settings > ARK first."), "请先在“设置 > ARK”中填写 ARK 服务器地址和 Inbox 推送令牌。");

    i18n.setLang("en", { root: null });
    assert.equal(i18n.kindName("todo"), "todo");
    assert.equal(i18n.viewName({ name: "Homework", name_zh: "作业" }), "Homework");
  });
});
