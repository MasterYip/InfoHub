// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"infohub/go/internal/organize"
	"infohub/go/internal/sqlitedb"
)

// MaxToolCalls caps tool invocations per chat turn.
const MaxToolCalls = 24

// ToolDef describes one tool shared by Chat and /api/agent/v1.
type ToolDef struct {
	Name        string                                                                                   `json:"name"`
	Description string                                                                                   `json:"description"`
	Scope       string                                                                                   `json:"scope"` // "read" | "write"
	Schema      map[string]any                                                                           `json:"schema"`
	Handler     func(ctx context.Context, svc *organize.Service, args map[string]any) (any, bool, error) `json:"-"`
}

// ToolRegistry holds the 13 shared read/write tools.
type ToolRegistry struct {
	ordered []ToolDef
	byName  map[string]ToolDef
}

// DefaultTools returns the 13 InfoHub tools (7 read, 6 write).
func DefaultTools() *ToolRegistry {
	defs := []ToolDef{
		{
			Name:        "search",
			Description: "Search units, messages, people, channels, and tags.",
			Scope:       "read",
			Schema: objSchema(map[string]any{
				"q":     strProp("Search query"),
				"limit": intProp("Maximum results per category (default 30)"),
			}, "q"),
			Handler: toolSearch,
		},
		{
			Name:        "list_units",
			Description: "List info units matching optional filters.",
			Scope:       "read",
			Schema: objSchema(map[string]any{
				"tags":   strArrProp("Filter by tags (OR within namespace, AND across)"),
				"kind":   strArrProp("Filter by unit kind"),
				"status": strProp("open | done | dropped | all"),
				"q":      strProp("Title/summary keywords"),
				"days":   numProp("Activity window in days"),
				"mine":   boolProp("Only units marked for me"),
				"order":  strProp("activity | oldest | due | created | title | messages | children | descendants"),
				"limit":  intProp("Max items (default 60)"),
				"offset": intProp("Pagination offset"),
			}),
			Handler: toolListUnits,
		},
		{
			Name:        "get_unit",
			Description: "Fetch one info unit with parents, children, and direct messages.",
			Scope:       "read",
			Schema: objSchema(map[string]any{
				"id":       intProp("Unit ID"),
				"depth":    intProp("Child expansion depth (default 1)"),
				"messages": boolProp("Include direct messages (default true)"),
			}, "id"),
			Handler: toolGetUnit,
		},
		{
			Name:        "get_messages",
			Description: "Read recent messages for a channel or sender.",
			Scope:       "read",
			Schema: objSchema(map[string]any{
				"source":  strProp("Optional source (e.g. lark)"),
				"channel": strProp("Optional channel ID or name"),
				"sender":  strProp("Optional sender ID or name"),
				"hours":   numProp("Lookback window in hours (default 72)"),
				"limit":   intProp("Max messages (default 40)"),
			}),
			Handler: toolGetMessages,
		},
		{
			Name:        "brief",
			Description: "Generate a Markdown brief of open todos, upcoming events, and recent updates.",
			Scope:       "read",
			Schema: objSchema(map[string]any{
				"days": intProp("Window in days (default 7)"),
				"tags": strArrProp("Optional tag filters"),
			}),
			Handler: toolBrief,
		},
		{
			Name:        "get_graph",
			Description: "Return nodes and edges for matching units (optionally with 1-hop context).",
			Scope:       "read",
			Schema: objSchema(map[string]any{
				"tags":    strArrProp("Filter by tags"),
				"kind":    strArrProp("Filter by unit kind"),
				"status":  strProp("open | done | dropped | all"),
				"q":       strProp("Keyword filter"),
				"days":    numProp("Activity window in days"),
				"context": boolProp("Include 1-hop neighbors"),
				"limit":   intProp("Max seed nodes (default 120)"),
			}),
			Handler: toolGetGraph,
		},
		{
			Name:        "list_tags",
			Description: "List tag counts across units.",
			Scope:       "read",
			Schema: objSchema(map[string]any{
				"days":   numProp("Optional activity window in days"),
				"prefix": strProp("Optional namespace prefix (e.g. topic:)"),
				"limit":  intProp("Max tags (default 100)"),
			}),
			Handler: toolListTags,
		},
		{
			Name:        "create_unit",
			Description: "Create a new info unit.",
			Scope:       "write",
			Schema: objSchema(map[string]any{
				"kind":      strProp("Unit kind (topic, todo, event, decision, question, announcement, resource, note)"),
				"title":     strProp("Short title"),
				"summary":   strProp("Optional summary"),
				"priority":  strProp("Optional P0|P1|P2|P3"),
				"due":       strProp("Optional ISO-8601 due time"),
				"start":     strProp("Optional ISO-8601 start time"),
				"end":       strProp("Optional ISO-8601 end time"),
				"tags":      strArrProp("Optional tags"),
				"parent_id": intProp("Optional parent unit ID"),
				"for_me":    boolProp("Whether this unit is for the owner"),
			}, "title"),
			Handler: toolCreateUnit,
		},
		{
			Name:        "update_unit",
			Description: "Update an existing info unit's fields, status, kind, tags, or parent.",
			Scope:       "write",
			Schema: objSchema(map[string]any{
				"id":          intProp("Unit ID"),
				"title":       strProp("New title"),
				"summary":     strProp("New summary"),
				"kind":        strProp("New kind"),
				"status":      strProp("open | done | dropped"),
				"priority":    strProp("P0|P1|P2|P3 or empty to clear"),
				"due_at":      intProp("Due epoch seconds (or null to clear)"),
				"start_at":    intProp("Start epoch seconds (or null to clear)"),
				"end_at":      intProp("End epoch seconds (or null to clear)"),
				"due":         strProp("ISO-8601 due time"),
				"start":       strProp("ISO-8601 start time"),
				"for_me":      boolProp("Pin for_me override"),
				"add_tags":    strArrProp("Tags to add"),
				"remove_tags": strArrProp("Tags to remove"),
				"parent_id":   intProp("Optional parent unit ID to link"),
			}, "id"),
			Handler: toolUpdateUnit,
		},
		{
			Name:        "link_units",
			Description: "Link parent_id -> child_id with cycle detection.",
			Scope:       "write",
			Schema: objSchema(map[string]any{
				"parent_id": intProp("Parent unit ID"),
				"child_id":  intProp("Child unit ID"),
				"relation":  strProp("Relation name (default part_of)"),
			}, "parent_id", "child_id"),
			Handler: toolLinkUnits,
		},
		{
			Name:        "link_units_bulk",
			Description: "Link multiple child unit IDs under a single parent unit.",
			Scope:       "write",
			Schema: objSchema(map[string]any{
				"parent_id": intProp("Parent unit ID"),
				"child_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Child unit IDs"},
				"relation":  strProp("Relation name (default part_of)"),
			}, "parent_id", "child_ids"),
			Handler: toolLinkUnitsBulk,
		},
		{
			Name:        "unlink_units",
			Description: "Remove a parent_id -> child_id edge.",
			Scope:       "write",
			Schema: objSchema(map[string]any{
				"parent_id": intProp("Parent unit ID"),
				"child_id":  intProp("Child unit ID"),
				"relation":  strProp("Optional specific relation"),
			}, "parent_id", "child_id"),
			Handler: toolUnlinkUnits,
		},
		{
			Name:        "rename_tag",
			Description: "Rename a mutable tag within the same namespace.",
			Scope:       "write",
			Schema: objSchema(map[string]any{
				"old_tag": strProp("Existing tag"),
				"new_tag": strProp("Replacement tag in the same namespace"),
			}, "old_tag", "new_tag"),
			Handler: toolRenameTag,
		},
	}
	byName := make(map[string]ToolDef, len(defs))
	for _, d := range defs {
		byName[d.Name] = d
	}
	return &ToolRegistry{ordered: defs, byName: byName}
}

