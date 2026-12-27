// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package sync

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"infohub/go/internal/config"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

// AllMentions lists group-wide mention markers treated as targeting the owner.
var AllMentions = []string{
	"@所有人", "@全体成员", "@everyone", "@all", "@All", "@ALL", "@频道成员", "@channel",
}

var (
	reNotATask = regexp.MustCompile(`(?i)(我|你|他|她|不|还|没|都|也|很|真|只|谁|个|中|上)\s*记得|记不得|记得[很好挺太超不是]|已(经)?(提交|完成|结束|审批|发|交)|审批进展|谢谢|感谢`)
	reAsk      = regexp.MustCompile(`(?i)(^|[。！!？?；;，,\n\s])(请|麻烦|务必|必须|记得|别忘|不要忘|帮我|帮忙|需要你|大家)`)
	reAt       = regexp.MustCompile(`@\S+\s?`)
	reTrivial  = regexp.MustCompile(`(?i)^[\s。.!！?？~、,，]*(ok|okk|好|好的|好滴|收到|可以|对|对的|是的|嗯+|哈+|行|没有|不是|谢谢|感谢|\d{1,2}[:：点]?\d{0,2}[?？]?|👍|[\x{1F000}-\x{1FAFF}\x{2600}-\x{27BF}]+)[\s。.!！?？~、,，]*$`)

	obligationWords = []string{
		"截止", "ddl", "deadline", "due", "请于", "务必", "交给", "提交", "作业", "报名", "填写", "上交", "交表",
	}
	trivialKinds = map[string]bool{
		"sticker": true, "system": true, "image": true, "voice": true, "video": true,
	}
)

// Item holds message fields classified by Layer 1 triage rules.
type Item struct {
	Source      string
	Account     string
	Channel     string
	ChannelName string
	IsGroup     bool
	Sender      string
	SenderName  string
	Kind        string
	Text        string
	Flags       map[string]any
	Policy      string
	MentionsMe  bool
	FromMe      bool
	Priority    string
	Labels      []string
	Rule        string
}

// MentionsAll reports whether text contains a group-wide @-mention.
func MentionsAll(text string) bool {
	for _, tok := range AllMentions {
		if strings.Contains(text, tok) {
			return true
		}
	}
	return false
}

// MentionsMe reports whether text mentions everyone or any name in names.
func MentionsMe(text string, names []string) bool {
	if MentionsAll(text) {
		return true
	}
	for _, n := range names {
		if n != "" && strings.Contains(text, "@"+n) {
			return true
		}
	}
	return false
}

// Trivial reports whether text is too short or a bare acknowledgement/emoji.
func Trivial(text string) bool {
	trimmed := strings.TrimSpace(text)
	return runeLen(trimmed) < 6 || reTrivial.MatchString(trimmed)
}

// TrivialMessage reports whether a message kind or text should not alert on its own.
func TrivialMessage(kind, text string) bool {
	if trivialKinds[kind] {
		return true
	}
	return Trivial(text)
}

// Actionable reports whether text states an obligation paired with a date or an
// instruction directed at the reader, excluding recollections and done-notices.
func Actionable(text string, hasDate, hasTime bool) bool {
	_ = hasTime
	body := reAt.ReplaceAllString(text, "")
	if reNotATask.MatchString(body) {
		return false
	}
	low := strings.ToLower(body)
	hasObligation := false
	for _, kw := range obligationWords {
		if strings.Contains(low, kw) {
			hasObligation = true
			break
		}
	}
	return hasObligation && (hasDate || reAsk.MatchString(body))
}

func itemActionable(it *Item) bool {
	hasDate := false
	hasTime := false
	if it.Flags != nil {
		switch v := it.Flags["date"].(type) {
		case int64:
			hasDate = v != 0
		case float64:
			hasDate = v != 0
		case int:
			hasDate = v != 0
		case bool:
			hasDate = v
		}
		if b, ok := it.Flags["has_time"].(bool); ok {
			hasTime = b
		}
	}
	return Actionable(it.Text, hasDate, hasTime)
}

