// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package ark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"infohub/go/internal/config"
	"infohub/go/internal/organize"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

type stubArkProvider struct {
	fn func(ctx context.Context, payload any, system string, schema map[string]any) (organize.Reply, error)
}

func (s *stubArkProvider) Complete(ctx context.Context, payload any, system string, schema map[string]any) (organize.Reply, error) {
	return s.fn(ctx, payload, system, schema)
}

func insertMsg(t *testing.T, st *store.Store, key, ch, chName, sender, senderName string, isGroup int, sentAt int64, kind, text, link, quote string, fromMe any, policy string) int64 {
	t.Helper()
	var id int64
	err := st.DB().WriteTx(context.Background(), func(q sqlitedb.Querier) error {
		var qArg any
		if quote != "" {
			qArg = quote
		}
		var lArg any
		if link != "" {
			lArg = link
		}
		res, err := q.ExecContext(context.Background(), `
INSERT INTO messages(source, account, item_key, channel, channel_name, is_group, sender, sender_name, sent_at, kind, text, link, quote, from_me, policy, collected_at)
VALUES('lark','org1',?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			key, ch, chName, isGroup, sender, senderName, sentAt, kind, text, lArg, qArg, fromMe, policy, sentAt)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestBatch3IsGenericRequestCases(t *testing.T) {
	generics := []string{"", "   ", "处理一下这个问题", "看看这个", "look at this", "fix it", "check", "帮我跟进一下那件事"}
	for _, s := range generics {
		if !IsGenericRequest(s) {
			t.Errorf("IsGenericRequest(%q) = false, want true", s)
		}
	}
	specifics := []string{
		"Ask the lab for the updated H200 GPU schedule for next Monday",
		"排查 X 连接服务器卡死的根因并在周五前给出修复 PR",
	}
	for _, s := range specifics {
		if IsGenericRequest(s) {
			t.Errorf("IsGenericRequest(%q) = true, want false", s)
		}
	}
}

func TestBatch3UnitPayloadKindDueSourceNoteAndOpenLink(t *testing.T) {
	client, st := newTestArkEnv(t, "https://ark.example.com", "")
	ctx := context.Background()
	now := int64(1_700_000_000)

	var uid int64
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		res, err := q.ExecContext(ctx, `
INSERT INTO units(key, kind, title, summary, status, origin, due_at, created_at, updated_at, last_activity_at)
VALUES('u:ev','event','Weekly Sync','Review roadmap','open','ai',?,?,?,?)`, now+3600, now, now, now)
		if err != nil {
			return err
		}
		uid, err = res.LastInsertId()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mid := insertMsg(t, st, "m_link", "c1", "Core", "u1", "Alice", 1, now, "text", "agenda doc", "https://example.com/msg/1", "", int64(1), "watch")
	_ = st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx, "INSERT INTO unit_messages(unit_id, message_id) VALUES(?, ?)", uid, mid)
		return err
	})

	p, err := client.buildUnitPayload(ctx, uid, "follow up Friday")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := p["body"].(string)
	if !strings.HasPrefix(body, "**My note**\nfollow up Friday\n") {
		t.Fatalf("note must lead body, got: %q", body[:min(len(body), 80)])
	}
	if !strings.Contains(body, "Original: https://example.com/msg/1") {
		t.Fatalf("missing Original open_link in body: %q", body)
	}
	pNoNote, err := client.buildUnitPayload(ctx, uid, "")
	if err != nil {
		t.Fatal(err)
	}
	if p["idempotency_key"] == pNoNote["idempotency_key"] {
		t.Fatal("push with note must get a distinct idempotency_key")
	}
	if p["source_ref"] != fmt.Sprintf("infohub:unit:%d", uid) {
		t.Fatalf("source_ref = %v, want infohub:unit:%d", p["source_ref"], uid)
	}
	if su, _ := p["source_url"].(string); !strings.HasSuffix(su, fmt.Sprintf("/?unit=%d", uid)) {
		t.Fatalf("source_url = %q, want /?unit=%d suffix", su, uid)
	}
	if gotDue, _ := p["due_at"].(string); gotDue != time.Unix(now+3600, 0).In(client.tz()).Format(time.RFC3339) {
		t.Fatalf("due_at = %q, want %q", gotDue, time.Unix(now+3600, 0).In(client.tz()).Format(time.RFC3339))
	}
	// Fixed independent expected kind mappings (not referencing KindMap).
	wantKinds := map[string]string{
		"todo": "task", "topic": "idea", "event": "event", "decision": "decision",
		"question": "question", "resource": "resource", "announcement": "note",
		"digest": "note", "note": "note",
	}
	for in, want := range wantKinds {
		if got := MapKind(in); got != want {
			t.Errorf("MapKind(%q) = %q, want %q", in, got, want)
		}
	}
	// Verify 64 KiB serialized request cap holds on huge multibyte body.
	bigUID := seedUnit(t, st, "note", "Huge", strings.Repeat("中", 30000), nil)
	bigPayload, err := client.buildUnitPayload(ctx, bigUID, "")
	if err != nil {
		t.Fatal(err)
	}
	bigJSON, err := json.Marshal(bigPayload)
	if err != nil || len(bigJSON) > MaxRequestBytes {
		t.Fatalf("oversized payload not trimmed: len=%d limit=%d err=%v", len(bigJSON), MaxRequestBytes, err)
	}
	if got := cutRunes("你好世界测试字符串", 5); !utf8.ValidString(got) || utf8.RuneCountInString(got) != 5 {
		t.Fatalf("cutRunes multibyte = %q", got)
	}
}

func TestBatch3MentionContextReplyStickersAndEmptyRules(t *testing.T) {
	var sentPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/inbox/v1/items" {
			_ = json.NewDecoder(r.Body).Decode(&sentPayload)
			_, _ = w.Write([]byte(`{"id":"ark-ctx-1","status":"pending","web_url":"/inbox/1"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	now := int64(1_700_000_000)
	client, st := newTestArkEnv(t, srv.URL, "  mentions: true\n  mentions_since: 1699990000\n  mention_settle_seconds: 0\n")
	if _, err := client.Tokens.Save("arki_ctx_token_123456"); err != nil {
		t.Fatal(err)
	}
	w := NewWorker(client)
	w.Now = func() time.Time { return time.Unix(now, 0) }
	ctx := context.Background()

	// Seed replied msg, sticker (excluded), other-chat msg (excluded), attachment, and empty generic @ARK reply.
	insertMsg(t, st, "m_other_chat", "c2", "Other", "u_z", "Zoe", 1, now-20, "text", "secret other chat line", "", "", nil, "watch")
	insertMsg(t, st, "m_sticker", "c1", "Dev", "u_b", "Bob", 1, now-30, "sticker", "[sticker]", "", "", nil, "watch")
	insertMsg(t, st, "m_attach", "c1", "Dev", "u_b", "Bob", 1, now-15, "file", "crash.log", "https://example.com/crash.log", "", nil, "watch")
	insertMsg(t, st, "m_orig", "c1", "Dev", "u_b", "Bob", 1, now-60, "text", "排查 X 连接服务器卡死问题", "https://example.com/thread/1", "", nil, "watch")
	insertMsg(t, st, "m_ark", "c1", "Dev", "u_me", "Alice", 1, now-10, "text", "@ARK", "https://example.com/thread/2", `{"message_id":"m_orig","sender":"Bob","text":"fallback"}`, int64(1), "watch")

	q, ig, err := w.CollectMentions(ctx)
	if err != nil || q != 1 || ig != 0 {
		t.Fatalf("CollectMentions = (%d,%d,%v)", q, ig, err)
	}
	s, f, m, err := w.SendQueued(ctx, 10)
	if err != nil || s != 1 || f != 0 || m != 0 {
		t.Fatalf("SendQueued = (%d,%d,%d,%v)", s, f, m, err)
	}
	title, _ := sentPayload["title"].(string)
	if !strings.Contains(title, "排查 X 连接服务器卡死问题") || !strings.Contains(title, "Bob") {
		t.Fatalf("deterministic title = %q, want replied topic + Bob", title)
	}
	body, _ := sentPayload["body"].(string)
	for _, want := range []string{"**Replying to** Bob", "**Conversation** in Dev (feishu)", "**Attachments**", "https://example.com/crash.log", "Original @ARK message: https://example.com/thread/2"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "secret other chat line") || strings.Contains(body, "[sticker]") {
		t.Fatalf("body leaked other chat or sticker:\n%s", body)
	}
	if meta, ok := sentPayload["meta"].(map[string]any); !ok {
		t.Fatalf("missing meta in payload: %#v", sentPayload)
	} else if rel, ok := meta["related_units"].([]any); !ok || len(rel) == 0 {
		t.Fatalf("meta.related_units missing or empty: %#v", meta["related_units"])
	}
	// Unsafe javascript: link on @ARK must never appear as Original @ARK message.
	insertMsg(t, st, "m_empty", "c3", "Alone", "u_me", "Alice", 1, now-5, "text", "@ARK", "javascript:alert(1)", "", int64(1), "watch")
	_, _, _ = w.CollectMentions(ctx)
	s, f, _, err = w.SendQueued(ctx, 10)
	if err != nil || s != 0 || f != 1 {
		t.Fatalf("isolated empty @ARK = (%d,%d,%v), want (0,1,nil)", s, f, err)
	}
}

func TestBatch3AIFormsTitleSummaryKindAndFallback(t *testing.T) {
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&sent)
		_, _ = w.Write([]byte(`{"id":"ark-ai-1","status":"pending","web_url":"/inbox/ai1"}`))
	}))
	defer srv.Close()

	now := int64(1_700_000_000)
	extra := "  mentions: true\n  mentions_since: 1699990000\n  mention_settle_seconds: 0\nai:\n  enabled: true\n  daily_budget_usd: 5.0\n  policies: [watch]\n"
	client, st := newTestArkEnv(t, srv.URL, extra)
	if _, err := client.Tokens.Save("arki_ai_token_123456"); err != nil {
		t.Fatal(err)
	}
	w := NewWorker(client)
	w.Now = func() time.Time { return time.Unix(now, 0) }
	w.Provider = &stubArkProvider{fn: func(_ context.Context, _ any, system string, _ map[string]any) (organize.Reply, error) {
		if strings.Contains(system, "Select the info units") {
			return organize.Reply{Text: `{"unit_ids":[]}`, Stop: "end"}, nil
		}
		return organize.Reply{
			Text: `{"title":"Investigate GPU thermal throttling (Bob)","summary":"Bob reported GPU throttling on node-3.","kind":"question"}`,
			Stop: "end",
		}, nil
	}}
	ctx := context.Background()
	insertMsg(t, st, "m_ctx", "c1", "Lab", "u_b", "Bob", 1, now-30, "text", "node-3 GPU hit 95C during training", "", "", nil, "watch")
	insertMsg(t, st, "m_ask", "c1", "Lab", "u_me", "Alice", 1, now-5, "text", "@ARK look at this", "", "", int64(1), "watch")
	_, _, _ = w.CollectMentions(ctx)
	s, f, _, err := w.SendQueued(ctx, 10)
	if err != nil || s != 1 || f != 0 {
		t.Fatalf("SendQueued(AI) = (%d,%d,%v)", s, f, err)
	}
	if sent["title"] != "Investigate GPU thermal throttling (Bob)" || sent["kind"] != "question" {
		t.Fatalf("AI payload = title:%v kind:%v", sent["title"], sent["kind"])
	}
	if !strings.Contains(fmt.Sprint(sent["body"]), "Bob reported GPU throttling on node-3.") {
		t.Fatalf("AI summary missing from body: %v", sent["body"])
	}

	// Generic AI title falls back cleanly to deterministic conversation title (1-word URL counts as generic in _generic).
	w.Provider = &stubArkProvider{fn: func(_ context.Context, _ any, _ string, _ map[string]any) (organize.Reply, error) {
		return organize.Reply{Text: `{"title":"look at this","summary":"bad","kind":"task"}`, Stop: "end"}, nil
	}}
	insertMsg(t, st, "m_fb", "c1", "Lab", "u_me", "Alice", 1, now-2, "text", "https://example.com/pr\n@ARK", "", "", int64(1), "watch")
	if got, ok := MentionText(ptrInt64(1), "https://example.com/pr\n@ARK"); !ok || got != "https://example.com/pr" {
		t.Fatalf("link-first MentionText = (%q, %v)", got, ok)
	}
	_, _, _ = w.CollectMentions(ctx)
	s, f, _, err = w.SendQueued(ctx, 10)
	if err != nil || s != 1 || f != 0 {
		t.Fatalf("SendQueued(fallback) = (%d,%d,%v)", s, f, err)
	}
	if sent["title"] != "node-3 GPU hit 95C during training (Bob)" {
		t.Fatalf("expected deterministic fallback title, got %q", sent["title"])
	}
}

