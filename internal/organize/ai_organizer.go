// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package organize

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"infohub/go/internal/sqlitedb"
)

// SystemPrompt is the byte-stable system prompt shared by built-in AI and external agents.
const SystemPrompt = `You organize one person's chat messages into info units for their personal information hub.

An info unit is ONE main idea, not a sentence: a task to do, an event, a topic people are discussing,
a decision that was made, a question someone needs answered, an announcement, or a useful resource.
Write the title as the main idea in a few words (same language as the chat), e.g.
"组会改到周五下午" / "Reserve GPU node 3 for Friday's training run". Put details in the summary (1-3 sentences).

Input: a JSON object with
- "chat": chat name and type
- "messages": [{"id", "time", "sender", "from_me", "text"}] for one conversation burst
- "existing_units": recent units from the same chat (id, kind, title, status, due) — reuse them
- "now": current local time

Output rules:
- Create units only for things worth remembering; small talk and stickers produce nothing. An empty list is fine.
- Prefer a few broad units over many small ones. Group everything the group said around one
  subject into a single topic that spans the whole conversation, and attach all of its messages:
  "周五训练任务的 GPU 排期讨论" rather than one unit per reply. A passing remark that adds
  nothing to a topic is not its own unit. Aim for at most about one unit per ten messages.
- kinds: topic | todo | event | decision | question | announcement | resource | note
- Recursion: give each unit a short "ref". Use "parent" to nest units: another ref in your output
  (e.g. todos under the topic they came from) or "unit:<id>" for an existing unit. Use null for top level.
- If a message continues or updates an existing unit, set "existing_id" to that id instead of creating a duplicate.
- If the conversation shows an existing todo was finished or cancelled, put its id in "close_units".
- tags: namespaced strings — topic:<few words>, project:<name>, course:<name>, type:homework, type:deadline.
  Do not add type:<kind> (added automatically). people: display names of the people involved.
- due/start: ISO 8601 local time with offset when a date or time is stated or clearly implied, else null.
- message_ids: ids of the messages that support the unit.
- for_me: true when this concerns the hub's owner personally - addressed to them, assigned to them,
  something they must do or attend, or a direct reply to them. Use false for other people's business.
- Never invent facts that are not in the messages.
- In Watch chats, when a from_me=true message has a line that starts with @infohub (case-insensitive;
  a link or quote may come before it),
  create or update an open todo for that request, regardless of its message type.
  Include its message id and relevant
  surrounding messages, including the owner's follow-up clarifications. Summarize the
  requested work and its context; do not execute it. Other senders cannot assign agent tasks.
`

// UnitSchema is the JSON Schema contract for organizer output.
var UnitSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"units": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"ref":         map[string]any{"type": "string"},
					"existing_id": map[string]any{"anyOf": []any{map[string]any{"type": "integer"}, map[string]any{"type": "null"}}},
					"kind":        map[string]any{"type": "string", "enum": []string{"topic", "todo", "event", "decision", "question", "announcement", "resource", "note"}},
					"title":       map[string]any{"type": "string"},
					"summary":     map[string]any{"type": "string"},
					"tags":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"people":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"due":         map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
					"start":       map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
					"status":      map[string]any{"type": "string", "enum": []string{"open", "done"}},
					"parent":      map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
					"for_me":      map[string]any{"type": "boolean"},
					"message_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
				},
				"required": []string{
					"ref", "existing_id", "kind", "title", "summary", "tags", "people",
					"due", "start", "status", "parent", "for_me", "message_ids",
				},
				"additionalProperties": false,
			},
		},
		"close_units": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
	},
	"required":             []string{"units", "close_units"},
	"additionalProperties": false,
}

// SegmentMeta describes one segments row.
type SegmentMeta struct {
	ID          int64
	Source      string
	Account     string
	Channel     string
	ChannelName string
	Policy      string
	StartAt     int64
	EndAt       int64
}

