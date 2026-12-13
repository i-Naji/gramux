// Package usage keeps account of who is using a Telegram account: the calls
// that are running, and the agents' sessions they belong to. From it follows
// how long a connection is worth keeping.
package usage

import (
	"context"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// Windows are how long a connection is kept without a call.
type Windows struct {
	// Plain is after a call that belongs to no session.
	Plain time.Duration
	// Open is after the last call of a session that is still open: for an
	// agent that went away without a word.
	Open time.Duration
	// Closed is after a session was closed. It spares a new connection to
	// an agent that starts again at once.
	Closed time.Duration
}

// Session is the time an agent works, from its first call until it says it
// is done. It allows nothing: it only says how long to stay connected.
type Session struct {
	now    func() time.Time
	mu     sync.Mutex
	closed time.Time
}

// NewSession opens a session.
func NewSession(now func() time.Time) *Session { return &Session{now: now} }

// Close says the agent is done. Closing again changes nothing.
func (s *Session) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed.IsZero() {
		s.closed = s.now()
	}
}

func (s *Session) closedAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// call is one request under way and the accounts it uses.
type call struct {
	session *Session
	mu      sync.Mutex
	ended   bool
	using   map[use]bool
}

type use struct {
	book    *Book
	account engine.Account
}

type callKey struct{}

// Begin starts a call, of a session or of none. The accounts used under the
// context it returns count as in use until end is called.
func Begin(ctx context.Context, s *Session) (_ context.Context, end func()) {
	c := &call{session: s, using: map[use]bool{}}
	return context.WithValue(ctx, callKey{}, c), func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.ended {
			return
		}
		c.ended = true
		for u := range c.using {
			u.book.end(u.account, c.session)
		}
	}
}

// Again starts another call of the session that the context's call belongs to,
// for work that can outlast that call.
func Again(ctx context.Context) (_ context.Context, end func()) {
	if c, ok := ctx.Value(callKey{}).(*call); ok {
		return Begin(ctx, c.session)
	}
	return Begin(ctx, nil)
}

// Book is the account of one engine's accounts.
type Book struct {
	now     func() time.Time
	mu      sync.Mutex
	entries map[engine.Account]*entry
}

type entry struct {
	running  int
	plain    time.Time              // the last use that belongs to no session
	sessions map[*Session]time.Time // the last call of each
}

// NewBook returns an empty book.
func NewBook(now func() time.Time) *Book {
	return &Book{now: now, entries: map[engine.Account]*entry{}}
}

func (b *Book) entry(a engine.Account) *entry {
	e := b.entries[a]
	if e == nil {
		e = &entry{sessions: map[*Session]time.Time{}}
		b.entries[a] = e
	}
	return e
}

// Use records that an account is used now, by the call of the context or
// outside any call.
func (b *Book) Use(ctx context.Context, a engine.Account) {
	if c, ok := ctx.Value(callKey{}).(*call); ok {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !c.ended {
			if u := (use{b, a}); !c.using[u] {
				c.using[u] = true
				b.mu.Lock()
				b.entry(a).running++
				b.mu.Unlock()
			}
			return
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entry(a).plain = b.now()
}

func (b *Book) end(a engine.Account, s *Session) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entry(a)
	e.running--
	if s == nil {
		e.plain = b.now()
	} else {
		e.sessions[s] = b.now()
	}
}

// Until is the time until which an account's connection is worth keeping;
// a time that has passed means it is not. A running call keeps it.
func (b *Book) Until(a engine.Account, w Windows) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[a]
	if e == nil {
		return time.Time{}
	}
	now := b.now()

	var until time.Time
	if !e.plain.IsZero() {
		until = e.plain.Add(w.Plain)
	}
	for s, last := range e.sessions {
		t := last.Add(w.Open)
		if closed := s.closedAt(); !closed.IsZero() {
			if grace := closed.Add(w.Closed); grace.Before(t) {
				t = grace
			}
		}
		if !t.After(now) {
			delete(e.sessions, s)
		}
		if t.After(until) {
			until = t
		}
	}
	if e.running > 0 {
		return now.Add(time.Hour)
	}
	return until
}
