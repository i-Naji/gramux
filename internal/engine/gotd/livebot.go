package gotd

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/filelock"
)

// BotAccount is a bot the service runs: it signs in with the token in
// TokenFile, read on every connection and never written or logged.
type BotAccount struct {
	TokenFile string
	// AllowUsers are the people besides the paired owner who may drive
	// the bot.
	AllowUsers []int64
}

// PairWindow is how long a pairing link works.
const PairWindow = 10 * time.Minute

// pairing is a pairing link waiting to be used.
type pairing struct {
	code    string
	expires time.Time
}

// botState is a bot account's connection, while it is up.
type botState struct {
	me     *tg.User
	api    *tg.Client
	calls  *Calls
	raw    tg.Invoker
	client *Client
	since  time.Time    // when it connected
	last   atomic.Int64 // when an update last came, in Unix seconds
}

func (l *Live) isBot(a engine.Account) bool {
	_, ok := l.Bots[a]
	return ok
}

// readBotToken reads a bot token from its file. The token is a credential:
// it is never logged or returned in an error.
func readBotToken(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%w: cannot read the bot token file %s", engine.ErrNotAuthorized, path)
	}
	token := strings.TrimSpace(string(raw))
	if botID(token) == 0 {
		return "", fmt.Errorf("%w: %s does not hold a bot token from @BotFather (digits:letters)", engine.ErrNotAuthorized, path)
	}
	return token, nil
}

// botID is the bot's Telegram user id, which starts its token, or 0.
func botID(token string) int64 {
	digits, rest, ok := strings.Cut(token, ":")
	id, err := strconv.ParseInt(digits, 10, 64)
	if !ok || rest == "" || err != nil || id <= 0 {
		return 0
	}
	return id
}

// BotID is the Telegram user of a bot account as its token says, or 0. It is
// there also before the bot first connected.
func (l *Live) BotID(a engine.Account) int64 {
	token, err := readBotToken(l.Bots[a].TokenFile)
	if err != nil {
		return 0
	}
	return botID(token)
}

// lockPath is the host-wide lock of one bot token: whoever holds it is the
// one process that receives the bot's updates.
func (l *Live) lockPath(token string) string {
	dir := l.LockDir
	if dir == "" {
		dir = os.TempDir()
	}
	sum := sha256.Sum256([]byte(token))
	return filepath.Join(dir, "gramux-bot-"+hex.EncodeToString(sum[:8])+".lock")
}

func (s *liveAccount) bufferBot() *botStartup {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.early == nil && s.updates == nil {
		s.early = &botStartup{}
	}
	return s.early
}

func (s *liveAccount) clearBuffer() {
	s.mu.Lock()
	s.early = nil
	s.mu.Unlock()
}