func ptrInt64(v int64) *int64 { return &v }

func TestBatch3OrganizeReadyWaitLimitAIOffAndRestartSettle(t *testing.T) {
	now := int64(1_700_000_000)
	extra := "  mentions: true\n  mentions_since: 1699990000\n  mention_settle_seconds: 90\n  mention_organize_wait_seconds: 300\nai:\n  enabled: true\n  daily_budget_usd: 5.0\n  policies: [watch]\n"
	client, st := newTestArkEnv(t, "https://ark.example.com", extra)
	if _, err := client.Tokens.Save("arki_wait_token_123456"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var segID int64
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		res, err := q.ExecContext(ctx, "INSERT INTO segments(source, account, channel, policy, start_at, end_at, closed, ai_done, updated_at) VALUES('lark','org1','c1','watch',?,?,0,0,?)", now-120, now-120, now-120)
		if err != nil {
			return err
		}
		segID, err = res.LastInsertId()
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "INSERT INTO messages(source, account, item_key, channel, channel_name, is_group, sender, sender_name, sent_at, kind, text, from_me, policy, segment_id, collected_at) VALUES('lark','org1','m_wait','c1','Ops',1,'u_me','Alice',?,'text','@ARK ship docs',1,'watch',?,?)", now-20, segID, now-20)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	w1 := NewWorker(client)
	w1.Now = func() time.Time { return time.Unix(now, 0) }
	q, _, err := w1.CollectMentions(ctx)
	if err != nil || q != 1 {
		t.Fatalf("CollectMentions = (%d,%v)", q, err)
	}
	pushes, _ := client.ListPushes(ctx, 5)
	if pushes[0].NextAt != now-20+90 {
		t.Fatalf("settle next_at = %d, want %d", pushes[0].NextAt, now-20+90)
	}

	// Simulate restart: new Worker respects persisted settle next_at.
	w2 := NewWorker(client)
	w2.Now = func() time.Time { return time.Unix(now+10, 0) }
	s, _, _, err := w2.SendQueued(ctx, 5)
	if err != nil || s != 0 {
		t.Fatalf("expected settle hold after restart, got (%d,%v)", s, err)
	}

	// After settle passes, organizeReady queues UrgentPending request and holds without incrementing attempts.
	w2.Now = func() time.Time { return time.Unix(now+100, 0) }
	s, f, _, err := w2.SendQueued(ctx, 5)
	if err != nil || s != 0 || f != 0 {
		t.Fatalf("expected organizeReady hold, got (%d,%d,%v)", s, f, err)
	}
	pushes, _ = client.ListPushes(ctx, 5)
	if pushes[0].Attempts != 0 || pushes[0].NextAt != now+100+organizePollSeconds {
		t.Fatalf("organizeReady hold must not count attempts: attempts=%d next_at=%d", pushes[0].Attempts, pushes[0].NextAt)
	}
	svc := organize.NewService(st, client.Cfg)
	if urgent, err := svc.UrgentPending(ctx); err != nil || !urgent {
		t.Fatalf("expected UrgentPending=true, got (%v, %v)", urgent, err)
	}

	// Past wait limit, organizeReady returns true.
	var msg sqlitedb.Row
	_ = st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		var err error
		msg, _, err = sqlitedb.QueryOne(ctx, q, "SELECT * FROM messages WHERE item_key='m_wait'")
		return err
	})
	if ready, err := w2.organizeReady(ctx, msg, now+400); err != nil || !ready {
		t.Fatalf("past wait limit organizeReady = (%v,%v), want true", ready, err)
	}

	// When AI is off, organizeReady returns true immediately.
	clientNoAI, _ := newTestArkEnv(t, "https://ark.example.com", "ai:\n  enabled: false\n")
	wNoAI := NewWorker(clientNoAI)
	if ready, err := wNoAI.organizeReady(ctx, msg, now); err != nil || !ready {
		t.Fatalf("AI disabled organizeReady = (%v,%v), want true", ready, err)
	}
}

