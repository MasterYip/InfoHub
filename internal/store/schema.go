// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package store provides InfoHub's SCHEMA_VERSION=4 SQLite persistence layer.
package store

import (
	"context"
	"fmt"

	"infohub/go/internal/sqlitedb"
)

// SchemaVersion matches infohub/store.py SCHEMA_VERSION.
const SchemaVersion = 4

// schemaTablesSQL creates all tables, virtual FTS5 tables, and base insert/delete
// triggers. Additive ALTER TABLE migrations run before schemaIndexesSQL so
// indexes on v3/v4 columns succeed on older databases.
const schemaTablesSQL = `
CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY, value TEXT);

-- ---------- Layer 1 ----------
CREATE TABLE IF NOT EXISTS messages(
  id INTEGER PRIMARY KEY,
  source TEXT NOT NULL, account TEXT NOT NULL DEFAULT '', item_key TEXT NOT NULL,
  channel TEXT, channel_name TEXT, is_group INTEGER DEFAULT 0,
  sender TEXT, sender_name TEXT, sent_at INTEGER, kind TEXT,
  text TEXT, link TEXT, mentions_me INTEGER DEFAULT 0, from_me INTEGER DEFAULT 0,
  flags TEXT, policy TEXT, priority TEXT, labels TEXT, rule TEXT,
  segment_id INTEGER, done INTEGER DEFAULT 0, collected_at INTEGER, quote TEXT,
  UNIQUE(source, account, item_key));
CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
  text, channel_name, sender_name, content='messages', content_rowid='id', tokenize='trigram');
CREATE TRIGGER IF NOT EXISTS messages_ai AFTER INSERT ON messages BEGIN
  INSERT INTO messages_fts(rowid, text, channel_name, sender_name)
  VALUES (new.id, new.text, new.channel_name, new.sender_name); END;
CREATE TRIGGER IF NOT EXISTS messages_ad AFTER DELETE ON messages BEGIN
  INSERT INTO messages_fts(messages_fts, rowid, text, channel_name, sender_name)
  VALUES ('delete', old.id, old.text, old.channel_name, old.sender_name); END;

CREATE TABLE IF NOT EXISTS channels(
  source TEXT, account TEXT DEFAULT '', channel TEXT, channel_name TEXT, is_group INTEGER,
  policy TEXT, unread INTEGER, last_at INTEGER, muted INTEGER, chat_mode TEXT,
  PRIMARY KEY(source, account, channel));
CREATE TABLE IF NOT EXISTS segments(
  id INTEGER PRIMARY KEY, source TEXT, account TEXT, channel TEXT, channel_name TEXT, policy TEXT,
  start_at INTEGER, end_at INTEGER, n INTEGER DEFAULT 0, closed INTEGER DEFAULT 0,
  rule_done INTEGER DEFAULT 0, ai_done INTEGER DEFAULT 0, updated_at INTEGER);
CREATE TABLE IF NOT EXISTS events(
  source TEXT, account TEXT DEFAULT '', item_key TEXT, title TEXT, start_at INTEGER, end_at INTEGER,
  location TEXT, link TEXT, PRIMARY KEY(source, account, item_key));
CREATE TABLE IF NOT EXISTS cursors(source TEXT PRIMARY KEY, value INTEGER, updated_at INTEGER);
CREATE TABLE IF NOT EXISTS overrides(
  kind TEXT, source TEXT, value TEXT, label TEXT, created_at INTEGER, PRIMARY KEY(kind, source, value));
CREATE TABLE IF NOT EXISTS sessions(
  token_hash TEXT PRIMARY KEY, user TEXT, created_at INTEGER, expires_at INTEGER, last_seen INTEGER, client TEXT);
CREATE TABLE IF NOT EXISTS polls(
  id INTEGER PRIMARY KEY, layer TEXT, source TEXT, started_at INTEGER, finished_at INTEGER,
  status TEXT, stored INTEGER, detail TEXT, error TEXT);

-- ---------- Layer 2 ----------
CREATE TABLE IF NOT EXISTS units(
  id INTEGER PRIMARY KEY, key TEXT UNIQUE,
  kind TEXT, title TEXT, summary TEXT, status TEXT DEFAULT 'open', priority TEXT,
  due_at INTEGER, start_at INTEGER, end_at INTEGER,
  origin TEXT, confidence REAL, created_at INTEGER, updated_at INTEGER, last_activity_at INTEGER,
  reminded_at INTEGER, for_me INTEGER DEFAULT 0, polished INTEGER DEFAULT 0);
CREATE TABLE IF NOT EXISTS unit_tags(unit_id INTEGER, tag TEXT, PRIMARY KEY(unit_id, tag));
CREATE TABLE IF NOT EXISTS unit_links(parent_id INTEGER, child_id INTEGER, relation TEXT DEFAULT 'part_of',
  PRIMARY KEY(parent_id, child_id, relation));
CREATE TABLE IF NOT EXISTS unit_messages(unit_id INTEGER, message_id INTEGER, PRIMARY KEY(unit_id, message_id));
CREATE VIRTUAL TABLE IF NOT EXISTS units_fts USING fts5(
  title, summary, content='units', content_rowid='id', tokenize='trigram');
CREATE TRIGGER IF NOT EXISTS units_ai AFTER INSERT ON units BEGIN
  INSERT INTO units_fts(rowid, title, summary) VALUES (new.id, new.title, new.summary); END;
CREATE TRIGGER IF NOT EXISTS units_au AFTER UPDATE OF title, summary ON units BEGIN
  INSERT INTO units_fts(units_fts, rowid, title, summary) VALUES ('delete', old.id, old.title, old.summary);
  INSERT INTO units_fts(rowid, title, summary) VALUES (new.id, new.title, new.summary); END;
CREATE TABLE IF NOT EXISTS jobs(
  id INTEGER PRIMARY KEY, kind TEXT, ref_id INTEGER, status TEXT DEFAULT 'pending',
  attempts INTEGER DEFAULT 0, not_before INTEGER DEFAULT 0, last_error TEXT,
  created_at INTEGER, updated_at INTEGER, UNIQUE(kind, ref_id));
CREATE TABLE IF NOT EXISTS llm_usage(day TEXT, model TEXT, requests INTEGER, input_tokens INTEGER,
  output_tokens INTEGER, cache_read_tokens INTEGER, cache_write_tokens INTEGER, cost_usd REAL,
  PRIMARY KEY(day, model));

CREATE TABLE IF NOT EXISTS task_schedules(
  id INTEGER PRIMARY KEY, name TEXT NOT NULL, enabled INTEGER DEFAULT 1,
  mode TEXT NOT NULL, daily_time TEXT, interval_minutes INTEGER,
  prompt TEXT NOT NULL, next_run INTEGER, last_run INTEGER,
  last_status TEXT, last_error TEXT, created_at INTEGER, updated_at INTEGER);

CREATE TABLE IF NOT EXISTS agent_tasks(
  id INTEGER PRIMARY KEY, message_id INTEGER NOT NULL UNIQUE, unit_id INTEGER NOT NULL,
  prompt TEXT NOT NULL, workspace TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'pending',
  thread_id TEXT, turn_id TEXT, result TEXT, error TEXT,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);

CREATE TABLE IF NOT EXISTS agent_task_context(
  task_id INTEGER PRIMARY KEY, context TEXT NOT NULL, created_at INTEGER NOT NULL);

CREATE TABLE IF NOT EXISTS agent_organize_requests(
  message_id INTEGER PRIMARY KEY, segment_id INTEGER NOT NULL);

CREATE TABLE IF NOT EXISTS agent_audit(
  id INTEGER PRIMARY KEY, at INTEGER NOT NULL, principal TEXT NOT NULL,
  tool TEXT NOT NULL, target TEXT, changed INTEGER DEFAULT 0);

CREATE TABLE IF NOT EXISTS ark_pushes(
  id INTEGER PRIMARY KEY, ref TEXT NOT NULL UNIQUE, unit_id INTEGER, message_id INTEGER,
  idempotency_key TEXT NOT NULL, status TEXT NOT NULL,
  ark_id TEXT, ark_status TEXT, status_url TEXT, web_url TEXT, duplicate INTEGER DEFAULT 0,
  error TEXT, error_code TEXT, attempts INTEGER DEFAULT 0, next_at INTEGER DEFAULT 0,
  pushed_at INTEGER, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, payload TEXT);
`

