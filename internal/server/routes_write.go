// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"infohub/go/internal/apps"
	"infohub/go/internal/ark"
	"infohub/go/internal/organize"
	"infohub/go/internal/platform/clock"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
	ihsync "infohub/go/internal/sync"
)

func (a *App) handlePollStart(w http.ResponseWriter, r *http.Request) {
	if a.Sync == nil {
		writeJSON(w, r, http.StatusAccepted, ihsync.PollJobSnapshot{Status: "idle"})
		return
	}
	snap := a.Sync.StartPoll()
	writeJSON(w, r, http.StatusAccepted, snap)
}

func (a *App) handleDone(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID   int64 `json:"id"`
		Done *bool `json:"done"`
	}
	if err := readJSONBody(w, r, &body, MaxBodyBytes); err != nil || body.ID <= 0 {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid message id"})
		return
	}
	done := true
	if body.Done != nil {
		done = *body.Done
	}
	if err := a.Store.MarkMessageDone(r.Context(), body.ID, done); err != nil {
		writeDomainError(w, err)
		return
	}
	a.invalidate()
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "id": body.ID, "done": done})
}

func (a *App) handleTeach(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kind    string `json:"kind"`
		Source  string `json:"source"`
		Account string `json:"account"`
		Value   string `json:"value"`
		Label   string `json:"label"`
		Undo    bool   `json:"undo"`
	}
	if err := readJSONBody(w, r, &body, MaxBodyBytes); err != nil || body.Kind == "" || body.Value == "" {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "kind and value required"})
		return
	}
	ctx := r.Context()
	if body.Undo {
		_, err := a.Store.RemoveOverride(ctx, body.Kind, body.Source, body.Value)
		if err != nil {
			writeDomainError(w, err)
			return
		}
	} else {
		if err := a.Store.AddOverride(ctx, body.Kind, body.Source, body.Value, body.Label); err != nil {
			writeDomainError(w, err)
			return
		}
		// Keep channel/message policy in sync for watch/digest/mute actions.
		var policy string
		switch body.Kind {
		case "watch":
			policy = "watch"
		case "digest":
			policy = "digest"
		case "mute":
			policy = "ignore"
		}
		if policy != "" {
			_, _ = ihsync.ApplyBatch(ctx, a.Store, policy, []ihsync.ChatRef{
				{Source: body.Source, Account: body.Account, Channel: body.Value, ChannelName: body.Label},
			})
		}
	}
	a.invalidate()
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleUnitsPost(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kind        string   `json:"kind"`
		Title       string   `json:"title"`
		Summary     *string  `json:"summary"`
		Priority    *string  `json:"priority"`
		Due         string   `json:"due"`
		Start       string   `json:"start"`
		End         string   `json:"end"`
		DueAt       *int64   `json:"due_at"`
		StartAt     *int64   `json:"start_at"`
		EndAt       *int64   `json:"end_at"`
		Tags        []string `json:"tags"`
		ParentID    *int64   `json:"parent_id"`
		FromMessage *int64   `json:"from_message"`
		ForMe       bool     `json:"for_me"`
	}
	if err := readJSONBody(w, r, &body, MaxBodyBytes); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	loc := clock.FixedLocation(a.Cfg.TimezoneOffsetHours())
	in := organize.CreateUnitInput{
		Kind:          body.Kind,
		Title:         body.Title,
		Summary:       body.Summary,
		Priority:      body.Priority,
		DueAt:         body.DueAt,
		StartAt:       body.StartAt,
		EndAt:         body.EndAt,
		Origin:        "user",
		Tags:          body.Tags,
		ParentID:      body.ParentID,
		FromMessageID: body.FromMessage,
		ForMe:         body.ForMe,
	}
	if in.DueAt == nil && body.Due != "" {
		in.DueAt = organize.ISOToEpoch(body.Due, loc)
	}
	if in.StartAt == nil && body.Start != "" {
		in.StartAt = organize.ISOToEpoch(body.Start, loc)
	}
	if in.EndAt == nil && body.End != "" {
		in.EndAt = organize.ISOToEpoch(body.End, loc)
	}
	uid, err := a.Organize.CreateUnit(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	a.invalidate()
	u, err := a.Organize.GetUnit(r.Context(), uid, 1, false)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusCreated, u)
}

