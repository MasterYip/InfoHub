// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package server

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"infohub/go/internal/apps"
	"infohub/go/internal/backup"
	"infohub/go/internal/config"
	"infohub/go/internal/organize"
	"infohub/go/internal/platform/clock"
	"infohub/go/internal/sqlitedb"
	ihsync "infohub/go/internal/sync"
)

func (a *App) handleHealth(w http.ResponseWriter, r *http.Request) {
	ver := a.assetVersion()
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":        true,
		"app":       "infohub",
		"web":       ver,
		"unit_edit": 1,
		"version":   a.Version,
	})
}

func (a *App) handlePollStatus(w http.ResponseWriter, r *http.Request) {
	if a.Sync == nil {
		writeJSON(w, r, http.StatusOK, ihsync.PollJobSnapshot{Status: "idle"})
		return
	}
	writeJSON(w, r, http.StatusOK, a.Sync.PollStatus())
}

func (a *App) handleSummary(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	hours := float64(24)
	if raw := qs.Get("hours"); raw != "" {
		if h, err := strconv.ParseFloat(raw, 64); err == nil && h >= 0 {
			hours = h
		}
	}
	opts := organize.SummaryOptions{
		Source: qs.Get("source"),
		Policy: qs.Get("policy"),
	}
	if ig := qs.Get("is_group"); ig == "1" || ig == "0" {
		b := ig == "1"
		opts.IsGroup = &b
	}
	writeCachedJSON(a, w, r, func() (any, error) {
		return a.Organize.Summary(r.Context(), hours, qs.Get("q"), opts)
	})
}

func (a *App) handleChannelMessages(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	source := qs.Get("source")
	account := qs.Get("account")
	channel := qs.Get("channel")
	hours := float64(0)
	if raw := qs.Get("hours"); raw != "" {
		if h, err := strconv.ParseFloat(raw, 64); err == nil && h >= 0 {
			hours = h
		}
	}
	limit := clampInt(qs.Get("limit"), 180, 1, 500)
	where := []string{"source=?", "account=?", "channel=?"}
	args := []any{source, account, channel}
	if hours > 0 {
		where = append(where, "sent_at>=?")
		args = append(args, time.Now().Unix()-int64(hours*3600))
	}
	args = append(args, limit)
	var msgs []map[string]any
	err := a.Store.DB().Read(r.Context(), func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(r.Context(), q, `
			SELECT id, source, account, channel, channel_name, sender, sender_name, sent_at, kind, text, link, priority
			FROM messages WHERE `+strings.Join(where, " AND ")+`
			ORDER BY sent_at DESC, id DESC LIMIT ?`, args...)
		if err != nil {
			return err
		}
		msgs = make([]map[string]any, 0, len(rows))
		for i := len(rows) - 1; i >= 0; i-- {
			row := rows[i]
			var link any
			if !row.IsNull("link") {
				link = row.Str("link")
			}
			msgs = append(msgs, map[string]any{
				"id": row.Int("id"), "source": row.Str("source"), "account": row.Str("account"),
				"channel": row.Str("channel"), "channel_name": row.Str("channel_name"),
				"sender": row.Str("sender"), "sender_name": row.Str("sender_name"),
				"sent_at": row.Int("sent_at"), "kind": row.Str("kind"), "text": row.Str("text"),
				"link": link, "priority": row.Str("priority"),
			})
		}
		return nil
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"messages": msgs})
}

func (a *App) handleToday(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	q := organize.TodayQuery{
		Scope:        qs.Get("scope"),
		RecentDays:   parseIntDefault(qs.Get("days"), 7),
		Limit:        clampInt(qs.Get("limit"), 30, 1, 500),
		Offset:       max(0, parseIntDefault(qs.Get("offset"), 0)),
		MsgLimit:     clampInt(qs.Get("msg_limit"), 30, 0, 500),
		HideTodo:     splitCSV(qs.Get("hide_todo")),
		HideSchedule: splitCSV(qs.Get("hide_schedule")),
		HideRecent:   splitCSV(qs.Get("hide_recent")),
		TodoKinds:    splitCSV(qs.Get("todo_kinds")),
	}
	if raw := qs.Get("todo_window_days"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			q.TodoWindowDays = &n
		}
	}
	if raw := qs.Get("schedule_window_days"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			q.ScheduleWindowDays = &n
		}
	}
	if raw := qs.Get("include_overdue"); raw != "" {
		b := raw != "0" && !strings.EqualFold(raw, "false")
		q.IncludeOverdue = &b
	}
	writeCachedJSON(a, w, r, func() (any, error) {
		return a.Organize.Today(r.Context(), q)
	})
}

