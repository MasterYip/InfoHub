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

// CreateUnitInput specifies fields for creating a new unit via CreateUnit.
type CreateUnitInput struct {
	Key           *string
	Kind          string
	Title         string
	Summary       *string
	Status        string
	Priority      *string
	DueAt         *int64
	StartAt       *int64
	EndAt         *int64
	Origin        string
	Confidence    *float64
	ActivityAt    *int64
	ForMe         bool
	Tags          []string
	ParentID      *int64
	FromMessageID *int64
}

// UnitPatch holds optional fields for UpdateUnit.
type UnitPatch struct {
	Title      *string
	Summary    *string
	Kind       *string
	Status     *string
	Priority   *string // non-nil pointer to "" clears priority to NULL
	DueAt      *int64
	ClearDue   bool
	StartAt    *int64
	ClearStart bool
	EndAt      *int64
	ClearEnd   bool
	ForMe      *bool
	ClearForMe bool // true returns unit to automatic for_me detection
	AddTags    []string
	RemoveTags []string
	ParentID   *int64
}

// UpsertUnitInput specifies fields for upserting a unit by optional key.
type UpsertUnitInput struct {
	Key        string
	Kind       string
	Title      string
	Summary    *string
	Status     string
	Priority   *string
	DueAt      *int64
	StartAt    *int64
	EndAt      *int64
	Origin     string
	Confidence *float64
	ActivityAt int64
	ForMe      bool
}

