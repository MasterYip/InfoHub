// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package apps

import (
	"context"
	"fmt"
	"log"
	"os/exec"
	"runtime"
	"time"

	"infohub/go/internal/config"
	"infohub/go/internal/organize"
	"infohub/go/internal/platform/clock"
	"infohub/go/internal/sqlitedb"
)

// toastScript displays a Windows toast notification without interpolating user text.
const toastScript = `
$ErrorActionPreference = 'SilentlyContinue'
[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] > $null
[Windows.Data.Xml.Dom.XmlDocument, Windows.Data.Xml.Dom.XmlDocument, ContentType = WindowsRuntime] > $null
$xml = New-Object Windows.Data.Xml.Dom.XmlDocument
$t1 = [System.Security.SecurityElement]::Escape($env:INFOHUB_T1)
$t2 = [System.Security.SecurityElement]::Escape($env:INFOHUB_T2)
$xml.LoadXml("<toast><visual><binding template='ToastText02'><text id='1'>$t1</text><text id='2'>$t2</text></binding></visual></toast>")
$toast = [Windows.UI.Notifications.ToastNotification]::new($xml)
[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('InfoHub').Show($toast)
`

type dueReminder struct {
	ID    int64
	Kind  string
	Title string
	At    int64
}

// RunReminders scans open, un-reminded todo and event units inside the
// configured lead windows, marks reminded_at, and dispatches toast alerts on
// Windows (logging elsewhere).
func RunReminders(ctx context.Context, cfg *config.Config, svc *organize.Service) (int, error) {
	if cfg != nil && !cfg.GetBool("apps.reminders.enabled", true) {
		return 0, nil
	}
	todoLeadHours := 24
	eventLeadMin := 60
	useToast := true
	tzHours := 8
	if cfg != nil {
		todoLeadHours = cfg.GetInt("apps.reminders.todo_lead_hours", 24)
		eventLeadMin = cfg.GetInt("apps.reminders.event_lead_minutes", 60)
		useToast = cfg.GetBool("apps.reminders.toast", true)
		tzHours = cfg.TimezoneOffsetHours()
	}
	now := time.Now().Unix()
	todoUntil := now + int64(max(1, todoLeadHours))*3600
	eventUntil := now + int64(max(1, eventLeadMin))*60

	var items []dueReminder
	err := svc.Store().DB().Read(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q, `
			SELECT id, kind, title,
			       CASE WHEN kind='event' THEN coalesce(start_at, due_at) ELSE due_at END AS target_at
			FROM units
			WHERE status='open' AND reminded_at IS NULL
			  AND (
			    (kind='todo' AND due_at IS NOT NULL AND due_at BETWEEN ? AND ?)
			    OR (kind='event' AND coalesce(start_at, due_at) IS NOT NULL AND coalesce(start_at, due_at) BETWEEN ? AND ?)
			  )
			ORDER BY target_at ASC, id ASC
			LIMIT 50`, now, todoUntil, now, eventUntil)
		if err != nil {
			return err
		}
		items = make([]dueReminder, 0, len(rows))
		for _, r := range rows {
			items = append(items, dueReminder{
				ID:    r.Int("id"),
				Kind:  r.Str("kind"),
				Title: r.Str("title"),
				At:    r.Int("target_at"),
			})
		}
		return nil
	})
	if err != nil || len(items) == 0 {
		return 0, err
	}

	loc := clock.FixedLocation(tzHours)
	ids := make([]int64, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	if err := svc.Store().DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		args := make([]any, 0, 1+len(ids))
		args = append(args, now)
		args = append(args, sqlitedb.Args(ids)...)
		_, err := q.ExecContext(ctx,
			"UPDATE units SET reminded_at=? WHERE id IN ("+sqlitedb.Marks(len(ids))+") AND reminded_at IS NULL",
			args...)
		return err
	}); err != nil {
		return 0, err
	}
	svc.Invalidate()

	for _, it := range items {
		label := "Todo due"
		if it.Kind == "event" {
			label = "Upcoming event"
		}
		head := fmt.Sprintf("InfoHub · %s", label)
		body := fmt.Sprintf("%s (%s)", it.Title, time.Unix(it.At, 0).In(loc).Format("01-02 15:04"))
		sendReminderToast(ctx, useToast, head, body)
	}
	return len(items), nil
}

func sendReminderToast(ctx context.Context, useToast bool, title, body string) {
	if useToast && runtime.GOOS == "windows" {
		tCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(tCtx, "powershell", "-NoProfile", "-NonInteractive", "-Command", toastScript)
		cmd.Env = append(cmd.Environ(), "INFOHUB_T1="+title, "INFOHUB_T2="+body)
		if err := cmd.Run(); err != nil {
			log.Printf("reminder toast failed: %v", err)
		}
		return
	}
	log.Printf("reminder: %s — %s", title, body)
}
