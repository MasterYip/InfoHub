// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Command infohub is the single-binary Go 1.27 server, CLI, sync loop, and
// organizer for InfoHub.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"infohub/go/internal/apps"
	"infohub/go/internal/ark"
	"infohub/go/internal/auth"
	"infohub/go/internal/backup"
	"infohub/go/internal/config"
	"infohub/go/internal/organize"
	"infohub/go/internal/server"
	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
	ihsync "infohub/go/internal/sync"
)

const version = "2.0.0-go"

type commonFlags struct {
	configPath string
	rootDir    string
	bind       string
	port       int
	webRoot    string
	dbPath     string
	serveMode  bool
}

func registerCommon(fs *flag.FlagSet, cf *commonFlags) {
	fs.StringVar(&cf.configPath, "config", "", "Path to hub.local.yaml")
	fs.StringVar(&cf.rootDir, "root", "", "InfoHub root directory")
	fs.StringVar(&cf.bind, "bind", "", "Override bind address")
	fs.IntVar(&cf.port, "port", 0, "Override HTTP listen port")
	fs.StringVar(&cf.webRoot, "web-root", "", "Override disk web/ directory")
	fs.StringVar(&cf.dbPath, "db", "", "Override SQLite database path")
	fs.BoolVar(&cf.serveMode, "serve", false, "Run HTTP server (compatibility flag)")
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "infohub: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	var cf commonFlags
	cmd := "run"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd = args[0]
		rest = args[1:]
	} else {
		fs := flag.NewFlagSet("infohub", flag.ContinueOnError)
		registerCommon(fs, &cf)
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() > 0 {
			cmd = fs.Arg(0)
			rest = fs.Args()[1:]
		} else if cf.serveMode {
			cmd = "serve"
			rest = nil
		}
	}

	switch cmd {
	case "version":
		fmt.Println("infohub", version)
		return nil
	case "bench-seed":
		return cmdBenchSeed(rest)
	case "source-init":
		return cmdSourceInit(cf, rest)
	case "serve":
		return cmdServe(cf, rest, false)
	case "run":
		return cmdServe(cf, rest, true)
	case "sync", "poll":
		return cmdSync(cf, rest)
	case "organize":
		return cmdOrganize(cf, rest)
	case "doctor":
		return cmdDoctor(cf, rest)
	case "stats":
		return cmdStats(cf, rest)
	case "brief":
		return cmdBrief(cf, rest)
	case "remind":
		return cmdRemind(cf, rest)
	case "backup":
		return cmdBackup(cf, rest)
	case "channels":
		return cmdChannels(cf, rest)
	case "user":
		return cmdUser(cf, rest)
	case "token":
		return cmdToken(cf, rest)
	case "agent":
		return cmdAgent(cf, rest)
	case "help", "-h", "--help":
		printUsage()
		return nil
	default:
		return fmt.Errorf("unknown command %q (run 'infohub help')", cmd)
	}
}

func printUsage() {
	fmt.Println(`Usage: infohub [command] [flags]

Commands:
  run             Start HTTP server and all background loops (sync, AI, ARK, scheduler, backup)
  serve           Start HTTP server only
  sync / poll     Run one Layer-1 sync round
  organize        Run rule organizer, AI organizer, and polish pass
  doctor          Verify source adapters and database health
  stats           Print database table counts as JSON
  brief           Print Markdown brief (--days, --tags)
  remind          Check and send due reminders
  backup          Run online verified backup (--if-due)
  channels        Manage channel defaults (defaults|list|refresh)
  user            Manage local accounts (add|passwd|remove|list)
  token           Manage Bearer API tokens (add|remove|list)
  agent           Agent bridge (next|submit|context|export|import|reset)
  source-init     Copy config/hub.example.yaml to config/hub.local.yaml if absent
  bench-seed      Seed synthetic benchmark DB (--db --units --messages)
  version         Print version`)
}

