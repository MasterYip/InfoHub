// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"infohub/go/internal/auth"
	"infohub/go/internal/config"
	"infohub/go/internal/organize"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
	ihsync "infohub/go/internal/sync"
	"infohub/go/internal/webui"
)

func newTestApp(t *testing.T, extraYAML string) (*App, *httptest.Server, *auth.Manager) {
	t.Helper()
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, "config")
	webDir := filepath.Join(dir, "web")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(webDir, "js"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("<!doctype html><html><head><title>Test</title><script type=\"module\" src=\"./js/app.js\"></script></head><body>ok</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "login.html"), []byte("<!doctype html><html><head><title>Login</title></head><body>__NEXT__ __ERROR__</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	bigJS := "export const x = '" + strings.Repeat("a", 2048) + "';\n"
	if err := os.WriteFile(filepath.Join(webDir, "js", "app.js"), []byte(bigJS), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(cfgDir, "hub.local.yaml")
	yaml := "hub:\n  database: data/hub.db\n  dashboard:\n    bind: 127.0.0.1\n    port: 0\n" + extraYAML
	if err := os.WriteFile(cfgPath, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath, dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.DBPath(), sqlitedb.Options{WALRestartBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	authMgr := auth.New(cfg, st)
	assets, err := webui.FromDir(webDir)
	if err != nil {
		t.Fatal(err)
	}
	app, err := New(Options{
		Cfg:     cfg,
		Store:   st,
		Sync:    ihsync.NewRunner(cfg, st),
		Auth:    authMgr,
		Assets:  assets,
		Version: "test-v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(app.Handler())
	t.Cleanup(ts.Close)
	return app, ts, authMgr
}

func TestHealthStaticETagGzipAndSecurityGuards(t *testing.T) {
	app, ts, _ := newTestApp(t, "")
	resp, err := http.Get(ts.URL + "/api/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("health unexpected status=%d headers=%v", resp.StatusCode, resp.Header)
	}
	var health map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&health)
	if health["ok"] != true || health["unit_edit"] != float64(1) {
		t.Fatalf("bad health body: %v", health)
	}

	// index.html injects build meta and ?v= asset rewrite.
	idxResp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	idxBody, _ := io.ReadAll(idxResp.Body)
	idxResp.Body.Close()
	ver := app.assetVersion()
	if !strings.Contains(string(idxBody), `name="infohub-build"`) || !strings.Contains(string(idxBody), `./js/app.js?v=`+ver) {
		t.Fatalf("index rewrite missing meta or ?v=%s: %s", ver, idxBody)
	}

	// Matching ?v= is immutable + gzipped; stale ?v= sends X-InfoHub-Stale-Build: 1.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/js/app.js?v="+ver, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	jsResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jsResp.Header.Get("Cache-Control"), "immutable") || jsResp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("asset headers unexpected: %v", jsResp.Header)
	}
	etag := jsResp.Header.Get("ETag")
	gr, _ := gzip.NewReader(jsResp.Body)
	_, _ = io.ReadAll(gr)
	_ = gr.Close()
	jsResp.Body.Close()

	req304, _ := http.NewRequest(http.MethodGet, ts.URL+"/js/app.js?v="+ver, nil)
	req304.Header.Set("If-None-Match", etag)
	r304, _ := http.DefaultClient.Do(req304)
	r304.Body.Close()
	if r304.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304, got %d", r304.StatusCode)
	}

	staleResp, _ := http.Get(ts.URL + "/js/app.js?v=oldver")
	staleResp.Body.Close()
	if staleResp.Header.Get("X-InfoHub-Stale-Build") != "1" {
		t.Fatalf("expected X-InfoHub-Stale-Build: 1, got %q", staleResp.Header.Get("X-InfoHub-Stale-Build"))
	}

	// DNS rebinding Host guard -> 403.
	badHostReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/health", nil)
	badHostReq.Host = "evil.example.com:8765"
	badHostResp, _ := http.DefaultClient.Do(badHostReq)
	badHostResp.Body.Close()
	if badHostResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on bad Host, got %d", badHostResp.StatusCode)
	}

	// Cross-origin POST guard -> 403.
	badOrigReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/sync", strings.NewReader("{}"))
	badOrigReq.Header.Set("Origin", "https://evil.example.com")
	badOrigResp, _ := http.DefaultClient.Do(badOrigReq)
	badOrigResp.Body.Close()
	if badOrigResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin POST, got %d", badOrigResp.StatusCode)
	}
}

func TestNonLoopbackBindRefusedWithoutAuth(t *testing.T) {
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, "config")
	_ = os.MkdirAll(cfgDir, 0o755)
	cfgPath := filepath.Join(cfgDir, "hub.local.yaml")
	_ = os.WriteFile(cfgPath, []byte("hub:\n  database: data/hub.db\n  dashboard:\n    bind: 0.0.0.0\n    port: 8765\n"), 0o600)
	cfg, _ := config.Load(cfgPath, dir)
	st, _ := store.Open(cfg.DBPath(), sqlitedb.Options{WALRestartBytes: -1})
	defer st.Close()
	if _, err := New(Options{Cfg: cfg, Store: st, Bind: "0.0.0.0"}); err == nil {
		t.Fatal("expected non-loopback bind without auth to be refused")
	}
}

