// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"infohub/go/internal/config"
	"infohub/go/internal/platform/clock"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

const larkOwnerTTL = 86400

// ExecFunc executes an external command and captures stdout, stderr, and exit code.
type ExecFunc func(ctx context.Context, exe string, args []string, timeout time.Duration) (stdout, stderr []byte, exitCode int, err error)

// LarkAdapter collects messages and calendar events via the official lark-cli binary.
type LarkAdapter struct {
	Cfg   *config.Config
	Store *store.Store
	Exec  ExecFunc
	Now   func() time.Time
}

// NewLarkAdapter constructs a LarkAdapter using default exec.CommandContext execution.
func NewLarkAdapter(cfg *config.Config, st *store.Store) *LarkAdapter {
	return &LarkAdapter{
		Cfg:   cfg,
		Store: st,
		Exec:  defaultExec,
		Now:   time.Now,
	}
}

func defaultExec(ctx context.Context, exe string, args []string, timeout time.Duration) ([]byte, []byte, int, error) {
	runCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(runCtx, exe, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
			err = nil
		}
	}
	return outBuf.Bytes(), errBuf.Bytes(), exitCode, err
}

func (a *LarkAdapter) execFunc() ExecFunc {
	if a.Exec != nil {
		return a.Exec
	}
	return defaultExec
}

func (a *LarkAdapter) nowTime() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// RunCLI invokes lark-cli with optional --profile and decodes its JSON envelope.
func (a *LarkAdapter) RunCLI(ctx context.Context, acct LarkAccount, args []string, timeout time.Duration) (map[string]any, error) {
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	fullArgs := append([]string(nil), args...)
	if acct.Profile != "" {
		fullArgs = append(fullArgs, "--profile", acct.Profile)
	}
	stdout, stderr, exitCode, err := a.execFunc()(ctx, ResolveLarkCLI(a.Cfg), fullArgs, timeout)
	if err != nil {
		return nil, &LarkError{Message: err.Error(), ExitCode: exitCode}
	}
	raw := bytes.TrimSpace(stdout)
	if len(raw) == 0 {
		raw = bytes.TrimSpace(stderr)
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, &LarkError{Message: fmt.Sprintf("lark-cli returned non-JSON (exit %d)", exitCode), ExitCode: exitCode}
	}
	okVal := exitCode == 0
	if b, exists := data["ok"].(bool); exists {
		okVal = b
	}
	if !okVal {
		errObj, _ := data["error"].(map[string]any)
		msg := asString(errObj["message"])
		if len(msg) > 160 {
			msg = msg[:160]
		}
		return nil, &LarkError{
			Message:  fmt.Sprintf("%s/%s: %s", asString(errObj["type"]), asString(errObj["subtype"]), msg),
			ExitCode: exitCode,
		}
	}
	return data, nil
}

// OwnerID returns the logged-in user's open_id (cached in meta for 24 hours).
func (a *LarkAdapter) OwnerID(ctx context.Context, acct LarkAccount) string {
	if acct.OwnerID != "" {
		return acct.OwnerID
	}
	key := "lark_owner:" + acct.Name
	var cachedID string
	var cachedAt int64
	if a.Store != nil {
		if raw, ok, err := a.Store.Meta(ctx, key); err == nil && ok && raw != "" {
			var c struct {
				ID string `json:"id"`
				At int64  `json:"at"`
			}
			if json.Unmarshal([]byte(raw), &c) == nil {
				cachedID, cachedAt = c.ID, c.At
			}
		}
	}
	now := a.nowTime().Unix()
	if cachedID != "" && now-cachedAt < larkOwnerTTL {
		return cachedID
	}
	data, err := a.RunCLI(ctx, acct, []string{"contact", "+get-user", "--as", "user"}, 60*time.Second)
	if err != nil {
		return cachedID
	}
	b, _ := json.Marshal(data)
	found, err := ParseLarkOwnerJSON(b)
	if err != nil || found == "" {
		return cachedID
	}
	if a.Store != nil {
		payload, _ := json.Marshal(map[string]any{"id": found, "at": now})
		_ = a.Store.SetMeta(ctx, key, string(payload))
	}
	return found
}

// Chats lists group and p2p chats sorted by recent activity.
func (a *LarkAdapter) Chats(ctx context.Context, acct LarkAccount, excludeMuted bool) ([]LarkChat, error) {
	args := []string{
		"im", "+chat-list", "--as", "user",
		"--types", "group,p2p", "--sort", "active_time",
		"--page-size", "100", "--page-all", "--page-limit", "10",
	}
	if excludeMuted {
		args = append(args, "--exclude-muted")
	}
	data, err := a.RunCLI(ctx, acct, args, 120*time.Second)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(data)
	return ParseLarkChatsJSON(b)
}

