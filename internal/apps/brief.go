// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package apps implements InfoHub's application services: Markdown briefs,
// due-item reminders, scheduled assistant tasks, streaming chat with tools,
// and the /api/agent/v1 scoped tool surface.
package apps

import (
	"context"
	"fmt"
	"strings"
	"time"

	"infohub/go/internal/organize"
	"infohub/go/internal/platform/clock"
)

// Brief generates a Markdown summary over the current Layer-2 snapshot for the
// given activity/lookahead window in days and optional tag filters.
func Brief(ctx context.Context, svc *organize.Service, days int, tags []string) (string, error) {
	if days <= 0 {
		days = 7
	}
	tzHours := 8
	if svc.Config() != nil {
		tzHours = svc.Config().TimezoneOffsetHours()
	}
	loc := clock.FixedLocation(tzHours)
	now := time.Now().In(loc)
	nowUnix := now.Unix()
	since := nowUnix - int64(days)*86400
	until := nowUnix + int64(days)*86400

	cleanTags := cleanNonEmpty(tags)
	todos, err := svc.Query(ctx, organize.UnitFilter{
		Kinds:  []string{"todo"},
		Status: "open",
		Tags:   cleanTags,
		Order:  "due",
		Limit:  100,
	})
	if err != nil {
		return "", err
	}
	events, err := svc.Query(ctx, organize.UnitFilter{
		Kinds:  []string{"event"},
		Status: "open",
		Tags:   cleanTags,
		Order:  "due",
		Limit:  100,
	})
	if err != nil {
		return "", err
	}
	var upcoming []organize.UnitView
	for _, ev := range events {
		ts := ev.StartAt
		if ts == nil {
			ts = ev.DueAt
		}
		if ts == nil || (*ts >= nowUnix-3600 && *ts <= until) {
			upcoming = append(upcoming, ev)
		}
	}

	otherKinds := []string{"decision", "topic", "question", "announcement"}
	others, err := svc.Query(ctx, organize.UnitFilter{
		Kinds:  otherKinds,
		Status: "open",
		Tags:   cleanTags,
		Since:  &since,
		Until:  &nowUnix,
		Order:  "activity",
		Limit:  200,
	})
	if err != nil {
		return "", err
	}
	grouped := map[string][]organize.UnitView{}
	for _, u := range others {
		grouped[u.Kind] = append(grouped[u.Kind], u)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Info Hub Brief (%s, %d days)\n", now.Format("2006-01-02 15:04"), days)
	if len(cleanTags) > 0 {
		fmt.Fprintf(&b, "\nTags: %s\n", strings.Join(cleanTags, ", "))
	}

	b.WriteString("\n## Open todos\n")
	if len(todos) == 0 {
		b.WriteString("\n- None.\n")
	} else {
		b.WriteByte('\n')
		for _, u := range todos {
			due := "no due date"
			if u.DueAt != nil {
				due = "due " + time.Unix(*u.DueAt, 0).In(loc).Format("2006-01-02 15:04")
			}
			line := fmt.Sprintf("- **%s** [[u:%d]] (%s)", u.Title, u.ID, due)
			if u.Summary != nil && strings.TrimSpace(*u.Summary) != "" {
				line += " — " + oneLine(*u.Summary, 160)
			}
			b.WriteString(line + "\n")
		}
	}

	b.WriteString("\n## Upcoming events\n")
	if len(upcoming) == 0 {
		b.WriteString("\n- None.\n")
	} else {
		b.WriteByte('\n')
		for _, ev := range upcoming {
			when := "TBD"
			ts := ev.StartAt
			if ts == nil {
				ts = ev.DueAt
			}
			if ts != nil {
				when = time.Unix(*ts, 0).In(loc).Format("2006-01-02 15:04")
			}
			line := fmt.Sprintf("- **%s** [[u:%d]] (%s)", ev.Title, ev.ID, when)
			if ev.Summary != nil && strings.TrimSpace(*ev.Summary) != "" {
				line += " — " + oneLine(*ev.Summary, 160)
			}
			b.WriteString(line + "\n")
		}
	}

	b.WriteString("\n## Decisions / Topics / Questions / Announcements\n")
	sections := []struct {
		kind  string
		label string
	}{
		{"decision", "Decisions"},
		{"topic", "Topics"},
		{"question", "Questions"},
		{"announcement", "Announcements"},
	}
	hasAny := false
	for _, sec := range sections {
		items := grouped[sec.kind]
		if len(items) == 0 {
			continue
		}
		hasAny = true
		fmt.Fprintf(&b, "\n### %s\n\n", sec.label)
		for _, u := range items {
			line := fmt.Sprintf("- **%s** [[u:%d]]", u.Title, u.ID)
			if u.Summary != nil && strings.TrimSpace(*u.Summary) != "" {
				line += " — " + oneLine(*u.Summary, 160)
			}
			b.WriteString(line + "\n")
		}
	}
	if !hasAny {
		b.WriteString("\n- None in this window.\n")
	}
	return b.String(), nil
}

func cleanNonEmpty(in []string) []string {
	var out []string
	for _, s := range in {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func oneLine(s string, maxRunes int) string {
	flat := strings.Join(strings.Fields(s), " ")
	r := []rune(flat)
	if len(r) <= maxRunes {
		return flat
	}
	return string(r[:maxRunes-1]) + "…"
}