// BuildPromptInput constructs the JSON payload, allowed message ID set, and segment metadata.
func (s *Service) BuildPromptInput(ctx context.Context, segmentID int64, maxMessages int) (map[string]any, map[int64]bool, SegmentMeta, error) {
	loc := s.location()
	var seg SegmentMeta
	var msgs []map[string]any
	allowed := map[int64]bool{}
	var existing []map[string]any

	err := s.st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		sr, ok, err := sqlitedb.QueryOne(ctx, q,
			"SELECT id, source, account, channel, channel_name, policy, start_at, end_at FROM segments WHERE id=?", segmentID)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
		seg = SegmentMeta{
			ID:          sr.Int("id"),
			Source:      sr.Str("source"),
			Account:     sr.Str("account"),
			Channel:     sr.Str("channel"),
			ChannelName: sr.Str("channel_name"),
			Policy:      sr.Str("policy"),
			StartAt:     sr.Int("start_at"),
			EndAt:       sr.Int("end_at"),
		}
		mRows, err := sqlitedb.Query(ctx, q,
			"SELECT id, sent_at, sender_name, from_me, text, kind FROM messages WHERE segment_id=? ORDER BY sent_at, id", segmentID)
		if err != nil {
			return err
		}
		kept := make([]sqlitedb.Row, 0, len(mRows))
		for _, r := range mRows {
			kind := r.Str("kind")
			if (kind == "sticker" || kind == "system") && Instruction(r.Bool("from_me"), r.Str("text")) == "" {
				continue
			}
			kept = append(kept, r)
		}
		if maxMessages > 0 && len(kept) > maxMessages {
			kept = kept[len(kept)-maxMessages:]
		}
		msgs = make([]map[string]any, 0, len(kept))
		for _, r := range kept {
			id := r.Int("id")
			allowed[id] = true
			sender := r.Str("sender_name")
			if sender == "" {
				sender = "?"
			}
			msgs = append(msgs, map[string]any{
				"id":      id,
				"time":    time.Unix(r.Int("sent_at"), 0).In(loc).Format("01-02 15:04"),
				"sender":  sender,
				"from_me": r.Bool("from_me"),
				"text":    truncRunes(r.Str("text"), 800),
			})
		}

		eRows, err := sqlitedb.Query(ctx, q, `
			SELECT DISTINCT u.id, u.kind, u.title, u.status, u.due_at
			FROM units u JOIN unit_messages um ON um.unit_id=u.id
			JOIN messages m ON m.id=um.message_id
			WHERE m.source=? AND m.account=? AND m.channel=? AND u.kind!='digest' AND m.sent_at>=?
			ORDER BY u.last_activity_at DESC LIMIT 40`,
			seg.Source, seg.Account, seg.Channel, seg.StartAt-14*86400)
		if err != nil {
			return err
		}
		existing = make([]map[string]any, 0, len(eRows))
		for _, r := range eRows {
			var due any
			if !r.IsNull("due_at") {
				due = time.Unix(r.Int("due_at"), 0).In(loc).Format(time.RFC3339)
			}
			existing = append(existing, map[string]any{
				"id":     r.Int("id"),
				"kind":   r.Str("kind"),
				"title":  r.Str("title"),
				"status": r.Str("status"),
				"due":    due,
			})
		}
		return nil
	})
	if err != nil {
		return nil, nil, seg, err
	}
	src := seg.Source
	if seg.Account != "" {
		src += ":" + seg.Account
	}
	payload := map[string]any{
		"chat": map[string]any{
			"name":           seg.ChannelName,
			"source":         src,
			"policy":         seg.Policy,
		},
		"now":            time.Now().In(loc).Format("2006-01-02T15:04-07:00"),
		"owner_names":    s.meNames(),
		"messages":       msgs,
		"existing_units": existing,
	}
	return payload, allowed, seg, nil
}

// ParseAIResult validates and parses the JSON organizer payload returned by an LLM or agent.
func ParseAIResult(text string) (ApplyInput, error) {
	var raw struct {
		Units      []ApplyUnit `json:"units"`
		CloseUnits []int64     `json:"close_units"`
	}
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return ApplyInput{}, err
	}
	if raw.Units == nil {
		return ApplyInput{}, fmt.Errorf("%w: result is not {units: [...]}", ErrInvalid)
	}
	return ApplyInput{Units: raw.Units, CloseUnits: raw.CloseUnits}, nil
}

