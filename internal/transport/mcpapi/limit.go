package mcpapi

import (
	"context"
	"errors"
	"github.com/i-Naji/gramux/internal/policy"
	"maps"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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
	open   map[*mcp.ServerSession]*held
	closed bool
	stands func(context.Context, policy.Principal) error // whether an access is still what it was
}

// held is an open session.
type held struct {
	who policy.Principal
	// over ends what the session reads and waits for. The SDK waits for the
	// calls of a session before it closes it.
	over context.Context
	end  context.CancelFunc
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
		if r.Method == http.MethodDelete {
			p, _ := policy.PrincipalFrom(r.Context())
			l.endReads(r.Header.Get(sessionHeader), p.Credential)
		}
		if r.Method != http.MethodPost || r.Header.Get(sessionHeader) != "" {
			next.ServeHTTP(w, r)
			return
		}
		p, _ := policy.PrincipalFrom(r.Context())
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
			l.keep(s, p)
			// Its access may have ended since the request was let in, and with
			// it the sessions that were open then.
			left := l.look(s, p)
			go func() {
				_ = s.Wait()
				left()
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

func (l *sessionLimit) keep(s *mcp.ServerSession, p policy.Principal) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		go func() { _ = s.Close() }()
		return
	}
	if l.open == nil {
		l.open = map[*mcp.ServerSession]*held{}
	}
	h := &held{who: p}
	h.over, h.end = context.WithCancel(context.Background())
	l.open[s] = h
}

// look ends a session if its access has ended, now and when it expires. leave
// ends the looking.
func (l *sessionLimit) look(s *mcp.ServerSession, p policy.Principal) (leave func()) {
	gone := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return errors.Is(l.stands(ctx, p), policy.ErrAccessEnded)
	}
	if gone() {
		l.close1(s)
		return func() {}
	}
	if p.Expires.IsZero() {
		return func() {}
	}
	ctx, leave := context.WithCancel(context.Background())
	go func() {
		for wait := time.Until(p.Expires); ; wait = time.Minute { // it can be prolonged meanwhile
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			if gone() {
				l.close1(s)
				return
			}
		}
	}()
	return leave
}

// over ends with a session; nil for one that is not open.
func (l *sessionLimit) over(s *mcp.ServerSession) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	if h := l.open[s]; h != nil {
		return h.over
	}
	return nil
}

// endReads ends what a caller's own session reads and waits for.
func (l *sessionLimit) endReads(id, credential string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for s, h := range l.open {
		if s.ID() == id && h.who.Credential == credential {
			h.end()
		}
	}
}

// close1 ends a session, without waiting for a write that it is at.
func (l *sessionLimit) close1(s *mcp.ServerSession) {
	l.mu.Lock()
	h := l.open[s]
	l.mu.Unlock()
	if h != nil {
		h.end()
	}
	go func() { _ = s.Close() }()
}

func (l *sessionLimit) drop(s *mcp.ServerSession) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if h := l.open[s]; h != nil {
		h.end()
		delete(l.open, s)
	}
}

// closeWhere ends the sessions of some callers, without waiting for the writes
// they are at, and returns how many.
func (l *sessionLimit) closeWhere(over func(policy.Principal) bool) int {
	l.mu.Lock()
	open := maps.Clone(l.open)
	l.mu.Unlock()
	n := 0
	for s, h := range open {
		if over(h.who) {
			n++
			l.close1(s)
		}
	}
	return n
}

// close ends every session, without waiting for the writes they are at.
func (l *sessionLimit) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	for s, h := range l.open {
		h.end()
		go func() { _ = s.Close() }()
	}
}
