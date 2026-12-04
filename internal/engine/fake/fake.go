// Package fake is the fixture-backed adapter. It behaves the way
// the scripted account says and knows nothing else.
package fake

import (
	"sync"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/fixture"
)

// Engine serves the fixture. Calls counts every operation.
type Engine struct {
	mu      sync.Mutex
	f       *fixture.Fixture
	Calls   map[string]int
	offline map[engine.Account]bool
}

// gate refuses a call of a disconnected account.
func (e *Engine) gate(a engine.Account) error {
	if e.offline[a] {
		return engine.ErrNotAuthorized
	}
	return nil
}

// Disconnect makes the account behave as one with no Telegram authorization.
func (e *Engine) Disconnect(a engine.Account) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.offline[a] = true
}

// Connect undoes Disconnect.
func (e *Engine) Connect(a engine.Account) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.offline, a)
}

// New builds the adapter on a fixture.
func New(f *fixture.Fixture) *Engine {
	return &Engine{f: f, Calls: map[string]int{}, offline: map[engine.Account]bool{}}
}

var (
	_ engine.ChatList   = (*Engine)(nil)
	_ engine.ChatReader = (*Engine)(nil)
)
