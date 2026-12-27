// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"infohub/go/internal/auth"
	"infohub/go/internal/config"
	"infohub/go/internal/organize"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

func newTestEnv(t *testing.T, extraYAML string) (*config.Config, *store.Store, *organize.Service) {
	t.Helper()
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(cfgDir, "hub.local.yaml")
	yaml := "hub:\n  database: data/hub.db\n  timezone_offset_hours: 8\n" + extraYAML
	if err := os.WriteFile(cfgPath, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath, dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.DBPath(), sqlitedb.Options{WALRestartBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := organize.NewService(st, cfg)
	return cfg, st, svc
}

func TestBriefAndReminders(t *testing.T) {
	cfg, st, svc := newTestEnv(t, "")
	ctx := context.Background()
	now := time.Now().Unix()
	dueSoon := now + 3600
	evSoon := now + 1800

	todoID, err := svc.CreateUnit(ctx, organize.CreateUnitInput{
		Kind: "todo", Title: "Submit Go rewrite PR", DueAt: &dueSoon, Tags: []string{"project:infohub"}, ForMe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUnit(ctx, organize.CreateUnitInput{
		Kind: "event", Title: "Architecture review", StartAt: &evSoon, Tags: []string{"project:infohub"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUnit(ctx, organize.CreateUnitInput{
		Kind: "decision", Title: "Use zero-CGo SQLite", Tags: []string{"project:infohub"},
	}); err != nil {
		t.Fatal(err)
	}
	svc.Invalidate()

	md, err := Brief(ctx, svc, 7, []string{"project:infohub"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Open todos", "Submit Go rewrite PR", "## Upcoming events", "Architecture review", "## Decisions / Topics / Questions / Announcements", "Use zero-CGo SQLite"} {
		if !strings.Contains(md, want) {
			t.Fatalf("brief missing %q:\n%s", want, md)
		}
	}

	n, err := RunReminders(ctx, cfg, svc)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("expected 2 reminders, got %d", n)
	}
	// Running again should find none already reminded.
	n2, err := RunReminders(ctx, cfg, svc)
	if err != nil || n2 != 0 {
		t.Fatalf("expected 0 repeat reminders, got %d (err=%v)", n2, err)
	}
	var reminded int64
	if err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT reminded_at FROM units WHERE id=?", todoID)
		if ok {
			reminded = row.Int("reminded_at")
		}
		return err
	}); err != nil || reminded <= 0 {
		t.Fatalf("expected reminded_at > 0, got %d (err=%v)", reminded, err)
	}
}

type fakeRunner struct {
	calls int
	err   error
}

func (f *fakeRunner) Chat(_ context.Context, _ []ChatMessage) (ChatResult, error) {
	f.calls++
	if f.err != nil {
		return ChatResult{}, f.err
	}
	return ChatResult{Reply: "done"}, nil
}

type deadlineProbeRunner struct {
	sawDeadline bool
}

func (p *deadlineProbeRunner) Chat(ctx context.Context, _ []ChatMessage) (ChatResult, error) {
	_, p.sawDeadline = ctx.Deadline()
	return ChatResult{Reply: "ok"}, nil
}

func TestSchedulerRunsWithoutDeadline(t *testing.T) {
	_, st, _ := newTestEnv(t, "")
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	if _, err := st.SaveSchedule(ctx, store.Schedule{
		Name:      "Big topic refresh",
		Prompt:    "refresh topics",
		Mode:      "daily",
		DailyTime: "09:00",
		Enabled:   true,
	}, now.Add(-time.Minute).Unix(), 0); err != nil {
		t.Fatal(err)
	}
	probe := &deadlineProbeRunner{}
	sched := NewScheduler(st, probe, 8)
	sched.Now = func() time.Time { return now }
	if ran, err := sched.Step(ctx); err != nil || ran != 1 {
		t.Fatalf("Step ran=%d err=%v, want 1/nil", ran, err)
	}
	if probe.sawDeadline {
		t.Fatal("scheduled prompt context must not set a deadline")
	}
	cl := (&ChatClient{}).httpClient(nil)
	if cl.Timeout != 0 {
		t.Fatalf("default ChatClient timeout = %v, want 0 (no deadline)", cl.Timeout)
	}
}

func TestSchedulerAndNextRun(t *testing.T) {
	_, st, _ := newTestEnv(t, "")
	ctx := context.Background()
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, loc)

	dailyNext := NextRun(store.Schedule{Mode: "daily", DailyTime: "09:30"}, 8, now)
	want := time.Date(2026, 12, 27, 9, 30, 0, 0, loc).Unix()
	if dailyNext != want {
		t.Fatalf("daily NextRun = %d, want %d", dailyNext, want)
	}
	iv := int64(30)
	if got := NextRun(store.Schedule{Mode: "interval", IntervalMinutes: &iv}, 8, now); got != now.Unix()+1800 {
		t.Fatalf("interval NextRun mismatch: %d", got)
	}

	sc, err := st.SaveSchedule(ctx, store.Schedule{
		Name: "Morning brief", Enabled: true, Mode: "interval", IntervalMinutes: &iv, Prompt: "brief me",
	}, now.Unix()-10, 0)
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{}
	sched := NewScheduler(st, runner, 8)
	sched.Now = func() time.Time { return now }
	ran, err := sched.Step(ctx)
	if err != nil || ran != 1 || runner.calls != 1 {
		t.Fatalf("sched.Step ran=%d calls=%d err=%v", ran, runner.calls, err)
	}
	updated, ok, _ := st.ScheduleByID(ctx, sc.ID)
	if !ok || updated.LastStatus != "ok" || updated.NextRun == nil || *updated.NextRun != now.Unix()+1800 {
		t.Fatalf("unexpected schedule state: %+v", updated)
	}
}

func TestChatAndStreamWithToolsAndDSML(t *testing.T) {
	if got := StripDSML("hello <|DSML|tool_call>secret"); strings.TrimSpace(got) != "hello" {
		t.Fatalf("StripDSML failed: %q", got)
	}
	var round atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		stream, _ := req["stream"].(bool)
		n := round.Add(1)
		if !stream {
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{
						"message": map[string]any{
							"role": "assistant",
							"tool_calls": []map[string]any{{
								"id":   "call_1",
								"type": "function",
								"function": map[string]any{
									"name":      "create_unit",
									"arguments": `{"kind":"todo","title":"Ship Go server"}`,
								},
							}},
						},
					}},
					"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 20},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{"role": "assistant", "content": "Created [[u:1]] <|DSML|bad"},
				}},
				"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 10},
			})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thinking\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hi \"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"world <|DSML|leak\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":50,\"completion_tokens\":5}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfg, _, svc := newTestEnv(t, fmt.Sprintf("ai:\n  enabled: true\n  base_url: %s\n  api_key: test-key\n  daily_budget_usd: 1.0\n", srv.URL))
	client := NewChatClient(cfg, svc, DefaultTools())
	if len(client.Tools.List()) != 13 {
		t.Fatalf("expected 13 tools, got %d", len(client.Tools.List()))
	}

	res, err := client.Chat(context.Background(), []ChatMessage{{Role: "user", Content: "add todo"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Reply != "Created [[u:1]]" || len(res.Changes) != 1 || res.Changes[0] != "create_unit" {
		t.Fatalf("unexpected chat result: %+v", res)
	}

	var events []StreamEvent
	if err := client.ChatStream(context.Background(), []ChatMessage{{Role: "user", Content: "hi"}}, func(ev StreamEvent) {
		events = append(events, ev)
	}); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	sawReason, sawDone := false, false
	for _, ev := range events {
		switch ev.Type {
		case "reasoning":
			sawReason = true
		case "delta":
			text.WriteString(ev.Text)
		case "done":
			sawDone = true
		}
	}
	if !sawReason || !sawDone || strings.Contains(text.String(), "DSML") || !strings.Contains(text.String(), "Hi world") {
		t.Fatalf("unexpected stream events: %+v (text=%q)", events, text.String())
	}

	// Exhaust budget and verify refusal.
	_, _ = cfg.SaveSettings(map[string]any{"ai.daily_budget_usd": 0.00001})
	if _, err := client.Chat(context.Background(), []ChatMessage{{Role: "user", Content: "over budget"}}); err == nil {
		t.Fatal("expected budget error")
	}
}

func TestAgentAPIScopesDryRunIdempotencyAndRate(t *testing.T) {
	_, st, svc := newTestEnv(t, "")
	api := NewAgentAPI(svc, DefaultTools())
	ctx := context.Background()

	readOnly := auth.Principal{Name: "token:reader", Kind: "token", Scopes: []string{"read"}}
	rw := auth.Principal{Name: "token:writer", Kind: "token", Scopes: []string{"read", "write"}}

	if _, err := api.CallTool(ctx, readOnly, "create_unit", map[string]any{"title": "nope"}, false, ""); !errors.Is(err, ErrAgentForbidden) {
		t.Fatalf("expected forbidden for read-only token, got %v", err)
	}

	// Dry run must NOT touch live DB.
	dryRaw, err := api.CallTool(ctx, rw, "create_unit", map[string]any{"kind": "todo", "title": "ghost"}, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dryRaw), `"dry_run":true`) || !strings.Contains(string(dryRaw), `"ref":"[[u:1]]"`) {
		t.Fatalf("unexpected dry_run payload: %s", dryRaw)
	}
	stats, _ := st.StatsSnapshot(ctx)
	if stats.Units != 0 {
		t.Fatalf("dry_run leaked %d units into live DB", stats.Units)
	}

	// Idempotent live write creates exactly once.
	r1, err := api.CallTool(ctx, rw, "create_unit", map[string]any{"kind": "todo", "title": "real"}, false, "idem-1")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := api.CallTool(ctx, rw, "create_unit", map[string]any{"kind": "todo", "title": "real"}, false, "idem-1")
	if err != nil {
		t.Fatal(err)
	}
	if string(r1) != string(r2) {
		t.Fatalf("idempotency mismatch: %s vs %s", r1, r2)
	}
	stats, _ = st.StatsSnapshot(ctx)
	if stats.Units != 1 {
		t.Fatalf("expected 1 unit, got %d", stats.Units)
	}
	ch, err := api.Changes(ctx, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(ch)
	if !strings.Contains(string(b), `"/unit/1"`) {
		t.Fatalf("changes missing html_url annotation: %s", b)
	}

	// Rate limit at 120/min.
	for range AgentRateLimit {
		if err := api.CheckRate("token:spam"); err != nil {
			t.Fatalf("unexpected early rate limit: %v", err)
		}
	}
	if err := api.CheckRate("token:spam"); !errors.Is(err, ErrAgentRateLimited) {
		t.Fatalf("expected rate limit error, got %v", err)
	}
}
