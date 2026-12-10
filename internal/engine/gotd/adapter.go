package gotd

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/usage"
)

// Client is one authorized account: its generated API client, its rows in
// the state store and the sources its owner configured.
type Client struct {
	Account engine.Account
	UserID  int64
	API     *tg.Client
	Store   *state.Store
	// Light makes the account run functions and nothing else: see light.go.
	Light    bool
	recentMu sync.RWMutex
	recent   [2]map[string]chats.Chat
	glanceMu sync.Mutex
	glanced  time.Time // the last look for a chat not met before
	// Chats keeps the account's chat list. Nil leaves the list out.
	Chats *chats.Store
	// Sleep waits out a short flood wait. Tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
	// LoadWait is how long a call waits for the list to be read before it
	// answers ErrLoading; the load goes on. Zero means 45 seconds.
	LoadWait time.Duration

	loadMu sync.Mutex
	load   *listLoad // the load in progress, if any

	missMu sync.Mutex
	misses map[string]time.Time // names found not to be bots, and until when

	// The running update loop registers a hook that is called when Telegram
	// reveals the channel of a source, so the loop can start tracking it.
	hookMu sync.Mutex
	// follow starts following a channel of the chat list.
	follow    func(ctx context.Context, channelID, accessHash int64, pts int) error
	hookOwner any

	limitsMu sync.Mutex
	limits   engine.FileLimits
	limitsAt time.Time // when limits was asked; zero for never

	// news wakes the waits for new messages, by chat.
	pollMu  sync.Mutex
	polls   map[pollKey]*poll
	newsMu  sync.Mutex
	news    map[string]map[chan struct{}]bool
	anyNews map[chan engine.FoundMessage]bool
}

// clearHook removes the hook only if it still belongs to owner, so stopping
// an old loop cannot disconnect a newer one.
func (c *Client) clearHook(owner any) {
	c.hookMu.Lock()
	defer c.hookMu.Unlock()
	if c.hookOwner == owner {
		c.follow, c.hookOwner = nil, nil
	}
}

// Engine routes each call to the client of the calling account. Clients come
// and go as accounts connect and disconnect.
type Engine struct {
	mu      sync.RWMutex
	clients map[engine.Account]*Client

	// Demand, when set, is asked to connect an account that has no live
	// client. It returns once the account is usable, or with why not.
	Demand func(ctx context.Context, a engine.Account) error
	// WaitLook is how often a wait for messages looks at its chat when no
	// update has come. Zero means 10 seconds.
	WaitLook time.Duration

	// Usage says who uses which account. New makes one.
	Usage      *usage.Book
	TrackUsage func(engine.Account) bool
}

// Connected reports whether the account has a live client.
func (e *Engine) Connected(a engine.Account) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	_, ok := e.clients[a]
	return ok
}

// Add makes an authorized account available.
func (e *Engine) Add(c *Client) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.clients[c.Account] = c
}

// Remove takes an account away. Its calls answer ErrNotAuthorized until it
// is added again.
func (e *Engine) Remove(a engine.Account) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.clients, a)
}

// New builds an engine over the given accounts.
func New(clients ...*Client) *Engine {
	e := &Engine{clients: map[engine.Account]*Client{}, Usage: usage.NewBook(time.Now)}
	for _, c := range clients {
		e.clients[c.Account] = c
	}
	return e
}

// client returns the account's live client. Every call counts as use; an
// account without a connection is connected first when the engine has a
// Demand.
func (e *Engine) client(ctx context.Context, a engine.Account) (*Client, error) {
	if e.TrackUsage == nil || e.TrackUsage(a) {
		e.Usage.Use(ctx, a)
	}
	e.mu.RLock()
	c, ok := e.clients[a]
	e.mu.RUnlock()
	if !ok && e.Demand != nil {
		if err := e.Demand(ctx, a); err != nil {
			return nil, err
		}
		e.mu.RLock()
		c, ok = e.clients[a]
		e.mu.RUnlock()
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s has no live client", engine.ErrNotAuthorized, a)
	}
	return c, nil
}

func messages(res tg.MessagesMessagesClass) ([]tg.MessageClass, error) {
	mod, ok := res.AsModified()
	if !ok {
		return nil, fmt.Errorf("gotd: unexpected messages reply %T", res)
	}
	return mod.GetMessages(), nil
}
