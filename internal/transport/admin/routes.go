package httpapi

import (
	"net/http"

	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/app"
)

// router registers routes behind the token check.
type router struct {
	mux  *http.ServeMux
	auth Auth
}

// with runs a handler for the grant of the request's token.
func (rt *router) with(h func(w http.ResponseWriter, r *http.Request, g app.Grant)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		g, known := rt.auth.Grant(token)
		if !ok || token == "" || !known {
			challenge := `Bearer realm="gramux"`
			if m, can := rt.auth.(interface{ ResourceMetadata() string }); can {
				challenge += `, resource_metadata="` + m.ResourceMetadata() + `"`
			}
			w.Header().Set("WWW-Authenticate", challenge)
			msg := "a valid bearer token is required"
			if e, can := rt.auth.(interface {
				Expired(string) (time.Time, bool)
			}); can && token != "" {
				if at, gone := e.Expired(token); gone {
					msg = "this access expired at " + at.UTC().Format(time.RFC3339) + ""
				}
			}
			write(w, http.StatusUnauthorized, map[string]any{"error": apiError{Code: "unauthorized", Message: msg}})
			return
		}
		h(w, r, g)
	}
}

// New builds the handler. mcp is served at /mcp for authenticated callers.
func New(auth Auth, mcp http.Handler) http.Handler {
	rt := &router{mux: http.NewServeMux(), auth: auth}
	if mcp != nil {
		serve := rt.with(func(w http.ResponseWriter, r *http.Request, g app.Grant) {
			long(w)
			r.Body = http.MaxBytesReader(w, r.Body, maxMCPBody)
			mcp.ServeHTTP(w, r.WithContext(app.WithGrant(r.Context(), g)))
		})
		rt.mux.Handle("/mcp", serve)
	}
	return rt.mux
}
