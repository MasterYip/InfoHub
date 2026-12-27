// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT

// Live view — open watched segments awaiting organization into info units.

import { api as defaultApi } from "../api.js";
import { linkedText as defaultLinkedText } from "../components/float-card.js";
import { el, fmt, srcBadge } from "../dom-core.js";
import { LOCALE, _t } from "../i18n.js";

let organizing = false;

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

  let data = null;
  let loadError = null;
  try {
    data = await callApi("/api/live", undefined, { signal: ctx.signal });
    if (ctx.signal?.aborted) return;
    if (data?.error) throw new Error(data.error);
  } catch (err) {
    if (err?.name === "AbortError" || ctx.signal?.aborted) return;
    loadError = String(err?.message || err);
  }

  const segments = Array.isArray(data?.segments) ? data.segments : [];
  const actionButtons = [];
  const setButtonsBusy = (busy) => {
    for (const { btn, baseDisabled } of actionButtons) {
      btn.disabled = busy || baseDisabled;
    }
  };

  const organizeNow = async (seg, btn) => {
    if (organizing) return;
    organizing = true;
    const prevLabel = btn?.textContent || "";
    setButtonsBusy(true);
    if (btn) btn.textContent = t("organizing…");
    notify(t("organizing…"));
    try {
      const payload = seg
        ? { source: seg.source, account: seg.account || "", channel: seg.channel }
        : {};
      const r = await callApi("/api/organize-now", payload);
      if (r?.error) throw new Error(r.error);
      const made = Number(r?.ai?.created || 0) + Number(r?.rules?.units || 0);
      if (!ctx.signal?.aborted) {
        notify(t("organized — {n} unit(s)", { n: made }), "ok");
        await rerender();
      }
    } catch (err) {
      if (!ctx.signal?.aborted) {
        notify(String(err?.message || err), "error");
        if (btn) btn.textContent = prevLabel;
        setButtonsBusy(false);
      }
    } finally {
      organizing = false;
    }
  };

  const refreshBtn = el(
    "button",
    {
      type: "button",
      class: "btn ghost sm",
      disabled: organizing,
      onclick: () => rerender(),
    },
    t("Refresh"),
  );
  actionButtons.push({ btn: refreshBtn, baseDisabled: false });

  const organizeAllDisabled = !segments.length || !!loadError;
  const organizeAllBtn = el(
    "button",
    {
      type: "button",
      class: "btn primary sm",
      disabled: organizing || organizeAllDisabled,
      onclick: (e) => organizeNow(null, e.currentTarget),
    },
    t("⚡ Organize all now"),
  );
  actionButtons.push({ btn: organizeAllBtn, baseDisabled: organizeAllDisabled });

  const head = el(
    "div",
    { class: "chips", style: "justify-content:space-between;align-items:center;margin-bottom:12px" },
    loadError
      ? el("span", { class: "status" }, t("Could not load conversations."))
      : el(
          "span",
          { class: "status" },
          t("{n} conversation(s) in progress, not yet organized into topics.", { n: segments.length }),
        ),
    el("div", { style: "display:flex;gap:8px;align-items:center" }, refreshBtn, organizeAllBtn),
  );

  const formatSegmentMeta = (sg, msgCount) => {
    const n = sg.n ?? msgCount;
    const hasStart = Number(sg.start_at) > 0;
    const hasEnd = Number(sg.end_at) > 0;
    if (hasStart && hasEnd) {
      return t("{n} msgs · since {start} · last {end}", {
        n,
        start: fmtTs(sg.start_at),
        end: fmtTs(sg.end_at),
      });
    }
    const parts = [t("{n} msgs", { n })];
    if (hasStart) parts.push(t("since {start}", { start: fmtTs(sg.start_at) }));
    if (hasEnd) parts.push(t("last {at}", { at: fmtTs(sg.end_at) }));
    return parts.join(" · ");
  };

  let body;
  if (loadError) {
    body = el(
      "div",
      { class: "it P0", role: "alert" },
      el("div", { class: "msg" }, loadError),
      el("div", { class: "acts" }, el("button", { type: "button", class: "btn sm", onclick: () => rerender() }, t("Retry"))),
    );
  } else if (segments.length) {
    const cards = segments.map((sg) => {
      const messages = Array.isArray(sg.messages) ? sg.messages : [];
      const scrollKey = `live:${sg.source}|${sg.account || ""}|${sg.channel}`;
      const timeline = messages.length
        ? el(
            "div",
            {
              class: "group-messages",
              "data-scroll-key": scrollKey,
              style: "border-top:1px solid var(--line-soft);padding-left:10px;border-left:2px solid var(--accent-border)",
            },
            ...messages.map((m) => el(
              "div",
              { class: "msg" },
              el("i", {}, `${m.sender_name || "?"}${m.sent_at ? ` · ${fmtTs(m.sent_at)}` : ""}: `),
              linkify(m.text || `[${m.kind || "message"}]`),
            )),
          )
        : el("div", { class: "status" }, t("Nothing here."));

      const organizeOneBtn = el(
        "button",
        {
          type: "button",
          class: "btn sm",
          disabled: organizing,
          onclick: (e) => organizeNow(sg, e.currentTarget),
        },
        t("⚡ Organize this now"),
      );
      actionButtons.push({ btn: organizeOneBtn, baseDisabled: false });

      return el(
        "article",
        { class: "it P2", style: "margin-bottom:0;display:flex;flex-direction:column;gap:4px" },
        el(
          "div",
          { class: "meta" },
          badge(sg.source, sg.account),
          el("b", { style: "color:var(--ink)" }, sg.channel_name || sg.channel),
          el("span", { class: "ago" }, formatSegmentMeta(sg, messages.length)),
        ),
        timeline,
        el("div", { class: "acts", style: "margin-top:auto;padding-top:8px" }, organizeOneBtn),
      );
    });
    body = el("div", { class: "live-grid" }, ...cards);
  } else {
    body = el("div", { class: "lane empty" }, t("No conversations in progress — everything is organized."));
  }

  container.replaceChildren(el("div", {}, head, body));
}
