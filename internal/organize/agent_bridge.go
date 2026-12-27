// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package organize

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"infohub/go/internal/sqlitedb"
)

// LeasedJob is one segment organizing job returned by LeaseJobs.
type LeasedJob struct {
	JobID int64          `json:"job_id"`
	Input map[string]any `json:"input"`
}

// LeaseResponse matches GET /api/agent/next.
type LeaseResponse struct {
	Instructions string         `json:"instructions"`
	Schema       map[string]any `json:"schema"`
	Jobs         []LeasedJob    `json:"jobs"`
	LeaseUntil   int64          `json:"lease_until"`
	Submit       string         `json:"submit"`
}

// SubmitResult summarizes SubmitResults.
type SubmitResult struct {
	Applied  int      `json:"applied"`
	Rejected int      `json:"rejected"`
	Created  int      `json:"created"`
	Updated  int      `json:"updated"`
	Closed   int      `json:"closed"`
	Errors   []string `json:"errors"`
}

// ReclaimLeases returns expired leased ('exported') jobs back to 'pending'.
func (s *Service) ReclaimLeases(ctx context.Context) (int64, error) {
	now := time.Now().Unix()
	var n int64
	err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		res, err := q.ExecContext(ctx,
			"UPDATE jobs SET status='pending', updated_at=? WHERE status='exported' AND not_before < ?", now, now)
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return n, err
}

// ResetLeases returns all currently exported jobs back to 'pending'.
func (s *Service) ResetLeases(ctx context.Context) (int64, error) {
	var n int64
	err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		res, err := q.ExecContext(ctx,
			"UPDATE jobs SET status='pending', not_before=0 WHERE status='exported'")
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return n, err
}

// LeaseJobs reclaims expired leases and leases up to limit pending segment jobs.
func (s *Service) LeaseJobs(ctx context.Context, limit int) (LeaseResponse, error) {
	if _, err := s.ReclaimLeases(ctx); err != nil {
		return LeaseResponse{}, err
	}
	if limit <= 0 {
		limit = 30
		if s.cfg != nil {
			limit = s.cfg.GetInt("agent.max_jobs", 30)
		}
	}
	leaseMin := 60
	maxMsgs := 150
	if s.cfg != nil {
		leaseMin = s.cfg.GetInt("agent.lease_minutes", 60)
		maxMsgs = s.cfg.GetInt("ai.max_messages_per_call", 150)
	}
	now := time.Now().Unix()
	until := now + int64(leaseMin)*60

	var pending []struct{ id, refID int64 }
	if err := s.st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q,
			"SELECT id, ref_id FROM jobs WHERE kind='segment' AND status='pending' ORDER BY id LIMIT ?", limit)
		if err != nil {
			return err
		}
		for _, r := range rows {
			pending = append(pending, struct{ id, refID int64 }{id: r.Int("id"), refID: r.Int("ref_id")})
		}
		return nil
	}); err != nil {
		return LeaseResponse{}, err
	}

	jobs := make([]LeasedJob, 0, len(pending))
	for _, p := range pending {
		payload, _, _, err := s.BuildPromptInput(ctx, p.refID, maxMsgs)
		if err != nil {
			continue
		}
		msgs, _ := payload["messages"].([]map[string]any)
		if len(msgs) == 0 {
			_ = s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
				_, e := q.ExecContext(ctx, "UPDATE jobs SET status='done', updated_at=? WHERE id=?", now, p.id)
				return e
			})
			continue
		}
		if err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
			_, e := q.ExecContext(ctx, "UPDATE jobs SET status='exported', not_before=?, updated_at=? WHERE id=?", until, now, p.id)
			return e
		}); err != nil {
			return LeaseResponse{}, err
		}
		jobs = append(jobs, LeasedJob{JobID: p.id, Input: payload})
	}
	return LeaseResponse{
		Instructions: SystemPrompt,
		Schema:       UnitSchema,
		Jobs:         jobs,
		LeaseUntil:   until,
		Submit:       `infohub agent submit <file> with {"results": [{"job_id": <id>, "result": <object matching schema>}]}`,
	}, nil
}

type submitRecord struct {
	JobID  int64           `json:"job_id"`
	Result json.RawMessage `json:"result"`
}

func parseSubmitRecords(raw string) ([]submitRecord, int) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, 0
	}
	if strings.HasPrefix(trimmed, "{") {
		var wrapper struct {
			Results []json.RawMessage `json:"results"`
			JobID   *int64            `json:"job_id"`
		}
		if err := json.Unmarshal([]byte(trimmed), &wrapper); err == nil {
			if wrapper.Results != nil {
				return decodeRecordSlice(wrapper.Results)
			}
			if wrapper.JobID != nil {
				return decodeRecordSlice([]json.RawMessage{json.RawMessage(trimmed)})
			}
			return nil, 0
		}
	}
	if strings.HasPrefix(trimmed, "[") {
		var arr []json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &arr); err == nil {
			return decodeRecordSlice(arr)
		}
	}
	lines := strings.Split(trimmed, "\n")
	rawLines := make([]json.RawMessage, 0, len(lines))
	bad := 0
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !json.Valid([]byte(line)) {
			bad++
			continue
		}
		rawLines = append(rawLines, json.RawMessage(line))
	}
	recs, bad2 := decodeRecordSlice(rawLines)
	return recs, bad + bad2
}

