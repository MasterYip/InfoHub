// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package ark

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"infohub/go/internal/config"
	"infohub/go/internal/platform/clock"
	"infohub/go/internal/sqlitedb"
)

func unitIdempotencyKey(unitID int64, note string) string {
	key := fmt.Sprintf("infohub-unit-%d", unitID)
	if note != "" {
		sum := sha256.Sum256([]byte(note))
		key += "-" + hex.EncodeToString(sum[:])[:12]
	}
	return key
}

func (c *Client) infohubURL(unitID int64) string {
	base := "http://127.0.0.1:8765"
	if c.Cfg != nil {
		base = strings.TrimRight(c.Cfg.GetString("ark.infohub_url", ""), "/")
		if base == "" {
			host := c.Cfg.Bind()
			if host == "" || host == "0.0.0.0" || host == "::" {
				host = "127.0.0.1"
			}
			scheme := "http"
			if c.Cfg.TLSCert() != "" && c.Cfg.TLSKey() != "" {
				scheme = "https"
			}
			base = fmt.Sprintf("%s://%s:%d", scheme, host, c.Cfg.Port())
		}
	}
	return fmt.Sprintf("%s/?unit=%d", base, unitID)
}

func (c *Client) tz() *time.Location {
	if c.Cfg != nil {
		return clock.FixedLocation(c.Cfg.TimezoneOffsetHours())
	}
	return clock.FixedLocation(8)
}

func (c *Client) finishPayload(payload map[string]any) (map[string]any, error) {
	if c.Cfg != nil {
		proj, err := config.CleanArkProject(c.Cfg.GetString("ark.project", ""))
		if err != nil {
			return nil, err
		}
		if proj != "" {
			payload["project"] = proj
		}
	}
	title, _ := payload["title"].(string)
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		title = "(untitled)"
	}
	payload["title"] = cutRunes(title, MaxTitle)
	body, _ := payload["body"].(string)
	payload["body"] = cutRunes(body, MaxBody)

	for key, limit := range map[string]int{"channel": MaxChannel, "sender": MaxSender, "source_url": MaxSourceURL} {
		if v, ok := payload[key].(string); ok && v != "" {
			payload[key] = cutRunes(v, limit)
		} else {
			delete(payload, key)
		}
	}
	if su, ok := payload["source_url"].(string); ok {
		if u, err := url.Parse(su); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			delete(payload, "source_url")
		}
	}
	// Trim body until the serialized request fits inside ARK's 64 KiB cap.
	for {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		curBody, _ := payload["body"].(string)
		if len(encoded) <= MaxRequestBytes-512 || curBody == "" {
			break
		}
		payload["body"] = cutRunes(curBody, utf8.RuneCountInString(curBody)*3/4)
	}
	return payload, nil
}

type mentionPayloadSpec struct {
	Message  sqlitedb.Row
	Request  string
	Evidence map[string]any
	Key      string
}

func isSafeHTTPURL(raw string) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (c *Client) buildUnitPayload(ctx context.Context, unitID int64, note string) (map[string]any, error) {
	return c.buildUnitPayloadWithMention(ctx, unitID, note, nil)
}

