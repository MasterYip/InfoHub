// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package sqlitedb

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"strings"

	sqlite "modernc.org/sqlite"
)

const backupPagesPerStep = 256

// BackupFile copies the SQLite database at src into dst using SQLite's online
// backup API from a read-only connection. It never modifies src.
func BackupFile(ctx context.Context, src, dst string) error {
	absSrc, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	absDst, err := filepath.Abs(dst)
	if err != nil {
		return err
	}
	slash := filepath.ToSlash(absSrc)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	u := &url.URL{Path: slash}
	dsn := "file:" + u.EscapedPath() + "?mode=ro&_pragma=busy_timeout(10000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(dc any) error {
		bk, ok := dc.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("sqlitedb: sqlite driver has no backup API")
		}
		b, err := bk.NewBackup(absDst)
		if err != nil {
			return err
		}
		for {
			if err := ctx.Err(); err != nil {
				_ = b.Finish()
				return err
			}
			more, err := b.Step(backupPagesPerStep)
			if err != nil {
				_ = b.Finish()
				return err
			}
			if !more {
				return b.Finish()
			}
		}
	})
}
