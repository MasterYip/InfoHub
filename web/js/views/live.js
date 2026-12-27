// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT

// Live view — open watched segments awaiting organization into info units.

import { api as defaultApi } from "../api.js";
import { linkedText as defaultLinkedText } from "../components/float-card.js";
import { el, fmt, srcBadge } from "../dom-core.js";
import { LOCALE, _t } from "../i18n.js";

export async function render(container, ctx = {}) {
  const callApi = ctx.api || defaultApi;
  const t = ctx.t || _t;
  const fmtTs = ctx.fmt || ((ts) => fmt(ts, LOCALE()));
  const badge = ctx.srcBadge || srcBadge;
  const linkify = ctx.linkedText || defaultLinkedText;
  const rerender = () => (ctx.render ? ctx.render(true) : render(container, ctx));
  const notify = (msg, tone = "info") => {
    ctx.setStatus?.(msg);
    if (tone === "error" || tone === "ok") ctx.toast?.(msg, { tone });
  };

  const data = await callApi("/api/live", undefined, { signal: ctx.signal });
  if (ctx.signal?.aborted) return;

  const segments = Array.isArray(data?.segments) ? data.segments : [];

  const organizeNow = async (channel, btn) => {
    const prevLabel = btn?.textContent || "";
    if (btn) {
      btn.disabled = true;
      btn.textContent = t("organizing…");
    }
    notify(t("organizing…"));
    try {
      const r = await callApi("/api/organize-now", channel ? { channel } : {});
      if (r?.error) throw new Error(r.error);
      const made = Number(r?.ai?.created || 0) + Number(r?.rules?.units || 0);
      notify(t("organized — {n} unit(s)", { n: made }), "ok");
      await rerender();
    } catch (err) {
      notify(String(err?.message || err), "error");
      if (btn) {
        btn.disabled = false;
        btn.textContent = prevLabel;
      }
    }
  };

  const head = el(
    "div",
    { class: "chips", style: "justify-content:space-between;align-items:center;margin-bottom:12px" },
    el(
      "span",
      { class: "status" },
      t("{n} conversation(s) in progress, not yet organized into topics.", { n: segments.length }),
    ),
    el(
      "div",
      { style: "display:flex;gap:8px;align-items:center" },
      el("button", { type: "button", class: "btn ghost sm", onclick: () => rerender() }, t("Refresh")),
      el(
        "button",
        {
          type: "button",
          class: "btn primary sm",
          disabled: !segments.length,
          onclick: (e) => organizeNow(null, e.currentTarget),
        },
        t("⚡ Organize all now"),
      ),
    ),
  );

  const cards = segments.map((sg) => {
    const messages = Array.isArray(sg.messages) ? sg.messages : [];
    const timeline = messages.length
      ? el(
          "div",
          {
            class: "group-messages",
            style: "border-top:1px solid var(--line-soft);padding-left:10px;border-left:2px solid var(--accent-border)",
          },
          ...messages.map((m) => el(
            "div",
            { class: "msg" },
            el(
              "i",
              {},
              `${m.sender_name || "?"}${m.sent_at ? ` · ${fmtTs(m.sent_at)}` : ""}: `,
            ),
            linkify(m.text || ""),
          )),
        )
      : el("div", { class: "status" }, t("Nothing here."));

    return el(
      "article",
      { class: "it P2", style: "margin-bottom:0;display:flex;flex-direction:column;gap:4px" },
      el(
        "div",
        { class: "meta" },
        badge(sg.source, sg.account),
        el("b", { style: "color:var(--ink)" }, sg.channel_name || sg.channel),
        el(
          "span",
          { class: "ago" },
          t("{n} msgs · since {start} · last {end}", {
            n: sg.n ?? messages.length,
            start: fmtTs(sg.start_at),
            end: fmtTs(sg.end_at),
          }),
        ),
      ),
      timeline,
      el(
        "div",
        { class: "acts", style: "margin-top:auto;padding-top:8px" },
        el(
          "button",
          {
            type: "button",
            class: "b",
            onclick: (e) => organizeNow(sg.channel, e.currentTarget),
          },
          t("⚡ Organize this now"),
        ),
      ),
    );
  });

  const grid = cards.length
    ? el("div", { class: "live-grid" }, ...cards)
    : el("div", { class: "lane empty" }, t("No conversations in progress — everything is organized."));

  container.replaceChildren(el("div", {}, head, grid));
}
