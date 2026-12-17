package gotd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/notify"
	"github.com/i-Naji/gramux/internal/recovery"
	"github.com/i-Naji/gramux/internal/usage"
)

// Client is one authorized account: its generated API client, its rows in
// the state store and the sources its owner configured.
type Client struct {
	Account engine.Account
	UserID  int64
	API     *tg.Client
	Store   *state.Store
	// Sources, when set, maps the owner's labels to "@username" or
	// "+invitehash", and only those labels resolve. When nil, a source is
	// named by the reference itself. Either way a string that is neither
	// is never sent to Telegram.
	Sources  map[string]string
	PageSize int
	// Log receives panics; nil means the default log.
	Log *slog.Logger
	// Go starts work that goes on after the call that asked for it, and that
	// has to end before the service does. Nil starts it without a care.
	Go Starter
	// Light makes the account run functions and nothing else: see light.go.
	Light bool
	// Beat, when set, is called for each batch of updates applied.
	Beat     func()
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
	// Changes, when set, receives what the account's updates bring.
	Changes *engine.ChangeLog
	// loop is the running update loop, if any: see own.go.
	loop atomic.Pointer[Updates]
	told told

	// Apply the loop's updates and local deletions in the same order to the
	// chat list, waits and change feed.
	applyMu sync.Mutex
	gone    recentDeletions

	// joining holds the join under way.
	joinOnce sync.Once
	joining  chan struct{}

	// The running update loop says how to follow a channel of the chat list.
	hookMu    sync.Mutex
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

// Starter runs f beside the caller until it returns or the context it gets
// ends. It fails when nothing more is begun.
type Starter func(name string, f func(ctx context.Context)) error

// run is start, or plain go for a nil starter. A panic in f is logged.
func (start Starter) run(log *slog.Logger, name string, f func(ctx context.Context)) error {
	if start != nil {
		return start(name, f)
	}
	go func() {
		_ = recovery.Do(log, name, func() error { f(context.Background()); return nil })
	}()
	return nil
}

// setFollow lets one update loop follow channels that the chat list brings.
func (c *Client) setFollow(owner any, follow func(ctx context.Context, channelID, accessHash int64, pts int) error) {
	c.hookMu.Lock()
	defer c.hookMu.Unlock()
	c.follow, c.hookOwner = follow, owner
}

// clearFollow takes it away only if it still belongs to owner, so stopping an
// old loop cannot disconnect a newer one.
func (c *Client) clearFollow(owner any) {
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
	// Hub wakes the calls that wait for an account's connection. Nil wakes
	// none: they wait out their time.
	Hub *notify.Hub
	// OnConnect, when set, is told when an account's connection comes up
	// (Add) or goes away (Remove).
	OnConnect func(a engine.Account, up bool)

	// Demand, when set, is asked to connect an account that has no live
	// client. It returns once the account is usable, or with why not.
	Demand func(ctx context.Context, a engine.Account) error
	// WaitLook is how often a wait for messages looks at its chat when no
	// update has come. Zero means 10 seconds.
	WaitLook time.Duration

	// Usage says who uses which account. New makes one.
	Usage      *usage.Book
	TrackUsage func(engine.Account) bool

	// ChangeLogSize is how many changes each account's log keeps; zero
	// means engine.DefaultChangeLogSize.
	ChangeLogSize int
	logs          map[engine.Account]*engine.ChangeLog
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
	e.Hub.Notify(ConnectKey(c.Account))
	if e.OnConnect != nil {
		e.OnConnect(c.Account, true)
	}
}

// ConnectKey is what a wait for the account's connection listens to.
func ConnectKey(a engine.Account) string { return "connect/" + a.String() }

// Remove takes an account away. Its calls answer ErrNotAuthorized until it
// is added again.
func (e *Engine) Remove(a engine.Account) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.clients, a)
	e.Hub.Notify(ConnectKey(a))
	if e.OnConnect != nil {
		e.OnConnect(a, false)
	}
}

var _ engine.Research = (*Engine)(nil)

