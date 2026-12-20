package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/i-Naji/gramux"
	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/audit"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/files"
	"github.com/i-Naji/gramux/internal/fixture"
	"github.com/i-Naji/gramux/internal/identity"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/journal"
	"github.com/i-Naji/gramux/internal/maintain"
	"github.com/i-Naji/gramux/internal/marks"
	"github.com/i-Naji/gramux/internal/oauth"
	"github.com/i-Naji/gramux/internal/outbox"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/private"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/transport/httpapi"
	"github.com/i-Naji/gramux/internal/transport/mcpapi"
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
// process until the instance is closed, and opens the database; ctx ends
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
		// A background service sees no terminal's variables, so the ID and the
		// hash may come from the configuration and its private hash file.
		creds, err := apiCredentials(cfg, getenv)
		if err != nil {
			return nil, err
		}
		if !creds.complete() {
			return nil, errNoAPI
		}
		apiID, apiHash = creds.ID, creds.Hash
		if err := private.MkdirAll(cfg.Sessions); err != nil {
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
			for _, file := range []string{src.StringFile, src.PasscodeFile} {
				if file != "" && errors.Is(private.Check(file), private.ErrShared) {
					log.Warn("others can read a file that opens a Telegram account", "account", a.String(), "file", file, "run", private.Advice(file))
				}
			}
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
		FilesDir: cfg.FilesDir(), MaxFile: cfg.MaxFile(),
		Actions: journal.NewStore(db, time.Now), Log: log,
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
	meter.Grants = authority.All
	if inst.live != nil {
		inst.live.Engine.OnConnect = meter.Connection
		inst.live.OnUpdate = meter.Update
		inst.live.OnCall = meter.Telegram
		inst.live.OnEnded, inst.live.ConfigArg = svc.LoginEnded, inst.configArg()
		meter.Ended = inst.live.Ended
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

// configArg names the configuration for a command, unless it is the default.
func (i *instance) configArg() string {
	if i.file == "" {
		return ""
	}
	return diag.ConfigArg(i.file, nil)
}

func mayResearch(t config.Token) bool { return slices.Contains(t.Scopes, policy.ScopeResearch) }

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
		switch checkPrivateFile(w.SecretFile) {
		case fileNotRegular:
			return nil, fmt.Errorf("webhook %s: secret_file %s is not a file", w.Name, w.SecretFile)
		case fileShared:
			return nil, fmt.Errorf("webhook %s: secret_file %s can be read by others; run %s", w.Name, w.SecretFile, private.Advice(w.SecretFile))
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
