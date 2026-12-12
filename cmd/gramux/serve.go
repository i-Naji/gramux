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
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/i-Naji/gramux"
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
	"github.com/i-Naji/gramux/internal/fixture"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/marks"
	"github.com/i-Naji/gramux/internal/mirror"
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
	db       *sqlite.DB
	runner   *jobs.Runner
	live     *gotd.Live
	fixture  *fake.Engine // set for the fixture engine
	accounts []engine.Account
	log      *slog.Logger
	svc      *app.Service
	hooks    *webhook.Runner
	alerts   []app.AlertRule
}

func build(cfg *config.Config, getenv func(string) string, log *slog.Logger) (*instance, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	inst := &instance{log: log}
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
	if err := os.MkdirAll(filepath.Dir(cfg.Database), 0700); err != nil {
		return nil, err
	}
	light := cfg.Light()
	features := databaseFeatures(cfg, light)
	db, err := sqlite.OpenFor(cfg.Database, features)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", cfg.Database, err)
	}
	inst.db = db

	var eng engine.Research
	var login engine.Login
	var bots map[engine.Account]bool
	var chat engine.Chats
	switch cfg.Engine {
	case config.EngineFixture:
		f, err := fixture.Parse(gramux.Fixture)
		if err != nil {
			_ = db.Close()
			return nil, err
		}
		inst.fixture = fake.New(f)
		eng, login, chat = inst.fixture, inst.fixture, inst.fixture
	case config.EngineGotd:
		inst.live = &gotd.Live{
			AppID: apiID, AppHash: apiHash, Dir: cfg.Sessions,
			Store: state.New(db), Chats: chats.New(db, time.Now), Engine: gotd.New(), Now: time.Now, Log: log,
		}
		if cfg.Mirror {
			inst.live.Mirror = mirror.New(db)
		}
		inst.live.Idle = cfg.Idle()
		inst.live.Light = light
		inst.live.Engine.TrackUsage = func(a engine.Account) bool { return inst.live.Idle > 0 || inst.live.Light[a] }
		if inst.live.Idle > 0 || len(inst.live.Light) > 0 {
			inst.live.Engine.Demand = inst.live.Demand
		}
		inst.live.BotStore = botstore.New(db, time.Now, time.Duration(cfg.BotDays)*24*time.Hour)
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

	limits := app.DefaultLimits()
	store := jobs.NewStore(db, time.Now)
	host, _ := os.Hostname()
	inst.runner = &jobs.Runner{
		Store: store, Owner: fmt.Sprintf("%s-%d", host, os.Getpid()),
		Lease: time.Minute, Poll: 2 * time.Second, Retry: 2 * time.Second, MaxFailures: 5,
		// Shorter than the lease, so a step that is cut off still holds
		// the job when it records the failure.
		StepTimeout: 40 * time.Second,
		OnError: func(j jobs.Job, err error) {
			log.Error("job step failed", "job", j.ID, "phase", j.Phase, "err", err)
		},
		Handler: &app.Worker{Research: eng, Outbox: outbox.New(db, time.Now, 2*time.Minute), Limits: limits, Now: time.Now},
	}
	svc := &app.Service{
		Jobs: store, Accounts: cfg.Accounts(), Limits: limits, Now: time.Now,
		Wake: inst.runner.Wake, Login: login, Research: eng, Chats: chat,
		FilesDir: cfg.FilesDir(), MaxFile: cfg.MaxFile(), ReadPDFs: cfg.ReadPDFs(),
		Actions: actions.NewStoreWithRetention(db, time.Now, time.Duration(cfg.ActionDays)*24*time.Hour), Log: log,
		Audit: audit.New(db, time.Now, time.Duration(cfg.AuditDays)*24*time.Hour),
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
		svc.ApprovalsByClient = cfg.Approvals != nil && cfg.Approvals.Elicit
		svc.ApprovalWindow = cfg.ApprovalWindow()
		if bot, ok := cfg.OwnerBot(); ok {
			svc.OwnerBot = bot
		}
		if bot, ok := cfg.ApprovalBot(); ok {
			svc.ApprovalBot, svc.ApprovalWindow = bot, cfg.ApprovalWindow()
			inst.live.OnApprovalPress = svc.HandlePress
		}
	}
	if !features.Research {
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
		inst.hooks = &webhook.Runner{Feed: feed, Hooks: hooks, Log: log, Client: &http.Client{Timeout: 20 * time.Second}}
	}
	var auth httpapi.Auth = cfg
	var remote *oauth.Server
	if cfg.OAuth != nil {
		remote = &oauth.Server{DB: db, Issuer: strings.TrimSuffix(cfg.OAuth.Issuer, "/"), Accesses: cfg.OAuth.Accesses,
			Ask: func(ctx context.Context, r oauth.Request, choices []string) error {
				return svc.AskOAuth(ctx, r.ID, r.Nonce, r.ClientName, r.RedirectURI, choices)
			}}
		svc.OAuth, svc.OAuthAccesses = remote, cfg.OAuth.Accesses
		auth = remoteAuth{cfg: cfg, oauth: remote}
	}
	inst.handler = httpapi.New(svc, auth, mcpapi.New(svc), db)
	if remote != nil {
		mux := http.NewServeMux()
		mux.Handle("/.well-known/", remote.Handler())
		mux.Handle("/oauth/", remote.Handler())
		mux.Handle("/", inst.handler)
		inst.handler = mux
	}
	return inst, nil
}

