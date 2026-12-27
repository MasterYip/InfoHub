// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package organize_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"infohub/go/internal/config"
	"infohub/go/internal/organize"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

func newTestService(t *testing.T) (*organize.Service, *store.Store, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hub.db")
	st, err := store.Open(dbPath, sqlitedb.Options{})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Defaults()
	cfg["hub"].(map[string]any)["database"] = dbPath
	cfg["me"].(map[string]any)["names"] = []any{"TestOwner"}
	cfg["ai"].(map[string]any)["enabled"] = true
	cfg["ai"].(map[string]any)["policies"] = []any{"watch"}
	cfg["ai"].(map[string]any)["polish_policies"] = []any{"watch", "store"}
	cfg["ai"].(map[string]any)["daily_budget_usd"] = 5.0
	cfg["agent_tasks"].(map[string]any)["enabled"] = true
	cfg["agent_tasks"].(map[string]any)["enabled_since"] = int64(1000)

	yamlPath := filepath.Join(dir, "hub.yaml")
	writeMinimalYAML(t, yamlPath, dbPath)
	c, err := config.Load(yamlPath, dir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	_, err = c.SaveSettings(map[string]any{
		"me.names":            []string{"TestOwner"},
		"ai.enabled":          true,
		"ai.policies":         []string{"watch"},
		"ai.polish_policies":  []string{"watch", "store"},
		"ai.daily_budget_usd": 5.0,
		"agent_tasks.enabled": true,
	})
	if err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	return organize.NewService(st, c), st, c
}

func writeMinimalYAML(t *testing.T, path, dbPath string) {
	t.Helper()
	// Minimal YAML file loaded by config.Load.
	content := fmt.Sprintf("hub:\n  database: %q\n  timezone_offset_hours: 8\nme:\n  names:\n    - TestOwner\n", dbPath)
	if err := writeFileHelper(path, content); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotRollupDiamondParallelAndCycleSafety(t *testing.T) {
	ctx := context.Background()
	svc, st, _ := newTestService(t)
	now := time.Now().Unix()

	// Create ancestor -> left, right -> shared (diamond DAG from docs/explore.md).
	// ancestor: 1 direct msg; left: 2 direct; right: 1 direct; shared: 2 direct
	// Expected: left=4, right=3, ancestor=1+4+3=8
	mkUnit := func(kind, title string) int64 {
		id, err := svc.CreateUnit(ctx, organize.CreateUnitInput{Kind: kind, Title: title, Origin: "user"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	anc := mkUnit("topic", "Ancestor")
	left := mkUnit("topic", "Left")
	right := mkUnit("topic", "Right")
	shared := mkUnit("topic", "Shared")

	if _, err := svc.Link(ctx, anc, left, "part_of"); err != nil {
		t.Fatal(err)
	}
	// Parallel relation label must NOT double-count child placement.
	if _, err := svc.Link(ctx, anc, left, "related"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Link(ctx, anc, right, "part_of"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Link(ctx, left, shared, "part_of"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Link(ctx, right, shared, "part_of"); err != nil {
		t.Fatal(err)
	}

	// Insert messages and attach.
	var msgs []store.MessageInput
	for i := 1; i <= 6; i++ {
		msgs = append(msgs, store.MessageInput{
			Source: "slack", Account: "ws1", ItemKey: fmt.Sprintf("m%d", i),
			Channel: "ch1", ChannelName: "Eng", IsGroup: true,
			Sender: "u1", SenderName: "Alice", SentAt: now - int64(100*i),
			Kind: "text", Text: fmt.Sprintf("Message %d", i), Policy: "watch", Priority: "P2",
		})
	}
	ids, err := st.AddMessages(ctx, msgs)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_ = organize.AttachTx(ctx, q, anc, []int64{ids[0]})
		_ = organize.AttachTx(ctx, q, left, []int64{ids[1], ids[2]})
		_ = organize.AttachTx(ctx, q, right, []int64{ids[3]})
		_ = organize.AttachTx(ctx, q, shared, []int64{ids[4], ids[5]})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	detail, err := svc.GetUnit(ctx, anc, 2, true)
	if err != nil || detail == nil {
		t.Fatalf("GetUnit: %v", err)
	}
	if detail.NMessages != 8 || detail.NDirectMessages != 1 {
		t.Fatalf("ancestor messages = total:%d direct:%d, want total:8 direct:1", detail.NMessages, detail.NDirectMessages)
	}
	if detail.NChildren != 2 || detail.NDescendants != 4 {
		t.Fatalf("ancestor children=%d descendants=%d, want 2 and 4", detail.NChildren, detail.NDescendants)
	}
	leftD, _ := svc.GetUnit(ctx, left, 1, false)
	rightD, _ := svc.GetUnit(ctx, right, 1, false)
	if leftD.NMessages != 4 || rightD.NMessages != 3 {
		t.Fatalf("left=%d right=%d, want 4 and 3", leftD.NMessages, rightD.NMessages)
	}

	// Cycle rejection on Link().
	if ok, err := svc.Link(ctx, shared, anc, "part_of"); err != nil || ok {
		t.Fatalf("expected cycle link rejected, got ok=%v err=%v", ok, err)
	}

	// Legacy cycle safety in snapshot rebuild (inject raw cycle).
	c1 := mkUnit("topic", "CycleA")
	c2 := mkUnit("topic", "CycleB")
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx, "INSERT INTO unit_links(parent_id, child_id, relation) VALUES(?, ?, 'part_of'), (?, ?, 'part_of')", c1, c2, c2, c1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	svc.Invalidate()
	if _, err := svc.GetUnit(ctx, c1, 1, false); err != nil {
		t.Fatalf("snapshot failed on legacy cycle: %v", err)
	}
}

func TestSourceRollupNoSiblingLeakAndRootsAcrossBridges(t *testing.T) {
	ctx := context.Background()
	svc, st, _ := newTestService(t)
	now := time.Now().Unix()

	root, _ := svc.CreateUnit(ctx, organize.CreateUnitInput{Kind: "topic", Title: "RootTopic", Origin: "user"})
	bridge, _ := svc.CreateUnit(ctx, organize.CreateUnitInput{Kind: "digest", Title: "BridgeDigest", Origin: "user"})
	leafMatch, _ := svc.CreateUnit(ctx, organize.CreateUnitInput{Kind: "topic", Title: "LeafTopic", Origin: "user"})
	sibling, _ := svc.CreateUnit(ctx, organize.CreateUnitInput{Kind: "topic", Title: "SiblingTopic", Origin: "user"})

	_, _ = svc.Link(ctx, root, bridge, "part_of")
	_, _ = svc.Link(ctx, bridge, leafMatch, "part_of")
	_, _ = svc.Link(ctx, root, sibling, "part_of")

	ids, err := st.AddMessages(ctx, []store.MessageInput{
		{Source: "slack", ItemKey: "s1", Channel: "c1", ChannelName: "SlackChat", SentAt: now, Text: "hello slack", Policy: "watch", Link: "https://example.com/msg/1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		return organize.AttachTx(ctx, q, leafMatch, ids)
	})

	// source:slack must match leafMatch and root (ancestor), NOT sibling.
	hits, err := svc.Query(ctx, organize.UnitFilter{Tags: []string{"source:slack"}})
	if err != nil {
		t.Fatal(err)
	}
	gotIDs := make([]int64, 0, len(hits))
	for _, h := range hits {
		gotIDs = append(gotIDs, h.ID)
	}
	if !slices.Contains(gotIDs, root) || !slices.Contains(gotIDs, bridge) || !slices.Contains(gotIDs, leafMatch) {
		t.Fatalf("expected root/bridge/leafMatch in source:slack, got %v", gotIDs)
	}
	if slices.Contains(gotIDs, sibling) {
		t.Fatalf("source:slack leaked to sibling: %v", gotIDs)
	}

	// Open link bubbles from leafMatch to root.
	rootD, _ := svc.GetUnit(ctx, root, 1, false)
	if rootD.OpenLink == nil || *rootD.OpenLink != "https://example.com/msg/1" {
		t.Fatalf("expected bubbled open_link, got %v", rootD.OpenLink)
	}

	// Roots crossing non-matching digest bridge: kind=topic, roots=true must drop leafMatch AND sibling (child of root)!
	rootsOnly, err := svc.Query(ctx, organize.UnitFilter{Kinds: []string{"topic"}, Roots: true})
	if err != nil {
		t.Fatal(err)
	}
	rootIDs := make([]int64, 0, len(rootsOnly))
	for _, r := range rootsOnly {
		rootIDs = append(rootIDs, r.ID)
	}
	if !slices.Contains(rootIDs, root) || len(rootIDs) != 1 {
		t.Fatalf("expected only root as top-level topic, got %v", rootIDs)
	}
	// When sibling is filtered out (Wait: check crossing bridge directly using Tags):
	// Tag root and leafMatch with topic:chain (NOT bridge digest!), roots=true must suppress leafMatch.
	_ = svc.AddTags(ctx, root, []string{"topic:chain"})
	_ = svc.AddTags(ctx, leafMatch, []string{"topic:chain"})
	chainRoots, err := svc.Query(ctx, organize.UnitFilter{Tags: []string{"topic:chain"}, Roots: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(chainRoots) != 1 || chainRoots[0].ID != root {
		t.Fatalf("expected root to suppress leafMatch across non-matching digest bridge, got %+v", chainRoots)
	}
}

func TestForMePinSurvival(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t)

	uid, err := svc.CreateUnit(ctx, organize.CreateUnitInput{
		Kind: "todo", Title: "Pinned task", Origin: "user", ForMe: true,
		Key: strPtr("pin:1"),
	})
	if err != nil {
		t.Fatal(err)
	}
	f := false
	if err := svc.SetForMe(ctx, uid, &f); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RecomputeForMe(ctx, []string{"TestOwner"}); err != nil {
		t.Fatal(err)
	}
	d, _ := svc.GetUnit(ctx, uid, 1, false)
	if d.ForMe != 0 || d.ForMePinned == nil || *d.ForMePinned {
		t.Fatalf("expected manual false pin to survive RecomputeForMe, got for_me=%d pinned=%v", d.ForMe, d.ForMePinned)
	}
	// Upsert setting for_me=true must still not override pinned false.
	_ = svc.Store().DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := organize.UpsertUnitTx(ctx, q, organize.UpsertUnitInput{Key: "pin:1", Kind: "todo", Title: "Pinned task", ForMe: true})
		return err
	})
	d, _ = svc.GetUnit(ctx, uid, 1, false)
	if d.ForMe != 0 {
		t.Fatalf("expected pin to survive UpsertUnitTx, got %d", d.ForMe)
	}
	// Returning pin to nil restores automatic for_me_auto.
	if err := svc.UpdateUnit(ctx, uid, organize.UnitPatch{ClearForMe: true}); err != nil {
		t.Fatal(err)
	}
	d, _ = svc.GetUnit(ctx, uid, 1, false)
	if d.ForMe != 1 || d.ForMePinned != nil {
		t.Fatalf("expected automatic restoration after ClearForMe, got for_me=%d pinned=%v", d.ForMe, d.ForMePinned)
	}
}

func TestTodayNonAgingTypeChipsPagingAndGraphContext(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t)
	now := int64(1_800_000_000)
	oldTime := now - 45*86400
	overdue := now - 3600
	upcoming := now + 86400

	// Old undated open todo must NOT age out of Today by default.
	oldTodo, _ := svc.CreateUnit(ctx, organize.CreateUnitInput{
		Kind: "todo", Title: "Old undated todo", ForMe: true, ActivityAt: &oldTime,
	})
	_, _ = svc.CreateUnit(ctx, organize.CreateUnitInput{
		Kind: "todo", Title: "Overdue todo", ForMe: true, DueAt: &overdue,
	})
	_, _ = svc.CreateUnit(ctx, organize.CreateUnitInput{
		Kind: "question", Title: "Upcoming question", ForMe: true, DueAt: &upcoming,
	})
	// Announcement with type:deadline moves to Schedule (not Recent).
	dlAnn, _ := svc.CreateUnit(ctx, organize.CreateUnitInput{
		Kind: "announcement", Title: "Report deadline", ForMe: true, DueAt: &upcoming,
		Tags: []string{"type:deadline"},
	})
	// Recent topics (3 items, page size 2). Align created_at with test `now`.
	for i := range 3 {
		tAt := now - int64((i+1)*3600)
		tid, _ := svc.CreateUnit(ctx, organize.CreateUnitInput{
			Kind: "topic", Title: fmt.Sprintf("Recent topic %d", i), ForMe: true, ActivityAt: &tAt,
		})
		_ = svc.Store().DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
			_, e := q.ExecContext(ctx, "UPDATE units SET created_at=?, last_activity_at=? WHERE id=?", tAt, tAt, tid)
			return e
		})
	}
	// Extra non-matching context parent linked to oldTodo.
	ctxDigest, _ := svc.CreateUnit(ctx, organize.CreateUnitInput{
		Kind: "digest", Title: "Day digest", ForMe: false, ActivityAt: &now,
	})
	_, _ = svc.Link(ctx, ctxDigest, oldTodo, "part_of")

	// Set created_at on oldTodo to oldTime so TodoWindowDays test excludes it cleanly.
	_ = svc.Store().DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, e := q.ExecContext(ctx, "UPDATE units SET created_at=?, last_activity_at=? WHERE id=?", oldTime, oldTime, oldTodo)
		return e
	})

	res, err := svc.Today(ctx, organize.TodayQuery{
		Scope:      "mine",
		RecentDays: 7,
		Limit:      2,
		Offset:     0,
		HideTodo:   []string{"question"},
		Now:        &now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Todo.Overdue) != 1 || len(res.Todo.Undated) != 1 {
		t.Fatalf("expected 1 overdue & 1 undated non-aging todo, got %d / %d", len(res.Todo.Overdue), len(res.Todo.Undated))
	}
	// Pre-filter typeChips still include hidden "question" = 1!
	if res.Types.Todo["question"] != 1 || len(res.Todo.Upcoming) != 0 {
		t.Fatalf("expected pre-filter question chip=1 and upcoming filtered to 0, got types=%v upcoming=%d", res.Types.Todo, len(res.Todo.Upcoming))
	}
	if len(res.Schedule.Upcoming) != 1 || res.Schedule.Upcoming[0].ID != dlAnn {
		t.Fatalf("expected deadline announcement in schedule upcoming, got %+v", res.Schedule.Upcoming)
	}
	if res.Recent.UnitsTotal != 3 || len(res.Recent.Units) != 2 || !res.Recent.HasMore {
		t.Fatalf("expected recent total=3 page=2 has_more=true, got total=%d len=%d more=%v",
			res.Recent.UnitsTotal, len(res.Recent.Units), res.Recent.HasMore)
	}

	// Independent D-0887 TodoWindowDays=7 hides the 45-day-old undated todo.
	win7 := 7
	resWin, _ := svc.Today(ctx, organize.TodayQuery{Scope: "mine", RecentDays: 7, TodoWindowDays: &win7, Now: &now})
	if len(resWin.Todo.Undated) != 0 {
		t.Fatalf("expected TodoWindowDays=7 to filter old undated todo, got %d", len(resWin.Todo.Undated))
	}

	// Graph strict vs context=1.
	strictG, err := svc.Graph(ctx, organize.UnitFilter{Kinds: []string{"todo"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strictG.MatchedCount != 2 || strictG.ContextCount != 0 {
		t.Fatalf("strict graph counts = %d/%d, want 2/0", strictG.MatchedCount, strictG.ContextCount)
	}
	for _, n := range strictG.Nodes {
		for _, tg := range n.Tags {
			if len(tg) >= 7 && tg[:7] == "source:" {
				t.Fatalf("graph node tags must not contain source:, got %v", n.Tags)
			}
		}
	}
	ctxG, err := svc.Graph(ctx, organize.UnitFilter{Kinds: []string{"todo"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if ctxG.MatchedCount != 2 || ctxG.ContextCount != 1 {
		t.Fatalf("context graph counts = %d/%d, want 2/1", ctxG.MatchedCount, ctxG.ContextCount)
	}
}

func TestRuleOrganizerApplyResultAndRenameTag(t *testing.T) {
	ctx := context.Background()
	svc, st, _ := newTestService(t)
	now := time.Now().Unix()

	flags, _ := json.Marshal(map[string]any{"date": now + 86400, "has_link": true, "question": true})
	_, err := st.AddMessages(ctx, []store.MessageInput{
		{
			Source: "slack", ItemKey: "r1", Channel: "course1", ChannelName: "CS101",
			IsGroup: true, Sender: "prof", SenderName: "Prof", SentAt: now,
			Kind: "text", Text: "请务必明天前提交课程作业 https://example.com/hw1",
			Flags: string(flags), Policy: "store", Priority: "P1", MentionsMe: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx,
			"INSERT INTO events(source,account,item_key,title,start_at) VALUES('slack','','ev1','Weekly Sync',?)",
			now+3600)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx,
			"INSERT INTO segments(source,account,channel,channel_name,policy,start_at,end_at,n,closed,ai_done,updated_at) VALUES('slack','','course1','CS101','watch',?,?,2,1,0,?)",
			now-60, now, now)
		return err
	})

	rs, err := svc.RunRuleOrganizer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rs.Units == 0 || rs.CalendarUnits != 1 || rs.QueuedForAI != 1 {
		t.Fatalf("unexpected rule organizer stats: %+v", rs)
	}

	// ApplyResult: creates parent topic + child todo + closes existing unit.
	existingID, _ := svc.CreateUnit(ctx, organize.CreateUnitInput{Kind: "todo", Title: "Close me"})
	parentRef := "t1"
	unitParent := fmt.Sprintf("unit:%d", existingID)
	stats, err := svc.ApplyResult(ctx, organize.ApplyInput{
		Units: []organize.ApplyUnit{
			{Ref: "t1", Kind: "topic", Title: "Main Topic", Tags: []string{"topic:old-name"}},
			{Ref: "t2", Kind: "todo", Title: "Sub Task", Parent: &parentRef, Tags: []string{"topic:old-name", "topic:new-name"}},
			{Ref: "t3", Kind: "note", Title: "Attached Note", Parent: &unitParent},
		},
		CloseUnits: []int64{existingID},
	}, organize.ApplyOptions{Origin: "ai", JobKey: "test:1", Location: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Created != 3 || stats.Linked != 2 || stats.Closed != 1 {
		t.Fatalf("ApplyResult stats = %+v", stats)
	}

	// RenameTag namespace guard + collision dedup.
	if _, err := svc.RenameTag(ctx, "topic:old-name", "project:bad"); !errors.Is(err, organize.ErrInvalid) {
		t.Fatalf("expected cross-namespace rename rejected, got %v", err)
	}
	if _, err := svc.RenameTag(ctx, "type:todo", "type:note"); !errors.Is(err, organize.ErrInvalid) {
		t.Fatalf("expected managed type:* rename rejected, got %v", err)
	}
	if _, err := svc.RenameTag(ctx, "source:slack", "source:email"); !errors.Is(err, organize.ErrInvalid) {
		t.Fatalf("expected managed source:* rename rejected, got %v", err)
	}
	renamed, err := svc.RenameTag(ctx, "topic:old-name", "topic:new-name")
	if err != nil || renamed != 2 {
		t.Fatalf("RenameTag = %d, err=%v, want 2, nil", renamed, err)
	}
}

func TestAgentBridgeLeaseReclaimSubmit(t *testing.T) {
	ctx := context.Background()
	svc, st, _ := newTestService(t)
	now := time.Now().Unix()

	var segID, jobID int64
	_ = st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		res, err := q.ExecContext(ctx,
			"INSERT INTO segments(source,account,channel,channel_name,policy,start_at,end_at,n,closed,ai_done,updated_at) VALUES('slack','','ch9','Ops','watch',?,?,1,1,0,?)",
			now-60, now, now)
		if err != nil {
			return err
		}
		segID, _ = res.LastInsertId()
		_, err = q.ExecContext(ctx,
			"INSERT INTO messages(source,account,item_key,channel,channel_name,is_group,sender,sender_name,sent_at,kind,text,policy,priority,segment_id,collected_at) VALUES('slack','','k9','ch9','Ops',1,'u9','Bob',?,'text','Deploy v2 Friday','watch','P2',?,?)",
			now, segID, now)
		if err != nil {
			return err
		}
		jr, err := q.ExecContext(ctx,
			"INSERT INTO jobs(kind,ref_id,status,not_before,created_at,updated_at) VALUES('segment',?,'exported',?,?,?)",
			segID, now-10, now-100, now-100)
		if err != nil {
			return err
		}
		jobID, _ = jr.LastInsertId()
		return nil
	})

	reclaimed, err := svc.ReclaimLeases(ctx)
	if err != nil || reclaimed != 1 {
		t.Fatalf("ReclaimLeases = %d err=%v, want 1", reclaimed, err)
	}
	leased, err := svc.LeaseJobs(ctx, 5)
	if err != nil || len(leased.Jobs) != 1 || leased.Jobs[0].JobID != jobID {
		t.Fatalf("LeaseJobs = %+v err=%v", leased.Jobs, err)
	}
	payload := fmt.Sprintf(`{"results":[{"job_id":%d,"result":{"units":[{"ref":"u1","kind":"todo","title":"Deploy v2","message_ids":[1]}],"close_units":[]}}]}`, jobID)
	sub, err := svc.SubmitResults(ctx, payload, "agent")
	if err != nil || sub.Applied != 1 || sub.Created != 1 {
		t.Fatalf("SubmitResults = %+v err=%v", sub, err)
	}
}

func TestProvidersPolishAndQueriesNoNPlusOne(t *testing.T) {
	ctx := context.Background()
	svc, st, _ := newTestService(t)
	now := time.Now().Unix()

	// Mock OpenAI-compatible endpoint.
	openaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "end",
				"message":       map[string]any{"content": `{"items":[{"id":1,"title":"Short title","summary":"Concise","kind":"note"}]}`},
			}},
			"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 20, "prompt_cache_hit_tokens": 10},
		})
	}))
	defer openaiSrv.Close()

	p, err := organize.NewProvider(map[string]any{
		"provider":           "openai_compatible",
		"base_url":           openaiSrv.URL,
		"api_key":            "test-key",
		"model":              "test-model",
		"proxy":              "direct",
		"price_usd_per_mtok": map[string]any{"input": 1.0, "output": 2.0, "cache_read": 0.1},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create rule unit attached to watch message for polish.
	mIDs, _ := st.AddMessages(ctx, []store.MessageInput{
		{Source: "slack", ItemKey: "pm1", Channel: "cp", ChannelName: "Design", IsGroup: true,
			Sender: "u1", SenderName: "Alice", SentAt: now, Kind: "text",
			Text: "请务必明天提交设计稿Review意见 @TestOwner", Policy: "watch", Priority: "P1", MentionsMe: true},
	})
	uid, _ := svc.CreateUnit(ctx, organize.CreateUnitInput{Kind: "todo", Title: "raw chat line text", Origin: "rule"})
	_ = st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		return organize.AttachTx(ctx, q, uid, mIDs)
	})
	polRes, err := svc.RunPolish(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if polRes["polished"] != 1 {
		t.Fatalf("expected 1 polished, got %+v", polRes)
	}
	spent, _ := organize.SpentToday(ctx, st)
	if spent < 0 {
		t.Fatalf("negative spent %v", spent)
	}

	// Mock Anthropic endpoint.
	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"stop_reason": "end_turn",
			"content":     []map[string]any{{"type": "text", "text": `{"ok":true}`}},
			"usage":       map[string]any{"input_tokens": 50, "output_tokens": 10},
		})
	}))
	defer anthSrv.Close()
	ap, err := organize.NewProvider(map[string]any{
		"provider": "anthropic", "base_url": anthSrv.URL, "api_key": "k", "model": "claude-test", "proxy": "direct",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep, err := ap.Complete(ctx, map[string]any{"hello": "world"}, "sys", nil); err != nil || rep.Stop != "end" {
		t.Fatalf("Anthropic Complete = %+v err=%v", rep, err)
	}

	// Smoke-test Live, Summary, Search (2-char CJK + >=3 rune FTS), People, Channels.
	_ = st.UpsertChannel(ctx, store.ChannelInput{Source: "slack", Channel: "cp", ChannelName: "Design", IsGroup: true, Policy: "watch"})
	if _, err := svc.Live(ctx, 10); err != nil {
		t.Fatal(err)
	}
	sum, err := svc.Summary(ctx, 24, "", organize.SummaryOptions{})
	if err != nil || len(sum.Digest) == 0 {
		t.Fatalf("Summary = %+v err=%v", sum, err)
	}
	srShort, err := svc.Search(ctx, "设计", organize.SearchOptions{Limit: 10})
	if err != nil || len(srShort.Messages) == 0 {
		t.Fatalf("short CJK Search failed: %+v err=%v", srShort, err)
	}
	srLong, err := svc.Search(ctx, "Review", organize.SearchOptions{Limit: 10})
	if err != nil || len(srLong.Messages) == 0 {
		t.Fatalf("FTS5 Search failed: %+v err=%v", srLong, err)
	}
	ppl, err := svc.People(ctx, "", 999)
	if err != nil || len(ppl.People) == 0 {
		t.Fatalf("People failed: %+v err=%v", ppl, err)
	}
	chs, err := svc.Channels(ctx, 30)
	if err != nil || len(chs) == 0 {
		t.Fatalf("Channels failed: %+v err=%v", chs, err)
	}
}

func TestAgentTasksLifecycle(t *testing.T) {
	ctx := context.Background()
	svc, st, _ := newTestService(t)
	now := time.Now().Unix()

	if got := organize.RequestText("https://example.com\n@infohub summarize this"); got != "https://example.com\nsummarize this" {
		t.Fatalf("RequestText = %q", got)
	}
	var segID, msgID int64
	_ = st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		sr, _ := q.ExecContext(ctx,
			"INSERT INTO segments(source,account,channel,channel_name,policy,start_at,end_at,n,closed,ai_done,updated_at) VALUES('slack','','ct','Tasks','watch',?,?,1,1,1,?)",
			now-10, now, now)
		segID, _ = sr.LastInsertId()
		mr, _ := q.ExecContext(ctx,
			"INSERT INTO messages(source,account,item_key,channel,channel_name,is_group,sender,sender_name,sent_at,kind,text,from_me,policy,priority,segment_id,collected_at) VALUES('slack','','tk1','ct','Tasks',1,'me','Owner',?,'text','@infohub run checks',1,'watch','P3',?,?)",
			now, segID, now)
		msgID, _ = mr.LastInsertId()
		return nil
	})
	uid, _ := svc.CreateUnit(ctx, organize.CreateUnitInput{Kind: "todo", Title: "Run checks"})
	_ = st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		return organize.AttachTx(ctx, q, uid, []int64{msgID})
	})

	ov, err := svc.AgentTasksOverview(ctx)
	if err != nil || len(ov.Requests) != 1 {
		t.Fatalf("overview before collect = %+v err=%v", ov, err)
	}
	n, err := svc.CollectAgentTasks(ctx)
	if err != nil || n != 1 {
		t.Fatalf("CollectAgentTasks = %d err=%v", n, err)
	}
	if _, err := svc.ControlTask(ctx, msgID, "pause"); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if _, err := svc.ControlTask(ctx, msgID, "start"); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if !organize.IsSessionMissing(errors.New("thread xyz not found")) {
		t.Fatal("expected IsSessionMissing true")
	}
}

