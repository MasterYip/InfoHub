// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package sqlitedb wraps one SQLite file with a single writer connection and a
// bounded read pool using pure-Go modernc.org/sqlite (zero CGo).
package sqlitedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// Options configures Open.
type Options struct {
	// Journal is the SQLite journal_mode (default "WAL").
	Journal string
	// Readers is the read-pool size (default max(8, 2*runtime.NumCPU())).
	Readers int
	// BusyTimeoutMS is busy_timeout in milliseconds (default 30000).
	BusyTimeoutMS int
	// ForeignKeys enables PRAGMA foreign_keys(1) when true (default false).
	ForeignKeys bool
	// MmapBytes enables PRAGMA mmap_size on read-only connections only.
	MmapBytes int64
	// CacheKiB sets PRAGMA cache_size(-CacheKiB) (default 32768 = 32 MiB).
	CacheKiB int
	// TempStore sets PRAGMA temp_store (default "MEMORY").
	TempStore string
	// WALRestartBytes triggers non-blocking TRUNCATE checkpoints once the -wal
	// file reaches this size (default 16 MiB; <0 disables).
	WALRestartBytes int64
}

const (
	walCheckEvery    = 64
	walRestartBusyMS = 0
	walRetryAfter    = time.Second
	defaultCacheKiB  = 32768
	defaultWALMax    = 16 << 20
	defaultBusyMS    = 30000
)

// ErrClosed is returned by operations attempted after Close.
var ErrClosed = errors.New("sqlitedb: closed")

// DB manages one SQLite database file with a single writer and a read pool.
type DB struct {
	Path    string
	writer  *sql.DB
	reader  *sql.DB
	watch   *sql.DB
	watchMu sync.Mutex

	slot    chan struct{}
	writes  atomic.Uint64
	depth   atomic.Int64
	closing atomic.Bool
	cpTotal atomic.Int64
	cpBusy  atomic.Int64

	walMax   int64
	busyMS   int
	walRetry bool   // guarded by slot
	commits  uint64 // guarded by slot
}

func defaultReaders() int {
	n := 2 * runtime.NumCPU()
	if n < 8 {
		return 8
	}
	return n
}

func fileURI(path string, opts Options, readOnly bool) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	slash := filepath.ToSlash(abs)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	q := url.Values{}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", opts.BusyTimeoutMS))
	q.Add("_pragma", "synchronous(NORMAL)")
	if opts.CacheKiB > 0 {
		q.Add("_pragma", fmt.Sprintf("cache_size(-%d)", opts.CacheKiB))
	}
	if opts.TempStore != "" {
		q.Add("_pragma", fmt.Sprintf("temp_store(%s)", opts.TempStore))
	}
	if opts.ForeignKeys {
		q.Add("_pragma", "foreign_keys(1)")
	}
	if readOnly {
		if opts.MmapBytes > 0 {
			q.Add("_pragma", fmt.Sprintf("mmap_size(%d)", opts.MmapBytes))
		}
		q.Add("_pragma", "query_only(1)")
	} else {
		q.Add("_pragma", "journal_mode("+opts.Journal+")")
	}
	q.Add("_time_format", "sqlite")
	u := &url.URL{Path: slash}
	return "file:" + u.EscapedPath() + "?" + q.Encode(), nil
}

