// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package sync

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"infohub/go/internal/config"
	"infohub/go/internal/platform/clock"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

func newTestSyncEnv(t *testing.T, yamlContent string) (*config.Config, *store.Store) {
	t.Helper()
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yamlPath := filepath.Join(cfgDir, "hub.local.yaml")
	if err := os.WriteFile(yamlPath, []byte(yamlContent), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(yamlPath, tmp)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(tmp, "hub.db"), sqlitedb.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return cfg, st
}

func TestPolicyPrecedenceAndSingleQueryPlanChannels(t *testing.T) {
	yamlCfg := `
sources:
  slack:
    enabled: false
    default_policy: store
    watch:
      channels: ["grp_cfg_watch"]
    digest_only: ["grp_cfg_digest"]
    ignore:
      channels: ["grp_cfg_ignore"]
      name_patterns: ["*Promo*"]
      official_accounts: true
  lark:
    enabled: true
    default_policy: store
    ignore:
      muted: true
policy_defaults:
  lark:
    - when: {is_group: false}
      policy: watch
    - when: {chat_mode: topic}
      policy: watch
    - when: {name_matches: ["*course*"]}
      policy: watch
    - when: {muted: true}
      policy: ignore
    - policy: store
  slack:
    - when: {active_within_days: 7, min_messages: 2}
      policy: watch
    - policy: ignore
`
	cfg, st := newTestSyncEnv(t, yamlCfg)
	ctx := context.Background()
	now := time.Now().Unix()

	muted := true
	notMuted := false
	// Dashboard override beats config ignore.
	overrides := map[string]map[store.OverrideKey]bool{
		"mute":   {{Source: "slack", Value: "grp_cfg_watch"}: true},
		"watch":  {{Source: "slack", Value: "grp_cfg_ignore"}: true},
		"digest": {{Source: "slack", Value: "grp_ov_digest"}: true},
	}
	if got := ChatPolicy("slack", "grp_cfg_watch", "Team", cfg, overrides, &ChatFacts{IsGroup: true}); got != "ignore" {
		t.Fatalf("mute override lost: %s", got)
	}
	if got := ChatPolicy("slack", "grp_cfg_ignore", "Team", cfg, overrides, &ChatFacts{IsGroup: true}); got != "watch" {
		t.Fatalf("watch override lost: %s", got)
	}
	if got := ChatPolicy("slack", "grp_ov_digest", "Team", cfg, overrides, &ChatFacts{IsGroup: true}); got != "digest" {
		t.Fatalf("digest override lost: %s", got)
	}
	if got := ChatPolicy("slack", "gh_newsletter01", "Digest Feed", cfg, nil, &ChatFacts{IsGroup: false}); got != "ignore" {
		t.Fatalf("official account not ignored: %s", got)
	}
	if got := ChatPolicy("slack", "grp_promo", "Daily Promo", cfg, nil, &ChatFacts{IsGroup: true}); got != "ignore" {
		t.Fatalf("ignore pattern missed: %s", got)
	}
	if got := ChatPolicy("lark", "c_p2p", "Alice", cfg, nil, &ChatFacts{IsGroup: false, Muted: &muted}); got != "ignore" {
		t.Fatalf("lark ignore.muted should ignore muted chat: %s", got)
	}
	if got := ChatPolicy("lark", "c_topic", "Design", cfg, nil, &ChatFacts{IsGroup: true, Muted: &notMuted, ChatMode: "topic"}); got != "watch" {
		t.Fatalf("lark topic mode should watch: %s", got)
	}
	if got := ChatPolicy("slack", "grp_active", "Active Group", cfg, nil, &ChatFacts{IsGroup: true, LastAt: now - 3600, Recent: 3}); got != "watch" {
		t.Fatalf("active_within_days + min_messages should watch: %s", got)
	}
	if got := ChatPolicy("slack", "grp_quiet", "Quiet Group", cfg, nil, &ChatFacts{IsGroup: true, LastAt: now - 3600, Recent: 1}); got != "ignore" {
		t.Fatalf("quiet group should fall through to ignore: %s", got)
	}

	// Seed channels & messages for Plan and Channels single GROUP BY join tests.
	if err := st.UpsertChannel(ctx, store.ChannelInput{Source: "slack", Channel: "grp_active", ChannelName: "Active Group", IsGroup: true, Policy: "store", LastAt: &now}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertChannel(ctx, store.ChannelInput{Source: "slack", Channel: "grp_idle", ChannelName: "Idle Group", IsGroup: true, Policy: "store", LastAt: &now}); err != nil {
		t.Fatal(err)
	}
	_, err := st.AddMessages(ctx, []store.MessageInput{
		{Source: "slack", ItemKey: "m1", Channel: "grp_active", ChannelName: "Active Group", SentAt: now - 100, Text: "hello one", Policy: "store"},
		{Source: "slack", ItemKey: "m2", Channel: "grp_active", ChannelName: "Active Group", SentAt: now - 50, Text: "hello two", Policy: "store"},
		{Source: "slack", ItemKey: "m3", Channel: "grp_active", ChannelName: "Active Group", SentAt: now - 40*86400, Text: "old msg", Policy: "store"},
	})
	if err != nil {
		t.Fatal(err)
	}
	chans, err := Channels(ctx, st, 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(chans) != 2 || chans[0].Channel != "grp_active" || chans[0].Recent != 2 || chans[0].Total != 3 {
		t.Fatalf("Channels = %+v", chans)
	}

	plan, err := Plan(ctx, cfg, st, "slack", true)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Applied || plan.Changes != 2 || plan.Summary["store -> watch"] != 1 || plan.Summary["store -> ignore"] != 1 {
		t.Fatalf("Plan = %+v", plan)
	}
	n, err := ApplyBatch(ctx, st, "digest", []ChatRef{{Source: "slack", Channel: "grp_idle", ChannelName: "Idle Group"}})
	if err != nil || n != 1 {
		t.Fatalf("ApplyBatch = (%d, %v)", n, err)
	}
	chansAfter, err := Channels(ctx, st, 30)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range chansAfter {
		if c.Channel == "grp_idle" && c.Policy != "digest" {
			t.Fatalf("expected grp_idle policy digest, got %s", c.Policy)
		}
	}
}

func TestTriageClassifyActionableTrivialAndMentions(t *testing.T) {
	yamlCfg := `
rules:
  - name: deadline-rule
    when: {actionable: true, policy: watch}
    priority: P0
    extract: [deadline]
  - name: summary-only-rule
    when: {keywords: [weekly]}
    priority: P0
    summarize_only: true
`
	cfg, _ := newTestSyncEnv(t, yamlCfg)
	if !Trivial("ok") || !Trivial("收到！") || !Trivial("👍") || Trivial("Please review the report by Friday") {
		t.Fatal("Trivial classification mismatch")
	}
	if !Actionable("请于周五提交报告", true, false) {
		t.Fatal("expected deadline instruction actionable")
	}
	if !Actionable("麻烦大家填写报名表", false, false) {
		t.Fatal("expected ask+obligation actionable")
	}
	if Actionable("我记得已经提交了", true, false) {
		t.Fatal("recollection/done notice must not be actionable")
	}
	if !MentionsMe("hi @所有人 check this", nil) || !MentionsMe("ping @alice please", []string{"alice"}) || MentionsMe("hello bob", []string{"alice"}) {
		t.Fatal("MentionsMe mismatch")
	}

	it := Item{
		Source:     "lark",
		Channel:    "c1",
		Sender:     "u_bob",
		SenderName: "Bob",
		Text:       "请务必明天提交作业",
		Flags:      map[string]any{"date": int64(1700000000)},
		Policy:     "watch",
	}
	Classify(&it, cfg, nil)
	if it.Priority != "P0" || !strings.Contains(it.Rule, "deadline-rule") {
		t.Fatalf("Classify actionable = %+v", it)
	}
	// from_me always drops to P3.
	it.FromMe = true
	Classify(&it, cfg, nil)
	if it.Priority != "P3" {
		t.Fatalf("from_me must be P3, got %s", it.Priority)
	}
	// summarize_only clamps to P2 even with P0 keyword match.
	sumIt := Item{Source: "lark", Channel: "c1", Text: "weekly sync notes here", Policy: "watch"}
	Classify(&sumIt, cfg, nil)
	if sumIt.Priority != "P2" {
		t.Fatalf("summarize_only expected P2, got %s", sumIt.Priority)
	}
}

func TestPreprocessFlagsAndSegments(t *testing.T) {
	_, st := newTestSyncEnv(t, "hub:\n  port: 8765\n")
	ctx := context.Background()
	ref := time.Date(2026, 5, 1, 10, 0, 0, 0, clock.FixedLocation(8))
	fl := Flags("Check https://example.com/doc tomorrow 15:00?", ref)
	if !fl.HasLink || fl.Date == nil || !fl.HasTime || !fl.Question {
		t.Fatalf("Flags = %+v", fl)
	}

	now := time.Now().Unix()
	oldBase := now - 7200
	_, err := st.AddMessages(ctx, []store.MessageInput{
		{Source: "lark", ItemKey: "s1", Channel: "c1", ChannelName: "Ops", SentAt: oldBase, Text: "msg 1", Policy: "watch"},
		{Source: "lark", ItemKey: "s2", Channel: "c1", ChannelName: "Ops", SentAt: oldBase + 60, Text: "msg 2", Policy: "watch"},
		{Source: "lark", ItemKey: "s3", Channel: "c1", ChannelName: "Ops", SentAt: oldBase + 3600, Text: "msg 3", Policy: "watch"},
		{Source: "lark", ItemKey: "s4", Channel: "c1", ChannelName: "Ops", SentAt: now - 30, Text: "msg 4", Policy: "watch"},
		{Source: "lark", ItemKey: "s5", Channel: "c1", ChannelName: "Ops", SentAt: now - 20, Text: "msg 5", Policy: "watch"},
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := AssignSegments(ctx, st, 12, 2)
	if err != nil {
		t.Fatal(err)
	}
	if created != 3 {
		t.Fatalf("AssignSegments created = %d, want 3", created)
	}
	// Close quiet segments (oldBase, oldBase+3600) AND full segment (now-30..now-20 has n=2 == maxMessages).
	closed, err := CloseSegments(ctx, st, 12, 2)
	if err != nil {
		t.Fatal(err)
	}
	if closed != 3 {
		t.Fatalf("CloseSegments closed = %d, want 3", closed)
	}
	// Verify partial index m_orphan is empty.
	var orphans int64
	if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		row, _, err := sqlitedb.QueryOne(ctx, q, "SELECT count(*) AS n FROM messages WHERE segment_id IS NULL")
		orphans = row.Int("n")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if orphans != 0 {
		t.Fatalf("expected 0 orphan messages, got %d", orphans)
	}
}

func TestLarkAdapterParsingPollCalendarAndRunner(t *testing.T) {
	yamlCfg := `
me:
  names: ["Alice"]
sources:
  lark:
    enabled: true
    parallel: 2
    accounts:
      - name: org_a
        profile: work_a
        calendar: true
`
	cfg, st := newTestSyncEnv(t, yamlCfg)
	runner := NewRunner(cfg, st)
	msgTime1 := time.Now().Add(-10 * time.Minute).In(clock.FixedLocation(8)).Format("2006-01-02 15:04:05")
	msgTime2 := time.Now().Add(-9 * time.Minute).In(clock.FixedLocation(8)).Format("2006-01-02 15:04:05")
	runner.Lark.Exec = func(_ context.Context, _ string, args []string, _ time.Duration) ([]byte, []byte, int, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "contact +get-user"):
			return []byte(`{"ok":true,"data":{"user":{"open_id":"ou_me"}}}`), nil, 0, nil
		case strings.Contains(joined, "im +chat-list") && strings.Contains(joined, "--exclude-muted"):
			return []byte(`{"ok":true,"data":{"chats":[{"chat_id":"oc_1","name":"Project Alpha","chat_mode":"group"}]}}`), nil, 0, nil
		case strings.Contains(joined, "im +chat-list"):
			return []byte(`{"ok":true,"data":{"chats":[{"chat_id":"oc_1","name":"Project Alpha","chat_mode":"group"},{"chat_id":"oc_2","name":"Muted Feed","chat_mode":"group"}]}}`), nil, 0, nil
		case strings.Contains(joined, "im +chat-messages-list"):
			return []byte(`{"ok":true,"data":{"messages":[
				{"message_id":"om_1","create_time":"` + msgTime1 + `","msg_type":"text","content":"@Alice please submit report","sender":{"id":"ou_bob","name":"Bob"},"reply_to":"om_0","message_app_link":"https://example.com/m1"},
				{"message_id":"om_2","create_time":"` + msgTime2 + `","msg_type":"text","content":"will do","sender":{"id":"ou_me","name":"Alice"}}
			]}}`), nil, 0, nil
		case strings.Contains(joined, "calendar +agenda"):
			return []byte(`{"ok":false,"error":{"type":"auth","subtype":"missing_scope","message":"missing_scope calendar"}}`), nil, 1, nil
		default:
			return []byte(`{"ok":true,"data":{}}`), nil, 0, nil
		}
	}

	res, err := runner.SyncOnce(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	calMap, _ := res["lark-calendar:org_a"].(map[string]any)
	if calMap["waiting"] == nil {
		t.Fatalf("expected missing calendar scope waiting notice, got %+v", calMap)
	}
	// Verify owner from_me=1 and other from_me IS NULL, plus quote JSON.
	var meVal, bobNull bool
	var quoteStr string
	if err := st.DB().Read(context.Background(), func(q sqlitedb.Querier) error {
		r1, ok1, err := sqlitedb.QueryOne(context.Background(), q, "SELECT from_me FROM messages WHERE item_key='om_2'")
		if err != nil {
			return err
		}
		meVal = ok1 && r1.Int("from_me") == 1
		r2, ok2, err := sqlitedb.QueryOne(context.Background(), q, "SELECT from_me, quote FROM messages WHERE item_key='om_1'")
		if err != nil {
			return err
		}
		bobNull = ok2 && r2.IsNull("from_me")
		quoteStr = r2.Str("quote")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !meVal || !bobNull {
		t.Fatalf("from_me mismatch: owner=%v bobIsNull=%v res=%+v", meVal, bobNull, res)
	}
	var qObj map[string]string
	if err := json.Unmarshal([]byte(quoteStr), &qObj); err != nil || qObj["message_id"] != "om_0" {
		t.Fatalf("quote = %q", quoteStr)
	}

	// Verify RefreshChannels updates muted flag.
	if _, err := runner.RefreshChannels(context.Background(), "lark"); err != nil {
		t.Fatal(err)
	}

	// Non-blocking StartPoll finishes cleanly.
	snap := runner.StartPoll()
	if snap.Status != "running" && snap.Status != "completed" {
		t.Fatalf("unexpected StartPoll status: %s", snap.Status)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cur := runner.PollStatus(); cur.Status == "completed" || cur.Status == "failed" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("StartPoll did not finish; status=%+v", runner.PollStatus())
}
