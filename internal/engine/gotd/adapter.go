package gotd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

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
	// Sources, when set, maps the owner's labels to "@username" or
	// "+invitehash", and only those labels resolve. When nil, a source is
	// named by the reference itself. Either way a string that is neither
	// is never sent to Telegram.
	Sources  map[string]string
	PageSize int
	// Log receives panics; nil means the default log.
	Log *slog.Logger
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
	// Changes, when set, receives what the account's updates bring.
	Changes *engine.ChangeLog
	// Updates receives the updates a join call returns, when set.
	Updates telegram.UpdateHandler

	// The running update loop registers a hook that is called when Telegram
	// reveals the channel of a source, so the loop can start tracking it.
	hookMu    sync.Mutex
	onChannel func(ctx context.Context, p state.Peer) error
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

// setHook installs the hook of one update loop.
func (c *Client) setHook(owner any, fn func(ctx context.Context, p state.Peer) error) {
	c.hookMu.Lock()
	defer c.hookMu.Unlock()
	c.onChannel, c.hookOwner = fn, owner
}

// clearHook removes the hook only if it still belongs to owner, so stopping
// an old loop cannot disconnect a newer one.
func (c *Client) clearHook(owner any) {
	c.hookMu.Lock()
	defer c.hookMu.Unlock()
	if c.hookOwner == owner {
		c.onChannel, c.follow, c.hookOwner = nil, nil, nil
	}
}

func (c *Client) hook() func(ctx context.Context, p state.Peer) error {
	c.hookMu.Lock()
	defer c.hookMu.Unlock()
	return c.onChannel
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
}

// Remove takes an account away. Its calls answer ErrNotAuthorized until it
// is added again.
func (e *Engine) Remove(a engine.Account) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.clients, a)
}

var _ engine.Research = (*Engine)(nil)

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

// adopt records the channel Telegram revealed for a source.
func (c *Client) adopt(ctx context.Context, p *state.Peer, ch *tg.Channel) error {
	if err := c.Store.SetChannelAccessHash(ctx, c.UserID, ch.ID, ch.AccessHash); err != nil {
		return err
	}
	p.ChannelID, p.Public, p.Pending = ch.ID, ch.Username != "", false
	if err := c.Store.SavePeer(ctx, c.UserID, *p); err != nil {
		return err
	}
	if fn := c.hook(); fn != nil {
		return fn(ctx, *p)
	}
	return nil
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

func (e *Engine) Membership(ctx context.Context, a engine.Account, peer string) (engine.Membership, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return 0, err
	}
	p, err := c.peer(ctx, peer)
	if err != nil {
		return 0, err
	}
	away := engine.NotMember
	if p.Pending {
		away = engine.Pending
	}
	if p.ChannelID == 0 {
		// Reconcile through the invite: once the request is approved it
		// reports the channel, and nothing else tells us.
		inv, err := c.API.MessagesCheckChatInvite(ctx, strings.TrimPrefix(p.Ref, "+"))
		if err != nil {
			return 0, classify(err)
		}
		if already, ok := inv.(*tg.ChatInviteAlready); ok {
			if ch, ok := already.Chat.(*tg.Channel); ok {
				return engine.Member, c.adopt(ctx, &p, ch)
			}
		}
		return away, nil
	}
	in, err := c.input(ctx, p)
	if err != nil {
		return 0, err
	}
	res, err := c.API.ChannelsGetChannels(ctx, []tg.InputChannelClass{in})
	if tgerr.Is(err, "CHANNEL_PRIVATE") {
		return away, nil
	} else if err != nil {
		return 0, classify(err)
	}
	ch, ok := firstChannel(res.GetChats())
	if !ok || ch.Left {
		return away, nil
	}
	if p.Pending {
		p.Pending = false
		if err := c.Store.SavePeer(ctx, c.UserID, p); err != nil {
			return 0, err
		}
	}
	return engine.Member, nil
}

