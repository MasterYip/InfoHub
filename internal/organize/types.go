// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package organize implements InfoHub's Layer-2 unit graph, in-memory versioned
// rollup snapshot, queries, rule/AI organizers, polish pass, and agent bridge.
package organize

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"infohub/go/internal/config"
	"infohub/go/internal/store"
)

// Domain errors returned by organize mutations.
var (
	ErrNotFound = errors.New("organize: not found")
	ErrCycle    = errors.New("organize: link would create a cycle")
	ErrInvalid  = errors.New("organize: invalid input")
)

// Kinds lists the canonical Layer-2 unit kinds.
var Kinds = []string{
	"topic", "todo", "event", "decision", "question",
	"announcement", "resource", "digest", "note",
}

// TodoKinds are shown in the Today "To do" lane.
var TodoKinds = []string{"todo", "question"}

// RecentKinds are shown in the Today "Recent" lane.
var RecentKinds = []string{"topic", "decision", "announcement", "resource", "note"}

// RecentDays lists allowed preset window values (0 = all time).
var RecentDays = []int{1, 7, 30, 0}

var (
	kindSet = func() map[string]bool {
		m := make(map[string]bool, len(Kinds))
		for _, k := range Kinds {
			m[k] = true
		}
		return m
	}()
	normValNS = map[string]bool{
		"type": true, "topic": true, "project": true, "course": true, "status": true,
	}
	protectedRenameNS = map[string]bool{
		"type": true, "source": true, "status": true,
	}
)

// IsValidKind reports whether kind is one of the canonical unit kinds.
func IsValidKind(kind string) bool { return kindSet[kind] }

// NormTag normalizes a namespaced tag string (bare words become topic:<val>).
func NormTag(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	ns, val, hasColon := strings.Cut(t, ":")
	if !hasColon {
		ns, val = "topic", ns
	}
	ns = strings.ToLower(strings.TrimSpace(ns))
	val = strings.Join(strings.Fields(val), " ")
	if normValNS[ns] {
		val = strings.ReplaceAll(strings.ToLower(val), " ", "-")
	}
	if val == "" {
		return ""
	}
	if utf8.RuneCountInString(val) > 60 {
		runes := []rune(val)
		val = string(runes[:60])
	}
	return ns + ":" + val
}

// TagNamespace returns the lowercase namespace prefix before ':'.
func TagNamespace(tag string) string {
	ns, _, ok := strings.Cut(tag, ":")
	if !ok {
		return "topic"
	}
	return strings.ToLower(strings.TrimSpace(ns))
}

// ISOToEpoch parses an ISO-8601 timestamp string into Unix seconds, interpreting
// naive timestamps in loc. Returns nil for empty or invalid values.
func ISOToEpoch(raw string, loc *time.Location) *int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if loc == nil {
		loc = time.UTC
	}
	s = strings.ReplaceAll(s, "Z", "+00:00")
	layoutsWithTZ := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05-07:00",
		"2006-01-02T15:04-07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04-07:00",
	}
	for _, layout := range layoutsWithTZ {
		if t, err := time.Parse(layout, s); err == nil {
			v := t.Unix()
			return &v
		}
	}
	layoutsNaive := []string{
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	}
	for _, layout := range layoutsNaive {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			v := t.Unix()
			return &v
		}
	}
	return nil
}

// Service coordinates Layer-2 queries, mutations, snapshot caching, and organizers.
type Service struct {
	st    *store.Store
	cfg   *config.Config
	cache *SnapshotCache
	aiMu  sync.Mutex
}

// NewService constructs a Service backed by st and cfg with a fresh SnapshotCache.
func NewService(st *store.Store, cfg *config.Config) *Service {
	return &Service{
		st:    st,
		cfg:   cfg,
		cache: NewSnapshotCache(st),
	}
}

// Store returns the underlying Store.
func (s *Service) Store() *store.Store { return s.st }

// Config returns the active Config.
func (s *Service) Config() *config.Config { return s.cfg }

// Cache returns the SnapshotCache.
func (s *Service) Cache() *SnapshotCache { return s.cache }

// Invalidate marks the cached Graph/Rollup snapshot dirty so the next read rebuilds it.
func (s *Service) Invalidate() { s.cache.Invalidate() }

// ArkMeta summarizes the latest unit:* push to ARK.
type ArkMeta struct {
	Status    string `json:"status"`
	ArkStatus string `json:"ark_status,omitempty"`
	WebURL    string `json:"web_url,omitempty"`
	PushedAt  *int64 `json:"pushed_at,omitempty"`
	Error     string `json:"error,omitempty"`
}

