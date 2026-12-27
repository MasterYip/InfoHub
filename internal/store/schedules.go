// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package store

import (
	"context"
	"time"

	"infohub/go/internal/sqlitedb"
)

// Schedule mirrors a row in task_schedules.
type Schedule struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Enabled         bool   `json:"enabled"`
	Mode            string `json:"mode"`
	DailyTime       string `json:"daily_time,omitempty"`
	IntervalMinutes *int64 `json:"interval_minutes,omitempty"`
	Prompt          string `json:"prompt"`
	NextRun         *int64 `json:"next_run,omitempty"`
	LastRun         *int64 `json:"last_run,omitempty"`
	LastStatus      string `json:"last_status,omitempty"`
	LastError       string `json:"last_error,omitempty"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
}

func scanSchedule(r sqlitedb.Row) Schedule {
	sc := Schedule{
		ID:         r.Int("id"),
		Name:       r.Str("name"),
		Enabled:    r.Bool("enabled"),
		Mode:       r.Str("mode"),
		DailyTime:  r.Str("daily_time"),
		Prompt:     r.Str("prompt"),
		LastStatus: r.Str("last_status"),
		LastError:  r.Str("last_error"),
		CreatedAt:  r.Int("created_at"),
		UpdatedAt:  r.Int("updated_at"),
	}
	if !r.IsNull("interval_minutes") {
		v := r.Int("interval_minutes")
		sc.IntervalMinutes = &v
	}
	if !r.IsNull("next_run") {
		v := r.Int("next_run")
		sc.NextRun = &v
	}
	if !r.IsNull("last_run") {
		v := r.Int("last_run")
		sc.LastRun = &v
	}
	return sc
}

// Schedules returns all task_schedules ordered by enabled DESC, name, id.
func (s *Store) Schedules(ctx context.Context) ([]Schedule, error) {
	var out []Schedule
	err := s.db.Read(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q, "SELECT * FROM task_schedules ORDER BY enabled DESC, name, id")
		if err != nil {
			return err
		}
		out = make([]Schedule, 0, len(rows))
		for _, r := range rows {
			out = append(out, scanSchedule(r))
		}
		return nil
	})
	return out, err
}

// ScheduleByID fetches one schedule by primary key.
func (s *Store) ScheduleByID(ctx context.Context, id int64) (Schedule, bool, error) {
	var out Schedule
	var found bool
	err := s.db.Read(ctx, func(q sqlitedb.Querier) error {
		row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT * FROM task_schedules WHERE id=?", id)
		if err != nil || !ok {
			return err
		}
		out = scanSchedule(row)
		found = true
		return nil
	})
	return out, found, err
}

// SaveSchedule inserts (id==0) or updates (id>0) a task_schedules row.
func (s *Store) SaveSchedule(ctx context.Context, data Schedule, nextRun int64, id int64) (Schedule, error) {
	now := time.Now().Unix()
	var interval any
	if data.IntervalMinutes != nil {
		interval = *data.IntervalMinutes
	}
	var out Schedule
	err := s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		targetID := id
		if id > 0 {
			if _, err := q.ExecContext(ctx,
				`UPDATE task_schedules SET name=?, enabled=?, mode=?, daily_time=?, interval_minutes=?,
				 prompt=?, next_run=?, updated_at=? WHERE id=?`,
				data.Name, boolInt(data.Enabled), data.Mode, nullableStr(data.DailyTime), interval,
				data.Prompt, nextRun, now, id); err != nil {
				return err
			}
		} else {
			res, err := q.ExecContext(ctx,
				`INSERT INTO task_schedules(name, enabled, mode, daily_time, interval_minutes, prompt,
				 next_run, last_status, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
				data.Name, boolInt(data.Enabled), data.Mode, nullableStr(data.DailyTime), interval,
				data.Prompt, nextRun, "never", now, now)
			if err != nil {
				return err
			}
			targetID, err = res.LastInsertId()
			if err != nil {
				return err
			}
		}
		row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT * FROM task_schedules WHERE id=?", targetID)
		if err != nil {
			return err
		}
		if ok {
			out = scanSchedule(row)
		}
		return nil
	})
	return out, err
}

// DeleteSchedule deletes a task schedule and reports whether it existed.
func (s *Store) DeleteSchedule(ctx context.Context, id int64) (bool, error) {
	var deleted bool
	err := s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		res, err := q.ExecContext(ctx, "DELETE FROM task_schedules WHERE id=?", id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		deleted = n > 0
		return nil
	})
	return deleted, err
}

// DueSchedules returns up to 8 enabled schedules due at or before now that are not running.
func (s *Store) DueSchedules(ctx context.Context, now int64) ([]Schedule, error) {
	if now <= 0 {
		now = time.Now().Unix()
	}
	var out []Schedule
	err := s.db.Read(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q,
			`SELECT * FROM task_schedules
			 WHERE enabled=1 AND next_run IS NOT NULL AND next_run<=?
			   AND coalesce(last_status,'')!='running'
			 ORDER BY next_run, id LIMIT 8`, now)
		if err != nil {
			return err
		}
		out = make([]Schedule, 0, len(rows))
		for _, r := range rows {
			out = append(out, scanSchedule(r))
		}
		return nil
	})
	return out, err
}

// MarkScheduleRunning atomically transitions an enabled, non-running schedule to running.
func (s *Store) MarkScheduleRunning(ctx context.Context, id, now int64) (bool, error) {
	if now <= 0 {
		now = time.Now().Unix()
	}
	var ok bool
	err := s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		res, err := q.ExecContext(ctx,
			`UPDATE task_schedules SET last_status='running', last_error=NULL, updated_at=?
			 WHERE id=? AND enabled=1 AND coalesce(last_status,'')!='running'`, now, id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		ok = n > 0
		return nil
	})
	return ok, err
}

// FinishSchedule records completion status and schedules next_run.
func (s *Store) FinishSchedule(ctx context.Context, id, nextRun int64, status, errMsg string, now int64) error {
	if now <= 0 {
		now = time.Now().Unix()
	}
	return s.db.WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx,
			`UPDATE task_schedules SET last_run=?, next_run=?, last_status=?, last_error=?, updated_at=?
			 WHERE id=?`, now, nextRun, status, nullableStr(errMsg), now, id)
		return err
	})
}
