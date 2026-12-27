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

	"infohub/go/internal/auth"
	"infohub/go/internal/config"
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