func (c *Client) buildUnitPayloadWithMention(ctx context.Context, unitID int64, note string, mention *mentionPayloadSpec) (map[string]any, error) {
	var uRow sqlitedb.Row
	var tags []string
	var msgs []sqlitedb.Row
	var found bool
	if err := c.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
		var err error
		uRow, found, err = sqlitedb.QueryOne(ctx, q, "SELECT * FROM units WHERE id=?", unitID)
		if err != nil || !found {
			return err
		}
		tagRows, err := sqlitedb.Query(ctx, q, "SELECT tag FROM unit_tags WHERE unit_id=? ORDER BY tag", unitID)
		if err != nil {
			return err
		}
		for _, tr := range tagRows {
			tags = append(tags, tr.Str("tag"))
		}
		msgs, err = sqlitedb.Query(ctx, q, `
SELECT m.source, m.account, m.channel_name, m.sender_name, m.sent_at, m.text, m.link
FROM unit_messages um JOIN messages m ON m.id=um.message_id
WHERE um.unit_id=? ORDER BY m.sent_at LIMIT 200`, unitID)
		return err
	}); err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNotFound
	}
	tz := c.tz()
	var lines []string
	var head, tail []string
	if mention != nil {
		head, tail = contextLines(c, mention)
		lines = append(lines, head...)
	}
	if note = strings.TrimSpace(note); note != "" {
		lines = append(lines, "**My note**", note, "")
	}
	if summary := strings.TrimSpace(uRow.Str("summary")); summary != "" {
		lines = append(lines, summary, "")
	}
	var when []string
	for _, pair := range [][2]string{{"start_at", "Start"}, {"end_at", "End"}, {"due_at", "Due"}} {
		if ts := uRow.Int(pair[0]); ts > 0 {
			when = append(when, pair[1]+": "+time.Unix(ts, 0).In(tz).Format(time.RFC3339))
		}
	}
	if len(when) > 0 {
		lines = append(lines, strings.Join(when, " · "), "")
	}
	if len(tail) > 0 {
		lines = append(lines, tail...)
	}
	const evLimit = 8
	if len(msgs) > 0 && mention == nil {
		lines = append(lines, "**Messages**")
		start := max(0, len(msgs)-evLimit)
		for _, m := range msgs[start:] {
			stamp := ""
			if ts := m.Int("sent_at"); ts > 0 {
				stamp = time.Unix(ts, 0).In(tz).Format("2006-01-02 15:04")
			}
			sender := m.Str("sender_name")
			if sender == "" {
				sender = "?"
			}
			txt := strings.Join(strings.Fields(m.Str("text")), " ")
			lines = append(lines, fmt.Sprintf("- %s · %s: %s", stamp, sender, cutRunes(txt, 300)))
		}
		if len(msgs) > evLimit {
			lines = append(lines, fmt.Sprintf("- … %d earlier messages in Info Hub", len(msgs)-evLimit))
		}
		lines = append(lines, "")
	}
	openLink := ""
	for i := len(msgs) - 1; i >= 0; i-- {
		if cand := strings.TrimSpace(msgs[i].Str("link")); isSafeHTTPURL(cand) {
			openLink = cand
			break
		}
	}
	if openLink != "" {
		lines = append(lines, "Original: "+openLink)
	}
	lines = append(lines, fmt.Sprintf("Info Hub unit #%d", unitID))

	channel, sender, originSource := "", "", ""
	for _, t := range tags {
		if strings.HasPrefix(t, "channel:") {
			channel = strings.TrimPrefix(t, "channel:")
			break
		}
	}
	for _, m := range msgs {
		if channel == "" {
			channel = m.Str("channel_name")
		}
		if sender == "" {
			sender = m.Str("sender_name")
		}
		if originSource == "" && m.Str("source") != "" {
			originSource = MapSource(m.Str("source"))
		}
	}
	kind := uRow.Str("kind")
	due := uRow.Int("due_at")
	if due == 0 && kind == "event" {
		due = uRow.Int("start_at")
	}
	var dueISO any
	if due > 0 {
		dueISO = time.Unix(due, 0).In(tz).Format(time.RFC3339)
	}
	meta := map[string]any{
		"infohub_unit_id": unitID,
		"infohub_kind":    kind,
		"origin_source":   originSource,
		"status":          uRow.Str("status"),
	}
	payload := map[string]any{
		"title":           uRow.Str("title"),
		"body":            strings.TrimSpace(strings.Join(lines, "\n")),
		"kind":            MapKind(kind),
		"source":          "infohub",
		"source_ref":      fmt.Sprintf("infohub:unit:%d", unitID),
		"source_url":      c.infohubURL(unitID),
		"channel":         channel,
		"sender":          sender,
		"due_at":          dueISO,
		"tags":            UnitTags(tags),
		"idempotency_key": unitIdempotencyKey(unitID, note),
		"meta":            meta,
	}
	if mention != nil {
		payload["title"] = Redact(uRow.Str("title"))
		bodyStr := Redact(strings.TrimSpace(strings.Join(lines, "\n")))
		if mention.Key != "" {
			payload["idempotency_key"] = mention.Key
		}
		meta["infohub_message_id"] = mention.Message.Int("id")
		if rel, ok := mention.Evidence["related_units"].([]map[string]any); ok {
			relIDs := make([]int64, 0, min(len(rel), 13))
			for _, u := range rel {
				if id, ok := u["id"].(int64); ok {
					relIDs = append(relIDs, id)
					if len(relIDs) == 13 {
						break
					}
				}
			}
			meta["related_units"] = relIDs
		}
		if link := strings.TrimSpace(mention.Message.Str("link")); isSafeHTTPURL(link) {
			bodyStr += "\nOriginal @ARK message: " + link
		}
		payload["body"] = bodyStr
	}
	return c.finishPayload(payload)
}