func TestAuthCookieBearerAndRateLimit(t *testing.T) {
	_, ts, authMgr := newTestApp(t, "")
	if err := authMgr.AddUser("alice", "super-secret-123"); err != nil {
		t.Fatal(err)
	}
	readTok, err := authMgr.AddToken("reader", []string{"read"})
	if err != nil {
		t.Fatal(err)
	}

	// Unauthenticated API -> 401.
	r, _ := http.Get(ts.URL + "/api/today")
	r.Body.Close()
	if r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", r.StatusCode)
	}

	// Bearer token works for read, forbidden for write tool.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/today", nil)
	req.Header.Set("Authorization", "Bearer "+readTok)
	rOK, _ := http.DefaultClient.Do(req)
	rOK.Body.Close()
	if rOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with bearer token, got %d", rOK.StatusCode)
	}

	wReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/agent/v1/tool/create_unit", strings.NewReader(`{"title":"x"}`))
	wReq.Header.Set("Authorization", "Bearer "+readTok)
	wResp, _ := http.DefaultClient.Do(wReq)
	wResp.Body.Close()
	if wResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for read-only token write, got %d", wResp.StatusCode)
	}

	// Cookie login flow works.
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	form := url.Values{"username": {"alice"}, "password": {"super-secret-123"}, "next": {"/today"}}
	loginResp, _ := noRedir.PostForm(ts.URL+"/login", form)
	cookies := loginResp.Cookies()
	loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusSeeOther || len(cookies) == 0 {
		t.Fatalf("login failed: status=%d cookies=%v", loginResp.StatusCode, cookies)
	}

	// Brute-force login rate limit -> 429 on 6th attempt.
	badForm := url.Values{"username": {"alice"}, "password": {"wrong-password-1"}}
	for i := range 5 {
		br, _ := noRedir.PostForm(ts.URL+"/login", badForm)
		br.Body.Close()
		if br.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d expected 401, got %d", i+1, br.StatusCode)
		}
	}
	br6, _ := noRedir.PostForm(ts.URL+"/login", badForm)
	br6.Body.Close()
	if br6.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("attempt 6 expected 429, got %d", br6.StatusCode)
	}
}

