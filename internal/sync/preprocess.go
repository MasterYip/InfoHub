// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package sync

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"time"

	"infohub/go/internal/dates"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

var reURL = regexp.MustCompile(`https?://[^\s<>"']+`)

// MessageFlags captures deterministic Layer 1 annotations stored as JSON in messages.flags.
type MessageFlags struct {
	HasLink  bool   `json:"has_link"`
	Date     *int64 `json:"date"`
	HasTime  bool   `json:"has_time"`
	Question bool   `json:"question"`
	Length   int    `json:"length"`
}

// Flags extracts deterministic flags for text relative to ref.
func Flags(text string, ref time.Time) MessageFlags {
	return FlagsForKind(text, "", ref)
}

// FlagsForKind extracts deterministic flags considering message kind for link/file detection.
func FlagsForKind(text, kind string, ref time.Time) MessageFlags {
	dt, hasTime, ok := dates.FindDatetime(text, ref)
	var datePtr *int64
	if ok {
		ts := dt.Unix()
		datePtr = &ts
	}
	hasLink := reURL.MatchString(text) || kind == "link/file" || kind == "file" || kind == "share_chat"
	question := strings.ContainsAny(text, "?？") || strings.Contains(text, "吗") || strings.Contains(text, "么")
	return MessageFlags{
		HasLink:  hasLink,
		Date:     datePtr,
		HasTime:  hasTime,
		Question: question,
		Length:   runeLen(text),
	}
}

type orphanRow struct {
	id          int64
	source      string
	account     string
	channel     string
	channelName string
	policy      string
	sentAt      int64
}

// AssignSegments attaches unassigned messages (using the m_orphan partial index)
// to an open burst segment for their channel or creates new segments.
// Returns the number of newly created segments.
func AssignSegments(ctx context.Context, st *store.Store, gapMinutes, maxMessages int) (int, error) {
	if gapMinutes <= 0 {
		gapMinutes = 12
	}
	if maxMessages <= 0 {
		maxMessages = 80
	}
	var rows []sqlitedb.Row
	if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		var qerr error
		rows, qerr = sqlitedb.Query(ctx, q, `
SELECT id, source, account, channel, channel_name, policy, sent_at
FROM messages
WHERE segment_id IS NULL
ORDER BY sent_at, id
LIMIT 5000`)
		return qerr
	}); err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	items := make([]orphanRow, 0, len(rows))
	for _, r := range rows {
		items = append(items, orphanRow{
			id:          r.Int("id"),
			source:      r.Str("source"),
			account:     r.Str("account"),
			channel:     r.Str("channel"),
			channelName: r.Str("channel_name"),
			policy:      r.Str("policy"),
			sentAt:      r.Int("sent_at"),
		})
	}
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.source != b.source {
			return a.source < b.source
		}
		if a.account != b.account {
			return a.account < b.account
		}
		if a.channel != b.channel {
			return a.channel < b.channel
		}
		if a.sentAt != b.sentAt {
			return a.sentAt < b.sentAt
		}
		return a.id < b.id
	})

	gap := int64(gapMinutes) * 60
	now := time.Now().Unix()
	created := 0
	err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		findStmt, err := q.PrepareContext(ctx, `
SELECT id FROM segments
WHERE source=? AND account=? AND channel=?
  AND end_at >= ? AND start_at <= ? AND n < ?
ORDER BY end_at DESC LIMIT 1`)
		if err != nil {
			return err
		}
		defer findStmt.Close()
		updSegStmt, err := q.PrepareContext(ctx, `
UPDATE segments
SET start_at=min(start_at,?), end_at=max(end_at,?), n=n+1, closed=0,
    rule_done=0, policy=?, channel_name=?, updated_at=?
WHERE id=?`)
		if err != nil {
			return err
		}
		defer updSegStmt.Close()
		insSegStmt, err := q.PrepareContext(ctx, `
INSERT INTO segments(source, account, channel, channel_name, policy, start_at, end_at, n, updated_at)
VALUES(?,?,?,?,?,?,?,1,?)`)
		if err != nil {
			return err
		}
		defer insSegStmt.Close()
		updMsgStmt, err := q.PrepareContext(ctx, "UPDATE messages SET segment_id=? WHERE id=?")
		if err != nil {
			return err
		}
		defer updMsgStmt.Close()

		for _, it := range items {
			var sid int64
			err := findStmt.QueryRowContext(ctx,
				it.source, it.account, it.channel,
				it.sentAt-gap, it.sentAt+gap, maxMessages,
			).Scan(&sid)
			if err == nil {
				if _, err := updSegStmt.ExecContext(ctx, it.sentAt, it.sentAt, it.policy, it.channelName, now, sid); err != nil {
					return err
				}
			} else {
				res, err := insSegStmt.ExecContext(ctx, it.source, it.account, it.channel, it.channelName, it.policy, it.sentAt, it.sentAt, now)
				if err != nil {
					return err
				}
				sid, err = res.LastInsertId()
				if err != nil {
					return err
				}
				created++
			}
			if _, err := updMsgStmt.ExecContext(ctx, sid, it.id); err != nil {
				return err
			}
		}
		return nil
	})
	return created, err
}

// CloseSegments closes open segments (using the s_open_pol index) that have been
// quiet for gapMinutes or reached maxMessages. Returns the count closed.
func CloseSegments(ctx context.Context, st *store.Store, gapMinutes, maxMessages int) (int, error) {
	if gapMinutes <= 0 {
		gapMinutes = 12
	}
	now := time.Now().Unix()
	cutoff := now - int64(gapMinutes)*60
	var closed int64
	err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		var maxArg any
		if maxMessages > 0 {
			maxArg = maxMessages
		}
		res, err := q.ExecContext(ctx, `
UPDATE segments SET closed=1, updated_at=?
WHERE closed=0 AND (end_at < ? OR (? IS NOT NULL AND n >= ?))`,
			now, cutoff, maxArg, maxArg)
		if err != nil {
			return err
		}
		closed, err = res.RowsAffected()
		return err
	})
	return int(closed), err
}