// List returns all registered tools in deterministic order.
func (r *ToolRegistry) List() []ToolDef {
	out := make([]ToolDef, len(r.ordered))
	copy(out, r.ordered)
	return out
}

// Get looks up a tool definition by name.
func (r *ToolRegistry) Get(name string) (ToolDef, bool) {
	d, ok := r.byName[name]
	return d, ok
}

// OpenAITools formats the registry as OpenAI function tool descriptors.
func (r *ToolRegistry) OpenAITools() []map[string]any {
	out := make([]map[string]any, 0, len(r.ordered))
	for _, d := range r.ordered {
		out = append(out, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        d.Name,
				"description": d.Description,
				"parameters":  d.Schema,
			},
		})
	}
	return out
}

var dsmlRE = regexp.MustCompile(`(?s)</?[｜|][^>]*DSML.*$`)
var dsmlPairedRE = regexp.MustCompile(`(?is)<[｜|][^>]*DSML[^>]*>.*?</[｜|][^>]*DSML[^>]*>`)

// StripDSML removes model-leaked <|...DSML or <｜DSML... markup from output text.
func StripDSML(s string) string {
	if !strings.Contains(s, "DSML") {
		return s
	}
	out := dsmlPairedRE.ReplaceAllString(s, "")
	if idx := dsmlRE.FindStringIndex(out); idx != nil {
		out = out[:idx[0]]
	}
	return out
}

