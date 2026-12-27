// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT

// Chat view — streaming assistant workspace with Thinking box, Markdown output, and Agent API guide.

import { api as defaultApi, apiStream as defaultApiStream } from "../api.js";
import { linkedText as defaultLinkedText } from "../components/float-card.js";
import { copyText as defaultCopyText, el } from "../dom-core.js";
import { _t } from "../i18n.js";
import { renderMarkdown as defaultRenderMarkdown } from "../markdown.js";
import { scopeNow as defaultScopeNow, state } from "../state.js";

function redirectToLogin() {
  if (typeof globalThis.location !== "undefined") {
    const next = encodeURIComponent(globalThis.location.pathname + globalThis.location.search);
    globalThis.location.href = `/login?next=${next}`;
  }
}

async function postChatStream(path, body, onEvent, { signal, onResponseOpened } = {}) {
  let resp;
  try {
    resp = await fetch(path, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
      signal,
    });
  } catch (err) {
    if (err?.name !== "AbortError") err.allowFallback = true;
    throw err;
  }
  if (resp.status === 401) {
    redirectToLogin();
    const err = new Error("login required");
    err.allowFallback = false;
    throw err;
  }
  if (!resp.ok || !resp.body) {
    const err = new Error("no stream");
    err.allowFallback = resp.status === 404 || resp.status === 405;
    throw err;
  }
  onResponseOpened?.();
  const reader = resp.body.getReader();
  const dec = new TextDecoder();
  let buf = "";
  const dispatch = (record) => {
    const line = record.split("\n").find((l) => l.startsWith("data:"));
    if (!line) return;
    let ev;
    try {
      ev = JSON.parse(line.slice(5).trim());
    } catch {
      return;
    }
    onEvent?.(ev);
  };
  for (;;) {
    const { value, done } = await reader.read();
    if (done) {
      buf += dec.decode();
      break;
    }
    buf += dec.decode(value, { stream: true });
    let idx;
    while ((idx = buf.indexOf("\n\n")) >= 0) {
      dispatch(buf.slice(0, idx));
      buf = buf.slice(idx + 2);
    }
  }
  if (buf.trim()) dispatch(buf.trim());
}

function isErrorOrEmptyAssistant(m) {
  if (m.role !== "assistant") return false;
  const content = String(m.content || "").trim();
  return !content || content.startsWith("⚠");
}

export async function render(container, ctx = {}) {
  const callApi = ctx.api || defaultApi;
  const hasCustomStream = !!(ctx.apiStream && ctx.apiStream !== defaultApiStream);
  const callStream = hasCustomStream ? ctx.apiStream : postChatStream;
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
      title: t("AI tools read default scope"),
    },
    `${t("Scope")}: ${t(scopeValue === "mine" ? "For me" : "Everything")} · ${t("AI tools read default scope")}`,
  );

  const tools = el(
    "div",
    { class: "chips chat-tools", style: "justify-content:space-between;align-items:center;gap:8px;margin-bottom:8px" },
    scopePill,
    el(
      "div",
      { style: "display:flex;align-items:center;gap:8px" },
      copyStatus,
      el("button", { type: "button", class: "btn sm", onclick: copyApiGuide }, t("Copy Agent API")),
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
    style: "flex:1;min-height:38px;max-height:160px;resize:vertical",
  });
  input.value = state.chatDraft || "";
  input.oninput = () => {
    state.chatDraft = input.value;
  };

  const sendBtn = el("button", { type: "button", class: "btn primary" }, t("Send"));
  const stopBtn = el("button", { type: "button", class: "btn danger", hidden: true }, t("Stop"));
  const clearBtn = el("button", { type: "button", class: "btn ghost" }, t("Clear"));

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
        m.cost ? el("span", { class: "ago" }, `$${Number(m.cost).toFixed(4)}`) : null,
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
          m.reasoningOpen = !details.open;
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
      if (!ctx.signal?.aborted) draw();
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

    const payload = state.chat
      .filter((m) => String(m.content || "").trim() && !isErrorOrEmptyAssistant(m))
      .map((m) => ({ role: m.role, content: m.content }));
    const asst = { role: "assistant", content: "", reasoning: "", changes: [], cost: 0, status: "", streaming: true };
    state.chat.push(asst);
    scrollPinned = true;
    state.chatBusy = true;
    userStopped = false;
    activeAbort = new AbortController();
    syncControls();
    draw();
    ctx.setStatus?.(t("thinking…"));

    let responseOpened = false;
    let streamStarted = false;
    let streamDone = false;
    let streamError = null;
    let canFallback = false;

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
        if (!ctx.signal?.aborted) ctx.setStatus?.(ev.text || "");
        scheduleDraw();
      } else if (ev.type === "error") {
        streamError = ev.text || t("stream failed");
        asst.content = `${asst.content ? `${asst.content}\n\n` : ""}⚠ ${streamError}`;
        streamDone = true;
        if (!ctx.signal?.aborted) draw();
      } else if (ev.type === "done") {
        asst.status = "";
        asst.changes = Array.isArray(ev.changes) ? ev.changes : [];
        asst.cost = ev.cost || 0;
        streamDone = true;
      }
    };

    try {
      try {
        await callStream(
          "/api/chat/stream",
          { messages: payload },
          onEvent,
          { signal: activeAbort.signal, onResponseOpened: () => { responseOpened = true; } },
        );
        if (!streamDone && !userStopped) {
          streamError = t("stream ended before the assistant finished");
        }
      } catch (err) {
        if (userStopped || err?.name === "AbortError") {
          streamDone = true;
        } else if (!hasCustomStream) {
          if (!responseOpened && !streamStarted && err?.allowFallback) {
            canFallback = true;
          } else {
            streamError = err?.message || t("stream interrupted before the assistant finished");
          }
        } else if (!streamStarted && err?.message !== "login required") {
          canFallback = true;
        } else if (!streamDone) {
          streamError = err?.message || t("stream interrupted before the assistant finished");
        }
      }

      if (canFallback && !streamStarted && !responseOpened && !userStopped) {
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
      if (userStopped && !String(asst.content || "").trim() && !(asst.changes && asst.changes.length)) {
        const idx = state.chat.indexOf(asst);
        if (idx >= 0) state.chat.splice(idx, 1);
      }
      if (!ctx.signal?.aborted) {
        const doneText = asst.changes?.length
          ? t("{n} change(s) applied", { n: asst.changes.length })
          : userStopped
            ? t("Stopped")
            : streamError
              ? t("Stream error: {error}", { error: String(streamError) })
              : "";
        ctx.setStatus?.(doneText);
        syncControls();
        draw();
        const activeEl = globalThis.document?.activeElement;
        const focusInChat = !activeEl || activeEl === globalThis.document?.body || container.contains?.(activeEl);
        if (focusInChat) input.focus?.();
      }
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

  const bar = el("div", { class: "chat-bar" }, input, sendBtn, stopBtn, clearBtn);
  container.replaceChildren(el("div", { class: "chat-page" }, tools, log, bar));
}
