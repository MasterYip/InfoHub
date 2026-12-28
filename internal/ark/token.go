// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package ark pushes InfoHub units and owner-authored @ARK messages into an ARK Inbox server.
package ark

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var tokenRE = regexp.MustCompile(`^arki_[A-Za-z0-9_\-.]{8,500}$`)

// TokenStatus reports whether an ARK push token is configured without exposing it.
type TokenStatus struct {
	Set   bool   `json:"set"`
	Last4 string `json:"last4"`
}

// TokenProtector encrypts and decrypts persisted ARK tokens.
// Platform implementations (such as Windows DPAPI) can be injected here.
type TokenProtector interface {
	Protect(raw []byte) (format, data string, err error)
	Unprotect(format, data string) ([]byte, error)
}

// PlainProtector stores tokens as plaintext JSON protected by 0600 file permissions.
type PlainProtector struct{}

// Protect encodes raw as UTF-8 plaintext.
func (PlainProtector) Protect(raw []byte) (string, string, error) {
	return "plain", string(raw), nil
}

// Unprotect decodes plaintext format records.
func (PlainProtector) Unprotect(format, data string) ([]byte, error) {
	if format != "plain" {
		return nil, errors.New("ark: unsupported token format")
	}
	return []byte(data), nil
}

type tokenFileRecord struct {
	Format  string `json:"format"`
	Data    string `json:"data"`
	SavedAt int64  `json:"saved_at"`
}

// TokenStore manages config/ark-token.local.json without ever returning the full token in Status.
type TokenStore struct {
	mu        sync.RWMutex
	Path      string
	Protector TokenProtector
}

// NewTokenStore creates a TokenStore backed by path using the platform default protector
// (DPAPIProtector on Windows, PlainProtector on other platforms).
func NewTokenStore(path string) *TokenStore {
	return &TokenStore{
		Path:      path,
		Protector: defaultTokenProtector(),
	}
}

func (ts *TokenStore) protector() TokenProtector {
	if ts.Protector != nil {
		return ts.Protector
	}
	return defaultTokenProtector()
}

// Save validates and atomically writes token with 0600 permissions on Unix.
// Error messages never include the token or protected payload.
func (ts *TokenStore) Save(token string) (TokenStatus, error) {
	token = strings.TrimSpace(token)
	if !tokenRE.MatchString(token) {
		return TokenStatus{}, errors.New("An Inbox push token starts with arki_ (copy it from ARK Settings > Agent access)")
	}
	format, data, err := ts.protector().Protect([]byte(token))
	if err != nil {
		return TokenStatus{}, errors.New("ark: token could not be protected")
	}
	rec := tokenFileRecord{
		Format:  format,
		Data:    data,
		SavedAt: time.Now().Unix(),
	}
	encoded, err := json.Marshal(rec)
	if err != nil {
		return TokenStatus{}, errors.New("ark: token record could not be encoded")
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	dir := filepath.Dir(ts.Path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return TokenStatus{}, errors.New("ark: token file could not be written")
	}
	f, err := os.CreateTemp(dir, filepath.Base(ts.Path)+".*.tmp")
	if err != nil {
		return TokenStatus{}, errors.New("ark: token file could not be written")
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return TokenStatus{}, errors.New("ark: token file could not be written")
	}
	if _, err := f.Write(encoded); err != nil {
		_ = f.Close()
		return TokenStatus{}, errors.New("ark: token file could not be written")
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return TokenStatus{}, errors.New("ark: token file could not be written")
	}
	if err := f.Close(); err != nil {
		return TokenStatus{}, errors.New("ark: token file could not be written")
	}
	if err := os.Rename(tmp, ts.Path); err != nil {
		return TokenStatus{}, errors.New("ark: token file could not be written")
	}
	cleanup = false
	return tokenStatusFrom(token), nil
}

// Load returns the stored token, or "" with nil error if no token file exists.
// Error messages never include file contents.
func (ts *TokenStore) Load() (string, error) {
	ts.mu.RLock()
	raw, err := os.ReadFile(ts.Path)
	ts.mu.RUnlock()
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", errors.New("ark: token file could not be read")
	}
	var rec tokenFileRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return "", errors.New("ark: token file is invalid")
	}
	out, err := ts.protector().Unprotect(rec.Format, rec.Data)
	if err != nil {
		return "", errors.New("ark: token could not be unprotected")
	}
	return strings.TrimSpace(string(out)), nil
}

// Clear removes the stored token file if present.
func (ts *TokenStore) Clear() (TokenStatus, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if err := os.Remove(ts.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return TokenStatus{}, errors.New("ark: token file could not be removed")
	}
	return TokenStatus{}, nil
}

// Status reports whether a token is set and its trailing 4 characters only.
func (ts *TokenStore) Status() TokenStatus {
	tok, err := ts.Load()
	if err != nil || tok == "" {
		return TokenStatus{}
	}
	return tokenStatusFrom(tok)
}

func tokenStatusFrom(tok string) TokenStatus {
	if tok == "" {
		return TokenStatus{}
	}
	last4 := tok
	if len(last4) > 4 {
		last4 = last4[len(last4)-4:]
	}
	return TokenStatus{Set: true, Last4: last4}
}