func (a *App) handleUnitPost(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid unit id"})
		return
	}
	var raw map[string]any
	if err := readJSONBody(w, r, &raw, MaxBodyBytes); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	var patch organize.UnitPatch
	loc := clock.FixedLocation(a.Cfg.TimezoneOffsetHours())
	if v, ok := raw["title"].(string); ok {
		patch.Title = &v
	}
	if v, ok := raw["summary"].(string); ok {
		patch.Summary = &v
	}
	if v, ok := raw["kind"].(string); ok {
		patch.Kind = &v
	}
	if v, ok := raw["status"].(string); ok {
		patch.Status = &v
	}
	if v, has := raw["priority"]; has {
		if v == nil {
			empty := ""
			patch.Priority = &empty
		} else if s, ok := v.(string); ok {
			patch.Priority = &s
		}
	}
	if v, has := raw["due_at"]; has {
		if v == nil {
			patch.ClearDue = true
		} else if ts, ok := anyInt64(v); ok {
			patch.DueAt = &ts
		}
	} else if s, ok := raw["due"].(string); ok && s != "" {
		patch.DueAt = organize.ISOToEpoch(s, loc)
	}
	if v, has := raw["start_at"]; has {
		if v == nil {
			patch.ClearStart = true
		} else if ts, ok := anyInt64(v); ok {
			patch.StartAt = &ts
		}
	} else if s, ok := raw["start"].(string); ok && s != "" {
		patch.StartAt = organize.ISOToEpoch(s, loc)
	}
	if v, has := raw["end_at"]; has {
		if v == nil {
			patch.ClearEnd = true
		} else if ts, ok := anyInt64(v); ok {
			patch.EndAt = &ts
		}
	} else if s, ok := raw["end"].(string); ok && s != "" {
		patch.EndAt = organize.ISOToEpoch(s, loc)
	}
	if v, has := raw["for_me"]; has {
		if v == nil {
			patch.ClearForMe = true
		} else if b, ok := v.(bool); ok {
			patch.ForMe = &b
		} else if n, ok := anyInt64(v); ok {
			b := n != 0
			patch.ForMe = &b
		}
	}
	patch.AddTags = anyStrSlice(raw["add_tags"])
	patch.RemoveTags = anyStrSlice(raw["remove_tags"])
	if v, ok := anyInt64(raw["parent_id"]); ok && v > 0 {
		patch.ParentID = &v
	}
	if err := a.Organize.UpdateUnit(r.Context(), id, patch); err != nil {
		writeDomainError(w, err)
		return
	}
	// UpdateUnit already patches the immutable SnapshotCache in-place for scalar
	// edits (or invalidates it for structural edits); clear only the HTTP cache.
	a.cache.clear()
	if r.URL.Query().Get("minimal") == "1" {
		resp := map[string]any{"ok": true, "id": id}
		if patch.Status != nil {
			resp["status"] = *patch.Status
		}
		writeJSON(w, r, http.StatusOK, resp)
		return
	}
	u, err := a.Organize.GetUnit(r.Context(), id, 1, false)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, u)
}

func (a *App) handleChannelsDefaultsPost(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Source string `json:"source"`
		Apply  bool   `json:"apply"`
	}
	if err := readJSONBody(w, r, &body, MaxBodyBytes); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	plan, err := ihsync.Plan(r.Context(), a.Cfg, a.Store, body.Source, body.Apply)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if body.Apply {
		a.invalidate()
	}
	writeJSON(w, r, http.StatusOK, plan)
}

func (a *App) handleChannelsBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Policy string           `json:"policy"`
		Chats  []ihsync.ChatRef `json:"chats"`
	}
	if err := readJSONBody(w, r, &body, MaxBodyBytes); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	n, err := ihsync.ApplyBatch(r.Context(), a.Store, body.Policy, body.Chats)
	if err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	a.invalidate()
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "updated": n})
}

