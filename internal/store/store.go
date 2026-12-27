// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package store

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"infohub/go/internal/sqlitedb"
)

// Store wraps InfoHub's SQLite database via sqlitedb.
type Store struct {
	db *sqlitedb.DB
}

// Open opens path, applies the SCHEMA_VERSION=4 tables, additive v2->v3->v4
// migrations, additive performance indexes, and FTS5 triggers.
func Open(path string, opts sqlitedb.Options) (*Store, error) {
	if opts.Journal == "" {
		opts.Journal = "WAL"
	}
	db, err := sqlitedb.Open(path, opts)
	if err != nil {
		return nil, err
	}
	if err := migrateSchema(context.Background(), db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close closes the underlying database.
func (s *Store) Close() error { return s.db.Close() }

// DB returns the underlying sqlitedb.DB.
func (s *Store) DB() *sqlitedb.DB { return s.db }

// Path returns the absolute path to the SQLite file.
func (s *Store) Path() string { return s.db.Path }

// WriteGen returns the monotonic write transaction generation counter.
func (s *Store) WriteGen() uint64 { return s.db.WriteGeneration() }

// Meta returns the value stored under key in the meta table.
func (s *Store) Meta(ctx context.Context, key string) (string, bool, error) {
	var val string
	var found bool
	err := s.db.Read(ctx, func(q sqlitedb.Querier) error {
		row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT value FROM meta WHERE key=?", key)
		if err != nil || !ok {
			return err
		}
		val = row.Str("value")
		found = true
		return nil
	})
	return val, found, err
}

// SetMeta sets key=value in the meta table.
func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	return s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx, "INSERT OR REPLACE INTO meta(key, value) VALUES(?, ?)", key, value)
		return err
	})
}

// Cursor reads a numeric sync cursor.
func (s *Store) Cursor(ctx context.Context, key string) (int64, bool, error) {
	var val int64
	var found bool
	err := s.db.Read(ctx, func(q sqlitedb.Querier) error {
		row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT value FROM cursors WHERE source=?", key)
		if err != nil || !ok || row.IsNull("value") {
			return err
		}
		val = row.Int("value")
		found = true
		return nil
	})
	return val, found, err
}

// SetCursor upserts a numeric sync cursor.
func (s *Store) SetCursor(ctx context.Context, key string, value int64) error {
	now := time.Now().Unix()
	return s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx,
			`INSERT INTO cursors(source, value, updated_at) VALUES(?, ?, ?)
			 ON CONFLICT(source) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
			key, value, now)
		return err
	})
}

// PollEntry records one sync/organize run in polls.
type PollEntry struct {
	Layer     string
	Source    string
	StartedAt int64
	Status    string
	Stored    int64
	Detail    any
	Error     string
}

// LogPoll inserts a poll record.
func (s *Store) LogPoll(ctx context.Context, e PollEntry) error {
	now := time.Now().Unix()
	var errVal any
	if e.Error != "" {
		errVal = e.Error
	}
	return s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx,
			`INSERT INTO polls(layer, source, started_at, finished_at, status, stored, detail, error)
			 VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
			e.Layer, e.Source, e.StartedAt, now, e.Status, e.Stored, marshalNullableJSON(e.Detail), errVal)
		return err
	})
}

// Session mirrors a row in sessions.
type Session struct {
	TokenHash string
	User      string
	CreatedAt int64
	ExpiresAt int64
	LastSeen  int64
	Client    string
}

// CreateSession inserts a new browser session.
func (s *Store) CreateSession(ctx context.Context, sess Session) error {
	return s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx,
			`INSERT OR REPLACE INTO sessions(token_hash, user, created_at, expires_at, last_seen, client)
			 VALUES(?, ?, ?, ?, ?, ?)`,
			sess.TokenHash, sess.User, sess.CreatedAt, sess.ExpiresAt, sess.LastSeen, sess.Client)
		return err
	})
}

// GetSession fetches a session by SHA-256 token hash.
func (s *Store) GetSession(ctx context.Context, tokenHash string) (Session, bool, error) {
	var out Session
	var found bool
	err := s.db.Read(ctx, func(q sqlitedb.Querier) error {
		row, ok, err := sqlitedb.QueryOne(ctx, q,
			`SELECT token_hash, user, created_at, expires_at, last_seen, client
			 FROM sessions WHERE token_hash=?`, tokenHash)
		if err != nil || !ok {
			return err
		}
		out = Session{
			TokenHash: row.Str("token_hash"),
			User:      row.Str("user"),
			CreatedAt: row.Int("created_at"),
			ExpiresAt: row.Int("expires_at"),
			LastSeen:  row.Int("last_seen"),
			Client:    row.Str("client"),
		}
		found = true
		return nil
	})
	return out, found, err
}

// TouchSession updates last_seen for tokenHash.
func (s *Store) TouchSession(ctx context.Context, tokenHash string, lastSeen int64) error {
	return s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx, "UPDATE sessions SET last_seen=? WHERE token_hash=?", lastSeen, tokenHash)
		return err
	})
}

// DeleteSession deletes a session by tokenHash.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	return s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash=?", tokenHash)
		return err
	})
}

