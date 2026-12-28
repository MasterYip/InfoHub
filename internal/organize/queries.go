// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package organize

import (
	"context"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"infohub/go/internal/sqlitedb"
)

// BuildUnitFilter parses HTTP query parameters into the shared D-0887 UnitFilter using UTC for date-only bounds.
func BuildUnitFilter(qs map[string]string, now int64) UnitFilter {
	return BuildUnitFilterInLocation(qs, now, time.UTC)
}

// BuildUnitFilterInLocation parses HTTP query parameters into UnitFilter, interpreting naive date bounds in loc.
func BuildUnitFilterInLocation(qs map[string]string, now int64, loc *time.Location) UnitFilter {
	if now <= 0 {
		now = time.Now().Unix()
	}
	if loc == nil {
		loc = time.UTC
	}
	f := UnitFilter{
		Order:       qs["order"],
		Q:           qs["q"],
		Roots:       qs["roots"] == "1",
		Unscheduled: qs["unscheduled"] == "1",
		Limit:       400,
		Now:         now,
	}
	if f.Order == "" {
		f.Order = "activity"
	}
	if raw := qs["tags"]; raw != "" {
		for _, t := range strings.Split(raw, ",") {
			if t = strings.TrimSpace(t); t != "" {
				f.Tags = append(f.Tags, t)
			}
		}
	}
	if raw := qs["kind"]; raw != "" {
		for _, k := range strings.Split(raw, ",") {
			if k = strings.TrimSpace(k); k != "" {
				f.Kinds = append(f.Kinds, k)
			}
		}
	}
	if statuses := splitCSVUnique(qs["statuses"]); len(statuses) > 0 {
		f.Statuses = statuses
		if len(statuses) == 1 {
			f.Status = statuses[0]
		}
	} else if statusVals := splitCSVUnique(qs["status"]); len(statusVals) > 0 {
		if len(statusVals) == 1 {
			f.Status = statusVals[0]
		} else {
			f.Statuses = statusVals
		}
	}
	if raw := qs["days"]; raw != "" {
		if d, err := strconv.ParseFloat(raw, 64); err == nil && d > 0 {
			f.Days = &d
		}
	}
	if raw := qs["due_days"]; raw != "" {
		if d, err := strconv.ParseFloat(raw, 64); err == nil && d > 0 {
			f.DueDays = &d
		}
	}
	if raw := qs["since"]; raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
			f.Since = &v
		}
	}
	if raw := qs["until"]; raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
			f.Until = &v
		}
	}
	if f.Since == nil {
		f.Since = parseDateOrEpoch(qs["activity_since"], loc, false)
	}
	if f.Until == nil {
		f.Until = parseDateOrEpoch(qs["activity_until"], loc, true)
	}
	f.DueAfter = parseDateOrEpoch(qs["due_since"], loc, false)
	f.DueBefore = parseDateOrEpoch(qs["due_until"], loc, true)
	f.IncludeOverdue = parseOptBool(qs["include_overdue"])
	f.IncludeUndated = parseOptBool(qs["include_undated"])
	if raw := qs["mine"]; raw == "1" || strings.EqualFold(raw, "true") {
		t := true
		f.Mine = &t
	}
	if raw := qs["limit"]; raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			f.Limit = max(1, min(1000, n))
		}
	}
	if raw := qs["offset"]; raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			f.Offset = n
		}
	}
	resolveFilterWindows(&f, now)
	return f
}

func splitCSVUnique(raw string) []string {
	if raw == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		v := strings.TrimSpace(part)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func parseDateOrEpoch(raw string, loc *time.Location, endOfDay bool) *int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		return &v
	}
	if loc == nil {
		loc = time.UTC
	}
	if t, err := time.ParseInLocation("2006-01-02", s, loc); err == nil {
		if endOfDay {
			t = time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 0, loc)
		}
		v := t.Unix()
		return &v
	}
	return ISOToEpoch(s, loc)
}

func parseOptBool(raw string) *bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true":
		v := true
		return &v
	case "0", "false":
		v := false
		return &v
	default:
		return nil
	}
}

func resolveFilterWindows(f *UnitFilter, now int64) {
	if f.Days != nil && *f.Days > 0 && f.Since == nil && f.Until == nil {
		s := now - int64(*f.Days*86400)
		u := now
		f.Since = &s
		f.Until = &u
	}
	if f.DueDays != nil && *f.DueDays > 0 && f.DueBefore == nil && f.DueAfter == nil {
		b := now + int64(*f.DueDays*86400)
		f.DueBefore = &b
	}
}

