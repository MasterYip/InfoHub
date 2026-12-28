// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package organize_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"infohub/go/internal/config"
	"infohub/go/internal/organize"
	"infohub/go/internal/platform/clock"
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

func TestBuildUnitFilterSharedContract(t *testing.T) {
	type expectedFilterSpec struct {
		Tags           []string `json:"tags"`
		Kinds          []string `json:"kinds"`
		Status         string   `json:"status"`
		Statuses       []string `json:"statuses"`
		Q              string   `json:"q"`
		Days           *float64 `json:"days"`
		DueDays        *float64 `json:"dueDays"`
		Since          *int64   `json:"since"`
		Until          *int64   `json:"until"`
		DueBefore      *int64   `json:"dueBefore"`
		DueAfter       *int64   `json:"dueAfter"`
		IncludeOverdue *bool    `json:"includeOverdue"`
		IncludeUndated *bool    `json:"includeUndated"`
		Roots          bool     `json:"roots"`
		Mine           *bool    `json:"mine"`
		Unscheduled    bool     `json:"unscheduled"`
		Order          string   `json:"order"`
		Limit          int      `json:"limit"`
		Offset         int      `json:"offset"`
	}
	type contractCase struct {
		Name           string             `json:"name"`
		ExpectedQuery  map[string]string  `json:"expectedQuery"`
		ExpectedFilter expectedFilterSpec `json:"expectedFilter"`
	}
	type contractFixture struct {
		FixedNow int64          `json:"fixedNow"`
		Cases    []contractCase `json:"cases"`
	}

	fixturePath := filepath.Join("..", "..", "tests", "contracts", "unit_query_cases.json")
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read %s: %v", fixturePath, err)
	}
	var fixture contractFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("unmarshal %s: %v", fixturePath, err)
	}
	if len(fixture.Cases) < 6 {
		t.Fatalf("expected >=6 contract cases, got %d", len(fixture.Cases))
	}

	equalFloatPtr := func(got, want *float64) bool {
		if got == nil || want == nil {
			return got == want
		}
		return *got == *want
	}
	equalInt64Ptr := func(got, want *int64) bool {
		if got == nil || want == nil {
			return got == want
		}
		return *got == *want
	}
	equalBoolPtr := func(got, want *bool) bool {
		if got == nil || want == nil {
			return got == want
		}
		return *got == *want
	}

	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			got := organize.BuildUnitFilter(tc.ExpectedQuery, fixture.FixedNow)
			want := tc.ExpectedFilter
			if !slices.Equal(got.Tags, want.Tags) {
				t.Errorf("Tags = %v, want %v", got.Tags, want.Tags)
			}
			if !slices.Equal(got.Kinds, want.Kinds) {
				t.Errorf("Kinds = %v, want %v", got.Kinds, want.Kinds)
			}
			if got.Status != want.Status {
				t.Errorf("Status = %q, want %q", got.Status, want.Status)
			}
			if !slices.Equal(got.Statuses, want.Statuses) {
				t.Errorf("Statuses = %v, want %v", got.Statuses, want.Statuses)
			}
			if got.Q != want.Q {
				t.Errorf("Q = %q, want %q", got.Q, want.Q)
			}
			if !equalFloatPtr(got.Days, want.Days) {
				t.Errorf("Days = %v, want %v", got.Days, want.Days)
			}
			if !equalFloatPtr(got.DueDays, want.DueDays) {
				t.Errorf("DueDays = %v, want %v", got.DueDays, want.DueDays)
			}
			if !equalInt64Ptr(got.Since, want.Since) {
				t.Errorf("Since = %v, want %v", got.Since, want.Since)
			}
			if !equalInt64Ptr(got.Until, want.Until) {
				t.Errorf("Until = %v, want %v", got.Until, want.Until)
			}
			if !equalInt64Ptr(got.DueBefore, want.DueBefore) {
				t.Errorf("DueBefore = %v, want %v", got.DueBefore, want.DueBefore)
			}
			if !equalInt64Ptr(got.DueAfter, want.DueAfter) {
				t.Errorf("DueAfter = %v, want %v", got.DueAfter, want.DueAfter)
			}
			if !equalBoolPtr(got.IncludeOverdue, want.IncludeOverdue) {
				t.Errorf("IncludeOverdue = %v, want %v", got.IncludeOverdue, want.IncludeOverdue)
			}
			if !equalBoolPtr(got.IncludeUndated, want.IncludeUndated) {
				t.Errorf("IncludeUndated = %v, want %v", got.IncludeUndated, want.IncludeUndated)
			}
			if got.Roots != want.Roots {
				t.Errorf("Roots = %v, want %v", got.Roots, want.Roots)
			}
			if !equalBoolPtr(got.Mine, want.Mine) {
				t.Errorf("Mine = %v, want %v", got.Mine, want.Mine)
			}
			if got.Unscheduled != want.Unscheduled {
				t.Errorf("Unscheduled = %v, want %v", got.Unscheduled, want.Unscheduled)
			}
			if got.Order != want.Order {
				t.Errorf("Order = %q, want %q", got.Order, want.Order)
			}
			if got.Limit != want.Limit {
				t.Errorf("Limit = %d, want %d", got.Limit, want.Limit)
			}
			if got.Offset != want.Offset {
				t.Errorf("Offset = %d, want %d", got.Offset, want.Offset)
			}
		})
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

