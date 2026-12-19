package gotd

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/gotd/contrib/middleware/floodwait"
	"github.com/gotd/contrib/middleware/ratelimit"
	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/engine"
	"golang.org/x/time/rate"
)

// Limits are how one account's calls to Telegram are paced and how long
// they may wait. The numbers follow
// what TDLib and gotd/contrib do.
type Limits struct {
	// Budget is the most a call waits for one of Telegram's limits; a
	// longer wait is returned at once. A research job then goes back to
	// its queue, which holds no worker.
	Budget time.Duration
	// ServerRetries is how often a request that may be carried out twice is
	// asked again after a failure on Telegram's side, with 1, 2, 4 seconds
	// between. Any other request goes once: see repeatable.
	ServerRetries int
	// Breaker flood waits of one method within BreakerWindow stop the
	// method for Suspend.
	Breaker       int
	BreakerWindow time.Duration
	Suspend       time.Duration
	// PeerFloodPause is how long sends stop after PEER_FLOOD.
	PeerFloodPause time.Duration
	// Pacing spaces calls by method class (history and search, sends, sends
	// to one chat, username lookups).
	Pacing bool
	// PerSecond and Burst pace all calls of the account; 0 leaves them
	// unpaced.
	PerSecond float64
	Burst     int
	Now       func() time.Time
	Sleep     func(ctx context.Context, d time.Duration) error
}

// DefaultLimits are the limits of a live account.
func DefaultLimits() Limits {
	return Limits{
		Budget:        20 * time.Second,
		ServerRetries: 3,
		Breaker:       3, BreakerWindow: 10 * time.Minute, Suspend: 5 * time.Minute,
		PeerFloodPause: time.Hour, Pacing: true, PerSecond: 10, Burst: 5, Now: time.Now, Sleep: engine.Sleep,
	}
}

// Calls guards one account's calls to Telegram. Its middlewares, in order:
// the guard (answers at once what Telegram would refuse: a method in a
// flood wait or stopped by the breaker, a send after PEER_FLOOD; spaces
// calls by class), contrib's flood-wait waiter (waits out waits within the
// call's budget, asks again after a server error), settle (keeps from the
// waiter the server errors of what must not be asked again), and contrib's
// rate limit (10 a second, bursts of 5).
type Calls struct {
	waiter *floodwait.Waiter
	rate   *ratelimit.RateLimiter

	mu       sync.Mutex
	limits   Limits
	until    map[uint32]time.Time   // a method's wait, from Telegram or the breaker
	floods   map[uint32][]time.Time // when each method was told to wait
	paused   time.Time              // sends stop until then after PEER_FLOOD
	classes  map[string][]*rate.Limiter
	peers    map[string]*pacer // by the chat a send goes to
	authLost func(error)
	running  context.Context
	// lost is set once Telegram ended the session: no call can succeed
	// after that, and one cut off as the connection closes says why.
	lost bool
	why  string // Telegram's word for it
}

// pacer is the pace of the sends to one chat, and when it was last used.
type pacer struct {
	*rate.Limiter
	used time.Time
}

// NewCalls returns the guard of one account. Calls pass once it is started.
func NewCalls(l Limits) *Calls {
	c := &Calls{limits: l, until: map[uint32]time.Time{}, floods: map[uint32][]time.Time{},
		peers: map[string]*pacer{}}
	c.classes = map[string][]*rate.Limiter{
		"history": {rate.NewLimiter(rate.Every(30*time.Second/24), 24)},
		"send":    {rate.NewLimiter(rate.Every(2*time.Second), 30)},
		"resolve": {rate.NewLimiter(rate.Every(3*time.Second), 20), rate.NewLimiter(rate.Every(time.Minute), 60)},
	}
	// Two methods wait by themselves: gotd's downloader retries its parts,
	// and the chat list's load resumes from a cursor.
	c.waiter = floodwait.NewWaiter().WithMaxRetries(2).WithServerErrorRetries(l.ServerRetries).
		WithExempt(tg.UploadGetFileRequestTypeID, tg.MessagesGetDialogsRequestTypeID).WithCallback(c.observe)
	if l.PerSecond > 0 {
		c.rate = ratelimit.New(rate.Limit(l.PerSecond), l.Burst)
	}
	return c
}

