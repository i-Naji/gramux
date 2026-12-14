package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/i-Naji/gramux"
	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/actions"
	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/audit"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/files"
	"github.com/i-Naji/gramux/internal/fixture"
	"github.com/i-Naji/gramux/internal/identity"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/maintain"
	"github.com/i-Naji/gramux/internal/marks"
	"github.com/i-Naji/gramux/internal/oauth"
	"github.com/i-Naji/gramux/internal/outbox"
	"github.com/i-Naji/gramux/internal/recovery"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	httpapi "github.com/i-Naji/gramux/internal/transport/admin"
	mcpapi "github.com/i-Naji/gramux/internal/transport/mcp"
	"github.com/i-Naji/gramux/internal/webhook"
)

// instance is one composed service: the entry points, the worker and, for
// the live engine, the account connections.
type instance struct {
	handler  http.Handler
	mcp      *mcpapi.Handler
	db       *sqlite.DB
	release  func() // gives up the locks of the database and the sessions
	runner   *jobs.Runner
	live     *gotd.Live
	fixture  *fake.Engine // set for the fixture engine
	accounts []engine.Account
	log      *slog.Logger
	svc      *app.Service
	work     *app.Work
	keep     maintain.Retention
	// telegram keeps the accounts connected until ctx ends. Nil is an engine
	// without connections.
	telegram func(ctx context.Context) error
	hooks    *webhook.Runner
	meter    *httpapi.Meter
	alerts   []app.AlertRule

	authority *access.Grants
	file      string // the configuration, or "" if it is from none
	reloading sync.Mutex
}

