// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// Unit cards, message cards, lanes, skeletons, agent status pills & resizable grids.

import { api } from "../api.js";
import { dayKey, el, fmt, now, safeLink, srcBadge } from "../dom-core.js";
import { AGENT_STATES, LOCALE, _t, kindName } from "../i18n.js";
import { mdInline, refChip, renderMarkdown } from "../markdown.js";
import { loadColWidths, saveColWidths, state } from "../state.js";
import { setStatusText, showToast } from "../toast.js";
import { arkState } from "./ark-push.js";
import { closeUnitCards, linkedText, setUnitRenderer } from "./float-card.js";
import { createTagEditor, tagChips } from "./tag-editor.js";
import { editUnit } from "./unit-edit.js";
import { showUnitMenu } from "./unit-menu.js";

let refreshHandler = null;
let tagHandler = null;

export function setRefreshHandler(fn) {
  refreshHandler = typeof fn === "function" ? fn : null;
}

export function setCardTagHandler(fn) {
  tagHandler = typeof fn === "function" ? fn : null;
}

export function whenLabel(unit) {
  const t = unit?.due_at || unit?.start_at;
  if (!t) return null;
  const overdue = t < now() && unit.kind === "todo" && unit.status === "open";
  return el(
    "span",
    { class: `when${overdue ? " overdue" : ""}` },
    `${unit.kind === "todo" ? _t("due ") : ""}${fmt(t, LOCALE())}`,
  );
}

export function timeLabel(unit) {
  const t = unit?.first_activity_at || unit?.created_at;
  if (!t) return null;
  return el("span", { class: "ago", title: new Date(t * 1000).toLocaleString(LOCALE()) }, fmt(t, LOCALE()));
}

export function agentTaskStatus(task, compact = false) {
  const tone = task.status === "completed" ? "s-ok" : task.status === "needs_attention" ? "s-err" : "s-wait";
  const row = el(
    "div",
    { class: "msg" },
    el("span", { class: `src ${tone}` }, `Codex · ${_t(AGENT_STATES[task.status] || task.status)}`),
  );
  if (/^[0-9a-f-]{36}$/i.test(task.thread_id || "")) {
    row.appendChild(el("a", { class: "agent-link", href: `codex://threads/${task.thread_id}`, style: "margin-left:8px" }, _t("Open in Codex")));
  }
  if (compact) {
    row.appendChild(el("a", { class: "agent-link", href: "/?tab=status", style: "margin-left:8px" }, _t("Session status")));
  }
  if (task.error) row.appendChild(el("div", { class: "status" }, task.error));
  if (!compact && task.updated_at) row.appendChild(el("span", { class: "ago", style: "margin-left:8px" }, fmt(task.updated_at, LOCALE())));
  if (!compact && task.result) {
    row.appendChild(el("details", {}, el("summary", {}, _t("Result")), el("div", { style: "white-space:pre-wrap" }, linkedText(task.result))));
  }
  return row;
}

export function teachButton(kind, source, value, label, onDone) {
  return el("button", {
    type: "button",
    class: "b",
    onclick: async (e) => {
      const btn = e.currentTarget;
      btn.disabled = true;
      try {
        const res = await api("/api/teach", { kind, source, value, label });
        if (!res || res.error) throw new Error(res?.error || _t("no response"));
        const msg = `✓ ${_t("{label} applied", { label: String(label).replace(/^[★→👁]\s*/u, "") })}`;
        setStatusText(msg);
        showToast(msg, { tone: "ok", duration: 1800 });
        const movesCard = kind === "mute" || kind === "watch" || kind === "digest";
        if (movesCard) {
          (onDone || refreshHandler)?.();
        } else {
          btn.textContent = _t("✓ done");
          btn.classList.add("ok-btn");
          onDone?.();
        }
      } catch (err) {
        btn.disabled = false;
        showToast(err?.message || String(err), { tone: "error" });
      }
    },
  }, label);
}