func TestCRUDGraphSyncAliasSettingsMaskingAndAgentDryRun(t *testing.T) {
	_, ts, _ := newTestApp(t, "ai:\n  api_key: secret-ai-key\n")
	// Settings must never leak ai.api_key or ark.token.
	sr, _ := http.Get(ts.URL + "/api/settings")
	sb, _ := io.ReadAll(sr.Body)
	sr.Body.Close()
	if strings.Contains(string(sb), "secret-ai-key") || !strings.Contains(string(sb), `"api_key_configured":true`) {
		t.Fatalf("settings leak or missing configured flag: %s", sb)
	}

	// POST /api/sync alias returns 202 non-blocking.
	syncResp, _ := http.Post(ts.URL+"/api/sync", "application/json", strings.NewReader("{}"))
	syncResp.Body.Close()
	if syncResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 from /api/sync, got %d", syncResp.StatusCode)
	}

	// Create two units and verify edit + cycle 409 + graph strict vs context.
	create := func(body string) int64 {
		resp, err := http.Post(ts.URL+"/api/units", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("create failed (%d): %s", resp.StatusCode, b)
		}
		var u map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&u)
		return int64(u["id"].(float64))
	}
	id1 := create(`{"kind":"topic","title":"Parent Topic","tags":["topic:go"]}`)
	id2 := create(`{"kind":"todo","title":"Child Todo","parent_id":` + itoa(int(id1)) + `,"tags":["topic:go"]}`)

	// Self/reverse cycle -> 409.
	cycResp, _ := http.Post(ts.URL+"/api/unit/"+itoa(int(id1)), "application/json", bytes.NewBufferString(`{"parent_id":`+itoa(int(id2))+`}`))
	cycResp.Body.Close()
	if cycResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on cycle, got %d", cycResp.StatusCode)
	}

	// Graph strict vs context.
	gStrict, _ := http.Get(ts.URL + "/api/graph?kind=todo&context=0")
	var gs map[string]any
	_ = json.NewDecoder(gStrict.Body).Decode(&gs)
	gStrict.Body.Close()
	if gs["matched_count"] != float64(1) || gs["context_count"] != float64(0) {
		t.Fatalf("unexpected strict graph: %v", gs)
	}
	gCtx, _ := http.Get(ts.URL + "/api/graph?kind=todo&context=1")
	var gc map[string]any
	_ = json.NewDecoder(gCtx.Body).Decode(&gc)
	gCtx.Body.Close()
	if gc["context_count"] != float64(1) {
		t.Fatalf("unexpected context graph: %v", gc)
	}

	// Agent v1 dry_run does not persist.
	dryResp, _ := http.Post(ts.URL+"/api/agent/v1/tool/create_unit?dry_run=1", "application/json", strings.NewReader(`{"title":"dry"}`))
	dryBody, _ := io.ReadAll(dryResp.Body)
	dryResp.Body.Close()
	if dryResp.StatusCode != http.StatusOK || !strings.Contains(string(dryBody), `"dry_run":true`) {
		t.Fatalf("agent dry_run failed (%d): %s", dryResp.StatusCode, dryBody)
	}

	// SSE chat stream headers.
	chatResp, _ := http.Post(ts.URL+"/api/chat/stream", "application/json", strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
	chatBody, _ := io.ReadAll(chatResp.Body)
	chatResp.Body.Close()
	if !strings.HasPrefix(chatResp.Header.Get("Content-Type"), "text/event-stream") || !strings.Contains(string(chatBody), "data: ") {
		t.Fatalf("unexpected chat stream headers=%v body=%s", chatResp.Header, chatBody)
	}

	// Brief endpoint returns Markdown.
	br, _ := http.Get(ts.URL + "/api/brief?days=7")
	bb, _ := io.ReadAll(br.Body)
	br.Body.Close()
	if br.StatusCode != 200 || !strings.Contains(string(bb), "Child Todo") {
		t.Fatalf("brief unexpected (%d): %s", br.StatusCode, bb)
	}

	_ = context.Background()
}