// PushUnit pushes one InfoHub unit to ARK without holding DB locks across HTTP.
// Obvious secrets are refused locally with INBOX_SECRET_REFUSED before sending.
func (c *Client) PushUnit(ctx context.Context, unitID int64, note string) (PushResult, error) {
	payload, err := c.buildUnitPayload(ctx, unitID, note)
	if err != nil {
		return PushResult{}, err
	}
	title, _ := payload["title"].(string)
	body, _ := payload["body"].(string)
	if ContainsSecret(title) || ContainsSecret(body) {
		return PushResult{}, &ArkError{
			Message: ErrorMessages["INBOX_SECRET_REFUSED"],
			Code:    "INBOX_SECRET_REFUSED",
			Status:  422,
		}
	}
	base, _, err := c.credentials()
	if err != nil {
		return PushResult{}, err
	}
	ref := fmt.Sprintf("unit:%d", unitID)
	idemKey, _ := payload["idempotency_key"].(string)
	unlock := c.lockUnit(unitID)
	defer unlock()
	result, err := c.pushWithRetry(ctx, payload, 3, 5*time.Second)
	if err != nil {
		var aerr *ArkError
		errCode := "NETWORK"
		if errors.As(err, &aerr) {
			errCode = aerr.Code
		}
		_ = c.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
			prev, ok, _ := sqlitedb.QueryOne(ctx, q, "SELECT status FROM ark_pushes WHERE ref=?", ref)
			if !ok || prev.Str("status") != "pushed" {
				return recordPushTx(ctx, q, c.nowTime().Unix(), ref, map[string]any{
					"unit_id": unitID, "idempotency_key": idemKey,
					"status": "failed", "error": err.Error(), "error_code": errCode,
				})
			}
			return nil
		})
		return PushResult{}, err
	}
	var pushRow PushRow
	if werr := c.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		if err := applySuccessTx(ctx, q, c.nowTime().Unix(), ref, result, base, c, map[string]any{
			"unit_id": unitID, "idempotency_key": idemKey,
		}); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, "INSERT OR IGNORE INTO unit_tags(unit_id, tag) VALUES(?, ?)", unitID, PushedTag); err != nil {
			return err
		}
		row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT * FROM ark_pushes WHERE ref=?", ref)
		if err == nil && ok {
			pushRow = rowToPushRow(row)
		}
		return err
	}); werr != nil {
		return PushResult{}, werr
	}
	dup, _ := result["duplicate"].(bool)
	return PushResult{OK: true, Duplicate: dup, Push: pushRow}, nil
}

// RefreshStatus refreshes the remote ARK status for a pushed unit and returns
// the wrapper shape expected by POST /api/ark/status ({ok, push, title}).
func (c *Client) RefreshStatus(ctx context.Context, unitID int64) (PushStatusResult, error) {
	ref := fmt.Sprintf("unit:%d", unitID)
	var existing sqlitedb.Row
	var ok bool
	if err := c.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
		var err error
		existing, ok, err = sqlitedb.QueryOne(ctx, q, "SELECT * FROM ark_pushes WHERE ref=?", ref)
		return err
	}); err != nil {
		return PushStatusResult{}, err
	}
	if !ok || existing.Str("ark_id") == "" {
		return PushStatusResult{}, ErrNotFound
	}
	origArkID := existing.Str("ark_id")
	res, err := c.doRequest(ctx, http.MethodGet, "/api/inbox/v1/items/"+url.PathEscape(origArkID), nil)
	if err != nil {
		return PushStatusResult{}, err
	}
	newStatus := existing.Str("ark_status")
	if s, ok := res["status"].(string); ok && s != "" {
		newStatus = s
	}
	var updated PushRow
	var updatedRows int64
	var rowFound bool
	if err := c.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		updRes, err := q.ExecContext(ctx,
			"UPDATE ark_pushes SET ark_status=?, updated_at=? WHERE ref=? AND ark_id=?",
			newStatus, c.nowTime().Unix(), ref, origArkID,
		)
		if err != nil {
			return err
		}
		updatedRows, err = updRes.RowsAffected()
		if err != nil {
			return err
		}
		row, found, err := sqlitedb.QueryOne(ctx, q, "SELECT * FROM ark_pushes WHERE ref=?", ref)
		if err != nil {
			return err
		}
		rowFound = found
		if found {
			updated = rowToPushRow(row)
		}
		return nil
	}); err != nil {
		return PushStatusResult{}, err
	}
	if !rowFound {
		return PushStatusResult{}, ErrNotFound
	}
	var title any
	if updatedRows > 0 && updated.ArkID == origArkID {
		title = res["title"]
	}
	return PushStatusResult{OK: true, Push: updated, Title: title}, nil
}

// PushStatus refreshes the remote ARK status for a pushed unit.
func (c *Client) PushStatus(ctx context.Context, unitID int64) (PushRow, error) {
	res, err := c.RefreshStatus(ctx, unitID)
	if err != nil {
		return PushRow{}, err
	}
	return res.Push, nil
}

