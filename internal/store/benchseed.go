// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package store

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"infohub/go/internal/sqlitedb"
)

// SeedBenchDB creates a synthetic benchmark database at path with proportions
// matching real InfoHub workloads (~8,130 units, ~160,000 messages, ~79K
// unit_tags, ~8.3K unit_links, ~100K unit_messages, ~2,000 channels, ~7,700 segments).
func SeedBenchDB(ctx context.Context, path string, units, messages int) error {
	if units <= 0 {
		units = 100
	}
	if messages <= 0 {
		messages = 500
	}
	st, err := Open(path, sqlitedb.Options{})
	if err != nil {
		return err
	}
	defer st.Close()

	rng := rand.New(rand.NewPCG(20261226, 1029))
	now := time.Now().Unix()
	baseTime := now - 90*86400

	nChannels := max(2, units*2000/8130)
	nSegments := max(2, units*7700/8130)
	nLinks := units * 8300 / 8130
	nUnitMsgs := min(messages, max(units, messages*100000/160000))

	sources := []string{"slack", "lark"}
	policies := []string{"watch", "store", "digest", "ignore"}
	kinds := []string{"todo", "topic", "event", "decision", "question", "resource", "announcement", "note", "digest"}
	statuses := []string{"open", "open", "open", "done", "archived"}
	priorities := []string{"P1", "P2", "P2", "P3"}
	origins := []string{"ai", "rule", "manual"}
	tagPool := []string{
		"type:homework", "type:meeting", "type:paper", "type:note",
		"topic:robotics", "topic:vla", "topic:wbc", "topic:go-rewrite",
		"course:cs101", "course:ai-eng", "course:control",
		"source:slack", "source:lark", "person:alice", "person:bob", "person:carol",
	}
	cnTerms := []string{"作业截止", "组会讨论", "论文阅读", "实验进度", "机器人控制", "架构评审", "下周汇报", "提交代码"}
	enTerms := []string{"deadline review", "diffusion policy", "benchmark gate", "release checklist", "API contract", "schema migration", "weekly sync"}

	// Drop FTS triggers during bulk load, then rebuild once at the end.
	if err := st.DB().Exec(`
		DROP TRIGGER IF EXISTS messages_ai;
		DROP TRIGGER IF EXISTS messages_au;
		DROP TRIGGER IF EXISTS messages_ad;
		DROP TRIGGER IF EXISTS units_ai;
		DROP TRIGGER IF EXISTS units_au;
		DROP TRIGGER IF EXISTS units_ad;
	`); err != nil {
		return err
	}

	type chanMeta struct {
		source, account, channel, name, policy string
	}
	chans := make([]chanMeta, nChannels)
	for i := range nChannels {
		src := sources[i%len(sources)]
		acct := ""
		if src == "lark" {
			acct = fmt.Sprintf("org%d", i%2+1)
		}
		chans[i] = chanMeta{
			source:  src,
			account: acct,
			channel: fmt.Sprintf("chan_%04d", i),
			name:    fmt.Sprintf("%s Group %04d", cnTerms[i%len(cnTerms)], i),
			policy:  policies[i%len(policies)],
		}
	}

	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		chStmt, err := q.PrepareContext(ctx,
			`INSERT OR REPLACE INTO channels(source,account,channel,channel_name,is_group,policy,unread,last_at,muted,chat_mode)
			 VALUES(?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer chStmt.Close()
		for i, c := range chans {
			if _, err := chStmt.ExecContext(ctx, c.source, c.account, c.channel, c.name, i%5 != 0, c.policy, rng.IntN(20), baseTime+int64(rng.IntN(90*86400)), boolInt(c.policy == "ignore"), "group"); err != nil {
				return err
			}
		}

		segStmt, err := q.PrepareContext(ctx,
			`INSERT INTO segments(id,source,account,channel,channel_name,policy,start_at,end_at,n,closed,rule_done,ai_done,updated_at)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer segStmt.Close()
		for i := 1; i <= nSegments; i++ {
			c := chans[rng.IntN(nChannels)]
			sAt := baseTime + int64(rng.IntN(89*86400))
			eAt := sAt + int64(60+rng.IntN(3600))
			closed := boolInt(i%10 != 0)
			aiDone := boolInt(closed == 1 && c.policy == "watch" && i%3 != 0)
			if _, err := segStmt.ExecContext(ctx, i, c.source, c.account, c.channel, c.name, c.policy, sAt, eAt, 10+rng.IntN(50), closed, 1, aiDone, eAt); err != nil {
				return err
			}
		}

		msgStmt, err := q.PrepareContext(ctx,
			`INSERT INTO messages(id,source,account,item_key,channel,channel_name,is_group,sender,sender_name,sent_at,kind,text,mentions_me,from_me,policy,priority,segment_id,done,collected_at)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer msgStmt.Close()
		for i := 1; i <= messages; i++ {
			c := chans[rng.IntN(nChannels)]
			sent := baseTime + int64(rng.IntN(90*86400))
			var segID any
			if i%20 != 0 {
				segID = 1 + rng.IntN(nSegments)
			}
			txt := fmt.Sprintf("%s %s msg#%d detail", cnTerms[i%len(cnTerms)], enTerms[i%len(enTerms)], i)
			if _, err := msgStmt.ExecContext(ctx,
				i, c.source, c.account, fmt.Sprintf("k_%d", i), c.channel, c.name, 1,
				fmt.Sprintf("u_%03d", i%200), fmt.Sprintf("User%03d", i%200),
				sent, "text", txt, boolInt(i%17 == 0), boolInt(i%23 == 0),
				c.policy, priorities[rng.IntN(len(priorities))], segID, boolInt(i%4 == 0), sent+5); err != nil {
				return err
			}
		}

		unitStmt, err := q.PrepareContext(ctx,
			`INSERT INTO units(id,key,kind,title,summary,status,priority,due_at,start_at,end_at,origin,confidence,created_at,updated_at,last_activity_at,for_me,polished)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer unitStmt.Close()
		tagStmt, err := q.PrepareContext(ctx, "INSERT OR IGNORE INTO unit_tags(unit_id,tag) VALUES(?,?)")
		if err != nil {
			return err
		}
		defer tagStmt.Close()

		for i := 1; i <= units; i++ {
			cAt := baseTime + int64(rng.IntN(88*86400))
			act := cAt + int64(rng.IntN(172800))
			kind := kinds[rng.IntN(len(kinds))]
			var due any
			if kind == "todo" || kind == "event" {
				due = act + int64(86400*(1+rng.IntN(14)))
			}
			title := fmt.Sprintf("[%s] %s #%d %s", kind, cnTerms[i%len(cnTerms)], i, enTerms[i%len(enTerms)])
			summary := fmt.Sprintf("Summary for unit %d covering %s and %s.", i, cnTerms[(i+1)%len(cnTerms)], enTerms[(i+2)%len(enTerms)])
			if _, err := unitStmt.ExecContext(ctx,
				i, fmt.Sprintf("bench:%d", i), kind, title, summary,
				statuses[rng.IntN(len(statuses))], priorities[rng.IntN(len(priorities))],
				due, cAt, act, origins[rng.IntN(len(origins))], 0.85,
				cAt, act, act, boolInt(i%3 == 0), boolInt(i%2 == 0)); err != nil {
				return err
			}
			// Target ~9.7 tags per unit (matching ~79K tags for 8,130 units).
			nTags := 9 + (i % 2)
			for t := range nTags {
				tag := tagPool[(i+t)%len(tagPool)]
				if t == 0 {
					tag = fmt.Sprintf("channel:chan_%04d", i%nChannels)
				}
				if _, err := tagStmt.ExecContext(ctx, i, tag); err != nil {
					return err
				}
			}
		}

		// Acyclic unit links (parent < child).
		if units > 1 {
			linkStmt, err := q.PrepareContext(ctx, "INSERT OR IGNORE INTO unit_links(parent_id,child_id,relation) VALUES(?,?,'part_of')")
			if err != nil {
				return err
			}
			defer linkStmt.Close()
			for range nLinks {
				p := 1 + rng.IntN(units-1)
				c := p + 1 + rng.IntN(units-p)
				if _, err := linkStmt.ExecContext(ctx, p, c); err != nil {
					return err
				}
			}
		}

		umStmt, err := q.PrepareContext(ctx, "INSERT OR IGNORE INTO unit_messages(unit_id,message_id) VALUES(?,?)")
		if err != nil {
			return err
		}
		defer umStmt.Close()
		for i := 1; i <= nUnitMsgs; i++ {
			uid := 1 + rng.IntN(units)
			mid := 1 + ((i - 1) % messages)
			if _, err := umStmt.ExecContext(ctx, uid, mid); err != nil {
				return err
			}
		}

		pollStmt, err := q.PrepareContext(ctx,
			"INSERT INTO polls(layer,source,started_at,finished_at,status,stored) VALUES(?,?,?,?,?,?)")
		if err != nil {
			return err
		}
		defer pollStmt.Close()
		for i := range 20 {
			stAt := now - int64((20-i)*300)
			if _, err := pollStmt.ExecContext(ctx, "sync", sources[i%2], stAt, stAt+2, "ok", rng.IntN(50)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}

	// Restore triggers and rebuild FTS5 once.
	if err := st.DB().Exec(`
		CREATE TRIGGER IF NOT EXISTS messages_ai AFTER INSERT ON messages BEGIN
		  INSERT INTO messages_fts(rowid, text, channel_name, sender_name)
		  VALUES (new.id, new.text, new.channel_name, new.sender_name); END;
		CREATE TRIGGER IF NOT EXISTS messages_ad AFTER DELETE ON messages BEGIN
		  INSERT INTO messages_fts(messages_fts, rowid, text, channel_name, sender_name)
		  VALUES ('delete', old.id, old.text, old.channel_name, old.sender_name); END;
		CREATE TRIGGER IF NOT EXISTS messages_au AFTER UPDATE OF text, channel_name, sender_name ON messages BEGIN
		  INSERT INTO messages_fts(messages_fts, rowid, text, channel_name, sender_name)
		  VALUES ('delete', old.id, old.text, old.channel_name, old.sender_name);
		  INSERT INTO messages_fts(rowid, text, channel_name, sender_name)
		  VALUES (new.id, new.text, new.channel_name, new.sender_name); END;
		CREATE TRIGGER IF NOT EXISTS units_ai AFTER INSERT ON units BEGIN
		  INSERT INTO units_fts(rowid, title, summary) VALUES (new.id, new.title, new.summary); END;
		CREATE TRIGGER IF NOT EXISTS units_au AFTER UPDATE OF title, summary ON units BEGIN
		  INSERT INTO units_fts(units_fts, rowid, title, summary) VALUES ('delete', old.id, old.title, old.summary);
		  INSERT INTO units_fts(rowid, title, summary) VALUES (new.id, new.title, new.summary); END;
		CREATE TRIGGER IF NOT EXISTS units_ad AFTER DELETE ON units BEGIN
		  INSERT INTO units_fts(units_fts, rowid, title, summary)
		  VALUES ('delete', old.id, old.title, old.summary); END;
		INSERT INTO messages_fts(messages_fts) VALUES('rebuild');
		INSERT INTO units_fts(units_fts) VALUES('rebuild');
	`); err != nil {
		return err
	}
	return nil
}
