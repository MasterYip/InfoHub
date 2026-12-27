// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package auth

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"infohub/go/internal/config"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

func newTestManager(t *testing.T) (*Manager, *store.Store, string) {
	t.Helper()
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yamlPath := filepath.Join(cfgDir, "hub.local.yaml")
	if err := os.WriteFile(yamlPath, []byte("hub:\n  auth:\n    mode: auto\n    session_days: 7\n"), 0o644); err != nil {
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
	return New(cfg, st), st, cfg.UsersFilePath()
}

func TestPBKDF2RFC6070Vector(t *testing.T) {
	// RFC 6070 test vector adapted for HMAC-SHA256 (1 iteration).
	got := PBKDF2SHA256([]byte("password"), []byte("salt"), 1, 32)
	want, _ := hex.DecodeString("120fb6cffcf8b32c43e7225256c4f837a86548c92ccc35480805987cb70be17b")
	if !bytes.Equal(got, want) {
		t.Fatalf("PBKDF2(1) = %x, want %x", got, want)
	}
	got2 := PBKDF2SHA256([]byte("password"), []byte("salt"), 2, 32)
	want2, _ := hex.DecodeString("ae4d0c95af6b46d32d0adff928f06dd02a303f8ef3c251dfd6e2d85a95474c43")
	if !bytes.Equal(got2, want2) {
		t.Fatalf("PBKDF2(2) = %x, want %x", got2, want2)
	}
}

func TestUsersLifecycleAndCaching(t *testing.T) {
	m, _, usersPath := newTestManager(t)
	if m.Mode() != "auto" {
		t.Fatalf("Mode = %q, want auto", m.Mode())
	}
	if m.Required() {
		t.Fatal("expected Required=false before adding users")
	}
	if err := m.AddUser("bad user!", "strongpassword1"); err == nil {
		t.Fatal("expected invalid username error")
	}
	if err := m.AddUser("alice", "short"); err == nil {
		t.Fatal("expected short password error")
	}
	if err := m.AddUser("alice", "correcthorsebatterystaple"); err != nil {
		t.Fatal(err)
	}
	if err := m.AddUser("bob.1", "anotherstrongpass"); err != nil {
		t.Fatal(err)
	}
	if !m.Required() {
		t.Fatal("expected Required=true after adding user")
	}
	if got := m.ListUsers(); !slices.Equal(got, []string{"alice", "bob.1"}) {
		t.Fatalf("ListUsers = %v", got)
	}
	// Check mtime+size caching: repeated reads should not hit disk again.
	beforeReads := m.diskReads
	if !m.VerifyPassword("alice", "correcthorsebatterystaple") {
		t.Fatal("VerifyPassword valid failed")
	}
	if m.VerifyPassword("alice", "wrongpassword") {
		t.Fatal("VerifyPassword wrong succeeded")
	}
	if m.VerifyPassword("nonexistent", "correcthorsebatterystaple") {
		t.Fatal("VerifyPassword unknown succeeded")
	}
	if m.diskReads != beforeReads {
		t.Fatalf("cache miss on unchanged users file: diskReads %d -> %d", beforeReads, m.diskReads)
	}
	// External modification with new size should invalidate cache.
	raw, err := os.ReadFile(usersPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(usersPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if !m.VerifyPassword("alice", "correcthorsebatterystaple") {
		t.Fatal("VerifyPassword after rewrite failed")
	}
	if m.diskReads != beforeReads+1 {
		t.Fatalf("expected exactly one reload after file change, got %d -> %d", beforeReads, m.diskReads)
	}
	if err := m.RemoveUser("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RemoveUser(missing) = %v, want ErrNotFound", err)
	}
	if err := m.RemoveUser("bob.1"); err != nil {
		t.Fatal(err)
	}
	if got := m.ListUsers(); !slices.Equal(got, []string{"alice"}) {
		t.Fatalf("ListUsers after remove = %v", got)
	}
}

func TestSessionsLifecycleAndSlidingRefresh(t *testing.T) {
	m, st, _ := newTestManager(t)
	now := time.Unix(1_700_000_000, 0)
	m.now = func() time.Time { return now }
	ctx := context.Background()

	tok, err := m.CreateSession(ctx, "alice", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if tok == "" {
		t.Fatal("empty session token")
	}
	// Only SHA-256 hash is stored.
	if _, ok, _ := st.GetSession(ctx, tok); ok {
		t.Fatal("raw token must never be stored in DB")
	}
	h := sha256Hex(tok)
	sess0, ok, err := st.GetSession(ctx, h)
	if err != nil || !ok {
		t.Fatalf("session hash not found: ok=%v err=%v", ok, err)
	}
	// Check within 1 hour: should not refresh last_seen / expires_at.
	now = now.Add(30 * time.Minute)
	p, ok := m.CheckSession(ctx, tok)
	if !ok || p.Name != "alice" || p.Kind != "user" || !p.HasScope("write") {
		t.Fatalf("CheckSession = (%+v, %v)", p, ok)
	}
	sess1, _, _ := st.GetSession(ctx, h)
	if sess1.LastSeen != sess0.LastSeen || sess1.ExpiresAt != sess0.ExpiresAt {
		t.Fatalf("session refreshed too early: %+v -> %+v", sess0, sess1)
	}
	// Check after >1 hour: sliding refresh updates both last_seen and expires_at.
	now = now.Add(61 * time.Minute)
	if _, ok := m.CheckSession(ctx, tok); !ok {
		t.Fatal("expected session valid after 91m")
	}
	sess2, _, _ := st.GetSession(ctx, h)
	if sess2.LastSeen != now.Unix() || sess2.ExpiresAt <= sess0.ExpiresAt {
		t.Fatalf("expected sliding refresh: %+v -> %+v", sess0, sess2)
	}
	// Expire session.
	now = time.Unix(sess2.ExpiresAt+10, 0)
	if _, ok := m.CheckSession(ctx, tok); ok {
		t.Fatal("expected expired session rejected")
	}
	// Delete session.
	if err := m.DeleteSession(ctx, tok); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.GetSession(ctx, h); ok {
		t.Fatal("expected deleted session gone")
	}
}

func TestBearerTokensAndScopes(t *testing.T) {
	m, _, usersPath := newTestManager(t)
	raw, err := m.AddToken("agent-default", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(raw, "ih_") {
		t.Fatalf("token prefix missing: %q", raw)
	}
	disk, _ := os.ReadFile(usersPath)
	if strings.Contains(string(disk), raw) {
		t.Fatal("raw bearer token leaked into users file")
	}
	p, ok := m.CheckBearer("Bearer " + raw)
	if !ok || p.Name != "token:agent-default" || p.Kind != "token" {
		t.Fatalf("CheckBearer = (%+v, %v)", p, ok)
	}
	if !p.HasScope("read") || !p.HasScope("organize") || p.HasScope("write") {
		t.Fatalf("unexpected default scopes: %v", p.Scopes)
	}
	writerRaw, err := m.AddToken("agent-write", []string{"read", "write"})
	if err != nil {
		t.Fatal(err)
	}
	pw, ok := m.CheckBearer("bearer " + writerRaw)
	if !ok || !pw.HasScope("write") || pw.HasScope("organize") {
		t.Fatalf("unexpected writer scopes: (%+v, %v)", pw, ok)
	}
	if _, ok := m.CheckBearer("Basic " + raw); ok {
		t.Fatal("Basic auth must not match Bearer")
	}
	if _, err := m.AddToken("bad", []string{"admin"}); err == nil {
		t.Fatal("expected invalid scope error")
	}
	if _, err := m.AddToken("empty", []string{}); err == nil {
		t.Fatal("expected empty scope error")
	}
	list := m.ListTokens()
	if len(list) != 2 || list[0].Name != "agent-default" || list[1].Name != "agent-write" {
		t.Fatalf("ListTokens = %+v", list)
	}
	if !m.RemoveToken("agent-default") || m.RemoveToken("agent-default") {
		t.Fatal("RemoveToken return value mismatch")
	}
	if _, ok := m.CheckBearer("Bearer " + raw); ok {
		t.Fatal("removed token still valid")
	}
}

func TestRateLimiter(t *testing.T) {
	rl := NewRateLimiter(5, 900*time.Second)
	now := time.Unix(1_700_000_000, 0)
	rl.now = func() time.Time { return now }

	for i := 0; i < 5; i++ {
		if !rl.Allow("10.0.0.1") {
			t.Fatalf("expected allowed before fail %d", i+1)
		}
		rl.Fail("10.0.0.1")
	}
	if rl.Allow("10.0.0.1") {
		t.Fatal("expected blocked after 5 failures")
	}
	if !rl.Allow("10.0.0.2") {
		t.Fatal("other IP should not be blocked")
	}
	// Concurrent access check under -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = rl.Allow("10.0.0.3")
			rl.Fail("10.0.0.3")
		}()
	}
	wg.Wait()
	rl.Reset("10.0.0.1")
	if !rl.Allow("10.0.0.1") {
		t.Fatal("expected allowed after Reset")
	}
	// After window expires, blocked IP recovers.
	now = now.Add(901 * time.Second)
	if !rl.Allow("10.0.0.3") {
		t.Fatal("expected allowed after window expiration")
	}
}
