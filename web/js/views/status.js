// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT

// Status view — KPI strip, health & spend summary, live Codex tasks panel, kind breakdown, filterable run log.

import { api as defaultApi } from "../api.js";
import { linkedText as defaultLinkedText } from "../components/float-card.js";
import { lane as defaultLane } from "../components/unit-card.js";
import { dayKey, el, fmt, fmtTime, kColor, srcCode } from "../dom-core.js";
import { AGENT_STATES, LOCALE, _t, kindName, wordName } from "../i18n.js";
import { state } from "../state.js";

const SANDBOX_LABEL = {
  "danger-full-access": "Full Access",
  "read-only": "Read only",
  "workspace-write": "Workspace",
};

let codexSectionOpen = false;

function formatUsd(val) {
  const n = Number(val || 0);
  if (!Number.isFinite(n) || n === 0) return "0";
  return n < 0.01 ? n.toFixed(4) : n.toFixed(2);
}

function formatRunDetail(raw) {
  try {
    const obj = JSON.parse(raw || "null");
    if (!obj || typeof obj !== "object") return "";
    return Object.entries(obj)
      .filter(([, v]) => typeof v !== "object" && v !== 0 && v !== false && v !== null)
      .map(([k, v]) => `${k}=${v}`)
      .join(" ");
  } catch {
    return "";
  }
}

