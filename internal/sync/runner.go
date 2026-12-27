// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package sync

import (
	"context"
	"maps"
	"strings"
	"sync"
	"time"

	"infohub/go/internal/config"
	"infohub/go/internal/store"
)

// PollJobSnapshot describes the current or most recent manual poll run.
type PollJobSnapshot struct {
	Status     string         `json:"status"` // "idle" | "running" | "completed" | "failed"
	StartedAt  *float64       `json:"started_at"`
	FinishedAt *float64       `json:"finished_at"`
	Result     map[string]any `json:"result"`
	Error      string         `json:"error"`
}

// Runner coordinates Layer 1 polling across enabled sources, segment maintenance,
// retention pruning, and non-blocking background poll jobs.
type Runner struct {
	Cfg      *config.Config
	Store    *store.Store
	Lark     *LarkAdapter
	Sidecars []SidecarSource

	OnPollComplete func(result map[string]any)

	mu    sync.Mutex
	state PollJobSnapshot
}

// NewRunner constructs a Runner wired with LarkAdapter and any registered sidecars.
func NewRunner(cfg *config.Config, st *store.Store) *Runner {
	return &Runner{
		Cfg:      cfg,
		Store:    st,
		Lark:     NewLarkAdapter(cfg, st),
		Sidecars: RegisteredSidecars(cfg),
		state:    PollJobSnapshot{Status: "idle"},
	}
}

// PollStatus returns a snapshot of the background poll job state.
func (r *Runner) PollStatus() PollJobSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := r.state
	if r.state.Result != nil {
		cp.Result = maps.Clone(r.state.Result)
	}
	return cp
}

// StartPoll starts one background SyncOnce if none is currently running.
// Always returns immediately with the active PollJobSnapshot.
func (r *Runner) StartPoll() PollJobSnapshot {
	r.mu.Lock()
	if r.state.Status == "running" {
		cp := r.state
		r.mu.Unlock()
		return cp
	}
	now := float64(time.Now().UnixNano()) / 1e9
	r.state = PollJobSnapshot{
		Status:    "running",
		StartedAt: &now,
	}
	cp := r.state
	r.mu.Unlock()

	go func() {
		res, err := r.SyncOnce(context.Background(), "")
		var errMsgs []string
		if err != nil {
			errMsgs = append(errMsgs, err.Error())
		}
		collectNestedErrors(res, &errMsgs)
		if r.OnPollComplete != nil {
			r.OnPollComplete(res)
		}
		fin := float64(time.Now().UnixNano()) / 1e9
		status := "completed"
		errStr := ""
		if len(errMsgs) > 0 {
			status = "failed"
			errStr = strings.Join(dedupeStrings(errMsgs), "; ")
		}
		r.mu.Lock()
		r.state = PollJobSnapshot{
			Status:     status,
			StartedAt:  r.state.StartedAt,
			FinishedAt: &fin,
			Result:     res,
			Error:      errStr,
		}
		r.mu.Unlock()
	}()
	return cp
}

