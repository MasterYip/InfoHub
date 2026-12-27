// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package sqlitedb

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestOpenReadWriteAndConcurrentAccess(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sub", "test.db")
	db, err := Open(path, Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	if err := db.Exec("CREATE TABLE items(id INTEGER PRIMARY KEY, val TEXT, num REAL)"); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	dv0, err := db.DataVersion(ctx)
	if err != nil {
		t.Fatalf("DataVersion: %v", err)
	}

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				if err := db.WriteTx(ctx, func(q Querier) error {
					_, err := q.ExecContext(ctx, "INSERT INTO items(val, num) VALUES(?, ?)", "row", float64(id*100+i))
					return err
				}); err != nil {
					t.Errorf("WriteTx: %v", err)
				}
			}
		}(g)
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				if err := db.ReadTx(ctx, func(q Querier) error {
					_, err := Query(ctx, q, "SELECT count(*) AS n FROM items")
					return err
				}); err != nil {
					t.Errorf("ReadTx: %v", err)
				}
			}
		}()
	}
	wg.Wait()

	if db.WriteGeneration() != 100 {
		t.Fatalf("WriteGeneration = %d, want 100", db.WriteGeneration())
	}
	dv1, err := db.DataVersion(ctx)
	if err != nil || dv1 == dv0 {
		t.Fatalf("DataVersion did not advance: before=%d after=%d err=%v", dv0, dv1, err)
	}
	var count int64
	if err := db.Read(ctx, func(q Querier) error {
		row, ok, err := QueryOne(ctx, q, "SELECT count(*) AS n FROM items")
		if err != nil || !ok {
			return err
		}
		count = row.Int("n")
		return nil
	}); err != nil || count != 100 {
		t.Fatalf("count = %d, err = %v", count, err)
	}
	if Marks(3) != "?,?,?" || Marks(0) != "" {
		t.Fatalf("Marks failed: %q %q", Marks(3), Marks(0))
	}
	if args := Args([]int{1, 2}); len(args) != 2 || args[1] != 2 {
		t.Fatalf("Args failed: %#v", args)
	}
}

func TestWriteQueueHonorsContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue.db")
	db, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = db.Locked(context.Background(), func() {
			close(entered)
			<-release
		})
	}()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	err = db.WriteTx(ctx, func(q Querier) error { return nil })
	close(release)
	<-done
	if err != context.DeadlineExceeded {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
}

func TestBackupFileOnline(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src.db")
	dst := filepath.Join(tmp, "dst.sqlite3")
	db, err := Open(src, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Exec("CREATE TABLE t(id INTEGER PRIMARY KEY, body TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteTx(ctx, func(q Querier) error {
		_, err := q.ExecContext(ctx, "INSERT INTO t(body) VALUES(?)", "hello backup")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := BackupFile(ctx, src, dst); err != nil {
		t.Fatalf("BackupFile: %v", err)
	}
	if fi, err := os.Stat(dst); err != nil || fi.Size() == 0 {
		t.Fatalf("backup file invalid: %v", err)
	}
	bDB, err := Open(dst, Options{Journal: "DELETE"})
	if err != nil {
		t.Fatal(err)
	}
	defer bDB.Close()
	var body string
	if err := bDB.Read(ctx, func(q Querier) error {
		row, ok, err := QueryOne(ctx, q, "SELECT body FROM t LIMIT 1")
		if err != nil || !ok {
			return err
		}
		body = row.Str("body")
		return nil
	}); err != nil || body != "hello backup" {
		t.Fatalf("backup read body=%q err=%v", body, err)
	}
}
