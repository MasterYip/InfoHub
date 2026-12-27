// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package backup manages verified, retained online SQLite backups with an
// atomic latest.json manifest and cross-process lock file.
package backup

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"infohub/go/internal/sqlitedb"
)

const (
	defaultCheckInterval = 60 * time.Second
	defaultTimeout       = 15 * time.Minute
	hashChunkBytes       = 1 << 20 // 1 MiB
	staleLockMargin      = 5 * time.Minute
)

// Options configures a Manager.
type Options struct {
	DatabasePath  string
	Directory     string // base directory (default "data/backups")
	RootDir       string // used to resolve relative Directory
	Enabled       bool
	IntervalDays  int
	CheckInterval time.Duration
	Timeout       time.Duration
}

// Entry mirrors latest.json written after each verified backup.
type Entry struct {
	Filename    string `json:"filename"`
	CompletedAt int64  `json:"completed_at"`
	Bytes       int64  `json:"bytes"`
	SHA256      string `json:"sha256"`
	Integrity   string `json:"integrity"`
	Path        string `json:"path,omitempty"`
}

// Status is returned by Manager.Status.
type Status struct {
	Enabled      bool   `json:"enabled"`
	IntervalDays int    `json:"interval_days"`
	Directory    string `json:"directory"`
	Running      bool   `json:"running"`
	Queued       bool   `json:"queued"`
	LastError    string `json:"last_error,omitempty"`
	LastBackup   *Entry `json:"last_backup"`
	NextDueAt    *int64 `json:"next_due_at"`
	Copies       int    `json:"copies"`
}

// Result is returned by Manager.RunOnce.
type Result struct {
	Skipped string `json:"skipped,omitempty"`
	Error   string `json:"error,omitempty"`
	Entry   *Entry `json:"entry,omitempty"`
}

// Manager schedules and runs consistent online SQLite backups.
type Manager struct {
	database      string
	folder        string
	manifest      string
	lockPath      string
	checkInterval time.Duration
	timeout       time.Duration

	mu        sync.Mutex
	enabled   bool
	days      int
	running   bool
	requested bool
	lastErr   string
	cancel    context.CancelFunc
	done      chan struct{}
	wake      chan struct{}
}

// New validates options and initializes a backup Manager matching Python's
// <base>/<sha256(abs_db_casefold)[:12]>/ folder layout.
func New(opts Options) (*Manager, error) {
	if opts.DatabasePath == "" {
		return nil, errors.New("backup: database path is required")
	}
	absDB, err := filepath.Abs(opts.DatabasePath)
	if err != nil {
		return nil, err
	}
	if realDB, err := filepath.EvalSymlinks(absDB); err == nil {
		absDB = realDB
	}
	if opts.IntervalDays == 0 {
		opts.IntervalDays = 7
	}
	if err := validate(opts.IntervalDays); err != nil {
		return nil, err
	}
	base := opts.Directory
	if base == "" {
		base = "data/backups"
	}
	if !filepath.IsAbs(base) && opts.RootDir != "" {
		base = filepath.Join(opts.RootDir, base)
	}
	absBase, err := filepath.Abs(base)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(strings.ToLower(absDB)))
	key := hex.EncodeToString(sum[:])[:12]
	folder := filepath.Join(absBase, key)
	ci := opts.CheckInterval
	if ci <= 0 {
		ci = defaultCheckInterval
	}
	to := opts.Timeout
	if to <= 0 {
		to = defaultTimeout
	}
	return &Manager{
		database:      absDB,
		folder:        folder,
		manifest:      filepath.Join(folder, "latest.json"),
		lockPath:      filepath.Join(folder, "backup.lock"),
		checkInterval: ci,
		timeout:       to,
		enabled:       opts.Enabled,
		days:          opts.IntervalDays,
		wake:          make(chan struct{}, 1),
	}, nil
}

func validate(intervalDays int) error {
	if intervalDays < 1 || intervalDays > 3650 {
		return errors.New("hub.backup.interval_days must be a whole number from 1 to 3650")
	}
	return nil
}

// Folder returns the backup snapshot directory for this database.
func (m *Manager) Folder() string { return m.folder }

// Configure updates enabled and intervalDays and wakes the scheduler loop.
func (m *Manager) Configure(enabled bool, intervalDays int) error {
	if err := validate(intervalDays); err != nil {
		return err
	}
	m.mu.Lock()
	m.enabled = enabled
	m.days = intervalDays
	m.mu.Unlock()
	m.signalWake()
	return nil
}

func (m *Manager) signalWake() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Request queues an immediate forced backup on the background loop.
func (m *Manager) Request() bool {
	m.mu.Lock()
	if m.running || m.requested {
		m.mu.Unlock()
		return false
	}
	m.requested = true
	m.mu.Unlock()
	m.signalWake()
	return true
}

func (m *Manager) readLatest() *Entry {
	raw, err := os.ReadFile(m.manifest)
	if err != nil {
		return nil
	}
	var e Entry
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil
	}
	if filepath.Base(e.Filename) != e.Filename || !strings.HasSuffix(e.Filename, ".sqlite3") {
		return nil
	}
	if e.CompletedAt <= 0 || len(e.SHA256) != 64 {
		return nil
	}
	fi, err := os.Stat(filepath.Join(m.folder, e.Filename))
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != e.Bytes {
		return nil
	}
	e.Path = filepath.Join(m.folder, e.Filename)
	return &e
}

