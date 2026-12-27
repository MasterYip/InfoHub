// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package organize

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"infohub/go/internal/sqlitedb"
)

// PolishKinds lists unit kinds eligible for title/summary polishing.
var PolishKinds = []string{"todo", "event", "announcement", "question", "resource", "decision", "note"}

// PolishSystemPrompt instructs the provider to rewrite raw rule-made titles.
const PolishSystemPrompt = `You rewrite chat-derived cards for a personal information dashboard.

For each item you get: id, kind, the raw chat text, and the chat name.
Return a short title and a one-line summary, in the same language as the text.

title: the main idea only, at most 20 characters for Chinese or 8 words for English.
  Drop greetings, emoji, filler, names of senders and "@" mentions. No trailing punctuation.
  Examples: "这一批今晚截止" / "周三组会改到下午" / "Submit scholarship form".
summary: one short sentence with who/what/when if the text says so; "" when the title says it all.
kind: correct the kind when the guess is wrong. A "todo" must be something the reader is
  actually asked or expected to do, and an "event" something they could attend, both still open.
  Ordinary conversation, opinions, someone recalling something, a status update, an advert or an
  automated notification is a "note" (or "resource" for a shared link, "question" for a question).

Never invent facts that are not in the text. Keep every id you were given.
Reply with one JSON object: {"items": [{"id": <int>, "title": "...", "summary": "...", "kind": "..."}]}`

// PolishSchema is the JSON Schema for polish batch responses.
var PolishSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"items": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":      map[string]any{"type": "integer"},
					"title":   map[string]any{"type": "string"},
					"summary": map[string]any{"type": "string"},
					"kind":    map[string]any{"type": "string", "enum": PolishKinds},
				},
				"required":             []string{"id", "title", "summary", "kind"},
				"additionalProperties": false,
			},
		},
	},
	"required":             []string{"items"},
	"additionalProperties": false,
}

// PendingPolishItem describes one unpolished rule-made unit.
type PendingPolishItem struct {
	ID          int64
	Kind        string
	Title       string
	ChannelName string
}

// PendingPolish lists unpolished rule-made units within configured ai.polish_policies.
func (s *Service) PendingPolish(ctx context.Context, limit int) ([]PendingPolishItem, error) {
	if limit <= 0 {
		limit = 25
	}
	var policies []string
	if s.cfg != nil {
		policies = s.cfg.GetStringSlice("ai.polish_policies")
	}
	if len(policies) == 0 {
		policies = []string{"watch", "store"}
	}
	var out []PendingPolishItem
	err := s.st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		args := make([]any, 0, len(PolishKinds)+len(policies)+1)
		args = append(args, sqlitedb.Args(PolishKinds)...)
		args = append(args, sqlitedb.Args(policies)...)
		args = append(args, limit)
		rows, err := sqlitedb.Query(ctx, q, `
			SELECT DISTINCT u.id, u.kind, u.title, m.channel_name
			FROM units u
			JOIN unit_messages um ON um.unit_id=u.id
			JOIN messages m ON m.id=um.message_id
			WHERE u.origin='rule' AND u.polished=0
			  AND u.kind IN (`+sqlitedb.Marks(len(PolishKinds))+`)
			  AND m.policy IN (`+sqlitedb.Marks(len(policies))+`)
			ORDER BY u.last_activity_at DESC LIMIT ?`, args...)
		if err != nil {
			return err
		}
		out = make([]PendingPolishItem, 0, len(rows))
		for _, r := range rows {
			out = append(out, PendingPolishItem{
				ID:          r.Int("id"),
				Kind:        r.Str("kind"),
				Title:       r.Str("title"),
				ChannelName: r.Str("channel_name"),
			})
		}
		return nil
	})
	return out, err
}

// RunPolish rewrites a batch of unpolished rule-made unit titles using provider.
func (s *Service) RunPolish(ctx context.Context, provider Provider) (map[string]any, error) {
	ai := s.aiConfig()
	enabled, _ := ai["enabled"].(bool)
	polishOn := true
	if s.cfg != nil {
		polishOn = s.cfg.GetBool("organize.polish", true)
	}
	if !enabled || !polishOn {
		return map[string]any{"skipped": "polish off"}, nil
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
		return map[string]any{"skipped": "daily budget reached"}, nil
	}
	batch := 25
	if v, ok := asFloat(ai["polish_batch"]); ok && v > 0 {
		batch = int(v)
	}
	items, err := s.PendingPolish(ctx, batch)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return map[string]any{"polished": 0}, nil
	}
	if provider == nil {
		provider, err = NewProvider(ai)
		if err != nil {
			return map[string]any{"error": err.Error()}, nil
		}
	}
	payloadItems := make([]map[string]any, 0, len(items))
	known := make(map[int64]bool, len(items))
	knownIDs := make([]int64, 0, len(items))
	for _, it := range items {
		known[it.ID] = true
		knownIDs = append(knownIDs, it.ID)
		payloadItems = append(payloadItems, map[string]any{
			"id":   it.ID,
			"kind": it.Kind,
			"chat": it.ChannelName,
			"text": truncRunes(it.Title, 400),
		})
	}
	reply, err := provider.Complete(ctx, map[string]any{"items": payloadItems}, PolishSystemPrompt, PolishSchema)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	cost, _ := RecordUsage(ctx, s.st, ai, reply.Usage)
	if reply.Stop != "end" {
		return map[string]any{"error": reply.Stop, "cost": cost}, nil
	}
	var parsed struct {
		Items []struct {
			ID      int64  `json:"id"`
			Title   string `json:"title"`
			Summary string `json:"summary"`
			Kind    string `json:"kind"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(reply.Text), &parsed); err != nil {
		return map[string]any{"error": "invalid JSON", "cost": cost}, nil
	}
	done := 0
	err = s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		for _, r := range parsed.Items {
			title := strings.TrimSpace(r.Title)
			if !known[r.ID] || title == "" {
				continue
			}
			var kindVal any
			validKind := slices.Contains(PolishKinds, r.Kind)
			if validKind {
				kindVal = r.Kind
			}
			summary := truncRunes(strings.TrimSpace(r.Summary), 400)
			if _, err := q.ExecContext(ctx, `
				UPDATE units SET
				  title=?,
				  summary=coalesce(nullif(?, ''), summary),
				  kind=coalesce(?, kind),
				  polished=1
				WHERE id=?`, truncRunes(title, 120), summary, kindVal, r.ID); err != nil {
				return err
			}
			if validKind && r.Kind != "todo" && r.Kind != "event" {
				if _, err := q.ExecContext(ctx,
					"DELETE FROM unit_tags WHERE unit_id=? AND tag IN ('type:todo','type:event','type:deadline')", r.ID); err != nil {
					return err
				}
				if _, err := q.ExecContext(ctx,
					"INSERT OR IGNORE INTO unit_tags(unit_id, tag) VALUES(?, ?)", r.ID, "type:"+r.Kind); err != nil {
					return err
				}
			}
			done++
		}
		_, err := q.ExecContext(ctx,
			"UPDATE units SET polished=1 WHERE id IN ("+sqlitedb.Marks(len(knownIDs))+")", sqlitedb.Args(knownIDs)...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"polished": done, "of": len(items), "cost": cost}, nil
}