func (e *Engine) Join(ctx context.Context, a engine.Account, peer string) (engine.JoinOutcome, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return 0, err
	}
	p, err := c.peer(ctx, peer)
	if err != nil {
		return 0, err
	}
	if p.Pending {
		// The stored flag is what stops a second request after a restart.
		return engine.Requested, nil
	}
	// Telegram does not report a waiting join request, so the request is
	// recorded before it is sent. If no answer comes back, the record is
	// what keeps a restarted worker from sending a second one.
	p.Pending = true
	if err := c.Store.SavePeer(ctx, c.UserID, p); err != nil {
		return 0, err
	}
	settle := func(ctx context.Context) error {
		p.Pending = false
		return c.Store.SavePeer(context.WithoutCancel(ctx), c.UserID, p)
	}
	var res tg.MessagesChatInviteJoinResultClass
	if hash, isInvite := strings.CutPrefix(p.Ref, "+"); isInvite {
		res, err = c.API.MessagesImportChatInvite(ctx, hash)
	} else {
		var in *tg.InputChannel
		if in, err = c.input(ctx, p); err != nil {
			// Nothing was sent.
			return 0, errors.Join(err, settle(ctx))
		}
		res, err = c.API.ChannelsJoinChannel(ctx, &tg.ChannelsJoinChannelRequest{Channel: in})
	}
	switch {
	case tg.IsInviteRequestSent(err):
		return engine.Requested, nil
	case tgerr.Is(err, "USER_ALREADY_PARTICIPANT"):
		return engine.AlreadyMember, settle(ctx)
	case notApplied(classify(err)):
		// Telegram refused: no request is waiting.
		return 0, errors.Join(classify(err), settle(ctx))
	case err != nil:
		// No answer. The request may be waiting; the record stays.
		return 0, classify(err)
	}
	if err := settle(ctx); err != nil {
		return 0, err
	}
	ok, isOK := res.(*tg.MessagesChatInviteJoinResultOk)
	if !isOK {
		return 0, fmt.Errorf("gotd: join of %s returned %T, which needs a person", peer, res)
	}
	if p.ChannelID == 0 {
		if u, isUpdates := ok.Updates.(*tg.Updates); isUpdates {
			if ch, found := firstChannel(u.Chats); found {
				if err := c.adopt(ctx, &p, ch); err != nil {
					return 0, err
				}
			}
		}
	}
	if c.Updates != nil {
		if err := c.Updates.Handle(ctx, ok.Updates); err != nil {
			return 0, err
		}
	}
	return engine.Joined, nil
}

func (c *Client) convert(ctx context.Context, p state.Peer, list []tg.MessageClass) ([]engine.Message, error) {
	origin := func(channelID int64) (string, bool, error) {
		name, _, found, err := c.Store.PeerName(ctx, c.UserID, channelID)
		return name, found, err
	}
	out := make([]engine.Message, 0, len(list))
	for _, mc := range list {
		if msg, ok := mc.(*tg.Message); ok {
			m, err := FromMessage(msg, p.Name, origin)
			if err != nil {
				return nil, err
			}
			m.Public = p.Public
			out = append(out, m)
		}
	}
	return out, nil
}

func messages(res tg.MessagesMessagesClass) ([]tg.MessageClass, error) {
	mod, ok := res.AsModified()
	if !ok {
		return nil, fmt.Errorf("gotd: unexpected messages reply %T", res)
	}
	return mod.GetMessages(), nil
}

func (e *Engine) Search(ctx context.Context, a engine.Account, peer, term string) ([]engine.Message, error) {
	c, p, in, err := e.readable(ctx, a, peer)
	if err != nil {
		return nil, err
	}
	res, err := c.API.MessagesSearch(ctx, &tg.MessagesSearchRequest{
		Peer: asPeer(in), Q: term, Filter: &tg.InputMessagesFilterEmpty{}, Limit: 100,
	})
	if err != nil {
		return nil, classify(err)
	}
	list, err := messages(res)
	if err != nil {
		return nil, err
	}
	return c.convert(ctx, p, list)
}

func (e *Engine) readable(ctx context.Context, a engine.Account, peer string) (*Client, state.Peer, *tg.InputChannel, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return nil, state.Peer{}, nil, err
	}
	p, err := c.peer(ctx, peer)
	if err != nil {
		return nil, p, nil, err
	}
	in, err := c.input(ctx, p)
	return c, p, in, err
}

func cursor(a engine.Account, peer string, oldest int) engine.Cursor {
	return engine.Cursor(fmt.Sprintf("%s/%s/%d", a, peer, oldest))
}