func decodeRecordSlice(items []json.RawMessage) ([]submitRecord, int) {
	recs := make([]submitRecord, 0, len(items))
	bad := 0
	for _, it := range items {
		var r submitRecord
		if err := json.Unmarshal(it, &r); err != nil || r.JobID <= 0 || len(r.Result) == 0 {
			bad++
			continue
		}
		recs = append(recs, r)
	}
	return recs, bad
}

// SubmitResults applies external agent organizing results (JSON wrapper, array, single object, or JSONL).
func (s *Service) SubmitResults(ctx context.Context, raw, origin string) (SubmitResult, error) {
	if origin == "" {
		origin = "agent"
	}
	recs, bad := parseSubmitRecords(raw)
	out := SubmitResult{Rejected: bad, Errors: []string{}}
	if bad > 0 {
		out.Errors = append(out.Errors, "malformed record")
	}
	loc := s.location()
	meNames := s.meNames()

	for _, rec := range recs {
		var jobRefID int64
		var jobStatus string
		found := false
		if err := s.st.DB().Read(ctx, func(q sqlitedb.Querier) error {
			row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT ref_id, status FROM jobs WHERE id=?", rec.JobID)
			if err != nil || !ok {
				return err
			}
			jobRefID = row.Int("ref_id")
			jobStatus = row.Str("status")
			found = true
			return nil
		}); err != nil {
			return out, err
		}
		if !found || jobStatus == "done" {
			out.Rejected++
			if len(out.Errors) < 10 {
				out.Errors = append(out.Errors, "unknown or finished job")
			}
			continue
		}
		resText := string(rec.Result)
		// Allow result to be either an object or a JSON-encoded string.
		if strings.HasPrefix(strings.TrimSpace(resText), `"`) {
			var unwrapped string
			if err := json.Unmarshal(rec.Result, &unwrapped); err == nil {
				resText = unwrapped
			}
		}
		parsed, err := ParseAIResult(resText)
		if err != nil {
			out.Rejected++
			if len(out.Errors) < 10 {
				out.Errors = append(out.Errors, truncRunes(err.Error(), 120))
			}
			continue
		}
		_, allowed, seg, err := s.BuildPromptInput(ctx, jobRefID, 1_000_000)
		if err != nil {
			out.Rejected++
			if len(out.Errors) < 10 {
				out.Errors = append(out.Errors, truncRunes(err.Error(), 120))
			}
			continue
		}
		var stats ApplyStats
		now := time.Now().Unix()
		if err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
			dp, err := s.dayParentTx(ctx, q, seg)
			if err != nil {
				return err
			}
			stats, err = applyResultTx(ctx, q, parsed, ApplyOptions{
				Origin:            origin,
				JobKey:            origin + ":seg" + itoa(seg.ID),
				Location:          loc,
				AllowedMessageIDs: allowed,
				DefaultParent:     dp,
				BaseTags:          []string{sourceTag(seg.Source, seg.Account), "channel:" + seg.ChannelName},
				MeNames:           meNames,
			})
			if err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, "UPDATE jobs SET status='done', updated_at=? WHERE id=?", now, rec.JobID); err != nil {
				return err
			}
			_, err = q.ExecContext(ctx, "UPDATE segments SET ai_done=1 WHERE id=?", seg.ID)
			return err
		}); err != nil {
			return out, err
		}
		out.Applied++
		out.Created += stats.Created
		out.Updated += stats.Updated
		out.Closed += stats.Closed
	}
	return out, nil
}

// ExportJobs leases pending jobs and writes them as JSONL to path.
func (s *Service) ExportJobs(ctx context.Context, path string, limit int) (map[string]any, error) {
	data, err := s.LeaseJobs(ctx, limit)
	if err != nil {
		return nil, err
	}
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetEscapeHTML(false)
	for _, j := range data.Jobs {
		if err := enc.Encode(map[string]any{
			"job_id":       j.JobID,
			"instructions": data.Instructions,
			"schema":       data.Schema,
			"input":        j.Input,
		}); err != nil {
			return nil, err
		}
	}
	return map[string]any{
		"exported":    len(data.Jobs),
		"file":        path,
		"lease_until": data.LeaseUntil,
	}, nil
}

// ImportResults reads path and submits its JSON/JSONL records via SubmitResults.
func (s *Service) ImportResults(ctx context.Context, path string) (SubmitResult, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return SubmitResult{}, err
	}
	return s.SubmitResults(ctx, string(b), "agent")
}

func itoa(v int64) string {
	return jsonNumberString(v)
}

func jsonNumberString(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