// Configure changes the limits.
func (c *Calls) Configure(f func(*Limits)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f(&c.limits)
}

// OnAuthLost sets what to do when Telegram says the authorization is gone.
func (c *Calls) OnAuthLost(f func(error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.authLost = f
}

// middlewares are the guard's, in order.
func (c *Calls) middlewares() []telegram.Middleware {
	mws := []telegram.Middleware{telegram.MiddlewareFunc(c.guard), c.waiter, telegram.MiddlewareFunc(settle)}
	if c.rate != nil {
		mws = append(mws, telegram.MiddlewareFunc(c.pace))
	}
	return append(mws, telegram.MiddlewareFunc(c.checkMessage))
}

type messageCheckKey struct{}

// BeforeForward defers the approval check until after pacing, including
// any wait before retrying a refused forward or copy.
func (*Engine) BeforeForward(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, messageCheckKey{}, check)
}

// BeforeScheduled checks what is still scheduled after each wait.
func (*Engine) BeforeScheduled(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, messageCheckKey{}, check)
}

func (c *Calls) checkMessage(next tg.Invoker) telegram.InvokeFunc {
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		switch input.(type) {
		case *tg.MessagesForwardMessagesRequest, *tg.MessagesSendScheduledMessagesRequest, *tg.MessagesDeleteScheduledMessagesRequest:
			if check, ok := ctx.Value(messageCheckKey{}).(func(context.Context) error); ok {
				// On shutdown the waiter waits for this call before draining
				// its queue. A read queued by the check must be able to leave.
				read, cancel := context.WithCancel(ctx)
				defer cancel()
				stop := context.AfterFunc(c.running, cancel)
				defer stop()
				if err := check(read); err != nil {
					return err
				}
				if err := read.Err(); err != nil {
					return err
				}
			}
		}
		return next.Invoke(ctx, input, output)
	}
}

// parts are the requests that carry a piece of a file. A file has thousands
// of them: Telegram limits their bytes, not their number.
var parts = map[uint32]bool{
	tg.UploadGetFileRequestTypeID: true, tg.UploadSaveFilePartRequestTypeID: true, tg.UploadSaveBigFilePartRequestTypeID: true,
}

