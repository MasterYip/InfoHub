// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package organize

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

func (s *Service) Today(ctx context.Context, q TodayQuery) (TodayResult, error) {
	now := time.Now().Unix()
	if q.Now != nil {
		now = *q.Now
	}
	scope := q.Scope
	if scope == "" && s.cfg != nil {
		scope = s.cfg.GetString("apps.today_scope", "mine")
	}
	if scope != "all" {
		scope = "mine"
	}
	mine := scope == "mine"
	days := q.RecentDays
	if !slices.Contains(RecentDays, days) {
		days = 7
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 30
	}
	limit = min(500, limit)
	msgLimit := q.MsgLimit
	if msgLimit < 0 {
		msgLimit = 0
	}
	msgLimit = min(500, msgLimit)
	includeOverdue := true
	if q.IncludeOverdue != nil {
		includeOverdue = *q.IncludeOverdue
	}

	snap, err := s.cache.Get(ctx)
	if err != nil {
		return TodayResult{}, err
	}

	sift := func(units []*UnitRec, hide []string) ([]*UnitRec, map[string]int) {
		counts := map[string]int{}
		off := make(map[string]bool, len(hide))
		for _, h := range hide {
			if h != "" {
				off[h] = true
			}
		}
		shown := make([]*UnitRec, 0, len(units))
		for _, u := range units {
			visible := false
			if u.Kind != "" {
				counts[u.Kind]++
				if !off[u.Kind] {
					visible = true
				}
			}
			for tt := range u.TypeTags {
				if tt == u.Kind {
					continue
				}
				counts[tt]++
				if !off[tt] {
					visible = true
				}
			}
			if visible {
				shown = append(shown, u)
			}
		}
		return shown, counts
	}

	// Lane 1: To do (non-aging by default; optional TodoWindowDays override for D-0887)
	todoKinds := TodoKinds
	if len(q.TodoKinds) > 0 {
		todoKinds = q.TodoKinds
	}
	todoRaw := filterSnapshot(snap, UnitFilter{
		Kinds:  todoKinds,
		Status: "open",
		Mine:   &mine,
		Order:  "due",
		Limit:  -1,
	})
	if q.TodoWindowDays != nil && *q.TodoWindowDays > 0 {
		winSince := now - int64(*q.TodoWindowDays)*86400
		winUntil := now + int64(*q.TodoWindowDays)*86400
		filtered := make([]*UnitRec, 0, len(todoRaw))
		for _, u := range todoRaw {
			d := u.EffectiveDue()
			if (includeOverdue && d != nil && *d < now) ||
				(d != nil && *d >= now && *d <= winUntil) ||
				overlapsWindow(u, &winSince, &now) {
				filtered = append(filtered, u)
			}
		}
		todoRaw = filtered
	}
	todoShown, todoTypes := sift(todoRaw, q.HideTodo)
	todo := TodayTodoLane{Overdue: []UnitView{}, Upcoming: []UnitView{}, Undated: []UnitView{}}
	var undatedRecs []*UnitRec
	for _, u := range todoShown {
		at := u.EffectiveDue()
		switch {
		case at == nil || *at == 0:
			undatedRecs = append(undatedRecs, u)
		case *at < now:
			todo.Overdue = append(todo.Overdue, u.ToView())
		default:
			todo.Upcoming = append(todo.Upcoming, u.ToView())
		}
	}
	slices.SortFunc(undatedRecs, func(a, b *UnitRec) int {
		ta := a.LastActivityAt
		if a.LastEvidenceAt != nil {
			ta = *a.LastEvidenceAt
		} else if ta == 0 {
			ta = a.CreatedAt
		}
		tb := b.LastActivityAt
		if b.LastEvidenceAt != nil {
			tb = *b.LastEvidenceAt
		} else if tb == 0 {
			tb = b.CreatedAt
		}
		if ta != tb {
			return cmpInt64(tb, ta)
		}
		return cmpInt64(b.ID, a.ID)
	})
	for _, u := range undatedRecs {
		todo.Undated = append(todo.Undated, u.ToView())
	}

	// Lane 2: Schedule (open events + non-todo/question deadline/homework units)
	todoKindSet := map[string]bool{}
	for _, k := range todoKinds {
		todoKindSet[k] = true
	}
	events := filterSnapshot(snap, UnitFilter{Kinds: []string{"event"}, Status: "open", Mine: &mine, Order: "due", Limit: -1})
	oblig := filterSnapshot(snap, UnitFilter{Tags: []string{"type:deadline", "type:homework"}, Status: "open", Mine: &mine, Order: "due", Limit: -1})
	seen := map[int64]bool{}
	candidates := make([]*UnitRec, 0, len(events)+len(oblig))
	for _, u := range events {
		seen[u.ID] = true
		candidates = append(candidates, u)
	}
	for _, u := range oblig {
		if !seen[u.ID] && !todoKindSet[u.Kind] && u.Kind != "event" {
			seen[u.ID] = true
			candidates = append(candidates, u)
		}
	}
	sortUnits(candidates, "due")
	if q.ScheduleWindowDays != nil && *q.ScheduleWindowDays > 0 {
		winStart := now - int64(*q.ScheduleWindowDays)*86400
		winEnd := now + int64(*q.ScheduleWindowDays)*86400
		filtered := make([]*UnitRec, 0, len(candidates))
		for _, u := range candidates {
			at := u.EffectiveDue()
			if u.Kind == "event" {
				at = u.StartAt
			}
			if at == nil {
				filtered = append(filtered, u)
				continue
			}
			end := *at
			if u.Kind == "event" {
				if u.EndAt != nil {
					end = *u.EndAt
				} else {
					end = *at + 3600
				}
			}
			if end >= winStart && *at <= winEnd {
				filtered = append(filtered, u)
			}
		}
		candidates = filtered
	}
	schedShown, schedTypes := sift(candidates, q.HideSchedule)
	sched := TodayScheduleLane{Now: []UnitView{}, Upcoming: []UnitView{}, TBD: []UnitView{}, Past: []UnitView{}}
	for _, u := range schedShown {
		at := u.EffectiveDue()
		if u.Kind == "event" {
			at = u.StartAt
		}
		if at == nil || *at == 0 {
			sched.TBD = append(sched.TBD, u.ToView())
			continue
		}
		end := *at
		if u.Kind == "event" {
			if u.EndAt != nil {
				end = *u.EndAt
			} else {
				end = *at + 3600
			}
		}
		switch {
		case *at <= now && now <= end:
			sched.Now = append(sched.Now, u.ToView())
		case end < now:
			sched.Past = append(sched.Past, u.ToView())
		default:
			sched.Upcoming = append(sched.Upcoming, u.ToView())
		}
	}
	slices.Reverse(sched.Past)

	// Lane 3: Recent (paged after pre-filter type counts)
	var since *int64
	var until *int64
	if days > 0 {
		s := now - int64(days)*86400
		u := now
		since = &s
		until = &u
	}
	recentRaw := filterSnapshot(snap, UnitFilter{
		Kinds:  RecentKinds,
		Status: "open",
		Since:  since,
		Until:  until,
		Mine:   &mine,
		Order:  "activity",
		Limit:  -1,
	})
	dedupRecent := make([]*UnitRec, 0, len(recentRaw))
	for _, u := range recentRaw {
		if !seen[u.ID] {
			dedupRecent = append(dedupRecent, u)
		}
	}
	recentShown, recentTypes := sift(dedupRecent, q.HideRecent)
	off := max(0, q.Offset)
	paged := sliceUnits(recentShown, off, limit)
	recentViews := make([]UnitView, len(paged))
	for i, u := range paged {
		recentViews[i] = u.ToView()
	}

	msgs := filterUnsorted(snap, mine, since)
	msgTotal := len(msgs)
	if msgLimit < len(msgs) {
		msgs = msgs[:msgLimit]
	}

	return TodayResult{
		Todo:     todo,
		Schedule: sched,
		Types:    TodayTypes{Todo: todoTypes, Schedule: schedTypes, Recent: recentTypes},
		Recent: TodayRecentLane{
			Days:          days,
			Units:         recentViews,
			UnitsTotal:    len(recentShown),
			HasMore:       off+len(recentViews) < len(recentShown),
			Messages:      msgs,
			MessagesTotal: msgTotal,
		},
		Scope: scope,
		AsOf:  snap.BuiltAt,
		Now:   now,
	}, nil
}