func (a *App) handleLive(w http.ResponseWriter, r *http.Request) {
	lim := clampInt(r.URL.Query().Get("limit"), 40, 1, 200)
	res, err := a.Organize.Live(r.Context(), lim)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, res)
}

func (a *App) handleChannels(w http.ResponseWriter, r *http.Request) {
	days := float64(30)
	if raw := r.URL.Query().Get("days"); raw != "" {
		if d, err := strconv.ParseFloat(raw, 64); err == nil && d >= 0 {
			days = d
		}
	}
	writeCachedJSON(a, w, r, func() (any, error) {
		return a.Organize.Channels(r.Context(), days)
	})
}

func (a *App) handleChannelsDefaultsGet(w http.ResponseWriter, r *http.Request) {
	plan, err := ihsync.Plan(r.Context(), a.Cfg, a.Store, r.URL.Query().Get("source"), false)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, plan)
}

func (a *App) handlePeople(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	res, err := a.Organize.People(r.Context(), qs.Get("q"), clampInt(qs.Get("limit"), 40, 1, 200))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, res)
}

func (a *App) handleBackupsGet(w http.ResponseWriter, r *http.Request) {
	if a.Backup == nil {
		writeJSON(w, r, http.StatusOK, backup.Status{
			Enabled: a.Cfg.BackupEnabled(), IntervalDays: a.Cfg.BackupIntervalDays(), Directory: a.Cfg.BackupDir(),
		})
		return
	}
	writeJSON(w, r, http.StatusOK, a.Backup.Status())
}

var publicSavedKeyAllowlist = func() map[string]bool {
	m := make(map[string]bool, len(config.EditableKeys)+2)
	for _, k := range config.EditableKeys {
		if k == "ai.api_key" {
			continue
		}
		m[k] = true
	}
	m["ark.mentions_since"] = true
	m["agent_tasks.enabled_since"] = true
	return m
}()

func publicSavedSettings(raw map[string]any) map[string]any {
	out := make(map[string]any)
	for k, v := range raw {
		if publicSavedKeyAllowlist[k] {
			out[k] = v
		}
	}
	return out
}

func (a *App) handleSettingsGet(w http.ResponseWriter, r *http.Request) {
	vals := make(map[string]any, len(config.EditableKeys))
	for _, k := range config.EditableKeys {
		if k == "ai.api_key" {
			// Never leak the API key value.
			continue
		}
		if v, ok := a.Cfg.Get(k); ok {
			vals[k] = v
		}
	}
	var aiMap map[string]any
	if raw, ok := a.Cfg.Get("ai"); ok {
		aiMap, _ = raw.(map[string]any)
	}
	apiKeySet := organize.APIKey(aiMap) != ""
	arkTok := a.Ark.TokenStatus()
	saved := publicSavedSettings(a.Cfg.ReadSettings())
	writeJSON(w, r, http.StatusOK, map[string]any{
		"editable":           config.EditableKeys,
		"values":             vals,
		"saved":              saved,
		"api_key_configured": apiKeySet,
		"ark_token":          arkTok,
		"restart_needed_for": []string{"hub.poll_minutes", "hub.retention_days", "ai.interval_minutes"},
	})
}

func (a *App) handleSchedulesGet(w http.ResponseWriter, r *http.Request) {
	items, err := a.Store.Schedules(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if items == nil {
		writeJSON(w, r, http.StatusOK, []any{})
		return
	}
	writeJSON(w, r, http.StatusOK, items)
}

func (a *App) handleArkPushes(w http.ResponseWriter, r *http.Request) {
	limit := clampInt(r.URL.Query().Get("limit"), 50, 1, 200)
	rows, err := a.Ark.ListPushes(r.Context(), limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"pushes":     rows,
		"configured": a.Ark.Configured(),
	})
}