func (a *App) handleChannelsFlag(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Source  string  `json:"source"`
		Account string  `json:"account"`
		Channel string  `json:"channel"`
		Hours   float64 `json:"hours"`
	}
	if err := readJSONBody(w, r, &body, MaxBodyBytes); err != nil || body.Channel == "" {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "channel required"})
		return
	}
	where := []string{"source=?", "account=?", "channel=?"}
	args := []any{body.Source, body.Account, body.Channel}
	if body.Hours > 0 {
		where = append(where, "sent_at>=?")
		args = append(args, time.Now().Unix()-int64(body.Hours*3600))
	}
	var flagged int64
	err := a.Store.DB().WriteTx(r.Context(), func(q sqlitedb.Querier) error {
		res, err := q.ExecContext(r.Context(),
			"UPDATE messages SET priority='P1', done=0 WHERE "+strings.Join(where, " AND "), args...)
		if err != nil {
			return err
		}
		flagged, _ = res.RowsAffected()
		return nil
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	a.invalidate()
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "flagged": flagged})
}

func (a *App) handleChannelsRefresh(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Source string `json:"source"`
	}
	_ = readJSONBody(w, r, &body, MaxBodyBytes)
	if a.Sync == nil {
		writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "updated": 0})
		return
	}
	res, err := a.Sync.RefreshChannels(r.Context(), body.Source)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if res == nil {
		res = map[string]any{}
	}
	var updated int64
	for _, v := range res {
		if m, ok := v.(map[string]any); ok {
			if n, ok := anyInt64(m["refreshed"]); ok {
				updated += n
			}
		}
	}
	res["updated"] = updated
	a.invalidate()
	writeJSON(w, r, http.StatusOK, res)
}

func (a *App) handleBackupsPost(w http.ResponseWriter, r *http.Request) {
	if a.Backup == nil {
		writeJSON(w, r, http.StatusServiceUnavailable, map[string]string{"error": "backup manager not enabled"})
		return
	}
	queued := a.Backup.Request()
	writeJSON(w, r, http.StatusAccepted, map[string]any{"ok": true, "queued": queued, "status": a.Backup.Status()})
}

func (a *App) handleSettingsPost(w http.ResponseWriter, r *http.Request) {
	var patch map[string]any
	if err := readJSONBody(w, r, &patch, MaxBodyBytes); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if tokRaw, hasTok := patch["ark.token"]; hasTok {
		delete(patch, "ark.token")
		var err error
		if tokRaw == nil {
			_, err = a.Ark.Tokens.Clear()
		} else {
			_, err = a.Ark.Tokens.Save(stringValue(tokRaw))
		}
		if err != nil {
			msg := err.Error()
			if strings.HasPrefix(msg, "ark: ") {
				msg = strings.TrimPrefix(msg, "ark: ")
			}
			writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": msg})
			return
		}
	}
	var saved map[string]any
	var rescan map[string]int64
	if len(patch) > 0 {
		savedAll, err := a.Cfg.SaveSettings(patch)
		if err != nil {
			writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		saved = publicSavedSettings(savedAll)
		if a.Backup != nil && (patch["hub.backup.enabled"] != nil || patch["hub.backup.interval_days"] != nil) {
			_ = a.Backup.Configure(a.Cfg.BackupEnabled(), a.Cfg.BackupIntervalDays())
		}
		if _, hasNames := patch["me.names"]; hasNames {
			rescan, _ = a.Organize.ApplyMeNames(r.Context(), a.Cfg.GetStringSlice("me.names"))
		}
		a.invalidate()
	} else {
		saved = publicSavedSettings(a.Cfg.ReadSettings())
	}
	resp := map[string]any{
		"ok":        true,
		"saved":     saved,
		"ark_token": a.Ark.TokenStatus(),
		"note":      "Backup settings apply immediately; restart for sync/AI interval changes.",
	}
	if rescan != nil {
		resp["rescan"] = rescan
	}
	writeJSON(w, r, http.StatusOK, resp)
}

func (a *App) handleSchedulesPost(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Delete          *int64 `json:"delete"`
		ID              int64  `json:"id"`
		Name            string `json:"name"`
		Enabled         *bool  `json:"enabled"`
		Mode            string `json:"mode"`
		DailyTime       string `json:"daily_time"`
		IntervalMinutes *int64 `json:"interval_minutes"`
		Prompt          string `json:"prompt"`
	}
	if err := readJSONBody(w, r, &body, MaxBodyBytes); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if body.Delete != nil && *body.Delete > 0 {
		ok, err := a.Store.DeleteSchedule(r.Context(), *body.Delete)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		writeJSON(w, r, http.StatusOK, map[string]any{"ok": ok, "deleted": *body.Delete})
		return
	}
	if strings.TrimSpace(body.Name) == "" || strings.TrimSpace(body.Prompt) == "" {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "name and prompt are required"})
		return
	}
	mode := body.Mode
	if mode != "interval" {
		mode = "daily"
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	sc := store.Schedule{
		Name:            strings.TrimSpace(body.Name),
		Enabled:         enabled,
		Mode:            mode,
		DailyTime:       strings.TrimSpace(body.DailyTime),
		IntervalMinutes: body.IntervalMinutes,
		Prompt:          strings.TrimSpace(body.Prompt),
	}
	nextRun := apps.NextRun(sc, a.Cfg.TimezoneOffsetHours(), time.Now())
	saved, err := a.Store.SaveSchedule(r.Context(), sc, nextRun, body.ID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, saved)
}