func TestTeachAndOrganizeNowAccountScoping(t *testing.T) {
	app, ts, _ := newTestApp(t, "")
	ctx := context.Background()
	now := time.Now().Unix()

	for _, acct := range []string{"acct_a", "acct_b"} {
		if err := app.Store.UpsertChannel(ctx, store.ChannelInput{
			Source: "lark", Account: acct, Channel: "shared_ch", ChannelName: "Shared", IsGroup: true, Policy: "watch",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := app.Store.AddMessages(ctx, []store.MessageInput{{
			Source: "lark", Account: acct, ItemKey: "m_" + acct, Channel: "shared_ch",
			ChannelName: "Shared", IsGroup: true, SentAt: now, Kind: "text", Text: "hi", Policy: "watch",
		}}); err != nil {
			t.Fatal(err)
		}
	}

	post := func(path, body string) map[string]any {
		t.Helper()
		resp, err := http.Post(ts.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("POST %s -> %d: %s", path, resp.StatusCode, b)
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}

	chPolicy := func(source, account, channel string) string {
		t.Helper()
		var pol string
		if err := app.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
			row, ok, err := sqlitedb.QueryOne(ctx, q,
				"SELECT policy FROM channels WHERE source=? AND account=? AND channel=?", source, account, channel)
			if err != nil {
				return err
			}
			if ok {
				pol = row.Str("policy")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return pol
	}

	// Account-scoped teach must not clobber sibling account sharing channel ID.
	post("/api/teach", `{"kind":"digest","source":"lark","account":"acct_a","value":"shared_ch","label":"Shared"}`)
	if gotA, gotB := chPolicy("lark", "acct_a", "shared_ch"), chPolicy("lark", "acct_b", "shared_ch"); gotA != "digest" || gotB != "watch" {
		t.Fatalf("after account-scoped teach: acct_a=%q acct_b=%q, want digest/watch", gotA, gotB)
	}
	var msgPolA, msgPolB string
	_ = app.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
		ra, _, _ := sqlitedb.QueryOne(ctx, q, "SELECT policy FROM messages WHERE source='lark' AND account='acct_a' AND channel='shared_ch'")
		rb, _, _ := sqlitedb.QueryOne(ctx, q, "SELECT policy FROM messages WHERE source='lark' AND account='acct_b' AND channel='shared_ch'")
		msgPolA, msgPolB = ra.Str("policy"), rb.Str("policy")
		return nil
	})
	if msgPolA != "digest" || msgPolB != "watch" {
		t.Fatalf("message policies after account-scoped teach: acct_a=%q acct_b=%q, want digest/watch", msgPolA, msgPolB)
	}

	// Omitting account remains backward compatible and updates both accounts.
	post("/api/teach", `{"kind":"mute","source":"lark","value":"shared_ch","label":"Shared"}`)
	if gotA, gotB := chPolicy("lark", "acct_a", "shared_ch"), chPolicy("lark", "acct_b", "shared_ch"); gotA != "ignore" || gotB != "ignore" {
		t.Fatalf("after unscoped teach: acct_a=%q acct_b=%q, want ignore/ignore", gotA, gotB)
	}

	// Seed 3 open watch segments sharing channel ID across source/account.
	_ = app.Store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		for _, s := range []struct{ src, acct string }{
			{"lark", "acct_a"},
			{"lark", "acct_b"},
			{"slack", "acct_a"},
		} {
			if _, err := q.ExecContext(ctx,
				"INSERT INTO segments(source,account,channel,channel_name,policy,start_at,end_at,n,closed,ai_done,updated_at) VALUES(?,?, 'ch_seg','Seg','watch',?,?,1,0,0,?)",
				s.src, s.acct, now-60, now, now); err != nil {
				return err
			}
		}
		return nil
	})
	segClosed := func(src, acct, ch string) int64 {
		t.Helper()
		var closed int64
		_ = app.Store.DB().Read(ctx, func(q sqlitedb.Querier) error {
			r, _, _ := sqlitedb.QueryOne(ctx, q,
				"SELECT closed FROM segments WHERE source=? AND account=? AND channel=?", src, acct, ch)
			closed = r.Int("closed")
			return nil
		})
		return closed
	}

	post("/api/organize-now", `{"source":"lark","account":"acct_a","channel":"ch_seg"}`)
	if segClosed("lark", "acct_a", "ch_seg") != 1 || segClosed("lark", "acct_b", "ch_seg") != 0 || segClosed("slack", "acct_a", "ch_seg") != 0 {
		t.Fatalf("scoped organize-now clobbered sibling segment: lark:a=%d lark:b=%d slack:a=%d",
			segClosed("lark", "acct_a", "ch_seg"), segClosed("lark", "acct_b", "ch_seg"), segClosed("slack", "acct_a", "ch_seg"))
	}

	// Backward compatible: channel-only closes remaining matching segments.
	post("/api/organize-now", `{"channel":"ch_seg"}`)
	if segClosed("lark", "acct_b", "ch_seg") != 1 || segClosed("slack", "acct_a", "ch_seg") != 1 {
		t.Fatalf("channel-only organize-now did not close remaining segments: lark:b=%d slack:a=%d",
			segClosed("lark", "acct_b", "ch_seg"), segClosed("slack", "acct_a", "ch_seg"))
	}
}