// reads are the requests that change nothing, so asking again after a server
// error is safe. A method is added here by name: one that is missing goes
// once, which costs a retry, while a write let in by mistake is done twice.
//
// Left out are the two that ask again by themselves (upload.getFile and
// messages.getDialogs, see NewCalls), those that ask a bot something
// (messages.getBotCallbackAnswer, messages.getInlineBotResults), and
// messages.transcribeAudio, which uses up the account's free trials.
var reads = map[uint32]bool{
	tg.AccountGetAuthorizationsRequestTypeID:           true,
	tg.AccountGetPrivacyRequestTypeID:                  true,
	tg.ChannelsExportMessageLinkRequestTypeID:          true,
	tg.ChannelsGetAdminLogRequestTypeID:                true,
	tg.ChannelsGetChannelsRequestTypeID:                true,
	tg.ChannelsGetFullChannelRequestTypeID:             true,
	tg.ChannelsGetMessagesRequestTypeID:                true,
	tg.ChannelsGetParticipantsRequestTypeID:            true,
	tg.ChannelsSearchPostsRequestTypeID:                true,
	tg.ContactsGetBlockedRequestTypeID:                 true,
	tg.ContactsGetContactsRequestTypeID:                true,
	tg.ContactsResolveUsernameRequestTypeID:            true,
	tg.ContactsSearchRequestTypeID:                     true,
	tg.MessagesCheckChatInviteRequestTypeID:            true,
	tg.MessagesGetAllDraftsRequestTypeID:               true,
	tg.MessagesGetAllStickersRequestTypeID:             true,
	tg.MessagesGetChatInviteImportersRequestTypeID:     true,
	tg.MessagesGetCommonChatsRequestTypeID:             true,
	tg.MessagesGetDialogFiltersRequestTypeID:           true,
	tg.MessagesGetExportedChatInvitesRequestTypeID:     true,
	tg.MessagesGetForumTopicsRequestTypeID:             true,
	tg.MessagesGetFullChatRequestTypeID:                true,
	tg.MessagesGetHistoryRequestTypeID:                 true,
	tg.MessagesGetMessageReactionsListRequestTypeID:    true,
	tg.MessagesGetMessageReadParticipantsRequestTypeID: true,
	tg.MessagesGetMessagesRequestTypeID:                true,
	tg.MessagesGetOutboxReadDateRequestTypeID:          true,
	tg.MessagesGetPeerDialogsRequestTypeID:             true,
	tg.MessagesGetPollVotesRequestTypeID:               true,
	tg.MessagesGetRepliesRequestTypeID:                 true,
	tg.MessagesGetSavedDialogsRequestTypeID:            true,
	tg.MessagesGetSavedHistoryRequestTypeID:            true,
	tg.MessagesGetScheduledHistoryRequestTypeID:        true,
	tg.MessagesGetStickerSetRequestTypeID:              true,
	tg.MessagesGetUnreadMentionsRequestTypeID:          true,
	tg.MessagesGetUnreadReactionsRequestTypeID:         true,
	tg.MessagesGetWebPagePreviewRequestTypeID:          true,
	tg.MessagesSearchGlobalRequestTypeID:               true,
	tg.MessagesSearchRequestTypeID:                     true,
	tg.MessagesTranslateTextRequestTypeID:              true,
	tg.PaymentsGetSavedStarGiftsRequestTypeID:          true,
	tg.PaymentsGetStarsStatusRequestTypeID:             true,
	tg.PhotosGetUserPhotosRequestTypeID:                true,
	tg.PremiumGetBoostsStatusRequestTypeID:             true,
	tg.StoriesGetPeerStoriesRequestTypeID:              true,
	tg.UpdatesGetChannelDifferenceRequestTypeID:        true,
	tg.UpdatesGetDifferenceRequestTypeID:               true,
	tg.UpdatesGetStateRequestTypeID:                    true,
	tg.UsersGetFullUserRequestTypeID:                   true,
	tg.UsersGetUsersRequestTypeID:                      true,
}

// repeatable reports whether a request may be asked again when a server
// error left open whether it was carried out: a read, a part of a file (the
// same part under the same file id takes its own place). A send under a random
// id is repeated by whoever keeps the journal: here a refusal of the second
// request would hide that the first one may have arrived.
func repeatable(input bin.Encoder) bool {
	id := typeIDOf(input)
	return reads[id] || parts[id]
}

// unsettled is a server error to a request that must not be asked again. It
// has no Unwrap: the waiter is not to see what it holds, and guard takes it
// out again.
type unsettled struct{ err error }

func (u *unsettled) Error() string { return u.err.Error() }

// settle keeps the waiter from asking again for what is not repeatable.
func settle(next tg.Invoker) telegram.InvokeFunc {
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		err := next.Invoke(ctx, input, output)
		if rpc, ok := tgerr.As(err); ok && rpc.Code >= 500 && !repeatable(input) {
			return &unsettled{err}
		}
		return err
	}
}

// pace holds every call but a file's parts to the account's rate.
func (c *Calls) pace(next tg.Invoker) telegram.InvokeFunc {
	paced := c.rate.Handle(next)
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		if parts[typeIDOf(input)] {
			return next.Invoke(ctx, input, output)
		}
		return paced(ctx, input, output)
	}
}

// Wrap puts the guard in front of an invoker.
func (c *Calls) Wrap(next tg.Invoker) tg.Invoker {
	mws := c.middlewares()
	for i := len(mws) - 1; i >= 0; i-- {
		next = mws[i].Handle(next)
	}
	return next
}

