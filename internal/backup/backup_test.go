// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"infohub/go/internal/sqlitedb"
)

func TestBackupRunOnceAndStatus(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "data", "hub.db")
	db, err := sqlitedb.Open(dbPath, sqlitedb.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Exec("CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx, "INSERT INTO meta VALUES('schema_version','4')")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	mgr, err := New(Options{
		DatabasePath:  dbPath,
		Directory:     "data/backups",
		RootDir:       root,
		Enabled:       true,
		IntervalDays:  7,
		CheckInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	sum := sha256.Sum256([]byte(strings.ToLower(dbPath)))
	wantSuffix := hex.EncodeToString(sum[:])[:12]
	if filepath.Base(mgr.Folder()) != wantSuffix {
		t.Fatalf("folder key = %q, want %q", filepath.Base(mgr.Folder()), wantSuffix)
	}

	res := mgr.RunOnce(ctx, false)
	if res.Error != "" || res.Skipped != "" || res.Entry == nil {
		t.Fatalf("RunOnce unexpected result: %+v", res)
	}
	if res.Entry.Integrity != "ok" || len(res.Entry.SHA256) != 64 {
		t.Fatalf("invalid entry: %+v", res.Entry)
	}

	// Second non-forced run should skip as not due.
	res2 := mgr.RunOnce(ctx, false)
	if res2.Skipped != "not due" {
		t.Fatalf("expected not due, got %+v", res2)
	}

	// Forced run retains both snapshots.
	res3 := mgr.RunOnce(ctx, true)
	if res3.Error != "" || res3.Entry == nil {
		t.Fatalf("forced RunOnce failed: %+v", res3)
	}
	st := mgr.Status()
	if st.Copies != 2 || st.LastBackup == nil || st.LastBackup.Filename != res3.Entry.Filename {
		t.Fatalf("unexpected status: %+v", st)
	}
	if st.NextDueAt == nil {
		t.Fatal("expected NextDueAt")
	}

	// Verify file lock blocks concurrent backup.
	if err := os.WriteFile(filepath.Join(mgr.Folder(), "backup.lock"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	res4 := mgr.RunOnce(ctx, true)
	if res4.Skipped == "" {
		t.Fatalf("expected lock skip, got %+v", res4)
	}
	_ = os.Remove(filepath.Join(mgr.Folder(), "backup.lock"))

	// Verify Start/Stop lifecycle exits cleanly.
	mgr.Start(ctx)
	time.Sleep(30 * time.Millisecond)
	mgr.Stop()
}
