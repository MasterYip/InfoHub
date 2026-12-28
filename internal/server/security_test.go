// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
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
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

func assertScopeForbidden(t *testing.T, resp *http.Response, label, wantScope string) {
	t.Helper()
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("%s: expected 403, got %d (body=%s)", label, resp.StatusCode, body)
	}
	var parsed struct {
		Error struct {
			Code    string            `json:"code"`
			Message string            `json:"message"`
			Details map[string]string `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("%s: invalid JSON 403 body %q: %v", label, body, err)
	}
	if parsed.Error.Code != "forbidden" || parsed.Error.Details["required"] != wantScope {
		t.Fatalf("%s: unexpected 403 payload: %s (want code=forbidden details.required=%q)", label, body, wantScope)
	}
}

func doBearer(t *testing.T, method, target, token, body string) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, target, reader)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestBearerScopeMatrix(t *testing.T) {
	_, ts, authMgr := newTestApp(t, "")
	if err := authMgr.AddUser("admin", "very-strong-password-1"); err != nil {
		t.Fatal(err)
	}
	readTok, err := authMgr.AddToken("reader", []string{"read"})
	if err != nil {
		t.Fatal(err)
	}
	orgTok, err := authMgr.AddToken("organizer", nil) // default: read,organize
	if err != nil {
		t.Fatal(err)
	}
	rwTok, err := authMgr.AddToken("writer", []string{"read", "write"})
	if err != nil {
		t.Fatal(err)
	}
	writeOnlyTok, err := authMgr.AddToken("writeonly", []string{"write"})
	if err != nil {
		t.Fatal(err)
	}

	// Read token can access GET read routes and read tools.
	for _, path := range []string{
		"/api/today",
		"/api/units",
		"/api/settings",
		"/api/agent/context",
		"/api/agent/v1/tools",
		"/api/agent/v1/context",
		"/api/agent/v1/changes",
	} {
		resp := doBearer(t, http.MethodGet, ts.URL+path, readTok, "")
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("read GET %s: expected 200, got %d", path, resp.StatusCode)
		}
	}
	rtResp := doBearer(t, http.MethodPost, ts.URL+"/api/agent/v1/tool/list_units", readTok, `{}`)
	rtResp.Body.Close()
	if rtResp.StatusCode != http.StatusOK {
		t.Fatalf("read tool list_units: expected 200, got %d", rtResp.StatusCode)
	}

	// Read token MUST be denied (403 forbidden + details.required="write") on every ordinary write POST route.
	writeRoutes := []string{
		"/api/poll",
		"/api/sync",
		"/api/done",
		"/api/teach",
		"/api/units",
		"/api/unit/1",
		"/api/channels/defaults",
		"/api/channels/batch",
		"/api/channels/flag",
		"/api/channels/refresh",
		"/api/backups",
		"/api/settings",
		"/api/schedules",
		"/api/organize-now",
		"/api/agent-tasks/control",
		"/api/ark/test",
		"/api/ark/push",
		"/api/ark/status",
		"/api/ark/retry",
		"/api/chat",
		"/api/chat/stream",
		"/api/agent/v1/tool/create_unit",
	}
	for _, path := range writeRoutes {
		resp := doBearer(t, http.MethodPost, ts.URL+path, readTok, `{"title":"forbidden"}`)
		assertScopeForbidden(t, resp, "read POST "+path, "write")
	}

	// Read token MUST be denied on organize lease queue endpoints.
	assertScopeForbidden(t, doBearer(t, http.MethodGet, ts.URL+"/api/agent/next", readTok, ""), "read GET /api/agent/next", "organize")
	assertScopeForbidden(t, doBearer(t, http.MethodPost, ts.URL+"/api/agent/submit", readTok, `{}`), "read POST /api/agent/submit", "organize")

	// Default (read,organize) token can access organize queue, but NOT write routes.
	orgNext := doBearer(t, http.MethodGet, ts.URL+"/api/agent/next", orgTok, "")
	orgNext.Body.Close()
	if orgNext.StatusCode != http.StatusOK {
		t.Fatalf("organize GET /api/agent/next: expected 200, got %d", orgNext.StatusCode)
	}
	orgSub := doBearer(t, http.MethodPost, ts.URL+"/api/agent/submit", orgTok, `{"results":[]}`)
	orgSub.Body.Close()
	if orgSub.StatusCode == http.StatusForbidden || orgSub.StatusCode == http.StatusUnauthorized {
		t.Fatalf("organize POST /api/agent/submit: unexpectedly denied with %d", orgSub.StatusCode)
	}
	assertScopeForbidden(t, doBearer(t, http.MethodPost, ts.URL+"/api/units", orgTok, `{"kind":"todo","title":"no"}`), "organize POST /api/units", "write")
	assertScopeForbidden(t, doBearer(t, http.MethodPost, ts.URL+"/api/settings", orgTok, `{}`), "organize POST /api/settings", "write")
	assertScopeForbidden(t, doBearer(t, http.MethodPost, ts.URL+"/api/agent/v1/tool/create_unit", orgTok, `{"title":"no"}`), "organize tool create_unit", "write")

	// (read,write) token can write units and use write tools, but CANNOT access organize queue.
	rwCreate := doBearer(t, http.MethodPost, ts.URL+"/api/units", rwTok, `{"kind":"todo","title":"allowed"}`)
	rwCreate.Body.Close()
	if rwCreate.StatusCode != http.StatusCreated {
		t.Fatalf("write POST /api/units: expected 201, got %d", rwCreate.StatusCode)
	}
	rwTool := doBearer(t, http.MethodPost, ts.URL+"/api/agent/v1/tool/create_unit", rwTok, `{"kind":"todo","title":"tool-allowed"}`)
	rwTool.Body.Close()
	if rwTool.StatusCode != http.StatusOK {
		t.Fatalf("write tool create_unit: expected 200, got %d", rwTool.StatusCode)
	}
	assertScopeForbidden(t, doBearer(t, http.MethodGet, ts.URL+"/api/agent/next", rwTok, ""), "write GET /api/agent/next", "organize")
	assertScopeForbidden(t, doBearer(t, http.MethodPost, ts.URL+"/api/agent/submit", rwTok, `{}`), "write POST /api/agent/submit", "organize")

	// Write-only token cannot read GET endpoints or read tools, but can call write routes/tools.
	assertScopeForbidden(t, doBearer(t, http.MethodGet, ts.URL+"/api/today", writeOnlyTok, ""), "writeonly GET /api/today", "read")
	assertScopeForbidden(t, doBearer(t, http.MethodPost, ts.URL+"/api/agent/v1/tool/list_units", writeOnlyTok, `{}`), "writeonly tool list_units", "read")
	woCreate := doBearer(t, http.MethodPost, ts.URL+"/api/units", writeOnlyTok, `{"kind":"todo","title":"wo"}`)
	woCreate.Body.Close()
	if woCreate.StatusCode != http.StatusCreated {
		t.Fatalf("writeonly POST /api/units: expected 201, got %d", woCreate.StatusCode)
	}
	woTool := doBearer(t, http.MethodPost, ts.URL+"/api/agent/v1/tool/create_unit", writeOnlyTok, `{"kind":"todo","title":"wo-tool"}`)
	woTool.Body.Close()
	if woTool.StatusCode != http.StatusOK {
		t.Fatalf("writeonly tool create_unit: expected 200, got %d", woTool.StatusCode)
	}

	// Cookie session retains full access across read, write, and organize routes.
	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	loginResp, err := noRedir.PostForm(ts.URL+"/login", url.Values{
		"username": {"admin"}, "password": {"very-strong-password-1"}, "next": {"/"},
	})
	if err != nil {
		t.Fatal(err)
	}
	cookies := loginResp.Cookies()
	loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusSeeOther || len(cookies) == 0 {
		t.Fatalf("cookie login failed: status=%d", loginResp.StatusCode)
	}
	for _, tc := range []struct {
		method, path, body string
		wantStatus         int
	}{
		{http.MethodGet, "/api/today", "", http.StatusOK},
		{http.MethodPost, "/api/units", `{"kind":"todo","title":"cookie-ok"}`, http.StatusCreated},
		{http.MethodGet, "/api/agent/next", "", http.StatusOK},
	} {
		req, _ := http.NewRequest(tc.method, ts.URL+tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for _, ck := range cookies {
			req.AddCookie(ck)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.wantStatus {
			t.Fatalf("cookie %s %s: expected %d, got %d", tc.method, tc.path, tc.wantStatus, resp.StatusCode)
		}
	}
}

func TestInvalidAndScopedBearerWhenAuthOptional(t *testing.T) {
	_, ts, authMgr := newTestApp(t, "")
	if authMgr.Required() {
		t.Fatal("expected auth to be optional with no configured users")
	}
	readTok, err := authMgr.AddToken("reader", []string{"read"})
	if err != nil {
		t.Fatal(err)
	}

	// Explicit invalid Bearer must return 401 instead of falling back to anonymous local.
	badResp := doBearer(t, http.MethodPost, ts.URL+"/api/units", "ih_invalid_token", `{"kind":"todo","title":"x"}`)
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("invalid bearer in optional-auth mode: expected 401, got %d", badResp.StatusCode)
	}

	// Malformed Bearer headers must also return 401 instead of falling back to anonymous local.
	for _, hdr := range []string{"Bearer", "Bearer   ", "Bearer\tinvalid", "bearer bad extra"} {
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/units", strings.NewReader(`{"kind":"todo","title":"x"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", hdr)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("malformed Authorization %q in optional-auth mode: expected 401, got %d", hdr, resp.StatusCode)
		}
	}

	// Non-Bearer scheme must not be rejected as an invalid Bearer token in optional-auth mode.
	basicReq, err := http.NewRequest(http.MethodGet, ts.URL+"/api/today", nil)
	if err != nil {
		t.Fatal(err)
	}
	basicReq.Header.Set("Authorization", "Basic dXNlcjpwYXNz")
	basicResp, err := http.DefaultClient.Do(basicReq)
	if err != nil {
		t.Fatal(err)
	}
	basicResp.Body.Close()
	if basicResp.StatusCode != http.StatusOK {
		t.Fatalf("Basic auth header on optional-auth /api/today: expected 200, got %d", basicResp.StatusCode)
	}

	// Read-only Bearer must still receive 403 on write routes even when auth is optional.
	assertScopeForbidden(t, doBearer(t, http.MethodPost, ts.URL+"/api/units", readTok, `{"kind":"todo","title":"x"}`), "optional-auth read POST /api/units", "write")
}