// PruneExpiredSessions removes sessions with expires_at <= now.
func (s *Store) PruneExpiredSessions(ctx context.Context, now int64) (int64, error) {
	var deleted int64
	err := s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		res, err := q.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", now)
		if err != nil {
			return err
		}
		deleted, err = res.RowsAffected()
		return err
	})
	return deleted, err
}

// Prune deletes old done/P3 messages not linked to any unit (using NOT EXISTS)
// and old poll records beyond retentionDays.
func (s *Store) Prune(ctx context.Context, retentionDays int) (messagesDeleted, pollsDeleted int64, err error) {
	cutoff := time.Now().Unix() - int64(retentionDays)*86400
	err = s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		r1, err := q.ExecContext(ctx,
			`DELETE FROM messages
			 WHERE sent_at < ? AND (done=1 OR priority='P3')
			   AND NOT EXISTS (SELECT 1 FROM unit_messages um WHERE um.message_id = messages.id)`,
			cutoff)
		if err != nil {
			return err
		}
		messagesDeleted, _ = r1.RowsAffected()
		r2, err := q.ExecContext(ctx, "DELETE FROM polls WHERE finished_at < ?", cutoff)
		if err != nil {
			return err
		}
		pollsDeleted, _ = r2.RowsAffected()
		return nil
	})
	return messagesDeleted, pollsDeleted, err
}

// Stats holds table counts returned by StatsSnapshot.
type Stats struct {
	SchemaVersion int    `json:"schema_version"`
	WriteGen      uint64 `json:"write_gen"`
	Messages      int64  `json:"messages"`
	Channels      int64  `json:"channels"`
	Segments      int64  `json:"segments"`
	Events        int64  `json:"events"`
	Units         int64  `json:"units"`
	OpenUnits     int64  `json:"open_units"`
	UnitTags      int64  `json:"unit_tags"`
	UnitLinks     int64  `json:"unit_links"`
	UnitMessages  int64  `json:"unit_messages"`
	Jobs          int64  `json:"jobs"`
	PendingJobs   int64  `json:"pending_jobs"`
	Polls         int64  `json:"polls"`
	AgentTasks    int64  `json:"agent_tasks"`
	ArkPushes     int64  `json:"ark_pushes"`
}

// StatsSnapshot reads table counts inside a single consistent read snapshot.
func (s *Store) StatsSnapshot(ctx context.Context) (Stats, error) {
	st := Stats{WriteGen: s.WriteGen()}
	err := s.db.Read(ctx, func(q sqlitedb.Querier) error {
		row, ok, err := sqlitedb.QueryOne(ctx, q, `
			SELECT
			  (SELECT value FROM meta WHERE key='schema_version') AS schema_version,
			  (SELECT count(*) FROM messages) AS messages,
			  (SELECT count(*) FROM channels) AS channels,
			  (SELECT count(*) FROM segments) AS segments,
			  (SELECT count(*) FROM events) AS events,
			  (SELECT count(*) FROM units) AS units,
			  (SELECT count(*) FROM units WHERE status='open') AS open_units,
			  (SELECT count(*) FROM unit_tags) AS unit_tags,
			  (SELECT count(*) FROM unit_links) AS unit_links,
			  (SELECT count(*) FROM unit_messages) AS unit_messages,
			  (SELECT count(*) FROM jobs) AS jobs,
			  (SELECT count(*) FROM jobs WHERE status='pending') AS pending_jobs,
			  (SELECT count(*) FROM polls) AS polls,
			  (SELECT count(*) FROM agent_tasks) AS agent_tasks,
			  (SELECT count(*) FROM ark_pushes) AS ark_pushes`)
		if err != nil || !ok {
			return err
		}
		if sv, err := strconv.Atoi(row.Str("schema_version")); err == nil {
			st.SchemaVersion = sv
		}
		st.Messages = row.Int("messages")
		st.Channels = row.Int("channels")
		st.Segments = row.Int("segments")
		st.Events = row.Int("events")
		st.Units = row.Int("units")
		st.OpenUnits = row.Int("open_units")
		st.UnitTags = row.Int("unit_tags")
		st.UnitLinks = row.Int("unit_links")
		st.UnitMessages = row.Int("unit_messages")
		st.Jobs = row.Int("jobs")
		st.PendingJobs = row.Int("pending_jobs")
		st.Polls = row.Int("polls")
		st.AgentTasks = row.Int("agent_tasks")
		st.ArkPushes = row.Int("ark_pushes")
		return nil
	})
	return st, err
}

// AuditAgentWrite inserts a row into agent_audit (never storing message text).
func (s *Store) AuditAgentWrite(ctx context.Context, principal, tool, target string, changed bool) error {
	now := time.Now().Unix()
	var targetVal any
	if target != "" {
		targetVal = target
	}
	return s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx,
			`INSERT INTO agent_audit(at, principal, tool, target, changed) VALUES(?, ?, ?, ?, ?)`,
			now, principal, tool, targetVal, boolInt(changed))
		return err
	})
}

func marshalNullableJSON(v any) any {
	if v == nil {
		return nil
	}
	if s, ok := v.(string); ok {
		if s == "" {
			return nil
		}
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return string(b)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