// serveBot runs a bot account on one connection: it signs in with the
// token if the session is new, starts the update loop and keeps the
// pairing state, until the connection or ctx ends.
func (l *Live) serveBot(ctx context.Context, a engine.Account, c Conn) error {
	s := l.account(a, true)
	s.retry(false)
	early := s.bufferBot()
	defer s.clearBuffer()
	refuse := func(err error) error { s.refuse(err, false); return err }
	st, _, err := statusOf(ctx, c)
	if err != nil {
		return classify(err)
	}
	me := st.User
	if st.Authorized && (me == nil || !me.Bot) {
		return fmt.Errorf("%w: the session of %s belongs to a person, not a bot; remove it to sign in with the token", engine.ErrRejected, a)
	}
	// The account, the saved session and the token have to be of one bot. The
	// token says whose it is before it is used.
	token, err := readBotToken(l.Bots[a].TokenFile)
	if err != nil {
		return err
	}
	id := botID(token)
	if st.Authorized && me.ID != id {
		return refuse(&engine.OtherUser{Account: a, Was: me.ID, Is: id})
	}
	if was, known, err := l.Store.Identities().Get(ctx, a); err != nil {
		return err
	} else if known && was.ID != id {
		return refuse(&engine.OtherUser{Account: a, Was: was.ID, Is: id})
	}
	if !st.Authorized {
		auth, err := c.Bot(ctx, token)
		if err != nil {
			if tgerr.Is(err, "ACCESS_TOKEN_INVALID", "ACCESS_TOKEN_EXPIRED", "AUTH_KEY_UNREGISTERED") {
				return fmt.Errorf("%w: Telegram refused the token of %s; get a new one from @BotFather", engine.ErrNotAuthorized, a)
			}
			return classify(err)
		}
		u, ok := auth.User.(*tg.User)
		if !ok || !u.Bot {
			l.drop(ctx, a, c)
			return fmt.Errorf("%w: the token of %s did not sign in a bot", engine.ErrRejected, a)
		}
		if u.ID != id {
			l.drop(ctx, a, c)
			return refuse(&engine.OtherUser{Account: a, Was: id, Is: u.ID})
		}
		me = u
	}
	if err := l.admit(ctx, a, c, me); err != nil {
		return refuse(err)
	}

	limits := DefaultLimits()
	if l.Limits != nil {
		limits = *l.Limits
	}
	calls := NewCalls(limits)
	revoked := make(chan error, 1)
	calls.OnAuthLost(func(err error) {
		select {
		case revoked <- err:
		default:
		}
	})
	defer calls.Start(ctx)()
	size := l.PageSize
	if size <= 0 {
		size = 100
	}
	// A bot has no dialog list to keep.
	client := &Client{Account: a, UserID: me.ID, Store: l.Store, PageSize: size, Log: l.log(), Go: l.Go}
	raw := c.API().Invoker()
	client.Connect(calls.Wrap(raw))
	if err := client.remember(ctx, index([]tg.UserClass{me}, nil)); err != nil {
		return err
	}
	ingest := &botIngest{l: l, a: a, client: client}
	loop, err := client.StartUpdates(ctx, RunOptions{IsBot: true, bot: ingest})
	if err != nil {
		return err
	}
	if loop.over() {
		return loop.Wait()
	}
	// Hand off one finite backlog. New arrivals follow it into the manager.
	drain, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = early.route(drain, ingest, loop.Handle)
	cancel()
	if err != nil {
		loop.fail(err)
		return loop.Wait()
	}
	s.mu.Lock()
	s.early = nil
	s.updates, s.bot = loop, &botState{me: me, api: client.API, calls: calls, raw: raw, client: client, since: time.Now()}
	s.mu.Unlock()
	l.takeApprovals(a) // that came before the last stop
	l.log().Info("bot connected", "account", a.String(), "bot", "@"+me.Username)

	ended := make(chan error, 1)
	go func() { ended <- loop.Wait() }()
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case lost := <-revoked:
		err = fmt.Errorf("Telegram ended the session of %s: %w", a, classify(lost))
	case err = <-ended:
		if err == nil {
			err = errors.New("gotd: the update loop ended")
		}
	}
	s.mu.Lock()
	s.updates, s.bot = nil, nil
	s.mu.Unlock()
	if stopErr := loop.Stop(); stopErr != nil && !errors.Is(stopErr, context.Canceled) {
		l.log().Warn("update loop stopped with an error", "account", a.String(), "err", stopErr)
	}
	return err
}