func TestBuildUnitFilterDateBoundsAndOverdueUndated(t *testing.T) {
	// fixedNow: 2027-01-15T08:00:00Z (2027-01-15 16:00:00+08:00)
	fixedNow := int64(1_800_000_000)
	utcPlus8 := clock.FixedLocation(8)

	// Timezone-aware date bounds (start of day 00:00:00, end of day 23:59:59 in loc).
	fTZ := organize.BuildUnitFilterInLocation(map[string]string{
		"activity_since":  "2027-01-10",
		"activity_until":  "2027-01-12",
		"due_since":       "2027-01-14",
		"due_until":       "2027-01-20",
		"include_overdue": "0",
		"include_undated": "0",
	}, fixedNow, utcPlus8)
	wantActSince := time.Date(2027, 1, 10, 0, 0, 0, 0, utcPlus8).Unix()
	wantActUntil := time.Date(2027, 1, 12, 23, 59, 59, 0, utcPlus8).Unix()
	wantDueAfter := time.Date(2027, 1, 14, 0, 0, 0, 0, utcPlus8).Unix()
	wantDueBefore := time.Date(2027, 1, 20, 23, 59, 59, 0, utcPlus8).Unix()
	if fTZ.Since == nil || *fTZ.Since != wantActSince || fTZ.Until == nil || *fTZ.Until != wantActUntil {
		t.Fatalf("activity bounds = (%v, %v), want (%d, %d)", fTZ.Since, fTZ.Until, wantActSince, wantActUntil)
	}
	if fTZ.DueAfter == nil || *fTZ.DueAfter != wantDueAfter || fTZ.DueBefore == nil || *fTZ.DueBefore != wantDueBefore {
		t.Fatalf("due bounds = (%v, %v), want (%d, %d)", fTZ.DueAfter, fTZ.DueBefore, wantDueAfter, wantDueBefore)
	}
	if fTZ.IncludeOverdue == nil || *fTZ.IncludeOverdue || fTZ.IncludeUndated == nil || *fTZ.IncludeUndated {
		t.Fatalf("include flags = (overdue=%v, undated=%v), want (false, false)", fTZ.IncludeOverdue, fTZ.IncludeUndated)
	}

	// Explicit since/until win over activity_since/until; partial due_since prevents due_days clobbering.
	fPrec := organize.BuildUnitFilterInLocation(map[string]string{
		"since":          "1799900000",
		"until":          "1799990000",
		"activity_since": "2027-01-01",
		"activity_until": "2027-01-02",
		"due_days":       "7",
		"due_since":      "2027-01-16",
		"days":           "7",
	}, fixedNow, time.UTC)
	if fPrec.Since == nil || *fPrec.Since != 1799900000 || fPrec.Until == nil || *fPrec.Until != 1799990000 {
		t.Fatalf("explicit since/until should win: (%v, %v)", fPrec.Since, fPrec.Until)
	}
	if fPrec.DueBefore != nil || fPrec.DueAfter == nil || *fPrec.DueAfter != time.Date(2027, 1, 16, 0, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("partial due_since must not be clobbered by due_days: after=%v before=%v", fPrec.DueAfter, fPrec.DueBefore)
	}

	// Behavioral Query tests across all 6 parameters.
	ctx := context.Background()
	svc, st, _ := newTestService(t)
	tsPtr := func(y int, m time.Month, d, h int) *int64 {
		v := time.Date(y, m, d, h, 0, 0, 0, time.UTC).Unix()
		return &v
	}
	createUnit := func(title, status string, due *int64, msgAt int64) int64 {
		ids, err := st.AddMessages(ctx, []store.MessageInput{{
			Source:      "lark",
			Account:     "a1",
			ItemKey:     "k-" + title,
			Channel:     "c1",
			ChannelName: "C1",
			SentAt:      msgAt,
			Kind:        "text",
			Text:        title,
			Policy:      "watch",
		}})
		if err != nil {
			t.Fatal(err)
		}
		id, err := svc.CreateUnit(ctx, organize.CreateUnitInput{
			Kind:          "todo",
			Title:         title,
			Status:        status,
			DueAt:         due,
			FromMessageID: &ids[0],
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	idOverdue := createUnit("overdue-open", "open", tsPtr(2027, 1, 10, 12), time.Date(2027, 1, 5, 12, 0, 0, 0, time.UTC).Unix())
	idDonePast := createUnit("done-past", "done", tsPtr(2027, 1, 10, 12), time.Date(2027, 1, 5, 12, 0, 0, 0, time.UTC).Unix())
	idInDue := createUnit("in-due", "open", tsPtr(2027, 1, 18, 12), time.Date(2027, 1, 11, 12, 0, 0, 0, time.UTC).Unix())
	idLater := createUnit("later-due", "open", tsPtr(2027, 2, 1, 12), time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC).Unix())
	idUndated := createUnit("undated-open", "open", nil, time.Date(2027, 1, 12, 12, 0, 0, 0, time.UTC).Unix())
	svc.Invalidate()

	queryIDs := func(qs map[string]string) []int64 {
		items, err := svc.Query(ctx, organize.BuildUnitFilterInLocation(qs, fixedNow, time.UTC))
		if err != nil {
			t.Fatalf("Query(%v): %v", qs, err)
		}
		out := make([]int64, 0, len(items))
		for _, it := range items {
			out = append(out, it.ID)
		}
		slices.Sort(out)
		return out
	}

	assertIDs := func(label string, got, want []int64) {
		t.Helper()
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("%s: got %v, want %v", label, got, want)
		}
	}

	assertIDs("activity_since/until", queryIDs(map[string]string{
		"activity_since": "2027-01-11",
		"activity_until": "2027-01-12",
	}), []int64{idInDue, idUndated})

	assertIDs("include_overdue=0 excludes only open overdue", queryIDs(map[string]string{
		"include_overdue": "0",
	}), []int64{idDonePast, idInDue, idLater, idUndated})

	assertIDs("include_undated=0 excludes undated", queryIDs(map[string]string{
		"include_undated": "0",
	}), []int64{idOverdue, idDonePast, idInDue, idLater})

	assertIDs("due window strict when include_overdue omitted", queryIDs(map[string]string{
		"due_since": "2027-01-16",
		"due_until": "2027-01-20",
	}), []int64{idInDue})

	assertIDs("due window rescues open overdue when include_overdue=1", queryIDs(map[string]string{
		"due_since":       "2027-01-16",
		"due_until":       "2027-01-20",
		"include_overdue": "1",
	}), []int64{idOverdue, idInDue})

	assertIDs("due window excludes overdue when include_overdue=0", queryIDs(map[string]string{
		"due_since":       "2027-01-16",
		"due_until":       "2027-01-20",
		"include_overdue": "0",
	}), []int64{idInDue})
}
