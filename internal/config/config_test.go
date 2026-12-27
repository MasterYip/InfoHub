// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLoadExampleYAML(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	examplePath := filepath.Join(root, "config", "hub.example.yaml")
	cfg, err := Load(examplePath, root)
	if err != nil {
		t.Fatalf("Load hub.example.yaml failed: %v", err)
	}
	if got := cfg.TimezoneOffsetHours(); got != 8 {
		t.Fatalf("timezone = %d, want 8", got)
	}
	if got := cfg.Bind(); got != "127.0.0.1" {
		t.Fatalf("bind = %q, want 127.0.0.1", got)
	}
	if got := cfg.Port(); got != 8765 {
		t.Fatalf("port = %d, want 8765", got)
	}
	absRoot, _ := filepath.Abs(root)
	wantDB := filepath.Join(absRoot, "data", "hub.db")
	if got := cfg.DBPath(); got != wantDB {
		t.Fatalf("DBPath = %q, want %q", got, wantDB)
	}
	if !cfg.GetBool("sources.lark.enabled", false) {
		t.Fatal("expected sources.lark.enabled=true")
	}
	if got := cfg.GetInt("sources.lark.calendar_days", 0); got != 7 {
		t.Fatalf("calendar_days = %d", got)
	}
	if got := cfg.GetString("ai.base_url", ""); got != "https://api.deepseek.com" {
		t.Fatalf("ai.base_url = %q", got)
	}
	if got := cfg.GetFloat("ai.daily_budget_usd", 0); got != 1.0 {
		t.Fatalf("ai.daily_budget_usd = %v", got)
	}
	if got := cfg.GetFloat("ai.price_usd_per_mtok.cache_read", 0); got != 0.03 {
		t.Fatalf("cache_read = %v", got)
	}
	rulesV, ok := cfg.Get("rules")
	if !ok {
		t.Fatal("missing rules")
	}
	rules, ok := rulesV.([]any)
	if !ok || len(rules) != 3 {
		t.Fatalf("rules len = %d, want 3 (%T)", len(rules), rulesV)
	}
	tagRulesV, ok := cfg.Get("organize.tag_rules")
	if !ok {
		t.Fatal("missing organize.tag_rules")
	}
	tagRules := tagRulesV.([]any)
	if len(tagRules) != 1 {
		t.Fatalf("tag_rules len = %d, want 1", len(tagRules))
	}
	tr0 := tagRules[0].(map[string]any)
	tags := tr0["tags"].([]any)
	if len(tags) != 1 || tags[0] != "type:homework" {
		t.Fatalf("tag_rules[0].tags = %#v, want [type:homework]", tags)
	}
	if accts, ok := cfg.Get("sources.lark.accounts"); !ok || len(accts.([]any)) != 2 {
		t.Fatalf("lark accounts = %#v", accts)
	}
	if got := cfg.GetStringSlice("ai.polish_policies"); !reflect.DeepEqual(got, []string{"watch", "store"}) {
		t.Fatalf("polish_policies = %v", got)
	}
	if len(EditableKeys) != 28 {
		t.Fatalf("EditableKeys count = %d, want 28", len(EditableKeys))
	}
}

func TestSettingsOverrideAndValidation(t *testing.T) {
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yamlPath := filepath.Join(cfgDir, "hub.local.yaml")
	if err := os.WriteFile(yamlPath, []byte("hub:\n  port: 9001\n  database: custom.db\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(yamlPath, tmp)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DBPath() != filepath.Join(tmp, "custom.db") {
		t.Fatalf("DBPath = %q", cfg.DBPath())
	}
	if _, err := cfg.SaveSettings(map[string]any{"hub.dashboard.port": 1234}); err == nil {
		t.Fatal("expected non-editable key error")
	}
	if _, err := cfg.SaveSettings(map[string]any{"ai.base_url": "ftp://bad.example"}); err == nil {
		t.Fatal("expected bad base_url error")
	}
	if _, err := cfg.SaveSettings(map[string]any{"hub.backup.interval_days": 0}); err == nil {
		t.Fatal("expected bad interval_days error")
	}
	if _, err := cfg.SaveSettings(map[string]any{
		"ai.enabled":          true,
		"ai.base_url":         "https://example.com/",
		"me.names":            "Alice, alice，Bob; \nCarol",
		"ark.url":             "https://ark.example.com/",
		"ark.project":         "proj_1.a",
		"ark.mentions":        true,
		"agent_tasks.enabled": true,
	}); err != nil {
		t.Fatalf("SaveSettings failed: %v", err)
	}
	cfg2, err := Load(yamlPath, tmp)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg2.GetBool("ai.enabled", false) {
		t.Fatal("ai.enabled override lost")
	}
	if cfg2.GetString("ai.base_url", "") != "https://example.com" {
		t.Fatalf("ai.base_url = %q", cfg2.GetString("ai.base_url", ""))
	}
	if names := cfg2.GetStringSlice("me.names"); !reflect.DeepEqual(names, []string{"Alice", "Bob", "Carol"}) {
		t.Fatalf("me.names = %v", names)
	}
	if cfg2.GetInt("ark.mentions_since", 0) == 0 {
		t.Fatal("expected ark.mentions_since to be set")
	}
	if cfg2.GetInt("agent_tasks.enabled_since", 0) == 0 {
		t.Fatal("expected agent_tasks.enabled_since to be set")
	}
	if cfg2.ArkTokenPath() != filepath.Join(tmp, "config", "ark-token.local.json") {
		t.Fatalf("ArkTokenPath = %q", cfg2.ArkTokenPath())
	}
	if cfg2.UsersFilePath() != filepath.Join(tmp, "config", "users.local.json") {
		t.Fatalf("UsersFilePath = %q", cfg2.UsersFilePath())
	}
}

func TestParseYAMLEdgeCases(t *testing.T) {
	src := `
# leading comment
quoted_num: "42"
quoted_bool: "true"
hash_in_str: "hello # world"
single: 'it''s ok'
neg: -7
hex: 0x10
nulls: [null, ~, ""]
nested_flow: {a: [1, 2], b: {c: true}}
multiline: [
  "one",
  "two",
]
same_indent_seq:
- first
- second
`
	m, err := ParseYAML([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if m["quoted_num"] != "42" || m["quoted_bool"] != "true" {
		t.Fatalf("quoted scalars converted: %#v %#v", m["quoted_num"], m["quoted_bool"])
	}
	if m["hash_in_str"] != "hello # world" || m["single"] != "it's ok" {
		t.Fatalf("quotes failed: %#v %#v", m["hash_in_str"], m["single"])
	}
	if m["neg"] != int64(-7) || m["hex"] != int64(16) {
		t.Fatalf("ints failed: %#v %#v", m["neg"], m["hex"])
	}
	if seq := m["same_indent_seq"].([]any); len(seq) != 2 || seq[0] != "first" {
		t.Fatalf("same_indent_seq = %#v", seq)
	}
	if ml := m["multiline"].([]any); len(ml) != 2 || ml[1] != "two" {
		t.Fatalf("multiline = %#v", ml)
	}
}