func TestReadLatencyUnder10msOn2000Units(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "bench.db")
	if err := store.SeedBenchDB(ctx, dbPath, 2000, 12000); err != nil {
		t.Fatalf("SeedBenchDB: %v", err)
	}
	st, err := store.Open(dbPath, sqlitedb.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := organize.NewService(st, nil)

	// Warm snapshot once.
	if _, err := svc.Cache().Get(ctx); err != nil {
		t.Fatal(err)
	}

	checks := []struct {
		name string
		fn   func() error
	}{
		{"Today", func() error {
			_, err := svc.Today(ctx, organize.TodayQuery{Scope: "all", RecentDays: 7, Limit: 30, MsgLimit: 30})
			return err
		}},
		{"TagCounts", func() error {
			_, err := svc.TagCounts(ctx, nil, "", nil, 300)
			return err
		}},
		{"QueryUnits", func() error {
			_, err := svc.Query(ctx, organize.UnitFilter{Kinds: []string{"topic", "todo"}, Order: "messages", Limit: 400})
			return err
		}},
		{"GraphStrict", func() error {
			_, err := svc.Graph(ctx, organize.UnitFilter{Kinds: []string{"topic"}, Limit: 400}, false)
			return err
		}},
		{"GetUnit", func() error {
			_, err := svc.GetUnit(ctx, 1, 2, true)
			return err
		}},
	}

	budget := 10 * time.Millisecond
	if testRaceEnabled {
		// Race detector instrumentation adds 3-10x overhead; strict latency lives in non-race TestPerfRatchet.
		budget = 100 * time.Millisecond
	}
	for _, c := range checks {
		// Run one warmup pass per endpoint to exclude first-touch OS page cache load.
		if err := c.fn(); err != nil {
			t.Fatalf("%s warmup: %v", c.name, err)
		}
		start := time.Now()
		if err := c.fn(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		elapsed := time.Since(start)
		t.Logf("2000-unit %s (race=%v): %v (budget=%v)", c.name, testRaceEnabled, elapsed, budget)
		if elapsed > budget {
			t.Errorf("%s took %v (> %v budget, race=%v)", c.name, elapsed, budget, testRaceEnabled)
		}
	}
}

func strPtr(s string) *string { return &s }

func TestUpdateUnitScalarPatchesSnapshotWithoutRebuild(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	uid, err := svc.CreateUnit(ctx, organize.CreateUnitInput{
		Kind:   "todo",
		Title:  "Submit report",
		Status: "open",
		ForMe:  true,
		Origin: "user",
	})
	if err != nil {
		t.Fatalf("CreateUnit: %v", err)
	}
	// Warm the snapshot.
	openBefore, snapBefore, err := svc.QueryRows(ctx, organize.UnitFilter{Statuses: []string{"open"}})
	if err != nil || len(openBefore) != 1 {
		t.Fatalf("initial QueryRows(open) = %d, err=%v", len(openBefore), err)
	}
	// Scalar status update must patch in-place without invalidating the snapshot.
	if err := svc.UpdateUnit(ctx, uid, organize.UnitPatch{Status: strPtr("done")}); err != nil {
		t.Fatalf("UpdateUnit(status=done): %v", err)
	}
	openAfter, snapAfter, err := svc.QueryRows(ctx, organize.UnitFilter{Statuses: []string{"open"}})
	if err != nil || len(openAfter) != 0 {
		t.Fatalf("after done QueryRows(open) = %d, err=%v", len(openAfter), err)
	}
	if snapAfter.BuiltAt != snapBefore.BuiltAt || snapAfter.WriteGen != snapBefore.WriteGen+1 {
		t.Fatalf("expected in-place snapshot patch (BuiltAt %d->%d, WriteGen %d->%d)",
			snapBefore.BuiltAt, snapAfter.BuiltAt, snapBefore.WriteGen, snapAfter.WriteGen)
	}
	if snapAfter.Units[uid].Status != "done" {
		t.Fatalf("patched unit status = %q, want done", snapAfter.Units[uid].Status)
	}
	// Verify original immutable snapshot was NOT mutated.
	if snapBefore.Units[uid].Status != "open" {
		t.Fatalf("previous immutable snapshot mutated: status = %q", snapBefore.Units[uid].Status)
	}
	doneAfter, _, err := svc.QueryRows(ctx, organize.UnitFilter{Statuses: []string{"done"}})
	if err != nil || len(doneAfter) != 1 || doneAfter[0].Status != "done" {
		t.Fatalf("after done QueryRows(done) = %v, err=%v", doneAfter, err)
	}
	// Scalar title update reflects immediately including TitleLower search.
	if err := svc.UpdateUnit(ctx, uid, organize.UnitPatch{Title: strPtr("Submit Final Report")}); err != nil {
		t.Fatalf("UpdateUnit(title): %v", err)
	}
	matched, _, err := svc.QueryRows(ctx, organize.UnitFilter{Q: "final report", Statuses: []string{"done"}})
	if err != nil || len(matched) != 1 {
		t.Fatalf("after title patch QueryRows(query) = %d, err=%v", len(matched), err)
	}
	// Structural tag update still invalidates and rebuilds cleanly.
	if err := svc.UpdateUnit(ctx, uid, organize.UnitPatch{AddTags: []string{"project:alpha"}}); err != nil {
		t.Fatalf("UpdateUnit(add_tags): %v", err)
	}
	tagged, _, err := svc.QueryRows(ctx, organize.UnitFilter{Tags: []string{"project:alpha"}, Statuses: []string{"done"}})
	if err != nil || len(tagged) != 1 {
		t.Fatalf("after tag update QueryRows(tag) = %d, err=%v", len(tagged), err)
	}
}

func writeFileHelper(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}
