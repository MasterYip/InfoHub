// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package organize

import (
	"context"
	"database/sql"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

func (s *Service) Live(ctx context.Context, limit int) (LiveResult, error) {
	if limit <= 0 {
		limit = 40
	}
	limit = min(200, limit)
	res := LiveResult{Segments: []LiveSegment{}, Now: time.Now().Unix()}
	err := s.st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		sRows, err := sqlitedb.Query(ctx, q, `
			SELECT id, source, account, channel, channel_name, n, start_at, end_at
			FROM segments WHERE closed=0 AND policy='watch'
			ORDER BY end_at DESC LIMIT ?`, limit)
		if err != nil {
			return err
		}
		if len(sRows) == 0 {
			return nil
		}
		segIDs := make([]int64, 0, len(sRows))
		byID := make(map[int64]int, len(sRows))
		res.Segments = make([]LiveSegment, 0, len(sRows))
		for _, r := range sRows {
			id := r.Int("id")
			byID[id] = len(res.Segments)
			segIDs = append(segIDs, id)
			res.Segments = append(res.Segments, LiveSegment{
				ID:          id,
				Source:      r.Str("source"),
				Account:     r.Str("account"),
				Channel:     r.Str("channel"),
				ChannelName: r.Str("channel_name"),
				N:           r.Int("n"),
				StartAt:     r.Int("start_at"),
				EndAt:       r.Int("end_at"),
				Messages:    []LiveMessage{},
			})
		}
		mRows, err := sqlitedb.Query(ctx, q, `
			SELECT segment_id, id, sender_name, sent_at, text, kind FROM (
				SELECT segment_id, id, sender_name, sent_at, text, kind,
				       ROW_NUMBER() OVER (PARTITION BY segment_id ORDER BY sent_at DESC, id DESC) AS rn
				FROM messages
				WHERE segment_id IN (`+sqlitedb.Marks(len(segIDs))+`)
				  AND kind NOT IN ('sticker','system')
			) WHERE rn <= 12
			ORDER BY segment_id, sent_at ASC, id ASC`, sqlitedb.Args(segIDs)...)
		if err != nil {
			return err
		}
		for _, r := range mRows {
			idx, ok := byID[r.Int("segment_id")]
			if !ok {
				continue
			}
			res.Segments[idx].Messages = append(res.Segments[idx].Messages, LiveMessage{
				ID:         r.Int("id"),
				SenderName: r.Str("sender_name"),
				SentAt:     r.Int("sent_at"),
				Text:       r.Str("text"),
				Kind:       r.Str("kind"),
			})
		}
		return nil
	})
	return res, err
}

