// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package organize_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"infohub/go/internal/config"
	"infohub/go/internal/organize"
	"infohub/go/internal/store"
)

func TestBuildUnitFilterStatusCSVAndStatuses(t *testing.T) {
	now := int64(1_800_000_000)

	cases := []struct {
		name         string
		qs           map[string]string
		wantStatus   string
		wantStatuses []string
	}{
		{
			name:       "single status",
			qs:         map[string]string{"status": "open"},
			wantStatus: "open",
		},
		{
			name:       "all status",
			qs:         map[string]string{"status": "all"},
			wantStatus: "all",
		},
		{
			name:         "comma-separated status deduplicated and trimmed",
			qs:           map[string]string{"status": "open, done, open , "},
			wantStatuses: []string{"open", "done"},
		},
		{
			name: "empty comma status ignored",
			qs:   map[string]string{"status": " , , "},
		},
		{
			name:         "comma-separated statuses deduplicated and trimmed",
			qs:           map[string]string{"statuses": "done, snoozed, done, "},
			wantStatuses: []string{"done", "snoozed"},
		},
		{
			name:         "single statuses sets both",
			qs:           map[string]string{"statuses": "open"},
			wantStatus:   "open",
			wantStatuses: []string{"open"},
		},
		{
			name:         "statuses overrides status",
			qs:           map[string]string{"status": "dropped", "statuses": "open,done"},
			wantStatuses: []string{"open", "done"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := organize.BuildUnitFilter(tc.qs, now)
			if f.Status != tc.wantStatus {
				t.Fatalf("Status = %q, want %q", f.Status, tc.wantStatus)
			}
			if !slices.Equal(f.Statuses, tc.wantStatuses) {
				t.Fatalf("Statuses = %v, want %v", f.Statuses, tc.wantStatuses)
			}
		})
	}

	ctx := context.Background()
	svc, _, _ := newTestService(t)
	idOpen, err := svc.CreateUnit(ctx, organize.CreateUnitInput{Kind: "todo", Title: "Open item", Status: "open"})
	if err != nil {
		t.Fatal(err)
	}
	idDone, err := svc.CreateUnit(ctx, organize.CreateUnitInput{Kind: "todo", Title: "Done item", Status: "done"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.CreateUnit(ctx, organize.CreateUnitInput{Kind: "todo", Title: "Dropped item", Status: "dropped"})
	if err != nil {
		t.Fatal(err)
	}

	for _, qs := range []map[string]string{
		{"status": "open,done,open"},
		{"statuses": "open,done"},
	} {
		items, err := svc.Query(ctx, organize.BuildUnitFilter(qs, now))
		if err != nil {
			t.Fatalf("Query(%v): %v", qs, err)
		}
		got := make([]int64, 0, len(items))
		for _, it := range items {
			got = append(got, it.ID)
		}
		if len(got) != 2 || !slices.Contains(got, idOpen) || !slices.Contains(got, idDone) {
			t.Fatalf("Query(%v) ids = %v, want {%d, %d}", qs, got, idOpen, idDone)
		}
	}

	// Blank-only Statuses slice falls back to default (exclude dropped).
	items, err := svc.Query(ctx, organize.UnitFilter{Statuses: []string{"", " "}})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("blank Statuses returned %d items, want 2 (excluding dropped)", len(items))
	}
}

func TestSummaryChannelCanRefresh(t *testing.T) {
	ctx := context.Background()
	svc, st, _ := newTestService(t)
	now := time.Now().Unix()

	if _, err := st.AddMessages(ctx, []store.MessageInput{
		{Source: "lark", Account: "a1", ItemKey: "l1", Channel: "ch1", ChannelName: "Lark", SentAt: now, Kind: "text", Text: "hello lark", Policy: "watch"},
		{Source: "other", Account: "o1", ItemKey: "o1", Channel: "ch2", ChannelName: "Other", SentAt: now, Kind: "text", Text: "hello other", Policy: "watch"},
	}); err != nil {
		t.Fatal(err)
	}

	resDisabled, err := svc.Summary(ctx, 24, "", organize.SummaryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range resDisabled.Digest {
		if ch.CanRefresh {
			t.Fatalf("expected can_refresh=false when lark disabled, got %+v", ch)
		}
	}

	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "hub.yaml")
	if err := writeFileHelper(yamlPath, "sources:\n  lark:\n    enabled: true\n"); err != nil {
		t.Fatal(err)
	}
	larkCfg, err := config.Load(yamlPath, dir)
	if err != nil {
		t.Fatal(err)
	}
	svcEnabled := organize.NewService(st, larkCfg)
	resEnabled, err := svcEnabled.Summary(ctx, 24, "", organize.SummaryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, ch := range resEnabled.Digest {
		seen[ch.Source] = ch.CanRefresh
	}
	if !seen["lark"] || seen["other"] {
		t.Fatalf("unexpected can_refresh flags: %+v", seen)
	}
}
