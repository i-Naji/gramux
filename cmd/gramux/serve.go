package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/i-Naji/gramux"
	"github.com/i-Naji/gramux/internal/actions"
	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/fixture"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	httpapi "github.com/i-Naji/gramux/internal/transport/admin"
	mcpapi "github.com/i-Naji/gramux/internal/transport/mcp"
)

// instance is one composed service: the entry points, the worker and, for
// the live engine, the account connections.
type instance struct {
	handler  http.Handler
	db       *sqlite.DB
	live     *gotd.Live
	fixture  *fake.Engine // set for the fixture engine
	accounts []engine.Account
	log      *slog.Logger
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
	db, err := sqlite.Open(cfg.Database)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", cfg.Database, err)
	}
	inst.db = db

	var login engine.Login
	var chat engine.Chats
	switch cfg.Engine {
	case config.EngineFixture:
		f, err := fixture.Parse(gramux.Fixture)
		if err != nil {
			db.Close()
			return nil, err
		}
		inst.fixture = fake.New(f)
		login, chat = inst.fixture, inst.fixture
	case config.EngineGotd:
		inst.live = &gotd.Live{
			AppID: apiID, AppHash: apiHash, Dir: cfg.Sessions,
			Store: state.New(db), Chats: chats.New(db, time.Now), Engine: gotd.New(), Now: time.Now, Log: log,
		}
		inst.live.Idle = cfg.Idle()
		inst.live.Light = light
		inst.live.Engine.TrackUsage = func(a engine.Account) bool { return inst.live.Idle > 0 || inst.live.Light[a] }
		if inst.live.Idle > 0 || len(inst.live.Light) > 0 {
			inst.live.Engine.Demand = inst.live.Demand
		}
		inst.live.Sources = map[engine.Account]gotd.AuthSource{}
		for a, src := range cfg.SessionSources() {
			inst.live.Sources[a] = gotd.AuthSource{
				TData: src.TData, TDataAccount: src.TDataAccount, PasscodeFile: src.PasscodeFile, StringFile: src.StringFile,
			}
		}
		login, chat = inst.live, inst.live.Engine
	}

	svc := &app.Service{
		Accounts: cfg.Accounts(), Now: time.Now,
		Login: login, Chats: chat,
		FilesDir: cfg.FilesDir(), MaxFile: cfg.MaxFile(),
		Actions: actions.NewStoreWithRetention(db, time.Now, time.Duration(cfg.ActionDays)*24*time.Hour), Log: log,
	}
	if inst.live != nil {
		svc.Light = inst.live.Light
	}
	var auth httpapi.Auth = cfg
	inst.handler = httpapi.New(svc, auth, mcpapi.New(svc))
	return inst, nil
}

func (i *instance) close() { i.db.Close() }

// work runs the account connections until ctx ends.
func (i *instance) work(ctx context.Context) {
	var wg sync.WaitGroup
	if i.live != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := i.live.Run(ctx, i.accounts); err != nil && ctx.Err() == nil {
				i.log.Error("account connections stopped", "err", err)
			}
		}()
	}
	wg.Wait()
}

func serve(ctx context.Context, cfg *config.Config, getenv func(string) string, log *slog.Logger, afterListen func(context.Context, string) error) error {
	inst, err := build(cfg, getenv, log)
	if err != nil {
		return err
	}
	defer inst.close()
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