// Messages lists messages in chatID starting at startISO.
func (a *LarkAdapter) Messages(ctx context.Context, acct LarkAccount, chatID, startISO string) ([]LarkMessage, error) {
	args := []string{
		"im", "+chat-messages-list", "--as", "user",
		"--chat-id", chatID, "--start", startISO,
		"--order", "asc", "--no-reactions",
		"--page-all", "--page-limit", "10",
	}
	data, err := a.RunCLI(ctx, acct, args, 120*time.Second)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(data)
	return ParseLarkMessagesJSON(b)
}

type larkPlanEntry struct {
	chat    LarkChat
	name    string
	policy  string
	isGroup bool
}

// PollAccount collects new messages for one Lark account without holding SQLite
// locks across subprocess calls. Owner messages store from_me=1; others store NULL.
func (a *LarkAdapter) PollAccount(ctx context.Context, acct LarkAccount, overrides map[string]map[store.OverrideKey]bool) (map[string]any, []int64, error) {
	tzHours, backfillHours, maxChats, stopAfterQuiet, parallel, ignoreMuted := 8, 24, 60, 6, 4, true
	var myNames []string
	if a.Cfg != nil {
		tzHours = a.Cfg.TimezoneOffsetHours()
		backfillHours = a.Cfg.GetInt("hub.initial_backfill_hours", 24)
		maxChats = a.Cfg.GetInt("sources.lark.max_chats_per_poll", 60)
		stopAfterQuiet = a.Cfg.GetInt("sources.lark.stop_after_quiet", 6)
		parallel = a.Cfg.GetInt("sources.lark.parallel", 4)
		ignoreMuted = a.Cfg.GetBool("sources.lark.ignore.muted", true)
		myNames = a.Cfg.GetStringSlice("me.names")
	}
	parallel = max(1, min(parallel, 16))
	tz := clock.FixedLocation(tzHours)
	now := a.nowTime().Unix()
	cursorKey := "lark:" + acct.Name
	since := now - int64(backfillHours)*3600
	if cur, ok, err := a.Store.Cursor(ctx, cursorKey); err == nil && ok && cur > 0 {
		since = cur
	}
	startISO := time.Unix(since-180, 0).In(tz).Format(time.RFC3339)

	allChats, err := a.Chats(ctx, acct, false)
	if err != nil {
		return nil, nil, err
	}
	me := a.OwnerID(ctx, acct)
	if me != "" {
		_ = a.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
			_, uerr := q.ExecContext(ctx,
				"UPDATE messages SET from_me=1 WHERE source='lark' AND account=? AND sender=? AND coalesce(from_me,0)=0",
				acct.Name, me)
			return uerr
		})
	}
	mutedSet := map[string]bool{}
	if ignoreMuted {
		if unmuted, merr := a.Chats(ctx, acct, true); merr == nil {
			live := make(map[string]bool, len(unmuted))
			for _, c := range unmuted {
				live[c.ChatID] = true
			}
			for _, c := range allChats {
				if !live[c.ChatID] {
					mutedSet[c.ChatID] = true
				}
			}
		}
	}

	limit := min(len(allChats), maxChats)
	stats := map[string]any{"chats": len(allChats), "checked": 0, "stored": 0, "ignored_chats": 0}
	var plan []larkPlanEntry
	var channelUpdates []store.ChannelInput
	for _, c := range allChats[:limit] {
		name := c.Name
		if name == "" {
			name = c.ChatID
		}
		isGroup := c.ChatMode != "p2p"
		isMuted := mutedSet[c.ChatID]
		mode := c.ChatMode
		facts := ChatFacts{IsGroup: isGroup, Muted: &isMuted, ChatMode: mode, Name: name}
		pol := ChatPolicy("lark", c.ChatID, name, a.Cfg, overrides, &facts)
		channelUpdates = append(channelUpdates, store.ChannelInput{
			Source: "lark", Account: acct.Name, Channel: c.ChatID, ChannelName: name,
			IsGroup: isGroup, Policy: pol, Muted: &isMuted, ChatMode: &mode,
		})
		if pol == "ignore" {
			stats["ignored_chats"] = stats["ignored_chats"].(int) + 1
		} else {
			plan = append(plan, larkPlanEntry{chat: c, name: name, policy: pol, isGroup: isGroup})
		}
	}
	// Release channel writes before waiting for remote message fetches.
	if len(channelUpdates) > 0 {
		if err := a.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
			for _, ch := range channelUpdates {
				if err := store.UpsertChannelTx(ctx, q, ch); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return nil, nil, err
		}
	}

	newest, quiet, checked, stored := since, 0, 0, 0
	var newIDs []int64
	for i := 0; i < len(plan); i += parallel {
		chunk := plan[i:min(i+parallel, len(plan))]
		type fetchRes struct {
			msgs []LarkMessage
			err  error
		}
		results := make([]fetchRes, len(chunk))
		var wg sync.WaitGroup
		for idx, entry := range chunk {
			wg.Add(1)
			go func(k int, e larkPlanEntry) {
				defer wg.Done()
				m, ferr := a.Messages(ctx, acct, e.chat.ChatID, startISO)
				results[k] = fetchRes{msgs: m, err: ferr}
			}(idx, entry)
		}
		wg.Wait()

		for idx, entry := range chunk {
			if results[idx].err != nil {
				return stats, newIDs, results[idx].err
			}
			checked++
			var liveMsgs []LarkMessage
			for _, m := range results[idx].msgs {
				if !m.Deleted {
					liveMsgs = append(liveMsgs, m)
				}
			}
			if len(liveMsgs) == 0 {
				quiet++
				continue
			}
			quiet = 0
			ids, lastSent, werr := a.storeLarkMessages(ctx, acct, entry, liveMsgs, me, myNames, overrides, tz)
			if werr != nil {
				return stats, newIDs, werr
			}
			if lastSent > newest {
				newest = lastSent
			}
			newIDs = append(newIDs, ids...)
			stored += len(ids)
		}
		if quiet >= stopAfterQuiet {
			break
		}
	}
	stats["checked"] = checked
	stats["stored"] = stored
	if err := a.Store.SetCursor(ctx, cursorKey, min(newest, now)); err != nil {
		return stats, newIDs, err
	}
	return stats, newIDs, nil
}

