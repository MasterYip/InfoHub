// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package ark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"infohub/go/internal/organize"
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
	Client   *Client
	Organize *organize.Service
	Provider organize.Provider
	Now      func() time.Time
	Logf     func(format string, args ...any)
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
		if err := w.Client.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
			var qerr error
			msg, found, qerr = sqlitedb.QueryOne(ctx, q, "SELECT * FROM messages WHERE id=?", msgID)
			return qerr
		}); err != nil {
			return sent, failed, merged, err
		}
		if !found {
			if err := w.failRow(ctx, ref, "The source message is no longer stored", "INVALID_MESSAGE", attempts, now, false, nil); err != nil {
				return sent, failed, merged, err
			}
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
			if err := w.failRow(ctx, ref, "Only your own @ARK messages are pushed", "INVALID_MESSAGE", attempts, now, false, nil); err != nil {
				return sent, failed, merged, err
			}
			failed++
			continue
		}

		var prev sqlitedb.Row
		hadPrev := false
		origArkID := ""
		state := ""
		var resolved *resolvedMention
		if payload == nil {
			ready, rerr := w.organizeReady(ctx, msg, now)
			if rerr != nil {
				return sent, failed, merged, rerr
			}
			if !ready {
				if err := w.Client.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
					return recordPushTx(ctx, q, now, ref, map[string]any{"next_at": now + organizePollSeconds})
				}); err != nil {
					return sent, failed, merged, err
				}
				continue
			}
			res, err := w.resolveMentionUnit(ctx, msg, reqText)
			if err != nil {
				if isPermanentMentionError(err) {
					if ferr := w.failRow(ctx, ref, err.Error(), "INVALID_MESSAGE", attempts, now, false, nil); ferr != nil {
						return sent, failed, merged, ferr
					}
					failed++
					continue
				}
				return sent, failed, merged, err
			}
			resolved = res
			uid = resolved.UnitID

			// Read existing unit push state without holding lockUnit so manual PushUnit is not blocked during GET.
			if err := w.Client.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
				var qerr error
				prev, hadPrev, qerr = sqlitedb.QueryOne(ctx, q, "SELECT * FROM ark_pushes WHERE ref=?", fmt.Sprintf("unit:%d", uid))
				return qerr
			}); err != nil {
				return sent, failed, merged, err
			}
			if hadPrev && prev.Str("status") == "pushed" && prev.Str("ark_id") != "" {
				origArkID = prev.Str("ark_id")
				res, serr := w.Client.doRequest(ctx, http.MethodGet, "/api/inbox/v1/items/"+url.PathEscape(origArkID), nil)
				if serr != nil {
					var aerr *ArkError
					if !errors.As(serr, &aerr) || aerr.Code != "INBOX_NOT_FOUND" {
						if ferr := w.handleArkError(ctx, ref, aerr, serr, attempts, now); ferr != nil {
							return sent, failed, merged, ferr
						}
						failed++
						continue
					}
					state = "deleted"
				} else if s, ok := res["status"].(string); ok {
					state = s
				}
			} else {
				hadPrev = false
			}
		}

		// Serialize post-lookup verification, payload build, HTTP POST, and DB commit per unit
		// against concurrent manual PushUnit without holding SQLite locks across network I/O.
		unitRef := fmt.Sprintf("unit:%d", uid)
		ds, df, dm, derr := w.finishMentionSend(ctx, unitRef, ref, base, msg, uid, msgID, reqText, attempts, now, payload, resolved, hadPrev, origArkID, prev, state)
		sent += ds
		failed += df
		merged += dm
		if derr != nil {
			return sent, failed, merged, derr
		}
	}
	return sent, failed, merged, nil
}

func (w *Worker) requeueMentionTx(ctx context.Context, now int64, ref string) error {
	return w.Client.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		return recordPushTx(ctx, q, now, ref, map[string]any{
			"status":     "queued",
			"payload":    nil,
			"error":      nil,
			"error_code": nil,
			"next_at":    0,
		})
	})
}