func (a *App) handleAgentTasks(w http.ResponseWriter, r *http.Request) {
	rows, err := a.Organize.ListAgentTasks(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, rows)
}

func (a *App) handleAgentTasksOverview(w http.ResponseWriter, r *http.Request) {
	ov, err := a.Organize.AgentTasksOverview(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, ov)
}

func queryMap(r *http.Request) map[string]string {
	m := map[string]string{}
	for k, vals := range r.URL.Query() {
		if len(vals) > 0 {
			m[k] = vals[0]
		}
	}
	return m
}

func (a *App) filterLocation() *time.Location {
	tz := 8
	if a.Cfg != nil {
		tz = a.Cfg.TimezoneOffsetHours()
	}
	return clock.FixedLocation(tz)
}

var unitFilterQueryKeys = []string{
	"tags",
	"kind",
	"status",
	"statuses",
	"q",
	"due_days",
	"since",
	"until",
	"activity_since",
	"activity_until",
	"due_since",
	"due_until",
	"include_overdue",
	"include_undated",
	"mine",
	"roots",
	"unscheduled",
}

func hasUnitFilterParams(qs map[string]string) bool {
	for _, k := range unitFilterQueryKeys {
		if qs[k] != "" {
			return true
		}
	}
	return false
}

func (a *App) handleUnitsGet(w http.ResponseWriter, r *http.Request) {
	qs := queryMap(r)
	f := organize.BuildUnitFilterInLocation(qs, time.Now().Unix(), a.filterLocation())
	if qs["page"] == "1" {
		writeCachedJSON(a, w, r, func() (any, error) {
			return a.Organize.QueryPage(r.Context(), f)
		})
		return
	}
	writeCachedJSON(a, w, r, func() (any, error) {
		items, err := a.Organize.Query(r.Context(), f)
		if items == nil && err == nil {
			items = []organize.UnitView{}
		}
		return items, err
	})
}

func (a *App) handleGraph(w http.ResponseWriter, r *http.Request) {
	qs := queryMap(r)
	f := organize.BuildUnitFilterInLocation(qs, time.Now().Unix(), a.filterLocation())
	withCtx := qs["context"] == "1" || strings.EqualFold(qs["context"], "true")
	writeCachedJSON(a, w, r, func() (any, error) {
		return a.Organize.Graph(r.Context(), f, withCtx)
	})
}

func (a *App) handleUnitGet(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid unit id"})
		return
	}
	depth := 1
	if raw := r.URL.Query().Get("depth"); raw != "" {
		if d, err := strconv.Atoi(raw); err == nil && d >= 0 {
			depth = min(5, d)
		}
	}
	withMsgs := depth > 0
	writeCachedJSON(a, w, r, func() (any, error) {
		u, err := a.Organize.GetUnit(r.Context(), id, max(1, depth), withMsgs)
		if err != nil {
			return nil, err
		}
		if u == nil {
			return nil, organize.ErrNotFound
		}
		if depth == 0 {
			return u.UnitView, nil
		}
		return u, nil
	})
}

func (a *App) handleTags(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	var days *float64
	if raw := qs.Get("days"); raw != "" {
		if d, err := strconv.ParseFloat(raw, 64); err == nil && d > 0 {
			days = &d
		}
	}
	limit := clampInt(qs.Get("limit"), 300, 1, 1000)
	prefix := qs.Get("prefix")
	var filter *organize.UnitFilter
	qm := queryMap(r)
	if hasUnitFilterParams(qm) {
		f := organize.BuildUnitFilterInLocation(qm, time.Now().Unix(), a.filterLocation())
		filter = &f
	}
	writeCachedJSON(a, w, r, func() (any, error) {
		tags, err := a.Organize.TagCounts(r.Context(), days, prefix, filter, limit)
		if tags == nil && err == nil {
			tags = []organize.TagCount{}
		}
		return tags, err
	})
}

func (a *App) handleViews(w http.ResponseWriter, r *http.Request) {
	raw, ok := a.Cfg.Get("apps.views")
	if !ok || raw == nil {
		writeJSON(w, r, http.StatusOK, []any{})
		return
	}
	writeJSON(w, r, http.StatusOK, raw)
}

