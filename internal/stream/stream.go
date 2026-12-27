// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package stream provides a bounded pub/sub Hub and zero-leak SSE writer.
package stream

import (
	"bytes"
	"errors"
	"net/http"
	"sync"
	"time"
)

const (
	defaultBuffer       = 32
	defaultHeartbeat    = 15 * time.Second
	defaultWriteTimeout = 10 * time.Second
)

// Event is one SSE message. An empty Name emits a data-only event.
type Event struct {
	Name string
	Data []byte
}

// Hub fans events out to subscribers of a single topic without blocking.
type Hub struct {
	mu       sync.Mutex
	subs     map[chan Event]struct{}
	closed   chan struct{}
	isClosed bool
	once     sync.Once
}

// NewHub returns an open Hub.
func NewHub() *Hub {
	return &Hub{
		subs:   map[chan Event]struct{}{},
		closed: make(chan struct{}),
	}
}

// Subscribe registers a subscriber with a bounded buffer and returns its
// receive channel plus an idempotent unsubscribe function.
func (h *Hub) Subscribe(buffer int) (<-chan Event, func()) {
	if buffer <= 0 {
		buffer = defaultBuffer
	}
	ch := make(chan Event, buffer)
	h.mu.Lock()
	if h.isClosed {
		h.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if _, ok := h.subs[ch]; ok {
			delete(h.subs, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
}

// Publish delivers e to every subscriber; slow subscribers with full buffers
// are dropped and closed rather than blocking the publisher.
func (h *Hub) Publish(e Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.isClosed {
		return
	}
	for ch := range h.subs {
		select {
		case ch <- e:
		default:
			delete(h.subs, ch)
			close(ch)
		}
	}
}

// Subscribers returns the current subscriber count.
func (h *Hub) Subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// Close closes Done and disconnects all active subscribers.
func (h *Hub) Close() {
	h.once.Do(func() {
		h.mu.Lock()
		h.isClosed = true
		for ch := range h.subs {
			delete(h.subs, ch)
			close(ch)
		}
		h.mu.Unlock()
		close(h.closed)
	})
}

// Done is closed when Close is called.
func (h *Hub) Done() <-chan struct{} { return h.closed }

// ErrNoFlush is returned when ResponseWriter cannot flush streaming responses.
var ErrNoFlush = errors.New("stream: response writer cannot flush")

// ServeSSE streams events from ch as text/event-stream on the caller's
// goroutine until the client disconnects, hub closes, or ch closes.
func ServeSSE(w http.ResponseWriter, r *http.Request, hub *Hub, ch <-chan Event, heartbeat, writeTimeout time.Duration) error {
	if heartbeat <= 0 {
		heartbeat = defaultHeartbeat
	}
	if writeTimeout <= 0 {
		writeTimeout = defaultWriteTimeout
	}
	rc := http.NewResponseController(w)
	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream; charset=utf-8")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Accel-Buffering", "no")
	hdr.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if err := rc.Flush(); err != nil {
		return ErrNoFlush
	}
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	write := func(b []byte) error {
		_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout))
		if _, err := w.Write(b); err != nil {
			return err
		}
		return rc.Flush()
	}
	for {
		select {
		case <-r.Context().Done():
			return r.Context().Err()
		case <-hub.Done():
			return nil
		case <-tick.C:
			if err := write([]byte(": keepalive\n\n")); err != nil {
				return err
			}
		case e, ok := <-ch:
			if !ok {
				return nil
			}
			if err := write(formatSSE(e)); err != nil {
				return err
			}
		}
	}
}

func formatSSE(e Event) []byte {
	var b bytes.Buffer
	if e.Name != "" {
		b.WriteString("event: ")
		b.WriteString(e.Name)
		b.WriteByte('\n')
	}
	if len(e.Data) == 0 {
		b.WriteString("data: \n\n")
		return b.Bytes()
	}
	for line := range bytes.SplitSeq(e.Data, []byte{'\n'}) {
		b.WriteString("data: ")
		b.Write(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	return b.Bytes()
}
