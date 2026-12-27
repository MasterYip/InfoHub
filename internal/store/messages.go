// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package store

import (
	"context"
	"strings"
	"time"

	"infohub/go/internal/sqlitedb"
)

// MessageInput holds one Layer-1 message to insert.
type MessageInput struct {
	Source      string
	Account     string
	ItemKey     string
	Channel     string
	ChannelName string
	IsGroup     bool
	Sender      string
	SenderName  string
	SentAt      int64
	Kind        string
	Text        string
	Link        string
	MentionsMe  bool
	FromMe      bool
	Flags       any // encoded as JSON if non-nil
	Policy      string
	Priority    string
	Labels      any // encoded as JSON if non-nil
	Rule        string
	Quote       any // encoded as JSON if non-nil
}

// AddMessages inserts new messages in a single transaction, ignoring duplicates
// on UNIQUE(source, account, item_key), and returns inserted row IDs.
func (s *Store) AddMessages(ctx context.Context, items []MessageInput) ([]int64, error) {
	if len(items) == 0 {
		return nil, nil
	}
	now := time.Now().Unix()
	var ids []int64
	err := s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		stmt, err := q.PrepareContext(ctx, `INSERT OR IGNORE INTO messages(
			source, account, item_key, channel, channel_name, is_group,
			sender, sender_name, sent_at, kind, text, link,
			mentions_me, from_me, flags, policy, priority, labels, rule, quote, collected_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		ids = make([]int64, 0, len(items))
		for _, it := range items {
			res, err := stmt.ExecContext(ctx,
				it.Source, it.Account, it.ItemKey, nullableStr(it.Channel), nullableStr(it.ChannelName), boolInt(it.IsGroup),
				nullableStr(it.Sender), nullableStr(it.SenderName), it.SentAt, nullableStr(it.Kind), it.Text, nullableStr(it.Link),
				boolInt(it.MentionsMe), boolInt(it.FromMe), marshalNullableJSON(it.Flags), nullableStr(it.Policy),
				nullableStr(it.Priority), marshalNullableJSON(it.Labels), nullableStr(it.Rule), marshalNullableJSON(it.Quote), now)
			if err != nil {
				return err
			}
			affected, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if affected > 0 {
				id, err := res.LastInsertId()
				if err != nil {
					return err
				}
				ids = append(ids, id)
			}
		}
		return nil
	})
	return ids, err
}

// ChannelInput describes a channel upsert.
type ChannelInput struct {
	Source      string
	Account     string
	Channel     string
	ChannelName string
	IsGroup     bool
	Policy      string
	Unread      *int64
	LastAt      *int64
	Muted       *bool
	ChatMode    *string
}

// UpsertChannel inserts or updates one channel row.
func (s *Store) UpsertChannel(ctx context.Context, ch ChannelInput) error {
	return s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		return UpsertChannelTx(ctx, q, ch)
	})
}

// UpsertChannelTx upserts one channel row inside an existing write transaction.
func UpsertChannelTx(ctx context.Context, q sqlitedb.Querier, ch ChannelInput) error {
	var unread, lastAt, muted, chatMode any
	if ch.Unread != nil {
		unread = *ch.Unread
	}
	if ch.LastAt != nil {
		lastAt = *ch.LastAt
	}
	if ch.Muted != nil {
		muted = boolInt(*ch.Muted)
	}
	if ch.ChatMode != nil {
		chatMode = *ch.ChatMode
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO channels(source, account, channel, channel_name, is_group, policy, unread, last_at, muted, chat_mode)
		 VALUES(?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(source, account, channel) DO UPDATE SET
		   channel_name=excluded.channel_name,
		   is_group=excluded.is_group,
		   policy=excluded.policy,
		   unread=coalesce(excluded.unread, channels.unread),
		   last_at=max(coalesce(excluded.last_at,0), coalesce(channels.last_at,0)),
		   muted=coalesce(excluded.muted, channels.muted),
		   chat_mode=coalesce(excluded.chat_mode, channels.chat_mode)`,
		ch.Source, ch.Account, ch.Channel, ch.ChannelName, boolInt(ch.IsGroup), ch.Policy, unread, lastAt, muted, chatMode)
	return err
}

// MessageContentUpdate specifies non-triage fields to repair on a message.
type MessageContentUpdate struct {
	Text       string
	Kind       *string
	Sender     *string
	SenderName *string
	Link       *string
	MentionsMe *bool
	Flags      any // nil leaves flags unchanged
}

// UpdateMessageContent updates source message content without touching triage
// fields. FTS5 is updated incrementally by the messages_au trigger (no rebuild).
func (s *Store) UpdateMessageContent(ctx context.Context, messageID int64, upd MessageContentUpdate) (bool, error) {
	var updated bool
	err := s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT 1 FROM messages WHERE id=?", messageID)
		if err != nil || !ok {
			return err
		}
		fields := []string{"text=?"}
		args := []any{upd.Text}
		if upd.Kind != nil {
			fields = append(fields, "kind=?")
			args = append(args, *upd.Kind)
		}
		if upd.Sender != nil {
			fields = append(fields, "sender=?")
			args = append(args, *upd.Sender)
		}
		if upd.SenderName != nil {
			fields = append(fields, "sender_name=?")
			args = append(args, *upd.SenderName)
		}
		if upd.Link != nil {
			fields = append(fields, "link=?")
			args = append(args, *upd.Link)
		}
		if upd.MentionsMe != nil {
			fields = append(fields, "mentions_me=?")
			args = append(args, boolInt(*upd.MentionsMe))
		}
		if upd.Flags != nil {
			fields = append(fields, "flags=?")
			args = append(args, marshalNullableJSON(upd.Flags))
		}
		args = append(args, messageID)
		_, err = q.ExecContext(ctx, "UPDATE messages SET "+strings.Join(fields, ",")+" WHERE id=?", args...)
		if err != nil {
			return err
		}
		updated = true
		return nil
	})
	return updated, err
}

// MarkMessageDone sets messages.done for messageID.
func (s *Store) MarkMessageDone(ctx context.Context, messageID int64, done bool) error {
	return s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx, "UPDATE messages SET done=? WHERE id=?", boolInt(done), messageID)
		return err
	})
}

// EventInput represents a calendar event synced from a source.
type EventInput struct {
	ItemKey  string
	Title    string
	StartAt  int64
	EndAt    *int64
	Location string
	Link     string
}

// ReplaceEvents replaces all events for (source, account) in one transaction.
func (s *Store) ReplaceEvents(ctx context.Context, source, account string, events []EventInput) error {
	return s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		if _, err := q.ExecContext(ctx, "DELETE FROM events WHERE source=? AND account=?", source, account); err != nil {
			return err
		}
		if len(events) == 0 {
			return nil
		}
		stmt, err := q.PrepareContext(ctx,
			"INSERT OR REPLACE INTO events(source, account, item_key, title, start_at, end_at, location, link) VALUES(?,?,?,?,?,?,?,?)")
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, e := range events {
			var endAt any
			if e.EndAt != nil {
				endAt = *e.EndAt
			}
			if _, err := stmt.ExecContext(ctx, source, account, e.ItemKey, e.Title, e.StartAt, endAt, nullableStr(e.Location), nullableStr(e.Link)); err != nil {
				return err
			}
		}
		return nil
	})
}

func nullableStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}
