// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"infohub/go/internal/auth"
	"infohub/go/internal/organize"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

const (
	// AgentMaxBytes caps request and response payloads on /api/agent/v1.
	AgentMaxBytes = 1 << 20
	// AgentRateLimit caps requests per minute per principal.
	AgentRateLimit = 120
	// AgentIdempotencyTTL retains idempotent write responses for 60 seconds.
	AgentIdempotencyTTL = 60 * time.Second
)

// Domain errors mapped to HTTP status codes by internal/server.
var (
	ErrAgentForbidden   = errors.New("agent: insufficient scope")
	ErrAgentRateLimited = errors.New("agent: rate limit exceeded")
	ErrAgentTooLarge    = errors.New("agent: payload exceeds 1 MiB limit")
	ErrAgentNotFound    = errors.New("agent: not found")
)

type idemEntry struct {
	payload []byte
	expires time.Time
}

// AgentAPI implements the scoped /api/agent/v1 tool and query facade.
type AgentAPI struct {
	Svc      *organize.Service
	Registry *ToolRegistry
	Now      func() time.Time

	mu    sync.Mutex
	rates map[string][]time.Time
	idem  map[string]idemEntry
}

// NewAgentAPI constructs an AgentAPI backed by svc and tools.
func NewAgentAPI(svc *organize.Service, tools *ToolRegistry) *AgentAPI {
	if tools == nil {
		tools = DefaultTools()
	}
	return &AgentAPI{
		Svc:      svc,
		Registry: tools,
		Now:      time.Now,
		rates:    map[string][]time.Time{},
		idem:     map[string]idemEntry{},
	}
}

