// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"infohub/go/internal/config"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

// TestPerfRatchet seeds a synthetic InfoHub DB and enforces warm p50/p95 HTTP
// latency budgets. Set INFOHUB_PERF_FULL=1 to run against the full 8,130-unit /
// 160,000-message scale dataset.
func TestPerfRatchet(t *testing.T) {
	full := os.Getenv("INFOHUB_PERF_FULL") == "1"
	units, messages := 2000, 12000
	if full {
		units, messages = 8130, 160000
	} else if testing.Short() {
		units, messages = 500, 2000
	}

	dir := t.TempDir()
	cfgDir := filepath.Join(dir, "config")
	_ = os.MkdirAll(cfgDir, 0o755)
	cfgPath := filepath.Join(cfgDir, "hub.local.yaml")
	_ = os.WriteFile(cfgPath, []byte("hub:\n  database: data/hub.db\n  dashboard:\n    bind: 127.0.0.1\n    port: 0\n"), 0o600)
	cfg, err := config.Load(cfgPath, dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Dir(cfg.DBPath()), 0o755)

	seedStart := time.Now()
	if err := store.SeedBenchDB(context.Background(), cfg.DBPath(), units, messages); err != nil {
		t.Fatalf("SeedBenchDB(%d, %d): %v", units, messages, err)
	}
	t.Logf("seeded %d units / %d messages in %s", units, messages, time.Since(seedStart).Round(time.Millisecond))

	st, err := store.Open(cfg.DBPath(), sqlitedb.Options{WALRestartBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	app, err := New(Options{Cfg: cfg, Store: st, Version: "perf"})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(app.Handler())
	defer ts.Close()

	type probe struct {
		path   string
		budget time.Duration
	}
	probes := []probe{
		{"/api/today", 80 * time.Millisecond},
		{"/api/tags", 40 * time.Millisecond},
		{"/api/units?limit=60", 40 * time.Millisecond},
		{"/api/graph?limit=120", 50 * time.Millisecond},
		{"/api/status", 30 * time.Millisecond},
		{"/api/summary?hours=24", 150 * time.Millisecond},
		{"/api/search?q=plan", 150 * time.Millisecond},
	}

	const runs = 15
	client := &http.Client{Timeout: 10 * time.Second}
	for _, p := range probes {
		coldStart := time.Now()
		resp, err := client.Get(ts.URL + p.path)
		if err != nil {
			t.Fatalf("cold GET %s: %v", p.path, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		cold := time.Since(coldStart)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s returned %d", p.path, resp.StatusCode)
		}

		samples := make([]time.Duration, runs)
		for i := range runs {
			s := time.Now()
			r, err := client.Get(ts.URL + p.path)
			if err != nil {
				t.Fatalf("warm GET %s: %v", p.path, err)
			}
			_, _ = io.Copy(io.Discard, r.Body)
			r.Body.Close()
			samples[i] = time.Since(s)
		}
		slices.Sort(samples)
		p50 := samples[runs/2]
		p95 := samples[(runs*95)/100]
		t.Logf("%-24s cold=%-8s p50=%-8s p95=%-8s budget=%s",
			p.path, cold.Round(100*time.Microsecond), p50.Round(100*time.Microsecond), p95.Round(100*time.Microsecond), p.budget)
		if p95 > p.budget {
			t.Errorf("perf ratchet exceeded for %s: warm p95=%s > budget=%s", p.path, p95, p.budget)
		}
	}
}