// AgentTaskMeta summarizes an @infohub task attached to a todo unit.
type AgentTaskMeta struct {
	ID        int64  `json:"id,omitempty"`
	UnitID    int64  `json:"unit_id,omitempty"`
	MessageID int64  `json:"message_id"`
	Status    string `json:"status"`
	ThreadID  string `json:"thread_id,omitempty"`
	Result    string `json:"result,omitempty"`
	Error     string `json:"error,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

// UnitView is the materialized API representation of a Layer-2 info unit.
type UnitView struct {
	ID              int64          `json:"id"`
	Key             *string        `json:"key"`
	Kind            string         `json:"kind"`
	Title           string         `json:"title"`
	Summary         *string        `json:"summary"`
	Status          string         `json:"status"`
	Priority        *string        `json:"priority"`
	DueAt           *int64         `json:"due_at"`
	StartAt         *int64         `json:"start_at"`
	EndAt           *int64         `json:"end_at"`
	Origin          string         `json:"origin"`
	Confidence      *float64       `json:"confidence"`
	CreatedAt       int64          `json:"created_at"`
	UpdatedAt       int64          `json:"updated_at"`
	LastActivityAt  int64          `json:"last_activity_at"`
	RemindedAt      *int64         `json:"reminded_at"`
	ForMe           int            `json:"for_me"`
	ForMeAuto       bool           `json:"for_me_auto"`
	ForMePinned     *bool          `json:"for_me_pinned"`
	Polished        int            `json:"polished"`
	NDirectMessages int            `json:"n_direct_messages"`
	NMessages       int            `json:"n_messages"`
	NChildren       int            `json:"n_children"`
	NDescendants    int            `json:"n_descendants"`
	FirstActivityAt *int64         `json:"first_activity_at"`
	LastEvidenceAt  *int64         `json:"last_evidence_at"`
	Tags            []string       `json:"tags"`
	OpenLink        *string        `json:"open_link"`
	OpenChannel     *string        `json:"open_channel"`
	Ark             *ArkMeta       `json:"ark,omitempty"`
	AgentTask       *AgentTaskMeta `json:"agent_task,omitempty"`
}

// UnitParent represents one incoming parent edge on UnitDetail.
type UnitParent struct {
	ID       int64  `json:"id"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Relation string `json:"relation"`
}

// UnitMessage is a direct evidence message returned by GetUnit.
type UnitMessage struct {
	ID          int64   `json:"id"`
	Source      string  `json:"source"`
	Account     string  `json:"account"`
	ChannelName string  `json:"channel_name"`
	SenderName  string  `json:"sender_name"`
	SentAt      int64   `json:"sent_at"`
	Text        string  `json:"text"`
	Link        *string `json:"link"`
}

// UnitDetail extends UnitView with parents, nested children, and direct evidence.
type UnitDetail struct {
	UnitView
	Parents  []UnitParent  `json:"parents"`
	Children []any         `json:"children"` // UnitView when depth<=1, *UnitDetail when depth>1
	Messages []UnitMessage `json:"messages,omitempty"`
}

// UnitFilter defines the shared D-0887 filter contract for List, Graph, Gantt, and TagCounts.
type UnitFilter struct {
	Tags           []string
	Kinds          []string
	Status         string   // empty => status != 'dropped'; "all" => all statuses; else single status
	Statuses       []string // optional multi-select OR; overrides Status when non-empty
	Q              string
	Days           *float64 // optional activity window in days
	DueDays        *float64 // optional due/start window in days (independent of Days)
	Since          *int64   // custom activity window start (epoch seconds)
	Until          *int64   // custom activity window end (epoch seconds)
	DueBefore      *int64   // inclusive upper bound on coalesce(due_at, start_at)
	DueAfter       *int64   // inclusive lower bound on coalesce(due_at, start_at)
	IncludeOverdue *bool    // nil => legacy default; false => exclude open overdue; true => keep/rescue open overdue across due window
	IncludeUndated *bool    // nil or true => keep undated; false => exclude items without due/start timestamp
	Roots          bool
	Mine           *bool // nil or false => all; true => for_me only
	Unscheduled    bool
	Order          string // activity | oldest | due | created | title | messages | children | descendants
	Limit          int    // default 400, max 1000 (<0 means unlimited)
	Offset         int
	Now            int64 // optional reference epoch seconds for deterministic overdue/window checks (0 => time.Now().Unix())
}