func (a *App) handleBrief(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	days := clampInt(qs.Get("days"), 7, 1, 365)
	tags := splitCSV(qs.Get("tags"))
	md, err := apps.Brief(r.Context(), a.Organize, days, tags)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if qs.Get("format") == "json" {
		writeJSON(w, r, http.StatusOK, map[string]any{"markdown": md, "days": days})
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(md))
}

func (a *App) handleSearch(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	q := qs.Get("q")
	lim := clampInt(qs.Get("limit"), 60, 1, 500)
	writeCachedJSON(a, w, r, func() (any, error) {
		return a.Organize.Search(r.Context(), q, organize.SearchOptions{Limit: lim})
	})
}

func (a *App) handleStatus(w http.ResponseWriter, r *http.Request) {
	limit := clampInt(r.URL.Query().Get("limit"), 150, 1, 500)
	writeCachedJSON(a, w, r, func() (any, error) {
		return a.buildStatus(r.Context(), limit)
	})
}

func (a *App) buildStatus(ctx context.Context, limit int) (map[string]any, error) {
	stats, err := a.Store.StatsSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	since24h := now - 86400
	var msg24h, segOpen int64
	channels := map[string]int64{}
	sources := map[string]int64{}
	unitKinds := map[string]int64{}
	jobs := map[string]int64{}
	runs := []map[string]any{}
	failing := []map[string]any{}
	health := map[string]int{"ok": 0, "waiting": 0, "error": 0}
	usage := []map[string]any{}
	spentToday := 0.0

	err = a.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
		if row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT count(*) AS n FROM messages WHERE sent_at>=?", since24h); err == nil && ok {
			msg24h = row.Int("n")
		}
		if row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT count(*) AS n FROM segments WHERE closed=0 AND policy='watch'"); err == nil && ok {
			segOpen = row.Int("n")
		}
		if rows, err := sqlitedb.Query(ctx, q, "SELECT policy, count(*) AS n FROM channels GROUP BY policy"); err == nil {
			for _, row := range rows {
				channels[row.Str("policy")] = row.Int("n")
			}
		}
		if rows, err := sqlitedb.Query(ctx, q, `
			SELECT source || CASE WHEN account!='' THEN ':'||account ELSE '' END AS src, count(*) AS n
			FROM messages WHERE sent_at>=? GROUP BY 1`, since24h); err == nil {
			for _, row := range rows {
				sources[row.Str("src")] = row.Int("n")
			}
		}
		if rows, err := sqlitedb.Query(ctx, q, "SELECT kind, count(*) AS n FROM units WHERE status!='dropped' GROUP BY kind"); err == nil {
			for _, row := range rows {
				unitKinds[row.Str("kind")] = row.Int("n")
			}
		}
		if rows, err := sqlitedb.Query(ctx, q, "SELECT status, count(*) AS n FROM jobs GROUP BY status"); err == nil {
			for _, row := range rows {
				jobs[row.Str("status")] = row.Int("n")
			}
		}
		if rows, err := sqlitedb.Query(ctx, q, `
			SELECT id, layer, source, started_at, finished_at, status, stored, detail, error
			FROM polls ORDER BY id DESC LIMIT ?`, limit); err == nil {
			latest := map[string]map[string]any{}
			for _, row := range rows {
				secs := row.Int("finished_at") - row.Int("started_at")
				entry := map[string]any{
					"id": row.Int("id"), "layer": row.Str("layer"), "source": row.Str("source"),
					"started_at": row.Int("started_at"), "finished_at": row.Int("finished_at"),
					"seconds": secs, "status": row.Str("status"), "stored": row.Int("stored"),
					"detail": row.Str("detail"), "error": row.Str("error"),
				}
				runs = append(runs, entry)
				k := row.Str("layer") + ":" + row.Str("source")
				if _, seen := latest[k]; !seen {
					latest[k] = entry
				}
			}
			for _, entry := range latest {
				st := entry["status"].(string)
				switch st {
				case "ok":
					health["ok"]++
				case "waiting":
					health["waiting"]++
					failing = append(failing, entry)
				default:
					health["error"]++
					failing = append(failing, entry)
				}
			}
		}
		if rows, err := sqlitedb.Query(ctx, q, `
			SELECT day, sum(requests) AS requests, sum(input_tokens) AS input_tokens,
			       sum(output_tokens) AS output_tokens, sum(cost_usd) AS cost_usd
			FROM llm_usage GROUP BY day ORDER BY day DESC LIMIT 14`); err == nil {
			for _, row := range rows {
				usage = append(usage, map[string]any{
					"day": row.Str("day"), "requests": row.Int("requests"),
					"input_tokens": row.Int("input_tokens"), "output_tokens": row.Int("output_tokens"),
					"cost_usd": row.Float("cost_usd"),
				})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	spentToday, _ = organize.SpentToday(ctx, a.Store)
	return map[string]any{
		"totals": map[string]any{
			"messages":      stats.Messages,
			"messages_24h":  msg24h,
			"units":         stats.Units,
			"segments_open": segOpen,
			"channels":      channels,
			"sources":       sources,
		},
		"ai": map[string]any{
			"enabled":         a.Cfg.GetBool("ai.enabled", false),
			"provider":        a.Cfg.GetString("ai.provider", "openai_compatible"),
			"model":           a.Cfg.GetString("ai.model", ""),
			"spent_today_usd": spentToday,
			"budget_usd":      a.Cfg.GetFloat("ai.daily_budget_usd", 1.0),
			"usage":           usage,
		},
		"health":  health,
		"failing": failing,
		"runs":    runs,
		"jobs":    jobs,
		"units":   unitKinds,
	}, nil
}

func (a *App) handleAgentNext(w http.ResponseWriter, r *http.Request) {
	p := principalFromCtx(r.Context())
	if !p.HasScope("organize") {
		writeScopeForbidden(w, r, "organize")
		return
	}
	limit := clampInt(r.URL.Query().Get("limit"), 0, 0, 100)
	res, err := a.Organize.LeaseJobs(r.Context(), limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, res)
}

func (a *App) handleAgentContext(w http.ResponseWriter, r *http.Request) {
	res, err := a.AgentAPI.Context(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, res)
}

func (a *App) handleAgentV1Tools(w http.ResponseWriter, r *http.Request) {
	p := principalFromCtx(r.Context())
	if !p.HasScope("read") {
		writeScopeForbidden(w, r, "read")
		return
	}
	if err := a.AgentAPI.CheckRate(p.Name); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, a.AgentAPI.Tools())
}