func (a *LarkAdapter) storeLarkMessages(
	ctx context.Context,
	acct LarkAccount,
	entry larkPlanEntry,
	msgs []LarkMessage,
	me string,
	myNames []string,
	overrides map[string]map[store.OverrideKey]bool,
	tz *time.Location,
) ([]int64, int64, error) {
	type preparedMsg struct {
		item   Item
		key    string
		sentAt int64
		link   string
		fromMe any
		quote  any
		flags  MessageFlags
	}
	var lastSent int64
	prepped := make([]preparedMsg, 0, len(msgs))
	for _, m := range msgs {
		sentAt, terr := ParseLarkTimestamp(m.CreateTime, tz)
		if terr != nil {
			continue
		}
		if sentAt > lastSent {
			lastSent = sentAt
		}
		text := m.Content
		if text == "" {
			text = fmt.Sprintf("[%s]", m.MsgType)
		}
		isOwner := me != "" && m.Sender.ID == me
		var fromMeVal any
		if isOwner {
			fromMeVal = int64(1) // others stay SQL NULL
		}
		var quoteVal any
		if m.ReplyTo != "" {
			qb, _ := json.Marshal(map[string]string{"message_id": m.ReplyTo})
			quoteVal = string(qb)
		}
		fl := FlagsForKind(text, m.MsgType, time.Unix(sentAt, 0).In(tz))
		it := Item{
			Source: "lark", Account: acct.Name, Channel: entry.chat.ChatID, ChannelName: entry.name,
			IsGroup: entry.isGroup, Sender: m.Sender.ID, SenderName: m.Sender.Name, Kind: m.MsgType,
			Text: text, Flags: map[string]any{"date": fl.Date, "has_time": fl.HasTime},
			Policy: entry.policy, MentionsMe: MentionsMe(text, myNames), FromMe: isOwner,
		}
		Classify(&it, a.Cfg, overrides)
		prepped = append(prepped, preparedMsg{
			item: it, key: m.MessageID, sentAt: sentAt, link: m.MessageAppLink,
			fromMe: fromMeVal, quote: quoteVal, flags: fl,
		})
	}
	var chunkIDs []int64
	collectedAt := a.nowTime().Unix()
	err := a.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		var lastPtr *int64
		if lastSent > 0 {
			lastPtr = &lastSent
		}
		if err := store.UpsertChannelTx(ctx, q, store.ChannelInput{
			Source: "lark", Account: acct.Name, Channel: entry.chat.ChatID,
			ChannelName: entry.name, IsGroup: entry.isGroup, Policy: entry.policy, LastAt: lastPtr,
		}); err != nil {
			return err
		}
		stmt, err := q.PrepareContext(ctx, `INSERT OR IGNORE INTO messages(
			source, account, item_key, channel, channel_name, is_group,
			sender, sender_name, sent_at, kind, text, link,
			mentions_me, from_me, flags, policy, priority, labels, rule, quote, collected_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, pm := range prepped {
			fb, _ := json.Marshal(pm.flags)
			var labelsVal any
			if len(pm.item.Labels) > 0 {
				lb, _ := json.Marshal(pm.item.Labels)
				labelsVal = string(lb)
			}
			res, err := stmt.ExecContext(ctx,
				"lark", acct.Name, pm.key, nullIfEmpty(pm.item.Channel), nullIfEmpty(pm.item.ChannelName), boolToInt(pm.item.IsGroup),
				nullIfEmpty(pm.item.Sender), nullIfEmpty(pm.item.SenderName), pm.sentAt, nullIfEmpty(pm.item.Kind), pm.item.Text, nullIfEmpty(pm.link),
				boolToInt(pm.item.MentionsMe), pm.fromMe, string(fb), nullIfEmpty(pm.item.Policy),
				nullIfEmpty(pm.item.Priority), labelsVal, nullIfEmpty(pm.item.Rule), pm.quote, collectedAt)
			if err != nil {
				return err
			}
			if aff, _ := res.RowsAffected(); aff > 0 {
				if id, err := res.LastInsertId(); err == nil {
					chunkIDs = append(chunkIDs, id)
				}
			}
		}
		return nil
	})
	return chunkIDs, lastSent, err
}

// Calendar fetches upcoming events; missing calendar scope returns a waiting notice.
func (a *LarkAdapter) Calendar(ctx context.Context, acct LarkAccount) (map[string]any, error) {
	tzHours, days := 8, 7
	if a.Cfg != nil {
		tzHours = a.Cfg.TimezoneOffsetHours()
		days = a.Cfg.GetInt("sources.lark.calendar_days", 7)
	}
	tz := clock.FixedLocation(tzHours)
	today := clock.StartOfDay(a.nowTime(), tzHours)
	end := today.AddDate(0, 0, days)
	data, err := a.RunCLI(ctx, acct, []string{
		"calendar", "+agenda", "--as", "user",
		"--start", today.In(tz).Format(time.RFC3339),
		"--end", end.In(tz).Format(time.RFC3339),
	}, 120*time.Second)
	if err != nil {
		if strings.Contains(err.Error(), "missing_scope") {
			return map[string]any{
				"events":  0,
				"waiting": "calendar permission not granted; re-run auth login after admin approval",
			}, nil
		}
		return nil, err
	}
	b, _ := json.Marshal(data)
	events, err := ParseLarkEventsJSON(b, tz)
	if err != nil {
		return nil, err
	}
	if err := a.Store.ReplaceEvents(ctx, "lark", acct.Name, events); err != nil {
		return nil, err
	}
	return map[string]any{"events": len(events)}, nil
}

// RefreshChannels re-reads channel name, mode, and mute state for acct.
func (a *LarkAdapter) RefreshChannels(ctx context.Context, acct LarkAccount) (map[string]any, error) {
	allChats, err := a.Chats(ctx, acct, false)
	if err != nil {
		return nil, err
	}
	mutedSet := map[string]bool{}
	if a.Cfg == nil || a.Cfg.GetBool("sources.lark.ignore.muted", true) {
		if unmuted, merr := a.Chats(ctx, acct, true); merr == nil {
			live := make(map[string]bool, len(unmuted))
			for _, c := range unmuted {
				live[c.ChatID] = true
			}
			for _, c := range allChats {
				if !live[c.ChatID] {
					mutedSet[c.ChatID] = true
				}
			}
		}
	}
	if err := a.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		stmt, err := q.PrepareContext(ctx, `
UPDATE channels SET channel_name=?, is_group=?, muted=?, chat_mode=?
WHERE source='lark' AND account=? AND channel=?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, c := range allChats {
			name := c.Name
			if name == "" {
				name = c.ChatID
			}
			if _, err := stmt.ExecContext(ctx,
				name, boolToInt(c.ChatMode != "p2p"), boolToInt(mutedSet[c.ChatID]),
				nullIfEmpty(c.ChatMode), acct.Name, c.ChatID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return map[string]any{"refreshed": len(allChats), "muted": len(mutedSet)}, nil
}

// Doctor checks connectivity for each configured Lark account.
func (a *LarkAdapter) Doctor(ctx context.Context) map[string]any {
	out := map[string]any{}
	for _, acct := range ParseLarkAccounts(a.Cfg) {
		chats, err := a.Chats(ctx, acct, false)
		if err != nil {
			out[acct.Name] = map[string]any{"error": err.Error()}
			continue
		}
		out[acct.Name] = map[string]any{"chats": len(chats)}
	}
	return out
}