// UnitPage is a paginated unit list response with pre-limit totals.
type UnitPage struct {
	Items   []UnitView `json:"items"`
	Total   int        `json:"total"`
	HasMore bool       `json:"has_more"`
	Offset  int        `json:"offset"`
	Limit   int        `json:"limit"`
	AsOf    int64      `json:"as_of"`
}

// TagCount represents one tag facet count.
type TagCount struct {
	Tag string `json:"tag"`
	N   int    `json:"n"`
}

// GraphNode is one node in the Explore Graph response.
type GraphNode struct {
	ID              int64    `json:"id"`
	Kind            string   `json:"kind"`
	Title           string   `json:"title"`
	Status          string   `json:"status"`
	ForMe           int      `json:"for_me"`
	DueAt           *int64   `json:"due_at"`
	FirstActivityAt *int64   `json:"first_activity_at"`
	LastEvidenceAt  *int64   `json:"last_evidence_at"`
	At              int64    `json:"at"`
	NMessages       int      `json:"n_messages"`
	NDirectMessages int      `json:"n_direct_messages"`
	NChildren       int      `json:"n_children"`
	NDescendants    int      `json:"n_descendants"`
	Tags            []string `json:"tags"`   // excludes source:*
	Source          *string  `json:"source"` // first source (without "source:" prefix)
	Seed            bool     `json:"seed"`
}

// GraphEdge connects two nodes in GraphResult.
type GraphEdge struct {
	Source   int64  `json:"source"`
	Target   int64  `json:"target"`
	Relation string `json:"relation"`
}

// GraphResult is returned by Graph.
type GraphResult struct {
	Nodes        []GraphNode `json:"nodes"`
	Edges        []GraphEdge `json:"edges"`
	MatchedCount int         `json:"matched_count"`
	ContextCount int         `json:"context_count"`
	TotalMatched int         `json:"total_matched"`
	Now          int64       `json:"now"`
}

// TodayQuery configures Today(). Optional pointer overrides enable D-0887
// independent per-lane type and window controls while preserving non-aging defaults.
type TodayQuery struct {
	Scope              string // "mine" | "all"
	RecentDays         int    // 1 | 7 | 30 | 0 (all)
	Limit              int    // recent units page size (default 30)
	Offset             int    // recent units offset
	MsgLimit           int    // unsorted messages limit (default 30)
	HideTodo           []string
	HideSchedule       []string
	HideRecent         []string
	TodoKinds          []string // optional override (default TodoKinds)
	TodoWindowDays     *int     // nil => never age out; >0 => activity/due window
	ScheduleWindowDays *int     // nil => all dates; >0 => window
	IncludeOverdue     *bool    // nil => true
	Now                *int64
}

// TodayTodoLane groups open todo/question units.
type TodayTodoLane struct {
	Overdue  []UnitView `json:"overdue"`
	Upcoming []UnitView `json:"upcoming"`
	Undated  []UnitView `json:"undated"`
}

// TodayScheduleLane groups open events, deadlines, and homework.
type TodayScheduleLane struct {
	Now      []UnitView `json:"now"`
	Upcoming []UnitView `json:"upcoming"`
	TBD      []UnitView `json:"tbd"`
	Past     []UnitView `json:"past"`
}

// UnsortedMessage is a flagged P0/P1 message not yet attached to any unit.
type UnsortedMessage struct {
	ID          int64   `json:"id"`
	Source      string  `json:"source"`
	Account     string  `json:"account"`
	Channel     string  `json:"channel"`
	ChannelName string  `json:"channel_name"`
	Sender      string  `json:"sender"`
	SenderName  string  `json:"sender_name"`
	SentAt      int64   `json:"sent_at"`
	Kind        string  `json:"kind"`
	Text        string  `json:"text"`
	Link        *string `json:"link"`
	MentionsMe  int     `json:"mentions_me"`
	Priority    string  `json:"priority"`
	Rule        *string `json:"rule"`
	IsGroup     int     `json:"is_group"`
}

// TodayRecentLane holds paged recent units and unorganized flagged messages.
type TodayRecentLane struct {
	Days          int               `json:"days"`
	Units         []UnitView        `json:"units"`
	UnitsTotal    int               `json:"units_total"`
	HasMore       bool              `json:"has_more"`
	Messages      []UnsortedMessage `json:"messages"`
	MessagesTotal int               `json:"messages_total"`
}

// TodayTypes carries pre-filter type chip counts for each lane.
type TodayTypes struct {
	Todo     map[string]int `json:"todo"`
	Schedule map[string]int `json:"schedule"`
	Recent   map[string]int `json:"recent"`
}

