// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package organize

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"infohub/go/internal/sqlitedb"
)

// Shared task/obligation signals (matching infohub/sync/triage.py).
var (
	NotATaskRE = regexp.MustCompile(`(?i)(我|你|他|她|不|还|没|都|也|很|真|只|谁|个|中|上)\s*记得|记不得|记得[很好挺太超不是]|已(经)?(提交|完成|结束|审批|发|交)|审批进展|谢谢|感谢`)
	AskRE      = regexp.MustCompile(`(?i)(^|[。！!？?；;，,\n\s])(请|麻烦|务必|必须|记得|别忘|不要忘|帮我|帮忙|需要你|大家)`)
	atPrefixRE = regexp.MustCompile(`@\S+\s?`)
	trivialRE  = regexp.MustCompile(`(?i)^[\s。.!！?？~、,，]*(ok|okk|好|好的|好滴|收到|可以|对|对的|是的|嗯+|哈+|行|没有|不是|谢谢|感谢|\d{1,2}[:：点]?\d{0,2}[?？]?|👍|[\x{1F000}-\x{1FAFF}\x{2600}-\x{27BF}]+)[\s。.!！?？~、,，]*$`)
)

// ObligationWords trigger deterministic todo extraction when paired with a date or AskRE.
var ObligationWords = []string{
	"截止", "ddl", "deadline", "due", "请于", "务必", "交给", "提交", "作业", "报名", "填写", "上交", "交表",
}

// AllMentions matches group-wide @all announcements.
var AllMentions = []string{
	"@所有人", "@全体成员", "@everyone", "@all", "@All", "@ALL", "@频道成员", "@channel",
}

// MentionsAll reports whether text contains a group-wide @all token.
func MentionsAll(text string) bool {
	for _, tok := range AllMentions {
		if strings.Contains(text, tok) {
			return true
		}
	}
	return false
}

// MentionsMe reports whether text mentions @all or any name in myNames.
func MentionsMe(text string, myNames []string) bool {
	if MentionsAll(text) {
		return true
	}
	for _, n := range myNames {
		if n != "" && strings.Contains(text, "@"+n) {
			return true
		}
	}
	return false
}

// IsTrivial reports whether a message is a sticker, system line, media placeholder,
// or short acknowledgement that should never trigger an alert.
func IsTrivial(kind, text string) bool {
	switch kind {
	case "sticker", "system", "image", "voice", "video":
		return true
	}
	t := strings.TrimSpace(text)
	return utf8.RuneCountInString(t) < 6 || trivialRE.MatchString(t)
}

// IsActionable reports whether text+flagsJSON states an obligation plus a date or ask.
func IsActionable(text, flagsJSON string) bool {
	body := text
	if strings.ContainsRune(text, '@') {
		body = atPrefixRE.ReplaceAllString(text, "")
	}
	low := strings.ToLower(body)
	hasObl := false
	for _, w := range ObligationWords {
		if strings.Contains(low, w) {
			hasObl = true
			break
		}
	}
	if !hasObl {
		return false
	}
	if NotATaskRE.MatchString(body) {
		return false
	}
	hasDate := false
	if flagsJSON != "" && flagsJSON != "{}" {
		var flags map[string]any
		if json.Unmarshal([]byte(flagsJSON), &flags) == nil && flags != nil {
			hasDate = flags["date"] != nil && flags["date"] != float64(0) && flags["date"] != ""
		}
	}
	return hasDate || AskRE.MatchString(body)
}

// MsgRow is one Layer-1 message evaluated by RuleOrganizer.
type MsgRow struct {
	ID          int64
	Source      string
	Account     string
	Channel     string
	ChannelName string
	IsGroup     bool
	Sender      string
	SenderName  string
	SentAt      int64
	Kind        string
	Text        string
	Flags       string
	Policy      string
	Priority    string
	MentionsMe  bool
	FromMe      bool
}