// QueryRows returns all matching immutable UnitRec entries sorted before limit/offset.
func (s *Service) QueryRows(ctx context.Context, f UnitFilter) ([]*UnitRec, *Snapshot, error) {
	snap, err := s.cache.Get(ctx)
	if err != nil {
		return nil, nil, err
	}
	now := f.Now
	if now <= 0 {
		now = time.Now().Unix()
	}
	resolveFilterWindows(&f, now)
	return filterSnapshot(snap, f), snap, nil
}

// Query returns materialized UnitView items matching f (default limit 400, max 1000).
func (s *Service) Query(ctx context.Context, f UnitFilter) ([]UnitView, error) {
	rows, _, err := s.QueryRows(ctx, f)
	if err != nil {
		return nil, err
	}
	paged := sliceUnits(rows, f.Offset, normalizeLimit(f.Limit))
	out := make([]UnitView, len(paged))
	for i, u := range paged {
		out[i] = u.ToView()
	}
	return out, nil
}

// QueryPage returns a paginated slice with exact pre-limit total and has_more flag.
func (s *Service) QueryPage(ctx context.Context, f UnitFilter) (UnitPage, error) {
	now := f.Now
	if now <= 0 {
		now = time.Now().Unix()
	}
	resolveFilterWindows(&f, now)
	rows, snap, err := s.QueryRows(ctx, f)
	if err != nil {
		return UnitPage{}, err
	}
	lim := normalizeLimit(f.Limit)
	off := max(0, f.Offset)
	paged := sliceUnits(rows, off, lim)
	items := make([]UnitView, len(paged))
	for i, u := range paged {
		items[i] = u.ToView()
	}
	hasMore := lim >= 0 && off+len(items) < len(rows)
	return UnitPage{
		Items:   items,
		Total:   len(rows),
		HasMore: hasMore,
		Offset:  off,
		Limit:   lim,
		AsOf:    snap.BuiltAt,
	}, nil
}

func normalizeLimit(limit int) int {
	if limit == 0 {
		return 400
	}
	if limit < 0 {
		return -1
	}
	return min(1000, limit)
}

func sliceUnits(rows []*UnitRec, offset, limit int) []*UnitRec {
	if offset < 0 {
		offset = 0
	}
	if offset >= len(rows) {
		return nil
	}
	rows = rows[offset:]
	if limit >= 0 && limit < len(rows) {
		rows = rows[:limit]
	}
	return rows
}

func filterSnapshot(snap *Snapshot, f UnitFilter) []*UnitRec {
	groups := map[string][]string{}
	for _, raw := range f.Tags {
		if norm := NormTag(raw); norm != "" {
			ns := TagNamespace(norm)
			groups[ns] = append(groups[ns], norm)
		}
	}
	sourceTags := groups["source"]
	delete(groups, "source")
	var sourceValues []string
	for _, st := range sourceTags {
		sourceValues = append(sourceValues, strings.TrimPrefix(st, "source:"))
	}

	var kindFilter map[string]bool
	if len(f.Kinds) > 0 {
		kindFilter = make(map[string]bool, len(f.Kinds))
		for _, k := range f.Kinds {
			kindFilter[k] = true
		}
	}

	var statusFilter map[string]bool
	excludeDropped := false
	switch {
	case len(f.Statuses) > 0:
		if !slices.Contains(f.Statuses, "all") {
			statusFilter = make(map[string]bool, len(f.Statuses))
			for _, st := range f.Statuses {
				if st = strings.TrimSpace(st); st != "" {
					statusFilter[st] = true
				}
			}
			if len(statusFilter) == 0 {
				statusFilter = nil
				excludeDropped = true
			}
		}
	case f.Status == "all":
	case f.Status != "":
		statusFilter = map[string]bool{f.Status: true}
	default:
		excludeDropped = true
	}

	terms := strings.Fields(strings.ToLower(f.Q))
	requireMine := f.Mine != nil && *f.Mine
	now := f.Now
	if now <= 0 {
		now = time.Now().Unix()
	}

	matched := make([]*UnitRec, 0, min(len(snap.All), 128))
	for _, u := range snap.All {
		if excludeDropped && u.Status == "dropped" {
			continue
		}
		if statusFilter != nil && !statusFilter[u.Status] {
			continue
		}
		if kindFilter != nil && !kindFilter[u.Kind] {
			continue
		}
		if requireMine && !u.ForMe {
			continue
		}
		if f.Unscheduled && u.StartAt != nil {
			continue
		}
		d := u.EffectiveDue()
		hasDue := d != nil && *d != 0
		isOverdue := hasDue && *d < now && u.Status == "open"
		if f.IncludeOverdue != nil && !*f.IncludeOverdue && isOverdue {
			continue
		}
		if f.IncludeUndated != nil && !*f.IncludeUndated && !hasDue {
			continue
		}
		rescueOverdue := f.IncludeOverdue != nil && *f.IncludeOverdue && isOverdue
		if f.DueBefore != nil && !rescueOverdue {
			if !hasDue || *d > *f.DueBefore {
				continue
			}
		}
		if f.DueAfter != nil && !rescueOverdue {
			if !hasDue || *d < *f.DueAfter {
				continue
			}
		}
		if len(sourceValues) > 0 && !matchesAnySource(u, sourceValues) {
			continue
		}
		if len(groups) > 0 && !matchesTagGroups(u, groups) {
			continue
		}
		if len(terms) > 0 && !matchesKeywords(u, terms) {
			continue
		}
		if (f.Since != nil || f.Until != nil) && !overlapsWindow(u, f.Since, f.Until) {
			continue
		}
		matched = append(matched, u)
	}

	if f.Roots && len(matched) > 0 {
		matched = topLevelMatches(snap, matched)
	}
	if f.Order != "" && f.Order != "activity" {
		sortUnits(matched, f.Order)
	}
	return matched
}