func (w *Worker) finishMentionSend(
	ctx context.Context,
	unitRef, ref, base string,
	msg sqlitedb.Row,
	uid, msgID int64,
	reqText string,
	attempts, now int64,
	payload map[string]any,
	resolved *resolvedMention,
	hadPrev bool,
	origArkID string,
	prev sqlitedb.Row,
	state string,
) (sent, failed, merged int, err error) {
	unlock := w.Client.lockUnit(uid)
	defer unlock()

	// Re-read authoritative unit push state inside lockUnit before acting on any prior GET or persisted payload.
	var cur sqlitedb.Row
	var curFound bool
	if err := w.Client.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
		var qerr error
		cur, curFound, qerr = sqlitedb.QueryOne(ctx, q, "SELECT * FROM ark_pushes WHERE ref=?", unitRef)
		return qerr
	}); err != nil {
		return 0, 0, 0, err
	}
	curPushed := curFound && cur.Str("status") == "pushed" && cur.Str("ark_id") != ""

	if payload != nil {
		// Persisted payload from an earlier retry: drop and requeue if a different push now owns unit:<uid>.
		idemKey, _ := payload["idempotency_key"].(string)
		if curPushed && cur.Str("idempotency_key") != idemKey {
			return 0, 0, 0, w.requeueMentionTx(ctx, now, ref)
		}
	} else {
		// Guard ALL branches (open, terminal, not-found/deleted, and initial-push) against stale unit state.
		if hadPrev {
			if !curPushed || cur.Str("ark_id") != origArkID {
				return 0, 0, 0, w.requeueMentionTx(ctx, now, ref)
			}
		} else if curPushed {
			return 0, 0, 0, w.requeueMentionTx(ctx, now, ref)
		}

		if hadPrev && openArkStates[state] {
			didMerge := false
			if err := w.Client.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
				stVal := state
				if stVal == "" {
					stVal = prev.Str("ark_status")
				}
				updRes, err := q.ExecContext(ctx,
					"UPDATE ark_pushes SET ark_status=?, updated_at=? WHERE ref=? AND ark_id=? AND status='pushed'",
					stVal, now, unitRef, origArkID,
				)
				if err != nil {
					return err
				}
				affected, err := updRes.RowsAffected()
				if err != nil {
					return err
				}
				if affected == 0 {
					return recordPushTx(ctx, q, now, ref, map[string]any{
						"status":     "queued",
						"payload":    nil,
						"error":      nil,
						"error_code": nil,
						"next_at":    0,
					})
				}
				if err := recordPushTx(ctx, q, now, ref, map[string]any{
					"unit_id":    uid,
					"status":     "pushed",
					"ark_id":     origArkID,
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
				didMerge = true
				return nil
			}); err != nil {
				return 0, 0, 0, err
			}
			if didMerge {
				return 0, 0, 1, nil
			}
			return 0, 0, 0, nil
		}

		idemOverride := ""
		if hadPrev {
			idemOverride = fmt.Sprintf("infohub-unit-%d-msg-%d", uid, msgID)
		}
		var ev map[string]any
		if resolved != nil {
			ev = resolved.Evidence
		}
		built, err := w.Client.buildUnitPayloadWithMention(ctx, uid, "", &mentionPayloadSpec{
			Message:  msg,
			Request:  reqText,
			Evidence: ev,
			Key:      idemOverride,
		})
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				if ferr := w.failRow(ctx, ref, err.Error(), "INVALID_MESSAGE", attempts, now, false, nil); ferr != nil {
					return 0, 0, 0, ferr
				}
				return 0, 1, 0, nil
			}
			return 0, 0, 0, err
		}
		payload = built
		pb, _ := json.Marshal(payload)
		if err := w.Client.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
			return recordPushTx(ctx, q, now, ref, map[string]any{
				"unit_id": uid,
				"payload": string(pb),
			})
		}); err != nil {
			return 0, 0, 0, err
		}
	}

	// No DB lock held across HTTP POST; unit mutex prevents concurrent PushUnit on the same unit.
	res, perr := w.Client.doRequest(ctx, http.MethodPost, "/api/inbox/v1/items", payload)
	if perr != nil {
		var aerr *ArkError
		_ = errors.As(perr, &aerr)
		if ferr := w.handleArkError(ctx, ref, aerr, perr, attempts, now); ferr != nil {
			return 0, 0, 0, ferr
		}
		return 0, 1, 0, nil
	}
	idemKey, _ := payload["idempotency_key"].(string)
	if err := w.Client.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		if err := applySuccessTx(ctx, q, now, ref, res, base, w.Client, map[string]any{
			"attempts": attempts,
			"unit_id":  uid,
		}); err != nil {
			return err
		}
		// Guard unit:<uid> update even against external writers modifying ark_id directly in SQLite.
		upd, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT status, ark_id FROM ark_pushes WHERE ref=?", unitRef)
		if err != nil {
			return err
		}
		if hadPrev {
			if !ok || upd.Str("status") != "pushed" || upd.Str("ark_id") != origArkID {
				return nil
			}
		} else if ok && upd.Str("status") == "pushed" && upd.Str("ark_id") != "" {
			return nil
		}
		if err := applySuccessTx(ctx, q, now, unitRef, res, base, w.Client, map[string]any{
			"unit_id":         uid,
			"idempotency_key": idemKey,
		}); err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "INSERT OR IGNORE INTO unit_tags(unit_id, tag) VALUES(?, ?)", uid, PushedTag)
		return err
	}); err != nil {
		return 0, 0, 0, err
	}
	return 1, 0, 0, nil
}

