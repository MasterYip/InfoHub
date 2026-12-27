// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package ark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"infohub/go/internal/sqlitedb"
)

const (
	defaultSettleSeconds = 90
	maxMentionAttempts   = 20
	maxBackoffSeconds    = 3600
	invalidTokenMinWait  = 600
)

var openArkStates = map[string]bool{
	"":         true,
	"pending":  true,
	"proposed": true,
}

// findMention locates a line-start @ARK mention without RE2-unsupported lookahead:
// ^[ \t]*@ark(?![a-z0-9_.-])[ \t]*[:：,，]?[ \t]* (case-insensitive).
func findMention(text string) (start, end int, ok bool) {
	offset := 0
	for offset <= len(text) {
		nl := strings.IndexByte(text[offset:], '\n')
		lineEnd := len(text)
		if nl >= 0 {
			lineEnd = offset + nl
		}
		line := text[offset:lineEnd]
		i := 0
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if len(line)-i >= 4 && strings.EqualFold(line[i:i+4], "@ark") {
			j := i + 4
			if j < len(line) && isWordContinue(line[j]) {
				// e.g. @arkbot or @ark.dev does not match
			} else {
				for j < len(line) && (line[j] == ' ' || line[j] == '\t') {
					j++
				}
				if j < len(line) {
					r, size := utf8.DecodeRuneInString(line[j:])
					if r == ':' || r == '：' || r == ',' || r == '，' {
						j += size
						for j < len(line) && (line[j] == ' ' || line[j] == '\t') {
							j++
						}
					}
				}
				return offset, offset + j, true
			}
		}
		if nl < 0 {
			break
		}
		offset = lineEnd + 1
	}
	return 0, 0, false
}

func isWordContinue(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '_' || b == '.' || b == '-'
}

// MentionText returns the instruction text for an owner-authored @ARK message.
// Returns ("", false) unless fromMe is non-nil and equals 1, and text has a line-start @ARK.
func MentionText(fromMe *int64, text string) (string, bool) {
	if fromMe == nil || *fromMe != 1 {
		return "", false
	}
	start, end, ok := findMention(text)
	if !ok {
		return "", false
	}
	before := strings.TrimSpace(text[:start])
	after := strings.TrimSpace(text[end:])
	var parts []string
	if before != "" {
		parts = append(parts, before)
	}
	if after != "" {
		parts = append(parts, after)
	}
	return strings.Join(parts, "\n"), true
}

// Worker collects and dispatches owner-authored @ARK chat mentions.
type Worker struct {
	Client *Client
	Now    func() time.Time
}

// NewWorker constructs a Worker bound to client.
func NewWorker(client *Client) *Worker {
	return &Worker{
		Client: client,
		Now:    time.Now,
	}
}

func (w *Worker) nowUnix() int64 {
	if w.Now != nil {
		return w.Now().Unix()
	}
	return time.Now().Unix()
}