// Summary aggregates message lanes and top-30 chat highlights/units without N+1 queries.
func (s *Service) Summary(ctx context.Context, hours float64, query string, opts SummaryOptions) (SummaryResult, error) {
	now := time.Now().Unix()
	var since int64
	if hours > 0 {
		since = now - int64(hours*3600)
	}
	res := SummaryResult{
		Hours:    hours,
		NeedsYou: []SummaryMessage{},
		Digest:   []SummaryChannel{},
		Counts:   []SummarySourceCount{},
		Ignored:  []SummaryIgnoredCount{},
		Now:      now,
	}
	needle := strings.TrimSpace(query)

	err := s.st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		nRows, err := sqlitedb.Query(ctx, q, `
			SELECT id, source, account, channel, channel_name, sender, sender_name, sent_at, kind, text, link, priority, rule
			FROM messages WHERE sent_at>=? AND priority IN ('P0','P1') AND done=0
			ORDER BY priority, sent_at DESC LIMIT 200`, since)
		if err != nil {
			return err
		}
		for _, r := range nRows {
			var link, rule *string
			if !r.IsNull("link") {
				v := r.Str("link")
				link = &v
			}
			if !r.IsNull("rule") {
				v := r.Str("rule")
				rule = &v
			}
			res.NeedsYou = append(res.NeedsYou, SummaryMessage{
				ID:          r.Int("id"),
				Source:      r.Str("source"),
				Account:     r.Str("account"),
				Channel:     r.Str("channel"),
				ChannelName: r.Str("channel_name"),
				Sender:      r.Str("sender"),
				SenderName:  r.Str("sender_name"),
				SentAt:      r.Int("sent_at"),
				Kind:        r.Str("kind"),
				Text:        r.Str("text"),
				Link:        link,
				Priority:    r.Str("priority"),
				Rule:        rule,
			})
		}

		dWhere := []string{"sent_at>=?", "policy IN ('watch','digest','store')"}
		dArgs := []any{since}
		if opts.Source != "" {
			dWhere = append(dWhere, "source=?")
			dArgs = append(dArgs, opts.Source)
		}
		if opts.Policy != "" {
			dWhere = append(dWhere, "policy=?")
			dArgs = append(dArgs, opts.Policy)
		}
		if opts.IsGroup != nil {
			dWhere = append(dWhere, "is_group=?")
			dArgs = append(dArgs, boolToInt(*opts.IsGroup))
		}
		having := ""
		if needle != "" {
			pat := "%" + escapeLike(needle) + "%"
			having = ` HAVING sum(CASE WHEN text LIKE ? ESCAPE '\' OR channel_name LIKE ? ESCAPE '\' OR sender_name LIKE ? ESCAPE '\' THEN 1 ELSE 0 END) > 0`
			dArgs = append(dArgs, pat, pat, pat)
		}
		dRows, err := sqlitedb.Query(ctx, q, `
			SELECT source, account, channel, max(channel_name) AS channel_name, max(is_group) AS is_group,
			       max(policy) AS policy, count(*) AS n, max(sent_at) AS last_at,
			       sum(priority IN ('P0','P1','P2')) AS important
			FROM messages WHERE `+strings.Join(dWhere, " AND ")+`
			GROUP BY source, account, channel`+having+`
			ORDER BY (max(policy)='watch') DESC, important DESC, n DESC LIMIT 60`, dArgs...)
		if err != nil {
			return err
		}
		type chanKey struct{ src, acct, ch string }
		topIdx := map[chanKey]int{}
		var clauses []string
		var topArgs []any
		larkRefreshable := s.cfg != nil && s.cfg.GetBool("sources.lark.enabled", false)
		for _, r := range dRows {
			idx := len(res.Digest)
			src := r.Str("source")
			ch := SummaryChannel{
				Source:      src,
				Account:     r.Str("account"),
				Channel:     r.Str("channel"),
				ChannelName: r.Str("channel_name"),
				IsGroup:     int(r.Int("is_group")),
				Policy:      r.Str("policy"),
				N:           int(r.Int("n")),
				LastAt:      r.Int("last_at"),
				Important:   int(r.Int("important")),
				CanRefresh:  src == "lark" && larkRefreshable,
			}
			res.Digest = append(res.Digest, ch)
			if idx < 30 {
				topIdx[chanKey{ch.Source, ch.Account, ch.Channel}] = idx
				clauses = append(clauses, "(source=? AND account=? AND channel=?)")
				topArgs = append(topArgs, ch.Source, ch.Account, ch.Channel)
			}
		}

		// Batch highlights & units for top 30 channels in 2 queries instead of 60.
		if len(clauses) > 0 {
			orExpr := "(" + strings.Join(clauses, " OR ") + ")"
			hArgs := append([]any{since}, topArgs...)
			hRows, err := sqlitedb.Query(ctx, q, `
				SELECT source, account, channel, id, sender_name, sent_at, text, priority FROM (
					SELECT source, account, channel, id, sender_name, sent_at, text, priority,
					       ROW_NUMBER() OVER (PARTITION BY source, account, channel ORDER BY priority, sent_at DESC, id DESC) AS rn
					FROM messages
					WHERE sent_at>=? AND kind NOT IN ('sticker','system') AND `+orExpr+`
				) WHERE rn <= 4 ORDER BY source, account, channel, rn`, hArgs...)
			if err != nil {
				return err
			}
			for _, r := range hRows {
				k := chanKey{r.Str("source"), r.Str("account"), r.Str("channel")}
				if idx, ok := topIdx[k]; ok {
					res.Digest[idx].Highlights = append(res.Digest[idx].Highlights, SummaryHighlight{
						ID:         r.Int("id"),
						SenderName: r.Str("sender_name"),
						SentAt:     r.Int("sent_at"),
						Text:       r.Str("text"),
						Priority:   r.Str("priority"),
					})
				}
			}

			uArgs := append([]any{since}, topArgs...)
			mOrExpr := strings.ReplaceAll(orExpr, "source=", "m.source=")
			mOrExpr = strings.ReplaceAll(mOrExpr, "account=", "m.account=")
			mOrExpr = strings.ReplaceAll(mOrExpr, "channel=", "m.channel=")
			uRows, err := sqlitedb.Query(ctx, q, `
				SELECT DISTINCT m.source, m.account, m.channel, u.id, u.kind, u.title, u.status, u.last_activity_at
				FROM messages m
				JOIN unit_messages um ON um.message_id = m.id
				JOIN units u ON u.id = um.unit_id
				WHERE m.sent_at>=? AND u.kind NOT IN ('digest') AND `+mOrExpr+`
				ORDER BY u.last_activity_at DESC, u.id DESC`, uArgs...)
			if err != nil {
				return err
			}
			for _, r := range uRows {
				k := chanKey{r.Str("source"), r.Str("account"), r.Str("channel")}
				if idx, ok := topIdx[k]; ok && len(res.Digest[idx].Units) < 6 {
					res.Digest[idx].Units = append(res.Digest[idx].Units, SummaryUnit{
						ID:     r.Int("id"),
						Kind:   r.Str("kind"),
						Title:  r.Str("title"),
						Status: r.Str("status"),
					})
				}
			}
		}

		cRows, err := sqlitedb.Query(ctx, q, `
			SELECT source || CASE WHEN account!='' THEN ':'||account ELSE '' END AS source,
			       count(*) AS messages, count(DISTINCT channel) AS chats, sum(priority IN ('P0','P1')) AS needs_you
			FROM messages WHERE sent_at>=? GROUP BY 1`, since)
		if err != nil {
			return err
		}
		for _, r := range cRows {
			res.Counts = append(res.Counts, SummarySourceCount{
				Source:   r.Str("source"),
				Messages: int(r.Int("messages")),
				Chats:    int(r.Int("chats")),
				NeedsYou: int(r.Int("needs_you")),
			})
		}

		iRows, err := sqlitedb.Query(ctx, q, `
			SELECT source || CASE WHEN account!='' THEN ':'||account ELSE '' END AS source, count(*) AS chats
			FROM channels WHERE policy='ignore' GROUP BY 1`)
		if err != nil {
			return err
		}
		for _, r := range iRows {
			res.Ignored = append(res.Ignored, SummaryIgnoredCount{
				Source: r.Str("source"),
				Chats:  int(r.Int("chats")),
			})
		}
		return nil
	})
	return res, err
}