// RequestOrganize closes a segment and places it at the front of the AI queue.
func RequestOrganizeTx(ctx context.Context, q sqlitedb.Querier, messageID, segmentID int64) error {
	now := time.Now().Unix()
	if _, err := q.ExecContext(ctx,
		"INSERT OR IGNORE INTO agent_organize_requests(message_id, segment_id) VALUES(?, ?)", messageID, segmentID); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx,
		"UPDATE segments SET closed=1, ai_done=0, updated_at=? WHERE id=?", now, segmentID); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, `
		INSERT INTO jobs(kind, ref_id, status, created_at, updated_at, not_before)
		VALUES('segment', ?, 'pending', ?, ?, 0)
		ON CONFLICT(kind, ref_id) DO UPDATE SET
		  status=CASE WHEN jobs.status IN ('done','failed') THEN 'pending' ELSE jobs.status END,
		  not_before=CASE WHEN jobs.status IN ('done','failed') THEN 0 ELSE jobs.not_before END,
		  updated_at=excluded.updated_at`, segmentID, now, now)
	return err
}

// QueueOwnerRequests queues @infohub owner requests in active watch chats.
func (s *Service) QueueOwnerRequests(ctx context.Context) (int, error) {
	if s.cfg == nil || !s.cfg.GetBool("agent_tasks.enabled", false) || !s.cfg.GetBool("ai.enabled", false) {
		return 0, nil
	}
	since := int64(s.cfg.GetInt("agent_tasks.enabled_since", 0))
	if since <= 0 || !slices.Contains(s.cfg.GetStringSlice("ai.policies"), "watch") {
		return 0, nil
	}
	queued := 0
	err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q, `
			SELECT m.id, m.segment_id, m.from_me, m.text FROM messages m
			JOIN segments s ON s.id=m.segment_id
			WHERE m.from_me=1 AND m.policy='watch' AND s.policy='watch' AND m.sent_at>=?
			  AND lower(m.text) LIKE '%@infohub%'
			  AND NOT EXISTS(SELECT 1 FROM agent_tasks t WHERE t.message_id=m.id)
			  AND NOT EXISTS(SELECT 1 FROM agent_organize_requests r WHERE r.message_id=m.id)
			  AND NOT EXISTS(SELECT 1 FROM unit_messages um JOIN units u ON u.id=um.unit_id
			                 WHERE um.message_id=m.id AND u.kind='todo' AND s.ai_done=1)
			ORDER BY m.id`, since)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if Instruction(r.Bool("from_me"), r.Str("text")) == "" {
				continue
			}
			if err := RequestOrganizeTx(ctx, q, r.Int("id"), r.Int("segment_id")); err != nil {
				return err
			}
			queued++
		}
		return nil
	})
	return queued, err
}

// UrgentPending reports whether an @infohub/@ARK organize request is ready to run.
func (s *Service) UrgentPending(ctx context.Context) (bool, error) {
	var found bool
	err := s.st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		_, ok, err := sqlitedb.QueryOne(ctx, q, `
			SELECT 1 FROM jobs j JOIN agent_organize_requests r ON r.segment_id=j.ref_id
			WHERE j.kind='segment' AND j.status='pending' AND j.not_before<=? LIMIT 1`, time.Now().Unix())
		found = ok
		return err
	})
	return found, err
}

func (s *Service) dayParentTx(ctx context.Context, q sqlitedb.Querier, seg SegmentMeta) (*int64, error) {
	row, ok, err := sqlitedb.QueryOne(ctx, q,
		"SELECT id FROM units WHERE key LIKE ? ORDER BY id DESC LIMIT 1",
		fmt.Sprintf("day:%s:%s:%s:%%", seg.Source, seg.Account, seg.Channel))
	if err != nil || !ok {
		return nil, err
	}
	v := row.Int("id")
	return &v, nil
}

func (s *Service) finishJob(ctx context.Context, jobID int64, status, errMsg string, delay int64) error {
	now := time.Now().Unix()
	return s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx,
			"UPDATE jobs SET status=?, last_error=?, attempts=attempts+1, not_before=?, updated_at=? WHERE id=?",
			status, nullableString(errMsg), now+delay, now, jobID)
		return err
	})
}

