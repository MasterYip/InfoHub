// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package sync implements Layer 1 channel policy, triage, preprocessing, source
// adapters (Lark CLI and optional registered source sidecars), and the poll runner.
package sync

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"infohub/go/internal/config"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

var validPolicies = map[string]bool{
	"watch":  true,
	"store":  true,
	"digest": true,
	"ignore": true,
}

// IsValidPolicy reports whether policy is one of watch, store, digest, ignore.
func IsValidPolicy(policy string) bool {
	return validPolicies[policy]
}

// ChatFacts holds channel metadata used by Layer 1 policy defaults.
type ChatFacts struct {
	IsGroup  bool
	Muted    *bool
	ChatMode string
	Name     string
	LastAt   int64
	Recent   int64
}

// ChatRef identifies one channel in batch policy updates.
type ChatRef struct {
	Source      string `json:"source"`
	Account     string `json:"account,omitempty"`
	Channel     string `json:"channel"`
	ChannelName string `json:"channel_name,omitempty"`
}

// PolicyChange describes one planned or applied channel policy transition.
type PolicyChange struct {
	Source      string `json:"source"`
	Account     string `json:"account"`
	Channel     string `json:"channel"`
	ChannelName string `json:"channel_name"`
	IsGroup     bool   `json:"is_group"`
	Muted       *bool  `json:"muted"`
	Recent      int64  `json:"recent"`
	LastAt      int64  `json:"last_at"`
	From        string `json:"from"`
	To          string `json:"to"`
}

// PolicyPlan summarizes the output of Plan.
type PolicyPlan struct {
	Changes int            `json:"changes"`
	Applied bool           `json:"applied"`
	Summary map[string]int `json:"summary"`
	Items   []PolicyChange `json:"items"`
	Sample  []PolicyChange `json:"sample"`
}

// ChannelRow represents one channel entry with aggregated message volumes.
type ChannelRow struct {
	Source      string `json:"source"`
	Account     string `json:"account"`
	Channel     string `json:"channel"`
	ChannelName string `json:"channel_name"`
	IsGroup     bool   `json:"is_group"`
	Policy      string `json:"policy"`
	Unread      *int64 `json:"unread"`
	Muted       *bool  `json:"muted"`
	ChatMode    string `json:"chat_mode"`
	LastAt      int64  `json:"last_at"`
	Recent      int64  `json:"recent"`
	Total       int64  `json:"total"`
}

// NotifyMuted interprets a notification flag according to muteFlag.
func NotifyMuted(notify *int, muteFlag string) *bool {
	if notify == nil {
		return nil
	}
	var muted bool
	if muteFlag == "notify_on" {
		muted = *notify == 0
	} else {
		muted = *notify == 1
	}
	return &muted
}

// DefaultPolicy evaluates policy_defaults rules for source in order (first match wins).
func DefaultPolicy(source string, facts ChatFacts, cfg *config.Config, now int64) string {
	if cfg == nil {
		return "store"
	}
	if now == 0 {
		now = time.Now().Unix()
	}
	if raw, ok := cfg.Get("policy_defaults." + source); ok {
		if rules, ok := raw.([]any); ok {
			for _, item := range rules {
				rule, ok := item.(map[string]any)
				if !ok {
					continue
				}
				when, _ := rule["when"].(map[string]any)
				if matchesPolicyRule(when, facts, now) {
					if p, ok := rule["policy"].(string); ok && validPolicies[p] {
						return p
					}
					return "store"
				}
			}
		}
	}
	return cfg.GetString("sources."+source+".default_policy", "store")
}

