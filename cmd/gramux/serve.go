package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	mcpapi "github.com/i-Naji/gramux/internal/transport/mcp"
)

func serve(ctx context.Context, address string) error {
	eng, err := open()
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpapi.New(eng, account))
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	slog.Info("serving", "address", ln.Addr().String())
	select {
	case err = <-served:
	case <-ctx.Done():
		stop, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		err = srv.Shutdown(stop)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