func openEnv(cf commonFlags) (*config.Config, *store.Store, *organize.Service, error) {
	cfg, err := config.Load(cf.configPath, cf.rootDir)
	if err != nil {
		if cf.dbPath == "" {
			return nil, nil, nil, err
		}
		// Allow --db without existing config for ephemeral smoke/dev runs.
		tmpDir := filepath.Dir(cf.dbPath)
		cfgPath := filepath.Join(tmpDir, "hub.local.yaml")
		if _, statErr := os.Stat(cfgPath); errors.Is(statErr, os.ErrNotExist) {
			_ = os.WriteFile(cfgPath, []byte("hub:\n  database: "+filepath.Base(cf.dbPath)+"\n"), 0o600)
		}
		cfg, err = config.Load(cfgPath, tmpDir)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	dbPath := cfg.DBPath()
	if cf.dbPath != "" {
		dbPath = cf.dbPath
	}
	st, err := store.Open(dbPath, sqlitedb.Options{})
	if err != nil {
		return nil, nil, nil, err
	}
	svc := organize.NewService(st, cfg)
	return cfg, st, svc, nil
}

func cmdBenchSeed(args []string) error {
	fs := flag.NewFlagSet("bench-seed", flag.ContinueOnError)
	dbPath := fs.String("db", "data/bench.db", "Destination SQLite path")
	units := fs.Int("units", 8130, "Number of units")
	messages := fs.Int("messages", 160000, "Number of messages")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*dbPath), 0o755); err != nil {
		return err
	}
	_ = os.Remove(*dbPath)
	start := time.Now()
	if err := store.SeedBenchDB(context.Background(), *dbPath, *units, *messages); err != nil {
		return err
	}
	fmt.Printf("seeded %s (%d units, %d messages) in %s\n", *dbPath, *units, *messages, time.Since(start).Round(time.Millisecond))
	return nil
}

func cmdSourceInit(cf commonFlags, args []string) error {
	fs := flag.NewFlagSet("source-init", flag.ContinueOnError)
	registerCommon(fs, &cf)
	if err := fs.Parse(args); err != nil {
		return err
	}
	root := cf.rootDir
	if root == "" {
		root, _ = os.Getwd()
	}
	dst := filepath.Join(root, "config", "hub.local.yaml")
	if _, err := os.Stat(dst); err == nil {
		fmt.Println("already exists:", dst)
		return nil
	}
	src := filepath.Join(root, "config", "hub.example.yaml")
	data, err := os.ReadFile(src)
	if err != nil {
		data = []byte("hub:\n  database: data/hub.db\n  dashboard:\n    bind: 127.0.0.1\n    port: 8765\n")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return err
	}
	fmt.Println("initialized:", dst)
	return nil
}

func cmdServe(cf commonFlags, args []string, withLoops bool) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	registerCommon(fs, &cf)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, svc, err := openEnv(cf)
	if err != nil {
		return err
	}
	defer st.Close()

	syncRunner := ihsync.NewRunner(cfg, st)
	arkClient := ark.NewClient(cfg, st)
	authMgr := auth.New(cfg, st)
	bkMgr, err := backup.New(backup.Options{
		DatabasePath: st.Path(),
		Directory:    cfg.BackupDir(),
		RootDir:      cfg.RootDir,
		Enabled:      cfg.BackupEnabled(),
		IntervalDays: cfg.BackupIntervalDays(),
	})
	if err != nil {
		return err
	}
	tools := apps.DefaultTools()
	chatClient := apps.NewChatClient(cfg, svc, tools)
	agentAPI := apps.NewAgentAPI(svc, tools)

	app, err := server.New(server.Options{
		Cfg:      cfg,
		Store:    st,
		Sync:     syncRunner,
		Organize: svc,
		Ark:      arkClient,
		Auth:     authMgr,
		Backup:   bkMgr,
		Chat:     chatClient,
		AgentAPI: agentAPI,
		Version:  version,
		Bind:     cf.bind,
		Port:     cf.port,
		WebRoot:  cf.webRoot,
	})
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if withLoops {
		bkMgr.Start(ctx)
		defer bkMgr.Stop()

		sched := apps.NewScheduler(st, chatClient, cfg.TimezoneOffsetHours())
		sched.Start(ctx)
		defer sched.Stop()

		arkWorker := ark.NewWorker(arkClient)
		arkWorker.Organize = svc
		go arkWorker.Run(ctx, 3*time.Second)

		go syncLoop(ctx, cfg, syncRunner, svc)
		go organizeLoop(ctx, cfg, svc)
	}

	log.Printf("infohub %s listening on http://%s (loops=%v)", version, app.Addr(), withLoops)
	return app.ListenAndServe(ctx)
}

