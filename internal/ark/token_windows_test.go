// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
//go:build windows

package ark

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDPAPIProtectorRoundTripOverwriteAndMigration(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config", "ark-token.local.json")
	ts := NewTokenStore(p)

	// 1. Save writes format=dpapi without plaintext on disk.
	const tok1 = "arki_win_dpapi_first_1234"
	st, err := ts.Save(tok1)
	if err != nil {
		t.Fatalf("Save tok1 failed: %v", err)
	}
	if !st.Set || st.Last4 != "1234" {
		t.Fatalf("status tok1 = %+v", st)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), tok1) {
		t.Fatal("DPAPI token file leaked plaintext token")
	}
	var rec map[string]any
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec["format"] != "dpapi" {
		t.Fatalf("format = %v, want dpapi", rec["format"])
	}
	got, err := ts.Load()
	if err != nil || got != tok1 {
		t.Fatalf("Load tok1 = (%q, %v)", got, err)
	}

	// 2. Second Save atomically overwrites existing file on Windows.
	const tok2 = "arki_win_dpapi_second_5678"
	st, err = ts.Save(tok2)
	if err != nil || !st.Set || st.Last4 != "5678" {
		t.Fatalf("Save tok2 = (%+v, %v)", st, err)
	}
	got, err = ts.Load()
	if err != nil || got != tok2 {
		t.Fatalf("Load tok2 = (%q, %v)", got, err)
	}

	// 3. Legacy plain record is still readable and upgrades to dpapi on Save.
	const legacy = "arki_win_legacy_plain_9012"
	plainJSON, _ := json.Marshal(map[string]any{"format": "plain", "data": legacy, "saved_at": 1700000000})
	if err := os.WriteFile(p, plainJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = ts.Load()
	if err != nil || got != legacy {
		t.Fatalf("Load legacy plain = (%q, %v)", got, err)
	}
	if _, err := ts.Save(got); err != nil {
		t.Fatalf("migrate Save failed: %v", err)
	}
	raw, err = os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), legacy) {
		t.Fatal("migrated DPAPI file still contains plaintext")
	}
	if err := json.Unmarshal(raw, &rec); err != nil || rec["format"] != "dpapi" {
		t.Fatalf("migrated format = %v, err=%v", rec["format"], err)
	}
	got, err = ts.Load()
	if err != nil || got != legacy {
		t.Fatalf("Load migrated = (%q, %v)", got, err)
	}
}

func TestDPAPIProtectorErrorsDoNotLeakInput(t *testing.T) {
	dp := DPAPIProtector{}
	const badB64 = "!!!INVALID_BASE64_MARKER_1234!!!"
	if _, err := dp.Unprotect("dpapi", badB64); err == nil {
		t.Fatal("expected invalid base64 error")
	} else if strings.Contains(err.Error(), badB64) {
		t.Fatalf("error leaked base64 input: %q", err.Error())
	}
	const badFmt = "custom_fmt_marker"
	if _, err := dp.Unprotect(badFmt, "secret_marker"); err == nil {
		t.Fatal("expected unsupported format error")
	} else if strings.Contains(err.Error(), "secret_marker") {
		t.Fatalf("error leaked data: %q", err.Error())
	}
	if _, err := dp.Unprotect("dpapi", ""); err == nil {
		t.Fatal("expected empty dpapi blob error")
	}
}

// TestDPAPIProtectorCrossInterop verifies byte-level compatibility with Python win32crypt
// when INFOHUB_DPAPI_INTEROP_IN is set by the SFTR self-test harness.
func TestDPAPIProtectorCrossInterop(t *testing.T) {
	inPath := os.Getenv("INFOHUB_DPAPI_INTEROP_IN")
	outPath := os.Getenv("INFOHUB_DPAPI_INTEROP_OUT")
	want := os.Getenv("INFOHUB_DPAPI_INTEROP_EXPECT")
	if inPath == "" || outPath == "" || want == "" {
		t.Skip("INFOHUB_DPAPI_INTEROP_* not set")
	}
	rawIn, err := os.ReadFile(inPath)
	if err != nil {
		t.Fatalf("read Python DPAPI input failed")
	}
	var inRec map[string]any
	if err := json.Unmarshal(rawIn, &inRec); err != nil {
		t.Fatalf("decode Python DPAPI input failed")
	}
	t.Logf("python_input_format=%v", inRec["format"])
	if inRec["format"] != "dpapi" {
		t.Fatalf("Python input format = %v, want dpapi", inRec["format"])
	}
	tsIn := NewTokenStore(inPath)
	got, err := tsIn.Load()
	if err != nil || got != want {
		t.Fatalf("Go Load(Python DPAPI) failed: match=%v err=%v", got == want, err)
	}
	tsOut := NewTokenStore(outPath)
	st, err := tsOut.Save(want)
	if err != nil || !st.Set {
		t.Fatalf("Go Save(DPAPI) failed: status=%+v err=%v", st, err)
	}
}