func matchesPolicyRule(when map[string]any, facts ChatFacts, now int64) bool {
	for key, want := range when {
		switch key {
		case "is_group":
			if facts.IsGroup != asBool(want) {
				return false
			}
		case "muted":
			if facts.Muted == nil || *facts.Muted != asBool(want) {
				return false
			}
		case "chat_mode":
			if facts.ChatMode != asString(want) {
				return false
			}
		case "name_matches":
			patterns := asStringSlice(want)
			matched := false
			for _, p := range patterns {
				if fnmatch(p, facts.Name) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		case "active_within_days":
			days := asFloat(want)
			cutoff := now - int64(days*86400)
			if facts.LastAt <= 0 || facts.LastAt < cutoff {
				return false
			}
		case "min_messages":
			if facts.Recent < int64(asFloat(want)) {
				return false
			}
		}
	}
	return true
}

// ChatPolicy computes the effective policy for one channel with precedence:
// dashboard overrides > config lists/patterns/official_accounts/muted > policy_defaults > default_policy.
func ChatPolicy(
	source, channel, name string,
	cfg *config.Config,
	overrides map[string]map[store.OverrideKey]bool,
	facts *ChatFacts,
) string {
	key := store.OverrideKey{Source: source, Value: channel}
	if overrides != nil {
		if overrides["mute"][key] {
			return "ignore"
		}
		if overrides["watch"][key] {
			return "watch"
		}
		if overrides["digest"][key] {
			return "digest"
		}
	}
	if cfg != nil {
		prefix := "sources." + source
		if slices.Contains(cfg.GetStringSlice(prefix+".watch.channels"), channel) {
			return "watch"
		}
		if slices.Contains(cfg.GetStringSlice(prefix+".digest_only"), channel) {
			return "digest"
		}
		if slices.Contains(cfg.GetStringSlice(prefix+".ignore.channels"), channel) {
			return "ignore"
		}
		for _, pat := range cfg.GetStringSlice(prefix + ".ignore.name_patterns") {
			if fnmatch(pat, name) {
				return "ignore"
			}
		}
		if cfg.GetBool(prefix+".ignore.official_accounts", false) && strings.HasPrefix(channel, "gh_") {
			return "ignore"
		}
		if cfg.GetBool(prefix+".ignore.muted", false) && facts != nil && facts.Muted != nil && *facts.Muted {
			return "ignore"
		}
		if facts != nil {
			return DefaultPolicy(source, *facts, cfg, time.Now().Unix())
		}
		return cfg.GetString(prefix+".default_policy", "store")
	}
	return "store"
}

// Plan previews (and optionally applies) policy_defaults changes across channels
// using a single GROUP BY join (zero correlated subqueries).
func Plan(ctx context.Context, cfg *config.Config, st *store.Store, source string, apply bool) (PolicyPlan, error) {
	overrides, err := st.Overrides(ctx)
	if err != nil {
		return PolicyPlan{}, err
	}
	now := time.Now().Unix()
	since := now - 30*86400

	query := `
SELECT c.source, c.account, c.channel, c.channel_name, c.is_group, c.policy,
       c.muted, c.chat_mode, c.last_at, coalesce(mc.recent, 0) AS recent
FROM channels c
LEFT JOIN (
  SELECT source, account, channel, count(*) AS recent
  FROM messages
  WHERE sent_at >= ?
  GROUP BY source, account, channel
) mc ON mc.source = c.source AND mc.account = c.account AND mc.channel = c.channel`
	args := []any{since}
	if source != "" {
		query += " WHERE c.source = ?"
		args = append(args, source)
	}
	query += " ORDER BY c.source, c.account, c.channel"

	var rows []sqlitedb.Row
	if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		var qerr error
		rows, qerr = sqlitedb.Query(ctx, q, query, args...)
		return qerr
	}); err != nil {
		return PolicyPlan{}, err
	}

	plan := PolicyPlan{
		Applied: apply,
		Summary: map[string]int{},
		Items:   []PolicyChange{},
	}
	for _, r := range rows {
		src := r.Str("source")
		ch := r.Str("channel")
		name := r.Str("channel_name")
		isGroup := r.Bool("is_group")
		var muted *bool
		if !r.IsNull("muted") {
			b := r.Bool("muted")
			muted = &b
		}
		facts := ChatFacts{
			IsGroup:  isGroup,
			Muted:    muted,
			ChatMode: r.Str("chat_mode"),
			Name:     name,
			LastAt:   r.Int("last_at"),
			Recent:   r.Int("recent"),
		}
		want := ChatPolicy(src, ch, name, cfg, overrides, &facts)
		cur := r.Str("policy")
		if want != cur {
			item := PolicyChange{
				Source:      src,
				Account:     r.Str("account"),
				Channel:     ch,
				ChannelName: name,
				IsGroup:     isGroup,
				Muted:       muted,
				Recent:      facts.Recent,
				LastAt:      facts.LastAt,
				From:        cur,
				To:          want,
			}
			plan.Items = append(plan.Items, item)
			plan.Summary[cur+" -> "+want]++
		}
	}
	plan.Changes = len(plan.Items)
	sampleLen := min(len(plan.Items), 15)
	plan.Sample = slices.Clone(plan.Items[:sampleLen])

	if apply && len(plan.Items) > 0 {
		if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
			chStmt, err := q.PrepareContext(ctx, "UPDATE channels SET policy=? WHERE source=? AND account=? AND channel=?")
			if err != nil {
				return err
			}
			defer chStmt.Close()
			msgStmt, err := q.PrepareContext(ctx, "UPDATE messages SET policy=? WHERE source=? AND account=? AND channel=?")
			if err != nil {
				return err
			}
			defer msgStmt.Close()
			for _, it := range plan.Items {
				if _, err := chStmt.ExecContext(ctx, it.To, it.Source, it.Account, it.Channel); err != nil {
					return err
				}
				if _, err := msgStmt.ExecContext(ctx, it.To, it.Source, it.Account, it.Channel); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return PolicyPlan{}, err
		}
	}
	return plan, nil
}

