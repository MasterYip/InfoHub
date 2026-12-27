// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"infohub/go/internal/sqlitedb"
)

func TestSchemaIndexesTriggersAndV2Migration(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	// Create a minimal v2-era database missing v3/v4 columns.
	raw, err := sqlitedb.Open(dbPath, sqlitedb.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Exec(`
		CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT);
		INSERT INTO meta VALUES('schema_version', '2');
		CREATE TABLE messages(id INTEGER PRIMARY KEY, source TEXT NOT NULL, account TEXT NOT NULL DEFAULT '',
			item_key TEXT NOT NULL, channel TEXT, channel_name TEXT, is_group INTEGER DEFAULT 0,
			sender TEXT, sender_name TEXT, sent_at INTEGER, kind TEXT, text TEXT, link TEXT,
			mentions_me INTEGER DEFAULT 0, from_me INTEGER DEFAULT 0, flags TEXT, policy TEXT,
			priority TEXT, labels TEXT, rule TEXT, segment_id INTEGER, done INTEGER DEFAULT 0,
			collected_at INTEGER, UNIQUE(source, account, item_key));
		CREATE TABLE channels(source TEXT, account TEXT DEFAULT '', channel TEXT, channel_name TEXT,
			is_group INTEGER, policy TEXT, unread INTEGER, last_at INTEGER, PRIMARY KEY(source, account, channel));
		CREATE TABLE units(id INTEGER PRIMARY KEY, key TEXT UNIQUE, kind TEXT, title TEXT, summary TEXT,
			status TEXT DEFAULT 'open', priority TEXT, due_at INTEGER, start_at INTEGER, end_at INTEGER,
			origin TEXT, confidence REAL, created_at INTEGER, updated_at INTEGER, last_activity_at INTEGER,
			reminded_at INTEGER);
		CREATE TABLE ark_pushes(id INTEGER PRIMARY KEY, ref TEXT NOT NULL UNIQUE, unit_id INTEGER, message_id INTEGER,
			idempotency_key TEXT NOT NULL, status TEXT NOT NULL, ark_id TEXT, ark_status TEXT,
			status_url TEXT, web_url TEXT, duplicate INTEGER DEFAULT 0, error TEXT, error_code TEXT,
			attempts INTEGER DEFAULT 0, next_at INTEGER DEFAULT 0, pushed_at INTEGER,
			created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
		INSERT INTO units(id, key, kind, title, summary) VALUES(1, 'legacy:1', 'note', 'Legacy Unit', 'kept');
	`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	st, err := Open(dbPath, sqlitedb.Options{})
	if err != nil {
		t.Fatalf("Open migrated v2 DB: %v", err)
	}
	defer st.Close()

	sv, ok, err := st.Meta(ctx, "schema_version")
	if err != nil || !ok || sv != "4" {
		t.Fatalf("schema_version = %q ok=%v err=%v", sv, ok, err)
	}

	wantIndexes := []string{
		"m_chan_pol", "m_src_sender", "m_seg_time", "m_from_me", "m_orphan",
		"s_open_pol", "s_closed_ai",
		"u_status_act", "u_upd_id", "u_pol",
		"j_queue", "p_layer_src", "p_fin",
	}
	if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q, "SELECT name FROM sqlite_master WHERE type='index'")
		if err != nil {
			return err
		}
		got := map[string]bool{}
		for _, r := range rows {
			got[r.Str("name")] = true
		}
		for _, idx := range wantIndexes {
			if !got[idx] {
				t.Errorf("missing additive index %q", idx)
			}
		}
		trigRows, err := sqlitedb.Query(ctx, q, "SELECT name FROM sqlite_master WHERE type='trigger'")
		if err != nil {
			return err
		}
		trigs := map[string]bool{}
		for _, r := range trigRows {
			trigs[r.Str("name")] = true
		}
		for _, tr := range []string{"messages_ai", "messages_au", "messages_ad", "units_ai", "units_au", "units_ad"} {
			if !trigs[tr] {
				t.Errorf("missing trigger %q", tr)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	stats, err := st.StatsSnapshot(ctx)
	if err != nil || stats.Units != 1 || stats.SchemaVersion != 4 {
		t.Fatalf("StatsSnapshot = %+v err=%v", stats, err)
	}
}

func TestStoreCRUDFTSPruneAndSchedules(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "hub.db"), sqlitedb.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().Unix()
	old := now - 120*86400
	ids, err := st.AddMessages(ctx, []MessageInput{
		{Source: "slack", ItemKey: "m1", Channel: "c1", ChannelName: "Lab", Sender: "s1", SenderName: "Alice", SentAt: now, Kind: "text", Text: "alpha unique token", Policy: "watch", Priority: "P1", Labels: []string{"lab"}},
		{Source: "slack", ItemKey: "m1", Channel: "c1", ChannelName: "Lab", Sender: "s1", SenderName: "Alice", SentAt: now, Kind: "text", Text: "duplicate", Policy: "watch"},
		{Source: "lark", Account: "org1", ItemKey: "m2", Channel: "c2", ChannelName: "Old", Sender: "s2", SenderName: "Bob", SentAt: old, Kind: "text", Text: "old prune target", Policy: "store", Priority: "P3"},
		{Source: "lark", Account: "org1", ItemKey: "m3", Channel: "c2", ChannelName: "Keep", Sender: "s2", SenderName: "Bob", SentAt: old, Kind: "text", Text: "old linked keep", Policy: "store", Priority: "P3"},
	})
	if err != nil || len(ids) != 3 {
		t.Fatalf("AddMessages ids=%v err=%v", ids, err)
	}

	// Incremental FTS5 update via messages_au (no rebuild).
	ok, err := st.UpdateMessageContent(ctx, ids[0], MessageContentUpdate{Text: "omega replacement token"})
	if err != nil || !ok {
		t.Fatalf("UpdateMessageContent ok=%v err=%v", ok, err)
	}
	if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		rowsOld, _ := sqlitedb.Query(ctx, q, "SELECT rowid FROM messages_fts WHERE messages_fts MATCH 'alpha'")
		rowsNew, err := sqlitedb.Query(ctx, q, "SELECT rowid FROM messages_fts WHERE messages_fts MATCH 'omega'")
		if err != nil {
			return err
		}
		if len(rowsOld) != 0 || len(rowsNew) != 1 {
			t.Fatalf("FTS incremental update failed: old=%d new=%d", len(rowsOld), len(rowsNew))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Link m3 to a unit so Prune preserves it.
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx, "INSERT INTO unit_messages(unit_id, message_id) VALUES(1, ?)", ids[2])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.LogPoll(ctx, PollEntry{Layer: "sync", Source: "slack", StartedAt: now - 120*86400, Status: "ok"}); err != nil {
		t.Fatal(err)
	}
	// Backdate poll finished_at for prune test.
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx, "UPDATE polls SET finished_at=?", old)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mDel, pDel, err := st.Prune(ctx, 90)
	if err != nil || mDel != 1 || pDel != 1 {
		t.Fatalf("Prune = (%d, %d, %v), want (1, 1, nil)", mDel, pDel, err)
	}

	// Channels, events, overrides, sessions, cursors, audit.
	muted := true
	if err := st.UpsertChannel(ctx, ChannelInput{Source: "lark", Account: "org1", Channel: "c2", ChannelName: "Old", IsGroup: true, Policy: "watch", Muted: &muted}); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkMessageDone(ctx, ids[0], true); err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceEvents(ctx, "lark", "org1", []EventInput{{ItemKey: "e1", Title: "Sync", StartAt: now}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetCursor(ctx, "slack", 42); err != nil {
		t.Fatal(err)
	}
	if c, ok, err := st.Cursor(ctx, "slack"); err != nil || !ok || c != 42 {
		t.Fatalf("Cursor = %d ok=%v err=%v", c, ok, err)
	}
	if err := st.AddOverride(ctx, "watch", "slack", "c1", "Lab"); err != nil {
		t.Fatal(err)
	}
	ov, err := st.Overrides(ctx)
	if err != nil || !ov["watch"][OverrideKey{Source: "slack", Value: "c1"}] {
		t.Fatalf("Overrides = %#v err=%v", ov, err)
	}
	if removed, err := st.RemoveOverride(ctx, "watch", "slack", "c1"); err != nil || !removed {
		t.Fatalf("RemoveOverride = %v %v", removed, err)
	}
	if err := st.CreateSession(ctx, Session{TokenHash: "h1", User: "ray", CreatedAt: now, ExpiresAt: now + 3600, LastSeen: now, Client: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(ctx, Session{TokenHash: "h2", User: "ray", CreatedAt: old, ExpiresAt: now - 10, LastSeen: old, Client: "old"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.GetSession(ctx, "h1"); err != nil || !ok {
		t.Fatalf("GetSession h1 failed: ok=%v err=%v", ok, err)
	}
	if err := st.TouchSession(ctx, "h1", now+5); err != nil {
		t.Fatal(err)
	}
	if n, err := st.PruneExpiredSessions(ctx, now); err != nil || n != 1 {
		t.Fatalf("PruneExpiredSessions = %d err=%v", n, err)
	}
	if err := st.DeleteSession(ctx, "h1"); err != nil {
		t.Fatal(err)
	}
	if err := st.AuditAgentWrite(ctx, "bot", "update_unit", "unit:1", true); err != nil {
		t.Fatal(err)
	}

	// Schedules lifecycle.
	sc, err := st.SaveSchedule(ctx, Schedule{Name: "Brief", Enabled: true, Mode: "daily", DailyTime: "09:00", Prompt: "summary"}, now-5, 0)
	if err != nil || sc.ID == 0 {
		t.Fatalf("SaveSchedule: %+v err=%v", sc, err)
	}
	due, err := st.DueSchedules(ctx, now)
	if err != nil || len(due) != 1 || due[0].ID != sc.ID {
		t.Fatalf("DueSchedules = %+v err=%v", due, err)
	}
	if ok, err := st.MarkScheduleRunning(ctx, sc.ID, now); err != nil || !ok {
		t.Fatalf("MarkScheduleRunning = %v %v", ok, err)
	}
	if err := st.FinishSchedule(ctx, sc.ID, now+86400, "ok", "", now+1); err != nil {
		t.Fatal(err)
	}
	if del, err := st.DeleteSchedule(ctx, sc.ID); err != nil || !del {
		t.Fatalf("DeleteSchedule = %v %v", del, err)
	}
}

func TestSeedBenchDB(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bench.db")
	if err := SeedBenchDB(ctx, path, 100, 500); err != nil {
		t.Fatalf("SeedBenchDB: %v", err)
	}
	st, err := Open(path, sqlitedb.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	stats, err := st.StatsSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Units != 100 || stats.Messages != 500 || stats.Channels < 2 || stats.UnitTags < 900 || stats.UnitLinks == 0 || stats.UnitMessages == 0 {
		t.Fatalf("unexpected bench stats: %+v", stats)
	}
	if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q, "SELECT rowid FROM units_fts WHERE units_fts MATCH 'deadline'")
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			t.Fatal("expected FTS5 matches on seeded units")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
