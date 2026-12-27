// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package auth handles local accounts, browser sessions, bearer API tokens, and login throttling.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"infohub/go/internal/config"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

// CookieName is the browser session cookie name.
const CookieName = "infohub_session"

const (
	defaultSessionDays = 30
	refreshIntervalSec = 3600
	minPasswordRunes   = 10
)

// ErrNotFound is returned when removing a nonexistent account.
var ErrNotFound = errors.New("auth: user not found")

var (
	validScopes        = map[string]bool{"read": true, "write": true, "organize": true}
	allScopesSlice     = []string{"read", "write", "organize"}
	defaultTokenScopes = []string{"read", "organize"}
)

// Principal identifies an authenticated user session or bearer API token.
type Principal struct {
	Name   string   `json:"name"`
	Kind   string   `json:"kind"` // "user" | "token"
	Scopes []string `json:"scopes"`
}

// HasScope reports whether p grants the given scope.
func (p Principal) HasScope(scope string) bool {
	return slices.Contains(p.Scopes, scope)
}

// TokenInfo describes a stored bearer token without exposing its hash or value.
type TokenInfo struct {
	Name    string   `json:"name"`
	Created int64    `json:"created"`
	Scopes  []string `json:"scopes"`
}

type userRecord struct {
	Salt    string `json:"salt"`
	Hash    string `json:"hash"`
	Iter    int    `json:"iter"`
	Updated int64  `json:"updated"`
}

type tokenRecord struct {
	Hash    string   `json:"hash"`
	Created int64    `json:"created"`
	Scopes  []string `json:"scopes"`
}

type usersData struct {
	Users  map[string]userRecord  `json:"users"`
	Tokens map[string]tokenRecord `json:"tokens"`
}

// Manager manages accounts, mtime+size cached users.local.json reads,
// SQLite-backed sessions, and hashed bearer tokens.
type Manager struct {
	cfg   *config.Config
	store *store.Store
	now   func() time.Time

	mu            sync.Mutex
	cached        usersData
	cachedPath    string
	cachedExists  bool
	cachedModTime time.Time
	cachedSize    int64
	cachedValid   bool
	diskReads     int64
}

// New constructs an auth Manager bound to cfg and st.
func New(cfg *config.Config, st *store.Store) *Manager {
	return &Manager{
		cfg:   cfg,
		store: st,
		now:   time.Now,
	}
}

func (m *Manager) nowTime() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (m *Manager) usersPath() string {
	return m.cfg.UsersFilePath()
}

func emptyUsersData() usersData {
	return usersData{
		Users:  map[string]userRecord{},
		Tokens: map[string]tokenRecord{},
	}
}

func cloneUsersData(d usersData) usersData {
	out := usersData{
		Users:  make(map[string]userRecord, len(d.Users)),
		Tokens: make(map[string]tokenRecord, len(d.Tokens)),
	}
	for k, v := range d.Users {
		out.Users[k] = v
	}
	for k, v := range d.Tokens {
		v.Scopes = slices.Clone(v.Scopes)
		out.Tokens[k] = v
	}
	return out
}

// loadLocked returns a clone of users.local.json, reloading only when path,
// existence, mtime, or file size changed. Caller must hold m.mu.
func (m *Manager) loadLocked() (usersData, error) {
	path := m.usersPath()
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		if m.cachedValid && m.cachedPath == path && !m.cachedExists {
			return cloneUsersData(m.cached), nil
		}
		m.cached = emptyUsersData()
		m.cachedPath = path
		m.cachedExists = false
		m.cachedModTime = time.Time{}
		m.cachedSize = 0
		m.cachedValid = true
		return cloneUsersData(m.cached), nil
	}
	if err != nil {
		return emptyUsersData(), err
	}
	if m.cachedValid && m.cachedPath == path && m.cachedExists &&
		fi.ModTime().Equal(m.cachedModTime) && fi.Size() == m.cachedSize {
		return cloneUsersData(m.cached), nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return emptyUsersData(), err
	}
	m.diskReads++
	var d usersData
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &d); err != nil {
			return emptyUsersData(), fmt.Errorf("auth: parse %s: %w", path, err)
		}
	}
	if d.Users == nil {
		d.Users = map[string]userRecord{}
	}
	if d.Tokens == nil {
		d.Tokens = map[string]tokenRecord{}
	}
	m.cached = cloneUsersData(d)
	m.cachedPath = path
	m.cachedExists = true
	m.cachedModTime = fi.ModTime()
	m.cachedSize = fi.Size()
	m.cachedValid = true
	return d, nil
}

