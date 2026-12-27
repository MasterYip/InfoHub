// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	gzipMinBytes  = 1024
	cacheMaxItems = 256
)

var gzipPool = sync.Pool{
	New: func() any {
		gw, _ := gzip.NewWriterLevel(io.Discard, 5)
		return gw
	},
}

func gzipBytes(src []byte) []byte {
	var buf bytes.Buffer
	gw := gzipPool.Get().(*gzip.Writer)
	gw.Reset(&buf)
	_, _ = gw.Write(src)
	_ = gw.Close()
	gzipPool.Put(gw)
	return buf.Bytes()
}

func makeETag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:12]) + `"`
}

func acceptsGzip(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept-Encoding"), "gzip")
}

func etagMatches(header, etag string) bool {
	if header == "" || etag == "" {
		return false
	}
	if strings.TrimSpace(header) == "*" {
		return true
	}
	for _, part := range strings.Split(header, ",") {
		cand := strings.TrimSpace(part)
		cand = strings.TrimPrefix(cand, "W/")
		if cand == etag {
			return true
		}
	}
	return false
}

type cacheEntry struct {
	body        []byte
	gzipBody    []byte
	etag        string
	contentType string
	writeGen    uint64
	date        string
	builtAt     time.Time
}

type inflightCall struct {
	wg    sync.WaitGroup
	entry *cacheEntry
	err   error
}

// responseCache implements ARK-style coalescing single-flight HTTP response caching
// keyed by route + query + store WriteGen + local date.
type responseCache struct {
	mu       sync.Mutex
	entries  map[string]*cacheEntry
	inflight map[string]*inflightCall
	lastGen  uint64
	lastDate string
}

func newResponseCache() *responseCache {
	return &responseCache{
		entries:  map[string]*cacheEntry{},
		inflight: map[string]*inflightCall{},
	}
}

func (c *responseCache) getOrBuild(key string, writeGen uint64, localDate string, contentType string, build func() ([]byte, error)) (*cacheEntry, error) {
	c.mu.Lock()
	if writeGen != c.lastGen || localDate != c.lastDate {
		clear(c.entries)
		c.lastGen = writeGen
		c.lastDate = localDate
	}
	if ent, ok := c.entries[key]; ok && ent.writeGen == writeGen && ent.date == localDate {
		c.mu.Unlock()
		return ent, nil
	}
	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		call.wg.Wait()
		return call.entry, call.err
	}
	call := &inflightCall{}
	call.wg.Add(1)
	c.inflight[key] = call
	c.mu.Unlock()

	raw, err := build()
	var ent *cacheEntry
	if err == nil {
		ent = &cacheEntry{
			body:        raw,
			etag:        makeETag(raw),
			contentType: contentType,
			writeGen:    writeGen,
			date:        localDate,
			builtAt:     time.Now(),
		}
		if len(raw) >= gzipMinBytes {
			ent.gzipBody = gzipBytes(raw)
		}
	}

	c.mu.Lock()
	delete(c.inflight, key)
	if err == nil && ent != nil && writeGen == c.lastGen && localDate == c.lastDate {
		if len(c.entries) >= cacheMaxItems {
			// Evict one arbitrary entry to keep memory strictly bounded.
			for k := range c.entries {
				delete(c.entries, k)
				break
			}
		}
		c.entries[key] = ent
	}
	call.entry = ent
	call.err = err
	call.wg.Done()
	c.mu.Unlock()
	return ent, err
}

func (c *responseCache) clear() {
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
}

func serveEntry(w http.ResponseWriter, r *http.Request, ent *cacheEntry, cacheControl string) {
	if cacheControl == "" {
		cacheControl = "private, no-cache"
	}
	h := w.Header()
	h.Set("Content-Type", ent.contentType)
	h.Set("ETag", ent.etag)
	h.Set("Cache-Control", cacheControl)
	if len(ent.gzipBody) > 0 {
		h.Add("Vary", "Accept-Encoding")
	}
	if etagMatches(r.Header.Get("If-None-Match"), ent.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if len(ent.gzipBody) > 0 && acceptsGzip(r) {
		h.Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(ent.gzipBody)
		}
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(ent.body)
	}
}

func writeCachedJSON(a *App, w http.ResponseWriter, r *http.Request, build func() (any, error)) {
	gen := uint64(0)
	if a.Store != nil {
		gen = a.Store.WriteGen()
	}
	localDate := a.localDate()
	key := r.URL.Path + "?" + r.URL.RawQuery
	ent, err := a.cache.getOrBuild(key, gen, localDate, "application/json; charset=utf-8", func() ([]byte, error) {
		v, err := build()
		if err != nil {
			return nil, err
		}
		return json.Marshal(v)
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	serveEntry(w, r, ent, "private, no-cache")
}