// RuleDetection is one deterministic unit candidate extracted from a message.
type RuleDetection struct {
	Kind     string
	DueAt    *int64
	StartAt  *int64
	Deadline bool
}

// RuleConfig holds organize.* keyword settings.
type RuleConfig struct {
	TodoKeywords        []string
	EventKeywords       []string
	AnnouncementMarkers []string
}

// RuleStats summarizes one RunRuleOrganizer execution.
type RuleStats struct {
	Skipped       bool `json:"skipped,omitempty"`
	Messages      int  `json:"messages"`
	Units         int  `json:"units"`
	CalendarUnits int  `json:"calendar_units"`
	QueuedForAI   int  `json:"queued_for_ai"`
}

// MatchesRule evaluates a YAML `when:` predicate against m.
func MatchesRule(when map[string]any, m MsgRow) bool {
	lowText := strings.ToLower(m.Text)
	for key, want := range when {
		switch key {
		case "source":
			if !matchStrOrList(want, m.Source) {
				return false
			}
		case "channels":
			if !slices.Contains(toStrList(want), m.Channel) {
				return false
			}
		case "channel_names":
			matched := false
			for _, pat := range toStrList(want) {
				if ok, _ := path.Match(pat, m.ChannelName); ok {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		case "people":
			list := toStrList(want)
			if !slices.Contains(list, m.Sender) && !slices.Contains(list, m.SenderName) {
				return false
			}
		case "keywords":
			matched := false
			for _, k := range toStrList(want) {
				if strings.Contains(lowText, strings.ToLower(k)) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		case "mentions_me":
			if b, ok := want.(bool); ok && m.MentionsMe != b {
				return false
			}
		case "policy":
			if !matchStrOrList(want, m.Policy) {
				return false
			}
		case "is_group":
			if b, ok := want.(bool); ok && m.IsGroup != b {
				return false
			}
		case "actionable":
			if b, ok := want.(bool); ok && IsActionable(m.Text, m.Flags) != b {
				return false
			}
		}
	}
	return true
}

// Detect extracts deterministic unit detections from a single message.
func Detect(m MsgRow, rc RuleConfig) []RuleDetection {
	switch m.Kind {
	case "sticker", "system", "image", "voice", "video":
		return nil
	}
	if utf8.RuneCountInString(m.Text) < 4 || m.FromMe {
		return nil
	}
	flags := parseFlags(m.Flags)
	var datePtr *int64
	if ts, ok := flagInt64(flags["date"]); ok && ts > 0 {
		datePtr = &ts
	}
	hasLink, _ := flags["has_link"].(bool)
	isQuestion, _ := flags["question"].(bool)

	low := strings.ToLower(m.Text)
	body := atPrefixRE.ReplaceAllString(m.Text, "")
	hasAny := func(kws []string) bool {
		for _, k := range kws {
			if k != "" && strings.Contains(low, strings.ToLower(k)) {
				return true
			}
		}
		return false
	}

	var out []RuleDetection
	if !NotATaskRE.MatchString(body) {
		oblCore := hasAny(ObligationWords)
		oblCfg := oblCore || hasAny(rc.TodoKeywords)
		asked := AskRE.MatchString(body)
		if (oblCore && (datePtr != nil || asked)) || (oblCfg && datePtr != nil && asked) {
			out = append(out, RuleDetection{Kind: "todo", DueAt: datePtr, Deadline: datePtr != nil})
		}
	}
	if hasAny(rc.EventKeywords) && datePtr != nil && !NotATaskRE.MatchString(body) {
		out = append(out, RuleDetection{Kind: "event", StartAt: datePtr})
	}
	if m.IsGroup && utf8.RuneCountInString(m.Text) >= 15 {
		for _, marker := range rc.AnnouncementMarkers {
			if marker != "" && strings.Contains(m.Text, marker) {
				out = append(out, RuleDetection{Kind: "announcement"})
				break
			}
		}
	}
	if hasLink && m.Policy == "watch" {
		out = append(out, RuleDetection{Kind: "resource"})
	}
	if m.MentionsMe && isQuestion {
		out = append(out, RuleDetection{Kind: "question"})
	}
	return out
}

func ruleTitle(text string, maxRunes int) string {
	t := strings.Join(strings.Fields(atPrefixRE.ReplaceAllString(text, "")), " ")
	runes := []rune(t)
	if len(runes) <= maxRunes {
		return t
	}
	return string(runes[:maxRunes-1]) + "…"
}

func sourceTag(source, account string) string {
	if account != "" {
		return "source:" + source + ":" + account
	}
	return "source:" + source
}

func (s *Service) aiCovers(policy string) bool {
	if s.cfg == nil || !s.cfg.GetBool("ai.enabled", false) {
		return false
	}
	return slices.Contains(s.cfg.GetStringSlice("ai.policies"), policy)
}

func (s *Service) ruleConfig() RuleConfig {
	if s.cfg == nil {
		return RuleConfig{}
	}
	return RuleConfig{
		TodoKeywords:        s.cfg.GetStringSlice("organize.todo_keywords"),
		EventKeywords:       s.cfg.GetStringSlice("organize.event_keywords"),
		AnnouncementMarkers: s.cfg.GetStringSlice("organize.announcement_markers"),
	}
}

// RunRuleOrganizer executes deterministic message organization, calendar import,
// and closed segment queuing.
func (s *Service) RunRuleOrganizer(ctx context.Context) (RuleStats, error) {
	if s.cfg != nil && !s.cfg.GetBool("organize.rule_organizer", true) {
		return RuleStats{Skipped: true}, nil
	}
	out, err := s.OrganizeMessages(ctx)
	if err != nil {
		return out, err
	}
	calN, err := s.OrganizeCalendar(ctx)
	if err != nil {
		return out, err
	}
	out.CalendarUnits = calN
	qN, err := s.QueueSegments(ctx)
	if err != nil {
		return out, err
	}
	out.QueuedForAI = qN
	return out, nil
}

// OrganizeMessages turns new non-ignored messages into deterministic Layer-2 units.
func (s *Service) OrganizeMessages(ctx context.Context) (RuleStats, error) {
	var stats RuleStats
	last, _, err := s.st.Cursor(ctx, "organize:rule:msg")
	if err != nil {
		return stats, err
	}
	rc := s.ruleConfig()
	loc := s.location()
	meNames := s.meNames()
	ruleKindsAI := []string{"todo", "event"}
	if s.cfg != nil {
		if rk := s.cfg.GetStringSlice("organize.rule_kinds_when_ai"); len(rk) > 0 {
			ruleKindsAI = rk
		}
	}
	var tagRules []map[string]any
	if s.cfg != nil {
		if raw, ok := s.cfg.Get("organize.tag_rules"); ok {
			if list, ok := raw.([]any); ok {
				for _, it := range list {
					if m, ok := it.(map[string]any); ok {
						tagRules = append(tagRules, m)
					}
				}
			}
		}
	}

	var msgs []MsgRow
	if err := s.st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q, `
			SELECT id, source, account, channel, channel_name, is_group, sender, sender_name,
			       sent_at, kind, text, flags, policy, priority, mentions_me, from_me
			FROM messages WHERE id > ? AND policy != 'ignore' ORDER BY id LIMIT 20000`, last)
		if err != nil {
			return err
		}
		msgs = make([]MsgRow, 0, len(rows))
		for _, r := range rows {
			msgs = append(msgs, MsgRow{
				ID:          r.Int("id"),
				Source:      r.Str("source"),
				Account:     r.Str("account"),
				Channel:     r.Str("channel"),
				ChannelName: r.Str("channel_name"),
				IsGroup:     r.Bool("is_group"),
				Sender:      r.Str("sender"),
				SenderName:  r.Str("sender_name"),
				SentAt:      r.Int("sent_at"),
				Kind:        r.Str("kind"),
				Text:        r.Str("text"),
				Flags:       r.Str("flags"),
				Policy:      r.Str("policy"),
				Priority:    r.Str("priority"),
				MentionsMe:  r.Bool("mentions_me"),
				FromMe:      r.Bool("from_me"),
			})
		}
		return nil
	}); err != nil {
		return stats, err
	}
	stats.Messages = len(msgs)
	if len(msgs) == 0 {
		return stats, nil
	}

	err = s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		for _, m := range msgs {
			last = m.ID
			found := Detect(m, rc)
			var extraTags []string
			forced := ""
			for _, tr := range tagRules {
				when, _ := tr["when"].(map[string]any)
				if MatchesRule(when, m) {
					extraTags = append(extraTags, toStrList(tr["tags"])...)
					if forced == "" {
						forced, _ = tr["create"].(string)
					}
				}
			}
			if forced != "" && !hasDetectionKind(found, forced) {
				flags := parseFlags(m.Flags)
				var dp *int64
				if ts, ok := flagInt64(flags["date"]); ok && ts > 0 {
					dp = &ts
				}
				found = append(found, RuleDetection{Kind: forced, DueAt: dp})
			}
			if s.aiCovers(m.Policy) {
				var keep []RuleDetection
				for _, d := range found {
					if slices.Contains(ruleKindsAI, d.Kind) {
						keep = append(keep, d)
					}
				}
				found = keep
			}
			if len(found) == 0 {
				continue
			}

			day := time.Unix(m.SentAt, 0).In(loc).Format("2006-01-02")
			dayKey := fmt.Sprintf("day:%s:%s:%s:%s", m.Source, m.Account, m.Channel, day)
			parentID, err := UpsertUnitTx(ctx, q, UpsertUnitInput{
				Key:        dayKey,
				Kind:       "digest",
				Title:      fmt.Sprintf("%s · %s", m.ChannelName, day),
				Origin:     "rule",
				ActivityAt: m.SentAt,
			})
			if err != nil {
				return err
			}
			if err := AddTagsTx(ctx, q, parentID, []string{
				"type:digest", sourceTag(m.Source, m.Account), "channel:" + m.ChannelName,
			}); err != nil {
				return err
			}

			for _, d := range found {
				var pri *string
				if m.Priority != "" {
					p := m.Priority
					pri = &p
				}
				var due, start *int64
				if d.Kind == "todo" {
					due = d.DueAt
				}
				if d.Kind == "event" {
					start = d.StartAt
				}
				uid, err := UpsertUnitTx(ctx, q, UpsertUnitInput{
					Key:        fmt.Sprintf("rule:%s:%d", d.Kind, m.ID),
					Kind:       d.Kind,
					Title:      ruleTitle(m.Text, 80),
					Priority:   pri,
					DueAt:      due,
					StartAt:    start,
					Origin:     "rule",
					ActivityAt: m.SentAt,
					ForMe:      m.MentionsMe || m.FromMe || !m.IsGroup,
				})
				if err != nil {
					return err
				}
				tags := []string{"type:" + d.Kind, sourceTag(m.Source, m.Account), "channel:" + m.ChannelName}
				tags = append(tags, extraTags...)
				if m.SenderName != "" {
					tags = append(tags, "person:"+m.SenderName)
				}
				if d.Deadline {
					tags = append(tags, "type:deadline")
				}
				if err := AddTagsTx(ctx, q, uid, tags); err != nil {
					return err
				}
				if err := AttachTx(ctx, q, uid, []int64{m.ID}); err != nil {
					return err
				}
				if _, err := LinkTx(ctx, q, parentID, uid, "part_of"); err != nil {
					return err
				}
				if _, err := MarkForMeTx(ctx, q, uid, meNames); err != nil {
					return err
				}
				stats.Units++
			}
		}
		_, err := q.ExecContext(ctx,
			`INSERT INTO cursors(source, value, updated_at) VALUES('organize:rule:msg', ?, ?)
			 ON CONFLICT(source) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
			last, time.Now().Unix())
		return err
	})
	return stats, err
}

// OrganizeCalendar syncs Layer-1 calendar events into Layer-2 event units.
func (s *Service) OrganizeCalendar(ctx context.Context) (int, error) {
	var count int
	err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q, "SELECT source, account, item_key, title, start_at, end_at FROM events")
		if err != nil {
			return err
		}
		for _, r := range rows {
			var start, end *int64
			if !r.IsNull("start_at") {
				start = intPtr(r.Int("start_at"))
			}
			if !r.IsNull("end_at") {
				end = intPtr(r.Int("end_at"))
			}
			uid, err := UpsertUnitTx(ctx, q, UpsertUnitInput{
				Key:        fmt.Sprintf("cal:%s:%s:%s", r.Str("source"), r.Str("account"), r.Str("item_key")),
				Kind:       "event",
				Title:      r.Str("title"),
				StartAt:    start,
				EndAt:      end,
				Origin:     "sync",
				ActivityAt: r.Int("start_at"),
			})
			if err != nil {
				return err
			}
			if err := AddTagsTx(ctx, q, uid, []string{"type:event", "type:calendar", sourceTag(r.Str("source"), r.Str("account"))}); err != nil {
				return err
			}
			count++
		}
		return nil
	})
	return count, err
}

// QueueSegments enqueues closed unorganized segments permitted by ai.policies.
func (s *Service) QueueSegments(ctx context.Context) (int, error) {
	aiEnabled := false
	queueForAgents := false
	var policies []string
	minMessages := int64(2)
	if s.cfg != nil {
		aiEnabled = s.cfg.GetBool("ai.enabled", false)
		queueForAgents = s.cfg.GetBool("ai.queue_for_agents", false)
		policies = s.cfg.GetStringSlice("ai.policies")
		minMessages = int64(s.cfg.GetInt("ai.min_messages", 2))
	}
	now := time.Now().Unix()
	queued := 0
	err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q, "SELECT id, policy, n FROM segments WHERE closed=1 AND ai_done=0")
		if err != nil {
			return err
		}
		for _, r := range rows {
			id := r.Int("id")
			pol := r.Str("policy")
			n := r.Int("n")
			if (aiEnabled || queueForAgents) && slices.Contains(policies, pol) && (pol == "watch" || n >= minMessages) {
				res, err := q.ExecContext(ctx, `
					INSERT INTO jobs(kind, ref_id, status, created_at, updated_at) VALUES('segment', ?, 'pending', ?, ?)
					ON CONFLICT(kind, ref_id) DO UPDATE SET
					  status=CASE WHEN jobs.status IN ('done','failed') THEN 'pending' ELSE jobs.status END,
					  updated_at=excluded.updated_at`, id, now, now)
				if err != nil {
					return err
				}
				c, _ := res.RowsAffected()
				queued += int(c)
			}
			if _, err := q.ExecContext(ctx, "UPDATE segments SET rule_done=1 WHERE id=?", id); err != nil {
				return err
			}
		}
		return nil
	})
	return queued, err
}

func hasDetectionKind(list []RuleDetection, kind string) bool {
	for _, d := range list {
		if d.Kind == kind {
			return true
		}
	}
	return false
}

func parseFlags(raw string) map[string]any {
	if raw == "" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil
	}
	return m
}

func flagInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), true
	case int64:
		return x, true
	case int:
		return int64(x), true
	}
	return 0, false
}

func matchStrOrList(want any, val string) bool {
	if s, ok := want.(string); ok {
		return s == val
	}
	return slices.Contains(toStrList(want), val)
}

func toStrList(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s, ok := it.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		return []string{x}
	}
	return nil
}