// saveLocked atomically writes data with 0600 permissions and refreshes cache.
// Caller must hold m.mu.
func (m *Manager) saveLocked(d usersData) error {
	path := m.usersPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, encoded, 0o600); err != nil {
		return err
	}
	_ = os.Chmod(tmp, 0o600)
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	m.cached = cloneUsersData(d)
	m.cachedPath = path
	m.cachedExists = true
	if fi, err := os.Stat(path); err == nil {
		m.cachedModTime = fi.ModTime()
		m.cachedSize = fi.Size()
		m.cachedValid = true
	} else {
		m.cachedValid = false
	}
	return nil
}

// Mode returns hub.auth.mode ("auto", "on", or "off").
func (m *Manager) Mode() string {
	return m.cfg.AuthMode()
}

// Required reports whether authentication is required under the current mode.
func (m *Manager) Required() bool {
	switch m.Mode() {
	case "on":
		return true
	case "off":
		return false
	default:
		m.mu.Lock()
		defer m.mu.Unlock()
		d, err := m.loadLocked()
		return err == nil && len(d.Users) > 0
	}
}

func validUsername(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' {
			continue
		}
		return false
	}
	return true
}

// AddUser creates or updates a user password using PBKDF2-SHA256 (600k iterations).
func (m *Manager) AddUser(name, password string) error {
	if !validUsername(name) {
		return errors.New("user name: letters, digits, . _ - only")
	}
	if len([]rune(password)) < minPasswordRunes {
		return fmt.Errorf("password must be at least %d characters", minPasswordRunes)
	}
	saltHex, err := randomSaltHex()
	if err != nil {
		return err
	}
	hashHex, err := pbkdf2Hex(password, saltHex, PBKDF2Iterations)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.loadLocked()
	if err != nil {
		return err
	}
	d.Users[name] = userRecord{
		Salt:    saltHex,
		Hash:    hashHex,
		Iter:    PBKDF2Iterations,
		Updated: m.nowTime().Unix(),
	}
	return m.saveLocked(d)
}

// RemoveUser removes name from users.local.json. Returns ErrNotFound if absent.
func (m *Manager) RemoveUser(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.loadLocked()
	if err != nil {
		return err
	}
	if _, ok := d.Users[name]; !ok {
		return ErrNotFound
	}
	delete(d.Users, name)
	return m.saveLocked(d)
}

