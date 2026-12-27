// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { beforeEach, describe, it } from "node:test";

/**
 * Decode a quoted JavaScript string literal token (starting/ending with ' or ").
 */
function decodeQuotedKey(raw) {
  const quote = raw[0];
  const inner = raw.slice(1, -1);
  if (quote === '"') {
    try {
      return JSON.parse(raw);
    } catch {
      // Fall through to general JS escape handling below.
    }
  }
  return inner.replace(
    /\\(u\{[0-9a-fA-F]+\}|u[0-9a-fA-F]{4}|x[0-9a-fA-F]{2}|[0bfnrtv\\'"]|\r\n|\r|\n)/g,
    (_, esc) => {
      if (esc.startsWith("u{")) return String.fromCodePoint(parseInt(esc.slice(2, -1), 16));
      if (esc.startsWith("u") || esc.startsWith("x")) return String.fromCharCode(parseInt(esc.slice(1), 16));
      if (esc === "\r\n" || esc === "\r" || esc === "\n") return "";
      const map = { "0": "\0", b: "\b", f: "\f", n: "\n", r: "\r", t: "\t", v: "\v", "\\": "\\", "'": "'", '"': '"' };
      return map[esc] ?? esc;
    },
  );
}

/**
 * Skip whitespace and JS line/block comments starting at index i.
 */
function skipTrivia(src, i) {
  const n = src.length;
  while (i < n) {
    const ch = src[i];
    if (ch === " " || ch === "\t" || ch === "\n" || ch === "\r" || ch === "\f" || ch === "\v") {
      i++;
      continue;
    }
    if (ch === "/" && src[i + 1] === "/") {
      i += 2;
      while (i < n && src[i] !== "\n") i++;
      continue;
    }
    if (ch === "/" && src[i + 1] === "*") {
      i += 2;
      while (i < n && !(src[i] === "*" && src[i + 1] === "/")) i++;
      if (i >= n) throw new Error("Unterminated block comment");
      i += 2;
      continue;
    }
    break;
  }
  return i;
}

/**
 * Scan past a quoted string literal ('...' or "...") starting at quoteIdx.
 * Returns the index immediately after the closing quote.
 */
function scanString(src, quoteIdx) {
  const quote = src[quoteIdx];
  const n = src.length;
  let i = quoteIdx + 1;
  while (i < n) {
    const ch = src[i];
    if (ch === "\\") {
      i += 2;
      continue;
    }
    if (ch === quote) return i + 1;
    i++;
  }
  throw new Error(`Unterminated string literal starting at ${quoteIdx}`);
}

/**
 * Scan past a template literal (`...`) including nested ${...} expressions.
 * Returns the index immediately after the closing backtick.
 */
function scanTemplate(src, startIdx) {
  const n = src.length;
  let i = startIdx + 1;
  while (i < n) {
    const ch = src[i];
    if (ch === "\\") {
      i += 2;
      continue;
    }
    if (ch === "`") return i + 1;
    if (ch === "$" && src[i + 1] === "{") {
      i += 2;
      let depth = 1;
      while (i < n && depth > 0) {
        i = skipTrivia(src, i);
        const c = src[i];
        if (c === '"' || c === "'") {
          i = scanString(src, i);
        } else if (c === "`") {
          i = scanTemplate(src, i);
        } else if (c === "{") {
          depth++;
          i++;
        } else if (c === "}") {
          depth--;
          i++;
        } else {
          i++;
        }
      }
      if (depth !== 0) throw new Error(`Unterminated template expression starting at ${startIdx}`);
      continue;
    }
    i++;
  }
  throw new Error(`Unterminated template literal starting at ${startIdx}`);
}

/**
 * Extract all top-level keys (and duplicates) from an `I18N_ZH = Object.freeze({ ... })`
 * object literal using a string/escape/comment/brace-aware scanner.
 */
function scanFrozenObjectKeys(source, bindingName = "I18N_ZH") {
  const declRe = new RegExp(`\\b${bindingName}\\s*=\\s*Object\\.freeze\\s*\\(\\s*\\{`);
  const match = declRe.exec(source);
  if (!match) {
    throw new Error(`Could not locate ${bindingName} = Object.freeze({ ... })`);
  }
  const n = source.length;
  let i = match.index + match[0].length;
  let braceDepth = 0;
  let bracketDepth = 0;
  let parenDepth = 0;
  let expectKey = true;
  const keys = [];
  const seen = new Set();
  const duplicates = [];

  while (i < n) {
    i = skipTrivia(source, i);
    if (i >= n) break;
    const ch = source[i];

    if (braceDepth === 0 && bracketDepth === 0 && parenDepth === 0) {
      if (ch === "}") {
        return { keys, duplicates };
      }
      if (ch === ",") {
        expectKey = true;
        i++;
        continue;
      }
      if (expectKey) {
        let key;
        let nextIdx;
        if (ch === '"' || ch === "'") {
          nextIdx = scanString(source, i);
          key = decodeQuotedKey(source.slice(i, nextIdx));
        } else if (/[A-Za-z_$]/.test(ch)) {
          nextIdx = i + 1;
          while (nextIdx < n && /[A-Za-z0-9_$]/.test(source[nextIdx])) nextIdx++;
          key = source.slice(i, nextIdx);
        } else {
          throw new Error(`Unexpected token ${JSON.stringify(ch)} while expecting object key at offset ${i}`);
        }
        const colonIdx = skipTrivia(source, nextIdx);
        if (source[colonIdx] !== ":") {
          throw new Error(`Expected ':' after key ${JSON.stringify(key)} at offset ${colonIdx}`);
        }
        keys.push(key);
        if (seen.has(key)) duplicates.push(key);
        else seen.add(key);
        expectKey = false;
        i = colonIdx + 1;
        continue;
      }
    }

    if (ch === '"' || ch === "'") {
      i = scanString(source, i);
    } else if (ch === "`") {
      i = scanTemplate(source, i);
    } else if (ch === "{") {
      braceDepth++;
      i++;
    } else if (ch === "}") {
      braceDepth--;
      i++;
    } else if (ch === "[") {
      bracketDepth++;
      i++;
    } else if (ch === "]") {
      bracketDepth--;
      i++;
    } else if (ch === "(") {
      parenDepth++;
      i++;
    } else if (ch === ")") {
      parenDepth--;
      i++;
    } else {
      i++;
    }
  }
  throw new Error(`Unterminated object literal for ${bindingName}`);
}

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

  it("has no duplicate top-level keys in I18N_ZH", () => {
    const source = readFileSync(new URL("../../web/js/i18n.js", import.meta.url), "utf8");
    const { keys, duplicates } = scanFrozenObjectKeys(source, "I18N_ZH");
    assert.ok(keys.length > 200, `expected >200 keys from I18N_ZH, got ${keys.length}`);
    assert.deepEqual(duplicates, [], `duplicate keys found in I18N_ZH: ${duplicates.join(", ")}`);
    assert.deepEqual(new Set(keys), new Set(Object.keys(i18n.I18N_ZH)));
  });

  it("duplicate-key scanner detects real duplicates and ignores strings, comments, and nested objects", () => {
    const synthetic = `
      export const SAMPLE_ZH = Object.freeze({
        "Today": "first",
        // "IgnoredLine": "commented out",
        /* "IgnoredBlock": "also commented", */
        "Brace: {n} and }": "value with } and { and : inside",
        "Detect \\"for me\\" automatically": "escaped quotes",
        "nested": { "inner": "1", "Today": "nested-not-top-level" },
        "inner": "top-level-once",
        "Today": "duplicate-value",
        'single': "first-single",
        "single": "duplicate-single",
        bareKey: "first-bare",
        bareKey: "dup-bare",
        "template": \`a \${ { innerKey: "x" } } b\`,
      });
    `;
    const { keys, duplicates } = scanFrozenObjectKeys(synthetic, "SAMPLE_ZH");
    assert.equal(keys.length, 11);
    assert.deepEqual(duplicates, ["Today", "single", "bareKey"]);
  });
});
