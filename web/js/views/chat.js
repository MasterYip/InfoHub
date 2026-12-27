// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT

// Chat view — streaming assistant workspace with Thinking box, Markdown output, and Agent API guide.

import { api as defaultApi, apiStream as defaultApiStream } from "../api.js";
import { linkedText as defaultLinkedText } from "../components/float-card.js";
import { copyText as defaultCopyText, el } from "../dom-core.js";
import { _t } from "../i18n.js";
import { renderMarkdown as defaultRenderMarkdown } from "../markdown.js";
import { scopeNow as defaultScopeNow, state } from "../state.js";

const DEMO_CHAT = [
  {
    role: "user",
    content: "What are my deadlines this week, and what's the main thing happening in MimicNet?",
  },
  {
    role: "assistant",
    cost: 0.0094,
    changes: [],
    content:
      "**This week's deadline**\n- Submit the workshop paper draft [[u:34]] — flagged as high importance in [[g:Robotics RL & Control]].\n\n"
      + "**MimicNet right now**\nThe big active thread is *MimicNet reproduction and cross-domain transfer* [[u:7]] — the group is reproducing the "
      + "motion-imitation method and checking where it transfers. Two concrete follow-ups:\n"
      + "1. Compare the two retargeting implementations and note the trade-offs [[u:12]] ([[p:Diego]])\n"
      + "2. The merge decision was made: fold the RGMT-style variant into the main repo.\n\n"
      + "Also worth a look: the action-plan-then-distill idea [[u:6]] from the world-model thread.",
  },
];

let demoSeeded = false;

function maybeSeedDemo() {
  if (demoSeeded || state.chat.length) return;
  try {
    const search = globalThis.location?.search || "";
    if (new URLSearchParams(search).get("demo") === "chat") {
      state.chat = DEMO_CHAT.map((m) => ({ ...m, changes: m.changes ? [...m.changes] : undefined }));
      demoSeeded = true;
    }
  } catch {
    // ignore malformed location in headless tests
  }
}