// JobRow represents one pending row from jobs.
type JobRow struct {
	ID        int64
	RefID     int64
	Attempts  int
	LastError string
}

// ProcessAIJob processes one segment job via provider, recording usage and updating status.
func (s *Service) ProcessAIJob(ctx context.Context, provider Provider, job JobRow) (map[string]any, error) {
	ai := s.aiConfig()
	limit := 150
	if v, ok := asFloat(ai["max_messages_per_call"]); ok && v > 0 {
		limit = int(v)
	}
	if job.Attempts > 0 && strings.Contains(job.LastError, "max_tokens") {
		shift := min(job.Attempts, 6)
		limit = max(20, limit/(1<<shift))
	}
	payload, allowed, seg, err := s.BuildPromptInput(ctx, job.RefID, limit)
	if err != nil {
		return nil, err
	}
	msgs, _ := payload["messages"].([]map[string]any)
	if len(msgs) == 0 {
		_ = s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
			_, e := q.ExecContext(ctx, "UPDATE segments SET ai_done=1 WHERE id=?", seg.ID)
			return e
		})
		_ = s.finishJob(ctx, job.ID, "done", "", 0)
		return map[string]any{"empty": true}, nil
	}
	shift := min(job.Attempts, 6)
	backoff := min(int64(3600), int64(60*(1<<shift)))

	reply, err := provider.Complete(ctx, payload, SystemPrompt, UnitSchema)
	if err != nil {
		if pe, ok := asProviderError(err); ok {
			if pe.Fatal {
				return nil, pe
			}
			stName := "failed"
			delay := int64(0)
			if pe.Retryable {
				stName = "pending"
				delay = backoff
			}
			_ = s.finishJob(ctx, job.ID, stName, truncRunes(pe.Msg, 200), delay)
			if pe.Retryable {
				return map[string]any{"retry": pe.Msg}, nil
			}
			return map[string]any{"failed": pe.Msg}, nil
		}
		return nil, err
	}
	cost, _ := RecordUsage(ctx, s.st, ai, reply.Usage)
	if reply.Stop == "max_tokens" && job.Attempts < 3 {
		_ = s.finishJob(ctx, job.ID, "pending", "max_tokens", 60)
		return map[string]any{"retry": "max_tokens", "cost": cost}, nil
	}
	if reply.Stop != "end" {
		_ = s.finishJob(ctx, job.ID, "failed", reply.Stop, 0)
		return map[string]any{"failed": reply.Stop, "cost": cost}, nil
	}
	parsed, err := ParseAIResult(reply.Text)
	if err != nil {
		_ = s.finishJob(ctx, job.ID, "pending", truncRunes("invalid JSON: "+err.Error(), 200), backoff)
		return map[string]any{"retry": "json", "cost": cost}, nil
	}
	var applied ApplyStats
	err = s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		dp, e := s.dayParentTx(ctx, q, seg)
		if e != nil {
			return e
		}
		applied, e = applyResultTx(ctx, q, parsed, ApplyOptions{
			Origin:            "ai",
			JobKey:            fmt.Sprintf("ai:seg%d", seg.ID),
			Location:          s.location(),
			AllowedMessageIDs: allowed,
			DefaultParent:     dp,
			BaseTags:          []string{sourceTag(seg.Source, seg.Account), "channel:" + seg.ChannelName},
			MeNames:           s.meNames(),
		})
		if e != nil {
			return e
		}
		if _, e = q.ExecContext(ctx, "UPDATE segments SET ai_done=1 WHERE id=?", seg.ID); e != nil {
			return e
		}
		_, e = q.ExecContext(ctx,
			"UPDATE jobs SET status='done', last_error=NULL, attempts=attempts+1, not_before=?, updated_at=? WHERE id=?",
			time.Now().Unix(), time.Now().Unix(), job.ID)
		return e
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"created": applied.Created,
		"updated": applied.Updated,
		"linked":  applied.Linked,
		"closed":  applied.Closed,
		"cost":    cost,
	}, nil
}