// Status returns the current backup status snapshot.
func (m *Manager) Status() Status {
	latest := m.readLatest()
	m.mu.Lock()
	enabled, days, running, queued, lastErr := m.enabled, m.days, m.running, m.requested, m.lastErr
	m.mu.Unlock()
	var nextDue *int64
	if latest != nil && enabled {
		v := latest.CompletedAt + int64(days)*86400
		nextDue = &v
	}
	copies := 0
	if entries, err := os.ReadDir(m.folder); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".sqlite3") {
				copies++
			}
		}
	}
	return Status{
		Enabled:      enabled,
		IntervalDays: days,
		Directory:    m.folder,
		Running:      running,
		Queued:       queued,
		LastError:    lastErr,
		LastBackup:   latest,
		NextDueAt:    nextDue,
		Copies:       copies,
	}
}

// Start runs the background backup scheduler until ctx is cancelled or Stop is called.
func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	if m.done != nil {
		m.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	m.cancel = cancel
	m.done = done
	m.mu.Unlock()

	go func() {
		defer close(done)
		timer := time.NewTimer(m.checkInterval)
		defer timer.Stop()
		for {
			m.mu.Lock()
			force := m.requested
			m.requested = false
			m.mu.Unlock()
			_ = m.RunOnce(runCtx, force)
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(m.checkInterval)
			select {
			case <-runCtx.Done():
				return
			case <-m.wake:
			case <-timer.C:
			}
		}
	}()
}

// Stop stops the background loop and waits for it to exit.
func (m *Manager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	done := m.done
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// RunOnce performs one backup check and, if due or forced, copies, verifies,
// hashes, and atomically publishes the snapshot and latest.json manifest.
func (m *Manager) RunOnce(ctx context.Context, force bool) Result {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return Result{Skipped: "backup already running"}
	}
	m.running = true
	enabled := m.enabled
	days := m.days
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.running = false
		m.mu.Unlock()
	}()

	if !force && !enabled {
		return Result{Skipped: "automatic backups disabled"}
	}
	if err := os.MkdirAll(m.folder, 0o755); err != nil {
		return m.recordErr(err)
	}
	release, ok, err := acquireFileLock(m.lockPath, m.timeout+staleLockMargin)
	if err != nil {
		return m.recordErr(err)
	}
	if !ok {
		return Result{Skipped: "another process is backing up this database"}
	}
	defer release()

	if !force {
		if latest := m.readLatest(); latest != nil {
			if time.Now().Unix() < latest.CompletedAt+int64(days)*86400 {
				return Result{Skipped: "not due"}
			}
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	entry, err := m.copyAndVerify(runCtx)
	if err != nil {
		return m.recordErr(err)
	}
	m.mu.Lock()
	m.lastErr = ""
	m.mu.Unlock()
	return Result{Entry: entry}
}

func (m *Manager) recordErr(err error) Result {
	msg := err.Error()
	if len(msg) > 300 {
		msg = msg[:300]
	}
	m.mu.Lock()
	m.lastErr = msg
	m.mu.Unlock()
	return Result{Error: msg}
}

func (m *Manager) copyAndVerify(ctx context.Context) (*Entry, error) {
	if fi, err := os.Stat(m.database); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("database not found: %s", m.database)
	}
	token := randomTokenHex(6)
	tempPath := filepath.Join(m.folder, ".pending-"+token+".db")
	defer os.Remove(tempPath)

	if err := sqlitedb.BackupFile(ctx, m.database, tempPath); err != nil {
		return nil, err
	}
	if err := integrityCheck(ctx, tempPath); err != nil {
		return nil, err
	}
	digest, size, err := hashFileSHA256(ctx, tempPath)
	if err != nil {
		return nil, err
	}
	completed := time.Now().UTC()
	filename := fmt.Sprintf("hub-%s-%s.sqlite3", completed.Format("20060102T150405Z"), token)
	finalPath := filepath.Join(m.folder, filename)
	if err := os.Rename(tempPath, finalPath); err != nil {
		return nil, err
	}
	entry := &Entry{
		Filename:    filename,
		CompletedAt: completed.Unix(),
		Bytes:       size,
		SHA256:      digest,
		Integrity:   "ok",
	}
	if err := writeManifestAtomic(m.manifest, token, entry); err != nil {
		return nil, err
	}
	entry.Path = finalPath
	return entry, nil
}

func integrityCheck(ctx context.Context, path string) error {
	slash := filepath.ToSlash(path)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	u := &url.URL{Path: slash}
	dsn := "file:" + u.EscapedPath() + "?mode=ro&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	var findings []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		findings = append(findings, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(findings) != 1 || findings[0] != "ok" {
		return fmt.Errorf("backup integrity check failed: %v", findings)
	}
	return nil
}

func hashFileSHA256(ctx context.Context, path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, hashChunkBytes)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return "", 0, err
		}
		n, err := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			total += int64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", 0, err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), total, nil
}

func writeManifestAtomic(manifestPath, token string, entry *Entry) error {
	tmp := filepath.Join(filepath.Dir(manifestPath), ".latest-"+token+".tmp")
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, manifestPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// acquireFileLock uses O_CREATE|O_EXCL for portable cross-process mutual
// exclusion across Linux, macOS, and Windows.
func acquireFileLock(lockPath string, staleAfter time.Duration) (func(), bool, error) {
	for attempt := range 2 {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			payload, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "started_at": time.Now().Unix()})
			_, _ = f.Write(payload)
			_ = f.Close()
			return func() { _ = os.Remove(lockPath) }, true, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, false, err
		}
		if attempt == 0 {
			if fi, statErr := os.Stat(lockPath); statErr == nil && time.Since(fi.ModTime()) > staleAfter {
				_ = os.Remove(lockPath)
				continue
			}
		}
		return nil, false, nil
	}
	return nil, false, nil
}

func randomTokenHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