// Start runs the guard until stop is called or ctx ends. A call still
// waiting then fails. stop does not wait for calls in flight: those end
// with the connection, which closes after its user has returned.
func (c *Calls) Start(ctx context.Context) (stop context.CancelFunc) {
	ctx, stop = context.WithCancel(ctx)
	c.running = ctx
	up := make(chan struct{})
	go func() {
		_ = c.waiter.Run(ctx, func(ctx context.Context) error {
			close(up)
			<-ctx.Done()
			return nil
		})
	}()
	<-up
	return stop
}

type onceKey struct{}

// once marks a request that must not be sent twice, such as a press:
// Telegram cannot tell it from its repeat.
func once(ctx context.Context) context.Context { return context.WithValue(ctx, onceKey{}, true) }

var classOf = map[uint32]string{
	tg.MessagesGetHistoryRequestTypeID:            "history",
	tg.MessagesSearchRequestTypeID:                "history",
	tg.MessagesSearchGlobalRequestTypeID:          "history",
	tg.MessagesGetRepliesRequestTypeID:            "history",
	tg.ChannelsSearchPostsRequestTypeID:           "history",
	tg.MessagesSendMessageRequestTypeID:           "send",
	tg.MessagesSendMediaRequestTypeID:             "send",
	tg.MessagesSendMultiMediaRequestTypeID:        "send",
	tg.MessagesForwardMessagesRequestTypeID:       "send",
	tg.MessagesSendInlineBotResultRequestTypeID:   "send",
	tg.MessagesSendScheduledMessagesRequestTypeID: "send",
	tg.ContactsResolveUsernameRequestTypeID:       "resolve",
}

func typeIDOf(input bin.Encoder) uint32 {
	if t, ok := input.(interface{ TypeID() uint32 }); ok {
		return t.TypeID()
	}
	return 0
}

// peerOf names the chat a send goes to, for its own pace: a person
// tolerates one message a second or so, a group sixteen a minute.
func peerOf(input bin.Encoder) (key string, person bool) {
	var p tg.InputPeerClass
	switch v := input.(type) {
	case *tg.MessagesForwardMessagesRequest:
		p = v.ToPeer
	case interface{ GetPeer() tg.InputPeerClass }:
		p = v.GetPeer()
	}
	switch v := p.(type) {
	case *tg.InputPeerUser:
		return "user:" + strconv.FormatInt(v.UserID, 10), true
	case *tg.InputPeerSelf:
		return "self", true
	case *tg.InputPeerChat:
		return "chat:" + strconv.FormatInt(v.ChatID, 10), false
	case *tg.InputPeerChannel:
		return "channel:" + strconv.FormatInt(v.ChannelID, 10), false
	}
	return "", false
}

// guard is the first middleware.
func (c *Calls) guard(next tg.Invoker) telegram.InvokeFunc {
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		id := typeIDOf(input)
		class := classOf[id]
		c.mu.Lock()
		if why := c.why; c.lost {
			c.mu.Unlock()
			return &engine.Refusal{Kind: engine.ErrNotAuthorized, Reason: why}
		}
		now, budget, noRetry := c.limits.Now(), c.limits.Budget, ctx.Value(onceKey{}) != nil
		if dl, ok := ctx.Deadline(); ok {
			// A wait the caller's own deadline would cut off is not begun.
			budget = min(budget, time.Until(dl))
		}
		if class == "send" && now.Before(c.paused) {
			c.mu.Unlock()
			return &engine.Refusal{Kind: engine.ErrLimited, Reason: "PEER_FLOOD"}
		}
		if until := c.until[id]; now.Before(until) && (until.Sub(now) > budget || noRetry) {
			c.mu.Unlock()
			return engine.FloodWait{Wait: until.Sub(now), Reason: "FLOOD_WAIT"}
		}
		delay, cancel := c.reserve(class, input, now)
		sleep := c.limits.Sleep
		c.mu.Unlock()
		if delay > budget {
			cancel()
			return engine.FloodWait{Wait: delay, Reason: "LOCAL_LIMIT"}
		}
		if delay > 0 {
			if err := sleep(ctx, delay); err != nil {
				cancel()
				return err
			}
		}
		policy := floodwait.Policy{MaxWait: budget}
		if noRetry {
			policy = floodwait.Policy{NoRetry: true}
		}
		err := next.Invoke(floodwait.WithPolicy(ctx, policy), input, output)
		if open := (*unsettled)(nil); errors.As(err, &open) {
			err = open.err
		}
		c.after(class, err)
		if _, fromTelegram := tgerr.As(err); err != nil && !fromTelegram {
			// A call cut off because another learned the session ended
			// failed for that reason, not for the connection closing.
			c.mu.Lock()
			lost := c.lost
			c.mu.Unlock()
			// What a write did is not known, so it does not say "not authorized",
			// which stands for nothing done.
			if lost && repeatable(input) {
				return fmt.Errorf("%w: Telegram ended the session: %w", engine.ErrNotAuthorized, err)
			}
		}
		return err
	}
}

