// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Command webgen copies web/ into internal/webui/dist (skipping hidden and
// backup files) and writes the asset SHA hash into .infohub-build.
package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"infohub/go/internal/webui"
)

func main() {
	src := filepath.Join("..", "..", "web")
	dst := "dist"
	if len(os.Args) > 1 {
		src = os.Args[1]
	}
	if len(os.Args) > 2 {
		dst = os.Args[2]
	}
	fi, err := os.Stat(src)
	if err != nil || !fi.IsDir() {
		fmt.Fprintf(os.Stderr, "webgen: source directory not found: %s\n", src)
		os.Exit(1)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "webgen:", err)
		os.Exit(1)
	}
	entries, err := os.ReadDir(dst)
	if err != nil {
		fmt.Fprintln(os.Stderr, "webgen:", err)
		os.Exit(1)
	}
	for _, e := range entries {
		if e.Name() != ".keep" {
			if err := os.RemoveAll(filepath.Join(dst, e.Name())); err != nil {
				fmt.Fprintln(os.Stderr, "webgen:", err)
				os.Exit(1)
			}
		}
	}

	count := 0
	err = filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != src && webui.ShouldSkip(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		count++
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "webgen:", err)
		os.Exit(1)
	}
	hash, err := webui.ContentHash(dst)
	if err != nil {
		fmt.Fprintln(os.Stderr, "webgen:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(filepath.Join(dst, webui.VersionFile), []byte(hash+"\n"), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "webgen:", err)
		os.Exit(1)
	}
	if _, err := os.Stat(filepath.Join(dst, "index.html")); err != nil {
		fmt.Fprintf(os.Stderr, "webgen: warning: %s has no index.html yet\n", src)
	}
	fmt.Printf("webgen: %d files from %s -> %s, hash %s\n", count, src, dst, hash)
}