export function msgCard(m, opts = {}) {
  const link = safeLink(m.link);
  const refresh = opts.onRefresh || refreshHandler;
  return el(
    "div",
    { class: `it ${m.priority || ""}`.trim() },
    el(
      "div",
      { class: "meta" },
      srcBadge(m.source, m.account),
      m.channel_name || "",
      m.sender_name ? `· ${m.sender_name}` : null,
      m.sent_at ? `· ${fmt(m.sent_at, LOCALE())}` : null,
    ),
    el("div", { class: "text" }, linkedText(m.text || "")),
    el(
      "div",
      { class: "acts" },
      opts.extra || null,
      el("button", {
        type: "button",
        class: "b",
        onclick: async (e) => {
          const btn = e.currentTarget;
          btn.disabled = true;
          try {
            const res = await api("/api/done", { id: m.id });
            if (!res || res.error) throw new Error(res?.error || _t("no response"));
            refresh?.();
          } catch (err) {
            btn.disabled = false;
            showToast(err?.message || String(err), { tone: "error" });
          }
        },
      }, _t("✓ Done")),
      link ? el("a", { class: "b", href: link, target: "_blank", rel: "noopener noreferrer" }, _t("Open")) : null,
      opts.teach !== false && m.sender ? teachButton("vip", m.source, m.sender, `★ VIP ${m.sender_name || ""}`, refresh) : null,
      opts.teach !== false ? teachButton("mute", m.source, m.channel, _t("Mute chat"), refresh) : null,
    ),
  );
}

