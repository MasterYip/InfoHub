// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package server

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"infohub/go/internal/auth"
)

type principalCtxKey struct{}

func withPrincipal(ctx context.Context, p auth.Principal) context.Context {
	return context.WithValue(ctx, principalCtxKey{}, p)
}

func principalFromCtx(ctx context.Context) auth.Principal {
	if p, ok := ctx.Value(principalCtxKey{}).(auth.Principal); ok {
		return p
	}
	return auth.Principal{Name: "local", Kind: "user", Scopes: []string{"read", "write", "organize"}}
}

func (a *App) buildHandler() http.Handler {
	mux := http.NewServeMux()

	// Public auth & health routes.
	mux.HandleFunc("GET /api/health", a.handleHealth)
	mux.HandleFunc("GET /login", a.handleLoginGet)
	mux.HandleFunc("POST /login", a.handleLoginPost)
	mux.HandleFunc("POST /logout", a.handleLogout)

	// Static assets (public so login.html renders styled).
	mux.HandleFunc("GET /login.html", func(w http.ResponseWriter, r *http.Request) {
		a.serveLoginPage(w, r, r.URL.Query().Get("next"), "", http.StatusOK)
	})
	mux.HandleFunc("GET /logo.svg", func(w http.ResponseWriter, r *http.Request) { serveAssets(a.Assets, w, r, "logo.svg") })
	mux.HandleFunc("GET /logo.png", func(w http.ResponseWriter, r *http.Request) { serveAssets(a.Assets, w, r, "logo.png") })
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) { serveAssets(a.Assets, w, r, "logo.svg") })
	mux.HandleFunc("GET /css/", func(w http.ResponseWriter, r *http.Request) {
		serveAssets(a.Assets, w, r, strings.TrimPrefix(r.URL.Path, "/"))
	})
	mux.HandleFunc("GET /js/", func(w http.ResponseWriter, r *http.Request) {
		serveAssets(a.Assets, w, r, strings.TrimPrefix(r.URL.Path, "/"))
	})
	mux.HandleFunc("GET /vendor/", func(w http.ResponseWriter, r *http.Request) {
		serveAssets(a.Assets, w, r, strings.TrimPrefix(r.URL.Path, "/"))
	})

	// Protected SPA routes.
	mux.Handle("GET /{$}", a.requireAuthScope("", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.serveIndex(w, r, "") }), false))
	mux.Handle("GET /index.html", a.requireAuthScope("", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.serveIndex(w, r, "") }), false))
	mux.Handle("GET /unit/{id}", a.requireAuthScope("", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.serveIndex(w, r, "") }), false))

	// Protected read API routes (require "read" scope).
	readAPI := func(pattern string, fn http.HandlerFunc) {
		mux.Handle(pattern, a.requireAuthScope("read", fn, true))
	}
	// Protected organize lease queue routes (require "organize" scope).
	organizeAPI := func(pattern string, fn http.HandlerFunc) {
		mux.Handle(pattern, a.requireAuthScope("organize", fn, true))
	}
	readAPI("GET /api/poll", a.handlePollStatus)
	readAPI("GET /api/summary", a.handleSummary)
	readAPI("GET /api/channel/messages", a.handleChannelMessages)
	readAPI("GET /api/today", a.handleToday)
	readAPI("GET /api/live", a.handleLive)
	readAPI("GET /api/channels", a.handleChannels)
	readAPI("GET /api/channels/defaults", a.handleChannelsDefaultsGet)
	readAPI("GET /api/people", a.handlePeople)
	readAPI("GET /api/backups", a.handleBackupsGet)
	readAPI("GET /api/settings", a.handleSettingsGet)
	readAPI("GET /api/schedules", a.handleSchedulesGet)
	readAPI("GET /api/ark/pushes", a.handleArkPushes)
	readAPI("GET /api/agent-tasks", a.handleAgentTasks)
	readAPI("GET /api/agent-tasks/overview", a.handleAgentTasksOverview)
	readAPI("GET /api/units", a.handleUnitsGet)
	readAPI("GET /api/graph", a.handleGraph)
	readAPI("GET /api/unit/{id}", a.handleUnitGet)
	readAPI("GET /api/tags", a.handleTags)
	readAPI("GET /api/views", a.handleViews)
	readAPI("GET /api/brief", a.handleBrief)
	readAPI("GET /api/search", a.handleSearch)
	readAPI("GET /api/status", a.handleStatus)
	organizeAPI("GET /api/agent/next", a.handleAgentNext)
	readAPI("GET /api/agent/context", a.handleAgentContext)
	readAPI("GET /api/agent/v1/tools", a.handleAgentV1Tools)
	readAPI("GET /api/agent/v1/context", a.handleAgentV1Context)
	readAPI("GET /api/agent/v1/units/{id}", a.handleAgentV1Unit)
	readAPI("GET /api/agent/v1/changes", a.handleAgentV1Changes)

	// Protected write API routes (require "write" scope).
	writeAPI := func(pattern string, fn http.HandlerFunc) {
		mux.Handle(pattern, a.requireAuthScope("write", fn, true))
	}
	writeAPI("POST /api/poll", a.handlePollStart)
	writeAPI("POST /api/sync", a.handlePollStart)
	writeAPI("POST /api/done", a.handleDone)
	writeAPI("POST /api/teach", a.handleTeach)
	writeAPI("POST /api/units", a.handleUnitsPost)
	writeAPI("POST /api/unit/{id}", a.handleUnitPost)
	writeAPI("POST /api/channels/defaults", a.handleChannelsDefaultsPost)
	writeAPI("POST /api/channels/batch", a.handleChannelsBatch)
	writeAPI("POST /api/channels/flag", a.handleChannelsFlag)
	writeAPI("POST /api/channels/refresh", a.handleChannelsRefresh)
	writeAPI("POST /api/backups", a.handleBackupsPost)
	writeAPI("POST /api/settings", a.handleSettingsPost)
	writeAPI("POST /api/schedules", a.handleSchedulesPost)
	writeAPI("POST /api/organize-now", a.handleOrganizeNow)
	writeAPI("POST /api/agent-tasks/control", a.handleAgentTasksControl)
	organizeAPI("POST /api/agent/submit", a.handleAgentSubmit)
	writeAPI("POST /api/ark/test", a.handleArkTest)
	writeAPI("POST /api/ark/push", a.handleArkPush)
	writeAPI("POST /api/ark/status", a.handleArkStatus)
	writeAPI("POST /api/ark/retry", a.handleArkRetry)
	writeAPI("POST /api/chat", a.handleChat)
	writeAPI("POST /api/chat/stream", a.handleChatStream)
	// Per-tool scope ("read" vs "write") is enforced inside AgentAPI.CallTool.
	mux.Handle("POST /api/agent/v1/tool/{name}", a.requireAuthScope("", http.HandlerFunc(a.handleAgentV1Tool), true))

	return a.securityMiddleware(mux)
}