// schemaIndexesSQL creates Python-compatible indexes, additive performance
// indexes, and the missing FTS5 triggers (messages_au and units_ad).
const schemaIndexesSQL = `
CREATE INDEX IF NOT EXISTS m_time ON messages(sent_at);
CREATE INDEX IF NOT EXISTS m_chan ON messages(source, account, channel, sent_at);
CREATE INDEX IF NOT EXISTS m_pri ON messages(priority, done, sent_at);
CREATE INDEX IF NOT EXISTS m_seg ON messages(segment_id);
-- Additive performance indexes (non-breaking for Python/ARK).
CREATE INDEX IF NOT EXISTS m_chan_pol ON messages(source, account, channel, policy, sent_at);
CREATE INDEX IF NOT EXISTS m_src_sender ON messages(source, sender);
CREATE INDEX IF NOT EXISTS m_seg_time ON messages(segment_id, sent_at);
CREATE INDEX IF NOT EXISTS m_from_me ON messages(from_me, sent_at);
CREATE INDEX IF NOT EXISTS m_orphan ON messages(sent_at) WHERE segment_id IS NULL;

CREATE INDEX IF NOT EXISTS s_chan ON segments(source, account, channel, end_at);
CREATE INDEX IF NOT EXISTS s_open_pol ON segments(closed, policy, end_at);
CREATE INDEX IF NOT EXISTS s_closed_ai ON segments(closed, ai_done, end_at);

CREATE INDEX IF NOT EXISTS u_kind ON units(kind, status, due_at);
CREATE INDEX IF NOT EXISTS u_act ON units(last_activity_at);
CREATE INDEX IF NOT EXISTS u_status_act ON units(status, last_activity_at);
CREATE INDEX IF NOT EXISTS u_upd_id ON units(updated_at, id);
CREATE INDEX IF NOT EXISTS u_pol ON units(origin, polished, kind, last_activity_at);

CREATE INDEX IF NOT EXISTS ut_tag ON unit_tags(tag);
CREATE INDEX IF NOT EXISTS ul_child ON unit_links(child_id);
CREATE INDEX IF NOT EXISTS um_msg ON unit_messages(message_id);
CREATE INDEX IF NOT EXISTS j_queue ON jobs(kind, status, not_before, id);
CREATE INDEX IF NOT EXISTS p_layer_src ON polls(layer, source, id);
CREATE INDEX IF NOT EXISTS p_fin ON polls(finished_at, id);

CREATE INDEX IF NOT EXISTS ts_due ON task_schedules(enabled, next_run);
CREATE INDEX IF NOT EXISTS at_status ON agent_tasks(status, id);
CREATE INDEX IF NOT EXISTS aa_at ON agent_audit(at);
CREATE INDEX IF NOT EXISTS ap_status ON ark_pushes(status, next_at);
CREATE INDEX IF NOT EXISTS ap_unit ON ark_pushes(unit_id);

-- Fix FTS5 incremental maintenance without full-table rebuilds.
CREATE TRIGGER IF NOT EXISTS messages_au AFTER UPDATE OF text, channel_name, sender_name ON messages BEGIN
  INSERT INTO messages_fts(messages_fts, rowid, text, channel_name, sender_name)
  VALUES ('delete', old.id, old.text, old.channel_name, old.sender_name);
  INSERT INTO messages_fts(rowid, text, channel_name, sender_name)
  VALUES (new.id, new.text, new.channel_name, new.sender_name); END;
CREATE TRIGGER IF NOT EXISTS units_ad AFTER DELETE ON units BEGIN
  INSERT INTO units_fts(units_fts, rowid, title, summary)
  VALUES ('delete', old.id, old.title, old.summary); END;
`