// TodayResult is returned by Today.
type TodayResult struct {
	Todo     TodayTodoLane     `json:"todo"`
	Schedule TodayScheduleLane `json:"schedule"`
	Types    TodayTypes        `json:"types"`
	Recent   TodayRecentLane   `json:"recent"`
	Scope    string            `json:"scope"`
	AsOf     int64             `json:"as_of"`
	Now      int64             `json:"now"`
}

// LiveMessage is one message preview in an open watch segment.
type LiveMessage struct {
	ID         int64  `json:"id"`
	SenderName string `json:"sender_name"`
	SentAt     int64  `json:"sent_at"`
	Text       string `json:"text"`
	Kind       string `json:"kind"`
}

// LiveSegment is one open watch segment with its latest messages.
type LiveSegment struct {
	ID          int64         `json:"id"`
	Source      string        `json:"source"`
	Account     string        `json:"account"`
	Channel     string        `json:"channel"`
	ChannelName string        `json:"channel_name"`
	N           int64         `json:"n"`
	StartAt     int64         `json:"start_at"`
	EndAt       int64         `json:"end_at"`
	Messages    []LiveMessage `json:"messages"`
}

// LiveResult is returned by Live.
type LiveResult struct {
	Segments []LiveSegment `json:"segments"`
	Now      int64         `json:"now"`
}

// SummaryOptions carries optional filters for Summary().
type SummaryOptions struct {
	Source  string
	Policy  string
	IsGroup *bool
}

// SummaryMessage is a P0/P1 needs-you message.
type SummaryMessage struct {
	ID          int64   `json:"id"`
	Source      string  `json:"source"`
	Account     string  `json:"account"`
	Channel     string  `json:"channel"`
	ChannelName string  `json:"channel_name"`
	Sender      string  `json:"sender"`
	SenderName  string  `json:"sender_name"`
	SentAt      int64   `json:"sent_at"`
	Kind        string  `json:"kind"`
	Text        string  `json:"text"`
	Link        *string `json:"link"`
	Priority    string  `json:"priority"`
	Rule        *string `json:"rule"`
}

// SummaryHighlight is one highlighted message in a digest chat card.
type SummaryHighlight struct {
	ID         int64  `json:"id"`
	SenderName string `json:"sender_name"`
	SentAt     int64  `json:"sent_at"`
	Text       string `json:"text"`
	Priority   string `json:"priority"`
}