// Search searches units (in memory), messages (FTS5 trigram >=3 runes, LIKE otherwise),
// people, channels (batched counts), and tags (in memory).
func (s *Service) Search(ctx context.Context, text string, opts SearchOptions) (SearchResult, error) {
	text = strings.TrimSpace(text)
	limit := opts.Limit
	if limit <= 0 {
		limit = 60
	}
	limit = min(500, limit)
	res := SearchResult{
		Q:        text,
		Units:    []UnitView{},
		Messages: []SearchMessage{},
		People:   []SearchPerson{},
		Channels: []SearchChannel{},
		Tags:     []TagCount{},
	}
	units, err := s.Query(ctx, UnitFilter{Q: text, Limit: limit})
	if err != nil {
		return res, err
	}
	res.Units = units

	snap, err := s.cache.Get(ctx)
	if err != nil {
		return res, err
	}
	low := strings.ToLower(text)
	tagCounts := map[string]int{}
	for _, u := range snap.All {
		if u.Status == "dropped" {
			continue
		}
		for _, t := range u.Tags {
			if low == "" || strings.Contains(strings.ToLower(t), low) {
				tagCounts[t]++
			}
		}
	}
	for t, n := range tagCounts {
		res.Tags = append(res.Tags, TagCount{Tag: t, N: n})
	}
	sort.Slice(res.Tags, func(i, j int) bool {
		if res.Tags[i].N != res.Tags[j].N {
			return res.Tags[i].N > res.Tags[j].N
		}
		return res.Tags[i].Tag < res.Tags[j].Tag
	})
	if len(res.Tags) > limit {
		res.Tags = res.Tags[:limit]
	}

	err = s.st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		var mRows []sqlitedb.Row
		var err error
		if utf8.RuneCountInString(text) >= 3 {
			phrase := `"` + strings.ReplaceAll(text, `"`, `""`) + `"`
			mRows, err = sqlitedb.Query(ctx, q, `
				SELECT m.id, m.source, m.account, m.channel_name, m.sender_name, m.sent_at, m.text, m.priority, m.link
				FROM messages_fts f JOIN messages m ON m.id=f.rowid
				WHERE messages_fts MATCH ? ORDER BY m.sent_at DESC LIMIT ?`, phrase, limit)
		} else {
			pat := "%" + escapeLike(text) + "%"
			mRows, err = sqlitedb.Query(ctx, q, `
				SELECT id, source, account, channel_name, sender_name, sent_at, text, priority, link
				FROM messages WHERE text LIKE ? ESCAPE '\' OR channel_name LIKE ? ESCAPE '\'
				ORDER BY sent_at DESC LIMIT ?`, pat, pat, limit)
		}
		if err != nil {
			return err
		}
		for _, r := range mRows {
			var link *string
			if !r.IsNull("link") {
				v := r.Str("link")
				link = &v
			}
			res.Messages = append(res.Messages, SearchMessage{
				ID:          r.Int("id"),
				Source:      r.Str("source"),
				Account:     r.Str("account"),
				ChannelName: r.Str("channel_name"),
				SenderName:  r.Str("sender_name"),
				SentAt:      r.Int("sent_at"),
				Text:        r.Str("text"),
				Priority:    r.Str("priority"),
				Link:        link,
			})
		}

		pat := "%" + escapeLike(text) + "%"
		pRows, err := sqlitedb.Query(ctx, q, `
			SELECT source, sender, max(sender_name) AS sender_name, count(*) AS n, max(sent_at) AS last_at
			FROM messages WHERE sender IS NOT NULL AND sender_name LIKE ? ESCAPE '\'
			GROUP BY source, sender ORDER BY n DESC LIMIT ?`, pat, limit)
		if err != nil {
			return err
		}
		for _, r := range pRows {
			res.People = append(res.People, SearchPerson{
				Source:     r.Str("source"),
				Sender:     r.Str("sender"),
				SenderName: r.Str("sender_name"),
				N:          int(r.Int("n")),
				LastAt:     r.Int("last_at"),
			})
		}

		// Batched channel counts (zero correlated subqueries).
		chRows, err := sqlitedb.Query(ctx, q, `
			SELECT c.source, c.account, c.channel, c.channel_name, c.policy, c.is_group,
			       coalesce(mc.n, 0) AS n
			FROM channels c
			LEFT JOIN (
				SELECT source, account, channel, count(*) AS n
				FROM messages GROUP BY source, account, channel
			) mc ON mc.source=c.source AND mc.account=c.account AND mc.channel=c.channel
			WHERE c.channel_name LIKE ? ESCAPE '\'
			ORDER BY n DESC LIMIT ?`, pat, limit)
		if err != nil {
			return err
		}
		for _, r := range chRows {
			res.Channels = append(res.Channels, SearchChannel{
				Source:      r.Str("source"),
				Account:     r.Str("account"),
				Channel:     r.Str("channel"),
				ChannelName: r.Str("channel_name"),
				Policy:      r.Str("policy"),
				IsGroup:     int(r.Int("is_group")),
				N:           int(r.Int("n")),
			})
		}
		return nil
	})
	return res, err
}

