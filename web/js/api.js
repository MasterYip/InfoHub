// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
// API client with viewer-mode snapshot fallback, 401 redirect, and SSE streaming.

import { now } from "./dom-core.js";
import { _t } from "./i18n.js";
import { state } from "./state.js";

export function viewerApi(path, body) {
  if (body) return Promise.resolve({ error: _t("Viewer is read-only.") });
  const data = state.viewerData || { units: [], messages: {}, views: [], tags: [], graph: { nodes: [], edges: [] } };
  const base = globalThis.location?.href || "http://localhost/";
  const url = new URL(path, base);
  const p = url.pathname;
  const q = url.searchParams;

  if (p === "/api/views") return Promise.resolve(data.views || []);
  if (p === "/api/tags") return Promise.resolve(data.tags || []);

  const unitMatch = p.match(/^\/api\/unit\/(\d+)$/);
  if (unitMatch) {
    const id = Number(unitMatch[1]);
    const unit = (data.units || []).find((item) => item.id === id);
    if (!unit) return Promise.resolve({ error: _t("Unit not included in this snapshot.") });
    const byId = new Map((data.units || []).map((item) => [item.id, item]));
    return Promise.resolve({
      ...unit,
      parents: unit.parents || [],
      children: (unit.children_ids || []).map((cid) => byId.get(cid)).filter(Boolean),
      messages: (unit.message_ids || []).map((mid) => data.messages?.[mid]).filter(Boolean),
    });
  }

  if (p !== "/api/units" && p !== "/api/graph") {
    return Promise.resolve({ error: _t("Not available in Viewer.") });
  }

  const tags = (q.get("tags") || "").split(",").filter(Boolean);
  const kinds = (q.get("kind") || "").split(",").filter(Boolean);
  const status = q.get("status") || "";
  const needle = (q.get("q") || "").trim().toLocaleLowerCase();
  const days = Number(q.get("days") || 0);
  const groups = {};
  for (const tag of tags) {
    const ns = tag.split(":", 1)[0];
    (groups[ns] ||= []).push(tag);
  }

  const matches = (u) => {
    if (kinds.length && !kinds.includes(u.kind)) return false;
    if (status && status !== "all") {
      const allowed = status.split(",").filter(Boolean);
      if (allowed.length && !allowed.includes(u.status)) return false;
    } else if (!status && u.status === "dropped") {
      return false;
    }
    const hay = `${u.title || ""} ${u.summary || ""}`.toLocaleLowerCase();
    if (needle && !needle.split(/\s+/).every((word) => hay.includes(word))) return false;
    if (days && (u.last_activity_at || 0) < now() - days * 86400) return false;
    const own = new Set(u.tags || []);
    return Object.values(groups).every((list) => list.some((tag) => own.has(tag)));
  };

  const units = (data.units || []).filter(matches);
  const order = q.get("order") || "activity";
  const sortValue = (u) => {
    if (order === "title") return String(u.title || "").toLocaleLowerCase();
    if (order === "messages") return -(u.n_messages || 0);
    if (order === "children") return -(u.n_children || 0);
    if (order === "descendants") return -(u.n_descendants || 0);
    if (order === "created") return -(u.created_at || 0);
    if (order === "due") return u.due_at || u.start_at || Number.MAX_SAFE_INTEGER;
    if (order === "oldest") return u.last_activity_at || u.updated_at || Number.MAX_SAFE_INTEGER;
    return -(u.last_activity_at || u.updated_at || 0);
  };
  units.sort((a, b) => {
    const av = sortValue(a);
    const bv = sortValue(b);
    return av < bv ? -1 : av > bv ? 1 : a.id - b.id;
  });

  const limit = Math.max(1, Math.min(1000, Number(q.get("limit") || 400)));
  if (p === "/api/units") return Promise.resolve(units.slice(0, limit));

  const ids = new Set(units.slice(0, limit).map((u) => u.id));
  const graph = data.graph || { nodes: [], edges: [] };
  return Promise.resolve({
    ...graph,
    nodes: (graph.nodes || []).filter((n) => ids.has(n.id)),
    edges: (graph.edges || []).filter((e) => ids.has(e.source) && ids.has(e.target)),
    matched_count: ids.size,
    context_count: 0,
  });
}

function redirectToLogin() {
  if (typeof globalThis.location !== "undefined") {
    const next = encodeURIComponent(globalThis.location.pathname + globalThis.location.search);
    globalThis.location.href = `/login?next=${next}`;
  }
}

export async function api(path, body, { signal } = {}) {
  if (state.viewerMode) return viewerApi(path, body);
  const init = body !== undefined
    ? {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
        signal,
      }
    : { signal };
  const resp = await fetch(path, init);
  if (resp.status === 401) {
    redirectToLogin();
    throw new Error("login required");
  }
  const ctype = resp.headers.get("content-type") || "";
  if (ctype.includes("json")) return resp.json();
  return resp.text();
}

export async function apiStream(path, body, onEvent, { signal } = {}) {
  const resp = await fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
    signal,
  });
  if (resp.status === 401) {
    redirectToLogin();
    throw new Error("login required");
  }
  if (!resp.ok || !resp.body) throw new Error("no stream");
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

export async function checkHealth() {
  if (state.viewerMode) return { ok: true, viewer: true };
  const resp = await fetch("/api/health", { cache: "no-store" });
  return resp.json();
}

export async function getSyncState() {
  return api("/api/poll");
}

export async function triggerSync() {
  return api("/api/poll", {});
}

export async function saveUnit(id, changes) {
  const result = await api(`/api/unit/${id}`, changes);
  if (result?.error) throw new Error(result.error);
  return result;
}