// botLogin is StartLogin for a bot: once its owner is paired it is
// connected; otherwise it offers a pairing link, the same one until it
// expires, for the owner to open in Telegram.
func (l *Live) botLogin(ctx context.Context, a engine.Account, start bool) (engine.LoginState, error) {
	s := l.account(a, true)
	if err := s.refusal(); err != nil {
		return engine.LoginState{}, err
	}
	if o, ok, err := l.Store.BotOwner(ctx, a); err != nil {
		return engine.LoginState{}, err
	} else if ok {
		return engine.LoginState{State: engine.LoginDone, Reason: "paired with " + ownerName(o)}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bot == nil {
		return connecting, nil
	}
	now := l.now()
	if s.pair == nil || !now.Before(s.pair.expires) {
		if !start {
			return engine.LoginState{State: engine.LoginNone, Reason: "not_paired"}, nil
		}
		raw := make([]byte, 12)
		if _, err := rand.Read(raw); err != nil {
			return engine.LoginState{}, err
		}
		s.pair = &pairing{code: base64.RawURLEncoding.EncodeToString(raw), expires: now.Add(PairWindow)}
	}
	return engine.LoginState{
		State:   engine.LoginScan,
		URL:     "https://t.me/" + s.bot.me.Username + "?start=" + s.pair.code,
		Expires: s.pair.expires,
		Reason:  "pair",
	}, nil
}

// Unpair forgets a bot account's owner, so that gramux login pairs it again.
func (l *Live) Unpair(ctx context.Context, a engine.Account) error {
	if !l.isBot(a) {
		return fmt.Errorf("%w: %s is not a bot", engine.ErrRejected, a)
	}
	return l.Store.ClearBotOwner(ctx, a)
}

func ownerName(o state.Owner) string {
	if o.Name != "" {
		return o.Name + " (user:" + strconv.FormatInt(o.ID, 10) + ")"
	}
	return "user:" + strconv.FormatInt(o.ID, 10)
}

func (l *Live) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// botStart is a /start message to a bot in private: who sent it and its
// parameter.
type botStart struct {
	from  *tg.User
	param string
}

// starts finds the /start messages that people wrote to the bot in private, in
// an update. In a group others see the code, and a message there can be written
// in another name.
func starts(u tg.UpdatesClass) []botStart {
	var list []tg.UpdateClass
	var users []tg.UserClass
	switch v := u.(type) {
	case *tg.Updates:
		list, users = v.Updates, v.Users
	case *tg.UpdatesCombined:
		list, users = v.Updates, v.Users
	case *tg.UpdateShort:
		list = []tg.UpdateClass{v.Update}
	case *tg.UpdateShortMessage:
		if p, ok := startParam(v.Message); ok && !v.Out {
			return []botStart{{from: &tg.User{ID: v.UserID}, param: p}}
		}
		return nil
	}
	byID := map[int64]*tg.User{}
	for _, x := range users {
		if usr, ok := x.(*tg.User); ok {
			byID[usr.ID] = usr
		}
	}
	var out []botStart
	for _, x := range list {
		nm, ok := x.(*tg.UpdateNewMessage)
		if !ok {
			continue
		}
		m, ok := nm.Message.(*tg.Message)
		if !ok || m.Out {
			continue
		}
		p, ok := startParam(m.Message)
		if !ok {
			continue
		}
		chat, ok := m.PeerID.(*tg.PeerUser)
		if !ok {
			continue
		}
		// Telegram leaves the sender out where it is who the chat is with.
		if sender, ok := m.FromID.(*tg.PeerUser); m.FromID != nil && (!ok || sender.UserID != chat.UserID) {
			continue
		}
		usr := byID[chat.UserID]
		if usr == nil {
			usr = &tg.User{ID: chat.UserID}
		}
		out = append(out, botStart{from: usr, param: p})
	}
	return out
}

func startParam(text string) (string, bool) {
	rest, ok := strings.CutPrefix(text, "/start ")
	if !ok {
		return "", false
	}
	rest = strings.TrimSpace(rest)
	return rest, rest != ""
}

// pairFrom pairs the bot with the sender of a /start message that carries
// the waiting pairing code, and tells them. Anything else is left alone.
func (l *Live) pairFrom(ctx context.Context, a engine.Account, u tg.UpdatesClass) {
	found := starts(u)
	if len(found) == 0 {
		return
	}
	for _, st := range found {
		p, bot := l.takePairing(a, st.param)
		if p == nil {
			continue
		}
		name := strings.TrimSpace(st.from.FirstName + " " + st.from.LastName)
		if st.from.Username != "" {
			name = strings.TrimSpace(name + " @" + st.from.Username)
		}
		o := state.Owner{ID: st.from.ID, Name: name, PairedAt: l.now()}
		if err := l.Store.SetBotOwner(ctx, a, o); err != nil {
			if !errors.Is(err, state.ErrHasOwner) {
				l.returnPairing(a, p) // it paired nobody
			}
			l.log().Error("pairing not saved", "account", a.String(), "err", err)
			return
		}
		l.log().Info("bot paired", "account", a.String(), "owner", "user:"+strconv.FormatInt(o.ID, 10))
		peer := &tg.InputPeerUser{UserID: st.from.ID}
		if h, ok := st.from.GetAccessHash(); ok {
			peer.AccessHash = h
		}
		raw := make([]byte, 8)
		_, _ = rand.Read(raw)
		var id int64
		for _, b := range raw {
			id = id<<8 | int64(b)
		}
		reply, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := bot.api.MessagesSendMessage(reply, &tg.MessagesSendMessageRequest{Peer: peer,
			Message: "Paired with Gramux. Your agents can reach you here; only you and the people you allow can drive this bot.", RandomID: id})
		cancel()
		if err != nil {
			l.log().Warn("pairing reply not sent", "account", a.String(), "err", err)
		}
		return
	}
}

// takePairing returns the waiting pairing if the code is its, and takes it: of
// several people who send the code, the first is paired. A wrong code leaves
// it.
func (l *Live) takePairing(a engine.Account, code string) (*pairing, *botState) {
	s := l.account(a, true)
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pair
	if p == nil || s.bot == nil || !l.now().Before(p.expires) || subtle.ConstantTimeCompare([]byte(code), []byte(p.code)) != 1 {
		return nil, nil
	}
	s.pair = nil
	return p, s.bot
}

// returnPairing undoes takePairing, unless there is a new link by now.
func (l *Live) returnPairing(a engine.Account, p *pairing) {
	s := l.account(a, true)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pair == nil {
		s.pair = p
	}
}

// lockBot takes the host-wide lock of a bot's token, or says that another
// process receives its updates.
func (l *Live) lockBot(a engine.Account) (release func(), err error) {
	token, err := readBotToken(l.Bots[a].TokenFile)
	if err != nil {
		return nil, err
	}
	release, err = filelock.Take(l.lockPath(token))
	var held *filelock.InUse
	if errors.As(err, &held) {
		return nil, fmt.Errorf("%w: another process already receives the updates of %s's bot token: %w; stop it first", engine.ErrRejected, a, held)
	}
	return release, err
}

// BotHealth says whether a bot is connected, since when, and when an update
// last came.
func (l *Live) BotHealth(a engine.Account) engine.BotHealth {
	b, err := l.connectedBot(a)
	if err != nil {
		return engine.BotHealth{}
	}
	h := engine.BotHealth{Connected: true, Username: b.me.Username, Since: b.since}
	if t := b.last.Load(); t > 0 {
		h.LastUpdate = time.Unix(t, 0)
	}
	return h
}
