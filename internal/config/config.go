// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// EditableKeys lists the 28 settings keys writable via SaveSettings.
var EditableKeys = []string{
	"hub.backup.enabled",
	"hub.backup.interval_days",
	"me.names",
	"hub.poll_minutes",
	"hub.retention_days",
	"apps.today_scope",
	"apps.reminders.enabled",
	"apps.reminders.toast",
	"apps.reminders.todo_lead_hours",
	"apps.reminders.event_lead_minutes",
	"organize.polish",
	"ai.enabled",
	"ai.model",
	"ai.base_url",
	"ai.api_key",
	"ai.daily_budget_usd",
	"ai.interval_minutes",
	"ai.policies",
	"ai.polish_policies",
	"segment_max_messages",
	"segment_gap_minutes",
	"agent_tasks.enabled",
	"agent_tasks.workspace",
	"agent_tasks.sandbox",
	"agent_tasks.codex_command",
	"ark.url",
	"ark.project",
	"ark.mentions",
}

var (
	editableSet = func() map[string]bool {
		m := make(map[string]bool, len(EditableKeys))
		for _, k := range EditableKeys {
			m[k] = true
		}
		return m
	}()
	namesSplitRE = regexp.MustCompile(`[,，;；\n]+`)
	arkProjectRE = regexp.MustCompile(`^[A-Za-z0-9_\-.]{1,100}$`)
)

// IsEditableKey reports whether key may be saved through SaveSettings.
func IsEditableKey(key string) bool { return editableSet[key] }

// Config holds merged InfoHub configuration (defaults -> YAML -> settings.local.json).
type Config struct {
	fileMu       sync.Mutex // serializes SaveSettings and ReloadIfChanged (lock order: fileMu -> mu)
	mu           sync.RWMutex
	raw          map[string]any
	Path         string
	RootDir      string
	SettingsPath string
	yamlMod      time.Time
	yamlSize     int64
	settingsMod  time.Time
	settingsSize int64
}

// Defaults returns a fresh copy of InfoHub's built-in defaults, including
// default config and policy defaults for configured sources.
func Defaults() map[string]any {
	return map[string]any{
		"hub": map[string]any{
			"timezone_offset_hours": int64(8), "poll_minutes": int64(5), "initial_backfill_hours": int64(24),
			"dashboard":      map[string]any{"bind": "127.0.0.1", "port": int64(8765), "allowed_hosts": []any{}, "tls_cert": "", "tls_key": ""},
			"viewer":         map[string]any{"enabled": false, "bind": "127.0.0.1", "port": int64(8766)},
			"auth":           map[string]any{"mode": "auto", "users_file": "config/users.local.json", "session_days": int64(30), "cookie_secure": false, "trust_forwarded_for": false},
			"database":       "data/hub.db",
			"backup":         map[string]any{"enabled": true, "interval_days": int64(7), "directory": "data/backups"},
			"retention_days": int64(90),
		},
		"me": map[string]any{"names": []any{}},
		"sources": map[string]any{
			"lark": map[string]any{
				"enabled": false, "cli": "lark-cli", "default_policy": "store",
				"accounts": []any{map[string]any{"name": "lark", "profile": nil}},
				"watch":    map[string]any{"channels": []any{}, "people": []any{}}, "digest_only": []any{},
				"ignore":        map[string]any{"channels": []any{}, "name_patterns": []any{}, "muted": true},
				"calendar_days": int64(7), "max_chats_per_poll": int64(60), "stop_after_quiet": int64(6), "parallel": int64(4),
			},
		},
		"rules": []any{},
		"policy_defaults": map[string]any{
			"mute_flag": "notify_on",
			"lark": []any{
				map[string]any{"when": map[string]any{"is_group": false}, "policy": "watch"},
				map[string]any{"when": map[string]any{"chat_mode": "topic"}, "policy": "watch"},
				map[string]any{"when": map[string]any{"name_matches": []any{"*课*", "*班*", "*class*", "*course*"}}, "policy": "watch"},
				map[string]any{"when": map[string]any{"muted": true}, "policy": "ignore"},
				map[string]any{"policy": "watch"},
			},
		},
		"segment_gap_minutes": int64(12), "segment_max_messages": int64(80),
		"organize": map[string]any{
			"rule_organizer": true, "rule_kinds_when_ai": []any{"todo", "event"}, "polish": true,
			"todo_keywords":        toAnySlice([]string{"作业", "截止", "DDL", "ddl", "deadline", "提交", "请于", "务必", "记得", "due", "todo", "TODO", "交给", "完成"}),
			"event_keywords":       toAnySlice([]string{"会议", "meeting", "组会", "讲座", "seminar", "答辩", "报告会", "活动", "面试", "开会", "talk"}),
			"announcement_markers": toAnySlice([]string{"@所有人", "@All", "【通知】", "通知", "公告", "notice"}),
			"tag_rules":            []any{},
		},
		"ai": map[string]any{
			"enabled": false, "provider": "openai_compatible", "base_url": "https://api.deepseek.com", "proxy": "direct",
			"model": "deepseek-flash", "api_key_env": "DEEPSEEK_API_KEY",
			"price_usd_per_mtok": map[string]any{"input": 0.3, "output": 1.2, "cache_read": 0.03},
			"effort":             "low", "max_tokens": int64(16000), "timeout_seconds": int64(180),
			"policies": []any{"watch"}, "min_messages": int64(2), "max_messages_per_call": int64(150),
			"daily_budget_usd": 1.0, "interval_minutes": int64(15), "max_jobs_per_run": int64(20),
			"polish_policies": []any{"watch", "store"}, "polish_batch": int64(25), "queue_for_agents": false,
		},
		"agent":       map[string]any{"command": "", "prompt": "agents/scheduled-run.md", "max_jobs": int64(30), "lease_minutes": int64(60)},
		"agent_tasks": map[string]any{"enabled": false, "enabled_since": int64(0), "workspace": "", "codex_command": "codex", "sandbox": "workspace-write", "timeout_seconds": int64(3600)},
		"ark": map[string]any{
			"url": "", "project": "", "mentions": false, "mentions_since": int64(0),
			"mention_settle_seconds": int64(90), "mention_organize_wait_seconds": int64(900),
			"proxy": "auto", "timeout_seconds": int64(20), "infohub_url": "",
		},
		"apps": map[string]any{
			"desktop":     map[string]any{"notifications": true, "mine_only": false, "poll_seconds": int64(5)},
			"today_scope": "mine",
			"reminders":   map[string]any{"enabled": true, "toast": true, "todo_lead_hours": int64(24), "event_lead_minutes": int64(60)},
			"views":       []any{},
		},
	}
}