func syncLoop(ctx context.Context, cfg *config.Config, runner *ihsync.Runner, svc *organize.Service) {
	pollMin := max(1, cfg.GetInt("hub.poll_minutes", 5))
	ticker := time.NewTicker(time.Duration(pollMin) * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := runner.SyncOnce(ctx, ""); err != nil {
				log.Printf("sync loop error: %v", err)
			}
			_, _ = svc.RunRuleOrganizer(ctx)
			_, _ = apps.RunReminders(ctx, cfg, svc)
			svc.Invalidate()
		}
	}
}

func organizeLoop(ctx context.Context, cfg *config.Config, svc *organize.Service) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	nextRegular := time.Now().Add(time.Duration(max(1, cfg.GetInt("ai.interval_minutes", 15))) * time.Minute)
	var nextUrgent time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = cfg.ReloadIfChanged()
			if !cfg.GetBool("ai.enabled", false) {
				continue
			}
			now := time.Now()
			regular := !now.Before(nextRegular)
			urgent := false
			if !regular && !now.Before(nextUrgent) {
				if u, err := svc.UrgentPending(ctx); err == nil && u {
					urgent = true
				}
			}
			if !regular && !urgent {
				continue
			}
			res, err := svc.RunAIOrganizer(ctx, nil)
			if err != nil || (res != nil && res["error"] != nil && fmt.Sprint(res["error"]) != "") {
				nextUrgent = time.Now().Add(60 * time.Second)
			} else {
				nextUrgent = time.Time{}
			}
			if regular && cfg.GetBool("organize.polish", true) {
				_, _ = svc.RunPolish(ctx, nil)
			}
			svc.Invalidate()
			if regular {
				nextRegular = time.Now().Add(time.Duration(max(1, cfg.GetInt("ai.interval_minutes", 15))) * time.Minute)
			}
		}
	}
}

func cmdSync(cf commonFlags, args []string) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	registerCommon(fs, &cf)
	source := fs.String("source", "", "Optional source filter (e.g. lark)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, _, err := openEnv(cf)
	if err != nil {
		return err
	}
	defer st.Close()
	res, err := ihsync.NewRunner(cfg, st).SyncOnce(context.Background(), *source)
	if err != nil {
		return err
	}
	return printJSON(res)
}

func cmdOrganize(cf commonFlags, args []string) error {
	fs := flag.NewFlagSet("organize", flag.ContinueOnError)
	registerCommon(fs, &cf)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, svc, err := openEnv(cf)
	if err != nil {
		return err
	}
	defer st.Close()
	rules, err := svc.RunRuleOrganizer(context.Background())
	if err != nil {
		return err
	}
	out := map[string]any{"rules": rules}
	if cfg.GetBool("ai.enabled", false) {
		aiRes, _ := svc.RunAIOrganizer(context.Background(), nil)
		out["ai"] = aiRes
		if cfg.GetBool("organize.polish", true) {
			polRes, _ := svc.RunPolish(context.Background(), nil)
			out["polish"] = polRes
		}
	}
	return printJSON(out)
}

func cmdDoctor(cf commonFlags, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	registerCommon(fs, &cf)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, _, err := openEnv(cf)
	if err != nil {
		return err
	}
	defer st.Close()
	stats, _ := st.StatsSnapshot(context.Background())
	out := map[string]any{
		"version": version,
		"db":      st.Path(),
		"stats":   stats,
		"sources": ihsync.NewRunner(cfg, st).Doctor(context.Background()),
	}
	return printJSON(out)
}

