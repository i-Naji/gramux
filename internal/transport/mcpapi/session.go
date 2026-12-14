package mcpapi

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"github.com/i-Naji/gramux/internal/policy"
	"io"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/usage"
)

const (
	sessionHeader = "Mcp-Session-Id"
	// forgetAfter is how long a session without a call is remembered. Its
	// connection is let go long before that.
	forgetAfter = time.Hour
)

var sessionID = regexp.MustCompile(`^[\x21-\x7e]{1,128}$`)

// sessions gives agents sessions over a handler that has none. A session
// says only how long an account stays connected for the agent; every request
// is checked by its token. So nothing is lost with one: an id from before a
// restart is taken up as it comes.
type sessions struct {
	next      http.Handler
	mu        sync.Mutex
	nextSweep time.Time
	open      map[sessionKey]*agent
}

// sessionKey keeps the ids of different credentials apart. A caller's requests
// without an id share the empty one: MCP of 2026-07-28 has no sessions.
type sessionKey struct{ credential, id string }

type agent struct {
	session *usage.Session
	last    time.Time
}

func withSessions(next http.Handler) http.Handler {
	return &sessions{next: next, open: map[sessionKey]*agent{}}
}

func (s *sessions) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p, _ := policy.PrincipalFrom(r.Context())
	key := sessionKey{credential: p.Credential, id: r.Header.Get(sessionHeader)}
	if key.id != "" && !sessionID.MatchString(key.id) {
		http.Error(w, "Bad Request: not a session id", http.StatusBadRequest)
		return
	}
	if r.Method == http.MethodDelete && key.id != "" {
		if s.close(key) {
			w.WriteHeader(http.StatusNoContent)
		} else {
			http.Error(w, "no such session", http.StatusNotFound)
		}
		return
	}
	if r.Method == http.MethodPost && key.id == "" {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "the request is too large or was cut short", http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var head struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(body, &head) == nil && head.Method == "initialize" {
			key.id = rand.Text()
			w.Header().Set(sessionHeader, key.id)
		}
	}
	ctx, end := usage.Begin(r.Context(), s.get(key))
	defer end()
	r = r.WithContext(ctx)
	r.Header.Del(sessionHeader) // the handler below keeps none
	s.next.ServeHTTP(w, r)
}

// get returns a caller's session, opening it when it is new.
func (s *sessions) get(key sessionKey) *usage.Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	a := s.open[key]
	if !now.Before(s.nextSweep) {
		s.nextSweep = now.Add(time.Minute)
		for k, old := range s.open {
			if old != a && now.Sub(old.last) > forgetAfter {
				delete(s.open, k)
			}
		}
	}
	if a == nil {
		if len(s.open) >= 1024 {
			return nil
		}
		a = &agent{session: usage.NewSession(time.Now)}
		s.open[key] = a
	}
	a.last = now
	return a.session
}

func (s *sessions) close(key sessionKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.open[key]
	if a == nil {
		return false
	}
	a.session.Close()
	delete(s.open, key)
	return true
}