func (w *Worker) handleArkError(ctx context.Context, ref string, aerr *ArkError, rawErr error, attempts, now int64) error {
	if aerr == nil {
		return w.failRow(ctx, ref, rawErr.Error(), "NETWORK", attempts, now, true, nil)
	}
	retry := aerr.Retryable() || aerr.Code == "INBOX_TOKEN_INVALID"
	return w.failRow(ctx, ref, aerr.Error(), aerr.Code, attempts, now, retry, aerr.RetryAfter)
}

func (w *Worker) failRow(ctx context.Context, ref, msg, code string, attempts, now int64, retryable bool, retryAfter *float64) error {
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
	return w.Client.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		return recordPushTx(ctx, q, now, ref, map[string]any{
			"status":     status,
			"error":      msg,
			"error_code": code,
			"attempts":   attempts,
			"next_at":    now + wait,
		})
	})
}

func stepErrorSummary(err error) string {
	var aerr *ArkError
	if errors.As(err, &aerr) {
		code := aerr.Code
		if code == "" {
			code = "UNKNOWN"
		}
		if aerr.Status > 0 {
			return fmt.Sprintf("ark_error code=%s status=%d", code, aerr.Status)
		}
		return fmt.Sprintf("ark_error code=%s", code)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline_exceeded"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	return fmt.Sprintf("error_type=%T", err)
}

// Step performs one config hot-reload check and adopt -> collect -> send cycle.
func (w *Worker) Step(ctx context.Context) error {
	if w.Client != nil {
		if w.Client.Cfg != nil {
			if _, err := w.Client.Cfg.ReloadIfChanged(); err != nil {
				w.logf("ark worker config reload error: error_type=%T", err)
			}
		}
		w.Client.syncHTTPConfig()
	}
	if _, err := w.AdoptMessagePushes(ctx); err != nil {
		return fmt.Errorf("adopt: %w", err)
	}
	if _, _, err := w.CollectMentions(ctx); err != nil {
		return fmt.Errorf("collect: %w", err)
	}
	if _, _, _, err := w.SendQueued(ctx, 10); err != nil {
		return fmt.Errorf("send: %w", err)
	}
	return nil
}

// Run loops Step every interval until ctx is cancelled.
func (w *Worker) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 3 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.Step(ctx); err != nil && ctx.Err() == nil {
			op := "step"
			msg := err.Error()
			if idx := strings.IndexByte(msg, ':'); idx > 0 {
				cand := msg[:idx]
				if cand == "adopt" || cand == "collect" || cand == "send" {
					op = cand
				}
			}
			w.logf("ark worker %s error: %s", op, stepErrorSummary(errors.Unwrap(err)))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *Worker) logf(format string, args ...any) {
	if w.Logf != nil {
		w.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}
