// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package ark

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"infohub/go/internal/config"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

func newTestArkEnv(t *testing.T, serverURL string, extraYAML string) (*Client, *store.Store) {
	t.Helper()
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := "ark:\n  url: \"" + serverURL + "\"\n  project: proj_demo\n" + extraYAML
	yamlPath := filepath.Join(cfgDir, "hub.local.yaml")
	if err := os.WriteFile(yamlPath, []byte(yaml), 0o644); err != nil {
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
	client := NewClient(cfg, st)
	client.Sleep = func(time.Duration) {}
	return client, st
}

func seedUnit(t *testing.T, st *store.Store, kind, title, summary string, tags []string) int64 {
	t.Helper()
	var uid int64
	err := st.DB().WriteTx(context.Background(), func(q sqlitedb.Querier) error {
		now := time.Now().Unix()
		res, err := q.ExecContext(context.Background(),
			"INSERT INTO units(key, kind, title, summary, status, origin, created_at, updated_at, last_activity_at) VALUES(?,?,?,?, 'open', 'ai', ?, ?, ?)",
			"u:"+title, kind, title, summary, now, now, now)
		if err != nil {
			return err
		}
		uid, err = res.LastInsertId()
		if err != nil {
			return err
		}
		for _, tag := range tags {
			_, _ = q.ExecContext(context.Background(), "INSERT OR IGNORE INTO unit_tags(unit_id, tag) VALUES(?, ?)", uid, tag)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return uid
}

func TestTokenStoreMaskingPermsAndRemoval(t *testing.T) {
	ts := NewTokenStore(filepath.Join(t.TempDir(), "config", "ark-token.local.json"))
	if _, err := ts.Save("bad_token"); err == nil {
		t.Fatal("expected invalid token prefix error")
	}
	status, err := ts.Save("arki_testtoken_1234567890abcd")
	if err != nil {
		t.Fatal(err)
	}
	if !status.Set || status.Last4 != "abcd" {
		t.Fatalf("TokenStatus = %+v, want Set=true Last4=abcd", status)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(ts.Path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("token perms = %o, want 0600", fi.Mode().Perm())
		}
	}
	cleared, err := ts.Clear()
	if err != nil || cleared.Set || cleared.Last4 != "" {
		t.Fatalf("Clear = (%+v, %v)", cleared, err)
	}
	if tok, err := ts.Load(); err != nil || tok != "" {
		t.Fatalf("Load after Clear = (%q, %v)", tok, err)
	}
}

func TestPingPushIdempotencyRetryAndSecretRefusal(t *testing.T) {
	var attempts atomic.Int32
	var gotPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer arki_valid_token_9876" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"INBOX_TOKEN_INVALID","message":"bad token"}}`))
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/inbox/v1/ping":
			_, _ = w.Write([]byte(`{"ok":true,"label":"test-hub"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/inbox/v1/items":
			n := attempts.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"message":"busy"}}`))
				return
			}
			if n == 2 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"code":"INBOX_RATE_LIMITED"}}`))
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&gotPayload)
			_, _ = w.Write([]byte(`{"id":"item-42","status":"pending","web_url":"/inbox/42"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/inbox/v1/items/item-42":
			_, _ = w.Write([]byte(`{"id":"item-42","status":"accepted"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, st := newTestArkEnv(t, srv.URL, "")
	if _, err := client.Tokens.Save("arki_valid_token_9876"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Ping(context.Background()); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}

	// Build an oversized body + hidden tags + non-hidden tags to verify stripping & 64 KiB trim loop.
	huge := strings.Repeat("a", 25000)
	tags := []string{"type:todo", "source:lark", "channel:Ops", "person:Alice", "ark:pushed", "status:open", "alpha", "beta", "alpha"}
	uid := seedUnit(t, st, "todo", "Ship   release   notes", huge, tags)

	res, err := client.PushUnit(context.Background(), uid, "urgent note")
	if err != nil {
		t.Fatalf("PushUnit failed: %v", err)
	}
	if !res.OK || res.Push.ArkID != "item-42" || !strings.HasPrefix(res.Push.WebURL, srv.URL) {
		t.Fatalf("PushResult = %+v", res)
	}
	if attempts.Load() != 3 {
		t.Fatalf("expected 3 attempts (503 -> 429 -> 200), got %d", attempts.Load())
	}
	if gotPayload["kind"] != "task" {
		t.Fatalf("kind = %v, want task", gotPayload["kind"])
	}
	if gotPayload["title"] != "Ship release notes" {
		t.Fatalf("title = %v", gotPayload["title"])
	}
	if !strings.HasPrefix(gotPayload["idempotency_key"].(string), "infohub-unit-") {
		t.Fatalf("idempotency_key = %v", gotPayload["idempotency_key"])
	}
	rawTags, _ := gotPayload["tags"].([]any)
	if len(rawTags) != 2 || rawTags[0] != "alpha" || rawTags[1] != "beta" {
		t.Fatalf("tags = %#v, want [alpha beta]", rawTags)
	}

	// PushStatus updates ark_status from remote.
	updated, err := client.PushStatus(context.Background(), uid)
	if err != nil || updated.ArkStatus != "accepted" {
		t.Fatalf("PushStatus = (%+v, %v)", updated, err)
	}

	// Secret detection refuses locally without hitting server.
	beforeAttempts := attempts.Load()
	secretUID := seedUnit(t, st, "note", "Rotate key", "password: supersecretvalue123", nil)
	_, serr := client.PushUnit(context.Background(), secretUID, "")
	var aerr *ArkError
	if !errors.As(serr, &aerr) || aerr.Code != "INBOX_SECRET_REFUSED" {
		t.Fatalf("expected INBOX_SECRET_REFUSED, got %v", serr)
	}
	if attempts.Load() != beforeAttempts {
		t.Fatal("secret refusal must not make an HTTP request")
	}

	// Kind & source maps.
	if MapKind("topic") != "idea" || MapSource("lark") != "feishu" || MapSource("slack") != "slack" {
		t.Fatal("kind/source mapping mismatch")
	}
}

func TestMentionWorkerOwnerCheckAndBackoff(t *testing.T) {
	var failToken atomic.Bool
	failToken.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failToken.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"INBOX_TOKEN_INVALID","message":"expired"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"item-99","status":"pending","web_url":"/inbox/99"}`))
	}))
	defer srv.Close()

	now := int64(1_700_000_000)
	client, st := newTestArkEnv(t, srv.URL, "  mentions: true\n  mentions_since: 1699999000\n  mention_settle_seconds: 60\n")
	if _, err := client.Tokens.Save("arki_valid_token_9876"); err != nil {
		t.Fatal(err)
	}
	w := NewWorker(client)
	w.Now = func() time.Time { return time.Unix(now, 0) }
	ctx := context.Background()

	// Seed 3 messages: owner @ARK (line 2), other user @ARK (from_me=NULL), and non-mention @arkbot.
	err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx, `
INSERT INTO messages(source, account, item_key, channel, channel_name, is_group, sender, sender_name, sent_at, kind, text, from_me, policy, collected_at)
VALUES
  ('lark','a','m1','c1','Ops',1,'u_me','Alice',?,'text',?,1,'watch',?),
  ('lark','a','m2','c1','Ops',1,'u_bob','Bob',?,'text','@ARK please run this',NULL,'watch',?),
  ('lark','a','m3','c1','Ops',1,'u_me','Alice',?,'text','@arkbot hello',1,'watch',?)`,
			now-120, "https://example.com/spec\n@ARK: review this token=abc123", now,
			now-120, now,
			now-120, now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	queued, ignored, err := w.CollectMentions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if queued != 1 || ignored != 1 {
		t.Fatalf("CollectMentions = (queued=%d, ignored=%d), want (1, 1)", queued, ignored)
	}

	// First send fails with INBOX_TOKEN_INVALID -> retry backoff >= 600s, payload persisted.
	sent, failed, _, err := w.SendQueued(ctx, 10)
	if err != nil || sent != 0 || failed != 1 {
		t.Fatalf("SendQueued(token invalid) = (%d,%d,%v)", sent, failed, err)
	}
	pushes, err := client.ListPushes(ctx, 10)
	if err != nil || len(pushes) != 2 {
		t.Fatalf("ListPushes = (%+v, %v)", pushes, err)
	}
	var retryRow PushRow
	for _, p := range pushes {
		if p.Status == "retry" {
			retryRow = p
		}
	}
	if retryRow.ErrorCode != "INBOX_TOKEN_INVALID" || retryRow.NextAt-now < 600 {
		t.Fatalf("expected >=600s backoff on INBOX_TOKEN_INVALID, got %+v", retryRow)
	}

	// Advance clock past backoff, allow server to succeed -> sends persisted payload.
	now = retryRow.NextAt + 1
	failToken.Store(false)
	sent, failed, _, err = w.SendQueued(ctx, 10)
	if err != nil || sent != 1 || failed != 0 {
		t.Fatalf("SendQueued(recovery) = (%d,%d,%v)", sent, failed, err)
	}

	// Verify Retry resets the ignored row.
	var ignoredID int64
	for _, p := range pushes {
		if p.Status == "ignored" {
			ignoredID = p.ID
		}
	}
	if ignoredID == 0 {
		t.Fatalf("missing ignored push row in %+v", pushes)
	}
	ok, err := client.Retry(ctx, ignoredID)
	if err != nil || !ok {
		t.Fatalf("Retry = (%v, %v)", ok, err)
	}
}
