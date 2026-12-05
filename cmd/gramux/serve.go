package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/i-Naji/gramux"
	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/fixture"
	httpapi "github.com/i-Naji/gramux/internal/transport/admin"
	mcpapi "github.com/i-Naji/gramux/internal/transport/mcp"
)

func build(cfg *config.Config, log *slog.Logger) (http.Handler, error) {
	f, err := fixture.Parse(gramux.Fixture)
	if err != nil {
		return nil, err
	}
	svc := &app.Service{Accounts: cfg.Accounts(), Chats: fake.New(f), Log: log}
	return httpapi.New(cfg, mcpapi.New(svc)), nil
}

func serve(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	handler, err := build(cfg, log)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10,
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	log.Info("serving", "address", ln.Addr().String(), "accounts", len(cfg.AccountList))

	select {
	case err = <-served:
	case <-ctx.Done():
		stop, done := context.WithTimeout(context.Background(), 5*time.Second)
		err = srv.Shutdown(stop)
		done()
	}
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}