export async function render(container, ctx = {}) {
  maybeSeedDemo();

  const callApi = ctx.api || defaultApi;
  const callStream = ctx.apiStream || defaultApiStream;
  const t = ctx.t || _t;
  const md = ctx.renderMarkdown || defaultRenderMarkdown;
  const linkify = ctx.linkedText || defaultLinkedText;
  const copy = ctx.copyText || ((txt, btn) => defaultCopyText(txt, btn, { ok: t("✓ copied"), fail: t("Copy failed") }));
  const getScope = ctx.scopeNow || defaultScopeNow;

  const copyStatus = el("span", { class: "status", role: "status" });
  const copyApiGuide = async () => {
    const origin = globalThis.location?.origin || "http://localhost";
    const base = new URL("/api/agent/v1", origin).href;
    const guide = [
      t("Use InfoHub Agent API v1 at {base}.", { base }),
      t("If this host is local to the sender, use an address reachable from your environment."),
      t("If login is enabled, send Authorization: Bearer <INFOHUB_TOKEN>. Use a read token for queries and a write-scoped token for writes."),
      "",
      t("Start here to discover tools, JSON schemas and scopes"),
      `GET ${base}/tools`,
      `GET ${base}/context`,
      `POST ${base}/tool/<name>`,
      t("Send the arguments as a JSON object. Add ?dry_run=1 to preview writes."),
    ].join("\n");
    const ok = await copy(guide);
    copyStatus.textContent = ok ? t("✓ copied") : t("Copy failed");
  };

  const scopeValue = getScope() === "mine" ? "mine" : "all";
  const scopePill = el(
    "span",
    {
      class: "src kind-badge",
      title: scopeValue === "mine"
        ? t("Only what concerns you: @mentions, direct chats, your own messages, your names, homework and deadlines, and anything you marked as for me")
        : t("Every chat you follow"),
    },
    `${t("Scope")}: ${t(scopeValue === "mine" ? "For me" : "Everything")}`,
  );

  const tools = el(
    "div",
    { class: "chips", style: "justify-content:space-between;align-items:center;gap:8px;margin-bottom:8px" },
    scopePill,
    el(
      "div",
      { style: "display:flex;align-items:center;gap:8px" },
      copyStatus,
      el("button", { type: "button", class: "b", onclick: copyApiGuide }, t("Copy Agent API")),
    ),
  );

  const log = el("div", { class: "lane chat-log", role: "log", "aria-live": "polite" });
  let scrollPinned = true;
  log.onscroll = () => {
    scrollPinned = log.scrollHeight - log.scrollTop - log.clientHeight < 60;
  };

  let activeAbort = null;
  let userStopped = false;
  let drawQueued = false;

  const input = el("textarea", {
    id: "chat-input",
    rows: "1",
    placeholder: t("Message the assistant… (Enter)"),
    "aria-label": t("Message the assistant… (Enter)"),
    style: "flex:1;min-height:40px;max-height:160px;resize:vertical;padding:8px 10px",
  });
  input.value = state.chatDraft || "";
  input.oninput = () => {
    state.chatDraft = input.value;
  };

  const sendBtn = el("button", { type: "button", class: "btn primary", style: "height:40px;padding:0 16px" }, t("Send"));
  const stopBtn = el("button", { type: "button", class: "btn danger", hidden: true, style: "height:40px;padding:0 14px" }, "Stop");
  const clearBtn = el("button", { type: "button", class: "btn ghost", style: "height:40px;padding:0 12px" }, t("Clear"));

  const syncControls = () => {
    const busy = !!state.chatBusy;
    input.disabled = busy;
    sendBtn.hidden = busy;
    stopBtn.hidden = !busy;
    clearBtn.disabled = busy;
  };

  const draw = () => {
    const cards = state.chat.map((m) => {
      const meta = el(
        "div",
        { class: "meta" },
        el("b", { style: "color:var(--ink)" }, m.role === "user" ? t("You") : t("Assistant")),
        m.changes && m.changes.length ? el("span", { class: "tag" }, t("{n} change(s)", { n: m.changes.length })) : null,
        m.cost ? el("span", { class: "ago" }, `$${m.cost}`) : null,
        m.role === "assistant" && m.content && !m.streaming
          ? el("button", { type: "button", class: "b msg-copy", title: t("Copy reply"), onclick: (e) => copy(m.content, e.currentTarget) }, t("⧉ copy"))
          : null,
      );

      const toolStatus = m.status ? el("div", { class: "chat-tool-status" }, `↳ ${m.status}`) : null;

      let reasoning = null;
      if (m.role === "assistant" && m.reasoning) {
        const isOpen = m.reasoningOpen === true || (m.reasoningOpen === undefined && m.streaming && !m.content);
        const summary = el("summary", {}, m.streaming && !m.content ? t("Thinking…") : t("Thinking"));
        const details = el(
          "details",
          { class: "md-reasoning", open: isOpen },
          summary,
          el("div", { class: "reasoning-text", dataset: { follow: m.streaming ? "1" : "0" } }, m.reasoning),
        );
        summary.onclick = () => {
          const raf = globalThis.requestAnimationFrame || ((fn) => setTimeout(fn, 0));
          raf(() => {
            m.reasoningOpen = details.open;
          });
        };
        reasoning = details;
      }

      const bodyEl = m.role === "assistant"
        ? (m.content ? md(m.content) : el("span", { class: "status" }, m.streaming ? "…" : ""))
        : el("div", { class: "chat-text" }, linkify(m.content || ""));

      if (m.streaming && m.content) {
        bodyEl.appendChild(el("span", { class: "caret" }, "▋"));
      }

      return el("div", { class: `it${m.role === "user" ? " P2" : ""}` }, meta, toolStatus, reasoning, bodyEl);
    });

    if (!cards.length) {
      cards.push(
        el(
          "div",
          { class: "empty" },
          t("Ask about your hub, or tell me to do something — e.g. “what are my deadlines this week?”, “find todos the hub missed in the robotics group”, “connect the reward-design topic under world models”, “consolidate duplicate topic tags”, “mark unit 42 done”."),
        ),
      );
    }

    log.replaceChildren(...cards);
    log.querySelectorAll('.reasoning-text[data-follow="1"]').forEach((box) => {
      box.scrollTop = box.scrollHeight;
    });
    if (scrollPinned) log.scrollTop = log.scrollHeight;
  };

  const scheduleDraw = () => {
    if (drawQueued) return;
    drawQueued = true;
    const raf = globalThis.requestAnimationFrame || ((fn) => setTimeout(fn, 0));
    raf(() => {
      drawQueued = false;
      draw();
    });
  };

  const onTabAbort = () => {
    userStopped = true;
    activeAbort?.abort();
  };
  ctx.signal?.addEventListener?.("abort", onTabAbort, { once: true });

  const send = async () => {
    if (state.chatBusy) return;
    const text = input.value.trim();
    if (!text) return;

    state.chat.push({ role: "user", content: text });
    state.chatDraft = "";
    input.value = "";

    const payload = state.chat.map((m) => ({ role: m.role, content: m.content }));
    const asst = { role: "assistant", content: "", reasoning: "", changes: [], cost: 0, status: "", streaming: true };
    state.chat.push(asst);
    scrollPinned = true;
    state.chatBusy = true;
    userStopped = false;
    activeAbort = new AbortController();
    syncControls();
    draw();
    ctx.setStatus?.(t("thinking…"));

    let streamStarted = false;
    let streamDone = false;
    let streamError = null;

    const onEvent = (ev) => {
      if (!ev || typeof ev !== "object") return;
      streamStarted = true;
      if (ev.type === "reasoning") {
        asst.reasoning = (asst.reasoning + (ev.text || "")).slice(-6000);
        scheduleDraw();
      } else if (ev.type === "delta") {
        asst.status = "";
        asst.content += ev.text || "";
        scheduleDraw();
      } else if (ev.type === "status") {
        asst.status = ev.text || "";
        ctx.setStatus?.(ev.text || "");
        scheduleDraw();
      } else if (ev.type === "error") {
        streamError = ev.text || "stream failed";
        asst.content = `${asst.content ? `${asst.content}\n\n` : ""}⚠ ${streamError}`;
        streamDone = true;
        draw();
      } else if (ev.type === "done") {
        asst.status = "";
        asst.changes = Array.isArray(ev.changes) ? ev.changes : [];
        asst.cost = ev.cost || 0;
        streamDone = true;
      }
    };

    try {
      try {
        await callStream("/api/chat/stream", { messages: payload }, onEvent, { signal: activeAbort.signal });
        if (streamStarted && !streamDone && !userStopped) {
          streamError = "stream ended before the assistant finished";
        }
      } catch (err) {
        if (userStopped || err?.name === "AbortError") {
          streamDone = true;
        } else if (!streamStarted) {
          streamError = err;
        } else if (!streamDone) {
          streamError = "stream interrupted before the assistant finished";
        }
      }

      if (!streamStarted && !userStopped) {
        try {
          const r = await callApi("/api/chat", { messages: payload }, { signal: activeAbort.signal });
          if (r?.error) {
            asst.content = `⚠ ${r.error}`;
            streamError = r.error;
          } else {
            asst.content = r?.reply || "";
            asst.changes = Array.isArray(r?.changes) ? r.changes : [];
            asst.cost = r?.cost || 0;
            streamError = null;
          }
        } catch (err) {
          if (!userStopped && err?.name !== "AbortError") {
            streamError = err?.message || String(err);
            asst.content = `⚠ ${streamError}`;
          }
        }
      } else if (streamError && !asst.content.includes(String(streamError))) {
        asst.content = `${asst.content ? `${asst.content}\n\n` : ""}⚠ ${String(streamError)}`;
      }
    } finally {
      asst.streaming = false;
      state.chatBusy = false;
      activeAbort = null;
      const doneText = asst.changes?.length
        ? t("{n} change(s) applied", { n: asst.changes.length })
        : userStopped
          ? t("stream ended")
          : streamError
            ? t("stream ended")
            : "";
      ctx.setStatus?.(doneText);
      syncControls();
      draw();
      if (!ctx.signal?.aborted) input.focus?.();
    }
  };

  sendBtn.onclick = send;
  stopBtn.onclick = () => {
    userStopped = true;
    activeAbort?.abort();
  };
  clearBtn.onclick = () => {
    if (state.chatBusy) return;
    state.chat = [];
    state.chatDraft = "";
    input.value = "";
    draw();
  };
  input.onkeydown = (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      send();
    }
  };

  syncControls();
  draw();

  const bar = el("div", { class: "chat-bar", style: "align-items:flex-end" }, input, sendBtn, stopBtn, clearBtn);
  container.replaceChildren(el("div", {}, tools, log, bar));
}
