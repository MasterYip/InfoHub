// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package organize

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"infohub/go/internal/config"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

type stubBriefProvider struct {
	replies []Reply
	idx     int
}

func (p *stubBriefProvider) Complete(_ context.Context, _ any, _ string, _ map[string]any) (Reply, error) {
	if p.idx >= len(p.replies) {
		return Reply{Text: `{}`, Stop: "end"}, nil
	}
	r := p.replies[p.idx]
	p.idx++
	return r, nil
}

func TestTaskContextLiveSQLAndWhitespaceBrief(t *testing.T) {
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "config")
	_ = os.MkdirAll(cfgDir, 0o755)
	cfgPath := filepath.Join(cfgDir, "hub.local.yaml")
	if err := os.WriteFile(cfgPath, []byte("ai:\n  enabled: true\n  daily_budget_usd: 5.0\n  policies: [watch]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath, tmp)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(tmp, "hub.db"), sqlitedb.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := NewService(st, cfg)
	ctx := context.Background()
	now := time.Now().Unix()

	// Warm the SnapshotCache BEFORE inserting new units to prove live SQL catches them.
	if _, err := svc.cache.Get(ctx); err != nil {
		t.Fatal(err)
	}
	var rootID, linkedID, tagID, taskID int64
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		r1, _ := q.ExecContext(ctx, "INSERT INTO units(key,kind,title,summary,status,origin,created_at,updated_at,last_activity_at) VALUES('u:r','todo','Root','S','open','ai',?,?,?)", now, now, now)
		rootID, _ = r1.LastInsertId()
		r2, _ := q.ExecContext(ctx, "INSERT INTO units(key,kind,title,summary,status,origin,created_at,updated_at,last_activity_at) VALUES('u:l','note','Linked','S','open','ai',?,?,?)", now, now, now)
		linkedID, _ = r2.LastInsertId()
		r3, _ := q.ExecContext(ctx, "INSERT INTO units(key,kind,title,summary,status,origin,created_at,updated_at,last_activity_at) VALUES('u:t','note','SharedTag','S','open','ai',?,?,?)", now, now, now)
		tagID, _ = r3.LastInsertId()
		_, _ = q.ExecContext(ctx, "INSERT INTO unit_links(parent_id, child_id, relation) VALUES(?, ?, 'part_of')", rootID, linkedID)
		_, _ = q.ExecContext(ctx, "INSERT INTO unit_tags(unit_id, tag) VALUES(?, 'topic:gpu'), (?, 'topic:gpu')", rootID, tagID)
		m1, _ := q.ExecContext(ctx, "INSERT INTO messages(source,account,item_key,channel,channel_name,is_group,sender,sender_name,sent_at,kind,text,from_me,policy,collected_at) VALUES('lark','a','m1','c1','Lab',1,'u1','Bob',?,'text','hello',1,'watch',?)", now, now)
		mid1, _ := m1.LastInsertId()
		_, _ = q.ExecContext(ctx, "INSERT INTO unit_messages(unit_id, message_id) VALUES(?, ?), (?, ?), (?, ?)", rootID, mid1, linkedID, mid1, tagID, mid1)
		tr, err := q.ExecContext(ctx, "INSERT INTO agent_tasks(unit_id, message_id, prompt, workspace, status, created_at, updated_at) VALUES(?, ?, 'do it', ?, 'pending', ?, ?)", rootID, mid1, tmp, now, now)
		if err != nil {
			return err
		}
		taskID, err = tr.LastInsertId()
		return err
	}); err != nil {
		t.Fatal(err)
	}

	msg := ContextMessage{Source: "lark", Account: "a", Channel: "c1", ChannelName: "Lab", SentAt: now}
	cands, err := svc.ContextCandidates(ctx, rootID, msg, []string{"watch"})
	if err != nil {
		t.Fatal(err)
	}
	found := map[int64]bool{}
	for _, c := range cands {
		found[c["id"].(int64)] = true
	}
	if !found[linkedID] || !found[tagID] {
		t.Fatalf("live SQL ContextCandidates missed fresh units: got=%v want linked=%d tag=%d", found, linkedID, tagID)
	}

	// Whitespace-only brief must be rejected.
	prov := &stubBriefProvider{replies: []Reply{
		{Text: `{"unit_ids":[]}`, Stop: "end"},
		{Text: `{"brief":"   \n\t  "}`, Stop: "end"},
	}}
	_, err = svc.PrepareTaskContext(ctx, AgentTaskRow{ID: taskID, UnitID: rootID, Prompt: "do it"}, msg, nil, prov)
	if err == nil || !strings.Contains(err.Error(), "empty task brief") {
		t.Fatalf("expected empty task brief error, got: %v", err)
	}
}