// Load merges Defaults -> YAML at path -> rootDir/config/settings.local.json.
func Load(path, rootDir string) (*Config, error) {
	if rootDir == "" {
		if path != "" {
			abs, err := filepath.Abs(path)
			if err == nil {
				dir := filepath.Dir(abs)
				if filepath.Base(dir) == "config" {
					rootDir = filepath.Dir(dir)
				} else {
					rootDir = dir
				}
			}
		}
		if rootDir == "" {
			wd, err := os.Getwd()
			if err != nil {
				return nil, err
			}
			rootDir = wd
		}
	}
	if absRoot, err := filepath.Abs(rootDir); err == nil {
		rootDir = absRoot
	}
	if path == "" {
		path = filepath.Join(rootDir, "config", "hub.local.yaml")
	} else if !filepath.IsAbs(path) {
		path = filepath.Join(rootDir, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config not found: %s (copy config/hub.example.yaml to config/hub.local.yaml): %w", path, err)
	}
	yamlMap, err := ParseYAML(data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	settingsPath := filepath.Join(rootDir, "config", "settings.local.json")
	cfg := &Config{
		Path:         path,
		RootDir:      rootDir,
		SettingsPath: settingsPath,
	}
	merged := mergeMaps(Defaults(), yamlMap)
	flat, err := cfg.readSettingsStrict()
	if err != nil {
		return nil, err
	}
	if len(flat) > 0 {
		merged = mergeMaps(merged, nestFlat(flat))
	}
	merged["_path"] = path
	if db := cfg.resolveFromMap(merged, "hub.database"); db != "" {
		setNested(merged, "hub.database", db)
	}
	cfg.raw = merged
	cfg.yamlMod, cfg.yamlSize = statSig(path)
	cfg.settingsMod, cfg.settingsSize = statSig(settingsPath)
	return cfg, nil
}

// ReadSettings loads flat overrides from config/settings.local.json, returning an empty map if unavailable.
func (c *Config) ReadSettings() map[string]any {
	out, err := c.readSettingsStrict()
	if err != nil {
		return map[string]any{}
	}
	return out
}

// SaveSettings validates and atomically persists flat editable overrides, then
// updates the in-memory merged config.
func (c *Config) SaveSettings(patch map[string]any) (map[string]any, error) {
	c.fileMu.Lock()
	defer c.fileMu.Unlock()
	flat := make(map[string]any, len(patch))
	for k, v := range patch {
		flat[k] = v
	}
	for _, key := range []string{"ai.base_url", "ai.model", "ai.api_key"} {
		v, ok := flat[key]
		if !ok {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%s must be text", key)
		}
		s = strings.TrimSpace(s)
		if key != "ai.api_key" && s == "" {
			return nil, fmt.Errorf("%s cannot be empty", key)
		}
		flat[key] = s
	}
	if v, ok := flat["ai.base_url"]; ok {
		cleaned, err := cleanHTTPURL(v.(string), "API URL")
		if err != nil {
			return nil, err
		}
		flat["ai.base_url"] = cleaned
	}
	if raw, ok := flat["me.names"]; ok {
		names, err := cleanNames(raw)
		if err != nil {
			return nil, err
		}
		flat["me.names"] = names
	}
	var bad []string
	for k := range flat {
		if !editableSet[k] {
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return nil, fmt.Errorf("not editable: %s", strings.Join(bad, ", "))
	}
	if v, ok := flat["hub.backup.enabled"]; ok {
		if _, isBool := v.(bool); !isBool {
			return nil, errors.New("Backup enabled must be true or false")
		}
	}
	if v, ok := flat["hub.backup.interval_days"]; ok {
		days, ok := asStrictInt(v)
		if !ok || days < 1 || days > 3650 {
			return nil, errors.New("Backup interval must be a whole number of days from 1 to 3650")
		}
		flat["hub.backup.interval_days"] = days
	}
	existing, err := c.readSettingsStrict()
	if err != nil {
		return nil, err
	}
	data := make(map[string]any, len(existing)+len(flat)+2)
	for k, v := range existing {
		data[k] = v
	}
	for k, v := range flat {
		data[k] = v
	}
	if v, ok := flat["agent_tasks.codex_command"]; ok {
		s, isStr := v.(string)
		if !isStr || strings.ContainsAny(s, "\n\r\x00") {
			return nil, errors.New("Codex executable must be a command name or an absolute executable path")
		}
		s = strings.TrimSpace(s)
		if s == "" {
			s = "codex"
		}
		data["agent_tasks.codex_command"] = s
	}
	if v, ok := flat["agent_tasks.sandbox"]; ok {
		s, _ := v.(string)
		switch s {
		case "read-only", "workspace-write", "danger-full-access":
		default:
			return nil, errors.New("Unknown agent permission mode")
		}
	}
	if v, ok := flat["agent_tasks.enabled"]; ok {
		enabled, isBool := v.(bool)
		if !isBool {
			return nil, errors.New("Agent tasks enabled must be true or false")
		}
		prev, _ := existing["agent_tasks.enabled"].(bool)
		if enabled && !prev {
			data["agent_tasks.enabled_since"] = time.Now().Unix()
		}
	}
	if v, ok := flat["ark.url"]; ok {
		s, isStr := v.(string)
		if !isStr {
			return nil, errors.New("ARK server URL must be text")
		}
		cleaned, err := CleanArkURL(s)
		if err != nil {
			return nil, err
		}
		data["ark.url"] = cleaned
	}
	if v, ok := flat["ark.project"]; ok {
		if v == nil {
			data["ark.project"] = ""
		} else {
			s, isStr := v.(string)
			if !isStr {
				return nil, errors.New("ARK project id must be text")
			}
			cleaned, err := CleanArkProject(s)
			if err != nil {
				return nil, err
			}
			data["ark.project"] = cleaned
		}
	}
	if v, ok := flat["ark.mentions"]; ok {
		enabled, isBool := v.(bool)
		if !isBool {
			return nil, errors.New("@ARK from my chats must be true or false")
		}
		prev, _ := existing["ark.mentions"].(bool)
		if enabled && !prev {
			data["ark.mentions_since"] = time.Now().Unix()
		}
	}
	if v, ok := flat["agent_tasks.workspace"]; ok {
		s, isStr := v.(string)
		if !isStr {
			return nil, errors.New("Agent workspace must be a directory path")
		}
		s = strings.TrimSpace(s)
		if s != "" {
			if !filepath.IsAbs(s) {
				return nil, errors.New("Agent workspace must be an existing absolute directory")
			}
			fi, err := os.Stat(s)
			if err != nil || !fi.IsDir() {
				return nil, errors.New("Agent workspace must be an existing absolute directory")
			}
		}
		data["agent_tasks.workspace"] = s
	}

	dir := filepath.Dir(c.SettingsPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	encoded, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, filepath.Base(c.SettingsPath)+".*.tmp")
	if err != nil {
		return nil, err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, err
	}
	if _, err := f.Write(encoded); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, c.SettingsPath); err != nil {
		return nil, err
	}
	cleanup = false
	sm, ss := statSig(c.SettingsPath)
	c.mu.Lock()
	c.raw = mergeMaps(c.raw, nestFlat(data))
	c.settingsMod, c.settingsSize = sm, ss
	c.mu.Unlock()
	return data, nil
}

// CleanArkURL validates an ARK server URL (empty allowed).
func CleanArkURL(value string) (string, error) {
	value = strings.TrimRight(strings.TrimSpace(value), "/")
	if value == "" {
		return "", nil
	}
	return cleanHTTPURL(value, "ARK server URL")
}

// CleanArkProject validates an ARK project ID (empty allowed).
func CleanArkProject(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value != "" && !arkProjectRE.MatchString(value) {
		return "", errors.New("ARK project id may contain letters, digits, '-', '_' and '.' only")
	}
	return value, nil
}

func cleanHTTPURL(raw, label string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%s must be an http(s) address without credentials, query or fragment", label)
	}
	return raw, nil
}

func cleanNames(raw any) ([]string, error) {
	var parts []string
	switch v := raw.(type) {
	case string:
		parts = namesSplitRE.Split(v, -1)
	case []string:
		parts = v
	case []any:
		parts = make([]string, 0, len(v))
		for _, item := range v {
			parts = append(parts, fmt.Sprint(item))
		}
	default:
		return nil, errors.New("My names must be a list of names")
	}
	out := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, p := range parts {
		name := strings.TrimSpace(p)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if !seen[key] {
			seen[key] = true
			out = append(out, name)
		}
	}
	return out, nil
}

// Map returns a deep copy of the merged config map.
func (c *Config) Map() map[string]any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return deepCloneMap(c.raw)
}

