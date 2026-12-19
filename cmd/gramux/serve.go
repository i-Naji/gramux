package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/maintain"
	"github.com/i-Naji/gramux/internal/recovery"
)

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
			for engine.Sleep(ctx, 10*time.Second) == nil {
				_ = recovery.Do(i.log, "approval sweep", func() error {
					i.svc.SweepApprovals(ctx)
					return nil
				})
			}
		}),
		start("owner questions", len(i.svc.OwnerBots) > 0 && i.svc.BotStore != nil, func(ctx context.Context) {
			ticker := time.NewTicker(10 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				case <-i.svc.BotStore.QuestionEnded:
				}
				_ = recovery.Do(i.log, "owner questions", func() error { i.svc.SweepQuestions(ctx); return nil })
			}
		}),
		start("retention", i.db != nil, func(ctx context.Context) {
			i.log.Info("retention deletes what is over", "what", i.keep.String())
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
				_ = engine.Sleep(ctx, 2*time.Second)
			}
		}),
	)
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
	// Before anything else: one that comes during startup must not end it.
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

func (c *cli) serveCmd(ctx context.Context, args []string) (err error) {
	fs := c.flags("serve", c.out)
	path := fs.String("config", "", "configuration file")
	format := fs.String("log-format", "text", "log format: text or json")
	level := fs.String("log-level", "info", "log level: debug, info, warn or error")
	logTo := fs.String("log-file", "", "write the log to this file, and keep it and one older to 10 MB each (default: standard error)")
	if done, err := parse(fs, args); done {
		return err
	}
	var lv slog.Level
	if err := lv.UnmarshalText([]byte(*level)); err != nil {
		return fmt.Errorf("--log-level %q: want debug, info, warn or error", *level)
	}
	opts := &slog.HandlerOptions{Level: lv}
	var h slog.Handler
	out := c.errOut
	if *logTo != "" {
		f, err := openLog(*logTo, maxLog)
		if err != nil {
			return fmt.Errorf("--log-file: %w", err)
		}
		defer func() { _ = f.Close() }()
		out = f
	}
	switch *format {
	case "text":
		h = slog.NewTextHandler(out, opts)
	case "json":
		h = slog.NewJSONHandler(out, opts)
	default:
		return fmt.Errorf("--log-format %q: want text or json", *format)
	}
	if *logTo != "" {
		// Nobody sees the terminal of a background service.
		defer func() {
			if err != nil {
				slog.New(h).Error("gramux serve ended", "err", err)
			}
		}()
	}
	cfg, file, err := c.loadConfig(*path)
	if err != nil {
		return err
	}
	if err := c.notServing(ctx, cfg, file); err != nil {
		return err
	}
	return serve(ctx, cfg, c.getenv, slog.New(h), nil)
}