// build composes the service. It takes the database and the sessions for this
// process until the instance is closed, and upgrades the database; ctx ends
// that early.
func build(ctx context.Context, cfg *config.Config, getenv func(string) string, log *slog.Logger) (_ *instance, err error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	inst := &instance{log: log, work: app.NewWork(log)}
	defer func() {
		if err != nil {
			err = errors.Join(err, inst.close())
		}
	}()
	for a := range cfg.Accounts() {
		inst.accounts = append(inst.accounts, a)
	}
	sort.Slice(inst.accounts, func(i, j int) bool { return inst.accounts[i].String() < inst.accounts[j].String() })

	var apiID int
	var apiHash string
	if cfg.Engine == config.EngineGotd {
		id, err := strconv.Atoi(getenv("TELEGRAM_API_ID"))
		apiHash = getenv("TELEGRAM_API_HASH")
		if err != nil || id <= 0 || apiHash == "" {
			return nil, errors.New("the gotd engine needs TELEGRAM_API_ID (a number) and TELEGRAM_API_HASH in the environment; get them at my.telegram.org")
		}
		apiID = id
		if err := os.MkdirAll(cfg.Sessions, 0o700); err != nil {
			return nil, err
		}
	}
	if inst.release, err = claim(ctx, cfg, log); err != nil {
		return nil, err
	}
	db, err := sqlite.Open(cfg.Database)
	if err != nil {
		return nil, err
	}
	inst.db, inst.keep = db, cfg.Keep()
	// Without an oauth block nothing is offered, so every client ends.
	if err := (&oauth.Server{DB: db, Accesses: cfg.OAuthAccesses}).EndChanged(ctx); err != nil {
		return nil, fmt.Errorf("look at the remote clients before serving: %w", err)
	}

	var eng engine.Research
	var login engine.Login
	var bots map[engine.Account]bool
	var chat engine.Chats
	light := cfg.Light()
	switch cfg.Engine {
	case config.EngineFixture:
		f, err := fixture.Parse(gramux.Fixture)
		if err != nil {
			return nil, err
		}
		inst.fixture = fake.New(f)
		eng, login, chat = inst.fixture, inst.fixture, inst.fixture
	case config.EngineGotd:
		inst.live = &gotd.Live{
			AppID: apiID, AppHash: apiHash, Dir: cfg.Sessions,
			Store: state.New(db), Chats: chats.New(db, time.Now), Engine: gotd.New(), Now: time.Now, Log: log,
		}
		inst.live.Idle = cfg.Idle()
		inst.live.Go = inst.work.Go
		inst.telegram = func(ctx context.Context) error { return inst.live.Run(ctx, inst.accounts) }
		inst.live.Light = light
		inst.live.Engine.TrackUsage = func(a engine.Account) bool { return inst.live.Idle > 0 || inst.live.Light[a] }
		inst.live.Engine.Demand = inst.live.Demand
		inst.live.BotStore = botstore.New(db, time.Now)
		inst.live.Bots = map[engine.Account]gotd.BotAccount{}
		for a, b := range cfg.Bots() {
			inst.live.Bots[a] = gotd.BotAccount{TokenFile: b.TokenFile, AllowUsers: b.AllowUsers}
		}
		bots = map[engine.Account]bool{}
		for a := range cfg.Bots() {
			bots[a] = true
		}
		inst.live.Sources = map[engine.Account]gotd.AuthSource{}
		for a, src := range cfg.SessionSources() {
			inst.live.Sources[a] = gotd.AuthSource{
				TData: src.TData, TDataAccount: src.TDataAccount, PasscodeFile: src.PasscodeFile, StringFile: src.StringFile,
			}
		}
		eng, login, chat = inst.live.Engine, inst.live, inst.live.Engine
	}

	authority := access.NewGrants(cfg)
	limits := app.DefaultLimits()
	store := jobs.NewStore(db, time.Now)
	host, _ := os.Hostname()
	inst.runner = &jobs.Runner{
		Store: store, Owner: fmt.Sprintf("%s-%d", host, os.Getpid()),
		Workers: cfg.Workers(), Lease: time.Minute, Poll: 2 * time.Second, Retry: 2 * time.Second, MaxFailures: 5,
		// Shorter than the lease, so a step that is cut off still holds
		// the job when it records the failure.
		StepTimeout: 40 * time.Second,
		OnError: func(j jobs.Job, err error) {
			log.Error("job step failed", "job", j.ID, "phase", j.Phase, "err", err)
		},
		Handler: &app.Worker{Research: eng, Authority: authority, Outbox: outbox.New(db, time.Now, 2*time.Minute), Limits: limits, Now: time.Now, Work: inst.work},
	}
	svc := &app.Service{
		Jobs: store, Accounts: cfg.Accounts(), Limits: limits, Now: time.Now,
		Wake: inst.runner.Wake, Login: login, Research: eng, Chats: chat,
		FilesDir: cfg.FilesDir(), MaxFile: cfg.MaxFile(), ReadPDFs: cfg.ReadPDFs(),
		Actions: actions.NewStore(db, time.Now), Log: log,
		Files: files.New(db, time.Now), Accesses: authority.All,
		Audit:     audit.New(db, time.Now),
		Authority: authority, Work: inst.work,
	}
	if inst.live != nil {
		svc.Light = inst.live.Light
		svc.Bots = bots
		if len(bots) > 0 {
			svc.BotStore = inst.live.BotStore
			svc.BotWriter = inst.live
		}
		svc.Approvals = approval.New(db, time.Now)
		svc.ApprovalsInSaved = cfg.ApprovalsInSaved()
		svc.ApprovalsByClient = authority.Elicits
		svc.ApprovalWindow = cfg.ApprovalWindow()
		svc.OwnerBots, svc.ApprovalBots = cfg.BotsOf(cfg.OwnerBot), cfg.BotsOf(cfg.ApprovalBot)
		svc.Identities, svc.BotID = identity.New(db), inst.live.BotID
		if len(svc.ApprovalBots)+len(svc.OwnerBots) > 0 {
			inst.live.OnApprovalPress = svc.HandlePress
		}
	}
	if !slices.ContainsFunc(cfg.Tokens, mayResearch) {
		inst.runner = nil
		svc.Wake = nil
	}
	svc.Marks = marks.New(db)
	svc.Caps, svc.AccountCaps, svc.Jitter = caps.New(db, time.Now), map[engine.Account]caps.Limits{}, map[engine.Account]time.Duration{}
	for a, c := range cfg.AccountCaps() {
		svc.AccountCaps[a] = c.Limits
		if c.JitterSeconds > 0 {
			svc.Jitter[a] = time.Duration(c.JitterSeconds * float64(time.Second))
		}
	}
	inst.svc = svc
	for _, al := range cfg.Alerts {
		a, _ := cfg.AlertAccount(al)
		inst.alerts = append(inst.alerts, app.AlertRule{Name: al.Name, Account: a, Chats: al.Chats, From: al.From, Keywords: al.Keywords, Mentions: al.Mentions})
	}
	if len(cfg.Webhooks) > 0 {
		feed, ok := chat.(engine.ChangeFeed)
		if !ok {
			return nil, errors.New("webhooks need an engine with a change feed")
		}
		hooks, err := webhooks(cfg)
		if err != nil {
			return nil, err
		}
		inst.hooks = &webhook.Runner{Feed: feed, Hooks: hooks, Log: log, Admit: inst.work.Write, Client: &http.Client{Timeout: 20 * time.Second}}
	}
	var remote *oauth.Server
	if len(cfg.OAuthAccesses()) > 0 {
		remote = &oauth.Server{DB: db, Issuer: strings.TrimSuffix(cfg.OAuth.Issuer, "/"), Accesses: authority.Offered,
			Ask: func(ctx context.Context, r oauth.Request, choices []app.Choice) error {
				return svc.AskOAuth(ctx, r.Tenant, r.ClientName, r.RedirectURI, r.Check, choices)
			}}
		svc.OAuth, svc.OAuthTenant, svc.OAuthDoor = remote, authority.OfferedIn, remote
		authority.OAuth = remote
	}
	inst.authority = authority
	if file := cfg.File(); file != "" {
		if inst.file, err = filepath.Abs(file); err != nil {
			return nil, err
		}
		svc.Reload = inst.reload
	}
	meter := httpapi.NewMeter(time.Now)
	inst.meter = meter
	meter.WAL = httpapi.FileSize(cfg.Database + "-wal")
	meter.Queue = func(ctx context.Context) (n int) {
		_ = db.QueryRowContext(ctx, `SELECT count(*) FROM job WHERE state IN (?, ?)`, jobs.Queued, jobs.Waiting).Scan(&n)
		return n
	}
	svc.Observe = meter.Call
	if inst.live != nil {
		inst.live.Engine.OnConnect = meter.Connection
		inst.live.OnUpdate = meter.Update
		inst.live.OnCall = meter.Telegram
		meter.ChatList = inst.live.ChatListState
	}
	inst.mcp = mcpapi.New(svc)
	inst.handler = httpapi.New(svc, authority, inst.mcp, db, meter)
	if remote != nil {
		mux := http.NewServeMux()
		mux.Handle("/.well-known/", remote.Handler())
		mux.Handle("/oauth/", remote.Handler())
		mux.Handle("/", inst.handler)
		inst.handler = mux
	}
	return inst, nil
}

