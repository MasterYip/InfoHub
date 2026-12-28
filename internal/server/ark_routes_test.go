// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"infohub/go/internal/sqlitedb"
)

func postJSONReq(t *testing.T, url, body string) (*http.Response, map[string]any) {
	t.Helper()
	resp, err := http.Post(url, "application/json", bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s failed (%d): %v", url, resp.StatusCode, err)
	}
	return resp, out
}

func getJSONReq(t *testing.T, url string) (*http.Response, map[string]any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s failed (%d): %v", url, resp.StatusCode, err)
	}
	return resp, out
}

func TestArkRoutesContractAndErrors(t *testing.T) {
	var mode atomic.Int32 // 0=ok, 1=401, 2=429
	var mu sync.Mutex
	var lastPushBody string

	fakeArk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 1:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"INBOX_TOKEN_INVALID","message":"revoked"}}`))
			return
		case 2:
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"INBOX_RATE_LIMITED","message":"slow down"}}`))
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/inbox/v1/ping":
			_, _ = w.Write([]byte(`{"label":"dev-key","user":"alice","limits":{"rpm":60},"extra_ignored":"x"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/inbox/v1/items":
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			lastPushBody, _ = payload["body"].(string)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"id":"item-100","status":"pending","web_url":"/inbox/100"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/inbox/v1/items/item-100":
			_, _ = w.Write([]byte(`{"id":"item-100","status":"accepted","title":"Remote Title"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"INBOX_NOT_FOUND","message":"missing"}}`))
		}
	}))
	defer fakeArk.Close()

	app, ts, _ := newTestApp(t, "ark:\n  url: "+fakeArk.URL+"\n  project: prj_demo\n")
	if _, err := app.Ark.Tokens.Save("arki_server_test_1234"); err != nil {
		t.Fatal(err)
	}
	var uid int64
	if err := app.Store.DB().WriteTx(context.Background(), func(q sqlitedb.Querier) error {
		res, err := q.ExecContext(context.Background(), `
INSERT INTO units(kind, title, summary, status, created_at, updated_at)
VALUES('todo', 'Verify contract', 'Initial summary', 'open', 1700000000, 1700000000)`)
		if err != nil {
			return err
		}
		uid, err = res.LastInsertId()
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// POST /api/ark/test returns curated {ok, label, user, limits} without _http_status.
	resp, testOut := postJSONReq(t, ts.URL+"/api/ark/test", `{}`)
	if resp.StatusCode != http.StatusOK || testOut["ok"] != true || testOut["label"] != "dev-key" || testOut["user"] != "alice" {
		t.Fatalf("POST /api/ark/test = (%d, %v)", resp.StatusCode, testOut)
	}
	if _, leaked := testOut["_http_status"]; leaked {
		t.Fatalf("POST /api/ark/test leaked _http_status: %v", testOut)
	}
	if _, leaked := testOut["extra_ignored"]; leaked {
		t.Fatalf("POST /api/ark/test leaked extra field: %v", testOut)
	}

	// GET /api/ark/pushes includes configured flag.
	resp, pushesOut := getJSONReq(t, ts.URL+"/api/ark/pushes?limit=10")
	if resp.StatusCode != http.StatusOK || pushesOut["configured"] != true {
		t.Fatalf("GET /api/ark/pushes = (%d, %v)", resp.StatusCode, pushesOut)
	}

	// Invalid IDs return 400 with code=INVALID.
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/ark/push", `{"unit_id":0}`},
		{"/api/ark/push", `{"unit_id":"abc"}`},
		{"/api/ark/status", `{"unit_id":1.5}`},
		{"/api/ark/retry", `{"id":-1}`},
	} {
		resp, out := postJSONReq(t, ts.URL+tc.path, tc.body)
		if resp.StatusCode != http.StatusBadRequest || out["code"] != "INVALID" {
			t.Fatalf("POST %s %s = (%d, %v), want 400 INVALID", tc.path, tc.body, resp.StatusCode, out)
		}
	}

	// POST /api/ark/push accepts numeric string unit_id and truncates multibyte note to 4000 runes.
	longNote := strings.Repeat("测", 4100)
	pushReq, _ := json.Marshal(map[string]any{"unit_id": "1", "note": longNote})
	resp, pushOut := postJSONReq(t, ts.URL+"/api/ark/push", string(pushReq))
	if resp.StatusCode != http.StatusOK || pushOut["ok"] != true {
		t.Fatalf("POST /api/ark/push = (%d, %v)", resp.StatusCode, pushOut)
	}
	mu.Lock()
	bodyGot := lastPushBody
	mu.Unlock()
	if !strings.Contains(bodyGot, strings.Repeat("测", 4000)) || strings.Contains(bodyGot, strings.Repeat("测", 4001)) || !utf8.ValidString(bodyGot) {
		t.Fatalf("note rune truncation mismatch, validUTF8=%v len=%d", utf8.ValidString(bodyGot), len([]rune(bodyGot)))
	}

	// POST /api/ark/status returns wrapper {ok, push, title} matching ark-push.js.
	resp, stOut := postJSONReq(t, ts.URL+"/api/ark/status", `{"unit_id":`+jsonNum(uid)+`}`)
	pushMap, ok := stOut["push"].(map[string]any)
	if resp.StatusCode != http.StatusOK || stOut["ok"] != true || !ok || pushMap["ark_status"] != "accepted" || stOut["title"] != "Remote Title" {
		t.Fatalf("POST /api/ark/status = (%d, %v)", resp.StatusCode, stOut)
	}

	// Unpushed unit returns 404 with code=NOT_FOUND.
	resp, nfOut := postJSONReq(t, ts.URL+"/api/ark/status", `{"unit_id":99999}`)
	if resp.StatusCode != http.StatusNotFound || nfOut["code"] != "NOT_FOUND" {
		t.Fatalf("POST /api/ark/status unpushed = (%d, %v)", resp.StatusCode, nfOut)
	}

	// Upstream 401 maps to HTTP 502 (never 401, which would trigger /login redirect).
	mode.Store(1)
	for _, ep := range []struct{ path, body string }{
		{"/api/ark/test", `{}`},
		{"/api/ark/status", `{"unit_id":` + jsonNum(uid) + `}`},
		{"/api/ark/push", `{"unit_id":` + jsonNum(uid) + `}`},
	} {
		resp, errOut := postJSONReq(t, ts.URL+ep.path, ep.body)
		if resp.StatusCode != http.StatusBadGateway || errOut["code"] != "INBOX_TOKEN_INVALID" {
			t.Fatalf("upstream 401 on %s = (%d, %v), want 502 INBOX_TOKEN_INVALID", ep.path, resp.StatusCode, errOut)
		}
	}

	// Upstream 429 forwards retry_after on HTTP 502.
	mode.Store(2)
	resp, rlOut := postJSONReq(t, ts.URL+"/api/ark/test", `{}`)
	if resp.StatusCode != http.StatusBadGateway || rlOut["code"] != "INBOX_RATE_LIMITED" || rlOut["retry_after"] != float64(7) {
		t.Fatalf("upstream 429 = (%d, %v), want 502 retry_after=7", resp.StatusCode, rlOut)
	}

	// Local secret refusal also maps to HTTP 502 (matching Python ArkError status policy).
	mode.Store(0)
	var secretUID int64
	if err := app.Store.DB().WriteTx(context.Background(), func(q sqlitedb.Querier) error {
		res, err := q.ExecContext(context.Background(), `
INSERT INTO units(kind, title, summary, status, created_at, updated_at)
VALUES('note', 'Creds', 'password: supersecretvalue123', 'open', 1700000000, 1700000000)`)
		if err != nil {
			return err
		}
		secretUID, err = res.LastInsertId()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp, secOut := postJSONReq(t, ts.URL+"/api/ark/push", `{"unit_id":`+jsonNum(secretUID)+`}`)
	if resp.StatusCode != http.StatusBadGateway || secOut["code"] != "INBOX_SECRET_REFUSED" {
		t.Fatalf("secret refusal = (%d, %v), want 502 INBOX_SECRET_REFUSED", resp.StatusCode, secOut)
	}

	// Clearing token causes ARK_NOT_CONFIGURED -> 400 and configured=false.
	if _, err := app.Ark.Tokens.Clear(); err != nil {
		t.Fatal(err)
	}
	resp, unconfOut := postJSONReq(t, ts.URL+"/api/ark/test", `{}`)
	if resp.StatusCode != http.StatusBadRequest || unconfOut["code"] != "ARK_NOT_CONFIGURED" {
		t.Fatalf("unconfigured = (%d, %v), want 400 ARK_NOT_CONFIGURED", resp.StatusCode, unconfOut)
	}
	resp, pushesOff := getJSONReq(t, ts.URL+"/api/ark/pushes?limit=5")
	if resp.StatusCode != http.StatusOK || pushesOff["configured"] != false {
		t.Fatalf("GET /api/ark/pushes unconfigured = (%d, %v)", resp.StatusCode, pushesOff)
	}
}

func TestSettingsArkTokenNullVsEmptyAndFields(t *testing.T) {
	app, ts, _ := newTestApp(t, "")
	if _, err := app.Ark.Tokens.Save("arki_keep_me_5678"); err != nil {
		t.Fatal(err)
	}
	// Seed settings.local.json with fake sensitive/private keys to verify allowlist projection strips them.
	if err := os.WriteFile(app.Cfg.SettingsPath, []byte(`{"ai.api_key":"DUMMY_AI","ark.token":"DUMMY_LEGACY","other.private":"DUMMY_PRIVATE","ark.project":"prj_1"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	assertNoPrivateMarkers := func(label string, m map[string]any) {
		t.Helper()
		b, _ := json.Marshal(m)
		for _, marker := range []string{"DUMMY_AI", "DUMMY_LEGACY", "DUMMY_PRIVATE"} {
			if strings.Contains(string(b), marker) {
				t.Fatalf("%s leaked private marker %s in saved=%s", label, marker, b)
			}
		}
	}

	resp, getOut := getJSONReq(t, ts.URL+"/api/settings")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/settings status = %d", resp.StatusCode)
	}
	rawEditable, ok := getOut["editable"].([]any)
	if !ok || len(rawEditable) == 0 {
		t.Fatalf("GET /api/settings missing editable: %v", getOut)
	}
	editable := make([]string, 0, len(rawEditable))
	for _, it := range rawEditable {
		if s, isStr := it.(string); isStr {
			editable = append(editable, s)
		}
	}
	if !slices.Contains(editable, "ark.url") {
		t.Fatalf("editable missing ark.url: %v", editable)
	}
	savedMap, ok := getOut["saved"].(map[string]any)
	if !ok || savedMap["ark.project"] != "prj_1" {
		t.Fatalf("GET /api/settings saved = %v", getOut["saved"])
	}
	assertNoPrivateMarkers("GET /api/settings", savedMap)

	// Empty, whitespace, and non-string ark.token MUST fail 400 without clearing existing token.
	for _, body := range []string{`{"ark.token":""}`, `{"ark.token":"   "}`, `{"ark.token":123}`} {
		resp, _ := postJSONReq(t, ts.URL+"/api/settings", body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("POST /api/settings %s status = %d, want 400", body, resp.StatusCode)
		}
		st := app.Ark.TokenStatus()
		if !st.Set || st.Last4 != "5678" {
			t.Fatalf("token unexpectedly cleared after %s: %+v", body, st)
		}
	}

	// Valid settings update returns normalized public saved values and includes note.
	resp, postOut := postJSONReq(t, ts.URL+"/api/settings", `{"ark.url":"https://ark.example/"}`)
	if resp.StatusCode != http.StatusOK || postOut["ok"] != true {
		t.Fatalf("POST /api/settings url = (%d, %v)", resp.StatusCode, postOut)
	}
	psaved, _ := postOut["saved"].(map[string]any)
	if psaved["ark.url"] != "https://ark.example" {
		t.Fatalf("expected normalized ark.url, got %v", psaved)
	}
	assertNoPrivateMarkers("POST /api/settings url", psaved)
	if note, _ := postOut["note"].(string); note == "" {
		t.Fatalf("POST /api/settings missing note: %v", postOut)
	}

	// Explicit null clears token and still returns filtered saved snapshot including existing ark.project.
	resp, clearOut := postJSONReq(t, ts.URL+"/api/settings", `{"ark.token":null}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/settings null = (%d, %v)", resp.StatusCode, clearOut)
	}
	csaved, _ := clearOut["saved"].(map[string]any)
	if csaved["ark.project"] != "prj_1" || csaved["ark.url"] != "https://ark.example" {
		t.Fatalf("token-only POST /api/settings missing existing public saved keys: %v", csaved)
	}
	assertNoPrivateMarkers("POST /api/settings null", csaved)
	if st := app.Ark.TokenStatus(); st.Set {
		t.Fatalf("expected token cleared on explicit null, got %+v", st)
	}

	// Ensure settings file path stayed in temp dir.
	if !strings.Contains(filepath.ToSlash(app.Cfg.SettingsPath), "/config/settings.local.json") {
		t.Fatalf("unexpected SettingsPath: %s", app.Cfg.SettingsPath)
	}
}

func TestArkRoutesIDPrecisionAndNoteCoercion(t *testing.T) {
	const bigID = int64(9007199254740993) // 2^53 + 1; float64 rounds this to 9007199254740992
	var mu sync.Mutex
	var gotMetaUnitID string
	var gotBody string

	fakeArk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/inbox/v1/items":
			var payload map[string]json.RawMessage
			_ = json.NewDecoder(r.Body).Decode(&payload)
			var meta map[string]json.RawMessage
			_ = json.Unmarshal(payload["meta"], &meta)
			var bodyStr string
			_ = json.Unmarshal(payload["body"], &bodyStr)
			mu.Lock()
			gotMetaUnitID = strings.TrimSpace(string(meta["infohub_unit_id"]))
			gotBody = bodyStr
			mu.Unlock()
			_, _ = w.Write([]byte(`{"id":"item-big","status":"pending","web_url":"/inbox/big"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/inbox/v1/items/item-big":
			_, _ = w.Write([]byte(`{"id":"item-big","status":"accepted","title":"Big ID"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"INBOX_NOT_FOUND","message":"missing"}}`))
		}
	}))
	defer fakeArk.Close()

	app, ts, _ := newTestApp(t, "ark:\n  url: "+fakeArk.URL+"\n  project: prj_demo\n")
	if _, err := app.Ark.Tokens.Save("arki_precision_test_9999"); err != nil {
		t.Fatal(err)
	}
	if err := app.Store.DB().WriteTx(context.Background(), func(q sqlitedb.Querier) error {
		if _, err := q.ExecContext(context.Background(), `
INSERT INTO units(id, kind, title, summary, status, created_at, updated_at)
VALUES(?, 'todo', 'Big ID unit', 'Precision check', 'open', 1700000000, 1700000000)`, bigID); err != nil {
			return err
		}
		_, err := q.ExecContext(context.Background(), `
INSERT INTO ark_pushes(id, ref, unit_id, message_id, idempotency_key, status, created_at, updated_at)
VALUES(?, 'msg:999', NULL, 999, 'infohub-msg-999', 'failed', 1700000000, 1700000000)`, bigID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Non-integers, exponents, and int64 overflow MUST return 400 INVALID on all three routes.
	badInputs := []string{
		"1.00000000000000001",
		"1.0",
		"1.5",
		"1e2",
		"9223372036854775808",
		"-1",
		"0",
		`"+1"`,
		`"1.0"`,
		"true",
		"null",
	}
	for _, ep := range []struct{ path, key string }{
		{"/api/ark/push", "unit_id"},
		{"/api/ark/status", "unit_id"},
		{"/api/ark/retry", "id"},
	} {
		for _, bad := range badInputs {
			resp, out := postJSONReq(t, ts.URL+ep.path, `{"`+ep.key+`":`+bad+`}`)
			if resp.StatusCode != http.StatusBadRequest || out["code"] != "INVALID" {
				t.Fatalf("POST %s {%s:%s} = (%d, %v), want 400 INVALID", ep.path, ep.key, bad, resp.StatusCode, out)
			}
		}
	}

	// Exact 2^53+1 JSON integer preserves precision on push, and numeric note coerces to string.
	resp, pushOut := postJSONReq(t, ts.URL+"/api/ark/push", `{"unit_id":9007199254740993,"note":12345}`)
	if resp.StatusCode != http.StatusOK || pushOut["ok"] != true {
		t.Fatalf("POST /api/ark/push bigID = (%d, %v)", resp.StatusCode, pushOut)
	}
	mu.Lock()
	uidSent, bodySent := gotMetaUnitID, gotBody
	mu.Unlock()
	if uidSent != "9007199254740993" {
		t.Fatalf("upstream infohub_unit_id = %q, want exact 9007199254740993", uidSent)
	}
	if !strings.Contains(bodySent, "12345") {
		t.Fatalf("expected coerced numeric note 12345 in body, got %q", bodySent)
	}

	// Status route distinguishes 9007199254740993 (200) from float-rounded 9007199254740992 (404).
	resp, stMiss := postJSONReq(t, ts.URL+"/api/ark/status", `{"unit_id":9007199254740992}`)
	if resp.StatusCode != http.StatusNotFound || stMiss["code"] != "NOT_FOUND" {
		t.Fatalf("status rounded ID = (%d, %v), want 404 NOT_FOUND", resp.StatusCode, stMiss)
	}
	resp, stHit := postJSONReq(t, ts.URL+"/api/ark/status", `{"unit_id":9007199254740993}`)
	if resp.StatusCode != http.StatusOK || stHit["ok"] != true {
		t.Fatalf("status exact bigID = (%d, %v)", resp.StatusCode, stHit)
	}

	// Retry route distinguishes 9007199254740993 (ok=true) from float-rounded 9007199254740992 (ok=false).
	resp, rMiss := postJSONReq(t, ts.URL+"/api/ark/retry", `{"id":9007199254740992}`)
	if resp.StatusCode != http.StatusOK || rMiss["ok"] != false {
		t.Fatalf("retry rounded ID = (%d, %v), want ok=false", resp.StatusCode, rMiss)
	}
	resp, rHit := postJSONReq(t, ts.URL+"/api/ark/retry", `{"id":9007199254740993}`)
	if resp.StatusCode != http.StatusOK || rHit["ok"] != true {
		t.Fatalf("retry exact bigID = (%d, %v), want ok=true", resp.StatusCode, rHit)
	}

	// Non-string empty note values align with Python's falsy-note semantics.
	for _, emptyNote := range []string{`null`, `false`, `0`, `0.0`, `[]`, `[ ]`, `{}`, `{ }`} {
		if got := parseNoteRaw(json.RawMessage(emptyNote), 4000); got != "" {
			t.Fatalf("parseNoteRaw(%s) = %q, want empty", emptyNote, got)
		}
	}
	if got := parseNoteRaw(json.RawMessage(`12345`), 4000); got != "12345" {
		t.Fatalf("parseNoteRaw(12345) = %q, want 12345", got)
	}
	if got := parseNoteRaw(json.RawMessage(`{"k":1}`), 4000); got != `{"k":1}` {
		t.Fatalf("parseNoteRaw({k:1}) = %q", got)
	}
}

func jsonNum(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