export async function render(container, ctx = {}) {
  const callApi = ctx.api || defaultApi;
  const t = ctx.t || _t;
  const fmtTs = ctx.fmt || ((ts) => fmt(ts, LOCALE()));
  const fmtClock = ctx.fmtTime || ((ts) => fmtTime(ts, LOCALE()));
  const fmtDay = ctx.dayKey || ((ts) => dayKey(ts, LOCALE()));
  const linkify = ctx.linkedText || defaultLinkedText;
  const makeLane = ctx.lane || defaultLane;

  const [statusRes, agentRes] = await Promise.allSettled([
    callApi("/api/status?limit=150", undefined, { signal: ctx.signal }),
    callApi("/api/agent-tasks/overview", undefined, { signal: ctx.signal }),
  ]);
  if (ctx.signal?.aborted) return;

  if (statusRes.status === "rejected") {
    throw statusRes.reason;
  }
  const s = statusRes.value || {};
  const totals = s.totals || { messages: 0, messages_24h: 0, units: 0, segments_open: 0, channels: {}, sources: {} };
  const ai = s.ai || { enabled: false, provider: "", model: "", spent_today_usd: 0, budget_usd: 0, usage: [] };
  const health = s.health || { ok: 0, waiting: 0, error: 0 };
  const failing = Array.isArray(s.failing) ? s.failing : [];
  const runs = Array.isArray(s.runs) ? s.runs : [];
  const jobs = s.jobs || {};
  const unitCounts = s.units || {};

  const statusPill = (st) => {
    const tone = st === "ok" ? "s-ok" : st === "waiting" ? "s-wait" : st === "error" ? "s-err" : "kind-badge";
    return el("span", { class: `src ${tone}` }, st);
  };

  // ---- KPI stat strip ----
  const kpiCard = (label, value, sub, extra = null) => el(
    "div",
    {
      style: "background:var(--card);border:1px solid var(--line);border-radius:var(--radius-lg);padding:10px 12px;min-width:0;display:flex;flex-direction:column;gap:3px",
    },
    el("span", { class: "t-xs muted", style: "text-transform:uppercase;letter-spacing:0.06em;font-weight:var(--fw-semibold)" }, label),
    el("div", { class: "t-page t-tabular", style: "font-size:1.15rem;color:var(--ink)" }, value),
    sub ? el("span", { class: "t-xs sub", style: "overflow:hidden;text-overflow:ellipsis;white-space:nowrap" }, sub) : null,
    extra,
  );

  const spendNum = Number(ai.spent_today_usd || 0);
  const spendText = formatUsd(spendNum);
  const budgetNum = Number(ai.budget_usd || 0);
  const spendPct = budgetNum > 0 ? Math.min(100, Math.round((spendNum / budgetNum) * 100)) : 0;
  const spendBar = budgetNum > 0
    ? el(
        "div",
        { style: "height:4px;border-radius:99px;background:var(--chip-bg);overflow:hidden;margin-top:3px" },
        el("div", {
          style: `height:100%;width:${spendPct}%;background:${spendPct >= 90 ? "var(--sem-error-solid)" : spendPct >= 70 ? "var(--sem-warn-solid)" : "var(--accent)"}`,
        }),
      )
    : null;

  const healthTone = health.error > 0 ? "s-err" : health.waiting > 0 ? "s-wait" : "s-ok";
  const healthWord = health.error > 0 ? "error" : health.waiting > 0 ? "waiting" : "ok";

  const kpiStrip = el(
    "div",
    {
      class: "status-kpi-strip",
      style: "display:grid;grid-template-columns:repeat(auto-fit,minmax(165px,1fr));gap:10px;margin-bottom:12px",
    },
    kpiCard(t("Messages"), String(totals.messages_24h ?? 0), t("{total} total · {day} in 24h", { total: totals.messages ?? 0, day: totals.messages_24h ?? 0 })),
    kpiCard(t("Open conversations"), String(totals.segments_open ?? 0), Object.entries(totals.channels || {}).map(([k, v]) => `${v} ${wordName(k)}`).join(" · ") || "—"),
    kpiCard(t("Info units"), String(totals.units ?? 0), `${Object.keys(unitCounts).length} kinds`),
    kpiCard(t("Spent today"), `$${spendText}`, t("${spent} of ${budget}", { spent: spendText, budget: ai.budget_usd ?? 0 }), spendBar),
    kpiCard(
      t("Sources healthy"),
      el("span", { class: `src ${healthTone}`, style: "font-size:0.75rem;padding:2px 8px" }, healthWord),
      t("{ok} ok · {waiting} waiting · {error} failing", health),
    ),
  );

  // ---- Overview & AI tables ----
  const kv = (k, v) => el("tr", {}, el("td", {}, k), el("td", {}, v));
  const sourceSummary = Object.entries(totals.sources || {})
    .map(([k, v]) => `${srcCode(k)}${k.includes(":") ? k.slice(k.indexOf(":")) : ""} ${v}`)
    .join(" · ") || "—";

  const overviewTable = el(
    "table",
    { class: "kv" },
    kv(t("Sources healthy"), t("{ok} ok · {waiting} waiting · {error} failing", health)),
    kv(t("Messages"), t("{total} total · {day} in 24h", { total: totals.messages ?? 0, day: totals.messages_24h ?? 0 })),
    kv(t("Info units"), String(totals.units ?? 0)),
    kv(t("Open conversations"), String(totals.segments_open ?? 0)),
    kv(t("Chats"), Object.entries(totals.channels || {}).map(([k, v]) => `${v} ${wordName(k)}`).join(" · ") || "—"),
    kv(t("Last 24h by source"), sourceSummary),
  );

  const aiTable = el(
    "table",
    { class: "kv" },
    kv(t("AI organizer"), ai.enabled ? t("on · {provider} · {model}", ai) : t("off")),
    kv(t("Spent today"), t("${spent} of ${budget}", { spent: spendText, budget: ai.budget_usd ?? 0 })),
    kv(t("Queue"), Object.entries(jobs).map(([k, v]) => `${v} ${wordName(k)}`).join(" · ") || t("empty")),
    ...(Array.isArray(ai.usage) ? ai.usage.slice(0, 5) : []).map((u) => kv(
      u.day,
      t("${cost} · {calls} calls · {tokens} tok", {
        cost: formatUsd(u.cost_usd),
        calls: u.requests,
        tokens: `${u.input_tokens}+${u.output_tokens}`,
      }),
    )),
  );

  // ---- Collapsible Codex tasks panel with 4s live polling ----
  const agentPanel = el("div", { dataset: { agentPanel: "" }, role: "region", "aria-label": t("Codex tasks") });
  let agentBusy = false;
  let lastAgentSig = "";

  const paintAgentPanel = (d) => {
    if (!d || typeof d !== "object") {
      agentPanel.replaceChildren(el("div", { class: "empty" }, t("No Codex tasks")));
      return;
    }
    const sig = JSON.stringify(d);
    if (agentPanel.querySelector("[data-busy]")) return;
    if (sig === lastAgentSig) return;

    const expanded = new Set(
      [...agentPanel.querySelectorAll("[data-task-key]")]
        .filter((node) => node.querySelector("details[open]"))
        .map((node) => node.dataset.taskKey),
    );

    const tasks = [...(Array.isArray(d.tasks) ? d.tasks : []), ...(Array.isArray(d.requests) ? d.requests : [])];
    const counts = Object.entries(d.counts || {}).map(([k, v]) => `${t(AGENT_STATES[k] || k)}: ${v}`);
    if (Array.isArray(d.requests) && d.requests.length) {
      counts.push(t("Not queued: {n}", { n: d.requests.length }));
    }

    const renderRow = (task) => {
      const row = el("div", { class: "agent-row", dataset: { taskKey: String(task.message_id) } });
      const controls = el("div", { class: "agent-controls" });
      const errorBox = el("div", { class: "agent-error", role: "alert" });

      const actBtn = (command, label, title, disabled = false) => el(
        "button",
        {
          type: "button",
          class: "b",
          title,
          "aria-label": title,
          disabled,
          onclick: async () => {
            const buttons = [...controls.querySelectorAll("button")].map((b) => [b, b.disabled]);
            buttons.forEach(([b]) => { b.disabled = true; });
            row.dataset.busy = "1";
            errorBox.textContent = "";
            try {
              const resp = await callApi("/api/agent-tasks/control", {
                message_id: task.message_id,
                action: command,
              });
              if (resp?.error) throw new Error(resp.error);
              delete row.dataset.busy;
              lastAgentSig = "";
              await refreshAgentTasks();
            } catch (err) {
              errorBox.textContent = String(err?.message || err);
            } finally {
              delete row.dataset.busy;
              buttons.forEach(([b, wasDisabled]) => { b.disabled = wasDisabled; });
            }
          },
        },
        label,
      );

      if (["not_queued", "paused", "needs_attention", "cancelled"].includes(task.status)) {
        controls.appendChild(actBtn("start", "▶", task.thread_id ? t("Resume task") : t("Start task"), !d.enabled));
      }
      if (["not_queued", "waiting", "pending", "starting", "running"].includes(task.status)) {
        controls.appendChild(actBtn("pause", "Ⅱ", t("Pause task")));
      }
      if (/^[0-9a-f-]{36}$/i.test(task.thread_id || "")) {
        controls.appendChild(el("a", {
          class: "agent-link",
          href: `codex://threads/${task.thread_id}`,
          title: t("Open in Codex"),
          "aria-label": t("Open in Codex"),
        }, "↗"));
      }
      controls.appendChild(actBtn("delete", "×", t("Delete and stop task"), task.status === "deleting"));

      const tone = task.status === "completed" ? "s-ok" : task.status === "needs_attention" ? "s-err" : "s-wait";
      const titleNode = task.unit_id && ctx.openUnit
        ? el("button", {
            type: "button",
            class: "agent-row-title",
            title: task.prompt || "",
            style: "text-align:left;padding:0",
            onclick: (e) => {
              const rect = e.currentTarget.getBoundingClientRect();
              ctx.openUnit(task.unit_id, { x: rect.left, y: rect.bottom });
            },
          }, task.prompt || `#${task.unit_id}`)
        : el("span", { class: "agent-row-title", title: task.prompt || "" }, task.prompt || "");

      row.append(
        el("div", { class: "agent-row-head" }, titleNode, controls),
        el(
          "div",
          { class: "agent-row-meta" },
          el("span", { class: `src ${tone}` }, `Codex · ${t(AGENT_STATES[task.status] || task.status)}`),
          task.error ? el("span", { class: "status" }, task.error) : null,
          task.updated_at ? el("time", {}, fmtTs(task.updated_at)) : null,
        ),
        errorBox,
      );

      if (task.result) {
        row.appendChild(el(
          "details",
          { open: expanded.has(String(task.message_id)) },
          el("summary", {}, t("Result")),
          el("div", { style: "white-space:pre-wrap;overflow-wrap:anywhere" }, linkify(task.result)),
        ));
      }
      return row;
    };

    const settingsBtn = el("button", {
      type: "button",
      class: "agent-link",
      onclick: () => ctx.navigate?.("settings"),
    }, t("Settings"));

    agentPanel.replaceChildren(
      el(
        "div",
        { class: "agent-toolbar" },
        el("span", { class: `src ${d.enabled ? "s-ok" : "s-wait"}` }, d.enabled ? t("Automatic tasks on") : t("Automatic tasks off")),
        d.sandbox ? el("span", { class: "status" }, t(SANDBOX_LABEL[d.sandbox] || d.sandbox)) : null,
        el("button", { type: "button", class: "b", onclick: () => { lastAgentSig = ""; refreshAgentTasks(); } }, t("Refresh")),
        settingsBtn,
      ),
      counts.length ? el("div", { class: "status", style: "margin-bottom:4px" }, counts.join(" · ")) : null,
      tasks.length ? el("div", { class: "agent-queue" }, ...tasks.map(renderRow)) : el("div", { class: "empty" }, t("No Codex tasks")),
    );
    lastAgentSig = sig;
  };

  const refreshAgentTasks = async () => {
    if (state.viewerMode || agentBusy || globalThis.document?.hidden || ctx.signal?.aborted) return;
    if (!agentPanel.isConnected && lastAgentSig !== "") return;
    if (agentPanel.querySelector("[data-busy]")) return;
    agentBusy = true;
    try {
      const d = await callApi("/api/agent-tasks/overview", undefined, { signal: ctx.signal });
      if (!ctx.signal?.aborted) paintAgentPanel(d);
    } catch (err) {
      if (err?.name !== "AbortError" && !lastAgentSig) {
        agentPanel.textContent = `${t("Could not load Codex tasks: ")}${err?.message || err}`;
      }
    } finally {
      agentBusy = false;
    }
  };

  if (agentRes.status === "fulfilled") {
    paintAgentPanel(agentRes.value);
  } else {
    agentPanel.textContent = `${t("Could not load Codex tasks: ")}${agentRes.reason?.message || agentRes.reason}`;
  }

  const codexSection = el(
    "details",
    { class: "agent-section", open: codexSectionOpen },
    el("summary", {}, t("Codex tasks")),
    agentPanel,
  );
  codexSection.ontoggle = () => {
    codexSectionOpen = codexSection.open;
  };

  const pollTimer = setInterval(() => {
    if (ctx.signal?.aborted) {
      clearInterval(pollTimer);
      return;
    }
    refreshAgentTasks();
  }, 4000);
  ctx.signal?.addEventListener?.("abort", () => clearInterval(pollTimer), { once: true });

  // ---- Needs attention card ----
  const attentionNodes = failing.length
    ? failing.map((r) => el(
        "div",
        { class: `it ${r.status === "error" ? "P0" : "P1"}` },
        el(
          "div",
          { class: "meta" },
          statusPill(r.status),
          el("b", { style: "color:var(--ink)" }, `${r.layer} · ${r.source}`),
          el("span", { class: "ago" }, fmtTs(r.finished_at)),
        ),
        el("div", { class: "sum" }, r.error || ""),
      ))
    : [el("div", { class: "it", style: "border-left-color:var(--sem-ok-solid)" }, el("div", { class: "sum" }, t("Every source is healthy.")))];

  // ---- Units by kind breakdown bars ----
  const sortedKinds = Object.entries(unitCounts).sort((a, b) => Number(b[1]) - Number(a[1]));
  const maxKindCount = Math.max(1, ...sortedKinds.map(([, v]) => Number(v) || 0));
  const kindBars = sortedKinds.length
    ? el(
        "div",
        { style: "display:flex;flex-direction:column;gap:6px;margin-top:4px" },
        ...sortedKinds.map(([kind, count]) => {
          const pct = Math.max(2, Math.round(((Number(count) || 0) / maxKindCount) * 100));
          return el(
            "div",
            { style: "display:grid;grid-template-columns:108px 1fr 44px;gap:8px;align-items:center;font-size:var(--fs-sm)" },
            el("span", { class: "sub", style: "overflow:hidden;text-overflow:ellipsis;white-space:nowrap" }, kindName(kind)),
            el(
              "div",
              { style: "height:8px;border-radius:99px;background:var(--chip-bg);overflow:hidden" },
              el("div", { style: `height:100%;width:${pct}%;background:${kColor(kind)};border-radius:99px` }),
            ),
            el("span", { class: "t-tabular sub", style: "text-align:right;font-family:var(--font-mono);font-size:var(--fs-xs)" }, String(count)),
          );
        }),
      )
    : el("div", { class: "empty" }, t("Nothing here."));

  // ---- Day-grouped filterable run log ----
  let runStatusFilter = "all";
  let runSourceFilter = "all";
  const runSources = [...new Set(runs.map((r) => `${r.layer}:${r.source}`))].sort();
  const runLogHost = el("div", { class: "run-log" });
  const runCountReadout = el("span", { class: "lane-count" }, String(runs.length));

  const statusChipWrap = el("div", { class: "chips", style: "margin:0" });
  const paintRunChips = () => {
    statusChipWrap.replaceChildren(
      ...[["all", t("All")], ["ok", "ok"], ["waiting", "waiting"], ["error", "error"]].map(([val, label]) => el(
        "button",
        {
          type: "button",
          class: `chip${runStatusFilter === val ? " on" : ""}`,
          style: "font-size:var(--fs-xs);padding:1px 8px",
          onclick: () => {
            runStatusFilter = val;
            paintRunChips();
            paintRuns();
          },
        },
        label,
      )),
    );
  };

  const sourceSel = el(
    "select",
    {
      "aria-label": t("All sources"),
      style: "height:26px;min-height:26px;font-size:var(--fs-xs);padding:0 22px 0 8px",
      onchange: (e) => {
        runSourceFilter = e.target.value;
        paintRuns();
      },
    },
    el("option", { value: "all" }, t("All sources")),
    ...runSources.map((src) => el("option", { value: src }, src)),
  );

  const paintRuns = () => {
    const visible = runs.filter((r) => {
      if (runStatusFilter !== "all" && r.status !== runStatusFilter) return false;
      if (runSourceFilter !== "all" && `${r.layer}:${r.source}` !== runSourceFilter) return false;
      return true;
    });
    runCountReadout.textContent = visible.length === runs.length ? String(runs.length) : `${visible.length} / ${runs.length}`;
    if (!visible.length) {
      runLogHost.replaceChildren(el("div", { class: "empty" }, t("No runs yet.")));
      return;
    }
    const nodes = [];
    let currentDay = "";
    for (const r of visible) {
      const d = fmtDay(r.finished_at);
      if (d !== currentDay) {
        currentDay = d;
        nodes.push(el("div", { class: "day" }, d));
      }
      const detail = formatRunDetail(r.detail);
      const summary = r.error || detail || "";
      nodes.push(
        el(
          "div",
          { class: `run ${r.status || ""}`.trim() },
          el("span", { class: "t" }, fmtClock(r.finished_at)),
          statusPill(r.status || ""),
          el("span", { class: "who" }, `${r.layer}:${r.source}`),
          el("span", { class: "det", title: summary || undefined }, summary),
          el("span", { class: "secs" }, r.seconds != null ? `${r.seconds}s` : ""),
        ),
      );
    }
    runLogHost.replaceChildren(...nodes);
  };

  paintRunChips();
  paintRuns();

  const runToolbar = el(
    "div",
    { class: "chips", style: "justify-content:space-between;align-items:center;gap:8px;margin-bottom:8px" },
    statusChipWrap,
    sourceSel,
  );

  const leftLane = makeLane(t("Overview"), null, [
    overviewTable,
    el("div", { class: "day" }, t("AI")),
    aiTable,
    codexSection,
    el("div", { class: "day" }, t("Needs attention")),
    ...attentionNodes,
    el("div", { class: "day" }, t("Units by kind")),
    kindBars,
  ]);

  const rightLane = makeLane(t("Run log (newest first)"), null, [runToolbar, runLogHost], { headerRight: runCountReadout });

  container.replaceChildren(el("div", { class: "status-page" }, kpiStrip, el("div", { class: "grid g2 status-grid" }, leftLane, rightLane)));
}