// New builds an engine over the given accounts.
func New(clients ...*Client) *Engine {
	e := &Engine{clients: map[engine.Account]*Client{}, Usage: usage.NewBook(time.Now), Hub: &notify.Hub{}}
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

// peer loads a source that Resolve stored earlier.
func (c *Client) peer(ctx context.Context, name string) (state.Peer, error) {
	p, found, err := c.Store.Peer(ctx, c.UserID, name)
	if err != nil {
		return p, err
	}
	if !found {
		return p, fmt.Errorf("%w: %s is not resolved for %s", engine.ErrNotFound, name, c.Account)
	}
	return p, nil
}

// input returns the channel with its access hash. A source whose channel
// Telegram has not revealed yet cannot be addressed at all.
func (c *Client) input(ctx context.Context, p state.Peer) (*tg.InputChannel, error) {
	if p.ChannelID == 0 {
		return nil, fmt.Errorf("%w: %s has no channel for %s yet", engine.ErrDenied, p.Name, c.Account)
	}
	hash, found, err := c.Store.GetChannelAccessHash(ctx, c.UserID, p.ChannelID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("gotd: access hash of %s missing for %s", p.Name, c.Account)
	}
	return &tg.InputChannel{ChannelID: p.ChannelID, AccessHash: hash}, nil
}

func asPeer(in *tg.InputChannel) *tg.InputPeerChannel {
	return &tg.InputPeerChannel{ChannelID: in.ChannelID, AccessHash: in.AccessHash}
}

func firstChannel(chats []tg.ChatClass) (*tg.Channel, bool) {
	for _, ch := range chats {
		if c, ok := ch.(*tg.Channel); ok {
			return c, true
		}
	}
	return nil, false
}

// adopt records the channel Telegram revealed for a source. If the channel was
// known by another name, p is that record from then on.
func (c *Client) adopt(ctx context.Context, p *state.Peer, ch *tg.Channel) error {
	if err := c.Store.SetChannelAccessHash(ctx, c.UserID, ch.ID, ch.AccessHash); err != nil {
		return err
	}
	name := p.Name
	p.ChannelID, p.Public = ch.ID, ch.Username != ""
	if err := c.Store.SavePeer(ctx, c.UserID, *p); err != nil {
		return err
	}
	now, found, err := c.Store.Peer(ctx, c.UserID, name)
	if err != nil || !found {
		return errors.Join(err, errNoRecord(found, name))
	}
	*p = now
	return nil
}

func errNoRecord(found bool, name string) error {
	if found {
		return nil
	}
	return fmt.Errorf("gotd: %s was not recorded", name)
}

// isReference reports whether s has the form of a channel handle or an
// invite hash.
func isReference(s string) bool {
	return len(s) > 1 && (s[0] == '@' || s[0] == '+')
}

func (e *Engine) Resolve(ctx context.Context, a engine.Account, label string) (string, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return "", err
	}
	ref, ok := c.Sources[label]
	if c.Sources == nil {
		ref, ok = label, isReference(label)
	}
	if !ok {
		return "", fmt.Errorf("%w: %s is not a source of %s", engine.ErrNotFound, label, a)
	}
	// A stored source needs no request. Username resolution is among the
	// most tightly limited calls, so it is made once per source.
	if _, found, err := c.Store.Peer(ctx, c.UserID, label); err != nil || found {
		return label, err
	}
	p := state.Peer{Name: label, Ref: ref}
	if hash, isInvite := strings.CutPrefix(ref, "+"); isInvite {
		inv, err := c.API.MessagesCheckChatInvite(ctx, hash)
		if tgerr.Is(err, "INVITE_HASH_EXPIRED") {
			return "", refusal(engine.ErrNotFound, err)
		} else if err != nil {
			return "", classify(err)
		}
		if already, ok := inv.(*tg.ChatInviteAlready); ok {
			if ch, ok := already.Chat.(*tg.Channel); ok {
				p.Join = state.JoinMember
				return label, c.adopt(ctx, &p, ch)
			}
			return "", fmt.Errorf("%w: %s is not a channel", engine.ErrNotFound, label)
		}
		// Not a member: the invite names the channel but does not reveal it.
		return label, c.Store.SavePeer(ctx, c.UserID, p)
	}
	res, err := c.API.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: strings.TrimPrefix(ref, "@")})
	if err != nil {
		return "", classify(err)
	}
	ch, ok := firstChannel(res.Chats)
	if !ok {
		return "", fmt.Errorf("%w: %s is not a channel", engine.ErrNotFound, label)
	}
	return label, c.adopt(ctx, &p, ch)
}

// Record implements engine.Research.
func (e *Engine) Record(ctx context.Context, a engine.Account, peer string) (string, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return "", err
	}
	p, err := c.peer(ctx, peer)
	return p.Name, err
}

// asked is the reference that a name stands for: the record of a channel can
// have been made by another one.
func (c *Client) asked(p state.Peer, name string) string {
	ref, ok := c.Sources[name]
	if c.Sources == nil {
		ref, ok = name, isReference(name)
	}
	if !ok {
		return p.Ref
	}
	return ref
}

// logged writes down a failure that changes nothing for the caller.
func (c *Client) logged(what string, err error) {
	if err == nil {
		return
	}
	log := c.Log
	if log == nil {
		log = slog.Default()
	}
	log.Error(what, "account", c.Account.String(), "err", err)
}