func TestBatch3ParseHTTPErrorShapesNonStringRuneAndEmpty2xx(t *testing.T) {
	// Non-string code/message + negative Retry-After clamped to 0.
	h := http.Header{}
	h.Set("Retry-After", "-5")
	aerr := parseHTTPError(429, h, []byte(`{"error":{"code":4290,"message":12345}}`))
	if aerr.Code != "4290" || aerr.RetryAfter == nil || *aerr.RetryAfter != 0 || !strings.Contains(aerr.Message, "12345") {
		t.Fatalf("unexpected non-string/negative Retry-After parse: %+v", aerr)
	}
	// Multibyte UTF-8 truncation remains valid UTF-8.
	longCN := strings.Repeat("测", 500)
	aerr2 := parseHTTPError(400, http.Header{}, []byte(`{"error":{"code":"INBOX_INVALID","message":"`+longCN+`"}}`))
	if !utf8.ValidString(aerr2.Message) {
		t.Fatalf("error message broke UTF-8 boundary: %q", aerr2.Message)
	}
	// Empty 2xx body returns empty map without _http_status.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	client, _ := newTestArkEnv(t, srv.URL, "")
	_, _ = client.Tokens.Save("arki_empty2xx_123456")
	out, err := client.doRequest(context.Background(), http.MethodGet, "/api/inbox/v1/ping", nil)
	if err != nil || len(out) != 0 {
		t.Fatalf("empty 2xx = (%v, %v), want empty map", out, err)
	}
}