func hasBearerHeader(r *http.Request) bool {
	fields := strings.Fields(strings.TrimSpace(r.Header.Get("Authorization")))
	return len(fields) > 0 && strings.EqualFold(fields[0], "bearer")
}

func (a *App) requireAuthScope(scope string, next http.Handler, isAPI bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.Auth != nil {
			if hasBearerHeader(r) {
				p, ok := a.Auth.CheckBearer(r.Header.Get("Authorization"))
				if !ok {
					if isAPI {
						writeJSON(w, r, http.StatusUnauthorized, map[string]string{"error": "invalid bearer token"})
						return
					}
					target := url.QueryEscape(r.URL.RequestURI())
					http.Redirect(w, r, "/login?next="+target, http.StatusFound)
					return
				}
				if scope != "" && !p.HasScope(scope) {
					writeScopeForbidden(w, r, scope)
					return
				}
				next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), p)))
				return
			}
			if p, ok := a.resolvePrincipal(r); ok {
				if scope != "" && !p.HasScope(scope) {
					writeScopeForbidden(w, r, scope)
					return
				}
				next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), p)))
				return
			}
			if a.Auth.Required() {
				if isAPI {
					writeJSON(w, r, http.StatusUnauthorized, map[string]string{"error": "login required"})
					return
				}
				target := url.QueryEscape(r.URL.RequestURI())
				http.Redirect(w, r, "/login?next="+target, http.StatusFound)
				return
			}
		}
		anon := auth.Principal{Name: "local", Kind: "user", Scopes: []string{"read", "write", "organize"}}
		next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), anon)))
	})
}

func (a *App) resolvePrincipal(r *http.Request) (auth.Principal, bool) {
	if hasBearerHeader(r) {
		return a.Auth.CheckBearer(r.Header.Get("Authorization"))
	}
	if ck, err := r.Cookie(auth.CookieName); err == nil && ck.Value != "" {
		if p, ok := a.Auth.CheckSession(r.Context(), ck.Value); ok {
			return p, true
		}
	}
	return auth.Principal{}, false
}