func mayResearch(t config.Token) bool { return slices.Contains(t.Scopes, app.ScopeResearch) }

// close releases the database and the locks; the error says whether the last
// writes reached it.
func (i *instance) close() (err error) {
	if i.db != nil {
		err = i.db.Close()
	}
	if i.release != nil {
		i.release()
	}
	return err
}

// webhooks reads the hooks' secrets, which only the owner may be able to
// read.
func webhooks(cfg *config.Config) ([]webhook.Hook, error) {
	var out []webhook.Hook
	for _, w := range cfg.Webhooks {
		fi, err := os.Lstat(w.SecretFile)
		switch {
		case err != nil || !fi.Mode().IsRegular():
			return nil, fmt.Errorf("webhook %s: secret_file %s is not a file", w.Name, w.SecretFile)
		case runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0:
			return nil, fmt.Errorf("webhook %s: secret_file %s can be read by others; run chmod 600 on it", w.Name, w.SecretFile)
		}
		secret, err := os.ReadFile(w.SecretFile)
		if err != nil {
			return nil, err
		}
		secret = bytes.TrimSpace(secret)
		if len(secret) < 16 {
			return nil, fmt.Errorf("webhook %s: the secret is shorter than 16 characters", w.Name)
		}
		a, _ := cfg.HookAccount(w)
		out = append(out, webhook.Hook{Name: w.Name, URL: w.URL, Secret: secret, Account: a, Chats: w.Chats, Kinds: w.Kinds})
	}
	return out, nil
}

// begin starts what the service does by itself: the job worker, the approvals,
// the alerts and the webhooks. All of it ends with i.work.
func (i *instance) begin() error {
	start := func(name string, when bool, f func(ctx context.Context)) error {
		if !when {
			return nil
		}
		return i.work.Go(name, f)
	}
	return errors.Join(
		start("approval sweep", i.svc.Approvals != nil, func(ctx context.Context) {
			// Cards nobody decided in time count as denied.
			for sleep(ctx, 10*time.Second) {
				_ = recovery.Do(i.log, "approval sweep", func() error {
					i.svc.SweepApprovals(ctx)
					return nil
				})
			}
		}),
		start("upkeep", i.db != nil, func(ctx context.Context) {
			i.log.Info("upkeep deletes what is over", "what", i.keep.String())
			maintain.Run(ctx, i.db, i.keep, i.log)
		}),
		start("alerts", len(i.alerts) > 0, func(ctx context.Context) { i.svc.RunAlerts(ctx, i.alerts, i.log) }),
		start("webhooks", i.hooks != nil, func(ctx context.Context) { i.hooks.Run(ctx) }),
		start("job worker", i.runner != nil, func(ctx context.Context) {
			for ctx.Err() == nil {
				// Run returns early only when the store fails or on a panic
				// outside a step.
				// A worker that runs for a minute is well again.
				well := time.AfterFunc(time.Minute, func() { i.meter.Worker(false) })
				if err := recovery.Do(i.log, "job worker", func() error { return i.runner.Run(ctx) }); err != nil {
					i.log.Error("worker stopped; restarting", "err", err)
					i.meter.Worker(true)
				}
				well.Stop()
				sleep(ctx, 2*time.Second)
			}
		}),
	)
}

