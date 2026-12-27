// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package organize

import (
	"context"
	"database/sql"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

const dataVersionCheckInterval = 2 * time.Second

// ParentLink records an incoming parent edge on a UnitRec.
type ParentLink struct {
	ParentID int64
	Relation string
}

// UnitRec is an immutable in-memory Layer-2 unit record inside a Snapshot.
type UnitRec struct {
	ID              int64
	Key             *string
	Kind            string
	Title           string
	TitleLower      string
	Summary         *string
	SummaryLower    string
	Status          string
	Priority        *string
	DueAt           *int64
	StartAt         *int64
	EndAt           *int64
	Origin          string
	Confidence      *float64
	CreatedAt       int64
	UpdatedAt       int64
	LastActivityAt  int64
	RemindedAt      *int64
	Polished        int
	ForMeAuto       bool
	ForMePinned     *bool
	ForMe           bool
	Tags            []string        // sorted full tags
	NonSourceTags   []string        // sorted tags without source:*
	TypeTags        map[string]bool // suffixes of type:* tags (plus Kind via HasType)
	TagNS           map[string][]string
	OwnSources      []string // unit's own source:* values (without "source:")
	AllSources      []string // own + direct evidence + descendant sources (sorted, unique)
	AllSourceSet    map[string]bool
	DirectMessages  int
	NMessages       int
	NChildren       int
	NDescendants    int
	FirstActivityAt *int64
	LastEvidenceAt  *int64
	OpenLink        *string
	OpenChannel     *string
	Ark             *ArkMeta
	AgentTask       *AgentTaskMeta
}

// EffectiveActivity returns last_activity_at falling back to updated_at.
func (u *UnitRec) EffectiveActivity() int64 {
	if u.LastActivityAt != 0 {
		return u.LastActivityAt
	}
	return u.UpdatedAt
}

// EffectiveDue returns due_at falling back to start_at.
func (u *UnitRec) EffectiveDue() *int64 {
	if u.DueAt != nil {
		return u.DueAt
	}
	return u.StartAt
}

// ToView converts an immutable UnitRec into a detached API UnitView.
func (u *UnitRec) ToView() UnitView {
	forMe := 0
	if u.ForMe {
		forMe = 1
	}
	var pinned *bool
	if u.ForMePinned != nil {
		v := *u.ForMePinned
		pinned = &v
	}
	var ark *ArkMeta
	if u.Ark != nil {
		cp := *u.Ark
		ark = &cp
	}
	var task *AgentTaskMeta
	if u.AgentTask != nil && u.Kind == "todo" {
		cp := *u.AgentTask
		task = &cp
	}
	return UnitView{
		ID:              u.ID,
		Key:             u.Key,
		Kind:            u.Kind,
		Title:           u.Title,
		Summary:         u.Summary,
		Status:          u.Status,
		Priority:        u.Priority,
		DueAt:           u.DueAt,
		StartAt:         u.StartAt,
		EndAt:           u.EndAt,
		Origin:          u.Origin,
		Confidence:      u.Confidence,
		CreatedAt:       u.CreatedAt,
		UpdatedAt:       u.UpdatedAt,
		LastActivityAt:  u.LastActivityAt,
		RemindedAt:      u.RemindedAt,
		ForMe:           forMe,
		ForMeAuto:       u.ForMeAuto,
		ForMePinned:     pinned,
		Polished:        u.Polished,
		NDirectMessages: u.DirectMessages,
		NMessages:       u.NMessages,
		NChildren:       u.NChildren,
		NDescendants:    u.NDescendants,
		FirstActivityAt: u.FirstActivityAt,
		LastEvidenceAt:  u.LastEvidenceAt,
		Tags:            cloneStrSlice(u.Tags),
		OpenLink:        u.OpenLink,
		OpenChannel:     u.OpenChannel,
		Ark:             ark,
		AgentTask:       task,
	}
}

// Snapshot is an immutable, versioned view of the full Layer-2 graph and rollups.
type Snapshot struct {
	WriteGen     uint64
	DataVersion  int64
	BuiltAt      int64
	Units        map[int64]*UnitRec
	All          []*UnitRec // pre-sorted by activity DESC, id DESC
	Children     map[int64][]int64
	Parents      map[int64][]ParentLink
	Edges        []GraphEdge
	VIPs         map[store.OverrideKey]bool
	WatchPeople  map[store.OverrideKey]bool
	UnsortedMsgs []UnsortedMessage // pre-filtered P0/P1 unlinked actionable/@mention, sent_at DESC, id DESC
}

// SnapshotCache caches an immutable *Snapshot keyed by WriteGen and DataVersion.
// Concurrent misses share a single rebuild (single-flight mutex).
type SnapshotCache struct {
	st        *store.Store
	snap      atomic.Pointer[Snapshot]
	dirty     atomic.Bool
	lastCheck atomic.Int64
	buildMu   sync.Mutex
}

// NewSnapshotCache returns a SnapshotCache bound to st.
func NewSnapshotCache(st *store.Store) *SnapshotCache {
	return &SnapshotCache{st: st}
}

// Invalidate marks the cached snapshot stale so the next Get rebuilds it.
func (c *SnapshotCache) Invalidate() {
	c.dirty.Store(true)
}

// Get returns a fresh immutable *Snapshot, rebuilding at most once across
// concurrent callers when WriteGen, DataVersion, or Invalidate changes.
func (c *SnapshotCache) Get(ctx context.Context) (*Snapshot, error) {
	gen := c.st.WriteGen()
	cur := c.snap.Load()
	if cur != nil && !c.dirty.Load() && cur.WriteGen == gen {
		nowNano := time.Now().UnixNano()
		last := c.lastCheck.Load()
		if nowNano-last < int64(dataVersionCheckInterval) {
			return cur, nil
		}
		if dv, err := c.st.DB().DataVersion(ctx); err == nil {
			c.lastCheck.Store(nowNano)
			if dv == cur.DataVersion {
				return cur, nil
			}
		} else {
			return cur, nil
		}
	}

	c.buildMu.Lock()
	defer c.buildMu.Unlock()

	gen = c.st.WriteGen()
	cur = c.snap.Load()
	dv, dvErr := c.st.DB().DataVersion(ctx)
	if cur != nil && !c.dirty.Load() && cur.WriteGen == gen && (dvErr != nil || dv == cur.DataVersion) {
		c.lastCheck.Store(time.Now().UnixNano())
		return cur, nil
	}

	rebuilt, err := buildSnapshot(ctx, c.st, gen, dv)
	if err != nil {
		return nil, err
	}
	c.dirty.Store(false)
	c.lastCheck.Store(time.Now().UnixNano())
	c.snap.Store(rebuilt)
	return rebuilt, nil
}

type targetPick struct {
	link    string
	channel string
	sentAt  int64
	msgID   int64
	ok      bool
}

func (p targetPick) betterThan(other targetPick) bool {
	if !p.ok {
		return false
	}
	if !other.ok {
		return true
	}
	if p.sentAt != other.sentAt {
		return p.sentAt > other.sentAt
	}
	return p.msgID > other.msgID
}

func buildSnapshot(ctx context.Context, st *store.Store, writeGen uint64, dataVer int64) (*Snapshot, error) {
	snap := &Snapshot{
		WriteGen:    writeGen,
		DataVersion: dataVer,
		BuiltAt:     time.Now().Unix(),
		Units:       map[int64]*UnitRec{},
		Children:    map[int64][]int64{},
		Parents:     map[int64][]ParentLink{},
		VIPs:        map[store.OverrideKey]bool{},
		WatchPeople: map[store.OverrideKey]bool{},
	}

	directSources := map[int64]map[string]bool{}
	directFirst := map[int64]int64{}
	directLast := map[int64]int64{}
	hasDirectTime := map[int64]bool{}
	directTarget := map[int64]targetPick{}
	deletedTaskMsgs := map[int64]bool{}
	mentionCandidate := map[int64]int64{} // unitID -> smallest matching messageID
	agents := map[int64]*AgentTaskMeta{}

	err := st.DB().ReadTx(ctx, func(q sqlitedb.Querier) error {
		// 1. Units
		uRows, err := q.QueryContext(ctx, `
			SELECT id, key, kind, title, summary, status, priority,
			       due_at, start_at, end_at, origin, confidence,
			       created_at, updated_at, last_activity_at, reminded_at, for_me, polished
			FROM units`)
		if err != nil {
			return err
		}
		defer uRows.Close()
		for uRows.Next() {
			var (
				u                        UnitRec
				key, summary, priority   sql.NullString
				due, start, end, rem     sql.NullInt64
				conf                     sql.NullFloat64
				created, updated, act    sql.NullInt64
				forMe, polished          sql.NullInt64
				kind, title, status, org sql.NullString
			)
			if err := uRows.Scan(
				&u.ID, &key, &kind, &title, &summary, &status, &priority,
				&due, &start, &end, &org, &conf,
				&created, &updated, &act, &rem, &forMe, &polished,
			); err != nil {
				return err
			}
			u.Key = nullStrPtr(key)
			u.Kind = kind.String
			u.Title = title.String
			u.TitleLower = strings.ToLower(u.Title)
			u.Summary = nullStrPtr(summary)
			u.SummaryLower = strings.ToLower(summary.String)
			u.Status = status.String
			if u.Status == "" {
				u.Status = "open"
			}
			u.Priority = nullStrPtr(priority)
			u.DueAt = nullIntPtr(due)
			u.StartAt = nullIntPtr(start)
			u.EndAt = nullIntPtr(end)
			u.Origin = org.String
			if conf.Valid {
				v := conf.Float64
				u.Confidence = &v
			}
			u.CreatedAt = created.Int64
			u.UpdatedAt = updated.Int64
			u.LastActivityAt = act.Int64
			u.RemindedAt = nullIntPtr(rem)
			u.ForMeAuto = forMe.Int64 != 0
			u.Polished = int(polished.Int64)
			u.TypeTags = map[string]bool{}
			u.TagNS = map[string][]string{}
			u.Tags = []string{}
			u.NonSourceTags = []string{}
			u.OwnSources = []string{}
			rec := u
			snap.Units[rec.ID] = &rec
			snap.All = append(snap.All, &rec)
		}
		if err := uRows.Err(); err != nil {
			return err
		}

		// 2. Unit tags
		tRows, err := q.QueryContext(ctx, "SELECT unit_id, tag FROM unit_tags ORDER BY unit_id, tag")
		if err != nil {
			return err
		}
		defer tRows.Close()
		for tRows.Next() {
			var uid int64
			var tag sql.NullString
			if err := tRows.Scan(&uid, &tag); err != nil {
				return err
			}
			u, ok := snap.Units[uid]
			if !ok || !tag.Valid || tag.String == "" {
				continue
			}
			tg := tag.String
			u.Tags = append(u.Tags, tg)
			ns := TagNamespace(tg)
			u.TagNS[ns] = append(u.TagNS[ns], tg)
			if ns == "type" && len(tg) > 5 {
				u.TypeTags[tg[5:]] = true
			}
			if ns == "source" && len(tg) > 7 {
				u.OwnSources = append(u.OwnSources, tg[7:])
			} else {
				u.NonSourceTags = append(u.NonSourceTags, tg)
			}
		}
		if err := tRows.Err(); err != nil {
			return err
		}

		// 3. Unit links (preserve distinct relations for Edges, dedup (parent, child) for Children)
		lRows, err := q.QueryContext(ctx,
			"SELECT DISTINCT parent_id, child_id, relation FROM unit_links ORDER BY parent_id, child_id, relation")
		if err != nil {
			return err
		}
		defer lRows.Close()
		lastChild := map[int64]int64{}
		hasChild := map[int64]bool{}
		for lRows.Next() {
			var pID, cID int64
			var rel sql.NullString
			if err := lRows.Scan(&pID, &cID, &rel); err != nil {
				return err
			}
			_, pOK := snap.Units[pID]
			_, cOK := snap.Units[cID]
			if !pOK || !cOK {
				continue
			}
			r := rel.String
			if r == "" {
				r = "part_of"
			}
			snap.Edges = append(snap.Edges, GraphEdge{Source: pID, Target: cID, Relation: r})
			snap.Parents[cID] = append(snap.Parents[cID], ParentLink{ParentID: pID, Relation: r})
			if !hasChild[pID] || lastChild[pID] != cID {
				snap.Children[pID] = append(snap.Children[pID], cID)
				lastChild[pID] = cID
				hasChild[pID] = true
			}
		}
		if err := lRows.Err(); err != nil {
			return err
		}

		// 4. Overrides (unit_for_me, vip, watch_person, watch)
		pinned := map[int64]bool{}
		oRows, err := q.QueryContext(ctx,
			"SELECT kind, source, value, label FROM overrides WHERE kind IN ('unit_for_me','vip','watch_person','watch')")
		if err != nil {
			return err
		}
		defer oRows.Close()
		for oRows.Next() {
			var kind, src, val, label sql.NullString
			if err := oRows.Scan(&kind, &src, &val, &label); err != nil {
				return err
			}
			switch kind.String {
			case "unit_for_me":
				if id, err := strconv.ParseInt(val.String, 10, 64); err == nil {
					pinned[id] = label.String == "1"
				}
			case "vip":
				snap.VIPs[store.OverrideKey{Source: src.String, Value: val.String}] = true
			case "watch_person", "watch":
				snap.WatchPeople[store.OverrideKey{Source: src.String, Value: val.String}] = true
			}
		}
		if err := oRows.Err(); err != nil {
			return err
		}
		for _, u := range snap.All {
			if pin, ok := pinned[u.ID]; ok {
				p := pin
				u.ForMePinned = &p
				u.ForMe = p
			} else {
				u.ForMe = u.ForMeAuto
			}
		}

		// 5. Latest ARK push per unit_id
		arkRows, err := q.QueryContext(ctx, `
			SELECT unit_id, status, ark_status, web_url, pushed_at, error
			FROM ark_pushes
			WHERE unit_id IS NOT NULL AND ref LIKE 'unit:%'
			ORDER BY id ASC`)
		if err != nil {
			return err
		}
		defer arkRows.Close()
		for arkRows.Next() {
			var uid int64
			var stName, arkSt, webURL, errStr sql.NullString
			var pushedAt sql.NullInt64
			if err := arkRows.Scan(&uid, &stName, &arkSt, &webURL, &pushedAt, &errStr); err != nil {
				return err
			}
			u, ok := snap.Units[uid]
			if !ok {
				continue
			}
			u.Ark = &ArkMeta{
				Status:    stName.String,
				ArkStatus: arkSt.String,
				WebURL:    webURL.String,
				PushedAt:  nullIntPtr(pushedAt),
				Error:     errStr.String,
			}
		}
		if err := arkRows.Err(); err != nil {
			return err
		}

		// 6. Agent tasks (deleted message IDs + active task links)
		delRows, err := q.QueryContext(ctx,
			"SELECT message_id FROM agent_tasks WHERE status='deleted'")
		if err != nil {
			return err
		}
		defer delRows.Close()
		for delRows.Next() {
			var mid int64
			if err := delRows.Scan(&mid); err != nil {
				return err
			}
			deletedTaskMsgs[mid] = true
		}
		if err := delRows.Err(); err != nil {
			return err
		}

		// 7. Single streaming scan of unit_messages JOIN messages (no N+1, no per-row maps)
		mRows, err := q.QueryContext(ctx, `
			SELECT um.unit_id, m.id, m.source, m.account, m.channel, m.channel_name,
			       m.sent_at, m.link,
			       CASE WHEN m.from_me=1 AND m.policy='watch' AND lower(m.text) LIKE '%@infohub%'
			            THEN m.text ELSE '' END
			FROM unit_messages um
			JOIN messages m ON m.id = um.message_id`)
		if err != nil {
			return err
		}
		defer mRows.Close()
		for mRows.Next() {
			var (
				uid, mid                              int64
				sentAt                                sql.NullInt64
				src, acct, ch, chName, link, mentionT sql.NullString
			)
			if err := mRows.Scan(&uid, &mid, &src, &acct, &ch, &chName, &sentAt, &link, &mentionT); err != nil {
				return err
			}
			u, ok := snap.Units[uid]
			if !ok {
				continue
			}
			u.DirectMessages++
			if sentAt.Valid {
				ts := sentAt.Int64
				if !hasDirectTime[uid] {
					directFirst[uid] = ts
					directLast[uid] = ts
					hasDirectTime[uid] = true
				} else {
					if ts < directFirst[uid] {
						directFirst[uid] = ts
					}
					if ts > directLast[uid] {
						directLast[uid] = ts
					}
				}
			}
			if src.String != "" {
				sKey := src.String
				if acct.String != "" {
					sKey += ":" + acct.String
				}
				ss := directSources[uid]
				if ss == nil {
					ss = map[string]bool{}
					directSources[uid] = ss
				}
				ss[sKey] = true
			}
			if link.Valid && isOpenableLink(link.String) {
				trimmed := strings.TrimSpace(link.String)
				channelLabel := chName.String
				if channelLabel == "" {
					channelLabel = ch.String
				}
				if channelLabel == "" {
					channelLabel = src.String
				}
				cand := targetPick{
					link:    trimmed,
					channel: channelLabel,
					sentAt:  sentAt.Int64,
					msgID:   mid,
					ok:      true,
				}
				if cand.betterThan(directTarget[uid]) {
					directTarget[uid] = cand
				}
			}
			if mentionT.String != "" && !deletedTaskMsgs[mid] && MentionRE.MatchString(mentionT.String) {
				if prev, exists := mentionCandidate[uid]; !exists || mid < prev {
					mentionCandidate[uid] = mid
				}
			}
		}
		if err := mRows.Err(); err != nil {
			return err
		}

		// Attach active agent_tasks (overriding "not_queued" mention candidates)
		for uid, mid := range mentionCandidate {
			agents[uid] = &AgentTaskMeta{MessageID: mid, Status: "not_queued"}
		}
		atRows, err := q.QueryContext(ctx, `
			SELECT DISTINCT coalesce(um.unit_id, t.unit_id) AS linked_unit,
			       t.unit_id, t.id, t.message_id, t.status, t.thread_id, t.error, t.updated_at
			FROM agent_tasks t
			LEFT JOIN unit_messages um ON um.message_id = t.message_id
			WHERE t.status != 'deleted'
			ORDER BY t.id ASC`)
		if err != nil {
			return err
		}
		defer atRows.Close()
		for atRows.Next() {
			var linkedUID, tUID, tid, mid, upd int64
			var stName, threadID, errStr sql.NullString
			if err := atRows.Scan(&linkedUID, &tUID, &tid, &mid, &stName, &threadID, &errStr, &upd); err != nil {
				return err
			}
			meta := &AgentTaskMeta{
				ID:        tid,
				UnitID:    tUID,
				MessageID: mid,
				Status:    stName.String,
				ThreadID:  threadID.String,
				Error:     errStr.String,
				UpdatedAt: upd,
			}
			if _, ok := snap.Units[linkedUID]; ok {
				agents[linkedUID] = meta
			}
			if _, ok := snap.Units[tUID]; ok {
				agents[tUID] = meta
			}
		}
		if err := atRows.Err(); err != nil {
			return err
		}
		for uid, meta := range agents {
			if u, ok := snap.Units[uid]; ok {
				u.AgentTask = meta
			}
		}
		unsorted, err := loadUnsortedMsgsTx(ctx, q)
		if err != nil {
			return err
		}
		snap.UnsortedMsgs = unsorted
		return nil
	})
	if err != nil {
		return nil, err
	}

	// 8. Iterative, cycle-safe bottom-up rollups (exact parity with rollup_stats).
	type frame struct {
		uid    int64
		finish bool
	}
	state := make(map[int64]uint8, len(snap.Units)) // 0=unvisited, 1=visiting, 2=done
	descTarget := make(map[int64]targetPick, len(snap.Units))
	stack := make([]frame, 0, 64)

	for _, root := range snap.All {
		if state[root.ID] != 0 {
			continue
		}
		stack = append(stack, frame{uid: root.ID})
		for len(stack) > 0 {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			u := snap.Units[top.uid]
			if top.finish {
				children := snap.Children[top.uid]
				u.NChildren = len(children)
				u.NMessages = u.DirectMessages
				u.NDescendants = 0

				var (
					firstAt, lastAt int64
					hasTime         bool
					srcSet          map[string]bool
					bestDesc        targetPick
				)
				if hasDirectTime[top.uid] {
					firstAt = directFirst[top.uid]
					lastAt = directLast[top.uid]
					hasTime = true
				}
				if len(u.OwnSources) > 0 || len(directSources[top.uid]) > 0 {
					srcSet = make(map[string]bool, len(u.OwnSources)+len(directSources[top.uid]))
					for _, s := range u.OwnSources {
						srcSet[s] = true
					}
					for s := range directSources[top.uid] {
						srcSet[s] = true
					}
				}
				for _, cid := range children {
					if state[cid] != 2 {
						continue
					}
					c := snap.Units[cid]
					u.NMessages += c.NMessages
					u.NDescendants += 1 + c.NDescendants
					if c.FirstActivityAt != nil {
						if !hasTime || *c.FirstActivityAt < firstAt {
							firstAt = *c.FirstActivityAt
						}
						if !hasTime || *c.LastEvidenceAt > lastAt {
							lastAt = *c.LastEvidenceAt
						}
						hasTime = true
					}
					if len(c.AllSources) > 0 {
						if srcSet == nil {
							srcSet = make(map[string]bool, len(c.AllSources))
						}
						for _, s := range c.AllSources {
							srcSet[s] = true
						}
					}
					if dt := directTarget[cid]; dt.betterThan(bestDesc) {
						bestDesc = dt
					}
					if dt := descTarget[cid]; dt.betterThan(bestDesc) {
						bestDesc = dt
					}
				}
				if hasTime {
					u.FirstActivityAt = intPtr(firstAt)
					u.LastEvidenceAt = intPtr(lastAt)
				}
				if len(srcSet) > 0 {
					u.AllSourceSet = srcSet
					u.AllSources = make([]string, 0, len(srcSet))
					for s := range srcSet {
						u.AllSources = append(u.AllSources, s)
					}
					sort.Strings(u.AllSources)
				}
				if dt := directTarget[top.uid]; dt.ok {
					u.OpenLink = strPtrIfNotEmpty(dt.link)
					u.OpenChannel = strPtrIfNotEmpty(dt.channel)
				} else if bestDesc.ok {
					u.OpenLink = strPtrIfNotEmpty(bestDesc.link)
					u.OpenChannel = strPtrIfNotEmpty(bestDesc.channel)
				}
				descTarget[top.uid] = bestDesc
				state[top.uid] = 2
				continue
			}
			if state[top.uid] != 0 {
				continue
			}
			state[top.uid] = 1
			stack = append(stack, frame{uid: top.uid, finish: true})
			children := snap.Children[top.uid]
			for i := len(children) - 1; i >= 0; i-- {
				if state[children[i]] == 0 {
					stack = append(stack, frame{uid: children[i]})
				}
			}
		}
	}

	// Pre-sort snap.All by activity DESC, id DESC for O(N) default filtering.
	slices.SortFunc(snap.All, func(a, b *UnitRec) int {
		aa, ba := a.EffectiveActivity(), b.EffectiveActivity()
		if aa != ba {
			if aa > ba {
				return -1
			}
			return 1
		}
		if a.ID > b.ID {
			return -1
		}
		if a.ID < b.ID {
			return 1
		}
		return 0
	})
	return snap, nil
}

func nullStrPtr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	v := s.String
	return &v
}

func nullIntPtr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}