// Get retrieves a dotted key from the merged config.
func (c *Config) Get(dotted string) (any, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var cur any = c.raw
	for _, part := range strings.Split(dotted, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, ok := m[part]
		if !ok {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

// GetString returns the string value at dotted, or def.
func (c *Config) GetString(dotted, def string) string {
	v, ok := c.Get(dotted)
	if !ok || v == nil {
		return def
	}
	s, ok := v.(string)
	if !ok {
		return def
	}
	return s
}

// GetInt returns the integer value at dotted, or def.
func (c *Config) GetInt(dotted string, def int) int {
	v, ok := c.Get(dotted)
	if !ok || v == nil {
		return def
	}
	n, ok := asInt(v)
	if !ok {
		return def
	}
	return int(n)
}

// GetFloat returns the float64 value at dotted, or def.
func (c *Config) GetFloat(dotted string, def float64) float64 {
	v, ok := c.Get(dotted)
	if !ok || v == nil {
		return def
	}
	switch x := v.(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	}
	return def
}

// GetBool returns the boolean value at dotted, or def.
func (c *Config) GetBool(dotted string, def bool) bool {
	v, ok := c.Get(dotted)
	if !ok || v == nil {
		return def
	}
	b, ok := v.(bool)
	if !ok {
		return def
	}
	return b
}

// GetStringSlice returns string elements at dotted.
func (c *Config) GetStringSlice(dotted string) []string {
	v, ok := c.Get(dotted)
	if !ok || v == nil {
		return nil
	}
	switch s := v.(type) {
	case []string:
		return slices.Clone(s)
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			} else if item != nil {
				out = append(out, fmt.Sprint(item))
			}
		}
		return out
	}
	return nil
}

// ResolvePath resolves p against RootDir when relative.
func (c *Config) ResolvePath(p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(c.RootDir, p)
}

// DBPath returns the resolved SQLite database file path.
func (c *Config) DBPath() string {
	return c.ResolvePath(c.GetString("hub.database", "data/hub.db"))
}

// ArkTokenPath returns config/ark-token.local.json under RootDir.
func (c *Config) ArkTokenPath() string {
	return filepath.Join(c.RootDir, "config", "ark-token.local.json")
}

// UsersFilePath returns the resolved users/tokens JSON path.
func (c *Config) UsersFilePath() string {
	return c.ResolvePath(c.GetString("hub.auth.users_file", "config/users.local.json"))
}

// TimezoneOffsetHours returns hub.timezone_offset_hours (default 8).
func (c *Config) TimezoneOffsetHours() int { return c.GetInt("hub.timezone_offset_hours", 8) }

// Bind returns hub.dashboard.bind (default 127.0.0.1).
func (c *Config) Bind() string { return c.GetString("hub.dashboard.bind", "127.0.0.1") }

// Port returns hub.dashboard.port (default 8765).
func (c *Config) Port() int { return c.GetInt("hub.dashboard.port", 8765) }

// AllowedHosts returns hub.dashboard.allowed_hosts.
func (c *Config) AllowedHosts() []string { return c.GetStringSlice("hub.dashboard.allowed_hosts") }

// TLSCert returns hub.dashboard.tls_cert.
func (c *Config) TLSCert() string { return c.GetString("hub.dashboard.tls_cert", "") }

// TLSKey returns hub.dashboard.tls_key.
func (c *Config) TLSKey() string { return c.GetString("hub.dashboard.tls_key", "") }

// AuthMode returns hub.auth.mode ("auto", "on", or "off").
func (c *Config) AuthMode() string { return c.GetString("hub.auth.mode", "auto") }

// SessionDays returns hub.auth.session_days (default 30).
func (c *Config) SessionDays() int { return c.GetInt("hub.auth.session_days", 30) }

// CookieSecure returns hub.auth.cookie_secure.
func (c *Config) CookieSecure() bool { return c.GetBool("hub.auth.cookie_secure", false) }

// TrustForwardedFor returns hub.auth.trust_forwarded_for.
func (c *Config) TrustForwardedFor() bool { return c.GetBool("hub.auth.trust_forwarded_for", false) }

// BackupEnabled returns hub.backup.enabled (default true).
func (c *Config) BackupEnabled() bool { return c.GetBool("hub.backup.enabled", true) }

// BackupIntervalDays returns hub.backup.interval_days (default 7).
func (c *Config) BackupIntervalDays() int { return c.GetInt("hub.backup.interval_days", 7) }

// BackupDir returns the resolved backup base directory.
func (c *Config) BackupDir() string {
	return c.ResolvePath(c.GetString("hub.backup.directory", "data/backups"))
}

// RetentionDays returns hub.retention_days (default 90).
func (c *Config) RetentionDays() int { return c.GetInt("hub.retention_days", 90) }

func (c *Config) resolveFromMap(m map[string]any, dotted string) string {
	var cur any = m
	for _, part := range strings.Split(dotted, ".") {
		nextMap, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = nextMap[part]
	}
	s, ok := cur.(string)
	if !ok || s == "" {
		return ""
	}
	if filepath.IsAbs(s) {
		return s
	}
	return filepath.Join(c.RootDir, s)
}

func mergeMaps(base, extra map[string]any) map[string]any {
	out := deepCloneMap(base)
	for k, v := range extra {
		if em, ok := v.(map[string]any); ok {
			if bm, ok2 := out[k].(map[string]any); ok2 {
				out[k] = mergeMaps(bm, em)
				continue
			}
		}
		out[k] = deepCloneAny(v)
	}
	return out
}

func nestFlat(flat map[string]any) map[string]any {
	out := map[string]any{}
	for key, val := range flat {
		parts := strings.Split(key, ".")
		node := out
		for _, p := range parts[:len(parts)-1] {
			sub, ok := node[p].(map[string]any)
			if !ok {
				sub = map[string]any{}
				node[p] = sub
			}
			node = sub
		}
		node[parts[len(parts)-1]] = deepCloneAny(val)
	}
	return out
}

func setNested(m map[string]any, dotted string, val any) {
	parts := strings.Split(dotted, ".")
	node := m
	for _, p := range parts[:len(parts)-1] {
		sub, ok := node[p].(map[string]any)
		if !ok {
			sub = map[string]any{}
			node[p] = sub
		}
		node = sub
	}
	node[parts[len(parts)-1]] = val
}

func deepCloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCloneAny(v)
	}
	return out
}

func deepCloneAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return deepCloneMap(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = deepCloneAny(item)
		}
		return out
	case []string:
		return slices.Clone(x)
	default:
		return v
	}
}

func toAnySlice(items []string) []any {
	out := make([]any, len(items))
	for i, s := range items {
		out[i] = s
	}
	return out
}

func asInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		return int64(x), true
	}
	return 0, false
}

func asStrictInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		if float64(int64(x)) == x {
			return int64(x), true
		}
	}
	return 0, false
}