// Open opens path with a single writer (applying journal_mode first), a bounded
// query_only read pool, and a dedicated watch connection for PRAGMA data_version.
func Open(path string, opts Options) (*DB, error) {
	if path == "" {
		return nil, errors.New("sqlitedb: empty path")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, err
	}
	if opts.Journal == "" {
		opts.Journal = "WAL"
	}
	if opts.Readers <= 0 {
		opts.Readers = defaultReaders()
	}
	if opts.BusyTimeoutMS <= 0 {
		opts.BusyTimeoutMS = defaultBusyMS
	}
	if opts.CacheKiB == 0 {
		opts.CacheKiB = defaultCacheKiB
	}
	if opts.TempStore == "" {
		opts.TempStore = "MEMORY"
	}
	wDSN, err := fileURI(abs, opts, false)
	if err != nil {
		return nil, err
	}
	rDSN, err := fileURI(abs, opts, true)
	if err != nil {
		return nil, err
	}

	writer, err := sql.Open("sqlite", wDSN)
	if err != nil {
		return nil, err
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	writer.SetConnMaxLifetime(0)
	if err := writer.Ping(); err != nil {
		_ = writer.Close()
		return nil, err
	}

	reader, err := sql.Open("sqlite", rDSN)
	if err != nil {
		_ = writer.Close()
		return nil, err
	}
	reader.SetMaxOpenConns(opts.Readers)
	reader.SetMaxIdleConns(opts.Readers)
	reader.SetConnMaxLifetime(0)

	watch, err := sql.Open("sqlite", rDSN)
	if err != nil {
		_ = reader.Close()
		_ = writer.Close()
		return nil, err
	}
	watch.SetMaxOpenConns(1)
	watch.SetMaxIdleConns(1)
	watch.SetConnMaxLifetime(0)

	db := &DB{
		Path:   abs,
		writer: writer,
		reader: reader,
		watch:  watch,
		slot:   make(chan struct{}, 1),
		busyMS: opts.BusyTimeoutMS,
	}
	if strings.EqualFold(opts.Journal, "WAL") {
		switch {
		case opts.WALRestartBytes == 0:
			db.walMax = defaultWALMax
		case opts.WALRestartBytes > 0:
			db.walMax = opts.WALRestartBytes
		}
	}
	return db, nil
}

// Close closes the read pool, writer connection, and watch connection.
func (db *DB) Close() error {
	if !db.closing.CompareAndSwap(false, true) {
		return nil
	}
	err1 := db.reader.Close()
	err2 := db.writer.Close()
	db.watchMu.Lock()
	err3 := db.watch.Close()
	db.watchMu.Unlock()
	return errors.Join(err1, err2, err3)
}

// WriteGeneration returns the monotonic count of committed write transactions.
func (db *DB) WriteGeneration() uint64 { return db.writes.Load() }

// Waiting reports whether multiple callers are queued on the writer slot.
func (db *DB) Waiting() bool { return db.depth.Load() > 1 }

// WALCheckpoints returns total and busy counts for automatic WAL checkpoints.
func (db *DB) WALCheckpoints() (total, busy int64) {
	return db.cpTotal.Load(), db.cpBusy.Load()
}

// DataVersion returns PRAGMA data_version on a dedicated read-only connection.
func (db *DB) DataVersion(ctx context.Context) (int64, error) {
	if db.closing.Load() {
		return 0, ErrClosed
	}
	db.watchMu.Lock()
	defer db.watchMu.Unlock()
	var v int64
	err := db.watch.QueryRowContext(ctx, "PRAGMA data_version").Scan(&v)
	return v, err
}

func (db *DB) acquire(ctx context.Context) error {
	db.depth.Add(1)
	select {
	case db.slot <- struct{}{}:
		if db.closing.Load() {
			<-db.slot
			db.depth.Add(-1)
			return ErrClosed
		}
		return nil
	case <-ctx.Done():
		db.depth.Add(-1)
		return ctx.Err()
	}
}

func (db *DB) release() {
	<-db.slot
	db.depth.Add(-1)
}

// Read executes fn inside a read-only transaction (one consistent WAL snapshot).
func (db *DB) Read(ctx context.Context, fn func(q Querier) error) error {
	if db.closing.Load() {
		return ErrClosed
	}
	tx, err := db.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// ReadTx is an alias for Read.
func (db *DB) ReadTx(ctx context.Context, fn func(q Querier) error) error {
	return db.Read(ctx, fn)
}

// Write executes fn inside a write transaction on the single writer connection.
// ctx cancels waiting for the writer slot; once started, the transaction runs
// to commit/rollback without mid-commit context cancellation. after runs while
// holding the writer slot after commit, before WriteGeneration increments.
func (db *DB) Write(ctx context.Context, fn func(q Querier) error, after func()) error {
	if db.closing.Load() {
		return ErrClosed
	}
	if err := db.acquire(ctx); err != nil {
		return err
	}
	defer db.release()

	tx, err := db.writer.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if after != nil {
		after()
	}
	db.writes.Add(1)
	db.commits++
	if db.walMax > 0 && db.commits%walCheckEvery == 0 {
		db.maybeRestartWAL()
	}
	return nil
}

// WriteTx is a convenience wrapper around Write with no after callback.
func (db *DB) WriteTx(ctx context.Context, fn func(q Querier) error) error {
	return db.Write(ctx, fn, nil)
}

// WriterRead executes a read transaction on the writer connection. Call only
// while already holding the writer slot (e.g., inside Write's after callback).
func (db *DB) WriterRead(fn func(q Querier) error) error {
	tx, err := db.writer.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	return fn(tx)
}

// Locked executes fn while holding the writer slot outside a transaction.
func (db *DB) Locked(ctx context.Context, fn func()) error {
	if db.closing.Load() {
		return ErrClosed
	}
	if err := db.acquire(ctx); err != nil {
		return err
	}
	defer db.release()
	fn()
	return nil
}

// Exec executes raw SQL statements on the writer connection outside a transaction.
func (db *DB) Exec(script string) error {
	if db.closing.Load() {
		return ErrClosed
	}
	if err := db.acquire(context.Background()); err != nil {
		return err
	}
	defer db.release()
	_, err := db.writer.Exec(script)
	return err
}

// Checkpoint runs PRAGMA wal_checkpoint(TRUNCATE) holding the writer slot.
func (db *DB) Checkpoint(ctx context.Context) (busy, logFrames, checkpointed int64, err error) {
	if db.closing.Load() {
		return 0, 0, 0, ErrClosed
	}
	if err = db.acquire(ctx); err != nil {
		return 0, 0, 0, err
	}
	defer db.release()
	return db.truncateWAL(ctx)
}

func (db *DB) truncateWAL(ctx context.Context) (busy, logFrames, checkpointed int64, err error) {
	conn, err := db.writer.Conn(ctx)
	if err != nil {
		return 0, 0, 0, err
	}
	defer conn.Close()
	_, _ = conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout=%d", walRestartBusyMS))
	err = conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed)
	_, _ = conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout=%d", db.busyMS))
	return busy, logFrames, checkpointed, err
}

func (db *DB) maybeRestartWAL() {
	if db.closing.Load() {
		return
	}
	fi, err := os.Stat(db.Path + "-wal")
	if err != nil || fi.Size() < db.walMax {
		return
	}
	busy, _, _, err := db.truncateWAL(context.Background())
	db.cpTotal.Add(1)
	if err != nil || busy != 0 {
		db.cpBusy.Add(1)
		if !db.walRetry && !db.closing.Load() {
			db.walRetry = true
			time.AfterFunc(walRetryAfter, func() {
				if db.closing.Load() {
					return
				}
				_ = db.Locked(context.Background(), func() {
					db.walRetry = false
					db.maybeRestartWAL()
				})
			})
		}
	}
}

// Querier is satisfied by *sql.Tx and *sql.DB.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
}

