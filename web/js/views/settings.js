// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT

// Settings view — appearance presets, backups, ARK, agent tasks, schedules, general config, VIPs, defaults & chats.

import { api as defaultApi } from "../api.js";
import { arkLink } from "../components/ark-push.js";
import { agentTaskStatus as defaultAgentTaskStatus, lane as defaultLane } from "../components/unit-card.js";
import { el, fmt, srcBadge } from "../dom-core.js";
import { LOCALE, _t, arkError, arkWord } from "../i18n.js";
import { setServerScope } from "../state.js";
import {
  DENSITIES as DEFAULT_DENSITIES,
  PRESETS as DEFAULT_PRESETS,
  getDensity,
  getPreset,
  getTheme,
  setDensity,
  setPreset,
  setTheme,
} from "../theme.js";

const DEFAULT_THEME_API = {
  getTheme, setTheme, getPreset, setPreset, getDensity, setDensity,
  PRESETS: DEFAULT_PRESETS, DENSITIES: DEFAULT_DENSITIES,
};

const CHAT_FILTER_KEYS = [
  ["all", "All"], ["groups", "Groups"], ["direct", "Direct"], ["active", "Active 30d"],
  ["muted", "Muted"], ["watch", "Watch"], ["store", "Store"], ["digest", "Digest"], ["ignore", "Ignore"],
];

const CHAT_POLICIES = [
  ["watch", "Watch (AI reads)", "Watch"],
  ["store", "Store (searchable)", "Store"],
  ["digest", "Digest only", "Digest"],
  ["ignore", "Ignore (policy)", "Ignore"],
];

const NUMBER_CONSTRAINTS = {
  "hub.backup.interval_days": { min: "1", max: "3650", step: "1" },
  "hub.poll_minutes": { min: "1", step: "1" },
  "hub.retention_days": { min: "0", step: "1" },
  "ai.daily_budget_usd": { min: "0", step: "any" },
  "ai.interval_minutes": { min: "1", step: "1" },
  "apps.reminders.todo_lead_hours": { min: "0", step: "1" },
  "apps.reminders.event_lead_minutes": { min: "0", step: "1" },
  segment_max_messages: { min: "1", step: "1" },
};

const sectionOpen = { agent: false, ark: false };

const openUnitFromButton = (ctx, id, label, style = "padding:0;text-align:left;color:var(--link);font-weight:var(--fw-medium)") => (
  id && ctx.openUnit
    ? el("button", { type: "button", style, onclick: (e) => {
        const r = e.currentTarget.getBoundingClientRect();
        ctx.openUnit(id, { x: r.left, y: r.bottom });
      } }, label)
    : el("span", {}, label)
);

const errorCard = (msg) => el("div", { class: "it P0", role: "alert" }, el("div", { class: "msg" }, msg));
const errText = (err) => String(err?.message || err);