// UnsortedMessages returns flagged P0/P1 messages not yet attached to any unit from *Snapshot.
func (s *Service) UnsortedMessages(ctx context.Context, mine bool, since *int64) ([]UnsortedMessage, error) {
	snap, err := s.cache.Get(ctx)
	if err != nil {
		return nil, err
	}
	return filterUnsorted(snap, mine, since), nil
}

func filterUnsorted(snap *Snapshot, mine bool, since *int64) []UnsortedMessage {
	out := make([]UnsortedMessage, 0, min(len(snap.UnsortedMsgs), 64))
	for _, m := range snap.UnsortedMsgs {
		if since != nil && *since > 0 && m.SentAt < *since {
			continue
		}
		if mine && m.MentionsMe == 0 && m.IsGroup != 0 && !snap.VIPs[store.OverrideKey{Source: m.Source, Value: m.Sender}] {
			continue
		}
		out = append(out, m)
	}
	return out
}

func loadUnsortedMsgsTx(ctx context.Context, q sqlitedb.Querier) ([]UnsortedMessage, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT m.id, m.source, m.account, m.channel, m.channel_name, m.sender, m.sender_name,
		       m.sent_at, m.kind, m.text, m.link, m.flags, m.mentions_me, m.priority, m.rule, m.is_group
		FROM messages m
		WHERE m.priority IN ('P0','P1') AND m.done=0 AND m.from_me=0
		  AND NOT EXISTS(SELECT 1 FROM unit_messages um WHERE um.message_id=m.id)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UnsortedMessage
	for rows.Next() {
		var (
			msg                                UnsortedMessage
			acct, ch, chName, snd, sndName     sql.NullString
			kind, text, link, flags, pri, rule sql.NullString
			sentAt, mentionsMe, isGroup        sql.NullInt64
		)
		if err := rows.Scan(
			&msg.ID, &msg.Source, &acct, &ch, &chName, &snd, &sndName,
			&sentAt, &kind, &text, &link, &flags, &mentionsMe, &pri, &rule, &isGroup,
		); err != nil {
			return nil, err
		}
		kStr := kind.String
		tStr := text.String
		mm := mentionsMe.Int64 != 0
		if IsTrivial(kStr, tStr) || (!mm && !IsActionable(tStr, flags.String)) {
			continue
		}
		msg.Account = acct.String
		msg.Channel = ch.String
		msg.ChannelName = chName.String
		msg.Sender = snd.String
		msg.SenderName = sndName.String
		msg.SentAt = sentAt.Int64
		msg.Kind = kStr
		msg.Text = tStr
		msg.Link = nullStrPtr(link)
		msg.MentionsMe = boolToInt(mm)
		msg.Priority = pri.String
		msg.Rule = nullStrPtr(rule)
		msg.IsGroup = int(isGroup.Int64)
		out = append(out, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b UnsortedMessage) int {
		if a.SentAt != b.SentAt {
			return cmpInt64(b.SentAt, a.SentAt)
		}
		return cmpInt64(b.ID, a.ID)
	})
	return out, nil
}
