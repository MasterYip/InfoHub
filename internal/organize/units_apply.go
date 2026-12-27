// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package organize

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"infohub/go/internal/sqlitedb"
)

func MarkForMeTx(ctx context.Context, q sqlitedb.Querier, uid int64, meNames []string) (bool, error) {
	row, ok, err := sqlitedb.QueryOne(ctx, q, `
		SELECT max(m.mentions_me) AS mm, max(m.from_me) AS fm, max(m.is_group=0) AS dm
		FROM unit_messages um JOIN messages m ON m.id=um.message_id
		WHERE um.unit_id=?`, uid)
	if err != nil {
		return false, err
	}
	hit := ok && (row.Int("mm") != 0 || row.Int("fm") != 0 || row.Int("dm") != 0)
	if !hit {
		_, hasObl, err := sqlitedb.QueryOne(ctx, q,
			"SELECT 1 FROM unit_tags WHERE unit_id=? AND tag IN ('type:homework','type:deadline') LIMIT 1", uid)
		if err != nil {
			return false, err
		}
		hit = hasObl
	}
	if !hit {
		names := cleanMeNames(meNames)
		if len(names) > 0 {
			args := make([]any, 0, len(names)+1)
			args = append(args, uid)
			for _, n := range names {
				args = append(args, n)
			}
			_, hasPerson, err := sqlitedb.QueryOne(ctx, q,
				"SELECT 1 FROM unit_tags WHERE unit_id=? AND tag LIKE 'person:%' AND substr(tag, 8) IN ("+sqlitedb.Marks(len(names))+") LIMIT 1",
				args...)
			if err != nil {
				return false, err
			}
			hit = hasPerson
		}
	}
	if hit {
		if _, err := q.ExecContext(ctx, "UPDATE units SET for_me=1 WHERE id=?", uid); err != nil {
			return false, err
		}
	}
	return hit, nil
}

// ApplyResult applies an AI or external-agent organizer output in a single transaction.
func (s *Service) ApplyResult(ctx context.Context, res ApplyInput, opts ApplyOptions) (ApplyStats, error) {
	var stats ApplyStats
	err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		var err error
		stats, err = applyResultTx(ctx, q, res, opts)
		return err
	})
	return stats, err
}

func applyResultTx(ctx context.Context, q sqlitedb.Querier, res ApplyInput, opts ApplyOptions) (ApplyStats, error) {
	var stats ApplyStats
	loc := opts.Location
	if loc == nil {
		loc = time.UTC
	}
	origin := opts.Origin
	if origin == "" {
		origin = "ai"
	}
	refs := map[string]int64{}
	now := time.Now().Unix()

	for i, u := range res.Units {
		title := strings.TrimSpace(u.Title)
		if r := []rune(title); len(r) > 200 {
			title = string(r[:200])
		}
		if title == "" {
			continue
		}
		kind := u.Kind
		if !IsValidKind(kind) {
			kind = "topic"
		}
		var due, start *int64
		if u.Due != nil {
			due = ISOToEpoch(*u.Due, loc)
		}
		if u.Start != nil {
			start = ISOToEpoch(*u.Start, loc)
		}
		status := ""
		if u.Status == "open" || u.Status == "done" {
			status = u.Status
		}
		var uid int64
		updatedExisting := false
		if u.ExistingID != nil && *u.ExistingID > 0 {
			_, exists, err := sqlitedb.QueryOne(ctx, q, "SELECT 1 FROM units WHERE id=?", *u.ExistingID)
			if err != nil {
				return stats, err
			}
			if exists {
				uid = *u.ExistingID
				updatedExisting = true
				sets := []string{"title=?"}
				args := []any{title}
				if u.Summary != nil && *u.Summary != "" {
					sets = append(sets, "summary=?")
					args = append(args, *u.Summary)
				}
				if status != "" {
					sets = append(sets, "status=?")
					args = append(args, status)
				}
				if due != nil {
					sets = append(sets, "due_at=?")
					args = append(args, *due)
				}
				if start != nil {
					sets = append(sets, "start_at=?")
					args = append(args, *start)
				}
				sets = append(sets, "updated_at=?")
				args = append(args, now, uid)
				if _, err := q.ExecContext(ctx, "UPDATE units SET "+strings.Join(sets, ", ")+" WHERE id=?", args...); err != nil {
					return stats, err
				}
				stats.Updated++
			}
		}
		if !updatedExisting {
			refKey := u.Ref
			if refKey == "" {
				refKey = strconv.Itoa(i)
			}
			var err error
			uid, err = UpsertUnitTx(ctx, q, UpsertUnitInput{
				Key:     fmt.Sprintf("%s:%s", opts.JobKey, refKey),
				Kind:    kind,
				Title:   title,
				Summary: u.Summary,
				Status:  status,
				DueAt:   due,
				StartAt: start,
				Origin:  origin,
				ForMe:   u.ForMe,
			})
			if err != nil {
				return stats, err
			}
			stats.Created++
		}
		ref := u.Ref
		if ref == "" {
			ref = strconv.FormatInt(uid, 10)
		}
		refs[ref] = uid

		tags := make([]string, 0, 1+len(opts.BaseTags)+len(u.Tags)+len(u.People))
		tags = append(tags, "type:"+kind)
		tags = append(tags, opts.BaseTags...)
		tags = append(tags, u.Tags...)
		for _, p := range u.People {
			if strings.TrimSpace(p) != "" {
				tags = append(tags, "person:"+p)
			}
		}
		if err := AddTagsTx(ctx, q, uid, tags); err != nil {
			return stats, err
		}
		mids := u.MessageIDs
		if opts.AllowedMessageIDs != nil {
			filtered := make([]int64, 0, len(mids))
			for _, m := range mids {
				if opts.AllowedMessageIDs[m] {
					filtered = append(filtered, m)
				}
			}
			mids = filtered
		}
		if err := AttachTx(ctx, q, uid, mids); err != nil {
			return stats, err
		}
		if _, err := MarkForMeTx(ctx, q, uid, opts.MeNames); err != nil {
			return stats, err
		}
	}

	for _, u := range res.Units {
		uid, ok := refs[u.Ref]
		if !ok {
			continue
		}
		var pid int64
		if u.Parent != nil && *u.Parent != "" {
			p := *u.Parent
			if strings.HasPrefix(p, "unit:") {
				if cand, err := strconv.ParseInt(p[5:], 10, 64); err == nil {
					_, exists, err := sqlitedb.QueryOne(ctx, q, "SELECT 1 FROM units WHERE id=?", cand)
					if err != nil {
						return stats, err
					}
					if exists {
						pid = cand
					}
				}
			} else if refID, found := refs[p]; found {
				pid = refID
			}
		}
		if pid == 0 && opts.DefaultParent != nil {
			pid = *opts.DefaultParent
		}
		if pid > 0 {
			linked, err := LinkTx(ctx, q, pid, uid, "part_of")
			if err != nil {
				return stats, err
			}
			if linked {
				stats.Linked++
			}
		}
	}

	for _, cid := range res.CloseUnits {
		if cid <= 0 {
			continue
		}
		r, err := q.ExecContext(ctx,
			"UPDATE units SET status='done', updated_at=? WHERE id=? AND status='open'", now, cid)
		if err != nil {
			return stats, err
		}
		n, _ := r.RowsAffected()
		stats.Closed += int(n)
	}
	return stats, nil
}