func toolSearch(ctx context.Context, svc *organize.Service, args map[string]any) (any, bool, error) {
	q := strArg(args, "q")
	lim := intArg(args, "limit", 30)
	res, err := svc.Search(ctx, q, organize.SearchOptions{Limit: lim})
	return res, false, err
}

func toolListUnits(ctx context.Context, svc *organize.Service, args map[string]any) (any, bool, error) {
	f := organize.UnitFilter{
		Tags:   strSliceArg(args, "tags"),
		Kinds:  strSliceArg(args, "kind"),
		Status: strArg(args, "status"),
		Q:      strArg(args, "q"),
		Order:  strArg(args, "order"),
		Limit:  intArg(args, "limit", 60),
		Offset: intArg(args, "offset", 0),
	}
	if d, ok := floatArg(args, "days"); ok && d > 0 {
		f.Days = &d
	}
	if b, ok := boolArg(args, "mine"); ok && b {
		f.Mine = &b
	}
	res, err := svc.Query(ctx, f)
	return res, false, err
}

func toolGetUnit(ctx context.Context, svc *organize.Service, args map[string]any) (any, bool, error) {
	id, ok := int64Arg(args, "id")
	if !ok || id <= 0 {
		return nil, false, fmt.Errorf("%w: id required", organize.ErrInvalid)
	}
	depth := intArg(args, "depth", 1)
	withMsgs := true
	if b, ok := boolArg(args, "messages"); ok {
		withMsgs = b
	}
	u, err := svc.GetUnit(ctx, id, depth, withMsgs)
	if err != nil {
		return nil, false, err
	}
	if u == nil {
		return nil, false, organize.ErrNotFound
	}
	return u, false, nil
}