func (a *App) handleOrganizeNow(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Source  string `json:"source"`
		Account string `json:"account"`
		Channel string `json:"channel"`
	}
	_ = readJSONBody(w, r, &body, MaxBodyBytes)
	ctx := r.Context()
	// Force-close requested open watch segments before running rule + AI organizers.
	_ = a.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		where := []string{"closed=0", "policy='watch'"}
		var args []any
		if body.Source != "" {
			where = append(where, "source=?")
			args = append(args, body.Source)
		}
		if body.Account != "" {
			where = append(where, "account=?")
			args = append(args, body.Account)
		}
		if body.Channel != "" {
			where = append(where, "channel=?")
			args = append(args, body.Channel)
		}
		_, err := q.ExecContext(ctx, "UPDATE segments SET closed=1 WHERE "+strings.Join(where, " AND "), args...)
		return err
	})
	rules, err := a.Organize.RunRuleOrganizer(ctx)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	aiRes, _ := a.Organize.RunAIOrganizer(ctx, nil)
	a.invalidate()
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "rules": rules, "ai": aiRes})
}

func (a *App) handleAgentTasksControl(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MessageID int64  `json:"message_id"`
		Action    string `json:"action"`
	}
	if err := readJSONBody(w, r, &body, MaxBodyBytes); err != nil || body.MessageID <= 0 {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "message_id and action required"})
		return
	}
	row, err := a.Organize.ControlTask(r.Context(), body.MessageID, body.Action)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	a.invalidate()
	writeJSON(w, r, http.StatusOK, row)
}

func (a *App) handleAgentSubmit(w http.ResponseWriter, r *http.Request) {
	p := principalFromCtx(r.Context())
	if !p.HasScope("organize") {
		writeScopeForbidden(w, r, "organize")
		return
	}
	var raw json.RawMessage
	if err := readJSONBody(w, r, &raw, MaxBodyBytes); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	res, err := a.Organize.SubmitResults(r.Context(), string(raw), "agent")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	a.invalidate()
	writeJSON(w, r, http.StatusOK, res)
}

func (a *App) handleArkTest(w http.ResponseWriter, r *http.Request) {
	res, err := a.Ark.Ping(r.Context())
	if err != nil {
		writeArkErr(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":     true,
		"label":  res["label"],
		"user":   res["user"],
		"limits": res["limits"],
	})
}

func (a *App) handleArkPush(w http.ResponseWriter, r *http.Request) {
	var body map[string]json.RawMessage
	if err := readJSONBody(w, r, &body, MaxBodyBytes); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "unit_id required", "code": "INVALID"})
		return
	}
	unitID, ok := parsePositiveIDRaw(body["unit_id"])
	if !ok {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "unit_id required", "code": "INVALID"})
		return
	}
	note := parseNoteRaw(body["note"], 4000)
	res, err := a.Ark.PushUnit(r.Context(), unitID, note)
	if err != nil {
		writeArkErr(w, err)
		return
	}
	a.invalidate()
	writeJSON(w, r, http.StatusOK, res)
}

