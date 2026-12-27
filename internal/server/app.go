// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package server implements InfoHub's concurrent, zero-global-lock HTTP server,
// static asset injector, response coalescing cache, SSE chat stream, and
// optional read-only viewer listener.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"infohub/go/internal/apps"
	"infohub/go/internal/ark"
	"infohub/go/internal/auth"
	"infohub/go/internal/backup"
	"infohub/go/internal/config"
	"infohub/go/internal/organize"
	"infohub/go/internal/platform/clock"
	"infohub/go/internal/store"
	"infohub/go/internal/stream"
	ihsync "infohub/go/internal/sync"
	"infohub/go/internal/webui"
)

// Options configures a Server App.
type Options struct {
	Cfg      *config.Config
	Store    *store.Store
	Sync     *ihsync.Runner
	Organize *organize.Service
	Ark      *ark.Client
	Auth     *auth.Manager
	Backup   *backup.Manager
	Assets   *webui.Assets
	Chat     *apps.ChatClient
	AgentAPI *apps.AgentAPI
	Events   *stream.Hub
	Version  string
	Bind     string
	Port     int
	WebRoot  string
}

// App wires together all HTTP routes, caches, auth, and lifecycle management.
type App struct {
	Cfg      *config.Config
	Store    *store.Store
	Sync     *ihsync.Runner
	Organize *organize.Service
	Ark      *ark.Client
	Auth     *auth.Manager
	Backup   *backup.Manager
	Assets   *webui.Assets
	Chat     *apps.ChatClient
	AgentAPI *apps.AgentAPI
	Events   *stream.Hub
	Version  string

	bind         string
	port         int
	allowedHosts []string
	cache        *responseCache
	loginLimiter *auth.RateLimiter
	handler      http.Handler
	httpServer   *http.Server
	viewerServer *http.Server
}

// New constructs and validates an App. Refuses non-loopback binds without auth enabled.
func New(opts Options) (*App, error) {
	if opts.Cfg == nil || opts.Store == nil {
		return nil, errors.New("server: Cfg and Store are required")
	}
	bind := opts.Bind
	if bind == "" {
		bind = opts.Cfg.Bind()
	}
	port := opts.Port
	if port <= 0 {
		port = opts.Cfg.Port()
	}
	authMgr := opts.Auth
	if authMgr == nil {
		authMgr = auth.New(opts.Cfg, opts.Store)
	}
	if !IsLoopbackBind(bind) && !authMgr.Required() {
		return nil, fmt.Errorf("server: refusing to bind non-loopback address %q without authentication configured (add a user or set hub.auth.mode: on)", bind)
	}
	if opts.Cfg.GetBool("hub.viewer.enabled", false) {
		vBind := opts.Cfg.GetString("hub.viewer.bind", "127.0.0.1")
		if !IsLoopbackBind(vBind) {
			return nil, fmt.Errorf("server: refusing to bind unauthenticated viewer to non-loopback address %q (use 127.0.0.1, ::1, or localhost)", vBind)
		}
	}
	orgSvc := opts.Organize
	if orgSvc == nil {
		orgSvc = organize.NewService(opts.Store, opts.Cfg)
	}
	arkClient := opts.Ark
	if arkClient == nil {
		arkClient = ark.NewClient(opts.Cfg, opts.Store)
	}
	tools := apps.DefaultTools()
	chatClient := opts.Chat
	if chatClient == nil {
		chatClient = apps.NewChatClient(opts.Cfg, orgSvc, tools)
	}
	agentAPI := opts.AgentAPI
	if agentAPI == nil {
		agentAPI = apps.NewAgentAPI(orgSvc, tools)
	}
	assets := opts.Assets
	if assets == nil {
		if located, err := webui.Locate(opts.WebRoot); err == nil {
			assets = located
		}
	}
	events := opts.Events
	if events == nil {
		events = stream.NewHub()
	}
	ver := opts.Version
	if ver == "" {
		ver = "dev"
	}
	a := &App{
		Cfg:          opts.Cfg,
		Store:        opts.Store,
		Sync:         opts.Sync,
		Organize:     orgSvc,
		Ark:          arkClient,
		Auth:         authMgr,
		Backup:       opts.Backup,
		Assets:       assets,
		Chat:         chatClient,
		AgentAPI:     agentAPI,
		Events:       events,
		Version:      ver,
		bind:         bind,
		port:         port,
		allowedHosts: opts.Cfg.AllowedHosts(),
		cache:        newResponseCache(),
		loginLimiter: auth.NewRateLimiter(5, 900*time.Second),
	}
	a.handler = a.buildHandler()
	return a, nil
}

