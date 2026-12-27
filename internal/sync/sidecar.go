// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package sync

import (
	"context"
	"fmt"
	stdsync "sync"

	"infohub/go/internal/config"
)

// SidecarError reports a structured error from an optional Python source sidecar.
type SidecarError struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	ExitCode int    `json:"exit_code,omitempty"`
}

func (e *SidecarError) Error() string {
	return fmt.Sprintf("source sidecar (%s): %s", e.Code, e.Message)
}

// SidecarSource describes an optional out-of-process source plugin registered
// at init time (so public builds can omit private source files cleanly).
type SidecarSource interface {
	Name() string
	Enabled() bool
	Doctor(ctx context.Context) (map[string]any, error)
	SyncIntoDB(ctx context.Context, configPath string) (map[string]any, error)
}

type sidecarFactory func(*config.Config) SidecarSource

var (
	sidecarMu        stdsync.RWMutex
	sidecarFactories []sidecarFactory
)

// RegisterSidecar registers an optional out-of-process source plugin factory.
func RegisterSidecar(fn func(*config.Config) SidecarSource) {
	if fn == nil {
		return
	}
	sidecarMu.Lock()
	sidecarFactories = append(sidecarFactories, fn)
	sidecarMu.Unlock()
}

// RegisteredSidecars instantiates every registered optional source plugin.
func RegisteredSidecars(cfg *config.Config) []SidecarSource {
	sidecarMu.RLock()
	factories := append([]sidecarFactory(nil), sidecarFactories...)
	sidecarMu.RUnlock()
	out := make([]SidecarSource, 0, len(factories))
	for _, fn := range factories {
		if s := fn(cfg); s != nil {
			out = append(out, s)
		}
	}
	return out
}
