package mcpapi

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/i-Naji/gramux/internal/app"
)

// maxSessions is how many sessions of /mcp/session one credential may have
// at once. The SDK keeps each until it is closed or was idle for long.
const maxSessions = 32

// sessionLimit counts the sessions of each credential. A place is taken
// before the SDK makes a session and given back when that session has ended,
// whatever ended it, or was never made.
type sessionLimit struct {
	mu     sync.Mutex
	count  map[string]int // by credential
	open   map[*mcp.ServerSession]bool
	closed bool
}

// opening is a request that may open a session. The server's middleware puts
// the session in it, since the SDK does not say which one it made.
type opening struct {
	session atomic.Pointer[mcp.ServerSession]
}

type openingKey struct{}

// noteOpening hands a new session to the request that opened it. Every call
// of a session carries the values of that request's context.
func noteOpening(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if o, ok := ctx.Value(openingKey{}).(*opening); ok {
			if s, ok := req.GetSession().(*mcp.ServerSession); ok {
				o.session.CompareAndSwap(nil, s)
			}
		}
		return next(ctx, method, req)
	}
}

// around limits the requests to next that open a session.
func (l *sessionLimit) around(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get(sessionHeader) != "" {
			next.ServeHTTP(w, r)
			return
		}
		p, _ := app.PrincipalFrom(r.Context())
		if !l.take(p.Credential) {
			http.Error(w, "this token has "+strconv.Itoa(maxSessions)+" sessions open; close one, or wait until one has been idle for 30 minutes", http.StatusTooManyRequests)
			return
		}
		o := &opening{}
		defer func() {
			// A session that was not initialized is closed by now, or will
			// be; one that never had a call was not made.
			s := o.session.Load()
			if s == nil {
				l.give(p.Credential)
				return
			}
			l.keep(s)
			go func() {
				_ = s.Wait()
				l.drop(s)
				l.give(p.Credential)
			}()
		}()
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), openingKey{}, o)))
	})
}

func (l *sessionLimit) take(credential string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.count[credential] >= maxSessions {
		return false
	}
	if l.count == nil {
		l.count = map[string]int{}
	}
	l.count[credential]++
	return true
}

func (l *sessionLimit) give(credential string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.count[credential]--; l.count[credential] == 0 {
		delete(l.count, credential)
	}
}

func (l *sessionLimit) keep(s *mcp.ServerSession) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		go func() { _ = s.Close() }()
		return
	}
	if l.open == nil {
		l.open = map[*mcp.ServerSession]bool{}
	}
	l.open[s] = true
}

func (l *sessionLimit) drop(s *mcp.ServerSession) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.open, s)
}

// close ends every session, without waiting for the calls they are at.
func (l *sessionLimit) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	for s := range l.open {
		go func() { _ = s.Close() }()
	}
}