// reserve takes the class's and the chat's turn and says how long until
// it comes; cancel gives the turns back.
func (c *Calls) reserve(class string, input bin.Encoder, now time.Time) (time.Duration, func()) {
	if !c.limits.Pacing || class == "" {
		return 0, func() {}
	}
	limiters := append([]*rate.Limiter{}, c.classes[class]...)
	if class == "send" {
		if key, person := peerOf(input); key != "" {
			l, ok := c.peers[key]
			if !ok {
				for k, old := range c.peers { // one that idles holds nobody back
					if now.Sub(old.used) > time.Hour {
						delete(c.peers, k)
					}
				}
				if l = (&pacer{Limiter: rate.NewLimiter(rate.Every(time.Minute/16), 16)}); person {
					l.Limiter = rate.NewLimiter(rate.Every(1100*time.Millisecond), 1)
				}
				c.peers[key] = l
			}
			l.used = now
			limiters = append(limiters, l.Limiter)
		}
	}
	var delay time.Duration
	var taken []*rate.Reservation
	for _, l := range limiters {
		r := l.ReserveN(now, 1)
		taken = append(taken, r)
		delay = max(delay, r.DelayFrom(now))
	}
	return delay, func() {
		for _, r := range taken {
			r.CancelAt(now)
		}
	}
}

// observe hears every flood wait the waiter meets: a method's wait is kept
// so the next call can be answered at once, and repeated waits stop the
// method.
func (c *Calls) observe(_ context.Context, w floodwait.FloodWait) {
	if !w.PerType || w.TypeID == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.limits.Now()
	c.until[w.TypeID] = later(c.until[w.TypeID], now.Add(w.Duration))
	recent := c.floods[w.TypeID][:0]
	for _, t := range c.floods[w.TypeID] {
		if now.Sub(t) < c.limits.BreakerWindow {
			recent = append(recent, t)
		}
	}
	recent = append(recent, now)
	c.floods[w.TypeID] = recent
	if c.limits.Breaker > 0 && len(recent) >= c.limits.Breaker {
		c.until[w.TypeID] = later(c.until[w.TypeID], now.Add(c.limits.Suspend))
		c.floods[w.TypeID] = nil
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// after learns from a call's answer: PEER_FLOOD stops sends, a lost
// authorization is told.
func (c *Calls) after(class string, err error) {
	if err == nil {
		return
	}
	if tgerr.Is(err, "PEER_FLOOD") {
		c.mu.Lock()
		c.paused = c.limits.Now().Add(c.limits.PeerFloodPause)
		c.mu.Unlock()
	}
	if rpc, ok := tgerr.As(err); ok && (telegram.IsAuthLost(err) || rpc.Code == 401) {
		c.mu.Lock()
		if c.lost = true; c.why == "" {
			c.why = rpc.Type
		}
		f := c.authLost
		c.mu.Unlock()
		if f != nil {
			go f(err)
		}
	}
}