// People lists top senders plus VIP and watcher overrides with zero correlated subqueries.
func (s *Service) People(ctx context.Context, needle string, limit int) (PeopleResult, error) {
	if limit <= 0 {
		limit = 40
	}
	limit = max(1, min(200, limit))
	needle = strings.TrimSpace(needle)
	res := PeopleResult{People: []PersonRow{}, VIPs: []VIPRow{}, Watchers: []WatcherRow{}}

	err := s.st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		ovRows, err := sqlitedb.Query(ctx, q,
			"SELECT kind, source, value, label FROM overrides WHERE kind IN ('vip','watch_person','watch')")
		if err != nil {
			return err
		}
		vipSet := map[store.OverrideKey]bool{}
		watchSet := map[store.OverrideKey]bool{}
		var vipClauses []string
		var vipArgs []any
		for _, r := range ovRows {
			k := store.OverrideKey{Source: r.Str("source"), Value: r.Str("value")}
			switch r.Str("kind") {
			case "vip":
				vipSet[k] = true
				res.VIPs = append(res.VIPs, VIPRow{Source: k.Source, Sender: k.Value, Label: r.Str("label")})
				vipClauses = append(vipClauses, "(source=? AND sender=?)")
				vipArgs = append(vipArgs, k.Source, k.Value)
			case "watch_person":
				watchSet[k] = true
				res.Watchers = append(res.Watchers, WatcherRow{Source: k.Source, Sender: k.Value, Label: r.Str("label")})
			case "watch":
				watchSet[k] = true
			}
		}

		where := "WHERE sender IS NOT NULL AND sender_name IS NOT NULL"
		var args []any
		if needle != "" {
			where += ` AND sender_name LIKE ? ESCAPE '\'`
			args = append(args, "%"+escapeLike(needle)+"%")
		}
		args = append(args, limit)
		pRows, err := sqlitedb.Query(ctx, q, `
			SELECT source, sender, max(sender_name) AS sender_name, count(*) AS n
			FROM messages `+where+` GROUP BY source, sender ORDER BY n DESC LIMIT ?`, args...)
		if err != nil {
			return err
		}
		for _, r := range pRows {
			src, snd, name := r.Str("source"), r.Str("sender"), r.Str("sender_name")
			res.People = append(res.People, PersonRow{
				Source:     src,
				Sender:     snd,
				SenderName: name,
				N:          int(r.Int("n")),
				VIP:        vipSet[store.OverrideKey{Source: src, Value: snd}],
				Watch:      watchSet[store.OverrideKey{Source: src, Value: snd}] || watchSet[store.OverrideKey{Source: src, Value: name}],
			})
		}

		// Batch resolve VIP sender names in a single query.
		if len(vipClauses) > 0 {
			nameMap := map[store.OverrideKey]string{}
			vr, err := sqlitedb.Query(ctx, q, `
				SELECT source, sender, max(sender_name) AS sender_name
				FROM messages WHERE `+strings.Join(vipClauses, " OR ")+` GROUP BY source, sender`, vipArgs...)
			if err != nil {
				return err
			}
			for _, r := range vr {
				nameMap[store.OverrideKey{Source: r.Str("source"), Value: r.Str("sender")}] = r.Str("sender_name")
			}
			for i := range res.VIPs {
				res.VIPs[i].SenderName = nameMap[store.OverrideKey{Source: res.VIPs[i].Source, Value: res.VIPs[i].Sender}]
			}
		}
		return nil
	})
	return res, err
}