func cmdStats(cf commonFlags, args []string) error {
	fs := flag.NewFlagSet("stats", flag.ContinueOnError)
	registerCommon(fs, &cf)
	if err := fs.Parse(args); err != nil {
		return err
	}
	_, st, _, err := openEnv(cf)
	if err != nil {
		return err
	}
	defer st.Close()
	stats, err := st.StatsSnapshot(context.Background())
	if err != nil {
		return err
	}
	return printJSON(stats)
}

func cmdBrief(cf commonFlags, args []string) error {
	fs := flag.NewFlagSet("brief", flag.ContinueOnError)
	registerCommon(fs, &cf)
	days := fs.Int("days", 7, "Lookback/lookahead window in days")
	tags := fs.String("tags", "", "Comma-separated tags")
	if err := fs.Parse(args); err != nil {
		return err
	}
	_, st, svc, err := openEnv(cf)
	if err != nil {
		return err
	}
	defer st.Close()
	var tagList []string
	for _, t := range strings.Split(*tags, ",") {
		if t = strings.TrimSpace(t); t != "" {
			tagList = append(tagList, t)
		}
	}
	md, err := apps.Brief(context.Background(), svc, *days, tagList)
	if err != nil {
		return err
	}
	fmt.Print(md)
	return nil
}

func cmdRemind(cf commonFlags, args []string) error {
	fs := flag.NewFlagSet("remind", flag.ContinueOnError)
	registerCommon(fs, &cf)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, svc, err := openEnv(cf)
	if err != nil {
		return err
	}
	defer st.Close()
	n, err := apps.RunReminders(context.Background(), cfg, svc)
	if err != nil {
		return err
	}
	return printJSON(map[string]int{"reminded": n})
}

func cmdBackup(cf commonFlags, args []string) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	registerCommon(fs, &cf)
	ifDue := fs.Bool("if-due", false, "Only back up if interval has elapsed")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, _, err := openEnv(cf)
	if err != nil {
		return err
	}
	defer st.Close()
	mgr, err := backup.New(backup.Options{
		DatabasePath: st.Path(),
		Directory:    cfg.BackupDir(),
		RootDir:      cfg.RootDir,
		Enabled:      cfg.BackupEnabled(),
		IntervalDays: cfg.BackupIntervalDays(),
	})
	if err != nil {
		return err
	}
	res := mgr.RunOnce(context.Background(), !*ifDue)
	if res.Error != "" {
		return errors.New(res.Error)
	}
	return printJSON(res)
}

func cmdChannels(cf commonFlags, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: infohub channels {defaults|list|refresh}")
	}
	sub := args[0]
	fs := flag.NewFlagSet("channels "+sub, flag.ContinueOnError)
	registerCommon(fs, &cf)
	apply := fs.Bool("apply", false, "Apply planned policy changes")
	source := fs.String("source", "", "Optional source filter")
	days := fs.Int("days", 30, "Activity window in days")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	cfg, st, _, err := openEnv(cf)
	if err != nil {
		return err
	}
	defer st.Close()
	switch sub {
	case "defaults":
		plan, err := ihsync.Plan(context.Background(), cfg, st, *source, *apply)
		if err != nil {
			return err
		}
		return printJSON(plan)
	case "list":
		rows, err := ihsync.Channels(context.Background(), st, *days)
		if err != nil {
			return err
		}
		return printJSON(rows)
	case "refresh":
		res, err := ihsync.NewRunner(cfg, st).RefreshChannels(context.Background(), *source)
		if err != nil {
			return err
		}
		return printJSON(res)
	default:
		return fmt.Errorf("unknown channels subcommand %q", sub)
	}
}

