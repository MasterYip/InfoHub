// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package apps

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"infohub/go/internal/platform/clock"
	"infohub/go/internal/store"
)

const defaultSchedulePoll = 15 * time.Second

// NextRun computes the next Unix execution timestamp for sc strictly after now.
func NextRun(sc store.Schedule, tzHours int, now time.Time) int64 {
	loc := clock.FixedLocation(tzHours)
	local := now.In(loc)
	if sc.Mode == "daily" {
		h, m := 9, 0
		if parts := strings.Split(strings.TrimSpace(sc.DailyTime), ":"); len(parts) == 2 {
			if ph, err := strconv.Atoi(parts[0]); err == nil && ph >= 0 && ph <= 23 {
				h = ph
			}
			if pm, err := strconv.Atoi(parts[1]); err == nil && pm >= 0 && pm <= 59 {
				m = pm
			}
		}
		cand := time.Date(local.Year(), local.Month(), local.Day(), h, m, 0, 0, loc)
		if !cand.After(local) {
			cand = cand.AddDate(0, 0, 1)
		}
		return cand.Unix()
	}
	mins := int64(60)
	if sc.IntervalMinutes != nil && *sc.IntervalMinutes > 0 {
		mins = *sc.IntervalMinutes
	}
	if mins > 10080 {
		mins = 10080
	}
	return now.Unix() + mins*60
}

// ChatRunner runs one scheduled prompt turn.
type ChatRunner interface {
	Chat(ctx context.Context, msgs []ChatMessage) (ChatResult, error)
}

// Scheduler polls store.DueSchedules and runs each due prompt through ChatRunner.
type Scheduler struct {
	Store    *store.Store
	Runner   ChatRunner
	TZHours  int
	Interval time.Duration
	Now      func() time.Time

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// NewScheduler constructs a Scheduler polling every 15s.
func NewScheduler(st *store.Store, runner ChatRunner, tzHours int) *Scheduler {
	return &Scheduler{
		Store:    st,
		Runner:   runner,
		TZHours:  tzHours,
		Interval: defaultSchedulePoll,
		Now:      time.Now,
	}
}

func (s *Scheduler) nowTime() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Start runs the background polling loop until ctx is cancelled or Stop is called.
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	if s.done != nil {
		s.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.cancel = cancel
	s.done = done
	s.mu.Unlock()

	interval := s.Interval
	if interval <= 0 {
		interval = defaultSchedulePoll
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			_, _ = s.Step(runCtx)
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// Stop cancels the scheduler loop and waits for it to finish.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	done := s.done
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// Step processes up to 8 due schedules sequentially.
func (s *Scheduler) Step(ctx context.Context) (int, error) {
	if s.Store == nil || s.Runner == nil {
		return 0, nil
	}
	now := s.nowTime()
	due, err := s.Store.DueSchedules(ctx, now.Unix())
	if err != nil {
		return 0, err
	}
	if len(due) > 8 {
		due = due[:8]
	}
	ran := 0
	for _, sc := range due {
		if ctx.Err() != nil {
			break
		}
		claimed, err := s.Store.MarkScheduleRunning(ctx, sc.ID, now.Unix())
		if err != nil || !claimed {
			continue
		}
		ran++
		status := "ok"
		errMsg := ""
		// Run scheduled prompts without an artificial deadline; cancellation follows server shutdown ctx.
		_, rerr := s.Runner.Chat(ctx, []ChatMessage{{Role: "user", Content: sc.Prompt}})
		if rerr != nil {
			status = "error"
			errMsg = rerr.Error()
			if len(errMsg) > 400 {
				errMsg = errMsg[:400]
			}
		}
		finNow := s.nowTime()
		next := NextRun(sc, s.TZHours, finNow)
		_ = s.Store.FinishSchedule(ctx, sc.ID, next, status, errMsg, finNow.Unix())
		_ = s.Store.LogPoll(ctx, store.PollEntry{
			Layer:     "schedule",
			Source:    fmt.Sprintf("schedule:%d", sc.ID),
			StartedAt: now.Unix(),
			Status:    status,
			Detail:    map[string]any{"name": sc.Name, "mode": sc.Mode},
			Error:     errMsg,
		})
	}
	return ran, nil
}
