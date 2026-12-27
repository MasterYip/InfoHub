// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package webui_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"infohub/go/internal/webui"
)

func TestEmbeddedDistMatchesWebSource(t *testing.T) {
	distIndex := filepath.Join("dist", "index.html")
	if _, err := os.Stat(distIndex); os.IsNotExist(err) {
		t.Skip("internal/webui/dist not generated yet; run go generate ./internal/webui")
	} else if err != nil {
		t.Fatalf("stat %s: %v", distIndex, err)
	}

	webDir := filepath.Join("..", "..", "web")
	if _, err := os.Stat(filepath.Join(webDir, "index.html")); err != nil {
		t.Fatalf("stat web/index.html: %v", err)
	}

	versionPath := filepath.Join("dist", webui.VersionFile)
	versionBytes, err := os.ReadFile(versionPath)
	if err != nil {
		t.Fatalf("read %s (run go generate ./internal/webui): %v", versionPath, err)
	}
	recorded := strings.TrimSpace(string(versionBytes))
	if recorded == "" {
		t.Fatalf("%s is empty; run go generate ./internal/webui", versionPath)
	}

	srcHash, err := webui.ContentHash(webDir)
	if err != nil {
		t.Fatalf("ContentHash(%s): %v", webDir, err)
	}
	if srcHash != recorded {
		t.Fatalf("embedded dist is stale: ContentHash(web)=%s, %s=%s; run go generate ./internal/webui", srcHash, versionPath, recorded)
	}

	distHash, err := webui.ContentHash("dist")
	if err != nil {
		t.Fatalf("ContentHash(dist): %v", err)
	}
	if distHash != recorded {
		t.Fatalf("dist content mismatch: ContentHash(dist)=%s, %s=%s; run go generate ./internal/webui", distHash, versionPath, recorded)
	}

	t.Setenv("INFOHUB_ASSET_VERSION", "")
	assets, ok := webui.Embedded()
	if !ok {
		t.Fatal("webui.Embedded() returned ok=false while dist/index.html exists")
	}
	if got := assets.Version(); got != recorded {
		t.Fatalf("Embedded().Version()=%q, want %q", got, recorded)
	}
}
