package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealthSucceedsOnlyWhenTheServiceIsReady(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			t.Errorf("asked %s", r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"status":"stopping"}`))
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		c := &cli{out: &out, errOut: &out, getenv: func(string) string { return "" }}
		err := c.run(context.Background(), append([]string{"health"}, args...))
		return out.String(), err
	}
	if out, err := run("--addr", addr); err != nil || !strings.Contains(out, "ready") {
		t.Fatalf("ready service: %q %v", out, err)
	}
	status = http.StatusServiceUnavailable
	if _, err := run("--addr", addr); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("service that is stopping: %v", err)
	}
	srv.Close()
	if _, err := run("--addr", addr, "--timeout", "500ms"); err == nil {
		t.Fatal("no service at the address was reported ready")
	}
}
