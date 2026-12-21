package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/usage"
)

// router registers routes behind the token check.
type router struct {
	mux  *http.ServeMux
	auth policy.Authority
	log  *slog.Logger // may be nil
	work *app.Work    // may be nil
	fail failures
}

// statusWriter remembers the status a handler wrote.
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) { w.code = code; w.ResponseWriter.WriteHeader(code) }

// Unwrap lets http.ResponseController reach the connection.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush keeps streaming answers streaming.
func (w *statusWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

func requestID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// with runs a handler for the principal of the request's token, which the
// request's context carries from then on.
func (rt *router) with(h func(w http.ResponseWriter, r *http.Request, g policy.Grant)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		p, err := policy.Principal{}, policy.ErrUnknownToken
		if ok && token != "" {
			p, err = rt.auth.Authenticate(token)
		}
		var expired *policy.ExpiredError
		switch {
		case err == nil:
		case errors.Is(err, policy.ErrUnknownToken) || errors.As(err, &expired):
			if rt.log != nil && rt.fail.first(host(r), time.Now()) {
				rt.log.Warn("request refused: unknown or expired token", "id", requestID(), "path", r.URL.Path)
			}
			challenge := `Bearer realm="gramux"`
			if m, can := rt.auth.(interface{ ResourceMetadata() string }); can && m.ResourceMetadata() != "" {
				challenge += `, resource_metadata="` + m.ResourceMetadata() + `"`
			}
			w.Header().Set("WWW-Authenticate", challenge)
			write(w, http.StatusUnauthorized, map[string]any{"error": apiError{Code: "unauthorized", Message: err.Error()}})
			return
		default:
			// A client gives up a token that gets a 401; this one may be good.
			if rt.log != nil {
				rt.log.Error("a token could not be checked", "err", err)
			}
			write(w, http.StatusServiceUnavailable, map[string]any{"error": apiError{Code: "unavailable", Message: "the token cannot be checked now",
				Action: "try again in a moment"}})
			return
		}
		// What the request uses counts as in use until it is answered.
		ctx, end := usage.Begin(policy.WithPrincipal(r.Context(), p), nil)
		defer end()
		if rt.log == nil || strings.HasPrefix(r.URL.Path, "/mcp") { // an MCP call logs its own line
			h(w, r.WithContext(ctx), p.Grant)
			return
		}
		sw, began := &statusWriter{ResponseWriter: w, code: http.StatusOK}, time.Now()
		defer func() {
			rt.log.Info("request", "id", requestID(), "access", p.Grant.Name, "route", r.Pattern,
				"status", sw.code, "ms", time.Since(began).Milliseconds())
		}()
		h(sw, r.WithContext(ctx), p.Grant)
	}
}

// answer writes what run returns, or its problem.
func answer(w http.ResponseWriter, run func() (any, error)) {
	v, err := run()
	if err != nil {
		fail(w, err)
		return
	}
	write(w, http.StatusOK, v)
}

// Login status accepts no query parameters.
func get[Q any](rt *router, pattern string, call func(r *http.Request, g policy.Grant, q Q) (any, error)) {
	rt.mux.HandleFunc("GET "+pattern, rt.with(func(w http.ResponseWriter, r *http.Request, g policy.Grant) {
		var q Q
		if r.URL.RawQuery != "" {
			err := &app.InputError{Field: "query", Problem: "unexpected query parameters"}
			fail(w, err)
			return
		}
		answer(w, func() (any, error) {
			ctx, end, err := rt.work.Read(r.Context())
			if err != nil {
				return nil, err
			}
			defer end()
			return call(r.WithContext(ctx), g, q)
		})
	}))
}

// post registers a route whose JSON body, at most maxBody, fills B.
func post[B any](rt *router, pattern string, call func(r *http.Request, g policy.Grant, b B) (any, error)) {
	rt.mux.HandleFunc("POST "+pattern, rt.with(func(w http.ResponseWriter, r *http.Request, g policy.Grant) {
		var b B
		if err := decode(w, r, maxBody, &b); err != nil {
			fail(w, err)
			return
		}
		answer(w, func() (any, error) {
			ctx, end, err := rt.work.Read(r.Context()) // what changes something is let in below
			if err != nil {
				return nil, err
			}
			defer end()
			return call(r.WithContext(ctx), g, b)
		})
	}))
}

// none is the body of a route that takes none.
type none struct{}

// decode reads one JSON object of at most limit bytes into v. The
// decoder's own words name Go types; they are said plainly instead.
func decode(w http.ResponseWriter, r *http.Request, limit int64, v any) error {
	if _, empty := v.(*none); empty {
		return nil
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		var wrongType *json.UnmarshalTypeError
		var noTime *time.ParseError
		unknown, isUnknown := strings.CutPrefix(err.Error(), "json: unknown field ")
		switch {
		case errors.As(err, &tooBig):
			return err
		case errors.As(err, &wrongType) && wrongType.Field != "":
			return &app.InputError{Field: wrongType.Field, Problem: "has the wrong type of value"}
		case errors.As(err, &noTime):
			return &app.InputError{Field: "body", Problem: "has a time that is not RFC 3339, such as 2026-12-13T08:00:00+03:30"}
		case isUnknown:
			return &app.InputError{Field: "body", Problem: "has a field this request does not take: " + unknown}
		}
		return &app.InputError{Field: "body", Problem: "is not valid JSON"}
	}
	if _, err := dec.Token(); err != io.EOF {
		return &app.InputError{Field: "body", Problem: "must be one JSON object and nothing after it"}
	}
	return nil
}