func toolGetMessages(ctx context.Context, svc *organize.Service, args map[string]any) (any, bool, error) {
	hours, ok := floatArg(args, "hours")
	if !ok || hours <= 0 {
		hours = 72
	}
	limit := max(1, min(200, intArg(args, "limit", 40)))
	since := time.Now().Unix() - int64(hours*3600)
	where := []string{"sent_at >= ?"}
	qArgs := []any{since}
	if src := strArg(args, "source"); src != "" {
		where = append(where, "source = ?")
		qArgs = append(qArgs, src)
	}
	if ch := strArg(args, "channel"); ch != "" {
		where = append(where, "(channel = ? OR channel_name LIKE ?)")
		qArgs = append(qArgs, ch, "%"+ch+"%")
	}
	if snd := strArg(args, "sender"); snd != "" {
		where = append(where, "(sender = ? OR sender_name LIKE ?)")
		qArgs = append(qArgs, snd, "%"+snd+"%")
	}
	qArgs = append(qArgs, limit)
	var out []map[string]any
	err := svc.Store().DB().Read(ctx, func(q sqlitedb.Querier) error {
		rows, err := sqlitedb.Query(ctx, q, `
			SELECT id, source, account, channel, channel_name, sender_name, sent_at, kind, text, priority
			FROM messages WHERE `+strings.Join(where, " AND ")+`
			ORDER BY sent_at DESC, id DESC LIMIT ?`, qArgs...)
		if err != nil {
			return err
		}
		out = make([]map[string]any, 0, len(rows))
		for _, r := range rows {
			out = append(out, map[string]any{
				"id": r.Int("id"), "source": r.Str("source"), "account": r.Str("account"),
				"channel": r.Str("channel"), "channel_name": r.Str("channel_name"),
				"sender_name": r.Str("sender_name"), "sent_at": r.Int("sent_at"),
				"kind": r.Str("kind"), "text": r.Str("text"), "priority": r.Str("priority"),
			})
		}
		return nil
	})
	return map[string]any{"messages": out}, false, err
}

func toolBrief(ctx context.Context, svc *organize.Service, args map[string]any) (any, bool, error) {
	days := intArg(args, "days", 7)
	md, err := Brief(ctx, svc, days, strSliceArg(args, "tags"))
	return map[string]any{"markdown": md}, false, err
}

func toolGetGraph(ctx context.Context, svc *organize.Service, args map[string]any) (any, bool, error) {
	f := organize.UnitFilter{
		Tags:   strSliceArg(args, "tags"),
		Kinds:  strSliceArg(args, "kind"),
		Status: strArg(args, "status"),
		Q:      strArg(args, "q"),
		Limit:  intArg(args, "limit", 120),
	}
	if d, ok := floatArg(args, "days"); ok && d > 0 {
		f.Days = &d
	}
	withCtx, _ := boolArg(args, "context")
	g, err := svc.Graph(ctx, f, withCtx)
	return g, false, err
}

func toolListTags(ctx context.Context, svc *organize.Service, args map[string]any) (any, bool, error) {
	var days *float64
	if d, ok := floatArg(args, "days"); ok && d > 0 {
		days = &d
	}
	tags, err := svc.TagCounts(ctx, days, strArg(args, "prefix"), nil, intArg(args, "limit", 100))
	return tags, false, err
}

func toolCreateUnit(ctx context.Context, svc *organize.Service, args map[string]any) (any, bool, error) {
	loc := time.FixedZone("LOCAL", 8*3600)
	if svc.Config() != nil {
		loc = time.FixedZone("LOCAL", svc.Config().TimezoneOffsetHours()*3600)
	}
	in := organize.CreateUnitInput{
		Kind:   strArg(args, "kind"),
		Title:  strArg(args, "title"),
		Origin: "agent",
		Tags:   strSliceArg(args, "tags"),
	}
	if s := strArg(args, "summary"); s != "" {
		in.Summary = &s
	}
	if p := strArg(args, "priority"); p != "" {
		in.Priority = &p
	}
	if d := strArg(args, "due"); d != "" {
		in.DueAt = organize.ISOToEpoch(d, loc)
	}
	if st := strArg(args, "start"); st != "" {
		in.StartAt = organize.ISOToEpoch(st, loc)
	}
	if e := strArg(args, "end"); e != "" {
		in.EndAt = organize.ISOToEpoch(e, loc)
	}
	if pid, ok := int64Arg(args, "parent_id"); ok && pid > 0 {
		in.ParentID = &pid
	}
	if fm, ok := boolArg(args, "for_me"); ok {
		in.ForMe = fm
	}
	uid, err := svc.CreateUnit(ctx, in)
	if err != nil {
		return nil, false, err
	}
	svc.Invalidate()
	u, err := svc.GetUnit(ctx, uid, 1, false)
	return u, true, err
}