// ApplyBatch sets policy and matching dashboard overrides for chats in one transaction.
func ApplyBatch(ctx context.Context, st *store.Store, policy string, chats []ChatRef) (int, error) {
	if !validPolicies[policy] {
		return 0, fmt.Errorf("sync: invalid policy %q", policy)
	}
	var overrideKind string
	switch policy {
	case "watch":
		overrideKind = "watch"
	case "digest":
		overrideKind = "digest"
	case "ignore":
		overrideKind = "mute"
	}
	now := time.Now().Unix()
	updated := 0
	err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		for _, ch := range chats {
			if ch.Source == "" || ch.Channel == "" {
				continue
			}
			if _, err := q.ExecContext(ctx,
				"DELETE FROM overrides WHERE kind IN ('watch','digest','mute') AND source=? AND value=?",
				ch.Source, ch.Channel); err != nil {
				return err
			}
			if overrideKind != "" {
				if _, err := q.ExecContext(ctx,
					"INSERT OR REPLACE INTO overrides(kind, source, value, label, created_at) VALUES(?,?,?,?,?)",
					overrideKind, ch.Source, ch.Channel, ch.ChannelName, now); err != nil {
					return err
				}
			}
			if ch.Account != "" {
				if _, err := q.ExecContext(ctx,
					"UPDATE channels SET policy=? WHERE source=? AND account=? AND channel=?",
					policy, ch.Source, ch.Account, ch.Channel); err != nil {
					return err
				}
				if _, err := q.ExecContext(ctx,
					"UPDATE messages SET policy=? WHERE source=? AND account=? AND channel=?",
					policy, ch.Source, ch.Account, ch.Channel); err != nil {
					return err
				}
			} else {
				if _, err := q.ExecContext(ctx,
					"UPDATE channels SET policy=? WHERE source=? AND channel=?",
					policy, ch.Source, ch.Channel); err != nil {
					return err
				}
				if _, err := q.ExecContext(ctx,
					"UPDATE messages SET policy=? WHERE source=? AND channel=?",
					policy, ch.Source, ch.Channel); err != nil {
					return err
				}
			}
			updated++
		}
		return nil
	})
	return updated, err
}

// Channels lists up to 400 channels with recent (last days) and total message counts
// computed via a single GROUP BY join (zero correlated subqueries).
func Channels(ctx context.Context, st *store.Store, days int) ([]ChannelRow, error) {
	if days <= 0 {
		days = 30
	}
	since := time.Now().Unix() - int64(days)*86400
	var rows []sqlitedb.Row
	err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		var qerr error
		rows, qerr = sqlitedb.Query(ctx, q, `
SELECT c.source, c.account, c.channel, c.channel_name, c.is_group, c.policy,
       c.unread, c.muted, c.chat_mode, c.last_at,
       coalesce(mc.recent, 0) AS recent,
       coalesce(mc.total, 0) AS total
FROM channels c
LEFT JOIN (
  SELECT source, account, channel,
         sum(CASE WHEN sent_at >= ? THEN 1 ELSE 0 END) AS recent,
         count(*) AS total
  FROM messages
  GROUP BY source, account, channel
) mc ON mc.source = c.source AND mc.account = c.account AND mc.channel = c.channel
ORDER BY recent DESC, total DESC
LIMIT 400`, since)
		return qerr
	})
	if err != nil {
		return nil, err
	}
	out := make([]ChannelRow, 0, len(rows))
	for _, r := range rows {
		var unread *int64
		if !r.IsNull("unread") {
			v := r.Int("unread")
			unread = &v
		}
		var muted *bool
		if !r.IsNull("muted") {
			v := r.Bool("muted")
			muted = &v
		}
		out = append(out, ChannelRow{
			Source:      r.Str("source"),
			Account:     r.Str("account"),
			Channel:     r.Str("channel"),
			ChannelName: r.Str("channel_name"),
			IsGroup:     r.Bool("is_group"),
			Policy:      r.Str("policy"),
			Unread:      unread,
			Muted:       muted,
			ChatMode:    r.Str("chat_mode"),
			LastAt:      r.Int("last_at"),
			Recent:      r.Int("recent"),
			Total:       r.Int("total"),
		})
	}
	return out, nil
}

// fnmatch performs linear-time glob matching (* and ?) across UTF-8 runes without
// treating '/' specially, matching Python's fnmatch semantics case-insensitively.
func fnmatch(pattern, s string) bool {
	p := []rune(pattern)
	t := []rune(s)
	pi, ti := 0, 0
	starP, starT := -1, 0
	for ti < len(t) {
		if pi < len(p) && (p[pi] == '?' || unicode.ToLower(p[pi]) == unicode.ToLower(t[ti])) {
			pi++
			ti++
			continue
		}
		if pi < len(p) && p[pi] == '*' {
			starP = pi
			starT = ti
			pi++
			continue
		}
		if starP >= 0 {
			pi = starP + 1
			starT++
			ti = starT
			continue
		}
		return false
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

func asBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case string:
		return x != "" && strings.ToLower(x) != "false" && x != "0"
	default:
		return false
	}
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func asFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	default:
		return 0
	}
}

func asStringSlice(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s, ok := it.(string); ok {
				out = append(out, s)
			} else if it != nil {
				out = append(out, fmt.Sprint(it))
			}
		}
		return out
	case string:
		return []string{x}
	default:
		return nil
	}
}

// runeLen returns the Unicode code point count (matching Python len(str)).
func runeLen(s string) int {
	return utf8.RuneCountInString(s)
}