func matchesAnySource(u *UnitRec, want []string) bool {
	if len(u.AllSourceSet) == 0 {
		return false
	}
	for _, w := range want {
		if u.AllSourceSet[w] {
			return true
		}
	}
	return false
}

func matchesTagGroups(u *UnitRec, groups map[string][]string) bool {
	for ns, wants := range groups {
		have := u.TagNS[ns]
		if len(have) == 0 {
			return false
		}
		found := false
		for _, w := range wants {
			if slices.Contains(have, w) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func matchesKeywords(u *UnitRec, terms []string) bool {
	for _, t := range terms {
		if !strings.Contains(u.TitleLower, t) && !strings.Contains(u.SummaryLower, t) {
			return false
		}
	}
	return true
}

func overlapsWindow(u *UnitRec, since, until *int64) bool {
	start := u.CreatedAt
	if u.FirstActivityAt != nil {
		start = *u.FirstActivityAt
	}
	end := start
	if u.LastEvidenceAt != nil {
		end = *u.LastEvidenceAt
	}
	if since != nil && end < *since {
		return false
	}
	if until != nil && start > *until {
		return false
	}
	return true
}

// topLevelMatches keeps matches with no matching ancestor, crossing non-matching bridges.
func topLevelMatches(snap *Snapshot, rows []*UnitRec) []*UnitRec {
	desc := make(map[int64]bool, len(rows))
	stack := make([]int64, 0, len(rows))
	for _, r := range rows {
		stack = append(stack, snap.Children[r.ID]...)
	}
	for len(stack) > 0 {
		cid := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if desc[cid] {
			continue
		}
		desc[cid] = true
		stack = append(stack, snap.Children[cid]...)
	}
	out := make([]*UnitRec, 0, len(rows))
	for _, r := range rows {
		if !desc[r.ID] {
			out = append(out, r)
		}
	}
	return out
}

func sortUnits(rows []*UnitRec, order string) {
	slices.SortFunc(rows, func(a, b *UnitRec) int {
		switch order {
		case "oldest":
			if cmp := cmpInt64(a.EffectiveActivity(), b.EffectiveActivity()); cmp != 0 {
				return cmp
			}
			return cmpInt64(a.ID, b.ID)
		case "due":
			ad, bd := a.EffectiveDue(), b.EffectiveDue()
			if (ad == nil) != (bd == nil) {
				if ad == nil {
					return 1
				}
				return -1
			}
			if ad != nil && *ad != *bd {
				return cmpInt64(*ad, *bd)
			}
			return cmpInt64(b.ID, a.ID)
		case "created":
			if cmp := cmpInt64(b.CreatedAt, a.CreatedAt); cmp != 0 {
				return cmp
			}
			return cmpInt64(b.ID, a.ID)
		case "title":
			if c := strings.Compare(a.TitleLower, b.TitleLower); c != 0 {
				return c
			}
			return cmpInt64(a.ID, b.ID)
		case "messages":
			return cmpMetricDesc(a.NMessages, b.NMessages, a, b)
		case "children":
			return cmpMetricDesc(a.NChildren, b.NChildren, a, b)
		case "descendants":
			return cmpMetricDesc(a.NDescendants, b.NDescendants, a, b)
		default:
			if cmp := cmpInt64(b.EffectiveActivity(), a.EffectiveActivity()); cmp != 0 {
				return cmp
			}
			return cmpInt64(b.ID, a.ID)
		}
	})
}

func cmpMetricDesc(am, bm int, a, b *UnitRec) int {
	if am != bm {
		if am > bm {
			return -1
		}
		return 1
	}
	if cmp := cmpInt64(b.EffectiveActivity(), a.EffectiveActivity()); cmp != 0 {
		return cmp
	}
	return cmpInt64(b.ID, a.ID)
}

func cmpInt64(a, b int64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// GetUnit returns one unit with parents, recursively expanded children, and direct messages.
func (s *Service) GetUnit(ctx context.Context, uid int64, depth int, withMessages bool) (*UnitDetail, error) {
	snap, err := s.cache.Get(ctx)
	if err != nil {
		return nil, err
	}
	u, ok := snap.Units[uid]
	if !ok {
		return nil, nil
	}
	detail := buildUnitDetail(snap, u, max(1, depth))
	if withMessages {
		if err := s.st.DB().Read(ctx, func(q sqlitedb.Querier) error {
			rows, err := sqlitedb.Query(ctx, q, `
				SELECT m.id, m.source, m.account, m.channel_name, m.sender_name, m.sent_at, m.text, m.link
				FROM unit_messages um JOIN messages m ON m.id=um.message_id
				WHERE um.unit_id=? ORDER BY m.sent_at ASC LIMIT 200`, uid)
			if err != nil {
				return err
			}
			msgs := make([]UnitMessage, 0, len(rows))
			for _, r := range rows {
				var link *string
				if !r.IsNull("link") {
					v := r.Str("link")
					link = &v
				}
				msgs = append(msgs, UnitMessage{
					ID:          r.Int("id"),
					Source:      r.Str("source"),
					Account:     r.Str("account"),
					ChannelName: r.Str("channel_name"),
					SenderName:  r.Str("sender_name"),
					SentAt:      r.Int("sent_at"),
					Text:        r.Str("text"),
					Link:        link,
				})
			}
			detail.Messages = msgs
			return nil
		}); err != nil {
			return nil, err
		}
		if err := s.st.DB().Read(ctx, func(q sqlitedb.Querier) error {
			row, ok, err := sqlitedb.QueryOne(ctx, q,
				"SELECT id, message_id, status, thread_id, result, error, updated_at FROM agent_tasks WHERE unit_id=? AND status!='deleted' ORDER BY id DESC LIMIT 1", uid)
			if err != nil || !ok {
				return err
			}
			detail.AgentTask = &AgentTaskMeta{
				ID:        row.Int("id"),
				UnitID:    uid,
				MessageID: row.Int("message_id"),
				Status:    row.Str("status"),
				ThreadID:  row.Str("thread_id"),
				Result:    row.Str("result"),
				Error:     row.Str("error"),
				UpdatedAt: row.Int("updated_at"),
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return detail, nil
}

func buildUnitDetail(snap *Snapshot, u *UnitRec, depth int) *UnitDetail {
	d := &UnitDetail{
		UnitView: u.ToView(),
		Parents:  []UnitParent{},
		Children: []any{},
	}
	for _, p := range snap.Parents[u.ID] {
		if pu, ok := snap.Units[p.ParentID]; ok {
			d.Parents = append(d.Parents, UnitParent{
				ID:       pu.ID,
				Kind:     pu.Kind,
				Title:    pu.Title,
				Relation: p.Relation,
			})
		}
	}
	kids := make([]*UnitRec, 0, len(snap.Children[u.ID]))
	for _, cid := range snap.Children[u.ID] {
		if cu, ok := snap.Units[cid]; ok {
			kids = append(kids, cu)
		}
	}
	slices.SortFunc(kids, func(a, b *UnitRec) int {
		ka := a.EffectiveActivity()
		if a.DueAt != nil {
			ka = *a.DueAt
		} else if a.StartAt != nil {
			ka = *a.StartAt
		}
		kb := b.EffectiveActivity()
		if b.DueAt != nil {
			kb = *b.DueAt
		} else if b.StartAt != nil {
			kb = *b.StartAt
		}
		return cmpInt64(ka, kb)
	})
	for _, k := range kids {
		if depth > 1 {
			d.Children = append(d.Children, buildUnitDetail(snap, k, depth-1))
		} else {
			d.Children = append(d.Children, k.ToView())
		}
	}
	return d
}

// TagCounts counts unit tags over matching units in memory. If filter is nil,
// all units (optionally narrowed by days) are counted. Default limit is 300.
func (s *Service) TagCounts(ctx context.Context, days *float64, prefix string, filter *UnitFilter, limit int) ([]TagCount, error) {
	snap, err := s.cache.Get(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	if filter != nil && filter.Now > 0 {
		now = filter.Now
	}
	var pool []*UnitRec
	if filter != nil {
		f := *filter
		if days != nil && *days > 0 && f.Days == nil && f.Since == nil && f.Until == nil {
			f.Days = days
		}
		resolveFilterWindows(&f, now)
		pool = filterSnapshot(snap, f)
	} else if days != nil && *days > 0 {
		since := now - int64(*days*86400)
		until := now
		pool = make([]*UnitRec, 0, len(snap.All))
		for _, u := range snap.All {
			if overlapsWindow(u, &since, &until) {
				pool = append(pool, u)
			}
		}
	} else {
		pool = snap.All
	}
	counts := map[string]int{}
	for _, u := range pool {
		for _, t := range u.Tags {
			if prefix != "" && !strings.HasPrefix(t, prefix) {
				continue
			}
			counts[t]++
		}
	}
	out := make([]TagCount, 0, len(counts))
	for tag, n := range counts {
		out = append(out, TagCount{Tag: tag, N: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return out[i].Tag < out[j].Tag
	})
	if limit <= 0 {
		limit = 300
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Graph builds a strict matching graph or optional 1-hop context graph from *Snapshot.
func (s *Service) Graph(ctx context.Context, f UnitFilter, withContext bool) (GraphResult, error) {
	now := f.Now
	if now <= 0 {
		now = time.Now().Unix()
	}
	resolveFilterWindows(&f, now)
	rows, snap, err := s.QueryRows(ctx, f)
	if err != nil {
		return GraphResult{}, err
	}
	lim := normalizeLimit(f.Limit)
	seed := sliceUnits(rows, f.Offset, lim)

	nodes := make([]GraphNode, 0, len(seed))
	nodeSet := make(map[int64]bool, len(seed))
	for _, u := range seed {
		nodes = append(nodes, toGraphNode(u, true))
		nodeSet[u.ID] = true
	}

	contextCount := 0
	if withContext && len(seed) > 0 {
		ctxCandidates := map[int64]*UnitRec{}
		for _, u := range seed {
			for _, p := range snap.Parents[u.ID] {
				if !nodeSet[p.ParentID] {
					if pu, ok := snap.Units[p.ParentID]; ok && pu.Status != "dropped" {
						ctxCandidates[pu.ID] = pu
					}
				}
			}
			for _, cid := range snap.Children[u.ID] {
				if !nodeSet[cid] {
					if cu, ok := snap.Units[cid]; ok && cu.Status != "dropped" {
						ctxCandidates[cu.ID] = cu
					}
				}
			}
		}
		ctxList := make([]*UnitRec, 0, len(ctxCandidates))
		for _, cu := range ctxCandidates {
			ctxList = append(ctxList, cu)
		}
		sortUnits(ctxList, "activity")
		maxCtx := lim
		if maxCtx > 0 && len(ctxList) > maxCtx {
			ctxList = ctxList[:maxCtx]
		}
		for _, cu := range ctxList {
			nodes = append(nodes, toGraphNode(cu, false))
			nodeSet[cu.ID] = true
			contextCount++
		}
	}

	edges := make([]GraphEdge, 0)
	for _, e := range snap.Edges {
		if nodeSet[e.Source] && nodeSet[e.Target] {
			edges = append(edges, e)
		}
	}
	return GraphResult{
		Nodes:        nodes,
		Edges:        edges,
		MatchedCount: len(seed),
		ContextCount: contextCount,
		TotalMatched: len(rows),
		Now:          now,
	}, nil
}

func toGraphNode(u *UnitRec, seed bool) GraphNode {
	var src *string
	if len(u.AllSources) > 0 {
		v := u.AllSources[0]
		src = &v
	}
	return GraphNode{
		ID:              u.ID,
		Kind:            u.Kind,
		Title:           u.Title,
		Status:          u.Status,
		ForMe:           boolToInt(u.ForMe),
		DueAt:           u.DueAt,
		FirstActivityAt: u.FirstActivityAt,
		LastEvidenceAt:  u.LastEvidenceAt,
		At:              u.EffectiveActivity(),
		NMessages:       u.NMessages,
		NDirectMessages: u.DirectMessages,
		NChildren:       u.NChildren,
		NDescendants:    u.NDescendants,
		Tags:            cloneStrSlice(u.NonSourceTags),
		Source:          src,
		Seed:            seed,
	}
}

// Today builds the three-lane home view purely from *Snapshot plus one SQL query for unsorted messages.
