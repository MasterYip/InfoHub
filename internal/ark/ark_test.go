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
	"os"
	"path/filepath"
	"runtime"
	"strconv"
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

func TestRefreshStatusWrapper(t *testing.T) {
	var returnTitle atomic.Bool
	returnTitle.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/inbox/v1/items" {
			_, _ = w.Write([]byte(`{"id":"item-wrapper","status":"pending","web_url":"/inbox/w"}`))
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/inbox/v1/items/item-wrapper" {
			if returnTitle.Load() {
				_, _ = w.Write([]byte(`{"id":"item-wrapper","status":"accepted","title":"Updated ARK title"}`))
			} else {
				_, _ = w.Write([]byte(`{"id":"item-wrapper","status":"filed"}`))
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client, st := newTestArkEnv(t, srv.URL, "")
	if _, err := client.Tokens.Save("arki_valid_token_9876"); err != nil {
		t.Fatal(err)
	}
	uid := seedUnit(t, st, "todo", "Check wrapper", "body", nil)
	if _, err := client.PushUnit(context.Background(), uid, ""); err != nil {
		t.Fatal(err)
	}
	res, err := client.RefreshStatus(context.Background(), uid)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Push.ArkStatus != "accepted" || res.Title != "Updated ARK title" {
		t.Fatalf("RefreshStatus = %+v", res)
	}

	returnTitle.Store(false)
	res2, err := client.RefreshStatus(context.Background(), uid)
	if err != nil {
		t.Fatal(err)
	}
	if !res2.OK || res2.Push.ArkStatus != "filed" || res2.Title != nil {
		t.Fatalf("RefreshStatus(no title) = %+v", res2)
	}
}

func TestMentionMergeEscapesArkID(t *testing.T) {
	var gotRawPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/inbox/v1/items/") {
			gotRawPath = r.URL.EscapedPath()
			if r.URL.RawQuery != "" {
				gotRawPath += "?" + r.URL.RawQuery
			}
			_, _ = w.Write([]byte(`{"status":"pending"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	now := int64(1_700_000_000)
	client, st := newTestArkEnv(t, srv.URL, "  mentions: true\n  mentions_since: 1699999000\n  mention_settle_seconds: 10\n")
	if _, err := client.Tokens.Save("arki_valid_token_9876"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	uid := seedUnit(t, st, "todo", "Merge target", "body", nil)
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		if _, err := q.ExecContext(ctx, `
INSERT INTO messages(source, account, item_key, channel, channel_name, is_group, sender, sender_name, sent_at, kind, text, from_me, policy, collected_at)
VALUES('lark','a','mm1','c1','Ops',1,'u_me','Alice',?,'text','@ARK follow up',1,'watch',?)`, now-60, now); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO unit_messages(unit_id, message_id) VALUES(?, 1)`, uid); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `
INSERT INTO ark_pushes(ref, unit_id, idempotency_key, status, ark_id, ark_status, created_at, updated_at)
VALUES(?, ?, ?, 'pushed', 'dir/item?a=1#frag', 'pending', ?, ?)`, "unit:"+strconv.FormatInt(uid, 10), uid, "infohub-unit-"+strconv.FormatInt(uid, 10), now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w := NewWorker(client)
	w.Now = func() time.Time { return time.Unix(now, 0) }
	if _, _, err := w.CollectMentions(ctx); err != nil {
		t.Fatal(err)
	}
	_, _, merged, err := w.SendQueued(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if merged != 1 {
		t.Fatalf("merged = %d, want 1", merged)
	}
	const want = "/api/inbox/v1/items/dir%2Fitem%3Fa=1%23frag"
	if gotRawPath != want {
		t.Fatalf("escaped path = %q, want %q", gotRawPath, want)
	}
}

func TestWorkerRunLogsStepError(t *testing.T) {
	// Verify stepErrorSummary omits arbitrary error details/secrets.
	const secret = "arki_secret_should_not_log"
	if got := stepErrorSummary(&ArkError{Message: secret, Code: "INBOX_TOKEN_INVALID", Status: 401}); strings.Contains(got, secret) || !strings.Contains(got, "INBOX_TOKEN_INVALID") || !strings.Contains(got, "401") {
		t.Fatalf("stepErrorSummary(ArkError) = %q", got)
	}
	if got := stepErrorSummary(errors.New("raw detail " + secret)); strings.Contains(got, secret) || !strings.Contains(got, "error_type=") {
		t.Fatalf("stepErrorSummary(generic) = %q", got)
	}

	client, st := newTestArkEnv(t, "http://127.0.0.1:1", "  mentions: true\n")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	logCh := make(chan string, 4)
	w := NewWorker(client)
	w.Logf = func(format string, args ...any) {
		rendered := fmt.Sprintf(format, args...)
		select {
		case logCh <- rendered:
		default:
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		w.Run(ctx, 50*time.Millisecond)
		close(done)
	}()
	select {
	case msg := <-logCh:
		if !strings.Contains(msg, "ark worker adopt error: error_type=") {
			t.Fatalf("unexpected rendered log: %q", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected Worker.Run to log step error on closed store")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Worker.Run did not stop after cancel")
	}
}

func TestRefreshStatusDoesNotOverwriteNewArkID(t *testing.T) {
	inFlight := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/inbox/v1/items/ark-old" {
			close(inFlight)
			<-release
			_, _ = w.Write([]byte(`{"id":"ark-old","status":"accepted","title":"Old"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client, st := newTestArkEnv(t, srv.URL, "")
	if _, err := client.Tokens.Save("arki_valid_token_9876"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	uid := seedUnit(t, st, "todo", "Concurrent repush", "body", nil)
	ref := "unit:" + strconv.FormatInt(uid, 10)
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx, `
INSERT INTO ark_pushes(ref, unit_id, idempotency_key, status, ark_id, ark_status, created_at, updated_at)
VALUES(?, ?, 'infohub-unit-race', 'pushed', 'ark-old', 'pending', 1700000000, 1700000000)`, ref, uid)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var res PushStatusResult
	done := make(chan error, 1)
	go func() {
		var err error
		res, err = client.RefreshStatus(ctx, uid)
		done <- err
	}()
	<-inFlight
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx, `UPDATE ark_pushes SET ark_id='ark-new', ark_status='pending' WHERE ref=?`, ref)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if res.Push.ArkID != "ark-new" || res.Push.ArkStatus != "pending" || res.Title != nil {
		t.Fatalf("RefreshStatus leaked stale title or wrong row: %+v", res)
	}
	var gotID, gotStatus string
	if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT ark_id, ark_status FROM ark_pushes WHERE ref=?", ref)
		if err != nil || !ok {
			return err
		}
		gotID, gotStatus = row.Str("ark_id"), row.Str("ark_status")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if gotID != "ark-new" || gotStatus != "pending" {
		t.Fatalf("stale RefreshStatus overwrote new ark_id: got (%q, %q), want (ark-new, pending)", gotID, gotStatus)
	}

	// Row deleted mid-refresh must return ErrNotFound.
	delInFlight := make(chan struct{})
	delRelease := make(chan struct{})
	delSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(delInFlight)
		<-delRelease
		_, _ = w.Write([]byte(`{"id":"ark-new","status":"accepted","title":"Gone"}`))
	}))
	defer delSrv.Close()
	client.BaseURL = delSrv.URL
	delDone := make(chan error, 1)
	go func() {
		_, err := client.RefreshStatus(ctx, uid)
		delDone <- err
	}()
	<-delInFlight
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx, `DELETE FROM ark_pushes WHERE ref=?`, ref)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	close(delRelease)
	if err := <-delDone; !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted-during-refresh err = %v, want ErrNotFound", err)
	}
}

func TestMentionMergeStaleArkIDRequeuesCleanly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var postCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/inbox/v1/items":
			postCount.Add(1)
			_, _ = w.Write([]byte(`{"id":"new","status":"pending","title":"New"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/inbox/v1/items/old":
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
			_, _ = w.Write([]byte(`{"id":"old","status":"proposed","title":"Old"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/inbox/v1/items/new":
			_, _ = w.Write([]byte(`{"id":"new","status":"pending","title":"New"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	now := int64(1_700_000_000)
	client, st := newTestArkEnv(t, srv.URL, "  mentions: true\n  mentions_since: 1699999000\n  mention_settle_seconds: 10\n")
	if _, err := client.Tokens.Save("arki_test_dummy_0000"); err != nil {
		t.Fatal(err)
	}
	uid := seedUnit(t, st, "todo", "Audit", "body", nil)
	unitRef := "unit:" + strconv.FormatInt(uid, 10)
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		if _, err := q.ExecContext(ctx, `
INSERT INTO messages(source, account, item_key, channel, channel_name, is_group, sender, sender_name, sent_at, kind, text, from_me, policy, collected_at)
VALUES('lark','a','repush1','c','Ops',1,'u','Test',?,'text','@ARK follow up',1,'watch',?)`, now-60, now); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO unit_messages(unit_id, message_id) VALUES(?, 1)`, uid); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `
INSERT INTO ark_pushes(ref, unit_id, idempotency_key, status, ark_id, ark_status, created_at, updated_at)
VALUES(?, ?, 'orig', 'pushed', 'old', 'proposed', ?, ?)`, unitRef, uid, now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	w := NewWorker(client)
	w.Now = func() time.Time { return time.Unix(now, 0) }
	if _, _, err := w.CollectMentions(ctx); err != nil {
		t.Fatal(err)
	}

	type sendOut struct {
		sent, failed, merged int
		err                  error
	}
	done := make(chan sendOut, 1)
	go func() {
		s, f, m, err := w.SendQueued(ctx, 10)
		done <- sendOut{s, f, m, err}
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	repush, err := client.PushUnit(ctx, uid, "new note")
	close(release)
	out1 := <-done
	if err != nil || repush.Push.ArkID != "new" || repush.Push.ArkStatus != "pending" {
		t.Fatalf("repush failed: %+v %v", repush, err)
	}
	if out1.err != nil || out1.sent != 0 || out1.failed != 0 || out1.merged != 0 {
		t.Fatalf("stale merge cycle = %+v, want (0,0,0,nil)", out1)
	}

	// Unit row must stay new/pending, and message row must stay queued without linking old ID.
	var unitID, unitStatus, msgStatus, msgArkID string
	var msgDup int64
	if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		ur, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT ark_id, ark_status FROM ark_pushes WHERE ref=?", unitRef)
		if err != nil || !ok {
			return err
		}
		unitID, unitStatus = ur.Str("ark_id"), ur.Str("ark_status")
		mr, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT status, ark_id, duplicate FROM ark_pushes WHERE message_id=1")
		if err != nil || !ok {
			return err
		}
		msgStatus, msgArkID, msgDup = mr.Str("status"), mr.Str("ark_id"), mr.Int("duplicate")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if unitID != "new" || unitStatus != "pending" {
		t.Fatalf("unit row corrupted: got (%q, %q), want (new, pending)", unitID, unitStatus)
	}
	if msgStatus != "queued" || msgArkID != "" || msgDup != 0 {
		t.Fatalf("mention row must stay queued without old ark_id: status=%q ark_id=%q dup=%d", msgStatus, msgArkID, msgDup)
	}

	// Retry once: should merge onto new/pending without creating a duplicate POST.
	sent2, failed2, merged2, err := w.SendQueued(ctx, 10)
	if err != nil || sent2 != 0 || failed2 != 0 || merged2 != 1 {
		t.Fatalf("retry SendQueued = (%d,%d,%d,%v), want (0,0,1,nil)", sent2, failed2, merged2, err)
	}
	if postCount.Load() != 1 {
		t.Fatalf("expected exactly 1 POST (repush only, no duplicate), got %d", postCount.Load())
	}
	if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		mr, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT status, ark_id, ark_status, duplicate FROM ark_pushes WHERE message_id=1")
		if err != nil || !ok {
			return err
		}
		if mr.Str("status") != "pushed" || mr.Str("ark_id") != "new" || mr.Str("ark_status") != "pending" || mr.Int("duplicate") != 1 {
			t.Fatalf("unexpected mention row after retry: %+v", mr)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSendQueuedPropagatesMessageReadError(t *testing.T) {
	now := int64(1_700_000_000)
	client, st := newTestArkEnv(t, "http://127.0.0.1:1", "  mentions: true\n  mentions_since: 1699999000\n  mention_settle_seconds: 10\n")
	if _, err := client.Tokens.Save("arki_test_dummy_0000"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		if _, err := q.ExecContext(ctx, `
INSERT INTO ark_pushes(ref, message_id, idempotency_key, status, next_at, created_at, updated_at)
VALUES('msg:1', 1, 'infohub-msg-1', 'queued', 0, ?, ?)`, now, now); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `DROP TABLE messages`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w := NewWorker(client)
	w.Now = func() time.Time { return time.Unix(now, 0) }
	_, failed, _, err := w.SendQueued(ctx, 10)
	if err == nil {
		t.Fatal("expected message read error to propagate")
	}
	if failed != 0 {
		t.Fatalf("failed = %d, want 0 (must not mark row INVALID_MESSAGE on read error)", failed)
	}
	if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT status FROM ark_pushes WHERE ref='msg:1'")
		if err != nil || !ok {
			return err
		}
		if row.Str("status") != "queued" {
			t.Fatalf("row status = %q, want queued", row.Str("status"))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMentionTerminalAndNotFoundStaleStateRequeuesAndNoDuplicate(t *testing.T) {
	for _, oldState := range []string{"proposed", "filed", "rejected", "deleted"} {
		t.Run(oldState, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			started := make(chan struct{}, 1)
			release := make(chan struct{})
			var postCount atomic.Int32

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/api/inbox/v1/items":
					n := postCount.Add(1)
					if n == 1 {
						_, _ = w.Write([]byte(`{"id":"new","status":"pending","title":"New"}`))
					} else {
						_, _ = w.Write([]byte(`{"id":"extra","status":"pending","title":"Extra"}`))
					}
				case r.Method == http.MethodGet && r.URL.Path == "/api/inbox/v1/items/old":
					started <- struct{}{}
					select {
					case <-release:
					case <-ctx.Done():
						return
					}
					if oldState == "deleted" {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"error":{"code":"INBOX_NOT_FOUND","message":"gone"}}`))
						return
					}
					_, _ = w.Write([]byte(fmt.Sprintf(`{"id":"old","status":"%s"}`, oldState)))
				case r.Method == http.MethodGet && r.URL.Path == "/api/inbox/v1/items/new":
					_, _ = w.Write([]byte(`{"id":"new","status":"pending"}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			now := int64(1_700_000_000)
			client, st := newTestArkEnv(t, srv.URL, "  mentions: true\n  mentions_since: 1699999000\n  mention_settle_seconds: 10\n")
			if _, err := client.Tokens.Save("arki_test_dummy_0000"); err != nil {
				t.Fatal(err)
			}
			uid := seedUnit(t, st, "todo", "TerminalRace", "body", nil)
			unitRef := "unit:" + strconv.FormatInt(uid, 10)
			if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
				if _, err := q.ExecContext(ctx, `
INSERT INTO messages(source, account, item_key, channel, channel_name, is_group, sender, sender_name, sent_at, kind, text, from_me, policy, collected_at)
VALUES('lark','a','tr1','c','Ops',1,'u','Test',?,'text','@ARK follow up',1,'watch',?)`, now-60, now); err != nil {
					return err
				}
				if _, err := q.ExecContext(ctx, `INSERT INTO unit_messages(unit_id, message_id) VALUES(?, 1)`, uid); err != nil {
					return err
				}
				_, err := q.ExecContext(ctx, `
INSERT INTO ark_pushes(ref, unit_id, idempotency_key, status, ark_id, ark_status, created_at, updated_at)
VALUES(?, ?, 'orig', 'pushed', 'old', 'proposed', ?, ?)`, unitRef, uid, now, now)
				return err
			}); err != nil {
				t.Fatal(err)
			}

			w := NewWorker(client)
			w.Now = func() time.Time { return time.Unix(now, 0) }
			if _, _, err := w.CollectMentions(ctx); err != nil {
				t.Fatal(err)
			}

			type res struct {
				sent, failed, merged int
				err                  error
			}
			done := make(chan res, 1)
			go func() {
				s, f, m, err := w.SendQueued(ctx, 10)
				done <- res{s, f, m, err}
			}()
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			repush, err := client.PushUnit(ctx, uid, "new note")
			close(release)
			out1 := <-done
			if err != nil || repush.Push.ArkID != "new" || repush.Push.ArkStatus != "pending" {
				t.Fatalf("repush failed: %+v %v", repush, err)
			}
			if out1.err != nil || out1.sent != 0 || out1.failed != 0 || out1.merged != 0 || postCount.Load() != 1 {
				t.Fatalf("state=%s stale cycle = %+v posts=%d, want (0,0,0,nil) posts=1", oldState, out1, postCount.Load())
			}
			if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
				ur, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT ark_id, ark_status FROM ark_pushes WHERE ref=?", unitRef)
				if err != nil || !ok || ur.Str("ark_id") != "new" || ur.Str("ark_status") != "pending" {
					t.Fatalf("unit row corrupted: ok=%v row=%+v err=%v", ok, ur, err)
				}
				mr, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT status, ark_id, payload, duplicate FROM ark_pushes WHERE message_id=1")
				if err != nil || !ok || mr.Str("status") != "queued" || mr.Str("ark_id") != "" || mr.Str("payload") != "" || mr.Int("duplicate") != 0 {
					t.Fatalf("mention row not cleanly requeued: ok=%v row=%+v err=%v", ok, mr, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			// Retry cycle merges cleanly onto new/pending without creating a second POST.
			sent2, failed2, merged2, err := w.SendQueued(ctx, 10)
			if err != nil || sent2 != 0 || failed2 != 0 || merged2 != 1 || postCount.Load() != 1 {
				t.Fatalf("retry cycle = (%d,%d,%d,%v) posts=%d, want (0,0,1,nil) posts=1", sent2, failed2, merged2, err, postCount.Load())
			}
			if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
				mr, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT status, ark_id, ark_status, duplicate FROM ark_pushes WHERE message_id=1")
				if err != nil || !ok || mr.Str("status") != "pushed" || mr.Str("ark_id") != "new" || mr.Str("ark_status") != "pending" || mr.Int("duplicate") != 1 {
					t.Fatalf("unexpected mention row after retry: ok=%v row=%+v err=%v", ok, mr, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMentionTerminalNoConcurrencyCreatesNewItem(t *testing.T) {
	for _, oldState := range []string{"filed", "rejected", "deleted"} {
		t.Run(oldState, func(t *testing.T) {
			var gotKey string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/inbox/v1/items/old":
					if oldState == "deleted" {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"error":{"code":"INBOX_NOT_FOUND","message":"gone"}}`))
						return
					}
					_, _ = w.Write([]byte(fmt.Sprintf(`{"id":"old","status":"%s"}`, oldState)))
				case r.Method == http.MethodPost && r.URL.Path == "/api/inbox/v1/items":
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					gotKey, _ = body["idempotency_key"].(string)
					_, _ = w.Write([]byte(`{"id":"fresh","status":"pending"}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			now := int64(1_700_000_000)
			ctx := context.Background()
			client, st := newTestArkEnv(t, srv.URL, "  mentions: true\n  mentions_since: 1699999000\n  mention_settle_seconds: 10\n")
			if _, err := client.Tokens.Save("arki_test_dummy_0000"); err != nil {
				t.Fatal(err)
			}
			uid := seedUnit(t, st, "todo", "ClosedUnit", "body", nil)
			unitRef := "unit:" + strconv.FormatInt(uid, 10)
			if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
				if _, err := q.ExecContext(ctx, `
INSERT INTO messages(source, account, item_key, channel, channel_name, is_group, sender, sender_name, sent_at, kind, text, from_me, policy, collected_at)
VALUES('lark','a','nc1','c','Ops',1,'u','Test',?,'text','@ARK reopen work',1,'watch',?)`, now-60, now); err != nil {
					return err
				}
				if _, err := q.ExecContext(ctx, `INSERT INTO unit_messages(unit_id, message_id) VALUES(?, 1)`, uid); err != nil {
					return err
				}
				_, err := q.ExecContext(ctx, `
INSERT INTO ark_pushes(ref, unit_id, idempotency_key, status, ark_id, ark_status, created_at, updated_at)
VALUES(?, ?, 'orig', 'pushed', 'old', ?, ?, ?)`, unitRef, uid, oldState, now, now)
				return err
			}); err != nil {
				t.Fatal(err)
			}

			w := NewWorker(client)
			w.Now = func() time.Time { return time.Unix(now, 0) }
			if _, _, err := w.CollectMentions(ctx); err != nil {
				t.Fatal(err)
			}
			sent, failed, merged, err := w.SendQueued(ctx, 10)
			wantKey := fmt.Sprintf("infohub-unit-%d-msg-1", uid)
			if err != nil || sent != 1 || failed != 0 || merged != 0 || gotKey != wantKey {
				t.Fatalf("state=%s SendQueued = (%d,%d,%d,%v) key=%q want %q", oldState, sent, failed, merged, err, gotKey, wantKey)
			}
			if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
				ur, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT ark_id, ark_status FROM ark_pushes WHERE ref=?", unitRef)
				if err != nil || !ok || ur.Str("ark_id") != "fresh" || ur.Str("ark_status") != "pending" {
					t.Fatalf("unit row not updated to fresh/pending: ok=%v row=%+v err=%v", ok, ur, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMentionPersistedPayloadRequeuesAfterConcurrentRepush(t *testing.T) {
	var postCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			postCount.Add(1)
			_, _ = w.Write([]byte(`{"id":"extra","status":"pending"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/inbox/v1/items/new":
			_, _ = w.Write([]byte(`{"id":"new","status":"pending"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	now := int64(1_700_000_000)
	ctx := context.Background()
	client, st := newTestArkEnv(t, srv.URL, "  mentions: true\n  mentions_since: 1699999000\n  mention_settle_seconds: 10\n")
	if _, err := client.Tokens.Save("arki_test_dummy_0000"); err != nil {
		t.Fatal(err)
	}
	uid := seedUnit(t, st, "todo", "PersistedPayload", "body", nil)
	unitRef := "unit:" + strconv.FormatInt(uid, 10)
	stalePayload := fmt.Sprintf(`{"title":"stale","body":"stale","idempotency_key":"infohub-unit-%d-msg-1"}`, uid)
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		if _, err := q.ExecContext(ctx, `
INSERT INTO messages(source, account, item_key, channel, channel_name, is_group, sender, sender_name, sent_at, kind, text, from_me, policy, collected_at)
VALUES('lark','a','pp1','c','Ops',1,'u','Test',?,'text','@ARK follow up',1,'watch',?)`, now-60, now); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO unit_messages(unit_id, message_id) VALUES(?, 1)`, uid); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `
INSERT INTO ark_pushes(ref, unit_id, idempotency_key, status, ark_id, ark_status, created_at, updated_at)
VALUES(?, ?, 'infohub-unit-manual', 'pushed', 'new', 'pending', ?, ?)`, unitRef, uid, now, now); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `
INSERT INTO ark_pushes(ref, unit_id, message_id, idempotency_key, status, payload, next_at, created_at, updated_at)
VALUES('msg:1', ?, 1, 'infohub-msg-1', 'retry', ?, 0, ?, ?)`, uid, stalePayload, now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	w := NewWorker(client)
	w.Now = func() time.Time { return time.Unix(now, 0) }
	s1, f1, m1, err := w.SendQueued(ctx, 10)
	if err != nil || s1 != 0 || f1 != 0 || m1 != 0 || postCount.Load() != 0 {
		t.Fatalf("first cycle = (%d,%d,%d,%v) posts=%d, want (0,0,0,nil) posts=0", s1, f1, m1, err, postCount.Load())
	}
	s2, f2, m2, err := w.SendQueued(ctx, 10)
	if err != nil || s2 != 0 || f2 != 0 || m2 != 1 || postCount.Load() != 0 {
		t.Fatalf("second cycle = (%d,%d,%d,%v) posts=%d, want (0,0,1,nil) posts=0", s2, f2, m2, err, postCount.Load())
	}
}

func TestMentionMergePropagatesTxError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/inbox/v1/items/") {
			_, _ = w.Write([]byte(`{"status":"pending"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	now := int64(1_700_000_000)
	client, st := newTestArkEnv(t, srv.URL, "  mentions: true\n  mentions_since: 1699999000\n  mention_settle_seconds: 10\n")
	if _, err := client.Tokens.Save("arki_valid_token_9876"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	uid := seedUnit(t, st, "todo", "Merge fail target", "body", nil)
	if err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		if _, err := q.ExecContext(ctx, `
INSERT INTO messages(source, account, item_key, channel, channel_name, is_group, sender, sender_name, sent_at, kind, text, from_me, policy, collected_at)
VALUES('lark','a','mf1','c1','Ops',1,'u_me','Alice',?,'text','@ARK merge fail',1,'watch',?)`, now-60, now); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO unit_messages(unit_id, message_id) VALUES(?, 1)`, uid); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `
INSERT INTO ark_pushes(ref, unit_id, idempotency_key, status, ark_id, ark_status, created_at, updated_at)
VALUES(?, ?, ?, 'pushed', 'ark-open', 'pending', ?, ?)`, "unit:"+strconv.FormatInt(uid, 10), uid, "infohub-unit-"+strconv.FormatInt(uid, 10), now, now); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `
CREATE TRIGGER fail_merge_update BEFORE UPDATE ON ark_pushes
WHEN NEW.duplicate = 1
BEGIN
  SELECT RAISE(ABORT, 'merge write blocked');
END;`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	w := NewWorker(client)
	w.Now = func() time.Time { return time.Unix(now, 0) }
	if _, _, err := w.CollectMentions(ctx); err != nil {
		t.Fatal(err)
	}
	_, _, merged, err := w.SendQueued(ctx, 10)
	if err == nil {
		t.Fatal("expected merge WriteTx error to propagate")
	}
	if merged != 0 {
		t.Fatalf("merged = %d, want 0 when WriteTx failed", merged)
	}
}
