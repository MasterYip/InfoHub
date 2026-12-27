// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package webui serves the InfoHub frontend from embedded assets or from disk.
package webui

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:generate go run ../../cmd/webgen

//go:embed all:dist
var embedded embed.FS

// VersionFile stores the asset SHA hash written by cmd/webgen.
const VersionFile = ".infohub-build"

// Assets represents an embedded or on-disk web root.
type Assets struct {
	// Dir is the absolute disk root ("" when embedded).
	Dir string
	fs  fs.FS

	mu        sync.Mutex
	version   string
	checkedAt time.Time
	fixed     string
}

// Embedded returns embedded dist/ assets when index.html is present.
func Embedded() (*Assets, bool) {
	sub, err := fs.Sub(embedded, "dist")
	if err != nil {
		return nil, false
	}
	if _, err := fs.Stat(sub, "index.html"); err != nil {
		return nil, false
	}
	version, _ := fs.ReadFile(sub, VersionFile)
	return &Assets{fs: sub, fixed: strings.TrimSpace(string(version))}, true
}

// FromDir serves a web/ folder on disk.
func FromDir(dir string) (*Assets, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if realDir, err := filepath.EvalSymlinks(abs); err == nil {
		abs = realDir
	}
	if _, err := os.Stat(filepath.Join(abs, "index.html")); err != nil {
		return nil, fmt.Errorf("web root %s has no index.html", abs)
	}
	return &Assets{Dir: abs, fs: os.DirFS(abs)}, nil
}

// FindDisk searches explicit, then web/ beside the executable or walking up
// from the executable and working directory.
func FindDisk(explicit string) (*Assets, error) {
	if explicit != "" {
		return FromDir(explicit)
	}
	var starts []string
	if exe, err := os.Executable(); err == nil {
		starts = append(starts, filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil {
		starts = append(starts, wd)
	}
	for _, start := range starts {
		for dir := start; ; dir = filepath.Dir(dir) {
			if a, err := FromDir(filepath.Join(dir, "web")); err == nil {
				return a, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
		}
	}
	return nil, errors.New("web/ assets not found: run `go generate ./internal/webui` or pass --web-root")
}

// Locate resolves assets in order: explicit disk dir, embedded dist/, FindDisk("").
func Locate(explicit string) (*Assets, error) {
	if explicit != "" {
		return FromDir(explicit)
	}
	if a, ok := Embedded(); ok {
		return a, nil
	}
	return FindDisk("")
}

// FS returns the underlying fs.FS.
func (a *Assets) FS() fs.FS { return a.fs }

var versionClean = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

// Version returns INFOHUB_ASSET_VERSION, the recorded .infohub-build hash, or
// the newest file mtime in hex (cached for 500ms on disk).
func (a *Assets) Version() string {
	if override := strings.TrimSpace(os.Getenv("INFOHUB_ASSET_VERSION")); override != "" {
		v := versionClean.ReplaceAllString(override, "")
		if len(v) > 40 {
			v = v[:40]
		}
		return v
	}
	if a.fixed != "" {
		return a.fixed
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.version != "" && time.Since(a.checkedAt) < 500*time.Millisecond {
		return a.version
	}
	a.version = fmt.Sprintf("%x", MaxMtimeNS(a.Dir))
	a.checkedAt = time.Now()
	return a.version
}

// Stat describes one relative asset path.
func (a *Assets) Stat(rel string) (fs.FileInfo, error) { return fs.Stat(a.fs, rel) }

// Read returns the bytes of one relative asset path.
func (a *Assets) Read(rel string) ([]byte, error) { return fs.ReadFile(a.fs, rel) }

// ShouldSkip reports whether a file or directory name should be ignored by
// webgen and asset hashing (hidden files and editor backup files).
func ShouldSkip(name string) bool {
	if name == "" {
		return false
	}
	if strings.HasPrefix(name, ".") {
		return true
	}
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, "~") ||
		strings.HasSuffix(lower, ".bak") ||
		strings.HasSuffix(lower, ".tmp") ||
		strings.HasSuffix(lower, ".swp") ||
		strings.HasSuffix(lower, ".swo") ||
		lower == "thumbs.db"
}

// MaxMtimeNS returns max mtime UnixNano across all non-skipped files under dir.
func MaxMtimeNS(dir string) int64 {
	if dir == "" {
		return 0
	}
	var latest int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Name() != "." && ShouldSkip(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil && info.ModTime().UnixNano() > latest {
			latest = info.ModTime().UnixNano()
		}
		return nil
	})
	return latest
}

// ContentHash computes a deterministic SHA-256 hex digest (first 16 hex chars)
// over sorted relative paths and file contents under dir.
func ContentHash(dir string) (string, error) {
	var rels []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != dir && ShouldSkip(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rels = append(rels, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(rels)
	h := sha256.New()
	for _, rel := range rels {
		_, _ = io.WriteString(h, rel)
		h.Write([]byte{0})
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		h.Write(data)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}