func toolUpdateUnit(ctx context.Context, svc *organize.Service, args map[string]any) (any, bool, error) {
	id, ok := int64Arg(args, "id")
	if !ok || id <= 0 {
		return nil, false, fmt.Errorf("%w: id required", organize.ErrInvalid)
	}
	loc := time.FixedZone("LOCAL", 8*3600)
	if svc.Config() != nil {
		loc = time.FixedZone("LOCAL", svc.Config().TimezoneOffsetHours()*3600)
	}
	var patch organize.UnitPatch
	if v, has := args["title"]; has && v != nil {
		s := fmt.Sprint(v)
		patch.Title = &s
	}
	if v, has := args["summary"]; has && v != nil {
		s := fmt.Sprint(v)
		patch.Summary = &s
	}
	if v, has := args["kind"]; has && v != nil {
		s := fmt.Sprint(v)
		patch.Kind = &s
	}
	if v, has := args["status"]; has && v != nil {
		s := fmt.Sprint(v)
		patch.Status = &s
	}
	if v, has := args["priority"]; has {
		if v == nil {
			empty := ""
			patch.Priority = &empty
		} else {
			s := fmt.Sprint(v)
			patch.Priority = &s
		}
	}
	if v, has := args["due_at"]; has {
		if v == nil {
			patch.ClearDue = true
		} else if ts, ok := int64Arg(args, "due_at"); ok {
			patch.DueAt = &ts
		}
	} else if d := strArg(args, "due"); d != "" {
		patch.DueAt = organize.ISOToEpoch(d, loc)
	}
	if v, has := args["start_at"]; has {
		if v == nil {
			patch.ClearStart = true
		} else if ts, ok := int64Arg(args, "start_at"); ok {
			patch.StartAt = &ts
		}
	} else if s := strArg(args, "start"); s != "" {
		patch.StartAt = organize.ISOToEpoch(s, loc)
	}
	if v, has := args["end_at"]; has {
		if v == nil {
			patch.ClearEnd = true
		} else if ts, ok := int64Arg(args, "end_at"); ok {
			patch.EndAt = &ts
		}
	}
	if v, has := args["for_me"]; has {
		if v == nil {
			patch.ClearForMe = true
		} else if b, ok := v.(bool); ok {
			patch.ForMe = &b
		}
	}
	patch.AddTags = strSliceArg(args, "add_tags")
	patch.RemoveTags = strSliceArg(args, "remove_tags")
	if pid, ok := int64Arg(args, "parent_id"); ok && pid > 0 {
		patch.ParentID = &pid
	}
	if err := svc.UpdateUnit(ctx, id, patch); err != nil {
		return nil, false, err
	}
	svc.Invalidate()
	u, err := svc.GetUnit(ctx, id, 1, false)
	return u, true, err
}

func toolLinkUnits(ctx context.Context, svc *organize.Service, args map[string]any) (any, bool, error) {
	pid, ok1 := int64Arg(args, "parent_id")
	cid, ok2 := int64Arg(args, "child_id")
	if !ok1 || !ok2 || pid <= 0 || cid <= 0 {
		return nil, false, fmt.Errorf("%w: parent_id and child_id required", organize.ErrInvalid)
	}
	rel := strArg(args, "relation")
	ok, err := svc.Link(ctx, pid, cid, rel)
	if err != nil {
		return nil, false, err
	}
	if !ok {
		return nil, false, organize.ErrCycle
	}
	svc.Invalidate()
	return map[string]any{"ok": true, "parent_id": pid, "child_id": cid}, true, nil
}

func toolLinkUnitsBulk(ctx context.Context, svc *organize.Service, args map[string]any) (any, bool, error) {
	pid, ok := int64Arg(args, "parent_id")
	if !ok || pid <= 0 {
		return nil, false, fmt.Errorf("%w: parent_id required", organize.ErrInvalid)
	}
	rel := strArg(args, "relation")
	rawKids, _ := args["child_ids"].([]any)
	linked := 0
	var skipped []int64
	for _, rk := range rawKids {
		cid, ok := anyToInt64(rk)
		if !ok || cid <= 0 {
			continue
		}
		lok, err := svc.Link(ctx, pid, cid, rel)
		if err != nil {
			return nil, linked > 0, err
		}
		if lok {
			linked++
		} else {
			skipped = append(skipped, cid)
		}
	}
	if linked > 0 {
		svc.Invalidate()
	}
	return map[string]any{"ok": true, "parent_id": pid, "linked": linked, "skipped": skipped}, linked > 0, nil
}

