// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package stream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestHubDropsSlowSubscriber(t *testing.T) {
	h := NewHub()
	ch, unsub := h.Subscribe(1)
	defer unsub()

	h.Publish(Event{Name: "update", Data: []byte("one")})
	h.Publish(Event{Name: "update", Data: []byte("two")})
	if h.Subscribers() != 0 {
		t.Fatalf("slow subscriber should be dropped, count=%d", h.Subscribers())
	}
	e1, ok := <-ch
	if !ok || string(e1.Data) != "one" {
		t.Fatalf("first event = (%+v, %v)", e1, ok)
	}
	if _, ok := <-ch; ok {
		t.Fatal("expected dropped channel to be closed")
	}
	h.Close()
	late, lateUnsub := h.Subscribe(4)
	defer lateUnsub()
	if _, ok := <-late; ok {
		t.Fatal("expected closed channel when subscribing after Close")
	}
}

func TestServeSSEEventsHeartbeatAndNoLeak(t *testing.T) {
	before := runtime.NumGoroutine()
	h := NewHub()
	ch, unsub := h.Subscribe(8)
	defer unsub()

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/events", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	done := make(chan error, 1)
	go func() {
		done <- ServeSSE(rec, req, h, ch, 25*time.Millisecond, time.Second)
	}()

	time.Sleep(45 * time.Millisecond)
	h.Publish(Event{Name: "sync", Data: []byte("line1\nline2")})
	time.Sleep(25 * time.Millisecond)
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("ServeSSE err = %v, want context.Canceled", err)
	}

	body := rec.Body.String()
	if !strings.Contains(body, ": keepalive\n\n") {
		t.Fatalf("missing keepalive in %q", body)
	}
	if !strings.Contains(body, "event: sync\ndata: line1\ndata: line2\n\n") {
		t.Fatalf("missing multiline event in %q", body)
	}
	h.Close()
	time.Sleep(20 * time.Millisecond)
	after := runtime.NumGoroutine()
	if after > before+1 {
		t.Fatalf("goroutine leak: before=%d after=%d", before, after)
	}
}