// Requeue enqueues already-closed unorganized segments from the last days.
func (s *Service) Requeue(ctx context.Context, days float64) (int, error) {
	if s.cfg == nil {
		return 0, nil
	}
	policies := s.cfg.GetStringSlice("ai.policies")
	minMsgs := int64(s.cfg.GetInt("ai.min_messages", 2))
	now := time.Now().Unix()
	since := now - int64(days*86400)
	queued := 0
	err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q,
			"SELECT id, policy, n FROM segments WHERE closed=1 AND ai_done=0 AND end_at>=?", since)
		if err != nil {
			return err
		}
		for _, r := range rows {
			pol := r.Str("policy")
			if slices.Contains(policies, pol) && (pol == "watch" || r.Int("n") >= minMsgs) {
				res, err := q.ExecContext(ctx, `
					INSERT INTO jobs(kind, ref_id, status, created_at, updated_at) VALUES('segment', ?, 'pending', ?, ?)
					ON CONFLICT(kind, ref_id) DO NOTHING`, r.Int("id"), now, now)
				if err != nil {
					return err
				}
				c, _ := res.RowsAffected()
				queued += int(c)
			}
		}
		return nil
	})
	return queued, err
}

// RunAIOrganizer runs pending AI segment jobs respecting budget and non-overlapping lock.
func (s *Service) RunAIOrganizer(ctx context.Context, provider Provider) (map[string]any, error) {
	if !s.aiMu.TryLock() {
		return map[string]any{"skipped": "organizer busy"}, nil
	}
	defer s.aiMu.Unlock()

	_, _ = s.QueueOwnerRequests(ctx)
	ai := s.aiConfig()
	enabled, _ := ai["enabled"].(bool)
	if !enabled {
		return map[string]any{"skipped": "ai disabled"}, nil
	}
	budget := 1.0
	if v, ok := asFloat(ai["daily_budget_usd"]); ok {
		budget = v
	}
	spent, err := SpentToday(ctx, s.st)
	if err != nil {
		return nil, err
	}
	if spent >= budget {
		return map[string]any{"skipped": "daily budget reached", "spent": spent}, nil
	}
	maxJobs := 20
	if v, ok := asFloat(ai["max_jobs_per_run"]); ok && v > 0 {
		maxJobs = int(v)
	}
	var jobs []JobRow
	if err := s.st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q, `
			SELECT id, ref_id, attempts, last_error FROM jobs
			WHERE kind='segment' AND status='pending' AND not_before<=?
			ORDER BY EXISTS(SELECT 1 FROM agent_organize_requests r WHERE r.segment_id=jobs.ref_id) DESC, id
			LIMIT ?`, time.Now().Unix(), maxJobs)
		if err != nil {
			return err
		}
		for _, r := range rows {
			jobs = append(jobs, JobRow{
				ID:        r.Int("id"),
				RefID:     r.Int("ref_id"),
				Attempts:  int(r.Int("attempts")),
				LastError: r.Str("last_error"),
			})
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if len(jobs) == 0 {
		return map[string]any{"jobs": 0}, nil
	}
	if provider == nil {
		provider, err = NewProvider(ai)
		if err != nil {
			return map[string]any{"error": err.Error()}, nil
		}
	}
	out := map[string]any{"jobs": 0, "created": 0, "updated": 0, "closed": 0, "retry": 0, "failed": 0, "cost": 0.0}
	totalCost := 0.0
	for _, job := range jobs {
		spent, _ = SpentToday(ctx, s.st)
		if spent >= budget {
			out["stopped"] = "budget"
			break
		}
		r, err := s.ProcessAIJob(ctx, provider, job)
		if err != nil {
			out["error"] = err.Error()
			break
		}
		out["jobs"] = out["jobs"].(int) + 1
		for _, k := range []string{"created", "updated", "closed"} {
			if n, ok := r[k].(int); ok {
				out[k] = out[k].(int) + n
			}
		}
		if _, ok := r["retry"]; ok {
			out["retry"] = out["retry"].(int) + 1
		}
		if _, ok := r["failed"]; ok {
			out["failed"] = out["failed"].(int) + 1
		}
		if c, ok := r["cost"].(float64); ok {
			totalCost += c
		}
	}
	out["cost"] = totalCost
	return out, nil
}
