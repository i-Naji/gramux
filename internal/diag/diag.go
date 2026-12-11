// Package diag reports on an instance: what is configured, whether the
// service answers, and whether an agent's credential reaches MCP. Every
// check is bounded and reads nothing from Telegram: no messages, no login
// attempts, no writes.
package diag

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"time"
)

// Status is the outcome of a check.
type Status string

const (
	OK          Status = "ok"
	Fail        Status = "fail"
	Unavailable Status = "unavailable"
)

// BaseURL is the address local clients use for a listen address: a
// wildcard host is reached on loopback.
func BaseURL(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://" + listen
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
		if ip != nil && ip.To4() == nil {
			host = "::1"
		}
	}
	return "http://" + net.JoinHostPort(host, port)
}

// client never follows redirects, so a bearer token never goes anywhere
// but where it was sent.
func client(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		// One connection per call, closed after it: a check leaves nothing
		// open on the service.
		Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
	}
}

// Reach is what a probe of the service found.
type Reach struct {
	Status Status
}

// Probe asks base/path once.
func Probe(ctx context.Context, base, path string, timeout time.Duration) Reach {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return Reach{Fail}
	}
	res, err := client(timeout).Do(req)
	if err != nil {
		return Reach{Unavailable}
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	var v struct{ Status string }
	_ = json.Unmarshal(body, &v)
	if res.StatusCode != http.StatusOK {
		return Reach{Fail}
	}
	return Reach{OK}
}