// New builds the handler. mcp is served at /mcp for authenticated callers.
func New(svc *app.Service, auth policy.Authority, mcp http.Handler, store Pinger, meter ...*Meter) http.Handler {
	rt := &router{mux: http.NewServeMux(), auth: auth, log: svc.Log, work: svc.Work, fail: failures{max: 1000}}
	var m *Meter
	if len(meter) > 0 {
		m = meter[0]
	}
	rt.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	rt.mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if svc.Work.Stopping() {
			write(w, http.StatusServiceUnavailable, map[string]string{"status": "stopping"})
			return
		}
		// A disconnected account does not count: a restart cannot fix it.
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if err := store.PingContext(ctx); err != nil {
			write(w, http.StatusServiceUnavailable, map[string]string{"status": "store unavailable"})
			return
		}
		if m.workerDown() {
			write(w, http.StatusServiceUnavailable, map[string]string{"status": "worker failing"})
			return
		}
		write(w, http.StatusOK, map[string]string{"status": "ready"})
	})

	get(rt, "/admin/status", func(r *http.Request, g policy.Grant, _ none) (any, error) {
		if !g.Can(policy.ScopeAccounts) {
			return nil, policy.ErrForbidden
		}
		return m.status(r, svc, g)
	})

	// Connecting an account.
	const account = "/admin/accounts/{account}"
	post(rt, account+"/login", func(r *http.Request, g policy.Grant, _ none) (any, error) {
		return svc.LoginStart(r.Context(), g, r.PathValue("account"))
	})
	get(rt, account+"/login", func(r *http.Request, g policy.Grant, _ none) (any, error) {
		return svc.LoginStatus(r.Context(), g, r.PathValue("account"))
	})
	post(rt, account+"/login/repair", func(r *http.Request, g policy.Grant, _ none) (any, error) {
		return svc.LoginRepair(r.Context(), g, r.PathValue("account"))
	})
	post(rt, account+"/logout", func(r *http.Request, g policy.Grant, _ none) (any, error) {
		return svc.Logout(r.Context(), g, r.PathValue("account"))
	})
	post(rt, account+"/login/phone", func(r *http.Request, g policy.Grant, b struct {
		Phone string `json:"phone"`
	}) (any, error) {
		return svc.LoginPhone(r.Context(), g, r.PathValue("account"), b.Phone)
	})
	post(rt, account+"/login/code", func(r *http.Request, g policy.Grant, b struct {
		Code string `json:"code"`
	}) (any, error) {
		return svc.LoginCode(r.Context(), g, r.PathValue("account"), b.Code)
	})
	post(rt, account+"/login/resend", func(r *http.Request, g policy.Grant, _ none) (any, error) {
		return svc.LoginResend(r.Context(), g, r.PathValue("account"))
	})
	post(rt, account+"/login/password", func(r *http.Request, g policy.Grant, b struct {
		Password string `json:"password"`
	}) (any, error) {
		return svc.LoginPassword(r.Context(), g, r.PathValue("account"), b.Password)
	})
	get(rt, "/admin/bots", func(r *http.Request, g policy.Grant, _ none) (any, error) {
		bots, err := svc.BotHealth(r.Context(), g)
		return map[string]any{"bots": bots}, err
	})
	// It reads the file the service was started with, and takes nothing else.
	post(rt, "/admin/reload", func(r *http.Request, g policy.Grant, _ none) (any, error) {
		if n, _ := io.ReadFull(r.Body, make([]byte, 1)); n > 0 || r.URL.RawQuery != "" {
			return nil, &app.InputError{Field: "body", Problem: "must be empty: the service reads the file it was started with"}
		}
		return svc.ReloadAccesses(r.Context(), g)
	})
	// Letting new remote clients in.
	post(rt, "/admin/oauth/open", func(r *http.Request, g policy.Grant, b struct {
		Minutes int `json:"minutes"`
	}) (any, error) {
		return svc.OpenOAuth(r.Context(), g, b.Minutes)
	})
	post(rt, "/admin/oauth/close", func(r *http.Request, g policy.Grant, _ none) (any, error) {
		return svc.CloseOAuth(r.Context(), g)
	})
	for _, path := range []string{"/admin/accounts", "/admin/accounts/{account}", "/admin/stats"} {
		rt.mux.HandleFunc("GET "+path, rt.with(func(w http.ResponseWriter, r *http.Request, g policy.Grant) {
			if !g.Can(policy.ScopeAccounts) {
				fail(w, policy.ErrForbidden)
				return
			}
			if id := r.PathValue("account"); id != "" {
				if !slices.Contains(g.Accounts, id) {
					fail(w, policy.ErrForbidden)
					return
				}
				write(w, 200, map[string]string{"account": id})
				return
			}
			if path == "/admin/stats" {
				open, err := svc.OpenActions(r.Context(), g)
				if err != nil {
					fail(w, err)
					return
				}
				write(w, 200, map[string]int{"accounts": len(g.Accounts), "goroutines": runtime.NumGoroutine(), "open_actions": open})
				return
			}
			write(w, 200, map[string]any{"accounts": g.Accounts})
		}))
	}
	if mcp != nil {
		serve := rt.with(func(w http.ResponseWriter, r *http.Request, _ policy.Grant) {
			long(w)
			r.Body = http.MaxBytesReader(w, r.Body, app.MaxCallBody)
			mcp.ServeHTTP(w, r)
		})
		rt.mux.Handle("/mcp", serve)
		rt.mux.Handle("/mcp/session", serve)
	}
	return rt.mux
}