// Channels returns up to 400 chats ordered by recent and total message counts with zero correlated subqueries.
func (s *Service) Channels(ctx context.Context, days float64) ([]ChannelRow, error) {
	since := int64(0)
	if days > 0 {
		since = time.Now().Unix() - int64(days*86400)
	}
	var out []ChannelRow
	err := s.st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		rows, err := q.QueryContext(ctx, `
			SELECT c.source, c.account, c.channel, c.channel_name, c.is_group, c.policy,
			       c.unread, c.muted, c.chat_mode, c.last_at,
			       coalesce(mc.recent, 0) AS recent, coalesce(mc.total, 0) AS total
			FROM channels c
			LEFT JOIN (
				SELECT source, account, channel,
				       sum(CASE WHEN sent_at>=? THEN 1 ELSE 0 END) AS recent,
				       count(*) AS total
				FROM messages GROUP BY source, account, channel
			) mc ON mc.source=c.source AND mc.account=c.account AND mc.channel=c.channel
			ORDER BY recent DESC, total DESC LIMIT 400`, since)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				row                         ChannelRow
				unread, muted, lastAt       sql.NullInt64
				chatMode, acct, chName, pol sql.NullString
			)
			if err := rows.Scan(
				&row.Source, &acct, &row.Channel, &chName, &row.IsGroup, &pol,
				&unread, &muted, &chatMode, &lastAt, &row.Recent, &row.Total,
			); err != nil {
				return err
			}
			row.Account = acct.String
			row.ChannelName = chName.String
			row.Policy = pol.String
			row.Unread = nullIntPtr(unread)
			row.Muted = nullIntPtr(muted)
			row.ChatMode = nullStrPtr(chatMode)
			row.LastAt = nullIntPtr(lastAt)
			out = append(out, row)
		}
		return rows.Err()
	})
	if out == nil {
		out = []ChannelRow{}
	}
	return out, err
}