func TestIsLoopbackBind(t *testing.T) {
	cases := []struct {
		bind string
		want bool
	}{
		{"127.0.0.1", true},
		{"127.0.0.1:8766", true},
		{"127.0.1.1", true},
		{"::1", true},
		{"[::1]:8766", true},
		{"localhost", true},
		{"localhost:8766", true},
		{"::ffff:127.0.0.1", true},
		{"", false},
		{"0.0.0.0", false},
		{"0.0.0.0:8766", false},
		{"::", false},
		{"[::]:8766", false},
		{"::ffff:0.0.0.0", false},
		{"192.168.1.10", false},
		{"example.com", false},
	}
	for _, tc := range cases {
		if got := IsLoopbackBind(tc.bind); got != tc.want {
			t.Errorf("IsLoopbackBind(%q) = %v, want %v", tc.bind, got, tc.want)
		}
	}
}

func TestViewerRefusesNonLoopbackAndGuardsHost(t *testing.T) {
	for _, badBind := range []string{"0.0.0.0", "::", "[::]", "", "192.168.1.10", "example.com"} {
		t.Run("bind_"+badBind, func(t *testing.T) {
			dir := t.TempDir()
			cfgDir := filepath.Join(dir, "config")
			_ = os.MkdirAll(cfgDir, 0o755)
			cfgPath := filepath.Join(cfgDir, "hub.local.yaml")
			yaml := fmt.Sprintf("hub:\n  database: data/hub.db\n  dashboard:\n    bind: 127.0.0.1\n    port: 0\n  viewer:\n    enabled: true\n    bind: %q\n    port: 0\n", badBind)
			_ = os.WriteFile(cfgPath, []byte(yaml), 0o600)
			cfg, err := config.Load(cfgPath, dir)
			if err != nil {
				t.Fatal(err)
			}
			st, err := store.Open(cfg.DBPath(), sqlitedb.Options{WALRestartBytes: -1})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			authMgr := auth.New(cfg, st)
			// Even with dashboard authentication configured, viewer is anonymous and must refuse non-loopback binds.
			if err := authMgr.AddUser("alice", "very-strong-password-1"); err != nil {
				t.Fatal(err)
			}
			if _, err := New(Options{Cfg: cfg, Store: st, Auth: authMgr}); err == nil {
				t.Fatalf("expected non-loopback viewer bind %q to be refused", badBind)
			}
		})
	}

	// Valid loopback viewer allows loopback Host, blocks bad/unspecified Host, and stays read-only.
	app, _, _ := newTestApp(t, "  viewer:\n    enabled: true\n    bind: 127.0.0.1\n    port: 0\n")
	vts := httptest.NewServer(app.viewerHandler())
	defer vts.Close()

	okReq, _ := http.NewRequest(http.MethodGet, vts.URL+"/", nil)
	okReq.Host = "127.0.0.1:8766"
	okResp, err := http.DefaultClient.Do(okReq)
	if err != nil {
		t.Fatal(err)
	}
	okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("loopback viewer GET /: expected 200, got %d", okResp.StatusCode)
	}

	for _, badHost := range []string{"evil.example.com:8766", "0.0.0.0:8766"} {
		badReq, _ := http.NewRequest(http.MethodGet, vts.URL+"/", nil)
		badReq.Host = badHost
		badResp, err := http.DefaultClient.Do(badReq)
		if err != nil {
			t.Fatal(err)
		}
		badResp.Body.Close()
		if badResp.StatusCode != http.StatusForbidden {
			t.Fatalf("viewer bad Host %q: expected 403, got %d", badHost, badResp.StatusCode)
		}
	}

	postReq, _ := http.NewRequest(http.MethodPost, vts.URL+"/", strings.NewReader("{}"))
	postResp, err := http.DefaultClient.Do(postReq)
	if err != nil {
		t.Fatal(err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("viewer POST /: expected 405, got %d", postResp.StatusCode)
	}
}

func TestViewerListenErrorPropagates(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port

	app, _, _ := newTestApp(t, fmt.Sprintf("  viewer:\n    enabled: true\n    bind: 127.0.0.1\n    port: %d\n", port))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := app.ListenAndServe(ctx); err == nil {
		t.Fatal("expected ListenAndServe to return error when viewer port is already occupied")
	}
}