// RescanMentions recomputes messages.mentions_me for configured names and @-all tokens.
func (s *Service) RescanMentions(ctx context.Context, names []string, reset bool) (int64, error) {
	var changed int64
	err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		if reset {
			if _, err := q.ExecContext(ctx, "UPDATE messages SET mentions_me=0"); err != nil {
				return err
			}
		}
		for _, n := range cleanMeNames(names) {
			res, err := q.ExecContext(ctx,
				`UPDATE messages SET mentions_me=1 WHERE mentions_me=0 AND text LIKE ? ESCAPE '\'`,
				"%@"+escapeLike(n)+"%")
			if err != nil {
				return err
			}
			c, _ := res.RowsAffected()
			changed += c
		}
		for _, tok := range AllMentions {
			res, err := q.ExecContext(ctx,
				`UPDATE messages SET mentions_me=1 WHERE mentions_me=0 AND text LIKE ? ESCAPE '\'`,
				"%"+escapeLike(tok)+"%")
			if err != nil {
				return err
			}
			c, _ := res.RowsAffected()
			changed += c
		}
		return nil
	})
	return changed, err
}

// RecomputeForMe authoritatively recomputes units.for_me (manual pins in overrides still win).
func (s *Service) RecomputeForMe(ctx context.Context, names []string) (int64, error) {
	var total int64
	cleaned := cleanMeNames(names)
	err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		sqlText := `UPDATE units SET for_me = CASE WHEN (
			id IN (SELECT um.unit_id FROM unit_messages um JOIN messages m ON m.id=um.message_id
			       WHERE m.mentions_me=1 OR m.from_me=1 OR m.is_group=0)
			OR id IN (SELECT unit_id FROM unit_tags WHERE tag IN ('type:homework','type:deadline'))`
		var args []any
		if len(cleaned) > 0 {
			sqlText += " OR id IN (SELECT unit_id FROM unit_tags WHERE tag LIKE 'person:%' AND substr(tag, 8) IN (" + sqlitedb.Marks(len(cleaned)) + "))"
			for _, n := range cleaned {
				args = append(args, n)
			}
		}
		sqlText += ") THEN 1 ELSE 0 END"
		if _, err := q.ExecContext(ctx, sqlText, args...); err != nil {
			return err
		}
		row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT count(*) AS n FROM units WHERE for_me=1")
		if err != nil {
			return err
		}
		if ok {
			total = row.Int("n")
		}
		return nil
	})
	return total, err
}

// ApplyMeNames rescans message mentions and recomputes unit for_me flags.
func (s *Service) ApplyMeNames(ctx context.Context, names []string) (map[string]int64, error) {
	mentions, err := s.RescanMentions(ctx, names, true)
	if err != nil {
		return nil, err
	}
	forMe, err := s.RecomputeForMe(ctx, names)
	if err != nil {
		return nil, err
	}
	return map[string]int64{"mentions": mentions, "for_me": forMe}, nil
}