func (a *App) handleAgentV1Context(w http.ResponseWriter, r *http.Request) {
	p := principalFromCtx(r.Context())
	if !p.HasScope("read") {
		writeScopeForbidden(w, r, "read")
		return
	}
	if err := a.AgentAPI.CheckRate(p.Name); err != nil {
		writeDomainError(w, err)
		return
	}
	res, err := a.AgentAPI.Context(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, res)
}

func (a *App) handleAgentV1Unit(w http.ResponseWriter, r *http.Request) {
	p := principalFromCtx(r.Context())
	if !p.HasScope("read") {
		writeScopeForbidden(w, r, "read")
		return
	}
	if err := a.AgentAPI.CheckRate(p.Name); err != nil {
		writeDomainError(w, err)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid unit id"})
		return
	}
	depth := clampInt(r.URL.Query().Get("depth"), 1, 1, 5)
	res, err := a.AgentAPI.GetUnit(r.Context(), id, depth)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, res)
}

func (a *App) handleAgentV1Changes(w http.ResponseWriter, r *http.Request) {
	p := principalFromCtx(r.Context())
	if !p.HasScope("read") {
		writeScopeForbidden(w, r, "read")
		return
	}
	if err := a.AgentAPI.CheckRate(p.Name); err != nil {
		writeDomainError(w, err)
		return
	}
	qs := r.URL.Query()
	var since int64
	if raw := qs.Get("since"); raw != "" {
		since, _ = strconv.ParseInt(raw, 10, 64)
	}
	limit := clampInt(qs.Get("limit"), 100, 1, 500)
	res, err := a.AgentAPI.Changes(r.Context(), since, limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, res)
}

func parseIntDefault(raw string, def int) int {
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return n
}

func clampInt(raw string, def, minV, maxV int) int {
	n := parseIntDefault(raw, def)
	if n < minV {
		return minV
	}
	if n > maxV {
		return maxV
	}
	return n
}

func splitCSV(raw string) []string {
	if raw == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}