func (e *Engine) History(ctx context.Context, a engine.Account, peer string, cur engine.Cursor) (engine.Page, error) {
	req := &tg.MessagesGetHistoryRequest{}
	if cur != "" {
		// The cursor names its account and peer, so one issued elsewhere is
		// refused before any request is made.
		rest, ok := strings.CutPrefix(string(cur), a.String()+"/"+peer+"/")
		oldest, err := strconv.Atoi(rest)
		if !ok || err != nil || oldest <= 0 {
			return engine.Page{}, engine.ErrUnknownCursor
		}
		// Start one record above the last one seen, so each page overlaps
		// the previous by its boundary record.
		req.OffsetID, req.AddOffset = oldest, -1
	}
	c, p, in, err := e.readable(ctx, a, peer)
	if err != nil {
		return engine.Page{}, err
	}
	req.Peer, req.Limit = asPeer(in), c.PageSize
	if req.OffsetID != 0 {
		// The first record of a later page is the overlap, so a limit of
		// one would never move.
		req.Limit = max(req.Limit, 2)
	}
	res, err := c.API.MessagesGetHistory(ctx, req)
	if err != nil {
		return engine.Page{}, classify(err)
	}
	list, err := messages(res)
	if err != nil {
		return engine.Page{}, err
	}
	if len(list) == 0 {
		return engine.Page{End: true}, nil
	}
	oldest := list[0].GetID()
	for _, m := range list {
		oldest = min(oldest, m.GetID())
	}
	if len(list) == 1 && oldest == req.OffsetID {
		// Only the overlap record came back: nothing older exists. A page
		// that repeats more than that record is a stall, and is returned
		// as it is so the caller sees a cursor that did not advance.
		return engine.Page{End: true}, nil
	}
	msgs, err := c.convert(ctx, p, list)
	if err != nil {
		return engine.Page{}, err
	}
	return engine.Page{Messages: msgs, Next: cursor(a, peer, oldest)}, nil
}

func (e *Engine) Link(ctx context.Context, a engine.Account, ref engine.MsgRef) (string, error) {
	c, _, in, err := e.readable(ctx, a, ref.Peer)
	if err != nil {
		return "", err
	}
	res, err := c.API.ChannelsExportMessageLink(ctx, &tg.ChannelsExportMessageLinkRequest{Channel: in, ID: ref.ID})
	if err != nil {
		return "", classify(err)
	}
	return res.Link, nil
}

// Fetch re-reads messages by ID, one request per peer and hundred IDs.
func (e *Engine) Fetch(ctx context.Context, a engine.Account, refs []engine.MsgRef) ([]engine.Message, []engine.MsgRef, error) {
	var found []engine.Message
	var gone []engine.MsgRef
	byPeer := map[string][]int{}
	var order []string
	for _, r := range refs {
		if _, ok := byPeer[r.Peer]; !ok {
			order = append(order, r.Peer)
		}
		byPeer[r.Peer] = append(byPeer[r.Peer], r.ID)
	}
	for _, peer := range order {
		c, p, in, err := e.readable(ctx, a, peer)
		if err != nil {
			return nil, nil, err
		}
		for ids := byPeer[peer]; len(ids) > 0; {
			n := min(len(ids), 100)
			req := &tg.ChannelsGetMessagesRequest{Channel: in}
			for _, id := range ids[:n] {
				req.ID = append(req.ID, &tg.InputMessageID{ID: id})
			}
			res, err := c.API.ChannelsGetMessages(ctx, req)
			if err != nil {
				return nil, nil, classify(err)
			}
			list, err := messages(res)
			if err != nil {
				return nil, nil, err
			}
			got, err := c.convert(ctx, p, list)
			if err != nil {
				return nil, nil, err
			}
			have := map[int]bool{}
			for _, m := range got {
				have[m.Ref.ID] = true
			}
			found = append(found, got...)
			// An emptied or absent entry means the message is gone.
			for _, id := range ids[:n] {
				if !have[id] {
					gone = append(gone, engine.MsgRef{Peer: peer, ID: id})
				}
			}
			ids = ids[n:]
		}
	}
	return found, gone, nil
}

// Send posts to Saved Messages under the caller's stored identifier.
func (e *Engine) Send(ctx context.Context, a engine.Account, id int64, text string) (int, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return 0, err
	}
	res, err := c.API.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
		Peer: &tg.InputPeerSelf{}, Message: text, RandomID: id,
	})
	if err != nil {
		return 0, sendErr(err)
	}
	return sent(res, id)
}
