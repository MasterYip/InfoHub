// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"infohub/go/internal/organize"
	"infohub/go/internal/sqlitedb"
)

const viewerCacheTTL = 5 * time.Second

type viewerSnapshotCache struct {
	mu      sync.Mutex
	jsonStr string
	builtAt time.Time
}

func (a *App) viewerHandler() http.Handler {
	var cache viewerSnapshotCache
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w)
		if !viewerHostAllowed(r.Host) {
			writeJSON(w, r, http.StatusForbidden, map[string]string{"error": "forbidden host"})
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSON(w, r, http.StatusMethodNotAllowed, map[string]string{"error": "viewer is read-only"})
			return
		}
		p := r.URL.Path
		switch {
		case p == "/" || p == "/index.html" || strings.HasPrefix(p, "/unit/"):
			snap, err := a.buildViewerSnapshot(r.Context(), &cache)
			if err != nil {
				http.Error(w, "snapshot unavailable", http.StatusInternalServerError)
				return
			}
			a.serveIndex(w, r, snap)
		case p == "/api/health":
			writeJSON(w, r, http.StatusOK, map[string]any{
				"ok": true, "app": "infohub", "viewer": true, "web": a.assetVersion(), "version": a.Version,
			})
		case p == "/logo.svg" || p == "/logo.png" || p == "/favicon.ico" ||
			strings.HasPrefix(p, "/css/") || strings.HasPrefix(p, "/js/") || strings.HasPrefix(p, "/vendor/"):
			rel := strings.TrimPrefix(p, "/")
			if rel == "favicon.ico" {
				rel = "logo.svg"
			}
			serveAssets(a.Assets, w, r, rel)
		default:
			http.NotFound(w, r)
		}
	})
}

func (a *App) buildViewerSnapshot(ctx context.Context, cache *viewerSnapshotCache) (string, error) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.jsonStr != "" && time.Since(cache.builtAt) < viewerCacheTTL {
		return cache.jsonStr, nil
	}
	units, err := a.Organize.Query(ctx, organize.UnitFilter{Order: "activity", Limit: 1000})
	if err != nil {
		return "", err
	}
	tags, err := a.Organize.TagCounts(ctx, nil, "", nil, 300)
	if err != nil {
		return "", err
	}
	graph, err := a.Organize.Graph(ctx, organize.UnitFilter{Order: "activity", Limit: 400}, false)
	if err != nil {
		return "", err
	}
	snap, err := a.Organize.Cache().Get(ctx)
	if err != nil {
		return "", err
	}
	type viewerUnit struct {
		organize.UnitView
		Parents     []organize.UnitParent `json:"parents"`
		ChildrenIDs []int64               `json:"children_ids"`
		MessageIDs  []int64               `json:"message_ids"`
	}
	vUnits := make([]viewerUnit, 0, len(units))
	msgIDSet := map[int64]bool{}
	msgByUnit := map[int64][]int64{}
	if a.Store != nil {
		_ = a.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
			rows, err := sqlitedb.Query(ctx, q, "SELECT unit_id, message_id FROM unit_messages LIMIT 50000")
			if err != nil {
				return err
			}
			for _, r := range rows {
				uid, mid := r.Int("unit_id"), r.Int("message_id")
				if len(msgByUnit[uid]) < 20 {
					msgByUnit[uid] = append(msgByUnit[uid], mid)
					msgIDSet[mid] = true
				}
			}
			return nil
		})
	}
	for _, u := range units {
		parents := []organize.UnitParent{}
		for _, p := range snap.Parents[u.ID] {
			if pu, ok := snap.Units[p.ParentID]; ok {
				parents = append(parents, organize.UnitParent{ID: pu.ID, Kind: pu.Kind, Title: pu.Title, Relation: p.Relation})
			}
		}
		kids := snap.Children[u.ID]
		if kids == nil {
			kids = []int64{}
		}
		mids := msgByUnit[u.ID]
		if mids == nil {
			mids = []int64{}
		}
		vUnits = append(vUnits, viewerUnit{UnitView: u, Parents: parents, ChildrenIDs: kids, MessageIDs: mids})
	}
	messages := map[int64]map[string]any{}
	if a.Store != nil && len(msgIDSet) > 0 {
		ids := make([]int64, 0, min(len(msgIDSet), 2000))
		for id := range msgIDSet {
			ids = append(ids, id)
			if len(ids) >= 2000 {
				break
			}
		}
		_ = a.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
			rows, err := sqlitedb.Query(ctx, q,
				"SELECT id, source, channel_name, sender_name, sent_at, text FROM messages WHERE id IN ("+sqlitedb.Marks(len(ids))+")",
				sqlitedb.Args(ids)...)
			if err != nil {
				return err
			}
			for _, r := range rows {
				id := r.Int("id")
				messages[id] = map[string]any{
					"id": id, "source": r.Str("source"), "channel_name": r.Str("channel_name"),
					"sender_name": r.Str("sender_name"), "sent_at": r.Int("sent_at"), "text": r.Str("text"),
				}
			}
			return nil
		})
	}
	var views any = []any{}
	if a.Cfg != nil {
		if raw, ok := a.Cfg.Get("apps.views"); ok && raw != nil {
			views = raw
		}
	}
	encoded, err := json.Marshal(map[string]any{
		"units":        vUnits,
		"messages":     messages,
		"views":        views,
		"tags":         tags,
		"graph":        graph,
		"generated_at": time.Now().Unix(),
	})
	if err != nil {
		return "", err
	}
	cache.jsonStr = string(encoded)
	cache.builtAt = time.Now()
	return cache.jsonStr, nil
}