// SyncOnce runs one Layer 1 sync round across enabled sources matching source
// ("" runs all enabled sources), then assigns/closes segments and prunes old rows.
// Database locks are never held across subprocess or network operations.
func (r *Runner) SyncOnce(ctx context.Context, source string) (map[string]any, error) {
	overrides, err := r.Store.Overrides(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}

	record := func(step string, stats map[string]any, stored int64, startedAt int64) {
		status := "ok"
		errStr := ""
		if w := asString(stats["waiting"]); w != "" {
			status = "waiting"
			errStr = w
		} else if e := asString(stats["error"]); e != "" {
			status = "error"
			errStr = e
		}
		_ = r.Store.LogPoll(ctx, store.PollEntry{
			Layer:     "sync",
			Source:    step,
			StartedAt: startedAt,
			Status:    status,
			Stored:    stored,
			Detail:    stats,
			Error:     errStr,
		})
		out[step] = stats
	}

	for _, sc := range r.Sidecars {
		if sc == nil || !sc.Enabled() {
			continue
		}
		name := sc.Name()
		if source != "" && source != name {
			continue
		}
		started := time.Now().Unix()
		res, serr := sc.SyncIntoDB(ctx, r.Cfg.Path)
		if serr != nil {
			if se, ok := serr.(*SidecarError); ok && se.Code == "not_found" {
				record(name, map[string]any{"waiting": serr.Error()}, 0, started)
			} else {
				record(name, map[string]any{"error": serr.Error()}, 0, started)
			}
		} else {
			var stored int64
			if st, ok := res["stats"].(map[string]any); ok {
				stored = int64(asFloat(st["stored"]))
			}
			record(name, res, stored, started)
		}
	}

	if (source == "" || source == "lark") && r.Lark != nil && r.Cfg.GetBool("sources.lark.enabled", false) {
		for _, acct := range ParseLarkAccounts(r.Cfg) {
			started := time.Now().Unix()
			stats, ids, lerr := r.Lark.PollAccount(ctx, acct, overrides)
			if lerr != nil {
				record("lark:"+acct.Name, map[string]any{"error": lerr.Error()}, 0, started)
			} else {
				record("lark:"+acct.Name, stats, int64(len(ids)), started)
			}
			if acct.Calendar {
				calStarted := time.Now().Unix()
				calStats, cerr := r.Lark.Calendar(ctx, acct)
				if cerr != nil {
					record("lark-calendar:"+acct.Name, map[string]any{"error": cerr.Error()}, 0, calStarted)
				} else {
					record("lark-calendar:"+acct.Name, calStats, 0, calStarted)
				}
			}
		}
	}

	gap := r.Cfg.GetInt("segment_gap_minutes", 12)
	capN := r.Cfg.GetInt("segment_max_messages", 80)
	newSegs, segErr := AssignSegments(ctx, r.Store, gap, capN)
	closedSegs, closeErr := CloseSegments(ctx, r.Store, gap, capN)
	segStats := map[string]any{
		"new":    newSegs,
		"closed": closedSegs,
	}
	if segErr != nil {
		segStats["error"] = segErr.Error()
	} else if closeErr != nil {
		segStats["error"] = closeErr.Error()
	}
	out["segments"] = segStats

	_, _, _ = r.Prune(ctx)
	return out, nil
}

// RefreshChannels refreshes channel metadata (name, mode, mute flag) for enabled sources.
func (r *Runner) RefreshChannels(ctx context.Context, source string) (map[string]any, error) {
	out := map[string]any{}
	if (source == "" || source == "lark") && r.Lark != nil && r.Cfg.GetBool("sources.lark.enabled", false) {
		for _, acct := range ParseLarkAccounts(r.Cfg) {
			started := time.Now().Unix()
			stats, err := r.Lark.RefreshChannels(ctx, acct)
			status := "ok"
			errStr := ""
			if err != nil {
				status = "error"
				errStr = err.Error()
				stats = map[string]any{"error": errStr}
			}
			_ = r.Store.LogPoll(ctx, store.PollEntry{
				Layer:     "sync",
				Source:    "lark-refresh:" + acct.Name,
				StartedAt: started,
				Status:    status,
				Detail:    stats,
				Error:     errStr,
			})
			out["lark-refresh:"+acct.Name] = stats
		}
	}
	return out, nil
}

// Doctor reports readiness for each configured source adapter.
func (r *Runner) Doctor(ctx context.Context) map[string]any {
	out := map[string]any{}
	if r.Lark != nil && r.Cfg.GetBool("sources.lark.enabled", false) {
		out["lark"] = r.Lark.Doctor(ctx)
	} else {
		out["lark"] = map[string]any{"enabled": false}
	}
	for _, sc := range r.Sidecars {
		if sc == nil {
			continue
		}
		if sc.Enabled() {
			doc, err := sc.Doctor(ctx)
			if err != nil {
				out[sc.Name()] = map[string]any{"error": err.Error()}
			} else {
				out[sc.Name()] = doc
			}
		} else {
			out[sc.Name()] = map[string]any{"enabled": false}
		}
	}
	return out
}

// Prune removes expired done/P3 messages (not linked to units) and old poll logs.
func (r *Runner) Prune(ctx context.Context) (messagesDeleted, pollsDeleted int64, err error) {
	return r.Store.Prune(ctx, r.Cfg.RetentionDays())
}

func collectNestedErrors(m map[string]any, out *[]string) {
	for k, v := range m {
		if k == "error" {
			if s := asString(v); s != "" {
				*out = append(*out, s)
			}
			continue
		}
		if sub, ok := v.(map[string]any); ok {
			collectNestedErrors(sub, out)
		}
	}
}

func dedupeStrings(items []string) []string {
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, s := range items {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
