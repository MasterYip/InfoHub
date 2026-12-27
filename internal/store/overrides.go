// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package store

import (
	"context"
	"time"

	"infohub/go/internal/sqlitedb"
)

// OverrideKey identifies one (source, value) entry under an override kind.
type OverrideKey struct {
	Source string
	Value  string
}

// Override represents one row in overrides.
type Override struct {
	Kind      string `json:"kind"`
	Source    string `json:"source"`
	Value     string `json:"value"`
	Label     string `json:"label"`
	CreatedAt int64  `json:"created_at"`
}

// Overrides returns all overrides grouped by kind -> set of (source, value).
func (s *Store) Overrides(ctx context.Context) (map[string]map[OverrideKey]bool, error) {
	out := map[string]map[OverrideKey]bool{}
	err := s.db.Read(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q, "SELECT kind, source, value FROM overrides")
		if err != nil {
			return err
		}
		for _, r := range rows {
			k := r.Str("kind")
			set, ok := out[k]
			if !ok {
				set = map[OverrideKey]bool{}
				out[k] = set
			}
			set[OverrideKey{Source: r.Str("source"), Value: r.Str("value")}] = true
		}
		return nil
	})
	return out, err
}

// ListOverrides returns all override rows ordered by kind, source, value.
func (s *Store) ListOverrides(ctx context.Context) ([]Override, error) {
	var out []Override
	err := s.db.Read(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q,
			"SELECT kind, source, value, label, created_at FROM overrides ORDER BY kind, source, value")
		if err != nil {
			return err
		}
		out = make([]Override, 0, len(rows))
		for _, r := range rows {
			out = append(out, Override{
				Kind:      r.Str("kind"),
				Source:    r.Str("source"),
				Value:     r.Str("value"),
				Label:     r.Str("label"),
				CreatedAt: r.Int("created_at"),
			})
		}
		return nil
	})
	return out, err
}

// AddOverride inserts or replaces an override entry.
func (s *Store) AddOverride(ctx context.Context, kind, source, value, label string) error {
	now := time.Now().Unix()
	return s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx,
			"INSERT OR REPLACE INTO overrides(kind, source, value, label, created_at) VALUES(?,?,?,?,?)",
			kind, source, value, label, now)
		return err
	})
}

// RemoveOverride deletes an override entry and reports whether a row existed.
func (s *Store) RemoveOverride(ctx context.Context, kind, source, value string) (bool, error) {
	var removed bool
	err := s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		res, err := q.ExecContext(ctx,
			"DELETE FROM overrides WHERE kind=? AND source=? AND value=?",
			kind, source, value)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		removed = n > 0
		return nil
	})
	return removed, err
}