// Row is one materialized query row with column order preserved.
type Row struct {
	Cols []string
	Vals []any
}

// Get returns the column value by name, or nil if absent.
func (r Row) Get(name string) any {
	for i, c := range r.Cols {
		if c == name {
			return r.Vals[i]
		}
	}
	return nil
}

// IsNull reports whether column name is absent or SQL NULL.
func (r Row) IsNull(name string) bool {
	return r.Get(name) == nil
}

// Str returns a TEXT column value ("" for NULL).
func (r Row) Str(name string) string {
	s, _ := r.Get(name).(string)
	return s
}

// Int returns an INTEGER column value (0 for NULL).
func (r Row) Int(name string) int64 {
	switch v := r.Get(name).(type) {
	case int64:
		return v
	case float64:
		return int64(v)
	case int:
		return int64(v)
	}
	return 0
}

// Float returns a REAL/INTEGER column value (0 for NULL).
func (r Row) Float(name string) float64 {
	switch v := r.Get(name).(type) {
	case float64:
		return v
	case int64:
		return float64(v)
	case int:
		return float64(v)
	}
	return 0
}

// Bool returns true when an integer column is non-zero.
func (r Row) Bool(name string) bool {
	return r.Int(name) != 0
}

// Query executes query and returns all rows.
func Query(ctx context.Context, q Querier, query string, args ...any) ([]Row, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []Row
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok && b != nil {
				vals[i] = append([]byte(nil), b...)
			}
		}
		out = append(out, Row{Cols: cols, Vals: vals})
	}
	return out, rows.Err()
}

// QueryOne returns the first row or (Row{}, false, nil).
func QueryOne(ctx context.Context, q Querier, query string, args ...any) (Row, bool, error) {
	rows, err := Query(ctx, q, query, args...)
	if err != nil || len(rows) == 0 {
		return Row{}, false, err
	}
	return rows[0], true, nil
}

// Marks returns n comma-separated SQLite parameter placeholders ("?,?,?").
func Marks(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

// Args converts a typed slice into []any for variadic SQL arguments.
func Args[T any](items []T) []any {
	out := make([]any, len(items))
	for i, v := range items {
		out[i] = v
	}
	return out
}
