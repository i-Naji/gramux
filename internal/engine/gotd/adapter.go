package gotd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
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

func (e *Engine) Membership(ctx context.Context, a engine.Account, peer string) (engine.Membership, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return 0, err
	}
	p, err := c.peer(ctx, peer)
	if err != nil {
		return 0, err
	}
	// away is the answer when Telegram does not say that the account is in. It
	// never tells of a request that waits, so what is on record counts.
	away := func() (engine.Membership, error) {
		switch p.Join {
		case state.JoinRequested:
			return engine.Pending, nil
		case state.JoinUncertain:
			return engine.JoinUnknown, nil
		case state.JoinMember: // it left, or was removed
			_, err := c.Store.SetJoin(ctx, c.UserID, p.Name, state.JoinNone)
			return engine.NotMember, err
		}
		return engine.NotMember, nil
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
				p.Join = state.JoinMember
				return engine.Member, c.adopt(ctx, &p, ch)
			}
		}
		return away()
	}
	in, err := c.input(ctx, p)
	if err != nil {
		return 0, err
	}
	res, err := c.API.ChannelsGetChannels(ctx, []tg.InputChannelClass{in})
	if tgerr.Is(err, "CHANNEL_PRIVATE") {
		return away()
	} else if err != nil {
		return 0, classify(err)
	}
	ch, ok := firstChannel(res.GetChats())
	if !ok || ch.Left {
		return away()
	}
	if p.Join != state.JoinMember {
		if _, err := c.Store.SetJoin(ctx, c.UserID, p.Name, state.JoinMember); err != nil {
			return 0, err
		}
	}
	return engine.Member, nil
}

// known is the outcome of a join that a record answers without a request.
func known(join string) (o engine.JoinOutcome, ok bool) {
	switch join {
	case state.JoinMember:
		return engine.AlreadyMember, true
	case state.JoinRequested:
		return engine.Requested, true
	case state.JoinUncertain:
		return engine.Unanswered, true
	}
	return 0, false
}

func (e *Engine) Join(ctx context.Context, a engine.Account, peer string) (engine.JoinOutcome, error) {
	return e.join(ctx, a, peer, state.JoinNone)
}

// JoinAgain implements engine.Research.
func (e *Engine) JoinAgain(ctx context.Context, a engine.Account, peer string, was engine.Membership) (engine.JoinOutcome, error) {
	return e.join(ctx, a, peer, map[engine.Membership]string{engine.Pending: state.JoinRequested, engine.JoinUnknown: state.JoinUncertain}[was])
}

// join asks to join by the name that was given. A request on record stands in
// its way, unless it is in the state that is to be passed over.
func (e *Engine) join(ctx context.Context, a engine.Account, peer, over string) (engine.JoinOutcome, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return 0, err
	}
	// One at a time, so that a second call sees what came of the first and not
	// that it is under way. The record keeps it to one request in any case.
	done, err := c.turnToJoin(ctx)
	if err != nil {
		return 0, err
	}
	defer done()
	p, err := c.peer(ctx, peer)
	if err != nil {
		return 0, err
	}
	again := over != state.JoinNone && p.Join == over
	if o, ok := known(p.Join); ok && !again {
		return o, nil
	}
	hash, isInvite := strings.CutPrefix(c.asked(p, peer), "+")
	var in *tg.InputChannel
	if !isInvite {
		if in, err = c.input(ctx, p); err != nil {
			return 0, err
		}
	}
	// Telegram does not report a waiting join request, so the request is
	// recorded before it is sent. If no answer comes back, the record is
	// what keeps a restarted worker from sending a second one.
	claim := c.Store.ClaimJoin
	if again {
		claim = func(ctx context.Context, user int64, name string) (bool, error) {
			return c.Store.ClaimJoinAgain(ctx, user, name, over)
		}
	}
	claimed, err := claim(ctx, c.UserID, p.Name)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	if !claimed {
		if p, err = c.peer(ctx, peer); err != nil {
			return 0, err
		}
		o, _ := known(p.Join)
		return o, nil
	}
	settle := func(state string) error {
		_, err := c.Store.SetJoin(context.WithoutCancel(ctx), c.UserID, p.Name, state)
		return err
	}
	var res tg.MessagesChatInviteJoinResultClass
	if isInvite {
		res, err = c.API.MessagesImportChatInvite(ctx, hash)
	} else {
		res, err = c.API.ChannelsJoinChannel(ctx, &tg.ChannelsJoinChannelRequest{Channel: in})
	}
	// What cannot be recorded stays uncertain, which repeats nothing. The
	// answer is the same.
	switch {
	case tg.IsInviteRequestSent(err):
		c.logged("join: recording a request", settle(state.JoinRequested))
		return engine.Requested, nil
	case tgerr.Is(err, "USER_ALREADY_PARTICIPANT"):
		c.logged("join: recording a member", settle(state.JoinMember))
		return engine.AlreadyMember, nil
	case notApplied(classify(err)):
		c.logged("join: recording a refusal", settle(state.JoinRefused))
		return 0, classify(err)
	case err != nil:
		// No answer. The request may be waiting; the record stays.
		return 0, classify(err)
	}
	ok, isOK := res.(*tg.MessagesChatInviteJoinResultOk)
	if !isOK {
		c.logged("join: recording a refusal", settle(state.JoinRefused))
		return 0, fmt.Errorf("%w: join of %s returned %T, which needs a person", engine.ErrRejected, peer, res)
	}
	// The account is in, whatever fails from here on.
	c.logged("join: recording a member", settle(state.JoinMember))
	if u, isUpdates := ok.Updates.(*tg.Updates); isUpdates && p.ChannelID == 0 {
		if ch, found := firstChannel(u.Chats); found {
			p.Join = state.JoinMember
			c.logged("join: recording the channel", c.adopt(ctx, &p, ch))
		}
	}
	return engine.Joined, nil
}

// turnToJoin waits until no other join of the account is under way.
func (c *Client) turnToJoin(ctx context.Context) (done func(), err error) {
	c.joinOnce.Do(func() { c.joining = make(chan struct{}, 1) })
	select {
	case c.joining <- struct{}{}:
		return func() { <-c.joining }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %w", engine.ErrNotSent, ctx.Err())
	}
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
	p.Name = peer // what it reads is named as it was asked for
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
