package mcpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Handler serves MCP at /mcp and /mcp/session. It must sit behind the HTTP
// layer's token check: a request with no principal in its context gets no
// tools and no session.
type Handler struct {
	servers  serverCache
	sessions sessionLimit
	stands   func(context.Context, policy.Principal) error
	plain    http.Handler // /mcp
	session  http.Handler // /mcp/session
}

// sessionIdle is how long a session at /mcp/session lasts without a call.
const sessionIdle = 30 * time.Minute

// New returns the MCP handler. At /mcp the SDK
// keeps no state between requests; see session.go for what an agent's
// session is there. Each request is served by a server, which is built on a
// credential's first request and kept, since what a grant allows does not
// change while the service runs. Two credentials never share one, also when
// their grants are equal.
func New(svc *app.Service) *Handler { return newHandler(svc, sessionIdle) }

// Close ends the sessions of /mcp/session, with what they read or wait for and
// the streams they hold open.
func (h *Handler) Close() { h.sessions.close() }

// EndLeftBehind ends the sessions, with their streams, of callers whose access
// is gone or changed, and returns how many. Run it after the accesses were
// replaced. One whose access cannot be looked up stays: each of its requests is
// checked by itself.
func (h *Handler) EndLeftBehind(ctx context.Context) int {
	return h.sessions.closeWhere(func(p policy.Principal) bool { return errors.Is(h.stands(ctx, p), policy.ErrAccessEnded) })
}

func newHandler(svc *app.Service, idle time.Duration) *Handler {
	h := &Handler{stands: svc.Stands}
	h.sessions.stands = svc.Stands
	factory := func(sessions bool) func(r *http.Request) *mcp.Server {
		return func(r *http.Request) *mcp.Server {
			p, _ := policy.PrincipalFrom(r.Context())
			g := p.Grant
			choice, err := chosen(r.URL.Query().Get("tools"))
			if err != nil {
				return nil
			}
			if g, err = narrowed(g, r.URL.Query().Get("account")); err != nil {
				return nil
			}
			elicits := sessions && svc.ApprovalsByClient != nil && svc.ApprovalsByClient(p)
			key := p.Credential + "\x00" + grantKey(g) + choice + fmt.Sprint(sessions, elicits)
			return h.servers.get(key, func() *mcp.Server {
				s := server(svc, g, choice)
				if elicits {
					s.elicit = elicitApproval(svc, g)
				}
				allLight := len(g.Accounts) > 0
				for _, id := range g.Accounts {
					if !svc.Light[engine.Account{Tenant: g.Tenant, User: id}] {
						allLight = false
						break
					}
				}
				if allLight {
					s.RemoveTools("wait_all")
				}
				if allBots(svc, g) {
					// A bot reads what it received and writes as itself; the
					// rest is not for it.
					var drop []string
					for name := range s.inputs {
						if !botOnly[name] {
							drop = append(drop, name)
						}
					}
					s.RemoveTools(drop...)
				}
				if !allBots(svc, g) && !g.AskOnly() {
					resources(s.Server, svc, g)
					prompts(s.Server, g)
				}
				s.AddReceivingMiddleware(brief(g, s.inputs))
				s.AddReceivingMiddleware(aliases(svc, g))
				if sessions {
					s.AddReceivingMiddleware(noteOpening)
				}
				s.AddReceivingMiddleware(admit(svc, func(tool string) bool { return s.reading[tool] }, &h.sessions))
				s.AddReceivingMiddleware(contained(svc, func(tool string) bool { _, ok := s.inputs[tool]; return ok })) // last, so around all of them
				return s.Server
			})
		}
	}
	h.plain = withSessions(withRequest(mcp.NewStreamableHTTPHandler(factory(false), &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: app.MaxCallBody, Logger: svc.Log,
		// The SDK refuses a request that reaches a loopback listener under
		// another host name, to stop DNS rebinding from a browser. Here
		// every request carries a bearer token a web page does not have,
		// and the service is meant to sit behind a proxy with its own name.
		DisableLocalhostProtection: true,
	})))
	// /mcp/session keeps a session per client, so the server can ask the
	// client something in the middle of a call: an approval, there. The SDK
	// binds each session to the UserID of the request that opened it, and
	// answers 403 to any other.
	bound := auth.RequireBearerToken(tokenInfo, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})
	h.session = bound(h.sessions.around(mcp.NewStreamableHTTPHandler(factory(true), &mcp.StreamableHTTPOptions{
		SessionTimeout: idle, DisableLocalhostProtection: true, MaxRequestBodyBytes: app.MaxCallBody, Logger: svc.Log,
	})))
	return h
}

// tokenInfo tells the SDK who sent a request. The HTTP layer has checked the
// token; a token that lasts for ever has no expiry.
func tokenInfo(ctx context.Context, _ string, _ *http.Request) (*auth.TokenInfo, error) {
	p, ok := policy.PrincipalFrom(ctx)
	if !ok || p.Credential == "" {
		return nil, auth.ErrInvalidToken
	}
	return &auth.TokenInfo{UserID: p.Credential, Expiration: p.Expires}, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	own := r.URL.Path == "/mcp/session"
	if own && r.Header.Get(sessionHeader) != "" {
		// What the session serves was settled when it was opened. Whether it
		// is the caller's comes before anything else is said of the request.
		h.session.ServeHTTP(w, r)
		return
	}
	_, err := chosen(r.URL.Query().Get("tools"))
	if err == nil {
		p, _ := policy.PrincipalFrom(r.Context())
		_, err = narrowed(p.Grant, r.URL.Query().Get("account"))
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if own {
		h.session.ServeHTTP(w, r)
		return
	}
	h.plain.ServeHTTP(w, r)
}