// ListUsers returns configured account names in sorted order.
func (m *Manager) ListUsers() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.loadLocked()
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(d.Users))
	for name := range d.Users {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// VerifyPassword verifies user's password in constant time. Unknown users run a
// dummy PBKDF2 derivation to reduce timing-based user enumeration.
func (m *Manager) VerifyPassword(user, password string) bool {
	m.mu.Lock()
	d, err := m.loadLocked()
	m.mu.Unlock()
	if err != nil {
		return false
	}
	rec, exists := d.Users[user]
	saltHex, expectHex, iter := dummySaltHex, dummyHashHex, PBKDF2Iterations
	if exists {
		saltHex, expectHex = rec.Salt, rec.Hash
		if rec.Iter > 0 {
			iter = rec.Iter
		}
	}
	gotHex, err := pbkdf2Hex(password, saltHex, iter)
	if err != nil {
		return false
	}
	match := constantTimeEqualHex(gotHex, expectHex)
	return exists && match
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func randomURLToken(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func normalizeTokenScopes(rec tokenRecord) []string {
	if len(rec.Scopes) == 0 {
		return slices.Clone(defaultTokenScopes)
	}
	out := make([]string, 0, len(rec.Scopes))
	for _, s := range rec.Scopes {
		if validScopes[s] && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return []string{"read"}
	}
	return out
}

// AddToken creates a bearer token ("ih_<urlsafe32>") and stores only its SHA-256 hash.
// Passing nil scopes applies the default ["read", "organize"] scopes.
func (m *Manager) AddToken(name string, scopes []string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("token name cannot be empty")
	}
	var chosen []string
	if scopes == nil {
		chosen = slices.Clone(defaultTokenScopes)
	} else {
		for _, s := range scopes {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			if !validScopes[s] {
				return "", fmt.Errorf("unknown scope %q; choose from %v", s, allScopesSlice)
			}
			if !slices.Contains(chosen, s) {
				chosen = append(chosen, s)
			}
		}
		if len(chosen) == 0 {
			return "", errors.New("at least one scope is required")
		}
	}
	suffix, err := randomURLToken(32)
	if err != nil {
		return "", err
	}
	raw := "ih_" + suffix
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.loadLocked()
	if err != nil {
		return "", err
	}
	d.Tokens[name] = tokenRecord{
		Hash:    sha256Hex(raw),
		Created: m.nowTime().Unix(),
		Scopes:  chosen,
	}
	if err := m.saveLocked(d); err != nil {
		return "", err
	}
	return raw, nil
}

// RemoveToken deletes token name and reports whether it existed.
func (m *Manager) RemoveToken(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.loadLocked()
	if err != nil {
		return false
	}
	if _, ok := d.Tokens[name]; !ok {
		return false
	}
	delete(d.Tokens, name)
	return m.saveLocked(d) == nil
}

// ListTokens returns token metadata sorted by name (never hashes or raw tokens).
func (m *Manager) ListTokens() []TokenInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.loadLocked()
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(d.Tokens))
	for name := range d.Tokens {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]TokenInfo, 0, len(names))
	for _, name := range names {
		rec := d.Tokens[name]
		out = append(out, TokenInfo{
			Name:    name,
			Created: rec.Created,
			Scopes:  normalizeTokenScopes(rec),
		})
	}
	return out
}

// CheckBearer validates an HTTP Authorization header ("Bearer <token>").
func (m *Manager) CheckBearer(authHeader string) (Principal, bool) {
	parts := strings.Fields(strings.TrimSpace(authHeader))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "bearer") {
		return Principal{}, false
	}
	raw := parts[1]
	if raw == "" {
		return Principal{}, false
	}
	wantHash := []byte(sha256Hex(raw))
	m.mu.Lock()
	d, err := m.loadLocked()
	m.mu.Unlock()
	if err != nil {
		return Principal{}, false
	}
	var matchedName string
	var matchedRec tokenRecord
	found := false
	for name, rec := range d.Tokens {
		if hmac.Equal([]byte(rec.Hash), wantHash) && !found {
			matchedName = name
			matchedRec = rec
			found = true
		}
	}
	if !found {
		return Principal{}, false
	}
	return Principal{
		Name:   "token:" + matchedName,
		Kind:   "token",
		Scopes: normalizeTokenScopes(matchedRec),
	}, true
}

func (m *Manager) sessionTTL() int64 {
	days := m.cfg.SessionDays()
	if days <= 0 {
		days = defaultSessionDays
	}
	return int64(days) * 86400
}