func toolUnlinkUnits(ctx context.Context, svc *organize.Service, args map[string]any) (any, bool, error) {
	pid, ok1 := int64Arg(args, "parent_id")
	cid, ok2 := int64Arg(args, "child_id")
	if !ok1 || !ok2 || pid <= 0 || cid <= 0 {
		return nil, false, fmt.Errorf("%w: parent_id and child_id required", organize.ErrInvalid)
	}
	removed, err := svc.Unlink(ctx, pid, cid, strArg(args, "relation"))
	if err != nil {
		return nil, false, err
	}
	if removed {
		svc.Invalidate()
	}
	return map[string]any{"ok": true, "removed": removed}, removed, nil
}

func toolRenameTag(ctx context.Context, svc *organize.Service, args map[string]any) (any, bool, error) {
	oldTag := strArg(args, "old_tag")
	newTag := strArg(args, "new_tag")
	if oldTag == "" || newTag == "" {
		return nil, false, errors.New("old_tag and new_tag required")
	}
	n, err := svc.RenameTag(ctx, oldTag, newTag)
	if err != nil {
		return nil, false, err
	}
	if n > 0 {
		svc.Invalidate()
	}
	return map[string]any{"ok": true, "changed": n}, n > 0, nil
}

// AnnotateRefs recursively adds ref="[[u:<id>]]" and html_url="/unit/<id>" to unit maps.
func AnnotateRefs(v any) any {
	raw, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return v
	}
	return annotateGeneric(generic, false)
}

func annotateGeneric(v any, inUnitList bool) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = annotateGeneric(item, inUnitList)
		}
		return out
	case map[string]any:
		isUnit := inUnitList
		if _, hasID := x["id"]; hasID {
			if k, hasKind := x["kind"].(string); hasKind && organize.IsValidKind(k) {
				if _, hasTitle := x["title"]; hasTitle {
					isUnit = true
				}
			}
		}
		if isUnit {
			if id, ok := anyToInt64(x["id"]); ok && id > 0 {
				x["ref"] = fmt.Sprintf("[[u:%d]]", id)
				x["html_url"] = fmt.Sprintf("/unit/%d", id)
			}
		}
		for k, val := range x {
			childUnitList := k == "units" || k == "children" || k == "parents" || k == "nodes"
			x[k] = annotateGeneric(val, childUnitList)
		}
		return x
	default:
		return v
	}
}

func objSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}
func intProp(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}
func numProp(desc string) map[string]any {
	return map[string]any{"type": "number", "description": desc}
}
func boolProp(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}
func strArrProp(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}

func strArg(m map[string]any, k string) string {
	v, ok := m[k]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func intArg(m map[string]any, k string, def int) int {
	if n, ok := int64Arg(m, k); ok {
		return int(n)
	}
	return def
}

func int64Arg(m map[string]any, k string) (int64, bool) {
	v, ok := m[k]
	if !ok || v == nil {
		return 0, false
	}
	return anyToInt64(v)
}

func anyToInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		return int64(x), true
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	}
	return 0, false
}

func floatArg(m map[string]any, k string) (float64, bool) {
	v, ok := m[k]
	if !ok || v == nil {
		return 0, false
	}
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	}
	return 0, false
}

func boolArg(m map[string]any, k string) (bool, bool) {
	v, ok := m[k]
	if !ok || v == nil {
		return false, false
	}
	b, ok := v.(bool)
	return b, ok
}

func strSliceArg(m map[string]any, k string) []string {
	v, ok := m[k]
	if !ok || v == nil {
		return nil
	}
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case string:
		if strings.TrimSpace(x) == "" {
			return nil
		}
		return []string{strings.TrimSpace(x)}
	}
	return nil
}