export function unitCard(unit, opts = {}) {
  const depth = typeof opts === "number" ? opts : (opts.depth || 0);
  const onRefresh = (typeof opts === "object" ? opts.onRefresh : null) || refreshHandler;
  const onTagClick = (typeof opts === "object" ? opts.onTagClick : null) || tagHandler;
  const inFloat = typeof opts === "object" && !!opts.inFloat;
  const highlightMine = typeof opts === "object" && opts.highlightMine && unit.for_me;

  unit.tags = Array.isArray(unit.tags) ? unit.tags : [];
  const tagRow = el("div", {});
  const paintTags = () => tagRow.replaceChildren(...tagChips(unit.tags, onTagClick));

  const cls = ["it", "unit-card"];
  if (unit.priority) cls.push(unit.priority);
  if (unit.status && unit.status !== "open") cls.push("done");
  if (highlightMine) cls.push("mine");

  const box = el(
    "div",
    { class: cls.join(" ") },
    el(
      "div",
      { class: "meta" },
      el("span", { class: "src kind-badge" }, kindName(unit.kind)),
      whenLabel(unit),
      timeLabel(unit),
      unit.n_descendants
        ? el("span", { title: _t("{n} direct; includes every child branch", { n: unit.n_children || 0 }) }, _t("· {n} subtopics", { n: unit.n_descendants }))
        : null,
      unit.n_messages
        ? el("span", { title: _t("{n} directly attached; total includes all subtopic branches", { n: unit.n_direct_messages || 0 }) }, _t("· {n} msgs total", { n: unit.n_messages }))
        : null,
    ),
    el("div", { class: "title md" }, mdInline(unit.title || "")),
    unit.summary ? el("div", { class: "sum" }, renderMarkdown(unit.summary)) : null,
    tagRow,
  );
  paintTags();

  if (state.viewerMode) return box;

  box.oncontextmenu = (e) => showUnitMenu(e, unit, { onRefresh });
  const ark = arkState(unit);
  if (ark) box.appendChild(ark);

  if (unit.agent_task) {
    const agent = el("div", { "data-agent-message": unit.agent_task.message_id || "", class: "agent-task-state" });
    agent.appendChild(agentTaskStatus(unit.agent_task, true));
    box.appendChild(agent);
  }

  const tagEditor = createTagEditor(unit, {
    onTagsChanged: () => paintTags(),
    onKindChanged: () => onRefresh?.(),
  });

  const acts = el("div", { class: "acts" });
  acts.appendChild(
    el("button", {
      type: "button",
      class: "b",
      onclick: () => editUnit(unit.id, { onSaved: onRefresh }).catch((err) => showToast(err?.message || String(err), { tone: "error" })),
    }, _t("Edit")),
  );
  const link = safeLink(unit.open_link);
  if (link) {
    acts.appendChild(
      el("a", {
        class: "b",
        href: link,
        target: "_blank",
        rel: "noopener noreferrer",
        title: unit.open_channel ? _t("Open source message in {channel}", { channel: unit.open_channel }) : _t("Open source message"),
      }, _t("Open")),
    );
  }
  if (unit.status === "open" && unit.kind !== "digest") {
    const decrementCountText = (txt) => {
      if (txt == null) return txt;
      const s = String(txt).trim();
      if (/^\d+$/.test(s)) return String(Math.max(0, Number(s) - 1));
      const m = s.match(/^(\d+)\s*\/\s*(\d+)$/);
      if (m) return `${Math.max(0, Number(m[1]) - 1)}/${Math.max(0, Number(m[2]) - 1)}`;
      return txt;
    };
    const settleStatus = async (nextStatus) => {
      const btns = [...acts.querySelectorAll("button")];
      btns.forEach((b) => { b.disabled = true; });
      const hideImmediately = !inFloat && !!box.closest?.("[data-today-grid]");
      const laneCountEl = hideImmediately ? box.closest?.(".lane")?.querySelector?.(".lane-count") : null;
      const secCountEl = hideImmediately ? box.closest?.(".today-sec")?.querySelector?.(":scope > summary .n") : null;
      const prevLaneCount = laneCountEl?.textContent;
      const prevSecCount = secCountEl?.textContent;
      box.classList.add("is-settling");
      if (hideImmediately) {
        box.hidden = true;
        if (laneCountEl) laneCountEl.textContent = decrementCountText(prevLaneCount);
        if (secCountEl) secCountEl.textContent = decrementCountText(prevSecCount);
      }
      try {
        const res = await api(`/api/unit/${unit.id}?minimal=1`, { status: nextStatus });
        if (!res || res.error) throw new Error(res?.error || _t("no response"));
        if (inFloat) closeUnitCards();
        onRefresh?.();
      } catch (err) {
        if (hideImmediately) {
          box.hidden = false;
          if (laneCountEl && prevLaneCount !== undefined) laneCountEl.textContent = prevLaneCount;
          if (secCountEl && prevSecCount !== undefined) secCountEl.textContent = prevSecCount;
        }
        box.classList.remove("is-settling");
        btns.forEach((b) => { b.disabled = false; });
        showToast(err?.message || String(err), { tone: "error" });
      }
    };
    acts.appendChild(el("button", {
      type: "button",
      class: "b",
      onclick: () => settleStatus("done"),
    }, _t("✓ Done")));
    acts.appendChild(el("button", {
      type: "button",
      class: "b",
      title: _t("Not relevant to me — hide it"),
      onclick: () => settleStatus("dropped"),
    }, _t("⊘ Ignore")));
  }
  acts.appendChild(el("button", {
    type: "button",
    class: "b",
    title: _t("Add or remove tags"),
    onclick: () => tagEditor.toggle(),
  }, _t("🏷 Tag")));

  const more = el("div", { class: "kids", hidden: true });
  let expanding = false;
  const expandBtn = el("button", {
    type: "button",
    class: "b",
    onclick: async () => {
      if (expanding) return;
      if (!more.hidden) {
        more.hidden = true;
        expandBtn.textContent = _t("Expand");
        return;
      }
      expanding = true;
      expandBtn.disabled = true;
      try {
        const full = await api(`/api/unit/${unit.id}?depth=1`);
        if (!full || full.error) throw new Error(full?.error || _t("no response"));
        if (!more.isConnected) return;
        more.replaceChildren(
          ...(full.agent_task ? [agentTaskStatus(full.agent_task)] : []),
          ...(full.parents || []).map((p) => el("div", { class: "msg" }, el("i", {}, _t("in: ")), refChip("u", String(p.id), p.title))),
          ...(full.children || []).map((c) => unitCard(c, { depth: depth + 1, onRefresh, onTagClick })),
          ...(full.messages || []).map((m) => el("div", { class: "msg" }, el("i", {}, `${fmt(m.sent_at, LOCALE())} ${m.sender_name || ""}: `), linkedText(m.text || ""))),
        );
        more.hidden = false;
        expandBtn.textContent = _t("Collapse");
      } catch (err) {
        showToast(err?.message || String(err), { tone: "error" });
      } finally {
        expanding = false;
        expandBtn.disabled = false;
      }
    },
  }, _t("Expand"));
  acts.appendChild(expandBtn);

  box.append(acts, tagEditor.element, more);
  return box;
}