// CreateSession generates a 256-bit session token, persists only its SHA-256
// hash, prunes expired sessions, and returns the raw cookie token.
func (m *Manager) CreateSession(ctx context.Context, user, client string) (string, error) {
	if m.store == nil {
		return "", errors.New("auth: session store unavailable")
	}
	raw, err := randomURLToken(32)
	if err != nil {
		return "", err
	}
	now := m.nowTime().Unix()
	err = m.store.CreateSession(ctx, store.Session{
		TokenHash: sha256Hex(raw),
		User:      user,
		CreatedAt: now,
		ExpiresAt: now + m.sessionTTL(),
		LastSeen:  now,
		Client:    client,
	})
	if err != nil {
		return "", err
	}
	_, _ = m.store.PruneExpiredSessions(ctx, now)
	return raw, nil
}

// CheckSession validates a raw session cookie token and performs a sliding
// expiry refresh at most once per hour.
func (m *Manager) CheckSession(ctx context.Context, rawToken string) (Principal, bool) {
	if m.store == nil || rawToken == "" {
		return Principal{}, false
	}
	tokenHash := sha256Hex(rawToken)
	sess, ok, err := m.store.GetSession(ctx, tokenHash)
	if err != nil || !ok {
		return Principal{}, false
	}
	now := m.nowTime().Unix()
	if sess.ExpiresAt < now {
		return Principal{}, false
	}
	if now-sess.LastSeen > refreshIntervalSec {
		newExp := now + m.sessionTTL()
		_ = m.store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
			_, uerr := q.ExecContext(ctx,
				"UPDATE sessions SET last_seen=?, expires_at=? WHERE token_hash=?",
				now, newExp, tokenHash)
			return uerr
		})
	}
	return Principal{
		Name:   sess.User,
		Kind:   "user",
		Scopes: slices.Clone(allScopesSlice),
	}, true
}

// DeleteSession removes the session matching rawToken.
func (m *Manager) DeleteSession(ctx context.Context, rawToken string) error {
	if m.store == nil || rawToken == "" {
		return nil
	}
	return m.store.DeleteSession(ctx, sha256Hex(rawToken))
}

// RevokeUserSessions deletes every session belonging to user.
func (m *Manager) RevokeUserSessions(ctx context.Context, user string) (int64, error) {
	if m.store == nil {
		return 0, errors.New("auth: session store unavailable")
	}
	var deleted int64
	err := m.store.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		res, err := q.ExecContext(ctx, "DELETE FROM sessions WHERE user=?", user)
		if err != nil {
			return err
		}
		deleted, err = res.RowsAffected()
		return err
	})
	return deleted, err
}

// RateLimiter throttles failed login attempts per client IP inside a sliding window.
type RateLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	fails  map[string][]time.Time
	now    func() time.Time
}

// NewRateLimiter creates a RateLimiter allowing at most limit failures per window.
// Non-positive arguments default to 5 failures per 900 seconds.
func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	if limit <= 0 {
		limit = 5
	}
	if window <= 0 {
		window = 900 * time.Second
	}
	return &RateLimiter{
		limit:  limit,
		window: window,
		fails:  map[string][]time.Time{},
		now:    time.Now,
	}
}

func (r *RateLimiter) pruneLocked(ip string, now time.Time) []time.Time {
	cutoff := now.Add(-r.window)
	prev := r.fails[ip]
	if len(prev) == 0 {
		return nil
	}
	kept := prev[:0]
	for _, ts := range prev {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) == 0 {
		delete(r.fails, ip)
		return nil
	}
	r.fails[ip] = kept
	return kept
}

// Allow reports whether ip is permitted another login attempt.
func (r *RateLimiter) Allow(ip string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.pruneLocked(ip, r.now())) < r.limit
}

// Fail records a failed login attempt for ip.
func (r *RateLimiter) Fail(ip string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	kept := r.pruneLocked(ip, now)
	r.fails[ip] = append(kept, now)
}

// Reset clears failure history for ip.
func (r *RateLimiter) Reset(ip string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.fails, ip)
}