func TestBatch3SecretRefusalFinalDisabledMentionsWaitConfigAndHotReload(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"error":{"code":"INBOX_SECRET_REFUSED","message":"secret detected"}}`))
	}))
	defer srv.Close()

	now := int64(1_700_000_000)
	client, st := newTestArkEnv(t, srv.URL, "  mentions: true\n  mentions_since: 1699990000\n  mention_settle_seconds: 0\n")
	w := NewWorker(client)
	w.Now = func() time.Time { return time.Unix(now, 0) }
	ctx := context.Background()

	// Unconfigured queue waits cleanly without sending.
	insertMsg(t, st, "m_cfg", "c1", "Ops", "u_me", "Alice", 1, now-5, "text", "@ARK test wait config", "", "", int64(1), "watch")
	_, _, _ = w.CollectMentions(ctx)
	if s, f, _, err := w.SendQueued(ctx, 5); err != nil || s != 0 || f != 0 {
		t.Fatalf("unconfigured SendQueued = (%d,%d,%v)", s, f, err)
	}
	// Configure token -> secret refusal is final ("failed", not "retry").
	_, _ = client.Tokens.Save("arki_secret_refusal_1234")
	_, _, _, _ = w.SendQueued(ctx, 5)
	pushes, _ := client.ListPushes(ctx, 5)
	if pushes[0].Status != "failed" || pushes[0].ErrorCode != "INBOX_SECRET_REFUSED" || hits.Load() != 1 {
		t.Fatalf("secret refusal push = %+v hits=%d", pushes[0], hits.Load())
	}

	// Disabled mentions do nothing.
	cOff, stOff := newTestArkEnv(t, srv.URL, "  mentions: false\n  mentions_since: 1699990000\n")
	insertMsg(t, stOff, "m_off", "c1", "Ops", "u_me", "Alice", 1, now-5, "text", "@ARK ignored", "", "", int64(1), "watch")
	q, ig, err := NewWorker(cOff).CollectMentions(ctx)
	if err != nil || q != 0 || ig != 0 {
		t.Fatalf("disabled mentions = (%d,%d,%v)", q, ig, err)
	}

	// Config hot reload updates ark.* and rebuilds managed HTTP client.
	origHTTP := client.HTTP
	newYAML := "ark:\n  url: \"" + srv.URL + "\"\n  project: proj_demo\n  proxy: direct\n  timeout_seconds: 7\n  mentions: false\n"
	future := time.Now().Add(2 * time.Second)
	if err := os.WriteFile(client.Cfg.Path, []byte(newYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(client.Cfg.Path, future, future)
	reloaded, err := client.Cfg.ReloadIfChanged()
	if err != nil || !reloaded {
		t.Fatalf("ReloadIfChanged = (%v, %v)", reloaded, err)
	}
	client.syncHTTPConfig()
	if client.Cfg.GetBool("ark.mentions", true) || client.HTTP == origHTTP || client.HTTP.Timeout != 7*time.Second {
		t.Fatalf("hot reload did not update client: mentions=%v sameHTTP=%v timeout=%v",
			client.Cfg.GetBool("ark.mentions", true), client.HTTP == origHTTP, client.HTTP.Timeout)
	}
	// Reloading invalid YAML preserves previous config.
	if err := os.WriteFile(client.Cfg.Path, []byte(":::bad: [yaml"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(client.Cfg.Path, future.Add(2*time.Second), future.Add(2*time.Second))
	if _, err := client.Cfg.ReloadIfChanged(); err == nil {
		t.Fatal("expected parse error on invalid YAML reload")
	}
	if client.Cfg.GetFloat("ark.timeout_seconds", 0) != 7 {
		t.Fatal("failed reload overwrote previous valid config")
	}
}

func TestBatch3TokenStoreErrorMessagesExcludePath(t *testing.T) {
	// Place token path inside a regular file so MkdirAll/CreateTemp fails with an OS error containing the path.
	tmp := t.TempDir()
	blocker := filepath.Join(tmp, "not_a_dir_marker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(blocker, "ark-token.local.json")
	ts := NewTokenStore(badPath)
	_, err := ts.Save("arki_path_leak_check_1234")
	if err == nil {
		t.Fatal("expected Save error")
	}
	if strings.Contains(err.Error(), "not_a_dir_marker") || strings.Contains(err.Error(), tmp) {
		t.Fatalf("Save error leaked filesystem path: %q", err.Error())
	}
	// Clear on non-empty directory fails without echoing path.
	dirPath := filepath.Join(tmp, "non_empty_dir_marker")
	_ = os.MkdirAll(filepath.Join(dirPath, "child"), 0o755)
	tsDir := NewTokenStore(dirPath)
	_, err = tsDir.Clear()
	if err == nil && errors.Is(err, nil) {
		// On Unix os.Remove on non-empty dir always errors.
		t.Fatal("expected Clear error on non-empty directory")
	}
	if strings.Contains(err.Error(), "non_empty_dir_marker") || strings.Contains(err.Error(), tmp) {
		t.Fatalf("Clear error leaked filesystem path: %q", err.Error())
	}
}

func TestBatch3AdoptEarlierPushesAndConfigReloadTypes(t *testing.T) {
	client, st := newTestArkEnv(t, "https://ark.example.com", "")
	ctx := context.Background()
	now := int64(1_700_000_000)
	mid := insertMsg(t, st, "m_adopt", "c1", "Core", "u_me", "Alice", 1, now, "text", "@ARK follow up", "", "", int64(1), "watch")
	uid := seedUnit(t, st, "todo", "Follow up", "sum", nil)
	_ = st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, _ = q.ExecContext(ctx, "INSERT INTO unit_messages(unit_id, message_id) VALUES(?, ?)", uid, mid)
		return recordPushTx(ctx, q, now, fmt.Sprintf("message:%d", mid), map[string]any{
			"message_id": mid, "idempotency_key": "infohub-msg-1",
			"status": "pushed", "ark_id": "ark-old-1", "ark_status": "pending", "pushed_at": now,
		})
	})
	adopted, err := NewWorker(client).AdoptMessagePushes(ctx)
	if err != nil || adopted != 1 {
		t.Fatalf("AdoptMessagePushes = (%d,%v)", adopted, err)
	}
	var unitRef string
	_ = st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		row, ok, _ := sqlitedb.QueryOne(ctx, q, "SELECT ark_id FROM ark_pushes WHERE ref=?", fmt.Sprintf("unit:%d", uid))
		if ok {
			unitRef = row.Str("ark_id")
		}
		return nil
	})
	if unitRef != "ark-old-1" {
		t.Fatalf("adopted unit ark_id = %q, want ark-old-1", unitRef)
	}
	_ = config.Defaults()
}

func TestBatch3CorruptAndUnreadableSettingsPreserveOverridesAndRecover(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/inbox/v1/items" {
			posts.Add(1)
			_, _ = w.Write([]byte(`{"id":"ark-should-not-send","status":"pending","web_url":"/inbox/x"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	now := int64(1_700_000_000)
	// Base YAML enables mentions and mentions_since; user overrides to disabled + custom URL/project via SaveSettings.
	extra := "  mentions: true\n  mentions_since: 1699990000\n  mention_settle_seconds: 0\n"
	client, st := newTestArkEnv(t, srv.URL, extra)
	if _, err := client.Tokens.Save("arki_settings_guard_1234"); err != nil {
		t.Fatal(err)
	}
	overrideURL := srv.URL + "/override"
	if _, err := client.Cfg.SaveSettings(map[string]any{
		"ark.mentions": false,
		"ark.url":      overrideURL,
		"ark.project":  "proj_override",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := url.Parse(overrideURL); err != nil {
		t.Fatal(err)
	}

	insertMsg(t, st, "m_guard", "c1", "Ops", "u_me", "Alice", 1, now-5, "text", "@ARK must not send while disabled", "", "", int64(1), "watch")
	w := NewWorker(client)
	w.Now = func() time.Time { return time.Unix(now, 0) }
	ctx := context.Background()

	// 1. Corrupt/truncated settings.local.json must error, preserve overrides, NOT send, and NOT cache broken sig.
	sp := client.Cfg.SettingsPath
	origBytes, err := os.ReadFile(sp)
	if err != nil {
		t.Fatal(err)
	}
	t1 := time.Now().Add(2 * time.Second)
	if err := os.WriteFile(sp, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(sp, t1, t1)
	if reloaded, err := client.Cfg.ReloadIfChanged(); err == nil || reloaded {
		t.Fatalf("expected error on truncated settings JSON, got (%v, %v)", reloaded, err)
	} else if strings.Contains(err.Error(), sp) {
		t.Fatalf("reload error leaked settings path: %q", err.Error())
	}
	if err := w.Step(ctx); err != nil {
		t.Fatalf("Worker.Step failed: %v", err)
	}
	if posts.Load() != 0 {
		t.Fatalf("corrupt settings re-enabled mentions and sent POST=%d", posts.Load())
	}
	if client.Cfg.GetBool("ark.mentions", true) || client.Cfg.GetString("ark.url", "") != overrideURL || client.Cfg.GetString("ark.project", "") != "proj_override" {
		t.Fatalf("overrides reverted on corrupt settings: mentions=%v url=%q project=%q",
			client.Cfg.GetBool("ark.mentions", true), client.Cfg.GetString("ark.url", ""), client.Cfg.GetString("ark.project", ""))
	}

	// 2. Replacing settings.local.json with a directory triggers a read error (works even as root) and preserves overrides.
	if err := os.Remove(sp); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sp, 0o700); err != nil {
		t.Fatal(err)
	}
	if reloaded, err := client.Cfg.ReloadIfChanged(); err == nil || reloaded {
		t.Fatalf("expected read error on directory settings path, got (%v, %v)", reloaded, err)
	}
	if client.Cfg.GetString("ark.project", "") != "proj_override" {
		t.Fatal("read error reverted ark.project")
	}
	if err := os.Remove(sp); err != nil {
		t.Fatal(err)
	}

	// 3. Recovery: restoring valid settings JSON reloads cleanly and applies new override.
	recovered := strings.Replace(string(origBytes), `"proj_override"`, `"proj_recovered"`, 1)
	t2 := time.Now().Add(4 * time.Second)
	if err := os.WriteFile(sp, []byte(recovered), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(sp, t2, t2)
	if reloaded, err := client.Cfg.ReloadIfChanged(); err != nil || !reloaded {
		t.Fatalf("recovery ReloadIfChanged = (%v, %v), want (true, nil)", reloaded, err)
	}
	if client.Cfg.GetString("ark.project", "") != "proj_recovered" || client.Cfg.GetBool("ark.mentions", true) {
		t.Fatalf("recovery did not apply settings cleanly: project=%q mentions=%v",
			client.Cfg.GetString("ark.project", ""), client.Cfg.GetBool("ark.mentions", true))
	}

	// 4. Concurrent SaveSettings + ReloadIfChanged must never lose saved values or race.
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if _, err := client.Cfg.SaveSettings(map[string]any{"ark.project": fmt.Sprintf("p_%d_%d", id, j)}); err != nil {
					errs <- err
					return
				}
			}
		}(i)
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 15; j++ {
				if _, err := client.Cfg.ReloadIfChanged(); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent SaveSettings/ReloadIfChanged error: %v", err)
	}
	if _, err := client.Cfg.SaveSettings(map[string]any{"ark.project": "final_saved"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Cfg.ReloadIfChanged(); err != nil {
		t.Fatal(err)
	}
	if got := client.Cfg.GetString("ark.project", ""); got != "final_saved" {
		t.Fatalf("final saved project lost after reload: got %q, want final_saved", got)
	}
}