// sleep waits, and reports whether ctx is still there.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// connect keeps the accounts connected to Telegram until ctx ends.
func (i *instance) connect(ctx context.Context) {
	if i.telegram == nil {
		return
	}
	err := recovery.Do(i.log, "account connections", func() error { return i.telegram(ctx) })
	if err != nil && ctx.Err() == nil {
		i.log.Error("account connections stopped", "err", err)
	}
}

// How long each step of a stop takes at most. Together they stay below the 20 s
// after which the service manager kills the process.
var (
	writesTime     = 10 * time.Second // for changes that had begun
	answersTime    = 2 * time.Second  // for the last answers to go out
	disconnectTime = 3 * time.Second  // for Telegram, to save where the updates are
)

func serve(ctx context.Context, cfg *config.Config, getenv func(string) string, log *slog.Logger, afterListen func(context.Context, string) error) (err error) {
	// Before anything else: one that comes during an upgrade must not end it.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP)
	defer signal.Stop(signals)
	inst, err := build(ctx, cfg, getenv, log)
	if err != nil {
		return err
	}
	return inst.run(ctx, cfg, signals, afterListen)
}

// run serves until ctx ends, and closes the instance.
func (i *instance) run(ctx context.Context, cfg *config.Config, signals <-chan os.Signal, afterListen func(context.Context, string) error) (err error) {
	defer func() { err = errors.Join(err, i.close()) }()
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	if cfg.MetricsListen != "" {
		mln, err := net.Listen("tcp", cfg.MetricsListen)
		if err != nil {
			return err
		}
		metrics := &http.Server{Handler: http.NewServeMux(), ReadHeaderTimeout: 5 * time.Second}
		metrics.Handler.(*http.ServeMux).Handle("GET /metrics", i.meter.Handler())
		go func() { _ = metrics.Serve(mln) }()
		defer metrics.Close()
		i.log.Info("metrics", "address", mln.Addr().String())
	}
	var requests sync.WaitGroup
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			defer requests.Done()
			i.handler.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10,
	}
	srv.RegisterOnShutdown(i.mcp.Close) // an agent's open stream would keep it waiting
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Telegram stays connected until the last change is made.
	telegram, disconnect := context.WithCancel(context.Background())
	defer disconnect()
	disconnected := make(chan struct{})
	go func() { defer close(disconnected); i.connect(telegram) }()
	startupErr := errors.Join(i.begin(), i.work.Go("reload", func(ctx context.Context) { i.reloadOn(ctx, signals) }))
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	i.log.Info("serving", "address", ln.Addr().String(), "engine", cfg.Engine, "accounts", len(i.accounts))

	if afterListen != nil {
		startupErr = errors.Join(startupErr, afterListen(ctx, "http://"+ln.Addr().String()))
	}
	if startupErr != nil {
		cancel()
	}
	select {
	case err = <-served:
	case <-ctx.Done():
	}

	// The order matters: nothing new is let in while the server still answers,
	// then changes end while Telegram is connected, and the database, which
	// takes the outcome of each, closes last.
	i.log.Info("stopping")
	last, done := context.WithTimeout(context.Background(), writesTime)
	stopped := i.work.Stop(last)
	done()
	answers, done := context.WithTimeout(context.Background(), answersTime)
	if cut := srv.Shutdown(answers); cut != nil {
		i.log.Warn("stopping: connections were cut", "err", cut)
		_ = srv.Close()
	}
	done()
	within(time.Second, requests.Wait)
	disconnect()
	if !within(disconnectTime, func() { <-disconnected }) {
		i.log.Warn("stopping: Telegram connections did not end in time; the next start looks for missed updates")
	}
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return errors.Join(startupErr, err, stopped)
}

// within waits for f, at most for d, and reports whether it returned.
func within(d time.Duration, f func()) bool {
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}