// UpsertUnitTx inserts or updates a unit inside an existing write transaction.
func UpsertUnitTx(ctx context.Context, q sqlitedb.Querier, in UpsertUnitInput) (int64, error) {
	now := time.Now().Unix()
	act := in.ActivityAt
	if act == 0 {
		act = now
	}
	kind := in.Kind
	if !IsValidKind(kind) {
		kind = "note"
	}
	origin := in.Origin
	if origin == "" {
		origin = "rule"
	}
	var keyVal any
	if in.Key != "" {
		keyVal = in.Key
		row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT id FROM units WHERE key=?", in.Key)
		if err != nil {
			return 0, err
		}
		if ok {
			uid := row.Int("id")
			_, err = q.ExecContext(ctx, `
				UPDATE units SET
				  title=coalesce(?, title),
				  summary=coalesce(?, summary),
				  status=coalesce(?, status),
				  priority=coalesce(?, priority),
				  due_at=coalesce(?, due_at),
				  start_at=coalesce(?, start_at),
				  end_at=coalesce(?, end_at),
				  for_me=max(coalesce(for_me, 0), ?),
				  updated_at=?,
				  last_activity_at=max(coalesce(last_activity_at, 0), ?)
				WHERE id=?`,
				nullableString(in.Title), nullableStrPtr(in.Summary), nullableString(in.Status),
				nullableStrPtr(in.Priority), nullableIntPtr(in.DueAt), nullableIntPtr(in.StartAt),
				nullableIntPtr(in.EndAt), boolToInt(in.ForMe), now, act, uid)
			return uid, err
		}
	}
	status := in.Status
	if status == "" {
		status = "open"
	}
	res, err := q.ExecContext(ctx, `
		INSERT INTO units(key, kind, title, summary, status, priority, due_at, start_at, end_at,
		                  origin, confidence, created_at, updated_at, last_activity_at, for_me)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		keyVal, kind, in.Title, nullableStrPtr(in.Summary), status, nullableStrPtr(in.Priority),
		nullableIntPtr(in.DueAt), nullableIntPtr(in.StartAt), nullableIntPtr(in.EndAt),
		origin, nullableFloatPtr(in.Confidence), now, now, act, boolToInt(in.ForMe))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// CreateUnit creates a unit (optionally initialized from a source message) and links tags/parent.
func (s *Service) CreateUnit(ctx context.Context, in CreateUnitInput) (int64, error) {
	var uid int64
	meNames := s.meNames()
	err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		var srcMsgChannel, srcMsgSender string
		var hasSrcMsg bool
		if in.FromMessageID != nil {
			row, ok, err := sqlitedb.QueryOne(ctx, q,
				"SELECT id, text, channel_name, sender_name FROM messages WHERE id=?", *in.FromMessageID)
			if err != nil {
				return err
			}
			if !ok {
				return ErrNotFound
			}
			hasSrcMsg = true
			srcMsgChannel = row.Str("channel_name")
			srcMsgSender = row.Str("sender_name")
			if strings.TrimSpace(in.Title) == "" {
				runes := []rune(row.Str("text"))
				if len(runes) > 120 {
					runes = runes[:120]
				}
				in.Title = string(runes)
			}
			if in.Kind == "" {
				in.Kind = "todo"
			}
		}
		title := strings.TrimSpace(in.Title)
		if title == "" {
			return fmt.Errorf("%w: title required", ErrInvalid)
		}
		if r := []rune(title); len(r) > 200 {
			title = string(r[:200])
		}
		kind := in.Kind
		if !IsValidKind(kind) {
			kind = "note"
		}
		origin := in.Origin
		if origin != "user" && origin != "agent" && origin != "rule" && origin != "ai" && origin != "sync" {
			origin = "user"
		}
		var act int64
		if in.ActivityAt != nil {
			act = *in.ActivityAt
		}
		var key string
		if in.Key != nil {
			key = *in.Key
		}
		var err error
		uid, err = UpsertUnitTx(ctx, q, UpsertUnitInput{
			Key:        key,
			Kind:       kind,
			Title:      title,
			Summary:    in.Summary,
			Status:     in.Status,
			Priority:   in.Priority,
			DueAt:      in.DueAt,
			StartAt:    in.StartAt,
			EndAt:      in.EndAt,
			Origin:     origin,
			Confidence: in.Confidence,
			ActivityAt: act,
			ForMe:      in.ForMe,
		})
		if err != nil {
			return err
		}
		tags := append([]string{"type:" + kind}, in.Tags...)
		if hasSrcMsg {
			if srcMsgChannel != "" {
				tags = append(tags, "channel:"+srcMsgChannel)
			}
			if srcMsgSender != "" {
				tags = append(tags, "person:"+srcMsgSender)
			}
			if err := AttachTx(ctx, q, uid, []int64{*in.FromMessageID}); err != nil {
				return err
			}
			if _, err := MarkForMeTx(ctx, q, uid, meNames); err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, "UPDATE units SET polished=0 WHERE id=?", uid); err != nil {
				return err
			}
		}
		if err := AddTagsTx(ctx, q, uid, tags); err != nil {
			return err
		}
		if in.ParentID != nil && *in.ParentID > 0 {
			if _, err := LinkTx(ctx, q, *in.ParentID, uid, "part_of"); err != nil {
				return err
			}
		}
		return nil
	})
	return uid, err
}

// UpdateUnit validates and applies field updates, type reclassification, tag edits,
// for_me pinning, and cycle-checked parent linking inside one transaction.
func (s *Service) UpdateUnit(ctx context.Context, uid int64, patch UnitPatch) error {
	beforeGen := s.st.WriteGen()
	var (
		mutated      bool
		scalarOnly   = true
		trimmedTitle string
		updatedAt    int64
	)
	err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		row, ok, err := sqlitedb.QueryOne(ctx, q, "SELECT id, start_at, end_at FROM units WHERE id=?", uid)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
		curStart := row.Int("start_at")
		hasStart := !row.IsNull("start_at")
		curEnd := row.Int("end_at")
		hasEnd := !row.IsNull("end_at")

		sets := []string{}
		args := []any{}
		if patch.Title != nil {
			t := strings.TrimSpace(*patch.Title)
			if t == "" {
				return fmt.Errorf("%w: title cannot be empty", ErrInvalid)
			}
			trimmedTitle = t
			sets = append(sets, "title=?")
			args = append(args, t)
		}
		if patch.Summary != nil {
			sets = append(sets, "summary=?")
			args = append(args, *patch.Summary)
		}
		if patch.Status != nil {
			switch *patch.Status {
			case "open", "done", "dropped":
			default:
				return fmt.Errorf("%w: invalid status %q", ErrInvalid, *patch.Status)
			}
			sets = append(sets, "status=?")
			args = append(args, *patch.Status)
		}
		if patch.Priority != nil {
			switch *patch.Priority {
			case "":
				sets = append(sets, "priority=NULL")
			case "P0", "P1", "P2", "P3":
				sets = append(sets, "priority=?")
				args = append(args, *patch.Priority)
			default:
				return fmt.Errorf("%w: invalid priority %q", ErrInvalid, *patch.Priority)
			}
		}
		if patch.ClearDue {
			sets = append(sets, "due_at=NULL")
		} else if patch.DueAt != nil {
			if err := validateEpoch(*patch.DueAt); err != nil {
				return err
			}
			sets = append(sets, "due_at=?")
			args = append(args, *patch.DueAt)
		}
		if patch.ClearStart {
			sets = append(sets, "start_at=NULL")
			hasStart = false
		} else if patch.StartAt != nil {
			if err := validateEpoch(*patch.StartAt); err != nil {
				return err
			}
			sets = append(sets, "start_at=?")
			args = append(args, *patch.StartAt)
			curStart = *patch.StartAt
			hasStart = true
		}
		if patch.ClearEnd {
			sets = append(sets, "end_at=NULL")
			hasEnd = false
		} else if patch.EndAt != nil {
			if err := validateEpoch(*patch.EndAt); err != nil {
				return err
			}
			sets = append(sets, "end_at=?")
			args = append(args, *patch.EndAt)
			curEnd = *patch.EndAt
			hasEnd = true
		}
		if (patch.ClearStart || patch.StartAt != nil || patch.ClearEnd || patch.EndAt != nil) &&
			hasStart && hasEnd && curEnd < curStart {
			return fmt.Errorf("%w: end must be on or after start", ErrInvalid)
		}

		// type:<kind> inside AddTags reclassifies kind instead of adding a duplicate literal tag.
		kind := ""
		if patch.Kind != nil {
			kind = *patch.Kind
		}
		filteredAdd := make([]string, 0, len(patch.AddTags))
		for _, t := range patch.AddTags {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(t)), "type:") {
				_, val, _ := strings.Cut(t, ":")
				cand := strings.ToLower(strings.TrimSpace(val))
				if kind == "" && IsValidKind(cand) {
					kind = cand
				}
				continue
			}
			filteredAdd = append(filteredAdd, t)
		}
		if kind != "" {
			scalarOnly = false
			if !IsValidKind(kind) {
				return fmt.Errorf("%w: invalid kind %q", ErrInvalid, kind)
			}
			sets = append(sets, "kind=?")
			args = append(args, kind)
			if _, err := q.ExecContext(ctx, "DELETE FROM unit_tags WHERE unit_id=? AND tag LIKE 'type:%'", uid); err != nil {
				return err
			}
			if err := AddTagsTx(ctx, q, uid, []string{"type:" + kind}); err != nil {
				return err
			}
		}

		if len(sets) > 0 {
			updatedAt = time.Now().Unix()
			sets = append(sets, "updated_at=?")
			args = append(args, updatedAt, uid)
			if _, err := q.ExecContext(ctx,
				"UPDATE units SET "+strings.Join(sets, ", ")+" WHERE id=?", args...); err != nil {
				return err
			}
			mutated = true
		}
		if patch.ClearForMe {
			scalarOnly = false
			mutated = true
			if err := SetForMeTx(ctx, q, uid, nil); err != nil {
				return err
			}
		} else if patch.ForMe != nil {
			scalarOnly = false
			mutated = true
			if err := SetForMeTx(ctx, q, uid, patch.ForMe); err != nil {
				return err
			}
		}
		if len(filteredAdd) > 0 {
			scalarOnly = false
			mutated = true
			if err := AddTagsTx(ctx, q, uid, filteredAdd); err != nil {
				return err
			}
		}
		if len(patch.RemoveTags) > 0 {
			scalarOnly = false
			mutated = true
			if err := RemoveTagsTx(ctx, q, uid, patch.RemoveTags); err != nil {
				return err
			}
		}
		if patch.ParentID != nil && *patch.ParentID > 0 {
			scalarOnly = false
			mutated = true
			ok, err := LinkTx(ctx, q, *patch.ParentID, uid, "part_of")
			if err != nil {
				return err
			}
			if !ok {
				return ErrCycle
			}
		}
		return nil
	})
	if err != nil || !mutated {
		return err
	}
	if !scalarOnly {
		s.cache.Invalidate()
		return nil
	}
	afterGen := s.st.WriteGen()
	s.cache.PatchUnitScalar(ctx, uid, beforeGen, afterGen, func(u *UnitRec) {
		if patch.Title != nil {
			u.Title = trimmedTitle
			u.TitleLower = strings.ToLower(trimmedTitle)
		}
		if patch.Summary != nil {
			sv := *patch.Summary
			u.Summary = &sv
			u.SummaryLower = strings.ToLower(sv)
		}
		if patch.Status != nil {
			u.Status = *patch.Status
		}
		if patch.Priority != nil {
			if *patch.Priority == "" {
				u.Priority = nil
			} else {
				pv := *patch.Priority
				u.Priority = &pv
			}
		}
		if patch.ClearDue {
			u.DueAt = nil
		} else if patch.DueAt != nil {
			dv := *patch.DueAt
			u.DueAt = &dv
		}
		if patch.ClearStart {
			u.StartAt = nil
		} else if patch.StartAt != nil {
			sv := *patch.StartAt
			u.StartAt = &sv
		}
		if patch.ClearEnd {
			u.EndAt = nil
		} else if patch.EndAt != nil {
			ev := *patch.EndAt
			u.EndAt = &ev
		}
		u.UpdatedAt = updatedAt
	})
	return nil
}

// AddTagsTx normalizes and inserts tags for uid inside an active transaction.
func AddTagsTx(ctx context.Context, q sqlitedb.Querier, uid int64, tags []string) error {
	if len(tags) == 0 {
		return nil
	}
	for _, raw := range tags {
		t := NormTag(raw)
		if t == "" {
			continue
		}
		if _, err := q.ExecContext(ctx, "INSERT OR IGNORE INTO unit_tags(unit_id, tag) VALUES(?, ?)", uid, t); err != nil {
			return err
		}
	}
	return nil
}

// RemoveTagsTx normalizes and removes tags from uid inside an active transaction.
func RemoveTagsTx(ctx context.Context, q sqlitedb.Querier, uid int64, tags []string) error {
	if len(tags) == 0 {
		return nil
	}
	for _, raw := range tags {
		t := NormTag(raw)
		if t == "" {
			continue
		}
		if _, err := q.ExecContext(ctx, "DELETE FROM unit_tags WHERE unit_id=? AND tag=?", uid, t); err != nil {
			return err
		}
	}
	return nil
}

// AddTags normalizes and attaches tags to uid.
func (s *Service) AddTags(ctx context.Context, uid int64, tags []string) error {
	return s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		return AddTagsTx(ctx, q, uid, tags)
	})
}

// RemoveTags normalizes and detaches tags from uid.
func (s *Service) RemoveTags(ctx context.Context, uid int64, tags []string) error {
	return s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		return RemoveTagsTx(ctx, q, uid, tags)
	})
}

// RenameTag renames oldTag to newTag within the same mutable namespace.
// Protected namespaces (type, source, status) and cross-namespace renames are rejected.
func (s *Service) RenameTag(ctx context.Context, oldTag, newTag string) (int64, error) {
	oldNorm := NormTag(oldTag)
	newNorm := NormTag(newTag)
	if oldNorm == "" || newNorm == "" {
		return 0, fmt.Errorf("%w: tag cannot be empty", ErrInvalid)
	}
	oldNS := TagNamespace(oldNorm)
	newNS := TagNamespace(newNorm)
	if oldNS != newNS {
		return 0, fmt.Errorf("%w: cannot rename tag across namespaces (%s -> %s)", ErrInvalid, oldNS, newNS)
	}
	if protectedRenameNS[oldNS] {
		return 0, fmt.Errorf("%w: namespace %q is managed and cannot be renamed", ErrInvalid, oldNS)
	}
	if oldNorm == newNorm {
		return 0, nil
	}
	var changed int64
	err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		if _, err := q.ExecContext(ctx,
			"INSERT OR IGNORE INTO unit_tags(unit_id, tag) SELECT unit_id, ? FROM unit_tags WHERE tag=?",
			newNorm, oldNorm); err != nil {
			return err
		}
		res, err := q.ExecContext(ctx, "DELETE FROM unit_tags WHERE tag=?", oldNorm)
		if err != nil {
			return err
		}
		changed, _ = res.RowsAffected()
		return nil
	})
	return changed, err
}

// AncestorsTx returns all ancestor unit IDs of uid via unit_links.
func AncestorsTx(ctx context.Context, q sqlitedb.Querier, uid int64) (map[int64]bool, error) {
	seen := map[int64]bool{}
	frontier := []int64{uid}
	for len(frontier) > 0 {
		rows, err := sqlitedb.Query(ctx, q,
			"SELECT parent_id FROM unit_links WHERE child_id IN ("+sqlitedb.Marks(len(frontier))+")",
			sqlitedb.Args(frontier)...)
		if err != nil {
			return nil, err
		}
		var next []int64
		for _, r := range rows {
			p := r.Int("parent_id")
			if !seen[p] {
				seen[p] = true
				next = append(next, p)
			}
		}
		frontier = next
	}
	return seen, nil
}

// LinkTx adds parentID -> childID inside a transaction, refusing self-links and cycles.
func LinkTx(ctx context.Context, q sqlitedb.Querier, parentID, childID int64, relation string) (bool, error) {
	if parentID == childID {
		return false, nil
	}
	anc, err := AncestorsTx(ctx, q, parentID)
	if err != nil {
		return false, err
	}
	if anc[childID] {
		return false, nil
	}
	if relation == "" {
		relation = "part_of"
	}
	_, err = q.ExecContext(ctx,
		"INSERT OR IGNORE INTO unit_links(parent_id, child_id, relation) VALUES(?, ?, ?)",
		parentID, childID, relation)
	return err == nil, err
}

// Link adds a cycle-checked parent -> child edge.
func (s *Service) Link(ctx context.Context, parentID, childID int64, relation string) (bool, error) {
	var ok bool
	err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		var err error
		ok, err = LinkTx(ctx, q, parentID, childID, relation)
		return err
	})
	return ok, err
}

// Unlink removes a parent -> child edge (empty relation removes all relations between the pair).
func (s *Service) Unlink(ctx context.Context, parentID, childID int64, relation string) (bool, error) {
	var removed bool
	err := s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		var (
			res interface{ RowsAffected() (int64, error) }
			err error
		)
		if relation == "" {
			res, err = q.ExecContext(ctx, "DELETE FROM unit_links WHERE parent_id=? AND child_id=?", parentID, childID)
		} else {
			res, err = q.ExecContext(ctx, "DELETE FROM unit_links WHERE parent_id=? AND child_id=? AND relation=?", parentID, childID, relation)
		}
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		removed = n > 0
		return nil
	})
	return removed, err
}

// AttachTx attaches message IDs to uid inside an active transaction.
func AttachTx(ctx context.Context, q sqlitedb.Querier, uid int64, messageIDs []int64) error {
	for _, mid := range messageIDs {
		if _, err := q.ExecContext(ctx, "INSERT OR IGNORE INTO unit_messages(unit_id, message_id) VALUES(?, ?)", uid, mid); err != nil {
			return err
		}
	}
	return nil
}

// SetForMeTx pins a unit as for_me (true/false) or clears the pin (nil = automatic).
func SetForMeTx(ctx context.Context, q sqlitedb.Querier, uid int64, val *bool) error {
	key := strconv.FormatInt(uid, 10)
	if _, err := q.ExecContext(ctx, "DELETE FROM overrides WHERE kind='unit_for_me' AND value=?", key); err != nil {
		return err
	}
	if val == nil {
		return nil
	}
	label := "0"
	if *val {
		label = "1"
	}
	_, err := q.ExecContext(ctx,
		"INSERT INTO overrides(kind, source, value, label, created_at) VALUES('unit_for_me', 'unit', ?, ?, ?)",
		key, label, time.Now().Unix())
	return err
}

// SetForMe pins or unpins the for_me override for uid.
func (s *Service) SetForMe(ctx context.Context, uid int64, val *bool) error {
	return s.st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		return SetForMeTx(ctx, q, uid, val)
	})
}

// MarkForMeTx promotes units.for_me=1 when evidence, obligation tags, or person tags match.
func (s *Service) meNames() []string {
	if s.cfg == nil {
		return nil
	}
	return s.cfg.GetStringSlice("me.names")
}

func cleanMeNames(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if t := strings.TrimSpace(n); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func validateEpoch(v int64) error {
	if v < 0 || v > 253402300799 {
		return fmt.Errorf("%w: invalid timestamp", ErrInvalid)
	}
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullableStrPtr(p *string) any {
	if p == nil || *p == "" {
		return nil
	}
	return *p
}

func nullableIntPtr(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableFloatPtr(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}
