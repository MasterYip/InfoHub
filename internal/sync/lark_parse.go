// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package sync

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"infohub/go/internal/config"
	"infohub/go/internal/store"
)

// LarkError reports a structured failure from lark-cli.
type LarkError struct {
	Message  string
	ExitCode int
}

func (e *LarkError) Error() string { return e.Message }

// LarkAccount represents one sources.lark.accounts[] entry.
type LarkAccount struct {
	Name     string
	Profile  string
	OwnerID  string
	Calendar bool
}

// LarkChat mirrors a chat entry returned by `lark-cli im +chat-list`.
type LarkChat struct {
	ChatID   string `json:"chat_id"`
	Name     string `json:"name"`
	ChatMode string `json:"chat_mode"`
}

// LarkSender mirrors the sender field of a Lark message.
type LarkSender struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// LarkMessage mirrors a message returned by `lark-cli im +chat-messages-list`.
type LarkMessage struct {
	MessageID      string     `json:"message_id"`
	CreateTime     string     `json:"create_time"`
	MsgType        string     `json:"msg_type"`
	Content        string     `json:"content"`
	Deleted        bool       `json:"deleted"`
	ReplyTo        string     `json:"reply_to"`
	MessageAppLink string     `json:"message_app_link"`
	Sender         LarkSender `json:"sender"`
}

// ResolveLarkCLI locates lark-cli, preferring the native Windows binary under
// node_modules when running on Windows to avoid spawning a console wrapper.
func ResolveLarkCLI(cfg *config.Config) string {
	exe := "lark-cli"
	root := ""
	if cfg != nil {
		exe = cfg.GetString("sources.lark.cli", "lark-cli")
		root = cfg.RootDir
	}
	if exe == "lark-cli" && root != "" {
		if runtime.GOOS == "windows" {
			native := filepath.Join(root, "node_modules", "@larksuite", "cli", "bin", "lark-cli.exe")
			if fi, err := os.Stat(native); err == nil && !fi.IsDir() {
				return native
			}
			localCmd := filepath.Join(root, "node_modules", ".bin", "lark-cli.cmd")
			if fi, err := os.Stat(localCmd); err == nil && !fi.IsDir() {
				return localCmd
			}
		} else {
			local := filepath.Join(root, "node_modules", ".bin", "lark-cli")
			if fi, err := os.Stat(local); err == nil && !fi.IsDir() {
				return local
			}
		}
	}
	return exe
}

// ParseLarkAccounts extracts configured Lark/Feishu accounts.
func ParseLarkAccounts(cfg *config.Config) []LarkAccount {
	if cfg == nil {
		return nil
	}
	raw, ok := cfg.Get("sources.lark.accounts")
	if !ok {
		return []LarkAccount{{Name: "lark", Calendar: true}}
	}
	list, ok := raw.([]any)
	if !ok {
		return []LarkAccount{{Name: "lark", Calendar: true}}
	}
	out := make([]LarkAccount, 0, len(list))
	for _, it := range list {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		name := asString(m["name"])
		if name == "" {
			name = "lark"
		}
		cal := true
		if v, exists := m["calendar"]; exists {
			cal = asBool(v)
		}
		out = append(out, LarkAccount{
			Name:     name,
			Profile:  asString(m["profile"]),
			OwnerID:  asString(m["owner_id"]),
			Calendar: cal,
		})
	}
	return out
}

// ParseLarkChatsJSON parses the JSON output of `lark-cli im +chat-list`.
func ParseLarkChatsJSON(raw []byte) ([]LarkChat, error) {
	var env struct {
		OK   *bool `json:"ok"`
		Data struct {
			Chats []LarkChat `json:"chats"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	return env.Data.Chats, nil
}

// ParseLarkMessagesJSON parses the JSON output of `lark-cli im +chat-messages-list`.
func ParseLarkMessagesJSON(raw []byte) ([]LarkMessage, error) {
	var env struct {
		OK   *bool `json:"ok"`
		Data struct {
			Messages []LarkMessage `json:"messages"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	return env.Data.Messages, nil
}

// ParseLarkOwnerJSON extracts data.user.open_id from `lark-cli contact +get-user`.
func ParseLarkOwnerJSON(raw []byte) (string, error) {
	var env struct {
		Data struct {
			User struct {
				OpenID string `json:"open_id"`
			} `json:"user"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return "", err
	}
	return env.Data.User.OpenID, nil
}

// ParseLarkTimestamp parses Lark CLI datetime strings, epoch seconds/millis, or RFC3339.
func ParseLarkTimestamp(value string, tz *time.Location) (int64, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, errors.New("empty timestamp")
	}
	if tz == nil {
		tz = time.UTC
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, value, tz); err == nil {
			return t.Unix(), nil
		}
	}
	if n, err := strconv.ParseInt(value, 10, 64); err == nil {
		if n > 100_000_000_000 {
			n /= 1000
		}
		return n, nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, value); err == nil {
			return t.Unix(), nil
		}
		if t, err := time.ParseInLocation(layout, value, tz); err == nil {
			return t.Unix(), nil
		}
	}
	return 0, fmt.Errorf("unrecognized timestamp %q", value)
}

// ParseLarkEventsJSON parses the JSON output of `lark-cli calendar +agenda`.
func ParseLarkEventsJSON(raw []byte, tz *time.Location) ([]store.EventInput, error) {
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	var list []map[string]any
	if err := json.Unmarshal(env.Data, &list); err != nil {
		var wrap struct {
			Events []map[string]any `json:"events"`
			Items  []map[string]any `json:"items"`
		}
		if err2 := json.Unmarshal(env.Data, &wrap); err2 == nil {
			if len(wrap.Events) > 0 {
				list = wrap.Events
			} else {
				list = wrap.Items
			}
		}
	}
	out := make([]store.EventInput, 0, len(list))
	for i, e := range list {
		key := asString(e["event_id"])
		if key == "" {
			key = asString(e["id"])
		}
		if key == "" {
			key = strconv.Itoa(i)
		}
		title := asString(e["summary"])
		if title == "" {
			title = asString(e["title"])
		}
		if title == "" {
			title = "(no title)"
		}
		startAt := parseEventTime(e["start_time"], tz)
		if startAt == 0 {
			startAt = parseEventTime(e["start"], tz)
		}
		endVal := parseEventTime(e["end_time"], tz)
		if endVal == 0 {
			endVal = parseEventTime(e["end"], tz)
		}
		var endPtr *int64
		if endVal > 0 {
			endPtr = &endVal
		}
		loc := ""
		switch lv := e["location"].(type) {
		case map[string]any:
			loc = asString(lv["name"])
		case string:
			loc = lv
		}
		out = append(out, store.EventInput{
			ItemKey:  key,
			Title:    title,
			StartAt:  startAt,
			EndAt:    endPtr,
			Location: loc,
			Link:     asString(e["app_link"]),
		})
	}
	return out, nil
}

func parseEventTime(v any, tz *time.Location) int64 {
	if m, ok := v.(map[string]any); ok {
		for _, k := range []string{"timestamp", "date_time", "date"} {
			if s := asString(m[k]); s != "" {
				if ts, err := ParseLarkTimestamp(s, tz); err == nil {
					return ts
				}
			}
		}
		return 0
	}
	if s := asString(v); s != "" {
		if ts, err := ParseLarkTimestamp(s, tz); err == nil {
			return ts
		}
	}
	return 0
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