// CollectMentions scans new messages since mentions_since and queues owner @ARK
// requests while recording non-owner mentions as ignored.
func (w *Worker) CollectMentions(ctx context.Context) (queued, ignored int, err error) {
	cfg := w.Client.Cfg
	if cfg == nil || !cfg.GetBool("ark.mentions", false) {
		return 0, 0, nil
	}
	since := int64(cfg.GetInt("ark.mentions_since", 0))
	if since <= 0 {
		return 0, 0, nil
	}
	settle := int64(cfg.GetInt("ark.mention_settle_seconds", defaultSettleSeconds))
	if settle < 0 {
		settle = 0
	}
	now := w.nowUnix()
	var cursor int64
	if cur, ok, cerr := w.Client.Store.Cursor(ctx, "ark:mentions"); cerr == nil && ok {
		cursor = cur
	}
	var rows []sqlitedb.Row
	if err := w.Client.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
		var qerr error
		rows, qerr = sqlitedb.Query(ctx, q,
			"SELECT id, source, account, sender, sent_at, from_me, text FROM messages WHERE id>? AND sent_at>=? ORDER BY id LIMIT 500",
			cursor, since)
		return qerr
	}); err != nil {
		return 0, 0, err
	}
	if len(rows) == 0 {
		return 0, 0, nil
	}
	last := cursor
	err = w.Client.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		for _, r := range rows {
			id := r.Int("id")
			last = id
			text := r.Str("text")
			if !strings.Contains(strings.ToLower(text), "@ark") {
				continue
			}
			if _, _, ok := findMention(text); !ok {
				continue
			}
			ref := fmt.Sprintf("message:%d", id)
			if _, exists, _ := sqlitedb.QueryOne(ctx, q, "SELECT 1 FROM ark_pushes WHERE ref=?", ref); exists {
				continue
			}
			key := fmt.Sprintf("infohub-msg-%d", id)
			var fromMePtr *int64
			if !r.IsNull("from_me") {
				v := r.Int("from_me")
				fromMePtr = &v
			}
			if _, owner := MentionText(fromMePtr, text); !owner {
				if err := recordPushTx(ctx, q, now, ref, map[string]any{
					"message_id":      id,
					"idempotency_key": key,
					"status":          "ignored",
					"error":           "Not sent by your own account",
					"error_code":      "NOT_OWNER",
				}); err != nil {
					return err
				}
				ignored++
				continue
			}
			ready := r.Int("sent_at") + settle
			nextAt := int64(0)
			if ready > now {
				nextAt = ready
			}
			if err := recordPushTx(ctx, q, now, ref, map[string]any{
				"message_id":      id,
				"idempotency_key": key,
				"status":          "queued",
				"next_at":         nextAt,
			}); err != nil {
				return err
			}
			queued++
		}
		if last != cursor {
			_, uerr := q.ExecContext(ctx,
				`INSERT INTO cursors(source, value, updated_at) VALUES('ark:mentions', ?, ?)
				 ON CONFLICT(source) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
				last, now)
			return uerr
		}
		return nil
	})
	return queued, ignored, err
}

// AdoptMessagePushes links already-pushed @ARK message rows to the unit their message was filed under.
func (w *Worker) AdoptMessagePushes(ctx context.Context) (int, error) {
	var rows []sqlitedb.Row
	if err := w.Client.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
		var qerr error
		rows, qerr = sqlitedb.Query(ctx, q, `
SELECT * FROM ark_pushes
WHERE message_id IS NOT NULL AND unit_id IS NULL
  AND status='pushed' AND coalesce(ark_id,'')!=''`)
		return qerr
	}); err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	now := w.nowUnix()
	adopted := 0
	err := w.Client.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		for _, r := range rows {
			uid, ok, err := filedUnitTx(ctx, q, r.Int("message_id"))
			if err != nil || !ok {
				continue
			}
			unitRef := fmt.Sprintf("unit:%d", uid)
			if _, exists, _ := sqlitedb.QueryOne(ctx, q, "SELECT 1 FROM ark_pushes WHERE ref=?", unitRef); !exists {
				if err := recordPushTx(ctx, q, now, unitRef, map[string]any{
					"unit_id":         uid,
					"idempotency_key": r.Str("idempotency_key"),
					"status":          "pushed",
					"ark_id":          r.Str("ark_id"),
					"ark_status":      r.Str("ark_status"),
					"status_url":      r.Str("status_url"),
					"web_url":         r.Str("web_url"),
					"duplicate":       boolInt(r.Bool("duplicate")),
					"pushed_at":       r.Int("pushed_at"),
				}); err != nil {
					return err
				}
				_, _ = q.ExecContext(ctx, "INSERT OR IGNORE INTO unit_tags(unit_id, tag) VALUES(?, ?)", uid, PushedTag)
			}
			if err := recordPushTx(ctx, q, now, r.Str("ref"), map[string]any{"unit_id": uid}); err != nil {
				return err
			}
			adopted++
		}
		return nil
	})
	return adopted, err
}

func filedUnitTx(ctx context.Context, q sqlitedb.Querier, msgID int64) (int64, bool, error) {
	row, ok, err := sqlitedb.QueryOne(ctx, q, `
SELECT u.id FROM unit_messages um JOIN units u ON u.id=um.unit_id
WHERE um.message_id=? AND u.kind!='digest'
ORDER BY u.kind='todo' DESC, u.origin='ai' DESC, u.id DESC LIMIT 1`, msgID)
	if err != nil || !ok {
		return 0, false, err
	}
	return row.Int("id"), true, nil
}

// SendQueued persists each mention's payload before HTTP delivery, checks owner
// identity strictly (from_me == 1), and applies exponential backoff capped at 3600s
// (with INBOX_TOKEN_INVALID waited at least 600s).
func (w *Worker) SendQueued(ctx context.Context, limit int) (sent, failed, merged int, err error) {
	if !w.Client.Configured() {
		return 0, 0, 0, nil
	}
	if limit <= 0 {
		limit = 10
	}
	now := w.nowUnix()
	var rows []sqlitedb.Row
	if err := w.Client.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
		var qerr error
		rows, qerr = sqlitedb.Query(ctx, q, `
SELECT * FROM ark_pushes
WHERE message_id IS NOT NULL AND status IN ('queued','retry')
  AND coalesce(next_at,0)<=?
ORDER BY id LIMIT ?`, now, limit)
		return qerr
	}); err != nil {
		return 0, 0, 0, err
	}
	base, _, err := w.Client.credentials()
	if err != nil {
		return 0, 0, 0, err
	}
	for _, row := range rows {
		ref := row.Str("ref")
		msgID := row.Int("message_id")
		attempts := row.Int("attempts") + 1
		var uid int64
		var payload map[string]any
		if !row.IsNull("unit_id") {
			uid = row.Int("unit_id")
		}
		if raw := row.Str("payload"); raw != "" && uid > 0 {
			_ = json.Unmarshal([]byte(raw), &payload)
		}

		var msg sqlitedb.Row
		var found bool
		_ = w.Client.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
			var qerr error
			msg, found, qerr = sqlitedb.QueryOne(ctx, q, "SELECT * FROM messages WHERE id=?", msgID)
			return qerr
		})
		if !found {
			w.failRow(ctx, ref, "The source message is no longer stored", "INVALID_MESSAGE", attempts, now, false, nil)
			failed++
			continue
		}
		var fromMePtr *int64
		if !msg.IsNull("from_me") {
			v := msg.Int("from_me")
			fromMePtr = &v
		}
		reqText, isOwner := MentionText(fromMePtr, msg.Str("text"))
		if !isOwner {
			w.failRow(ctx, ref, "Only your own @ARK messages are pushed", "INVALID_MESSAGE", attempts, now, false, nil)
			failed++
			continue
		}

		if payload == nil {
			resolvedUID, err := w.ensureMentionUnit(ctx, msg, reqText)
			if err != nil {
				w.failRow(ctx, ref, err.Error(), "INVALID_MESSAGE", attempts, now, false, nil)
				failed++
				continue
			}
			uid = resolvedUID

			// Check if unit already has a pushed open ARK item to merge instead of duplicating.
			var prev sqlitedb.Row
			var hasPrev bool
			_ = w.Client.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
				prev, hasPrev, _ = sqlitedb.QueryOne(ctx, q, "SELECT * FROM ark_pushes WHERE ref=?", fmt.Sprintf("unit:%d", uid))
				return nil
			})
			idemOverride := ""
			if hasPrev && prev.Str("status") == "pushed" && prev.Str("ark_id") != "" {
				res, serr := w.Client.doRequest(ctx, http.MethodGet, "/api/inbox/v1/items/"+prev.Str("ark_id"), nil)
				state := ""
				if serr != nil {
					var aerr *ArkError
					if !errors.As(serr, &aerr) || aerr.Code != "INBOX_NOT_FOUND" {
						w.handleArkError(ctx, ref, aerr, serr, attempts, now)
						failed++
						continue
					}
					state = "deleted"
				} else if s, ok := res["status"].(string); ok {
					state = s
				}
				if openArkStates[state] {
					_ = w.Client.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
						stVal := state
						if stVal == "" {
							stVal = prev.Str("ark_status")
						}
						if err := recordPushTx(ctx, q, now, ref, map[string]any{
							"unit_id":    uid,
							"status":     "pushed",
							"ark_id":     prev.Str("ark_id"),
							"ark_status": stVal,
							"status_url": prev.Str("status_url"),
							"web_url":    prev.Str("web_url"),
							"duplicate":  1,
							"error":      nil,
							"error_code": nil,
							"attempts":   attempts,
							"pushed_at":  now,
							"next_at":    0,
						}); err != nil {
							return err
						}
						return recordPushTx(ctx, q, now, prev.Str("ref"), map[string]any{"ark_status": stVal})
					})
					merged++
					continue
				}
				idemOverride = fmt.Sprintf("infohub-unit-%d-msg-%d", uid, msgID)
			}

			built, err := w.buildMentionPayload(ctx, msg, uid, reqText, idemOverride)
			if err != nil {
				w.failRow(ctx, ref, err.Error(), "INVALID_MESSAGE", attempts, now, false, nil)
				failed++
				continue
			}
			payload = built
			pb, _ := json.Marshal(payload)
			if err := w.Client.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
				return recordPushTx(ctx, q, now, ref, map[string]any{
					"unit_id": uid,
					"payload": string(pb),
				})
			}); err != nil {
				return sent, failed, merged, err
			}
		}

		// No DB lock held across HTTP POST.
		res, perr := w.Client.doRequest(ctx, http.MethodPost, "/api/inbox/v1/items", payload)
		if perr != nil {
			var aerr *ArkError
			_ = errors.As(perr, &aerr)
			w.handleArkError(ctx, ref, aerr, perr, attempts, now)
			failed++
			continue
		}
		idemKey, _ := payload["idempotency_key"].(string)
		if err := w.Client.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
			if err := applySuccessTx(ctx, q, now, ref, res, base, w.Client, map[string]any{
				"attempts": attempts,
				"unit_id":  uid,
			}); err != nil {
				return err
			}
			if err := applySuccessTx(ctx, q, now, fmt.Sprintf("unit:%d", uid), res, base, w.Client, map[string]any{
				"unit_id":         uid,
				"idempotency_key": idemKey,
			}); err != nil {
				return err
			}
			_, err := q.ExecContext(ctx, "INSERT OR IGNORE INTO unit_tags(unit_id, tag) VALUES(?, ?)", uid, PushedTag)
			return err
		}); err != nil {
			return sent, failed, merged, err
		}
		sent++
	}
	return sent, failed, merged, nil
}

func (w *Worker) ensureMentionUnit(ctx context.Context, msg sqlitedb.Row, reqText string) (int64, error) {
	msgID := msg.Int("id")
	var uid int64
	err := w.Client.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		if existing, ok, err := filedUnitTx(ctx, q, msgID); err == nil && ok {
			uid = existing
			return nil
		}
		if reqText == "" && msg.Str("quote") == "" {
			return errors.New("The @ARK message is empty")
		}
		key := fmt.Sprintf("ark:msg:%d", msgID)
		if row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT id FROM units WHERE key=?", key); err == nil && ok {
			uid = row.Int("id")
			return nil
		}
		title := reqText
		if nl := strings.IndexByte(title, '\n'); nl >= 0 {
			title = title[:nl]
		}
		title = strings.TrimSpace(title)
		if title == "" {
			title = "@ARK"
		}
		title = Redact(cutRunes(title, 120))
		me := msg.Str("sender_name")
		if me == "" {
			me = "Me"
		}
		chat := msg.Str("channel_name")
		if chat == "" {
			chat = msg.Str("channel")
		}
		summary := Redact(fmt.Sprintf("%s asked ARK in %s: “%s”.", me, chat, reqText))
		now := w.nowUnix()
		act := msg.Int("sent_at")
		if act == 0 {
			act = now
		}
		res, err := q.ExecContext(ctx, `
INSERT INTO units(key, kind, title, summary, status, origin, created_at, updated_at, last_activity_at, for_me)
VALUES(?, 'todo', ?, ?, 'open', 'ark', ?, ?, ?, 1)`,
			key, title, summary, now, now, act)
		if err != nil {
			return err
		}
		uid, err = res.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, "INSERT OR IGNORE INTO unit_messages(unit_id, message_id) VALUES(?, ?)", uid, msgID); err != nil {
			return err
		}
		src := msg.Str("source")
		if msg.Str("account") != "" {
			src += ":" + msg.Str("account")
		}
		for _, tag := range []string{"type:todo", "channel:" + chat, "source:" + src} {
			_, _ = q.ExecContext(ctx, "INSERT OR IGNORE INTO unit_tags(unit_id, tag) VALUES(?, ?)", uid, tag)
		}
		return nil
	})
	return uid, err
}

func (w *Worker) buildMentionPayload(ctx context.Context, msg sqlitedb.Row, unitID int64, reqText, idemOverride string) (map[string]any, error) {
	payload, err := w.Client.buildUnitPayload(ctx, unitID, "")
	if err != nil {
		return nil, err
	}
	tz := w.Client.tz()
	at := msg.Int("sent_at")
	me := msg.Str("sender_name")
	if me == "" {
		me = "Me"
	}
	chat := msg.Str("channel_name")
	if chat == "" {
		chat = msg.Str("channel")
	}
	head := []string{fmt.Sprintf("**@ARK** (%s, %s, %s)", time.Unix(at, 0).In(tz).Format("2006-01-02 15:04"), me, chat)}
	req := reqText
	if req == "" {
		req = "(no text, see the replied message)"
	}
	for _, line := range strings.Split(cutRunes(req, 4000), "\n") {
		head = append(head, "> "+line)
	}
	body, _ := payload["body"].(string)
	head = append(head, "", body)
	title, _ := payload["title"].(string)
	payload["title"] = Redact(title)
	payload["body"] = Redact(strings.Join(head, "\n"))
	if idemOverride != "" {
		payload["idempotency_key"] = idemOverride
	}
	if meta, ok := payload["meta"].(map[string]any); ok {
		meta["infohub_message_id"] = msg.Int("id")
	}
	return w.Client.finishPayload(payload)
}

func (w *Worker) handleArkError(ctx context.Context, ref string, aerr *ArkError, rawErr error, attempts, now int64) {
	if aerr == nil {
		w.failRow(ctx, ref, rawErr.Error(), "NETWORK", attempts, now, true, nil)
		return
	}
	retry := aerr.Retryable() || aerr.Code == "INBOX_TOKEN_INVALID"
	w.failRow(ctx, ref, aerr.Error(), aerr.Code, attempts, now, retry, aerr.RetryAfter)
}

func (w *Worker) failRow(ctx context.Context, ref, msg, code string, attempts, now int64, retryable bool, retryAfter *float64) {
	status := "failed"
	wait := int64(0)
	if retryable {
		exp := min(attempts, 7)
		wait = min(int64(maxBackoffSeconds), int64(30)<<uint(exp))
		if retryAfter != nil {
			wait = int64(*retryAfter)
		}
		if code == "INBOX_TOKEN_INVALID" && wait < invalidTokenMinWait {
			wait = invalidTokenMinWait
		}
		if attempts < maxMentionAttempts {
			status = "retry"
		}
	}
	_ = w.Client.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		return recordPushTx(ctx, q, now, ref, map[string]any{
			"status":     status,
			"error":      msg,
			"error_code": code,
			"attempts":   attempts,
			"next_at":    now + wait,
		})
	})
}

// Step performs one adopt -> collect -> send cycle.
func (w *Worker) Step(ctx context.Context) error {
	if _, err := w.AdoptMessagePushes(ctx); err != nil {
		return err
	}
	if _, _, err := w.CollectMentions(ctx); err != nil {
		return err
	}
	_, _, _, err := w.SendQueued(ctx, 10)
	return err
}

// Run loops Step every interval until ctx is cancelled.
func (w *Worker) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 3 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		_ = w.Step(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