func ensureColumns(ctx context.Context, q sqlitedb.Querier, table string, cols [][2]string) error {
	rows, err := sqlitedb.Query(ctx, q, "PRAGMA table_info("+table+")")
	if err != nil {
		return err
	}
	present := make(map[string]bool, len(rows))
	for _, r := range rows {
		present[r.Str("name")] = true
	}
	for _, col := range cols {
		if !present[col[0]] {
			if _, err := q.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, col[0], col[1])); err != nil {
				return err
			}
		}
	}
	return nil
}

func migrateSchema(ctx context.Context, db *sqlitedb.DB) error {
	if err := db.Exec(schemaTablesSQL); err != nil {
		return fmt.Errorf("store: init schema tables: %w", err)
	}
	// v2 -> v3 -> v4 additive ALTER TABLE migrations.
	if err := db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		if err := ensureColumns(ctx, q, "units", [][2]string{
			{"for_me", "INTEGER DEFAULT 0"},
			{"polished", "INTEGER DEFAULT 0"},
		}); err != nil {
			return err
		}
		if err := ensureColumns(ctx, q, "messages", [][2]string{
			{"quote", "TEXT"},
		}); err != nil {
			return err
		}
		if err := ensureColumns(ctx, q, "ark_pushes", [][2]string{
			{"payload", "TEXT"},
		}); err != nil {
			return err
		}
		if err := ensureColumns(ctx, q, "channels", [][2]string{
			{"muted", "INTEGER"},
			{"chat_mode", "TEXT"},
		}); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, "INSERT OR REPLACE INTO meta(key, value) VALUES('schema_version', ?)", fmt.Sprintf("%d", SchemaVersion))
		return err
	}); err != nil {
		return fmt.Errorf("store: migrate schema: %w", err)
	}
	if err := db.Exec(schemaIndexesSQL); err != nil {
		return fmt.Errorf("store: init schema indexes: %w", err)
	}
	return nil
}