// ListPushes returns recent @ARK message push records.
func (c *Client) ListPushes(ctx context.Context, limit int) ([]PushRow, error) {
	if limit <= 0 {
		limit = 50
	}
	var rows []sqlitedb.Row
	err := c.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
		var qerr error
		rows, qerr = sqlitedb.Query(ctx, q, `
SELECT p.id, p.ref, p.unit_id, p.message_id, p.idempotency_key,
       p.status, p.ark_id, p.ark_status, p.status_url, p.web_url, p.duplicate,
       p.error, p.error_code, p.attempts, p.next_at, p.pushed_at, p.created_at, p.updated_at,
       json_extract(p.payload, '$.title') AS title,
       m.channel_name, m.sender_name, m.source, substr(m.text, 1, 160) AS text
FROM ark_pushes p
LEFT JOIN messages m ON m.id = p.message_id
WHERE p.message_id IS NOT NULL
ORDER BY p.id DESC
LIMIT ?`, limit)
		return qerr
	})
	if err != nil {
		return nil, err
	}
	out := make([]PushRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, rowToPushRow(r))
	}
	return out, nil
}

// Retry resets a failed/retry/ignored @ARK push row so the worker forms and sends it again.
func (c *Client) Retry(ctx context.Context, pushID int64) (bool, error) {
	now := c.nowTime().Unix()
	var updated bool
	err := c.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		res, err := q.ExecContext(ctx, `
UPDATE ark_pushes
SET status='queued', next_at=0, error=NULL, error_code=NULL, payload=NULL, updated_at=?
WHERE id=? AND message_id IS NOT NULL AND status IN ('failed','retry','ignored')`,
			now, pushID)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		updated = n > 0
		return nil
	})
	return updated, err
}

func recordPushTx(ctx context.Context, q sqlitedb.Querier, now int64, ref string, vals map[string]any) error {
	row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT id FROM ark_pushes WHERE ref=?", ref)
	if err != nil {
		return err
	}
	cols := make([]string, 0, len(vals)+2)
	args := make([]any, 0, len(vals)+3)
	for k, v := range vals {
		cols = append(cols, k)
		args = append(args, v)
	}
	cols = append(cols, "updated_at")
	args = append(args, now)
	if ok {
		sets := make([]string, len(cols))
		for i, col := range cols {
			sets[i] = col + "=?"
		}
		args = append(args, row.Int("id"))
		_, err = q.ExecContext(ctx, "UPDATE ark_pushes SET "+strings.Join(sets, ",")+" WHERE id=?", args...)
		return err
	}
	if _, has := vals["created_at"]; !has {
		cols = append(cols, "created_at")
		args = append(args, now)
	}
	allCols := append([]string{"ref"}, cols...)
	allArgs := append([]any{ref}, args...)
	_, err = q.ExecContext(ctx,
		"INSERT INTO ark_pushes("+strings.Join(allCols, ",")+") VALUES("+sqlitedb.Marks(len(allCols))+")",
		allArgs...)
	return err
}

func applySuccessTx(ctx context.Context, q sqlitedb.Querier, now int64, ref string, result map[string]any, base string, c *Client, extra map[string]any) error {
	arkID, _ := result["id"].(string)
	arkStatus, _ := result["status"].(string)
	statusURL, _ := result["status_url"].(string)
	rawWebURL, _ := result["web_url"].(string)
	dup, _ := result["duplicate"].(bool)
	vals := map[string]any{
		"status": "pushed", "ark_id": arkID, "ark_status": arkStatus,
		"status_url": statusURL, "web_url": c.absoluteURL(base, rawWebURL),
		"duplicate": boolInt(dup), "error": nil, "error_code": nil,
		"pushed_at": now, "next_at": 0,
	}
	for k, v := range extra {
		vals[k] = v
	}
	return recordPushTx(ctx, q, now, ref, vals)
}

func rowToPushRow(r sqlitedb.Row) PushRow {
	var unitID, msgID, pushedAt *int64
	if !r.IsNull("unit_id") {
		v := r.Int("unit_id")
		unitID = &v
	}
	if !r.IsNull("message_id") {
		v := r.Int("message_id")
		msgID = &v
	}
	if !r.IsNull("pushed_at") {
		v := r.Int("pushed_at")
		pushedAt = &v
	}
	return PushRow{
		ID: r.Int("id"), Ref: r.Str("ref"), UnitID: unitID, MessageID: msgID,
		IdempotencyKey: r.Str("idempotency_key"), Status: r.Str("status"),
		ArkID: r.Str("ark_id"), ArkStatus: r.Str("ark_status"),
		StatusURL: r.Str("status_url"), WebURL: r.Str("web_url"),
		Duplicate: r.Bool("duplicate"), Error: r.Str("error"), ErrorCode: r.Str("error_code"),
		Attempts: r.Int("attempts"), NextAt: r.Int("next_at"), PushedAt: pushedAt,
		CreatedAt: r.Int("created_at"), UpdatedAt: r.Int("updated_at"),
		Title: r.Str("title"), ChannelName: r.Str("channel_name"),
		SenderName: r.Str("sender_name"), Source: r.Str("source"), Text: r.Str("text"),
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