func (a *AgentAPI) nowTime() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// CheckRate enforces 120 requests per minute per principal.
func (a *AgentAPI) CheckRate(principal string) error {
	if principal == "" {
		principal = "anonymous"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.nowTime()
	cutoff := now.Add(-time.Minute)
	hist := a.rates[principal]
	kept := hist[:0]
	for _, ts := range hist {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= AgentRateLimit {
		a.rates[principal] = kept
		return ErrAgentRateLimited
	}
	a.rates[principal] = append(kept, now)
	return nil
}

// Tools returns discovery metadata and JSON schemas for all 13 tools.
func (a *AgentAPI) Tools() map[string]any {
	return map[string]any{
		"version": "v1",
		"tools":   a.Registry.List(),
	}
}

// Context returns a compact hub overview for agents.
func (a *AgentAPI) Context(ctx context.Context) (map[string]any, error) {
	stats, err := a.Svc.Store().StatsSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	tags, err := a.Svc.TagCounts(ctx, nil, "", nil, 40)
	if err != nil {
		return nil, err
	}
	tz := 8
	scope := "mine"
	if cfg := a.Svc.Config(); cfg != nil {
		tz = cfg.TimezoneOffsetHours()
		scope = cfg.GetString("apps.today_scope", "mine")
	}
	return map[string]any{
		"version":               "v1",
		"now":                   a.nowTime().Unix(),
		"timezone_offset_hours": tz,
		"today_scope":           scope,
		"stats":                 stats,
		"top_tags":              tags,
		"capabilities":          []string{"tools", "dry_run", "idempotency_key", "changes"},
	}, nil
}

// GetUnit returns an annotated unit detail document.
func (a *AgentAPI) GetUnit(ctx context.Context, id int64, depth int) (any, error) {
	if depth <= 0 {
		depth = 1
	}
	u, err := a.Svc.GetUnit(ctx, id, depth, true)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, ErrAgentNotFound
	}
	return AnnotateRefs(u), nil
}

// Changes returns units updated at or after since (ascending), annotated with ref & html_url.
func (a *AgentAPI) Changes(ctx context.Context, since int64, limit int) (map[string]any, error) {
	if limit <= 0 {
		limit = 100
	}
	limit = min(500, limit)
	snap, err := a.Svc.Cache().Get(ctx)
	if err != nil {
		return nil, err
	}
	type pair struct {
		upd int64
		id  int64
		u   *organize.UnitRec
	}
	var hits []pair
	for _, u := range snap.All {
		if u.UpdatedAt >= since {
			hits = append(hits, pair{upd: u.UpdatedAt, id: u.ID, u: u})
		}
	}
	// Sort ascending by (updated_at, id).
	for i := 1; i < len(hits); i++ {
		for j := i; j > 0 && (hits[j].upd < hits[j-1].upd || (hits[j].upd == hits[j-1].upd && hits[j].id < hits[j-1].id)); j-- {
			hits[j], hits[j-1] = hits[j-1], hits[j]
		}
	}
	hasMore := len(hits) > limit
	if hasMore {
		hits = hits[:limit]
	}
	items := make([]organize.UnitView, len(hits))
	nextSince := since
	for i, h := range hits {
		items[i] = h.u.ToView()
		if h.upd > nextSince {
			nextSince = h.upd
		}
	}
	return map[string]any{
		"items":      AnnotateRefs(items),
		"next_since": nextSince,
		"has_more":   hasMore,
	}, nil
}

// CallTool executes tool name under principal's scopes, rate limit, idempotency
// cache, optional online-backup dry_run isolation, audit logging, and 1 MiB cap.
func (a *AgentAPI) CallTool(ctx context.Context, principal auth.Principal, name string, args map[string]any, dryRun bool, idemKey string) ([]byte, error) {
	def, ok := a.Registry.Get(name)
	if !ok {
		return nil, ErrAgentNotFound
	}
	if !principal.HasScope(def.Scope) {
		return nil, fmt.Errorf("%w: tool %q requires scope %q", ErrAgentForbidden, name, def.Scope)
	}
	if err := a.CheckRate(principal.Name); err != nil {
		return nil, err
	}
	if args == nil {
		args = map[string]any{}
	}
	if def.Scope == "write" && !dryRun && idemKey != "" {
		cacheKey := principal.Name + "|" + name + "|" + idemKey
		if cached, ok := a.getIdem(cacheKey); ok {
			return cached, nil
		}
		raw, changed, err := a.execLive(ctx, principal, def, args)
		if err != nil {
			return nil, err
		}
		if len(raw) > AgentMaxBytes {
			return nil, ErrAgentTooLarge
		}
		if changed || len(raw) > 0 {
			a.putIdem(cacheKey, raw)
		}
		return raw, nil
	}
	if def.Scope == "write" && dryRun {
		raw, err := a.execDryRun(ctx, def, args)
		if err != nil {
			return nil, err
		}
		if len(raw) > AgentMaxBytes {
			return nil, ErrAgentTooLarge
		}
		return raw, nil
	}
	raw, _, err := a.execLive(ctx, principal, def, args)
	if err != nil {
		return nil, err
	}
	if len(raw) > AgentMaxBytes {
		return nil, ErrAgentTooLarge
	}
	return raw, nil
}

func (a *AgentAPI) execLive(ctx context.Context, principal auth.Principal, def ToolDef, args map[string]any) ([]byte, bool, error) {
	res, changed, err := def.Handler(ctx, a.Svc, args)
	if err != nil {
		return nil, false, err
	}
	if def.Scope == "write" {
		target := targetLabel(args)
		_ = a.Svc.Store().AuditAgentWrite(ctx, principal.Name, def.Name, target, changed)
		if changed {
			a.Svc.Invalidate()
		}
	}
	payload := map[string]any{"ok": true, "tool": def.Name, "dry_run": false, "changed": changed, "result": AnnotateRefs(res)}
	raw, err := json.Marshal(payload)
	return raw, changed, err
}

func (a *AgentAPI) execDryRun(ctx context.Context, def ToolDef, args map[string]any) ([]byte, error) {
	tmpDir, err := os.MkdirTemp("", "infohub-dryrun-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	dst := filepath.Join(tmpDir, "hub.db")
	if err := sqlitedb.BackupFile(ctx, a.Svc.Store().Path(), dst); err != nil {
		return nil, err
	}
	tmpStore, err := store.Open(dst, sqlitedb.Options{WALRestartBytes: -1})
	if err != nil {
		return nil, err
	}
	defer tmpStore.Close()

	tmpSvc := organize.NewService(tmpStore, a.Svc.Config())
	res, changed, err := def.Handler(ctx, tmpSvc, args)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{"ok": true, "tool": def.Name, "dry_run": true, "changed": changed, "result": AnnotateRefs(res)}
	return json.Marshal(payload)
}

func (a *AgentAPI) getIdem(key string) ([]byte, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ent, ok := a.idem[key]
	if !ok {
		return nil, false
	}
	if a.nowTime().After(ent.expires) {
		delete(a.idem, key)
		return nil, false
	}
	cp := make([]byte, len(ent.payload))
	copy(cp, ent.payload)
	return cp, true
}

func (a *AgentAPI) putIdem(key string, payload []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.nowTime()
	if len(a.idem) > 512 {
		for k, v := range a.idem {
			if now.After(v.expires) {
				delete(a.idem, k)
			}
		}
	}
	cp := make([]byte, len(payload))
	copy(cp, payload)
	a.idem[key] = idemEntry{payload: cp, expires: now.Add(AgentIdempotencyTTL)}
}

func targetLabel(args map[string]any) string {
	for _, k := range []string{"id", "parent_id", "old_tag", "title"} {
		if s := strArg(args, k); s != "" {
			return k + "=" + s
		}
	}
	return ""
}