// Handler returns the root HTTP handler (useful for httptest.NewServer).
func (a *App) Handler() http.Handler { return a.handler }

// Addr returns the configured listen address.
func (a *App) Addr() string { return net.JoinHostPort(a.bind, itoa(a.port)) }

func (a *App) assetVersion() string {
	if a.Assets != nil {
		return a.Assets.Version()
	}
	return a.Version
}

func (a *App) localDate() string {
	tz := 8
	if a.Cfg != nil {
		tz = a.Cfg.TimezoneOffsetHours()
	}
	return time.Now().In(clock.FixedLocation(tz)).Format("2006-01-02")
}

func (a *App) invalidate() {
	if a.Organize != nil {
		a.Organize.Invalidate()
	}
	a.cache.clear()
}

// ListenAndServe starts the main HTTP(S) server and optional read-only viewer
// listener, blocking until ctx is cancelled or the server fails.
func (a *App) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", a.Addr())
	if err != nil {
		return err
	}
	a.httpServer = &http.Server{
		Handler:           a.handler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	certPath := a.Cfg.ResolvePath(a.Cfg.TLSCert())
	keyPath := a.Cfg.ResolvePath(a.Cfg.TLSKey())
	if certPath != "" && keyPath != "" {
		cert, err := tls.LoadX509KeyPair(certPath, keyPath)
		if err != nil {
			_ = ln.Close()
			return err
		}
		a.httpServer.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
		ln = tls.NewListener(ln, a.httpServer.TLSConfig)
	}

	if a.Cfg.GetBool("hub.viewer.enabled", false) {
		vBind := a.Cfg.GetString("hub.viewer.bind", "127.0.0.1")
		if !IsLoopbackBind(vBind) {
			_ = ln.Close()
			return fmt.Errorf("server: refusing to bind unauthenticated viewer to non-loopback address %q (use 127.0.0.1, ::1, or localhost)", vBind)
		}
		vPort := a.Cfg.GetInt("hub.viewer.port", 8766)
		vAddr := net.JoinHostPort(vBind, itoa(vPort))
		vLn, verr := net.Listen("tcp", vAddr)
		if verr != nil {
			_ = ln.Close()
			return fmt.Errorf("server: viewer listen %s: %w", vAddr, verr)
		}
		a.viewerServer = &http.Server{
			Handler:           a.viewerHandler(),
			ReadHeaderTimeout: 15 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    64 << 10,
		}
		go func() { _ = a.viewerServer.Serve(vLn) }()
	}

	errCh := make(chan error, 1)
	go func() {
		err := a.httpServer.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errCh <- err
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = a.Shutdown(shutCtx)
		return <-errCh
	}
}

// Shutdown gracefully closes HTTP servers and the SSE hub.
func (a *App) Shutdown(ctx context.Context) error {
	if a.Events != nil {
		a.Events.Close()
	}
	var err error
	if a.viewerServer != nil {
		_ = a.viewerServer.Shutdown(ctx)
	}
	if a.httpServer != nil {
		err = a.httpServer.Shutdown(ctx)
	}
	return err
}

func itoa(n int) string {
	return fmt.Sprintf("%d", n)
}
