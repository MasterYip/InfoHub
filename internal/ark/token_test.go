// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package ark

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type fakeDPAPIProtector struct {
	protectErr   error
	unprotectErr error
	protectCalls atomic.Int64
}

func (f *fakeDPAPIProtector) Protect(raw []byte) (string, string, error) {
	f.protectCalls.Add(1)
	if f.protectErr != nil {
		return "", "", f.protectErr
	}
	// Simple reversible XOR + base64 to ensure plaintext never appears on disk.
	x := make([]byte, len(raw))
	for i, b := range raw {
		x[i] = b ^ 0x5A
	}
	return "dpapi", base64.StdEncoding.EncodeToString(x), nil
}

func (f *fakeDPAPIProtector) Unprotect(format, data string) ([]byte, error) {
	if f.unprotectErr != nil {
		return nil, f.unprotectErr
	}
	switch format {
	case "dpapi":
		x, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			return nil, errors.New("bad base64")
		}
		out := make([]byte, len(x))
		for i, b := range x {
			out[i] = b ^ 0x5A
		}
		return out, nil
	case "plain":
		return []byte(data), nil
	default:
		return nil, errors.New("unsupported format")
	}
}

func TestTokenStoreProtectorDispatchAndPlainFallback(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config", "ark-token.local.json")
	fp := &fakeDPAPIProtector{}
	ts := &TokenStore{Path: p, Protector: fp}

	const secret = "arki_dpapi_dispatch_secret_9876"
	st, err := ts.Save(secret)
	if err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	if !st.Set || st.Last4 != "9876" {
		t.Fatalf("status = %+v, want Set=true Last4=9876", st)
	}
	if fp.protectCalls.Load() != 1 {
		t.Fatalf("protectCalls = %d, want 1", fp.protectCalls.Load())
	}

	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatal("protected token file leaked plaintext token")
	}
	var rec map[string]any
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec["format"] != "dpapi" {
		t.Fatalf("format = %v, want dpapi", rec["format"])
	}

	got, err := ts.Load()
	if err != nil || got != secret {
		t.Fatalf("Load = (%q, %v), want (%q, nil)", got, err, secret)
	}

	// Legacy plain record should remain readable for lossless migration.
	const legacy = "arki_legacy_plain_token_4321"
	plainRec, _ := json.Marshal(map[string]any{"format": "plain", "data": legacy, "saved_at": 1700000000})
	if err := os.WriteFile(p, plainRec, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = ts.Load()
	if err != nil || got != legacy {
		t.Fatalf("Load legacy plain = (%q, %v), want (%q, nil)", got, err, legacy)
	}
	if gotStatus := ts.Status(); !gotStatus.Set || gotStatus.Last4 != "4321" {
		t.Fatalf("Status legacy plain = %+v", gotStatus)
	}

	// Re-saving overwrites existing file and upgrades it to dpapi format.
	st, err = ts.Save(legacy)
	if err != nil || !st.Set || st.Last4 != "4321" {
		t.Fatalf("re-Save = (%+v, %v)", st, err)
	}
	raw, err = os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), legacy) {
		t.Fatal("migrated token file still contains plaintext")
	}
	if err := json.Unmarshal(raw, &rec); err != nil || rec["format"] != "dpapi" {
		t.Fatalf("migrated format = %v, err=%v", rec["format"], err)
	}
}

func TestTokenStoreNilProtectorUsesDefault(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config", "ark-token.local.json")
	ts := &TokenStore{Path: p}
	const tok = "arki_default_protector_1122"
	st, err := ts.Save(tok)
	if err != nil {
		t.Fatalf("Save with nil Protector failed: %v", err)
	}
	if !st.Set || st.Last4 != "1122" {
		t.Fatalf("status = %+v", st)
	}
	got, err := ts.Load()
	if err != nil || got != tok {
		t.Fatalf("Load = (%q, %v), want %q", got, err, tok)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	wantFmt := "plain"
	if runtime.GOOS == "windows" {
		wantFmt = "dpapi"
	}
	if rec["format"] != wantFmt {
		t.Fatalf("format = %v, want %q", rec["format"], wantFmt)
	}
}

func TestTokenStoreErrorMessagesDoNotLeakSecret(t *testing.T) {
	const secret = "arki_never_leak_this_secret_7788"
	const cipherBlob = "SECRET_CIPHER_MARKER_9900"
	p := filepath.Join(t.TempDir(), "config", "ark-token.local.json")

	// Protect error containing secret must be sanitized by TokenStore.Save.
	tsFailProtect := &TokenStore{
		Path:      p,
		Protector: &fakeDPAPIProtector{protectErr: errors.New("boom: " + secret)},
	}
	if _, err := tsFailProtect.Save(secret); err == nil {
		t.Fatal("expected Save error")
	} else if strings.Contains(err.Error(), secret) {
		t.Fatalf("Save error leaked secret: %q", err.Error())
	}

	// Unprotect error containing ciphertext must be sanitized by TokenStore.Load.
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	badRec, _ := json.Marshal(map[string]any{"format": "dpapi", "data": cipherBlob, "saved_at": 1})
	if err := os.WriteFile(p, badRec, 0o600); err != nil {
		t.Fatal(err)
	}
	tsFailUnprotect := &TokenStore{
		Path:      p,
		Protector: &fakeDPAPIProtector{unprotectErr: errors.New("boom: " + cipherBlob)},
	}
	if _, err := tsFailUnprotect.Load(); err == nil {
		t.Fatal("expected Load error")
	} else if strings.Contains(err.Error(), cipherBlob) {
		t.Fatalf("Load error leaked ciphertext: %q", err.Error())
	}

	// Corrupt JSON must not leak file contents.
	if err := os.WriteFile(p, []byte("not-json-"+secret), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tsFailUnprotect.Load(); err == nil {
		t.Fatal("expected corrupt JSON error")
	} else if strings.Contains(err.Error(), secret) {
		t.Fatalf("corrupt JSON error leaked contents: %q", err.Error())
	}

	// PlainProtector rejects dpapi format without leaking data.
	if _, err := (PlainProtector{}).Unprotect("dpapi", cipherBlob); err == nil {
		t.Fatal("expected PlainProtector to reject dpapi")
	} else if strings.Contains(err.Error(), cipherBlob) {
		t.Fatalf("PlainProtector error leaked data: %q", err.Error())
	}
}

func TestTokenStoreConcurrentSaveAndLoad(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config", "ark-token.local.json")
	ts := &TokenStore{Path: p, Protector: &fakeDPAPIProtector{}}

	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				tok := fmt.Sprintf("arki_concurrent_%d_%04d", id, j)
				if _, err := ts.Save(tok); err != nil {
					errs <- err
					return
				}
				if got, err := ts.Load(); err != nil || !strings.HasPrefix(got, "arki_concurrent_") {
					errs <- fmt.Errorf("unexpected Load (%q, %v)", got, err)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(p))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "ark-token.local.json" {
		t.Fatalf("leftover temp files in config dir: %v", entries)
	}
}