func cmdUser(cf commonFlags, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: infohub user {add|passwd|remove|list} [name]")
	}
	sub := args[0]
	fs := flag.NewFlagSet("user "+sub, flag.ContinueOnError)
	registerCommon(fs, &cf)
	password := fs.String("password", "", "Password (or set INFOHUB_PASSWORD)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	cfg, st, _, err := openEnv(cf)
	if err != nil {
		return err
	}
	defer st.Close()
	mgr := auth.New(cfg, st)
	switch sub {
	case "list":
		return printJSON(mgr.ListUsers())
	case "add", "passwd":
		if fs.NArg() < 1 {
			return errors.New("username required")
		}
		pw := *password
		if pw == "" {
			pw = os.Getenv("INFOHUB_PASSWORD")
		}
		if pw == "" {
			fmt.Print("Password: ")
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			pw = strings.TrimSpace(line)
		}
		return mgr.AddUser(fs.Arg(0), pw)
	case "remove":
		if fs.NArg() < 1 {
			return errors.New("username required")
		}
		return mgr.RemoveUser(fs.Arg(0))
	default:
		return fmt.Errorf("unknown user subcommand %q", sub)
	}
}

func cmdToken(cf commonFlags, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: infohub token {add|remove|list} [name]")
	}
	sub := args[0]
	fs := flag.NewFlagSet("token "+sub, flag.ContinueOnError)
	registerCommon(fs, &cf)
	scopesRaw := fs.String("scopes", "", "Comma-separated scopes (read,write,organize)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	cfg, st, _, err := openEnv(cf)
	if err != nil {
		return err
	}
	defer st.Close()
	mgr := auth.New(cfg, st)
	switch sub {
	case "list":
		return printJSON(mgr.ListTokens())
	case "add":
		if fs.NArg() < 1 {
			return errors.New("token name required")
		}
		var scopes []string
		if strings.TrimSpace(*scopesRaw) != "" {
			for _, s := range strings.Split(*scopesRaw, ",") {
				if t := strings.TrimSpace(s); t != "" {
					scopes = append(scopes, t)
				}
			}
		}
		tok, err := mgr.AddToken(fs.Arg(0), scopes)
		if err != nil {
			return err
		}
		fmt.Println(tok)
		return nil
	case "remove":
		if fs.NArg() < 1 {
			return errors.New("token name required")
		}
		if !mgr.RemoveToken(fs.Arg(0)) {
			return errors.New("token not found")
		}
		return nil
	default:
		return fmt.Errorf("unknown token subcommand %q", sub)
	}
}

func cmdAgent(cf commonFlags, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: infohub agent {next|submit|context|export|import|reset}")
	}
	sub := args[0]
	fs := flag.NewFlagSet("agent "+sub, flag.ContinueOnError)
	registerCommon(fs, &cf)
	limit := fs.Int("limit", 0, "Max jobs to lease")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	_, st, svc, err := openEnv(cf)
	if err != nil {
		return err
	}
	defer st.Close()
	ctx := context.Background()
	switch sub {
	case "next":
		res, err := svc.LeaseJobs(ctx, *limit)
		if err != nil {
			return err
		}
		return printJSON(res)
	case "submit", "import":
		if fs.NArg() < 1 {
			return errors.New("results file required")
		}
		res, err := svc.ImportResults(ctx, fs.Arg(0))
		if err != nil {
			return err
		}
		return printJSON(res)
	case "export":
		if fs.NArg() < 1 {
			return errors.New("output file required")
		}
		res, err := svc.ExportJobs(ctx, fs.Arg(0), *limit)
		if err != nil {
			return err
		}
		return printJSON(res)
	case "context":
		res, err := apps.NewAgentAPI(svc, apps.DefaultTools()).Context(ctx)
		if err != nil {
			return err
		}
		return printJSON(res)
	case "reset":
		n, err := svc.ResetLeases(ctx)
		if err != nil {
			return err
		}
		return printJSON(map[string]int64{"reset": n})
	default:
		return fmt.Errorf("unknown agent subcommand %q", sub)
	}
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}
