// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package config

import (
	"encoding/json"
	"errors"
	"os"
	"time"
)

func statSig(path string) (mod time.Time, size int64) {
	if path == "" {
		return time.Time{}, 0
	}
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}, 0
	}
	return fi.ModTime(), fi.Size()
}

// readSettingsStrict distinguishes a missing settings file (no overrides) from
// read failures or invalid JSON. Errors never include file paths or contents.
func (c *Config) readSettingsStrict() (map[string]any, error) {
	if c == nil || c.SettingsPath == "" {
		return map[string]any{}, nil
	}
	b, err := os.ReadFile(c.SettingsPath)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, errors.New("config: settings file could not be read")
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil || out == nil {
		return nil, errors.New("config: settings file is invalid JSON")
	}
	return out, nil
}

// ReloadIfChanged reloads the YAML config and settings.local.json when either file's
// mtime or size has changed. Serialized with SaveSettings via fileMu so stale reloads
// can never overwrite newer saved values. Read or parse errors leave the previous
// in-memory config and cached signatures intact so the next tick retries cleanly.
func (c *Config) ReloadIfChanged() (bool, error) {
	if c == nil || c.Path == "" {
		return false, nil
	}
	c.fileMu.Lock()
	defer c.fileMu.Unlock()

	ym, ys := statSig(c.Path)
	sm, ss := statSig(c.SettingsPath)
	c.mu.RLock()
	unchanged := ym.Equal(c.yamlMod) && ys == c.yamlSize && sm.Equal(c.settingsMod) && ss == c.settingsSize
	c.mu.RUnlock()
	if unchanged {
		return false, nil
	}
	data, err := os.ReadFile(c.Path)
	if err != nil {
		return false, errors.New("config: yaml file could not be read")
	}
	yamlMap, err := ParseYAML(data)
	if err != nil {
		return false, errors.New("config: yaml file is invalid")
	}
	flat, err := c.readSettingsStrict()
	if err != nil {
		return false, err
	}
	merged := mergeMaps(Defaults(), yamlMap)
	if len(flat) > 0 {
		merged = mergeMaps(merged, nestFlat(flat))
	}
	merged["_path"] = c.Path
	if db := c.resolveFromMap(merged, "hub.database"); db != "" {
		setNested(merged, "hub.database", db)
	}
	c.mu.Lock()
	c.raw = merged
	c.yamlMod, c.yamlSize = ym, ys
	c.settingsMod, c.settingsSize = sm, ss
	c.mu.Unlock()
	return true, nil
}
