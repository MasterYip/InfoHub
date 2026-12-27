// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"infohub/go/internal/apps"
	"infohub/go/internal/auth"
)

func (a *App) handleLoginGet(w http.ResponseWriter, r *http.Request) {
	next := safeNextPath(r.URL.Query().Get("next"))
	if a.Auth == nil || !a.Auth.Required() {
		http.Redirect(w, r, next, http.StatusFound)
		return
	}
	if _, ok := a.resolvePrincipal(r); ok {
		http.Redirect(w, r, next, http.StatusFound)
		return
	}
	a.serveLoginPage(w, r, next, "", http.StatusOK)
}

func (a *App) handleLoginPost(w http.ResponseWriter, r *http.Request) {
	ip := a.clientIP(r)
	isJSON := strings.Contains(r.Header.Get("Content-Type"), "application/json")
	var user, pass, next string
	if isJSON {
		var body struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Next     string `json:"next"`
		}
		if err := readJSONBody(w, r, &body, 64<<10); err != nil {
			writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		user, pass, next = body.Username, body.Password, safeNextPath(body.Next)
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		_ = r.ParseForm()
		user = r.FormValue("username")
		pass = r.FormValue("password")
		next = safeNextPath(r.FormValue("next"))
	}

	if !a.loginLimiter.Allow(ip) {
		msg := "Too many attempts. Try again in 15 minutes."
		if isJSON {
			writeJSON(w, r, http.StatusTooManyRequests, map[string]string{"error": msg})
			return
		}
		a.serveLoginPage(w, r, next, msg, http.StatusTooManyRequests)
		return
	}
	if !a.Auth.VerifyPassword(user, pass) {
		a.loginLimiter.Fail(ip)
		msg := "Wrong account or password."
		if isJSON {
			writeJSON(w, r, http.StatusUnauthorized, map[string]string{"error": msg})
			return
		}
		a.serveLoginPage(w, r, next, msg, http.StatusUnauthorized)
		return
	}
	a.loginLimiter.Reset(ip)
	tok, err := a.Auth.CreateSession(r.Context(), user, r.UserAgent())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	days := a.Cfg.SessionDays()
	if days <= 0 {
		days = 30
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CookieName,
		Value:    tok,
		Path:     "/",
		MaxAge:   days * 86400,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   a.Cfg.CookieSecure(),
	})
	if isJSON {
		writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "user": user, "next": next})
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	if ck, err := r.Cookie(auth.CookieName); err == nil && ck.Value != "" && a.Auth != nil {
		_ = a.Auth.DeleteSession(r.Context(), ck.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   a.Cfg.CookieSecure(),
	})
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, r, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (a *App) handleChat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Messages []apps.ChatMessage `json:"messages"`
	}
	if err := readJSONBody(w, r, &body, MaxBodyBytes); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	res, err := a.Chat.Chat(r.Context(), body.Messages)
	if err != nil {
		writeJSON(w, r, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if len(res.Changes) > 0 {
		a.invalidate()
	}
	writeJSON(w, r, http.StatusOK, res)
}

func (a *App) handleChatStream(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Messages []apps.ChatMessage `json:"messages"`
	}
	if err := readJSONBody(w, r, &body, MaxBodyBytes); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()

	changed := false
	emit := func(ev apps.StreamEvent) {
		if len(ev.Changes) > 0 {
			changed = true
		}
		b, err := json.Marshal(ev)
		if err != nil {
			return
		}
		_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
		_, _ = w.Write([]byte("data: "))
		_, _ = w.Write(b)
		_, _ = w.Write([]byte("\n\n"))
		_ = rc.Flush()
	}
	_ = a.Chat.ChatStream(r.Context(), body.Messages, emit)
	if changed {
		a.invalidate()
	}
}

func (a *App) handleAgentV1Tool(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var args map[string]any
	if err := readJSONBody(w, r, &args, apps.AgentMaxBytes); err != nil {
		if strings.Contains(err.Error(), "too large") {
			writeJSON(w, r, http.StatusRequestEntityTooLarge, map[string]string{"error": "payload exceeds 1 MiB limit"})
			return
		}
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	qs := r.URL.Query()
	dryRun := qs.Get("dry_run") == "1" || strings.EqualFold(qs.Get("dry_run"), "true")
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	p := principalFromCtx(r.Context())
	raw, err := a.AgentAPI.CallTool(r.Context(), p, name, args, dryRun, idemKey)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if !dryRun {
		a.invalidate()
	}
	writeRawJSON(w, r, http.StatusOK, raw)
}