func TestChannelsRefreshUpdatedCount(t *testing.T) {
	yaml := `
sources:
  lark:
    enabled: true
    accounts:
      - name: org_a
        profile: p_a
      - name: org_b
        profile: p_b
`
	app, ts, _ := newTestApp(t, yaml)
	app.Sync.Lark.Exec = func(_ context.Context, _ string, args []string, _ time.Duration) ([]byte, []byte, int, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "p_a") {
			if strings.Contains(joined, "--exclude-muted") {
				return []byte(`{"ok":true,"data":{"chats":[{"chat_id":"a1","name":"A1","chat_mode":"group"}]}}`), nil, 0, nil
			}
			return []byte(`{"ok":true,"data":{"chats":[{"chat_id":"a1","name":"A1","chat_mode":"group"},{"chat_id":"a2","name":"A2","chat_mode":"group"}]}}`), nil, 0, nil
		}
		if strings.Contains(joined, "p_b") {
			return []byte(`{"ok":true,"data":{"chats":[{"chat_id":"b1","name":"B1","chat_mode":"group"},{"chat_id":"b2","name":"B2","chat_mode":"group"},{"chat_id":"b3","name":"B3","chat_mode":"group"}]}}`), nil, 0, nil
		}
		return []byte(`{"ok":true,"data":{"chats":[]}}`), nil, 0, nil
	}

	resp, err := http.Post(ts.URL+"/api/channels/refresh", "application/json", strings.NewReader(`{"source":"lark"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("refresh status=%d body=%s", resp.StatusCode, b)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out["updated"] != float64(5) {
		t.Fatalf("updated = %v, want 5; full=%v", out["updated"], out)
	}
	if _, ok := out["lark-refresh:org_a"]; !ok {
		t.Fatalf("missing backward-compatible lark-refresh:org_a key: %v", out)
	}
	if _, ok := out["lark-refresh:org_b"]; !ok {
		t.Fatalf("missing backward-compatible lark-refresh:org_b key: %v", out)
	}

	// Unrefreshable source returns updated: 0.
	resp2, err := http.Post(ts.URL+"/api/channels/refresh", "application/json", strings.NewReader(`{"source":"other"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	var out2 map[string]any
	_ = json.NewDecoder(resp2.Body).Decode(&out2)
	if out2["updated"] != float64(0) {
		t.Fatalf("other source refresh updated = %v, want 0", out2["updated"])
	}
}

func TestTagsFilterParityAndMultiStatus(t *testing.T) {
	app, ts, _ := newTestApp(t, "")
	ctx := context.Background()
	loc := app.filterLocation()
	now := time.Now().In(loc)
	fmtDate := func(d int) string { return now.AddDate(0, 0, d).Format("2006-01-02") }
	duePtr := func(d int) *int64 {
		dt := now.AddDate(0, 0, d)
		v := time.Date(dt.Year(), dt.Month(), dt.Day(), 12, 0, 0, 0, loc).Unix()
		return &v
	}

	mustCreate := func(title, status string, due *int64, tags []string, forMe bool) {
		if _, err := app.Organize.CreateUnit(ctx, organize.CreateUnitInput{
			Kind:   "todo",
			Title:  title,
			Status: status,
			DueAt:  due,
			Tags:   tags,
			ForMe:  forMe,
		}); err != nil {
			t.Fatal(err)
		}
	}
	mustCreate("open-due", "open", duePtr(2), []string{"proj:alpha"}, true)
	mustCreate("open-overdue", "open", duePtr(-5), []string{"proj:overdue"}, false)
	mustCreate("done-undated", "done", nil, []string{"proj:beta"}, true)
	mustCreate("dropped-item", "dropped", nil, []string{"proj:gamma"}, false)
	app.invalidate()

	getTags := func(qs string) []string {
		resp, err := http.Get(ts.URL + "/api/tags" + qs)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("GET /api/tags%s status=%d body=%s", qs, resp.StatusCode, b)
		}
		var items []struct {
			Tag string `json:"tag"`
			N   int    `json:"n"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&items); err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it.Tag)
		}
		return out
	}

	multi := getTags("?prefix=proj:&statuses=open,done")
	wantMulti := []string{"proj:alpha", "proj:beta", "proj:overdue"}
	for _, w := range wantMulti {
		if !containsString(multi, w) {
			t.Fatalf("statuses=open,done missing %q in %v", w, multi)
		}
	}
	if containsString(multi, "proj:gamma") {
		t.Fatalf("statuses=open,done should exclude dropped tag proj:gamma: %v", multi)
	}

	mine := getTags("?prefix=proj:&mine=1&include_undated=0")
	if len(mine) != 1 || mine[0] != "proj:alpha" {
		t.Fatalf("mine=1&include_undated=0 got %v, want [proj:alpha]", mine)
	}

	noOverdue := getTags("?prefix=proj:&due_since=" + fmtDate(1) + "&due_until=" + fmtDate(4) + "&include_overdue=0")
	if len(noOverdue) != 1 || noOverdue[0] != "proj:alpha" {
		t.Fatalf("due window include_overdue=0 got %v, want [proj:alpha]", noOverdue)
	}

	withOverdue := getTags("?prefix=proj:&due_since=" + fmtDate(1) + "&due_until=" + fmtDate(4) + "&include_overdue=1")
	if !containsString(withOverdue, "proj:alpha") || !containsString(withOverdue, "proj:overdue") {
		t.Fatalf("due window include_overdue=1 got %v, want proj:alpha & proj:overdue", withOverdue)
	}

	// Parameterless /api/tags still returns all tags including dropped.
	all := getTags("?prefix=proj:")
	if !containsString(all, "proj:gamma") {
		t.Fatalf("unfiltered /api/tags should still include proj:gamma: %v", all)
	}
}

func containsString(xs []string, target string) bool {
	for _, x := range xs {
		if x == target {
			return true
		}
	}
	return false
}
