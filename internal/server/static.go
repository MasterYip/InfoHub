// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package server

import (
	"html"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"

	"infohub/go/internal/webui"
)

var (
	assetRefRE = regexp.MustCompile(`((?:href|src)=["'])(\.?/(?:css|js|vendor|logo\.svg|logo\.png)[^"'?#]*)(["'])`)
)

func rewriteHTML(raw []byte, version string, viewerJSON string) []byte {
	s := string(raw)
	meta := `<meta name="infohub-build" content="` + html.EscapeString(version) + `">`
	if viewerJSON != "" {
		safeJSON := strings.ReplaceAll(viewerJSON, "</", `<\/`)
		meta += `<script>window.__INFOHUB_VIEWER__=` + safeJSON + `;</script>`
	}
	if idx := strings.Index(strings.ToLower(s), "<head>"); idx >= 0 {
		pos := idx + len("<head>")
		s = s[:pos] + "\n  " + meta + s[pos:]
	} else {
		s = meta + "\n" + s
	}
	s = assetRefRE.ReplaceAllString(s, "${1}${2}?v="+version+"${3}")
	return []byte(s)
}

func contentTypeForAsset(rel string) string {
	ext := strings.ToLower(path.Ext(rel))
	switch ext {
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".html":
		return "text/html; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".json":
		return "application/json; charset=utf-8"
	case ".woff2":
		return "font/woff2"
	case ".woff":
		return "font/woff"
	case ".ico":
		return "image/x-icon"
	default:
		if mt := mime.TypeByExtension(ext); mt != "" {
			return mt
		}
		return "application/octet-stream"
	}
}

func isCompressibleAsset(ct string) bool {
	return strings.HasPrefix(ct, "text/") ||
		strings.Contains(ct, "javascript") ||
		strings.Contains(ct, "json") ||
		strings.Contains(ct, "svg")
}

func serveAssets(assets *webui.Assets, w http.ResponseWriter, r *http.Request, rel string) {
	if assets == nil {
		http.Error(w, "assets unavailable", http.StatusNotFound)
		return
	}
	cleaned := strings.TrimPrefix(path.Clean("/"+rel), "/")
	if cleaned == "" || cleaned == "." || strings.Contains(cleaned, "..") {
		http.NotFound(w, r)
		return
	}
	if _, err := assets.Stat(cleaned); err != nil {
		http.NotFound(w, r)
		return
	}
	data, err := assets.Read(cleaned)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ct := contentTypeForAsset(cleaned)
	curVer := assets.Version()
	reqVer := strings.TrimSpace(r.URL.Query().Get("v"))
	cc := "private, no-cache"
	if reqVer != "" {
		if reqVer == curVer {
			cc = "private, max-age=31536000, immutable"
		} else {
			w.Header().Set("X-InfoHub-Stale-Build", "1")
			cc = "no-cache"
		}
	}
	ent := &cacheEntry{
		body:        data,
		etag:        makeETag(data),
		contentType: ct,
	}
	if isCompressibleAsset(ct) && len(data) >= gzipMinBytes {
		ent.gzipBody = gzipBytes(data)
	}
	serveEntry(w, r, ent, cc)
}

func (a *App) serveIndex(w http.ResponseWriter, r *http.Request, viewerJSON string) {
	if a.Assets == nil {
		http.Error(w, "web assets not loaded", http.StatusServiceUnavailable)
		return
	}
	raw, err := a.Assets.Read("index.html")
	if err != nil {
		http.Error(w, "index.html missing", http.StatusNotFound)
		return
	}
	ver := a.Assets.Version()
	body := rewriteHTML(raw, ver, viewerJSON)
	ent := &cacheEntry{
		body:        body,
		etag:        makeETag(body),
		contentType: "text/html; charset=utf-8",
	}
	if len(body) >= gzipMinBytes {
		ent.gzipBody = gzipBytes(body)
	}
	serveEntry(w, r, ent, "no-store")
}

func (a *App) serveLoginPage(w http.ResponseWriter, r *http.Request, nextPath, errMsg string, status int) {
	if a.Assets == nil {
		http.Error(w, "login page unavailable", http.StatusNotFound)
		return
	}
	raw, err := a.Assets.Read("login.html")
	if err != nil {
		http.Error(w, "login.html missing", http.StatusNotFound)
		return
	}
	ver := a.Assets.Version()
	s := string(rewriteHTML(raw, ver, ""))
	s = strings.ReplaceAll(s, "__NEXT__", html.EscapeString(safeNextPath(nextPath)))
	s = strings.ReplaceAll(s, "__ERROR__", html.EscapeString(errMsg))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(s))
	}
}
