// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package server

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"infohub/go/internal/apps"
	"infohub/go/internal/organize"
)

const (
	// MaxBodyBytes caps standard JSON POST request bodies at 24 MiB.
	MaxBodyBytes = 24 << 20
	contentCSP   = "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https:; font-src 'self' data:; connect-src 'self'; frame-src 'self' blob: data:; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"
)

func setSecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", contentCSP)
}

func (a *App) securityMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w)
		if !a.hostAllowed(r.Host) {
			writeJSON(w, r, http.StatusForbidden, map[string]string{"error": "forbidden host"})
			return
		}
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete || r.Method == http.MethodPatch {
			if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
				if !a.originAllowed(origin, r.Host) {
					writeJSON(w, r, http.StatusForbidden, map[string]string{"error": "cross-origin request blocked"})
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func stripPort(hostport string) string {
	hostport = strings.TrimSpace(strings.ToLower(hostport))
	if hostport == "" {
		return ""
	}
	if strings.HasPrefix(hostport, "[") {
		if h, _, err := net.SplitHostPort(hostport); err == nil {
			return strings.Trim(strings.ToLower(h), "[]")
		}
		return strings.Trim(hostport, "[]")
	}
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.ToLower(h)
	}
	return hostport
}

func isLoopbackHost(h string) bool {
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// IsLoopbackBind reports whether bind only listens on loopback addresses.
func IsLoopbackBind(bind string) bool {
	h := stripPort(bind)
	if h == "" || h == "0.0.0.0" || h == "::" {
		return false
	}
	return isLoopbackHost(h)
}

func viewerHostAllowed(rawHost string) bool {
	h := stripPort(rawHost)
	if h == "" {
		return true
	}
	return isLoopbackHost(h)
}

func (a *App) hostAllowed(rawHost string) bool {
	h := stripPort(rawHost)
	if h == "" {
		return true
	}
	if isLoopbackHost(h) {
		return true
	}
	if a.bind != "" && h == stripPort(a.bind) && stripPort(a.bind) != "0.0.0.0" && stripPort(a.bind) != "::" {
		return true
	}
	for _, allowed := range a.allowedHosts {
		if strings.EqualFold(stripPort(allowed), h) || allowed == "*" {
			return true
		}
	}
	return false
}

func (a *App) originAllowed(origin, reqHost string) bool {
	if origin == "null" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	oh := stripPort(u.Host)
	rh := stripPort(reqHost)
	if oh == rh && a.hostAllowed(u.Host) {
		return true
	}
	for _, allowed := range a.allowedHosts {
		if strings.EqualFold(stripPort(allowed), oh) {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"encode failed"}`))
		return
	}
	writeRawJSON(w, r, status, raw)
}

func writeRawJSON(w http.ResponseWriter, r *http.Request, status int, raw []byte) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	if h.Get("Cache-Control") == "" {
		h.Set("Cache-Control", "no-store")
	}
	if len(raw) >= gzipMinBytes && r != nil && acceptsGzip(r) {
		h.Set("Content-Encoding", "gzip")
		h.Add("Vary", "Accept-Encoding")
		w.WriteHeader(status)
		if r.Method != http.MethodHead {
			_, _ = w.Write(gzipBytes(raw))
		}
		return
	}
	w.WriteHeader(status)
	if r == nil || r.Method != http.MethodHead {
		_, _ = w.Write(raw)
	}
}

func writeScopeForbidden(w http.ResponseWriter, r *http.Request, scope string) {
	writeJSON(w, r, http.StatusForbidden, map[string]any{
		"error": map[string]any{
			"code":    "forbidden",
			"message": "missing required scope: " + scope,
			"details": map[string]string{"required": scope},
		},
	})
}

func extractRequiredScope(msg string) string {
	const marker = `requires scope "`
	idx := strings.Index(msg, marker)
	if idx < 0 {
		return ""
	}
	rest := msg[idx+len(marker):]
	end := strings.IndexByte(rest, '"')
	if end <= 0 {
		return ""
	}
	return rest[:end]
}

func writeDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, organize.ErrNotFound), errors.Is(err, apps.ErrAgentNotFound):
		writeJSON(w, nil, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, organize.ErrCycle):
		writeJSON(w, nil, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, organize.ErrInvalid):
		writeJSON(w, nil, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, apps.ErrAgentForbidden):
		details := map[string]string{}
		if req := extractRequiredScope(err.Error()); req != "" {
			details["required"] = req
		}
		errObj := map[string]any{"code": "forbidden", "message": err.Error()}
		if len(details) > 0 {
			errObj["details"] = details
		}
		writeJSON(w, nil, http.StatusForbidden, map[string]any{"error": errObj})
	case errors.Is(err, apps.ErrAgentRateLimited):
		writeJSON(w, nil, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
	case errors.Is(err, apps.ErrAgentTooLarge):
		writeJSON(w, nil, http.StatusRequestEntityTooLarge, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, nil, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
}

func readJSONBody(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	if maxBytes <= 0 {
		maxBytes = MaxBodyBytes
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func safeNextPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.ContainsAny(s, "\\\r\n") {
		return "/"
	}
	return s
}

func (a *App) clientIP(r *http.Request) string {
	if a.Cfg != nil && a.Cfg.TrustForwardedFor() {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if first := strings.TrimSpace(strings.Split(xff, ",")[0]); first != "" {
				return first
			}
		}
	}
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && h != "" {
		return h
	}
	return r.RemoteAddr
}