export async function render(container, ctx = {}) {
  const callApi = ctx.api || defaultApi;
  const t = ctx.t || _t;
  const fmtTs = ctx.fmt || ((ts) => fmt(ts, LOCALE()));
  const badge = ctx.srcBadge || srcBadge;
  const makeLane = ctx.lane || defaultLane;
  const renderAgentStatus = ctx.agentTaskStatus || defaultAgentTaskStatus;
  const themeApi = ctx.theme || DEFAULT_THEME_API;
  const aborted = () => !!ctx.signal?.aborted;
  const notify = (msg, tone = "info") => {
    ctx.setStatus?.(msg);
    if (tone === "error" || tone === "ok") ctx.toast?.(msg, { tone });
  };
  const runAction = async (controls, fn, onError) => {
    const list = (Array.isArray(controls) ? controls : [controls]).filter(Boolean);
    list.forEach((c) => { c.disabled = true; });
    try {
      return await fn();
    } catch (err) {
      if (err?.name !== "AbortError" && !aborted()) {
        onError ? onError(err) : notify(errText(err), "error");
      }
      return undefined;
    } finally {
      list.forEach((c) => { c.disabled = false; });
    }
  };
  const postJson = async (url, body) => {
    const res = await callApi(url, body);
    if (res?.error) throw new Error(res.error);
    return res;
  };

  const [cfgRes, chansRes, schedRes] = await Promise.allSettled([
    callApi("/api/settings", undefined, { signal: ctx.signal }),
    callApi("/api/channels?days=30", undefined, { signal: ctx.signal }),
    callApi("/api/schedules", undefined, { signal: ctx.signal }),
  ]);
  if (aborted()) return;
  if (cfgRes.status === "rejected") throw cfgRes.reason;

  const cfg = cfgRes.value || {};
  cfg.values = cfg.values || {};
  cfg.restart_needed_for = Array.isArray(cfg.restart_needed_for) ? cfg.restart_needed_for : [];

  let chansError = chansRes.status === "rejected"
    ? errText(chansRes.reason || t("Failed to load chats."))
    : (chansRes.value?.error ? String(chansRes.value.error) : null);
  let chans = chansRes.status === "fulfilled" && Array.isArray(chansRes.value) ? chansRes.value : [];

  let schedError = schedRes.status === "rejected"
    ? errText(schedRes.reason || t("Failed to load schedules."))
    : (schedRes.value?.error ? String(schedRes.value.error) : null);
  let schedules = schedRes.status === "fulfilled" && Array.isArray(schedRes.value) ? schedRes.value : [];

  let refreshBackups = null;
  const save = async (key, value) => {
    try {
      const result = await postJson("/api/settings", { [key]: value });
      if (key !== "ai.api_key" && key !== "ark.token") cfg.values[key] = result?.saved?.[key] ?? value;
      if (!aborted()) {
        notify(t("saved {key}", { key }), "ok");
        if (key.startsWith("hub.backup.") && refreshBackups) await refreshBackups().catch(() => {});
      }
      return result || true;
    } catch (err) {
      if (!aborted()) notify(errText(err), "error");
      return false;
    }
  };

  const makeField = (key, label, type = "text", { placeholder = "", wide = false } = {}) => {
    const v = cfg.values[key];
    const inp = el("input", {
      id: `f_${key}`,
      type: type === "bool" ? "checkbox" : type,
      placeholder: placeholder || (type === "password" ? (cfg.api_key_configured ? t("Configured") : t("API key")) : ""),
      style: type === "bool" ? "width:auto" : wide ? "width:min(360px,100%)" : "width:170px",
      "aria-label": label,
    });
    if (type === "bool") inp.checked = !!v;
    else inp.value = Array.isArray(v) ? v.join(", ") : (v ?? "");
    if (type === "password") inp.autocomplete = "new-password";
    const rule = NUMBER_CONSTRAINTS[key];
    if (rule) Object.assign(inp, rule);
    inp.onchange = () => {
      if (inp.reportValidity && !inp.reportValidity()) return;
      let out = type === "bool" ? inp.checked : inp.value;
      if (type === "password" && !String(out).trim()) return;
      if (type === "number") out = Number(out);
      if (Array.isArray(v) || key.endsWith("names") || key.endsWith("policies")) {
        out = String(out).split(/[,，]/).map((x) => x.trim()).filter(Boolean);
      }
      return runAction(inp, async () => {
        const ok = await save(key, out);
        if (aborted()) return;
        if (!ok) {
          if (type === "bool") inp.checked = !!cfg.values[key];
          else inp.value = Array.isArray(cfg.values[key]) ? cfg.values[key].join(", ") : (cfg.values[key] ?? "");
        } else if (type === "password") {
          inp.value = ""; inp.placeholder = t("Configured"); cfg.api_key_configured = true;
        }
      });
    };
    const restart = cfg.restart_needed_for.includes(key) ? el("span", { class: "tag" }, t("restart")) : null;
    return el("tr", {}, el("td", {}, label), el("td", {}, inp), el("td", { style: "width:1%;white-space:nowrap" }, restart));
  };

  // ---- 1. Appearance (Light/Dark, 6 presets, Density) ----
  const appearanceBox = el("div", { class: "settings-appearance-box" });
  const paintAppearance = () => {
    const curTheme = themeApi.getTheme();
    const curPreset = themeApi.getPreset();
    const curDensity = themeApi.getDensity();
    const presets = Array.isArray(themeApi.PRESETS) ? themeApi.PRESETS : DEFAULT_PRESETS;
    const densities = Array.isArray(themeApi.DENSITIES) ? themeApi.DENSITIES : DEFAULT_DENSITIES;
    appearanceBox.replaceChildren(
      el("div", { class: "fp-group" },
        el("div", { class: "fp-label" }, t("Theme")),
        el("div", { class: "fp-row" }, ...[["light", "Light"], ["dark", "Dark"]].map(([val, lbl]) => el(
          "button", { type: "button", class: `chip${curTheme === val ? " on" : ""}`, "aria-pressed": String(curTheme === val),
            onclick: () => { themeApi.setTheme(val); paintAppearance(); } }, t(lbl))))),
      el("div", { class: "fp-group" },
        el("div", { class: "fp-label" }, t("Style preset")),
        el("div", { class: "preset-grid" }, ...presets.map((preset) => el(
          "button", { type: "button", class: `preset-btn${curPreset === preset.id ? " on" : ""}`,
            dataset: { presetId: preset.id }, "aria-pressed": String(curPreset === preset.id),
            onclick: () => { themeApi.setPreset(preset.id); paintAppearance(); } },
          el("strong", {}, t(preset.label)), el("span", {}, t(preset.desc)))))),
      el("div", { class: "fp-group", style: "margin-bottom:0" },
        el("div", { class: "fp-label" }, t("Density")),
        el("div", { class: "fp-row" }, ...densities.map((d) => el(
          "button", { type: "button", class: `chip${curDensity === d ? " on" : ""}`,
            dataset: { density: d }, "aria-pressed": String(curDensity === d),
            onclick: () => { themeApi.setDensity(d); paintAppearance(); } }, t(d[0].toUpperCase() + d.slice(1)))))),
    );
  };
  paintAppearance();

  // ---- 2. Database Backups (5s poll, aborted cleanly on ctx.signal) ----
  const backupTable = el("table", { class: "kv" },
    makeField("hub.backup.enabled", t("Automatic database backups"), "bool"),
    makeField("hub.backup.interval_days", t("Back up every N days"), "number"));
  const backupInfo = el("div", { id: "backup-info", class: "status", style: "margin:6px 0;line-height:1.5" }, t("Checking backups…"));
  const backupBtn = el("button", { id: "backup-now", type: "button", class: "b", onclick: async () => {
    backupBtn.disabled = true;
    try {
      await postJson("/api/backups", {});
      if (!aborted()) await refreshBackups?.();
    } catch (err) {
      if (!aborted()) {
        notify(err?.message ? errText(err) : t("Could not request a database backup."), "error");
        backupBtn.textContent = t("Back up now");
      }
    } finally {
      if (backupBtn.textContent === t("Back up now")) backupBtn.disabled = false;
    }
  } }, t("Back up now"));
  refreshBackups = async () => {
    const b = await callApi("/api/backups", undefined, { signal: ctx.signal });
    if (aborted()) return;
    if (!b || typeof b !== "object" || b.error) {
      backupInfo.textContent = b?.error || t("Restart Info Hub to load database backup support.");
      return;
    }
    const latest = b.last_backup;
    backupBtn.disabled = !!(b.running || b.queued);
    backupBtn.textContent = b.running ? t("Backing up…") : b.queued ? t("Backup queued…") : t("Back up now");
    backupInfo.replaceChildren(...[
      el("div", {}, latest
        ? t("Last verified backup: {at} · {mb} MB", { at: fmtTs(latest.completed_at), mb: (latest.bytes / 1048576).toFixed(1) })
        : t("No verified backup yet.")),
      el("div", {}, b.enabled
        ? (b.next_due_at ? t("Next due: {at}", { at: fmtTs(b.next_due_at) }) : t("First automatic backup is due now."))
        : t("Automatic backups are paused.")),
      b.directory ? el("div", { style: "overflow-wrap:anywhere" }, t("Location: ") + b.directory) : null,
      el("div", {}, t("{n} completed copies kept. Backups are not automatically deleted.", { n: b.copies ?? 0 })),
      b.last_error ? el("div", { class: "it P0", style: "margin-top:6px" }, t("Last backup failed: ") + b.last_error) : null,
    ].filter(Boolean));
  };
  const onBackupErr = (err) => {
    if (err?.name !== "AbortError" && !aborted()) backupInfo.textContent = t("Could not refresh backup status.");
  };
  await refreshBackups().catch(onBackupErr);
  const backupTimer = setInterval(() => {
    if (aborted() || !backupInfo.isConnected) { clearInterval(backupTimer); return; }
    if (!globalThis.document?.hidden) refreshBackups().catch(onBackupErr);
  }, 5000);
  ctx.signal?.addEventListener?.("abort", () => clearInterval(backupTimer), { once: true });

  // ---- 3. ARK Integration ----
  const arkTokenInput = el("input", { id: "f_ark.token", type: "password", autocomplete: "new-password",
    style: "width:min(280px,100%)", "aria-label": t("Inbox push token") });
  const arkSaveTokenBtn = el("button", { type: "button", class: "b" }, t("Save"));
  const arkRemoveTokenBtn = el("button", { type: "button", class: "b" }, t("Remove token"));
  const paintArkToken = (info) => {
    cfg.ark_token = info || { set: false, last4: "" };
    arkTokenInput.placeholder = cfg.ark_token.set ? t("Configured · …{last4}", cfg.ark_token) : t("Paste the arki_ token from ARK");
    arkRemoveTokenBtn.hidden = !cfg.ark_token.set;
  };
  const updateArkToken = (payload, clearInput) => runAction([arkSaveTokenBtn, arkRemoveTokenBtn], async () => {
    try {
      const result = await postJson("/api/settings", { "ark.token": payload });
      if (clearInput) arkTokenInput.value = "";
      if (!aborted()) { paintArkToken(result?.ark_token); notify(t("saved {key}", { key: "ark.token" }), "ok"); }
    } catch (err) {
      if (clearInput) arkTokenInput.value = "";
      throw err;
    }
  });
  const submitArkToken = () => { const v = arkTokenInput.value.trim(); if (v) return updateArkToken(v, true); };
  arkSaveTokenBtn.onclick = submitArkToken;
  arkTokenInput.onkeydown = (e) => { if (e.key === "Enter") { e.preventDefault(); submitArkToken(); } };
  arkRemoveTokenBtn.onclick = () => updateArkToken(null, false);
  paintArkToken(cfg.ark_token);

  const arkTable = el("table", { class: "kv" },
    makeField("ark.url", t("ARK server URL"), "url", { placeholder: "https://ark.example.com", wide: true }),
    el("tr", {}, el("td", {}, t("Inbox push token")), el("td", {},
      el("div", { style: "display:flex;gap:6px;flex-wrap:wrap;align-items:center" }, arkTokenInput, arkSaveTokenBtn, arkRemoveTokenBtn),
      el("div", { class: "status", style: "margin-top:4px" }, t("The token is stored encrypted on this computer and never shown again. Create one in ARK under Settings > Agent access > Inbox push tokens."))), el("td", {})),
    makeField("ark.project", t("ARK project id"), "text", { placeholder: t("Empty = your personal ARK Inbox"), wide: true }),
    makeField("ark.mentions", t("@ARK from my chats"), "bool"));
  const arkResult = el("div", { class: "status", role: "status", style: "margin:6px 0" });
  const arkTestBtn = el("button", { type: "button", class: "b", onclick: () => {
    arkResult.style.color = ""; arkResult.textContent = t("Testing…");
    return runAction(arkTestBtn, async () => {
      const r = await callApi("/api/ark/test", {});
      if (!r || r.error) throw new Error(r?.error ? arkError(r.error) : t("no response"));
      if (aborted()) return;
      arkResult.textContent = t("Connected as {user} · token “{label}” · {per_minute}/min, {per_day}/day", {
        user: r.user || "?", label: r.label || "?", per_minute: r.limits?.per_minute ?? "?", per_day: r.limits?.per_day ?? "?",
      });
    }, (err) => { arkResult.style.color = "var(--sem-error)"; arkResult.textContent = errText(err); });
  } }, t("Test connection"));
  const arkList = el("div", {});
  const refreshArk = async () => {
    const d = await callApi("/api/ark/pushes?limit=30", undefined, { signal: ctx.signal });
    if (aborted()) return;
    if (d?.error) { arkList.replaceChildren(errorCard(String(d.error))); return; }
    const rows = Array.isArray(d?.pushes) ? d.pushes : [];
    arkList.replaceChildren(...(rows.length ? rows.map((p) => el("div", { class: "it" },
      el("div", { class: "meta" }, p.source ? badge(p.source) : null, el("b", { style: "color:var(--ink)" }, p.channel_name || ""),
        p.sender_name || "",
        el("span", { class: `src ${p.status === "pushed" ? "s-ok" : p.status === "failed" ? "s-err" : "s-wait"}` }, arkWord(p.status)),
        p.ark_status ? el("span", { class: "status" }, t("ARK status: {status}", { status: arkWord(p.ark_status) })) : null,
        arkLink(p.web_url)),
      p.title ? el("div", { class: "title" }, p.title) : null,
      el("div", { class: "msg" }, p.text || ""),
      p.error ? el("div", { class: "status" }, arkError(p.error)) : null,
      ["failed", "retry", "ignored"].includes(p.status)
        ? el("div", { class: "acts" }, el("button", { type: "button", class: "b",
            onclick: (e) => runAction(e.currentTarget, async () => {
              await postJson("/api/ark/retry", { id: p.id });
              if (!aborted()) await refreshArk();
            }) }, t("Retry")))
        : null,
    )) : [el("div", { class: "status" }, t("No @ARK messages yet."))]));
  };
  await refreshArk().catch((err) => {
    if (err?.name !== "AbortError" && !aborted()) arkList.replaceChildren(errorCard(errText(err)));
  });
  const arkDetails = el("details", { class: "agent-section", open: sectionOpen.ark },
    el("summary", {}, t("ARK")), arkTable,
    el("div", { style: "display:flex;gap:8px;margin-top:8px" }, arkTestBtn,
      el("button", { type: "button", class: "b", onclick: () => refreshArk().catch((e) => { if (e?.name !== "AbortError" && !aborted()) notify(errText(e), "error"); }) }, t("Refresh"))),
    arkResult,
    el("div", { class: "status", style: "margin:6px 0" }, t("Start a message in a synced chat with @ARK to send it to your ARK Inbox. Only messages from your own account are sent.")),
    el("div", { class: "day" }, t("Recent @ARK messages")), arkList);
  arkDetails.ontoggle = () => { sectionOpen.ark = arkDetails.open; };

  // ---- 4. Local Agent Tasks (Codex) ----
  const sandboxSel = el("select", { id: "agent-permissions", "aria-label": t("Agent permissions"),
    onchange: () => runAction(sandboxSel, async () => {
      if (!(await save("agent_tasks.sandbox", sandboxSel.value)) && !aborted()) {
        sandboxSel.value = cfg.values["agent_tasks.sandbox"] || "workspace-write";
      }
    }) },
    ...[["read-only", "Read only"], ["workspace-write", "Workspace"], ["danger-full-access", "Full Access"]].map(([val, lbl]) => el("option", { value: val }, t(lbl))));
  sandboxSel.value = cfg.values["agent_tasks.sandbox"] || "workspace-write";
  const agentTable = el("table", { class: "kv" },
    makeField("agent_tasks.enabled", t("@infohub tasks from me"), "bool"),
    makeField("agent_tasks.workspace", t("Agent working directory"), "text", { placeholder: t("Separate temporary folder per task"), wide: true }),
    makeField("agent_tasks.codex_command", t("Codex executable"), "text", { placeholder: "codex", wide: true }),
    el("tr", {}, el("td", {}, t("Agent permissions")), el("td", {}, sandboxSel), el("td", {})));
  const agentList = el("div", { style: "margin-top:8px" });
  const refreshAgentTasks = async () => {
    const tasks = await callApi("/api/agent-tasks", undefined, { signal: ctx.signal });
    if (aborted()) return;
    const rows = Array.isArray(tasks) ? tasks : [];
    agentList.replaceChildren(...(rows.length ? rows.map((task) => el("div", { class: "it" },
      openUnitFromButton(ctx, task.unit_id, String(task.prompt || "").slice(0, 100)),
      renderAgentStatus(task))) : [el("div", { class: "status" }, t("No agent tasks"))]));
  };
  await refreshAgentTasks().catch(() => { if (!aborted()) agentList.textContent = t("No agent tasks"); });
  const agentDetails = el("details", { class: "agent-section", open: sectionOpen.agent },
    el("summary", {}, t("Local agent tasks")), agentTable,
    el("div", { style: "margin-top:8px" }, el("button", { type: "button", class: "b", onclick: () => refreshAgentTasks().catch(() => {}) }, t("Refresh tasks"))),
    agentList);
  agentDetails.ontoggle = () => { sectionOpen.agent = agentDetails.open; };

  // ---- 5. Scheduled Assistant Tasks (Full CRUD) ----
  const schedList = el("div", { style: "margin-top:8px" });
  const schedId = el("input", { type: "hidden" });
  const schedName = el("input", { placeholder: t("Schedule name"), style: "width:100%" });
  const schedMode = el("select", { style: "width:100%", "aria-label": t("Schedule mode"),
    title: t("Daily times use the hub timezone; intervals start after the previous run finishes.") },
    el("option", { value: "daily" }, t("Daily")), el("option", { value: "interval" }, t("Interval")));
  const schedTime = el("input", { type: "time", value: "09:00", style: "width:100%", "aria-label": t("Daily time") });
  const schedInterval = el("input", { type: "number", min: "1", max: "10080", step: "1", value: "60", style: "width:100%", "aria-label": t("Interval minutes") });
  const schedPrompt = el("textarea", { placeholder: t("Prompt sent to the assistant…"), rows: "3", style: "width:100%" });
  const schedEnabled = el("input", { type: "checkbox", checked: true });
  const schedModeLabel = el("span", { class: "status" }, t("at"));
  const schedTiming = el("span", {}, schedTime);
  const schedSaveBtn = el("button", { type: "button", class: "btn primary sm" }, t("Save schedule"));
  const schedCancelBtn = el("button", { type: "button", class: "btn ghost sm" }, t("Clear form"));

  const syncSchedForm = () => {
    const daily = schedMode.value === "daily";
    schedModeLabel.textContent = daily ? t("at") : t("Every");
    schedTiming.replaceChildren(daily ? schedTime : schedInterval);
    if (!daily) schedTiming.appendChild(el("span", { class: "status" }, t(" minutes")));
  };
  const resetSchedForm = () => {
    schedId.value = ""; schedName.value = ""; schedMode.value = "daily"; schedTime.value = "09:00";
    schedInterval.value = "60"; schedPrompt.value = ""; schedEnabled.checked = true;
    schedSaveBtn.textContent = t("Save schedule"); syncSchedForm();
  };
  schedMode.onchange = syncSchedForm;
  schedCancelBtn.onclick = resetSchedForm;

  let reloadSchedules;
  const paintSchedules = () => {
    if (schedError) { schedList.replaceChildren(errorCard(schedError)); return; }
    if (!schedules.length) { schedList.replaceChildren(el("div", { class: "empty" }, t("No custom schedules yet."))); return; }
    schedList.replaceChildren(...schedules.map((s) => {
      const timing = s.mode === "daily" ? t("daily at {time}", { time: s.daily_time }) : t("every {n} min", { n: s.interval_minutes });
      return el("div", { class: "it" },
        el("div", { class: "meta" }, el("b", { style: "color:var(--ink)" }, s.name),
          el("span", { class: "tag" }, s.enabled ? timing : t("paused")),
          el("span", {}, s.last_status || t("never")),
          el("span", { class: "ago" }, s.last_run ? t("last {at}", { at: fmtTs(s.last_run) }) : t("not run yet"))),
        el("div", { class: "msg", style: "white-space:pre-wrap;overflow-wrap:anywhere" }, s.prompt || ""),
        s.next_run ? el("div", { class: "status" }, t("next {at}", { at: fmtTs(s.next_run) })) : null,
        s.last_error ? el("div", { class: "status", style: "color:var(--sem-warn);overflow-wrap:anywhere" }, s.last_error) : null,
        el("div", { class: "acts" },
          el("button", { type: "button", class: "b", onclick: () => {
            schedId.value = String(s.id); schedName.value = s.name || ""; schedMode.value = s.mode === "interval" ? "interval" : "daily";
            schedTime.value = s.daily_time || "09:00"; schedInterval.value = String(s.interval_minutes || 60);
            schedPrompt.value = s.prompt || ""; schedEnabled.checked = !!s.enabled;
            schedSaveBtn.textContent = t("Update schedule"); syncSchedForm(); schedName.focus?.();
          } }, t("Edit")),
          el("button", { type: "button", class: "b", onclick: (e) => runAction(e.currentTarget, async () => {
            await postJson("/api/schedules", { id: s.id, name: s.name, mode: s.mode, daily_time: s.daily_time,
              interval_minutes: s.interval_minutes, prompt: s.prompt, enabled: !s.enabled });
            if (!aborted()) await reloadSchedules();
          }) }, s.enabled ? t("Pause") : t("Enable")),
          el("button", { type: "button", class: "b", onclick: (e) => {
            if (globalThis.confirm && !globalThis.confirm(t('Delete schedule "{name}"?', { name: s.name }))) return;
            return runAction(e.currentTarget, async () => {
              await postJson("/api/schedules", { delete: s.id });
              if (aborted()) return;
              if (String(schedId.value) === String(s.id)) resetSchedForm();
              await reloadSchedules();
            });
          } }, t("Delete"))));
    }));
  };
  reloadSchedules = async () => {
    try {
      const next = await callApi("/api/schedules", undefined, { signal: ctx.signal });
      if (aborted()) return;
      if (next?.error) throw new Error(next.error);
      schedError = null;
      schedules = Array.isArray(next) ? next : [];
      paintSchedules();
    } catch (err) {
      if (err?.name !== "AbortError" && !aborted()) { schedError = errText(err); paintSchedules(); }
    }
  };
  schedSaveBtn.onclick = () => {
    if (!schedName.value.trim() || !schedPrompt.value.trim()) { notify(t("Name and prompt are required."), "error"); return; }
    if (schedMode.value === "interval" && schedInterval.reportValidity && !schedInterval.reportValidity()) return;
    const body = { name: schedName.value.trim(), mode: schedMode.value, daily_time: schedTime.value,
      interval_minutes: Number(schedInterval.value), prompt: schedPrompt.value.trim(), enabled: schedEnabled.checked };
    if (schedId.value) body.id = Number(schedId.value);
    return runAction(schedSaveBtn, async () => {
      await postJson("/api/schedules", body);
      if (aborted()) return;
      await reloadSchedules(); resetSchedForm(); notify(t("schedule saved"), "ok");
    });
  };
  const schedForm = el("div", { class: "it schedule-form" }, schedId,
    el("div", { class: "schedule-grid" },
      el("label", { class: "schedule-field" }, el("span", { class: "schedule-label" }, t("Name")), schedName),
      el("div", { class: "schedule-field" }, el("span", { class: "schedule-label" }, t("When")),
        el("div", { class: "schedule-when" }, schedMode, el("div", { class: "schedule-timing" }, schedModeLabel, schedTiming))),
      el("label", { class: "schedule-field schedule-field-wide" }, el("span", { class: "schedule-label" }, t("Prompt")), schedPrompt)),
    el("div", { class: "schedule-actions" }, el("label", { class: "schedule-toggle" }, schedEnabled, t("Enabled")), schedSaveBtn, schedCancelBtn));
  syncSchedForm(); paintSchedules();

  // ---- 6. General Settings ----
  const namesChips = el("div", { class: "chips", style: "margin-bottom:6px" });
  const nameInput = el("input", { id: "f_me.names", placeholder: t("Add a name or nickname…"), style: "width:190px" });
  const currentNames = () => (Array.isArray(cfg.values["me.names"]) ? cfg.values["me.names"] : []);
  const showNameSaved = (res) => {
    const rescanned = res && typeof res === "object" ? res.rescan : null;
    notify(t("saved my names") + (rescanned ? t(" · re-scanned {mentions} messages, {for_me} units for me", rescanned) : ""), "ok");
  };
  const paintNames = () => {
    const names = currentNames();
    namesChips.replaceChildren(...(names.length ? names.map((name) => el("span", { class: "chip" }, name,
      el("button", { type: "button", class: "b", title: t("Remove {name}", { name }), style: "margin-left:4px;padding:0 5px;height:18px",
        onclick: (e) => runAction(e.currentTarget, async () => {
          const r = await save("me.names", currentNames().filter((x) => x !== name));
          if (r && !aborted()) { paintNames(); showNameSaved(r); }
        }) }, "×")))
      : [el("span", { class: "status" }, t("No names yet"))]));
  };
  const addNames = async () => {
    const incoming = nameInput.value.split(/[,，;；\n]/).map((x) => x.trim()).filter(Boolean);
    if (!incoming.length) return;
    const next = [...currentNames()];
    const seen = new Set(next.map((x) => x.toLowerCase()));
    for (const item of incoming) if (!seen.has(item.toLowerCase())) { next.push(item); seen.add(item.toLowerCase()); }
    const res = await save("me.names", next);
    if (!res || aborted()) return;
    nameInput.value = ""; nameInput.focus?.(); paintNames(); showNameSaved(res);
  };
  nameInput.onkeydown = (e) => { if (e.key === "Enter") { e.preventDefault(); addNames(); } };
  paintNames();

  const scopeSel = el("select", { id: "f_apps.today_scope", "aria-label": t("Today shows"),
    onchange: () => runAction(scopeSel, async () => {
      if (!(await save("apps.today_scope", scopeSel.value))) {
        if (!aborted()) scopeSel.value = cfg.values["apps.today_scope"] === "all" ? "all" : "mine";
        return;
      }
      if (!aborted()) setServerScope(scopeSel.value);
    }) }, el("option", { value: "mine" }, t("For me")), el("option", { value: "all" }, t("Everything")));
  scopeSel.value = cfg.values["apps.today_scope"] === "all" ? "all" : "mine";

  const generalTable = el("table", { class: "kv" },
    el("tr", {}, el("td", {}, t("My names (for @mentions)")), el("td", {}, namesChips,
      el("div", { style: "display:flex;gap:6px" }, nameInput, el("button", { type: "button", class: "b", onclick: addNames }, t("Add"))),
      el("div", { class: "status", style: "margin-top:4px" }, t("Add every name or nickname people use to @mention you — this also drives the For me filter."))), el("td", {})),
    el("tr", {}, el("td", {}, t("Today shows")), el("td", {}, scopeSel,
      el("div", { class: "status", style: "margin-top:4px" }, t("Default until you pick For me / Everything at the top of Today on this device."))), el("td", {})),
    makeField("hub.poll_minutes", t("Sync every N minutes"), "number"),
    ...(Object.prototype.hasOwnProperty.call(cfg.values, "hub.retention_days") ? [makeField("hub.retention_days", t("Retention (days)"), "number")] : []),
    makeField("ai.enabled", t("AI organizing"), "bool"),
    makeField("ai.model", t("AI model"), "text", { wide: true }),
    makeField("ai.base_url", t("API base URL"), "url", { wide: true }),
    makeField("ai.api_key", t("API key"), "password"),
    makeField("ai.daily_budget_usd", t("AI budget per day ($)"), "number"),
    makeField("ai.interval_minutes", t("AI runs every N minutes"), "number"),
    makeField("ai.policies", t("AI reads chats with policy")),
    makeField("organize.polish", t("Rewrite card titles"), "bool"),
    makeField("ai.polish_policies", t("Rewrite titles for policy")),
    makeField("apps.reminders.enabled", t("Reminders"), "bool"),
    makeField("apps.reminders.todo_lead_hours", t("Remind todos N hours ahead"), "number"),
    makeField("apps.reminders.event_lead_minutes", t("Remind events N minutes ahead"), "number"),
    makeField("segment_max_messages", t("Max messages per AI call"), "number"));

  // ---- 7. VIP & Watched People ----
  const vipBox = el("div", {});
  let peopleReqSeq = 0;
  let vipSearchTimer = null;
  ctx.signal?.addEventListener?.("abort", () => { if (vipSearchTimer) { clearTimeout(vipSearchTimer); vipSearchTimer = null; } }, { once: true });

  const paintVip = async () => {
    const data = await callApi("/api/people?limit=1", undefined, { signal: ctx.signal }).catch(() => null);
    if (aborted()) return;
    if (data?.error) { vipBox.replaceChildren(errorCard(String(data.error))); return; }
    const vips = Array.isArray(data?.vips) ? data.vips : [];
    const watchers = Array.isArray(data?.watchers) ? data.watchers : [];
    const teachPerson = (btn, body, msg) => runAction(btn, async () => {
      await postJson("/api/teach", body);
      if (aborted()) return;
      notify(msg, "ok"); await paintVip();
    });
    const toggleWatch = (p, enabled, btn) => teachPerson(btn,
      { kind: "watch_person", source: p.source, value: p.sender, label: p.sender_name || p.label, ...(enabled ? {} : { undo: true }) },
      enabled ? t("watching {name}", { name: p.sender_name || p.sender }) : t("stopped watching"));
    const searchInput = el("input", { placeholder: t("add VIP: type a name…"), style: "width:100%;margin-top:6px", "aria-label": t("add VIP: type a name…") });
    const results = el("div", { style: "margin-top:6px" });
    searchInput.oninput = () => {
      if (vipSearchTimer) clearTimeout(vipSearchTimer);
      const nq = searchInput.value.trim();
      const seq = ++peopleReqSeq;
      if (!nq) { results.replaceChildren(); return; }
      vipSearchTimer = setTimeout(async () => {
        vipSearchTimer = null;
        if (seq !== peopleReqSeq || aborted()) return;
        const r = await callApi(`/api/people?q=${encodeURIComponent(nq)}&limit=12`, undefined, { signal: ctx.signal }).catch(() => null);
        if (seq !== peopleReqSeq || aborted()) return;
        if (r?.error) { results.replaceChildren(errorCard(String(r.error))); return; }
        results.replaceChildren(...(Array.isArray(r?.people) ? r.people : []).map((pp) => el("div", { class: "it" },
          el("div", { class: "meta" }, badge(pp.source), el("b", { style: "color:var(--ink)" }, pp.sender_name),
            t("{n} msgs", { n: pp.n || 0 }), pp.vip ? el("span", { class: "tag" }, t("already VIP")) : null),
          el("div", { class: "acts" },
            pp.vip ? null : el("button", { type: "button", class: "b", onclick: (e) => teachPerson(e.currentTarget,
              { kind: "vip", source: pp.source, value: pp.sender, label: pp.sender_name },
              t("★ {name} is now VIP", { name: pp.sender_name })) }, t("★ Make VIP")),
            el("button", { type: "button", class: "b", onclick: (e) => toggleWatch(pp, !pp.watch, e.currentTarget) }, pp.watch ? t("Stop Watch") : t("Watch"))))));
      }, 200);
    };
    vipBox.replaceChildren(
      el("div", { class: "status", style: "margin-bottom:6px" }, t("VIP people: their topics show up under “For me”. Does not claim their own tasks as yours.")),
      ...(vips.length ? vips.map((v) => el("div", { class: "it" },
        el("div", { class: "meta" }, badge(v.source), el("b", { style: "color:var(--ink)" }, v.sender_name || v.label || v.sender), "VIP"),
        el("div", { class: "acts" }, el("button", { type: "button", class: "b", onclick: (e) => teachPerson(e.currentTarget,
          { kind: "vip", source: v.source, value: v.sender, undo: true }, t("removed VIP")) }, t("Remove")))))
        : [el("div", { class: "status" }, t("No VIP people yet."))]),
      el("div", { class: "day" }, t("Watched people")),
      ...(watchers.length ? watchers.map((w) => el("div", { class: "it" },
        el("div", { class: "meta" }, badge(w.source), el("b", { style: "color:var(--ink)" }, w.label || w.sender), t("Watch")),
        el("div", { class: "acts" }, el("button", { type: "button", class: "b", onclick: (e) => toggleWatch(w, false, e.currentTarget) }, t("Stop Watch")))))
        : [el("div", { class: "status" }, t("No watched people yet."))]),
      searchInput, results);
  };
  paintVip();

  // ---- 8. Right Lane: Chats Policy Manager ----
  const picked = new Set();
  const chatKey = (c) => `${c.source}|${c.channel}`;
  let chatFilter = "all";
  let batchBusy = false;
  const chatQuery = el("input", { type: "search", placeholder: t("filter chats…"), "aria-label": t("filter chats…"), style: "width:100%;margin-bottom:8px" });
  const chatList = el("div", {});
  const chatCount = el("span", { class: "status" });
  const chatHeaderCount = el("span", { class: "lane-count" }, String(chans.length));
  const batchPolicyBtns = [];
  const syncBatchButtons = () => { batchPolicyBtns.forEach((b) => { b.disabled = batchBusy || picked.size === 0; }); };

  const visibleChats = () => {
    const needle = chatQuery.value.trim().toLowerCase();
    return chans.filter((c) => {
      if (needle && !(c.channel_name || c.channel || "").toLowerCase().includes(needle)) return false;
      if (chatFilter === "all") return true;
      if (chatFilter === "groups") return !!c.is_group;
      if (chatFilter === "direct") return !c.is_group;
      if (chatFilter === "muted") return !!c.muted;
      if (chatFilter === "active") return Number(c.recent || 0) > 0;
      return c.policy === chatFilter;
    });
  };
  const applyChatPolicy = async (targets, want, control = null) => {
    if (!targets.length) return;
    const isBatch = !control;
    if (isBatch) { batchBusy = true; syncBatchButtons(); } else { control.disabled = true; }
    notify(t("saving {n} chats…", { n: targets.length }));
    try {
      await postJson("/api/channels/batch", { policy: want,
        chats: targets.map((c) => ({ source: c.source, channel: c.channel, channel_name: c.channel_name })) });
      targets.forEach((c) => { c.policy = want; });
      if (isBatch) picked.clear();
      if (!aborted()) { paintChats(); notify(t("{n} chats → {policy}", { n: targets.length, policy: want }), "ok"); }
    } catch (err) {
      if (!aborted()) {
        if (!isBatch && targets.length === 1) control.value = targets[0].policy;
        notify(errText(err), "error");
      }
    } finally {
      if (isBatch) { batchBusy = false; syncBatchButtons(); } else { control.disabled = false; }
    }
  };
  const filterChipWrap = el("div", { class: "chips" });
  const paintChatChips = () => {
    filterChipWrap.replaceChildren(...CHAT_FILTER_KEYS.map(([val, lbl]) => el("button", {
      type: "button", class: `chip${chatFilter === val ? " on" : ""}`,
      onclick: () => { chatFilter = val; paintChatChips(); paintChats(); },
    }, t(lbl))));
  };
  const batchBar = el("div", { class: "chips", style: "align-items:center" },
    el("button", { type: "button", class: "chip", onclick: () => { visibleChats().forEach((c) => picked.add(chatKey(c))); paintChats(); } }, t("Select all shown")),
    el("button", { type: "button", class: "chip", onclick: () => { picked.clear(); paintChats(); } }, t("Clear")),
    chatCount,
    ...CHAT_POLICIES.map(([val, , short]) => {
      const btn = el("button", { type: "button", class: "b", disabled: true,
        onclick: () => applyChatPolicy(visibleChats().filter((c) => picked.has(chatKey(c))), val) }, `→ ${t(short)}`);
      batchPolicyBtns.push(btn);
      return btn;
    }));

  const paintChats = () => {
    if (chansError) {
      chatHeaderCount.textContent = "!"; chatCount.textContent = "";
      chatList.replaceChildren(errorCard(chansError)); syncBatchButtons(); return;
    }
    const rows = visibleChats();
    chatHeaderCount.textContent = String(chans.length);
    chatCount.textContent = t("{picked} selected · {shown} shown", { picked: picked.size, shown: rows.length });
    syncBatchButtons();
    const cards = rows.slice(0, 400).map((c) => {
      const box = el("input", { type: "checkbox", checked: picked.has(chatKey(c)), style: "margin-right:4px",
        onchange: (e) => {
          if (e.target.checked) picked.add(chatKey(c)); else picked.delete(chatKey(c));
          chatCount.textContent = t("{picked} selected · {shown} shown", { picked: picked.size, shown: rows.length });
          syncBatchButtons();
        } });
      const sel = el("select", { class: "chat-policy-sel", "aria-label": t("Policy for {name}", { name: c.channel_name || c.channel }),
        onchange: (e) => applyChatPolicy([c], e.target.value, e.currentTarget) },
      ...CHAT_POLICIES.map(([val, label]) => el("option", { value: val, selected: c.policy === val }, t(label))));
      return el("div", { class: "it" },
        el("div", { class: "meta" }, box, badge(c.source, c.account), el("b", { style: "color:var(--ink)" }, c.channel_name || c.channel),
          el("span", {}, t(c.is_group ? "group" : "direct")),
          c.muted ? el("span", { class: "tag" }, t("muted")) : null,
          el("span", { class: "ago" }, `${t("{n} msgs/30d", { n: c.recent || 0 })} ${t("{n} total", { n: c.total || 0 })}`)),
        sel);
    });
    if (rows.length > 400) {
      cards.push(el("div", { class: "status", style: "margin-top:6px" }, t("Showing 400 of {total} — filter to narrow", { total: rows.length })));
    }
    chatList.replaceChildren(...cards);
  };
  chatQuery.oninput = paintChats; paintChatChips(); paintChats();

  // ---- 9. Chat Defaults (dry-run preview & apply) ----
  const defaultsBox = el("div", { class: "status", style: "margin-top:6px" },
    t("Apply the rules in config (policy_defaults) to every chat you have not set by hand."));
  const defaultsBtn = el("button", { type: "button", class: "b", onclick: () => runAction(defaultsBtn, async () => {
    const p = await callApi("/api/channels/defaults", undefined, { signal: ctx.signal });
    if (aborted()) return;
    if (p?.error) throw new Error(p.error);
    if (!p?.changes) { defaultsBox.textContent = t("Defaults already match: nothing to change."); return; }
    const applyBtn = el("button", { type: "button", class: "btn primary sm", style: "margin-top:6px", onclick: () => runAction(applyBtn, async () => {
      const r = await postJson("/api/channels/defaults", { apply: true });
      if (aborted()) return;
      defaultsBox.textContent = t("Applied to {n} chats.", { n: r?.changes ?? 0 });
      const refreshed = await callApi("/api/channels?days=30", undefined, { signal: ctx.signal });
      if (aborted()) return;
      if (refreshed?.error) throw new Error(refreshed.error);
      chansError = null; chans = Array.isArray(refreshed) ? refreshed : []; paintChats();
    }) }, t("Apply to {n} chats", { n: p.changes }));
    defaultsBox.replaceChildren(
      el("div", { style: "margin-bottom:4px" }, t("{n} chats would change: ", { n: p.changes }) + Object.entries(p.summary || {}).map(([k, v]) => `${k} ×${v}`).join(", ")),
      ...(Array.isArray(p.sample) ? p.sample : []).map((x) => el("div", { class: "msg" }, `${x.channel_name || ""} — ${x.from} → ${x.to} (${x.recent} msgs/30d)`)),
      applyBtn);
  }, (err) => { defaultsBox.replaceChildren(errorCard(errText(err))); notify(errText(err), "error"); }) }, t("Preview defaults"));

  const leftLane = makeLane(t("Settings"), null, [
    el("div", { class: "day", style: "margin-top:2px" }, t("Appearance")), appearanceBox,
    el("div", { class: "day" }, t("Database backups")), backupTable, backupInfo, backupBtn,
    arkDetails, agentDetails,
    el("div", { class: "day" }, t("Assistant task scheduler")), schedForm, schedList,
    el("div", { class: "day" }, t("General")), generalTable,
    el("div", { class: "status", style: "margin:6px 0" }, t("Saved to config/settings.local.json. Chat policies live in the database.")),
    el("div", { class: "day" }, t("VIP people")), vipBox,
    el("div", { class: "day" }, t("Chat defaults")), defaultsBtn, defaultsBox,
  ]);
  const rightLane = makeLane(t("Chats"), null, [chatQuery, filterChipWrap, batchBar, chatList], { headerRight: chatHeaderCount });
  container.replaceChildren(el("div", { class: "grid g2 settings-grid" }, leftLane, rightLane));
}