func matchesTriageRule(when map[string]any, it *Item) bool {
	lowText := strings.ToLower(it.Text)
	for key, want := range when {
		switch key {
		case "source":
			if !slices.Contains(asStringSlice(want), it.Source) {
				return false
			}
		case "channels":
			if !slices.Contains(asStringSlice(want), it.Channel) {
				return false
			}
		case "channel_names":
			matched := false
			for _, pat := range asStringSlice(want) {
				if fnmatch(pat, it.ChannelName) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		case "people":
			ppl := asStringSlice(want)
			if !slices.Contains(ppl, it.Sender) && !slices.Contains(ppl, it.SenderName) {
				return false
			}
		case "keywords":
			matched := false
			for _, kw := range asStringSlice(want) {
				if strings.Contains(lowText, strings.ToLower(kw)) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		case "mentions_me":
			if it.MentionsMe != asBool(want) {
				return false
			}
		case "policy":
			if !slices.Contains(asStringSlice(want), it.Policy) {
				return false
			}
		case "is_group":
			if it.IsGroup != asBool(want) {
				return false
			}
		case "actionable":
			if itemActionable(it) != asBool(want) {
				return false
			}
		}
	}
	return true
}

// Classify sets Priority (P0-P3), Labels, and Rule on it (whose Policy is already set).
func Classify(it *Item, cfg *config.Config, overrides map[string]map[store.OverrideKey]bool) {
	best := "P3"
	if it.Policy == "watch" {
		best = "P2"
	}
	var labels []string
	var names []string

	var watchedPeople []string
	var rules []map[string]any
	if cfg != nil {
		watchedPeople = cfg.GetStringSlice("sources." + it.Source + ".watch.people")
		if rawRules, ok := cfg.Get("rules"); ok {
			if list, ok := rawRules.([]any); ok {
				for _, r := range list {
					if m, ok := r.(map[string]any); ok {
						rules = append(rules, m)
					}
				}
			}
		}
	}
	senderKey := store.OverrideKey{Source: it.Source, Value: it.Sender}
	senderNameKey := store.OverrideKey{Source: it.Source, Value: it.SenderName}
	watchedOverride := overrides != nil &&
		(overrides["watch"][senderKey] || overrides["watch"][senderNameKey] ||
			overrides["watch_person"][senderKey] || overrides["watch_person"][senderNameKey])

	if slices.Contains(watchedPeople, it.Sender) || slices.Contains(watchedPeople, it.SenderName) || watchedOverride {
		it.Policy = "watch"
		best = "P1"
		names = append(names, "watch-person")
	}
	if it.MentionsMe {
		best = minPri(best, "P1")
		labels = append(labels, "mention")
		names = append(names, "mention")
	}
	for _, rule := range rules {
		when, _ := rule["when"].(map[string]any)
		if matchesTriageRule(when, it) {
			name := asString(rule["name"])
			if name == "" {
				name = "rule"
			}
			names = append(names, name)
			if pri := asString(rule["priority"]); pri != "" {
				best = minPri(best, pri)
			}
			labels = append(labels, asStringSlice(rule["extract"])...)
			labels = append(labels, asStringSlice(rule["labels"])...)
			if asBool(rule["summarize_only"]) {
				best = maxPri(best, "P2")
			}
		}
	}
	if overrides != nil && overrides["vip"][senderKey] && !TrivialMessage(it.Kind, it.Text) {
		best = minPri(best, "P1")
		names = append(names, "vip")
	}
	if it.Policy == "digest" {
		best = maxPri(best, "P2")
	}
	if it.FromMe {
		best = "P3"
	}

	sort.Strings(labels)
	labels = slices.Compact(labels)
	it.Priority = best
	it.Labels = labels
	it.Rule = strings.Join(names, ",")
}

func minPri(a, b string) string {
	if a == "" {
		return b
	}
	if b < a {
		return b
	}
	return a
}

func maxPri(a, b string) string {
	if a == "" {
		return b
	}
	if b > a {
		return b
	}
	return a
}

// ReclassifyRecent recomputes priority and rule on messages from the last days window.
func ReclassifyRecent(ctx context.Context, cfg *config.Config, st *store.Store, days float64) (checked, reclassified int, err error) {
	if days <= 0 {
		days = 14
	}
	since := time.Now().Unix() - int64(days*86400)
	overrides, err := st.Overrides(ctx)
	if err != nil {
		return 0, 0, err
	}
	var rows []sqlitedb.Row
	if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		var qerr error
		rows, qerr = sqlitedb.Query(ctx, q, `
SELECT id, source, account, channel, channel_name, is_group, sender, sender_name,
       kind, text, flags, policy, mentions_me, from_me, priority
FROM messages WHERE sent_at >= ?`, since)
		return qerr
	}); err != nil {
		return 0, 0, err
	}
	type update struct {
		id       int64
		priority string
		rule     string
	}
	var updates []update
	for _, r := range rows {
		var fl map[string]any
		if raw := r.Str("flags"); raw != "" {
			_ = json.Unmarshal([]byte(raw), &fl)
		}
		it := Item{
			Source:      r.Str("source"),
			Account:     r.Str("account"),
			Channel:     r.Str("channel"),
			ChannelName: r.Str("channel_name"),
			IsGroup:     r.Bool("is_group"),
			Sender:      r.Str("sender"),
			SenderName:  r.Str("sender_name"),
			Kind:        r.Str("kind"),
			Text:        r.Str("text"),
			Flags:       fl,
			Policy:      r.Str("policy"),
			MentionsMe:  r.Bool("mentions_me"),
			FromMe:      r.Bool("from_me"),
		}
		Classify(&it, cfg, overrides)
		if it.Priority != r.Str("priority") {
			updates = append(updates, update{id: r.Int("id"), priority: it.Priority, rule: it.Rule})
		}
	}
	if len(updates) > 0 {
		if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
			stmt, err := q.PrepareContext(ctx, "UPDATE messages SET priority=?, rule=? WHERE id=?")
			if err != nil {
				return err
			}
			defer stmt.Close()
			for _, u := range updates {
				var ruleVal any
				if u.rule != "" {
					ruleVal = u.rule
				}
				if _, err := stmt.ExecContext(ctx, u.priority, ruleVal, u.id); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return len(rows), 0, err
		}
	}
	return len(rows), len(updates), nil
}