// SummaryUnit is one linked unit preview on a digest chat card.
type SummaryUnit struct {
	ID     int64  `json:"id"`
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

// SummaryChannel is one aggregated chat card in Summary().
type SummaryChannel struct {
	Source      string             `json:"source"`
	Account     string             `json:"account"`
	Channel     string             `json:"channel"`
	ChannelName string             `json:"channel_name"`
	IsGroup     int                `json:"is_group"`
	Policy      string             `json:"policy"`
	N           int                `json:"n"`
	LastAt      int64              `json:"last_at"`
	Important   int                `json:"important"`
	Highlights  []SummaryHighlight `json:"highlights,omitempty"`
	Units       []SummaryUnit      `json:"units,omitempty"`
	CanRefresh  bool               `json:"can_refresh,omitempty"`
}

// SummarySourceCount summarizes message volume per source.
type SummarySourceCount struct {
	Source   string `json:"source"`
	Messages int    `json:"messages"`
	Chats    int    `json:"chats"`
	NeedsYou int    `json:"needs_you"`
}

// SummaryIgnoredCount reports ignored channel counts per source.
type SummaryIgnoredCount struct {
	Source string `json:"source"`
	Chats  int    `json:"chats"`
}

// SummaryResult is returned by Summary.
type SummaryResult struct {
	Hours    float64               `json:"hours"`
	NeedsYou []SummaryMessage      `json:"needs_you"`
	Digest   []SummaryChannel      `json:"digest"`
	Counts   []SummarySourceCount  `json:"counts"`
	Ignored  []SummaryIgnoredCount `json:"ignored"`
	Now      int64                 `json:"now"`
}

// SearchOptions configures Search().
type SearchOptions struct {
	Limit int
}

// SearchPerson is one sender match in SearchResult.
type SearchPerson struct {
	Source     string `json:"source"`
	Sender     string `json:"sender"`
	SenderName string `json:"sender_name"`
	N          int    `json:"n"`
	LastAt     int64  `json:"last_at"`
}

// SearchChannel is one channel match in SearchResult.
type SearchChannel struct {
	Source      string `json:"source"`
	Account     string `json:"account"`
	Channel     string `json:"channel"`
	ChannelName string `json:"channel_name"`
	Policy      string `json:"policy"`
	IsGroup     int    `json:"is_group"`
	N           int    `json:"n"`
}

// SearchMessage is one message hit in SearchResult.
type SearchMessage struct {
	ID          int64   `json:"id"`
	Source      string  `json:"source"`
	Account     string  `json:"account"`
	ChannelName string  `json:"channel_name"`
	SenderName  string  `json:"sender_name"`
	SentAt      int64   `json:"sent_at"`
	Text        string  `json:"text"`
	Priority    string  `json:"priority"`
	Link        *string `json:"link"`
}

// SearchResult aggregates cross-hub search hits.
type SearchResult struct {
	Q        string          `json:"q"`
	Units    []UnitView      `json:"units"`
	Messages []SearchMessage `json:"messages"`
	People   []SearchPerson  `json:"people"`
	Channels []SearchChannel `json:"channels"`
	Tags     []TagCount      `json:"tags"`
}

// PersonRow is one sender in People().
type PersonRow struct {
	Source     string `json:"source"`
	Sender     string `json:"sender"`
	SenderName string `json:"sender_name"`
	N          int    `json:"n"`
	VIP        bool   `json:"vip"`
	Watch      bool   `json:"watch"`
}

// VIPRow describes a VIP override entry.
type VIPRow struct {
	Source     string `json:"source"`
	Sender     string `json:"sender"`
	Label      string `json:"label"`
	SenderName string `json:"sender_name"`
}

// WatcherRow describes a watch_person override entry.
type WatcherRow struct {
	Source string `json:"source"`
	Sender string `json:"sender"`
	Label  string `json:"label"`
}

// PeopleResult is returned by People().
type PeopleResult struct {
	People   []PersonRow  `json:"people"`
	VIPs     []VIPRow     `json:"vips"`
	Watchers []WatcherRow `json:"watchers"`
}

// ChannelRow summarizes a chat with recent and total message counts.
type ChannelRow struct {
	Source      string  `json:"source"`
	Account     string  `json:"account"`
	Channel     string  `json:"channel"`
	ChannelName string  `json:"channel_name"`
	IsGroup     int     `json:"is_group"`
	Policy      string  `json:"policy"`
	Unread      *int64  `json:"unread"`
	Muted       *int64  `json:"muted"`
	ChatMode    *string `json:"chat_mode"`
	LastAt      *int64  `json:"last_at"`
	Recent      int     `json:"recent"`
	Total       int     `json:"total"`
}

// ApplyUnit represents one unit entry in an AI/agent organizer result payload.
type ApplyUnit struct {
	Ref        string   `json:"ref"`
	ExistingID *int64   `json:"existing_id"`
	Kind       string   `json:"kind"`
	Title      string   `json:"title"`
	Summary    *string  `json:"summary"`
	Tags       []string `json:"tags"`
	People     []string `json:"people"`
	Due        *string  `json:"due"`
	Start      *string  `json:"start"`
	Status     string   `json:"status"`
	Parent     *string  `json:"parent"`
	ForMe      bool     `json:"for_me"`
	MessageIDs []int64  `json:"message_ids"`
}

// ApplyInput is the parsed organizer payload applied by ApplyResult.
type ApplyInput struct {
	Units      []ApplyUnit `json:"units"`
	CloseUnits []int64     `json:"close_units"`
}

// ApplyOptions scopes an ApplyResult transaction.
type ApplyOptions struct {
	Origin            string
	JobKey            string
	Location          *time.Location
	AllowedMessageIDs map[int64]bool
	DefaultParent     *int64
	BaseTags          []string
	MeNames           []string
}

// ApplyStats counts mutations performed by ApplyResult.
type ApplyStats struct {
	Created int `json:"created"`
	Updated int `json:"updated"`
	Linked  int `json:"linked"`
	Closed  int `json:"closed"`
}

func cloneStrSlice(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return slices.Clone(in)
}

func strPtrIfNotEmpty(s string) *string {
	if s == "" {
		return nil
	}
	v := s
	return &v
}

func intPtr(v int64) *int64 {
	x := v
	return &x
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func isOpenableLink(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(low, "https://") ||
		strings.HasPrefix(low, "http://") ||
		strings.HasPrefix(low, "lark:") ||
		strings.HasPrefix(low, "feishu:")
}

func (s *Service) location() *time.Location {
	if s.cfg == nil {
		return time.FixedZone("UTC+8", 8*3600)
	}
	off := s.cfg.TimezoneOffsetHours()
	return time.FixedZone("LOCAL", off*3600)
}