// close releases the database; the error says whether the last writes reached it.
func (i *instance) close() error { return i.db.Close() }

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

// work runs the job worker and the account connections until ctx ends.
func (i *instance) work(ctx context.Context) {
	var wg sync.WaitGroup
	if i.svc != nil && i.svc.Approvals != nil {
		// Cards nobody decided in time count as denied.
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case <-time.After(10 * time.Second):
					_ = recovery.Do(i.log, "approval sweep", func() error {
						i.svc.SweepApprovals(ctx)
						return nil
					})
				}
			}
		}()
	}
	if len(i.alerts) > 0 && i.svc != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			i.svc.RunAlerts(ctx, i.alerts, i.log)
		}()
	}
	if i.hooks != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			i.hooks.Run(ctx)
		}()
	}
	if i.runner != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				// Run returns early only when the store fails or on a panic
				// outside a step.
				if err := recovery.Do(i.log, "job worker", func() error { return i.runner.Run(ctx) }); err != nil {
					i.log.Error("worker stopped; restarting", "err", err)
				}
				select {
				case <-ctx.Done():
				case <-time.After(2 * time.Second):
				}
			}
		}()
	}
	if i.live != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := recovery.Do(i.log, "account connections", func() error { return i.live.Run(ctx, i.accounts) })
			if err != nil && ctx.Err() == nil {
				i.log.Error("account connections stopped", "err", err)
			}
		}()
	}
	wg.Wait()
}

func serve(ctx context.Context, cfg *config.Config, getenv func(string) string, log *slog.Logger, afterListen func(context.Context, string) error) (err error) {
	inst, err := build(cfg, getenv, log)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, inst.close()) }()
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler: inst.handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10,
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	worked := make(chan struct{})
	go func() { defer close(worked); inst.work(ctx) }()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	log.Info("serving", "address", ln.Addr().String(), "engine", cfg.Engine, "accounts", len(inst.accounts))

	var startupErr error
	if afterListen != nil {
		startupErr = afterListen(ctx, "http://"+ln.Addr().String())
		if startupErr != nil {
			cancel()
		}
	}
	select {
	case err = <-served:
	case <-ctx.Done():
		stop, done := context.WithTimeout(context.Background(), 5*time.Second)
		err = srv.Shutdown(stop)
		done()
	}
	cancel()
	<-worked
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return errors.Join(startupErr, err)
}

func databaseFeatures(cfg *config.Config, light map[engine.Account]bool) sqlite.Features {
	features := sqlite.Features{Normal: len(light) < len(cfg.AccountList), Mirror: cfg.Mirror}
	for _, t := range cfg.Tokens {
		features.Research = features.Research || slices.Contains(t.Scopes, app.ScopeResearch)
		features.Bots = features.Bots || slices.Contains(t.Scopes, app.ScopeInteract)
		features.Join = features.Join || slices.Contains(t.Scopes, app.ScopeJoin)
	}
	return features
}

// remoteAuth knows the configured tokens and those OAuth issued, which
// stand for a configured access.
type remoteAuth struct {
	cfg   *config.Config
	oauth *oauth.Server
}

func (a remoteAuth) Grant(token string) (app.Grant, bool) {
	if strings.HasPrefix(token, oauth.Prefix) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		name, ok := a.oauth.Resolve(ctx, token)
		if !ok {
			return app.Grant{}, false
		}
		return a.cfg.GrantNamed(name)
	}
	return a.cfg.Grant(token)
}

func (a remoteAuth) Expired(token string) (time.Time, bool) { return a.cfg.Expired(token) }

func (a remoteAuth) ResourceMetadata() string { return a.oauth.ResourceMetadata() }