func (a *App) handleArkStatus(w http.ResponseWriter, r *http.Request) {
	var body map[string]json.RawMessage
	if err := readJSONBody(w, r, &body, MaxBodyBytes); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "unit_id required", "code": "INVALID"})
		return
	}
	unitID, ok := parsePositiveIDRaw(body["unit_id"])
	if !ok {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "unit_id required", "code": "INVALID"})
		return
	}
	res, err := a.Ark.RefreshStatus(r.Context(), unitID)
	if err != nil {
		writeArkErr(w, err)
		return
	}
	a.invalidate()
	writeJSON(w, r, http.StatusOK, res)
}

func (a *App) handleArkRetry(w http.ResponseWriter, r *http.Request) {
	var body map[string]json.RawMessage
	if err := readJSONBody(w, r, &body, MaxBodyBytes); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "id required", "code": "INVALID"})
		return
	}
	id, ok := parsePositiveIDRaw(body["id"])
	if !ok {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "id required", "code": "INVALID"})
		return
	}
	okRetry, err := a.Ark.Retry(r.Context(), id)
	if err != nil {
		writeArkErr(w, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": okRetry})
}

func writeArkErr(w http.ResponseWriter, err error) {
	var aerr *ark.ArkError
	if errors.As(err, &aerr) {
		st := http.StatusBadGateway
		if aerr.Code == "ARK_NOT_CONFIGURED" {
			st = http.StatusBadRequest
		}
		code := aerr.Code
		if code == "" {
			if aerr.Status > 0 {
				code = "HTTP_" + strconv.Itoa(aerr.Status)
			} else {
				code = "NETWORK"
			}
		}
		out := map[string]any{"error": aerr.Message, "code": code}
		if aerr.RetryAfter != nil {
			out["retry_after"] = *aerr.RetryAfter
		}
		writeJSON(w, nil, st, out)
		return
	}
	if errors.Is(err, ark.ErrNotFound) {
		writeJSON(w, nil, http.StatusNotFound, map[string]string{"error": err.Error(), "code": "NOT_FOUND"})
		return
	}
	writeDomainError(w, err)
}

func parsePositiveASCIIInt(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func parsePositiveIDRaw(raw json.RawMessage) (int64, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, false
	}
	if s[0] == '"' {
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return 0, false
		}
		return parsePositiveASCIIInt(strings.TrimSpace(str))
	}
	return parsePositiveASCIIInt(s)
}

func parseNoteRaw(raw json.RawMessage, maxRunes int) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" || s == "false" {
		return ""
	}
	switch s[0] {
	case '"':
		var str string
		if err := json.Unmarshal(raw, &str); err == nil {
			return truncateRunes(str, maxRunes)
		}
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		var num float64
		if err := json.Unmarshal(raw, &num); err == nil && num == 0 {
			return ""
		}
	case '[':
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err == nil && len(arr) == 0 {
			return ""
		}
	case '{':
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err == nil && len(obj) == 0 {
			return ""
		}
	}
	return truncateRunes(s, maxRunes)
}

func parsePositiveID(v any) (int64, bool) {
	switch x := v.(type) {
	case json.RawMessage:
		return parsePositiveIDRaw(x)
	case json.Number:
		return parsePositiveASCIIInt(strings.TrimSpace(x.String()))
	case float64:
		if x >= 1 && x < (1<<53) && float64(int64(x)) == x {
			return int64(x), true
		}
	case int64:
		if x > 0 {
			return x, true
		}
	case int:
		if x > 0 {
			return int64(x), true
		}
	case string:
		return parsePositiveASCIIInt(strings.TrimSpace(x))
	}
	return 0, false
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i]
		}
		n++
	}
	return s
}

func anyInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), true
	case int64:
		return x, true
	case int:
		return int64(x), true
	}
	return 0, false
}

func anyStrSlice(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s, ok := it.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func stringValue(v any) string {
	s, _ := v.(string)
	return s
}