export function lane(title, count, nodes = [], opts = {}) {
  const emptyText = typeof opts === "string" ? opts : (opts.empty || _t("Nothing here."));
  const extraRight = typeof opts === "object" ? opts.headerRight : null;
  const headerLeft = el(
    "span",
    { class: "lane-title-group" },
    el("span", {}, title),
    count != null && count !== "" ? el("span", { class: "lane-count" }, String(count)) : null,
  );
  const header = extraRight
    ? el("div", { class: "lane-head" }, headerLeft, el("div", { class: "lane-head-right" }, extraRight))
    : el("div", { class: "lane-head" }, headerLeft);
  const list = Array.isArray(nodes) ? nodes.filter(Boolean) : [nodes].filter(Boolean);
  return el(
    "section",
    { class: "lane" },
    header,
    list.length ? list : el("div", { class: "empty" }, emptyText),
  );
}

export function byDay(units, key, opts = {}) {
  const out = [];
  const seen = new Set();
  for (const unit of units || []) {
    const ts = unit[key] || unit.due_at || unit.start_at;
    const d = dayKey(ts, LOCALE());
    if (d && !seen.has(d)) {
      seen.add(d);
      out.push(el("div", { class: "day" }, d));
    }
    out.push(unitCard(unit, opts));
  }
  return out;
}

export function createSkeleton(count = 3, grid = false) {
  const cards = Array.from({ length: count }, () => el("div", { class: "skel-card", "aria-hidden": "true" }));
  return el("div", { class: grid ? "skel-grid" : "skel-list", role: "status", "aria-label": _t("Loading") }, ...cards);
}

export function enhanceGrids(root, tab = state.tab) {
  if (!root || typeof window === "undefined") return;
  if (window.matchMedia?.("(max-width:1000px)").matches) return;
  root.querySelectorAll(".grid.g2, .grid.g3").forEach((grid) => {
    if (grid.dataset.rz) return;
    const cols = [...grid.children];
    const n = cols.length;
    if (n < 2) return;
    grid.dataset.rz = "1";
    grid.classList.add("resizable");
    const fr = loadColWidths(tab, n);
    const apply = () => {
      const parts = [];
      for (let i = 0; i < n; i++) {
        parts.push(`${fr[i].toFixed(3)}fr`);
        if (i < n - 1) parts.push("10px");
      }
      grid.style.gridTemplateColumns = parts.join(" ");
    };
    for (let i = 1; i < n; i++) {
      const rz = el("div", { class: "col-resizer", title: _t("Drag to resize columns") });
      grid.insertBefore(rz, cols[i]);
      rz.onmousedown = (e) => {
        e.preventDefault();
        rz.classList.add("dragging");
        document.body.style.cursor = "col-resize";
        const rect = grid.getBoundingClientRect();
        const usable = Math.max(1, rect.width - 10 * (n - 1));
        const total = fr.reduce((a, b) => a + b, 0);
        let before = 0;
        for (let k = 0; k < i - 1; k++) before += fr[k];
        const pair = fr[i - 1] + fr[i];
        const onMove = (ev) => {
          const x = Math.max(0, Math.min(usable, ev.clientX - rect.left - 10 * (i - 1)));
          let left = (x / usable) * total - before;
          left = Math.max(0.2, Math.min(pair - 0.2, left));
          fr[i - 1] = left;
          fr[i] = pair - left;
          apply();
        };
        const onUp = () => {
          rz.classList.remove("dragging");
          document.body.style.cursor = "";
          document.removeEventListener("mousemove", onMove);
          document.removeEventListener("mouseup", onUp);
          window.removeEventListener("blur", onUp);
          saveColWidths(tab, n, fr);
        };
        document.addEventListener("mousemove", onMove);
        document.addEventListener("mouseup", onUp);
        window.addEventListener("blur", onUp);
      };
    }
    apply();
  });
}

// Register renderer with float-card without creating a static import cycle.
setUnitRenderer(unitCard);
