// Package httpapi is the HTTP entry point. It binds each request to the
// principal of its bearer token and calls the use cases in package app; the MCP
// endpoint is mounted behind the same check.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/i-Naji/gramux/internal/app"
)

// TransferTime is how long a request that moves a file, and an MCP call,
// may take to answer: a file of gigabytes outlasts the server's usual
// write timeout.
var TransferTime = 30 * time.Minute

// long gives a request TransferTime to answer.
func long(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(TransferTime))
}

// Pinger reports whether the store answers.
type Pinger interface {
	PingContext(ctx context.Context) error
}

const (
	maxBody = 64 << 10
	// maxFileBody holds a file sent as base64 in the request.
	maxFileBody = app.MaxFileData*4/3 + 64<<10
	// maxMCPBody is a tool call, a file sent as base64 among them, plus the
	// protocol's envelope.
	maxMCPBody = maxFileBody + 64<<10
)

type apiError = app.Problem

func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// statuses gives each code of app.Code its HTTP status.
var statuses = map[string]int{
	"invalid_request":       http.StatusBadRequest,
	"forbidden":             http.StatusForbidden,
	"denied":                http.StatusForbidden,
	"not_found":             http.StatusNotFound,
	"not_ready":             http.StatusConflict,
	"key_reused":            http.StatusConflict,
	"rejected":              http.StatusConflict,
	"account_not_connected": http.StatusConflict,
	"other_user":            http.StatusConflict,
	"flood_wait":            http.StatusTooManyRequests,
	"limited":               http.StatusTooManyRequests,
	"unsupported":           http.StatusNotImplemented,
	"partly_sent":           http.StatusConflict,
	"too_many_waiting":      http.StatusTooManyRequests,
	"cap_reached":           http.StatusTooManyRequests,
	"not_sent":              http.StatusServiceUnavailable,
	"unavailable":           http.StatusServiceUnavailable,
	"loading":               http.StatusServiceUnavailable,
	"file_too_large":        http.StatusRequestEntityTooLarge,
}

// Status is the HTTP status of a problem's code.
func Status(code string) int {
	if s, ok := statuses[code]; ok {
		return s
	}
	return http.StatusInternalServerError
}

func fail(w http.ResponseWriter, err error) {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		write(w, http.StatusRequestEntityTooLarge, map[string]any{"error": apiError{Code: "too_large", Message: "the request body is too large",
			Action: "send less; put a large file in the files folder and give its path"}})
		return
	}
	p := app.Explain(err)
	if p.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(p.RetryAfter))
	}
	write(w, Status(p.Code), map[string]any{"error": p})
}
