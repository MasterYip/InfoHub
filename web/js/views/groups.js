// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT

// Groups view — chat triage cards with time-windowed message expansion and policy actions.

import { api as defaultApi } from "../api.js";
import { SRC_LABEL, el, fmt, srcBadge } from "../dom-core.js";
import { LOCALE, _t, kindName, wordName } from "../i18n.js";
import { state } from "../state.js";

const TIME_WINDOWS = [
  [24, "Last 24 hours"],
  [72, "Last 3 days"],
  [168, "Last 7 days"],
  [720, "Last 30 days"],
  [0, "All history"],
];

const KIND_OPTIONS = [
  ["all", "All chats"],
  ["groups", "Groups"],
  ["direct", "Direct chats"],
];

const POLICY_OPTIONS = [
  ["all", "All policies"],
  ["watch", "Watch"],
  ["store", "Store"],
  ["digest", "Digest"],
];

export function channelMessageKey(chat, hours) {
  return `${chat.source}|${chat.account || ""}|${chat.channel}|${hours}`;
}

export async function render(container, ctx = {}) {
  const gs = state.groupsState;
  const callApi = ctx.api || defaultApi;
  const t = ctx.t || _t;
  const fmtTs = ctx.fmt || ((ts) => fmt(ts, LOCALE()));
  const badge = ctx.srcBadge || srcBadge;
  const rerender = () => (ctx.render ? ctx.render(true) : render(container, ctx));
  const notify = (msg, tone = "info") => {
    ctx.setStatus?.(msg);
    if (tone === "error" || tone === "ok") ctx.toast?.(msg, { tone });
  };

  const params = new URLSearchParams({ hours: String(gs.hours), q: gs.query || "" });
  const data = await callApi(`/api/summary?${params}`, undefined, { signal: ctx.signal });
  if (ctx.signal?.aborted) return;

  const digest = Array.isArray(data?.digest) ? data.digest : [];
  const sources = [...new Set(digest.map((c) => c.source).filter(Boolean))].sort();

  const filtered = digest.filter((c) => {
    if (gs.source !== "all" && c.source !== gs.source) return false;
    if (gs.kind === "groups" && !c.is_group) return false;
    if (gs.kind === "direct" && c.is_group) return false;
    if (gs.policy !== "all" && c.policy !== gs.policy) return false;
    return true;
  });

  const makeSelect = (options, currentVal, ariaLabel, onChange) => {
    const sel = el("select", {
      "aria-label": ariaLabel,
      onchange: (e) => {
        onChange(e.target.value);
        rerender();
      },
    });
    for (const [val, label] of options) {
      sel.appendChild(el("option", { value: String(val), selected: String(val) === String(currentVal) }, label));
    }
    return sel;
  };

  const queryInput = el("input", {
    type: "search",
    value: gs.query || "",
    placeholder: t("Search group name or message text"),
    "aria-label": t("Search group name or message text"),
    onkeydown: (e) => {
      if (e.key === "Enter") {
        e.preventDefault();
        gs.query = queryInput.value.trim();
        rerender();
      }
    },
    onsearch: () => {
      const next = queryInput.value.trim();
      if (next !== gs.query) {
        gs.query = next;
        rerender();
      }
    },
  });

  const filterBar = el(
    "div",
    { class: "group-filters" },
    queryInput,
    makeSelect(
      TIME_WINDOWS.map(([val, lbl]) => [val, t(lbl)]),
      gs.hours,
      t("Activity window"),
      (val) => { gs.hours = Number(val); },
    ),
    makeSelect(
      [["all", t("All sources")], ...sources.map((s) => [s, SRC_LABEL[s] || s])],
      gs.source,
      t("All sources"),
      (val) => { gs.source = val; },
    ),
    makeSelect(
      KIND_OPTIONS.map(([val, lbl]) => [val, t(lbl)]),
      gs.kind,
      t("All chats"),
      (val) => { gs.kind = val; },
    ),
    makeSelect(
      POLICY_OPTIONS.map(([val, lbl]) => [val, t(lbl)]),
      gs.policy,
      t("All policies"),
      (val) => { gs.policy = val; },
    ),
  );

  const summaryBar = el(
    "div",
    { class: "chips", style: "justify-content:space-between;align-items:center;margin-bottom:10px" },
    el(
      "span",
      { class: "status" },
      t(gs.hours ? "{n} chats · recent window" : "{n} chats · all history", { n: filtered.length }),
    ),
    gs.query
      ? el(
          "button",
          {
            type: "button",
            class: "chip on",
            onclick: () => {
              gs.query = "";
              rerender();
            },
          },
          `${gs.query} ×`,
        )
      : null,
  );

  const pendingFetches = new Set();

  const toggleExpand = async (c, btn) => {
    const key = channelMessageKey(c, gs.hours);
    if (gs.expanded.has(key)) {
      gs.expanded.delete(key);
      rerender();
      return;
    }
    gs.expanded.add(key);
    if (!gs.messages.has(key) && !pendingFetches.has(key)) {
      pendingFetches.add(key);
      if (btn) btn.disabled = true;
      try {
        const p = new URLSearchParams({
          source: c.source,
          account: c.account || "",
          channel: c.channel,
          hours: String(gs.hours),
          limit: "180",
        });
        const res = await callApi(`/api/channel/messages?${p}`, undefined, { signal: ctx.signal });
        if (ctx.signal?.aborted) return;
        gs.messages.set(key, res);
      } catch (err) {
        if (err?.name !== "AbortError") {
          gs.expanded.delete(key);
          notify(String(err?.message || err), "error");
        }
      } finally {
        pendingFetches.delete(key);
        if (btn) btn.disabled = false;
      }
    }
    rerender();
  };

  const flagChannel = async (c, btn) => {
    if (btn) btn.disabled = true;
    try {
      const r = await callApi("/api/channels/flag", {
        source: c.source,
        account: c.account || "",
        channel: c.channel,
        hours: 0,
      });
      if (r?.error) throw new Error(r.error);
      notify(t("✓ flagged {n} messages", { n: r?.flagged ?? 0 }), "ok");
      await rerender();
    } catch (err) {
      notify(String(err?.message || err), "error");
      if (btn) btn.disabled = false;
    }
  };

  const refreshText = async (c, btn) => {
    if (btn) btn.disabled = true;
    try {
      const r = await callApi("/api/channels/refresh", {
        source: c.source,
        channel: c.channel,
        hours: 720,
      });
      if (r?.error) throw new Error(r.error);
      notify(t("✓ restored {n} message texts", { n: r?.updated ?? 0 }), "ok");
      gs.messages.delete(channelMessageKey(c, gs.hours));
      await rerender();
    } catch (err) {
      notify(String(err?.message || err), "error");
      if (btn) btn.disabled = false;
    }
  };

  const policyAction = (policyKind, c, label) => el(
    "button",
    {
      type: "button",
      class: "b",
      onclick: async (e) => {
        const btn = e.currentTarget;
        btn.disabled = true;
        try {
          const r = await callApi("/api/teach", {
            kind: policyKind,
            source: c.source,
            value: c.channel,
            label: c.channel_name || c.channel,
          });
          if (r?.error) throw new Error(r.error);
          notify(`✓ ${t("{label} applied", { label: String(label).replace(/^[★→👁]\s*/u, "") })}`, "ok");
          await rerender();
        } catch (err) {
          notify(String(err?.message || err), "error");
          btn.disabled = false;
        }
      },
    },
    label,
  );

  const policyPillClass = (policy) => {
    if (policy === "watch") return "src s-ok";
    if (policy === "digest") return "src s-wait";
    return "src kind-badge";
  };

  const buildCard = (c) => {
    const key = channelMessageKey(c, gs.hours);
    const expanded = gs.expanded.has(key);
    const cached = gs.messages.get(key);
    const units = Array.isArray(c.units) ? c.units.slice(0, 6) : [];
    const highlights = Array.isArray(c.highlights) ? c.highlights.slice(0, 4) : [];

    const messagePanel = expanded
      ? el(
          "div",
          { class: "group-messages" },
          cached
            ? ((cached.messages || []).length
                ? (cached.messages || []).map((m) => el(
                    "div",
                    { class: "msg" },
                    el("i", {}, `${m.sender_name || "?"} · ${fmtTs(m.sent_at)}: `),
                    m.text || `[${m.kind || "message"}]`,
                  ))
                : el("div", { class: "empty" }, t("Nothing here.")))
            : el("div", { class: "status" }, "…"),
        )
      : null;

    const unitRows = units.map((u) => {
      const titleNode = u.id && ctx.openUnit
        ? el(
            "button",
            {
              type: "button",
              style: "padding:0;color:var(--ink);text-align:left;font:inherit",
              onclick: (e) => {
                const rect = e.currentTarget.getBoundingClientRect();
                ctx.openUnit(u.id, { x: rect.left, y: rect.bottom });
              },
            },
            u.title || `#${u.id}`,
          )
        : (u.title || "");
      return el("div", { class: "msg" }, el("i", {}, `[${kindName(u.kind)}] `), titleNode);
    });

    const highlightRows = highlights.map((item) => el(
      "div",
      { class: "msg" },
      el("i", {}, `${item.sender_name || ""}: `),
      item.text || "",
    ));

    return el(
      "article",
      { class: `it group-card${c.policy === "watch" ? " P2" : ""}` },
      el(
        "div",
        { class: "meta" },
        badge(c.source, c.account),
        el("b", { style: "color:var(--ink)" }, c.channel_name || c.channel),
        el("span", { class: policyPillClass(c.policy) }, wordName(c.policy || "")),
        el("span", { class: "ago" }, t("{n} msgs", { n: c.n || 0 })),
        c.important ? el("span", { class: "when" }, t("· {n} flagged", { n: c.important })) : null,
      ),
      ...unitRows,
      ...highlightRows,
      messagePanel,
      el(
        "div",
        { class: "acts" },
        el("button", { type: "button", class: "b", onclick: (e) => flagChannel(c, e.currentTarget) }, t("⚑ Flag all")),
        el("button", { type: "button", class: "b", onclick: (e) => toggleExpand(c, e.currentTarget) }, expanded ? t("Collapse") : t("Expand")),
        c.can_refresh
          ? el("button", { type: "button", class: "b", onclick: (e) => refreshText(c, e.currentTarget) }, t("Reload text"))
          : null,
        c.policy !== "watch" ? policyAction("watch", c, t("👁 Watch")) : null,
        c.policy !== "digest" ? policyAction("digest", c, t("Digest only")) : null,
        policyAction("mute", c, t("Mute")),
      ),
    );
  };

  const body = filtered.length
    ? el(
        "div",
        { class: "grid g3" },
        ...[0, 1, 2].map((col) => el("div", {}, ...filtered.filter((_, i) => i % 3 === col).map(buildCard))),
      )
    : el("div", { class: "lane empty" }, t("Nothing here."));

  container.replaceChildren(el("div", {}, filterBar, summaryBar, body));
}
