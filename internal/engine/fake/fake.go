// Package fake is the fixture-backed adapter. It behaves the way
// the scripted account says and knows nothing else.
package fake

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/botscript"
	"github.com/i-Naji/gramux/internal/fixture"
	"github.com/i-Naji/gramux/internal/format"
)

// Engine serves the fixture. Calls counts every operation by "op:peer".
type Engine struct {
	mu     sync.Mutex
	f      *fixture.Fixture
	owner  engine.Account
	member map[string]engine.Membership // account/peer
	// loseJoin makes the next request to join go without an answer.
	loseJoin bool
	Calls    map[string]int
	// ChatMessages holds the messages of chats other than Alice's, oldest first.
	ChatMessages map[string][]engine.ChatMessage
	// LastAdmin is the last admin operation.
	LastAdmin engine.AdminOp
	// FolderList is what Folders returns.
	FolderList []engine.Folder
	// Log is the change feed; tests add to it what updates would bring.
	Log *engine.ChangeLog
	// LastEntities is the formatting of the last formatted edit.
	LastEntities []format.Entity
	// LastChatQuery is the last query of the chat list.
	LastChatQuery engine.ChatQuery
	// LastHistory is the last query of a chat's messages.
	LastHistory engine.HistoryQuery
	// LastSearch and LastGlobal are the last searches of a chat and across
	// chats.
	LastSearch engine.SearchQuery
	LastGlobal engine.GlobalQuery
	// LastMark is the last chat marked, and how: "user:501 read:0".
	LastMark string
	// LastWait is how long the last wait for messages was asked to last.
	LastWait time.Duration
	// LastReply is the message the last send to a chat answered.
	LastReply int
	// LastReaction is the last reaction set: "user:502 20 👍".
	LastReaction string
	sent         map[int]sentMessage // messages sent to chats, by ID
	// LastFile is the last file sent to a chat.
	LastFile SentFile
	// LastFind is the limit of the last search for chats by name.
	LastFind int
	// Records of the last call of each kind, for tests.
	LastPin, LastVote, LastOrganize string
	LastAround                      int
	LastPoll                        engine.OutPoll
	LastAlbum                       []SentFile
	pins                            map[string][]int
	transcribing                    map[int]bool
	watches                         map[chan struct{}]bool
	// LastCard is the last card sent, Doings what the other side was shown,
	// and DraftIn the chat that has a draft.
	LastCard engine.Card
	// LastTables are the last tables sent.
	LastTables []engine.Table
	Doings     []string
	DraftIn    string
	// Offer is the text of the inline bot's result; "" is "meow".
	Offer string
	// LastOptions went with the last send to a chat.
	LastOptions engine.SendOptions
	// LastAsk is what a call of details.go was asked last.
	LastAsk   string
	long      []engine.ChatMessage
	failRead  error
	readsLeft int
	// ExtraChats are added to the chat list. SlowHistory makes each read of
	// a chat take this long, and MaxReads is the most at once.
	ExtraChats        []engine.Chat
	SlowHistory       time.Duration
	MaxReads, reading int

	// SlowUpload makes each upload take this long, BeforeUpload runs in it
	// before the file is opened, and MaxUploads is the most at once.
	SlowUpload            time.Duration
	BeforeUpload          func()
	MaxUploads, uploading int
	// Slow makes each download take this long.
	Slow time.Duration
	// Limits are the account's file limits; a plain account's at first.
	Limits   engine.FileLimits
	chatSink map[int64]int
	fail     map[string]error
	loseSend int // answers of sends to lose, the next first

	// StallHistory makes History for the named peers return the first batch
	// with a cursor that never advances.
	StallHistory map[string]bool
	// DenyHistory makes History for the named peers answer "denied", as
	// when the account is removed from a channel between two calls.
	DenyHistory map[string]bool

	// sink is the independent record of applied sends: identifier to
	// message ID. It is written before any simulated lost reply.
	sink map[int64]int
	Sent []Sent
	// LoseNextAck applies the next send and then fails without an answer.
	LoseNextAck bool
	// DropNextSend fails the next send before it is applied.
	DropNextSend bool
	// RejectSends makes Telegram refuse every send.
	RejectSends bool

	offline map[engine.Account]bool
	flood   map[string]time.Duration
	login   map[engine.Account]engine.LoginState
	codes   int
	bots    map[engine.Account]*botscript.Chat
	// Passwords gives an account two-step verification.
	Passwords map[engine.Account]string
}

// LoginCode is the code that a login by phone number expects.
const LoginCode = "12345"

var (
	_ engine.Login      = (*Engine)(nil)
	_ engine.PhoneLogin = (*Engine)(nil)
)

// SubmitPhone sends a code for any phone number, to the app.
func (e *Engine) SubmitPhone(_ context.Context, a engine.Account, _ string) (engine.LoginState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.offline[a] {
		return engine.LoginState{State: engine.LoginDone}, nil
	}
	e.login[a] = engine.LoginState{State: engine.LoginCode, Sent: engine.SentToApp, Length: len(LoginCode), Expires: e.f.Now.Add(10 * time.Minute)}
	return e.login[a], nil
}

// ResendCode sends the code again, by SMS.
func (e *Engine) ResendCode(_ context.Context, a engine.Account) (engine.LoginState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := e.login[a]
	if st.State != engine.LoginCode {
		return st, fmt.Errorf("%w: no code is expected for %s", engine.ErrRejected, a)
	}
	st.Sent, st.Reason = engine.SentBySMS, ""
	e.login[a] = st
	return st, nil
}

// SubmitCode answers the code.
func (e *Engine) SubmitCode(_ context.Context, a engine.Account, code string) (engine.LoginState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := e.login[a]
	switch {
	case st.State != engine.LoginCode:
		return st, fmt.Errorf("%w: no code is expected for %s", engine.ErrRejected, a)
	case code != LoginCode:
		st.Reason = "code_invalid"
	case e.Passwords[a] != "":
		st = engine.LoginState{State: engine.LoginPassword}
	default:
		delete(e.login, a)
		delete(e.offline, a)
		return engine.LoginState{State: engine.LoginDone}, nil
	}
	e.login[a] = st
	return st, nil
}

// StartLogin offers a code to an account that is not connected.
func (e *Engine) StartLogin(_ context.Context, a engine.Account) (engine.LoginState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.offline[a] {
		return engine.LoginState{State: engine.LoginDone}, nil
	}
	if e.login[a].State != engine.LoginPassword {
		e.codes++
		e.login[a] = engine.LoginState{
			State: engine.LoginScan, URL: fmt.Sprintf("tg://login?token=fixture-%d", e.codes),
			Expires: e.f.Now.Add(30 * time.Second),
		}
	}
	return e.login[a], nil
}

// LoginStatus reports where the account's login stands.
func (e *Engine) LoginStatus(_ context.Context, a engine.Account) (engine.LoginState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.offline[a] {
		return engine.LoginState{State: engine.LoginDone}, nil
	}
	if st, ok := e.login[a]; ok {
		return st, nil
	}
	return engine.LoginState{State: engine.LoginNone}, nil
}

// SubmitPassword answers two-step verification.
func (e *Engine) SubmitPassword(_ context.Context, a engine.Account, password string) (engine.LoginState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.login[a].State != engine.LoginPassword {
		return e.login[a], fmt.Errorf("%w: no password is expected for %s", engine.ErrRejected, a)
	}
	if password != e.Passwords[a] {
		st := engine.LoginState{State: engine.LoginPassword, Reason: "password_invalid"}
		e.login[a] = st
		return st, nil
	}
	delete(e.login, a)
	delete(e.offline, a)
	return engine.LoginState{State: engine.LoginDone}, nil
}

// Scan is the owner scanning the code with their Telegram app.
func (e *Engine) Scan(a engine.Account) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.login[a].State != engine.LoginScan {
		return
	}
	if e.Passwords[a] != "" {
		e.login[a] = engine.LoginState{State: engine.LoginPassword}
		return
	}
	delete(e.login, a)
	delete(e.offline, a)
}

// FloodOnce makes the next call of the operation ("history", "search",
// "link", "join", "membership" or "fetch") answer with a flood wait.
func (e *Engine) FloodOnce(op string, wait time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.flood[op] = wait
}

// FailOnce makes the next call of op fail with err before it does anything.
func (e *Engine) FailOnce(op string, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.fail == nil {
		e.fail = map[string]error{}
	}
	e.fail[op] = err
}

// gate refuses a call of a disconnected account and applies an armed flood
// wait.
func (e *Engine) gate(a engine.Account, op string) error {
	if e.offline[a] {
		return engine.ErrNotAuthorized
	}
	if err, ok := e.fail[op]; ok {
		delete(e.fail, op)
		return err
	}
	if wait, ok := e.flood[op]; ok {
		delete(e.flood, op)
		return engine.FloodWait{Wait: wait}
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

// Authorized reports whether the account is connected.
func (e *Engine) Authorized(a engine.Account) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return !e.offline[a]
}

// label maps an owner's reference to the fixture's peer label. A public
// peer has the handle "@<label>_channel"; a private one the invite
// "+inv<LABEL>". A fixture label is accepted as it is.
func (e *Engine) label(a engine.Account, ref string) (string, bool) {
	if e.known(a, ref) {
		return ref, true
	}
	seen := map[string]bool{}
	for _, m := range e.f.Messages {
		if m.Tenant != a.Tenant || m.Account != a.User || seen[m.Peer] {
			continue
		}
		seen[m.Peer] = true
		want := "+inv" + m.Peer
		if m.Public {
			want = "@" + strings.ToLower(m.Peer) + "_channel"
		}
		if ref == want {
			return m.Peer, true
		}
	}
	return "", false
}

var _ engine.Research = (*Engine)(nil)

// New builds the adapter in the fixture's initial membership state.
func New(f *fixture.Fixture) *Engine {
	e := &Engine{
		f:            f,
		owner:        engine.Account{Tenant: f.Destination[0], User: f.Destination[1]},
		member:       map[string]engine.Membership{},
		Calls:        map[string]int{},
		StallHistory: map[string]bool{}, DenyHistory: map[string]bool{},
		sink:    map[int64]int{},
		offline: map[engine.Account]bool{},
		flood:   map[string]time.Duration{},
		login:   map[engine.Account]engine.LoginState{},
		Limits:  engine.FileLimits{Upload: engine.MaxUpload, Download: engine.MaxDownload},
		Log:     engine.NewChangeLog(100),
	}
	e.member[e.owner.String()+"/B"] = engine.Member
	for _, m := range f.Messages {
		a := engine.Account{Tenant: m.Tenant, User: m.Account}
		if a != e.owner {
			e.member[a.String()+"/"+m.Peer] = engine.Member
		}
	}
	return e
}

func (e *Engine) count(op, peer string) { e.Calls[op+":"+peer]++ }

// CallCounts returns a copy of the counters.
func (e *Engine) CallCounts() map[string]int {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[string]int, len(e.Calls))
	for k, v := range e.Calls {
		out[k] = v
	}
	return out
}

func (e *Engine) known(a engine.Account, peer string) bool {
	for _, m := range e.f.Messages {
		if m.Tenant == a.Tenant && m.Account == a.User && m.Peer == peer {
			return true
		}
	}
	return false
}

// readable: A is public and readable before joining; C and D never are.
func (e *Engine) readable(a engine.Account, peer string) bool {
	if !e.known(a, peer) {
		return false
	}
	if a != e.owner {
		return true
	}
	return peer == "A" || peer == "B"
}

func (e *Engine) Resolve(_ context.Context, a engine.Account, ref string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.offline[a] {
		return "", engine.ErrNotAuthorized
	}
	e.count("resolve", ref)
	peer, ok := e.label(a, ref)
	if !ok {
		return "", engine.ErrNotFound
	}
	return peer, nil
}

func (e *Engine) Membership(_ context.Context, a engine.Account, peer string) (engine.Membership, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "membership"); err != nil {
		return 0, err
	}
	e.count("membership", peer)
	if !e.known(a, peer) {
		return 0, engine.ErrNotFound
	}
	return e.member[a.String()+"/"+peer], nil
}

// LoseNextJoin makes the next request to join go out without an answer.
func (e *Engine) LoseNextJoin() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.loseJoin = true
}

func (e *Engine) JoinAgain(ctx context.Context, a engine.Account, peer string, was engine.Membership) (engine.JoinOutcome, error) {
	e.mu.Lock()
	if key := a.String() + "/" + peer; e.member[key] == was && was != engine.Member {
		delete(e.member, key)
	}
	e.mu.Unlock()
	return e.Join(ctx, a, peer)
}

func (e *Engine) Record(_ context.Context, _ engine.Account, peer string) (string, error) {
	return peer, nil
}

func (e *Engine) Join(_ context.Context, a engine.Account, peer string) (engine.JoinOutcome, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "join"); err != nil {
		return 0, err
	}
	e.count("join", peer)
	if !e.known(a, peer) {
		return 0, engine.ErrNotFound
	}
	key := a.String() + "/" + peer
	switch {
	case e.member[key] == engine.Member:
		return engine.AlreadyMember, nil
	case e.member[key] == engine.Pending:
		return engine.Requested, nil
	case e.member[key] == engine.JoinUnknown:
		return engine.Unanswered, nil
	case e.loseJoin:
		e.loseJoin, e.member[key] = false, engine.JoinUnknown
		return 0, errors.New("fake: the connection was reset")
	case peer == "A":
		e.member[key] = engine.Member
		return engine.Joined, nil
	case peer == "C":
		e.member[key] = engine.Pending
		e.count("join_request", peer)
		return engine.Requested, nil
	}
	return 0, engine.ErrDenied
}

func (e *Engine) convert(m fixture.Message) engine.Message {
	out := engine.Message{
		Ref:     engine.MsgRef{Peer: m.Peer, ID: m.ID},
		Date:    m.Date,
		Text:    m.Text,
		Author:  m.Author,
		Public:  m.Public,
		ReplyTo: m.ReplyTo,
	}
	if p, id, ok := m.ForwardOrigin(); ok {
		out.Forward = &engine.MsgRef{Peer: p, ID: id}
	}
	return out
}

func (e *Engine) byID(a engine.Account, peer string, ids []int) []engine.Message {
	out := make([]engine.Message, 0, len(ids))
	for _, id := range ids {
		if m, ok := e.f.Message(a.Tenant, a.User, peer, id); ok {
			out = append(out, e.convert(m))
		}
	}
	return out
}

// batches returns the listed pages for the fixture's own account and a single
// newest-first page for any other account.
func (e *Engine) batches(a engine.Account, peer string) [][]int {
	if a == e.owner {
		return e.f.HistoryPages[peer]
	}
	var ids []int
	for _, m := range e.f.Messages {
		if m.Tenant == a.Tenant && m.Account == a.User && m.Peer == peer {
			ids = append(ids, m.ID)
		}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(ids)))
	return [][]int{ids}
}

func cursor(a engine.Account, peer string, oldest int) engine.Cursor {
	return engine.Cursor(fmt.Sprintf("%s/%s/%d", a, peer, oldest))
}

func (e *Engine) History(_ context.Context, a engine.Account, peer string, c engine.Cursor) (engine.Page, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "history"); err != nil {
		return engine.Page{}, err
	}
	e.count("history", peer)
	if !e.readable(a, peer) {
		return engine.Page{}, engine.ErrDenied
	}
	pages := e.batches(a, peer)
	next := 0
	if c != "" {
		prefix := a.String() + "/" + peer + "/"
		oldest, err := strconv.Atoi(strings.TrimPrefix(string(c), prefix))
		if !strings.HasPrefix(string(c), prefix) || err != nil {
			return engine.Page{}, engine.ErrUnknownCursor
		}
		next = -1
		for i, b := range pages {
			if len(b) > 0 && b[len(b)-1] == oldest {
				next = i + 1
			}
		}
		if next < 0 {
			return engine.Page{}, engine.ErrUnknownCursor
		}
	}
	if e.DenyHistory[peer] {
		return engine.Page{}, engine.ErrDenied
	}
	if e.StallHistory[peer] {
		b := pages[0]
		return engine.Page{Messages: e.byID(a, peer, b), Next: cursor(a, peer, b[len(b)-1])}, nil
	}
	if next >= len(pages) {
		return engine.Page{End: true}, nil
	}
	b := pages[next]
	return engine.Page{Messages: e.byID(a, peer, b), Next: cursor(a, peer, b[len(b)-1])}, nil
}

// Search filters the listed hits to the raw term. It does not normalize,
// which is how the fixture models server search missing the Persian form.
func (e *Engine) Search(_ context.Context, a engine.Account, peer, term string) ([]engine.Message, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "search"); err != nil {
		return nil, err
	}
	e.count("search", peer)
	if !e.readable(a, peer) {
		return nil, engine.ErrDenied
	}
	var ids []int
	if a == e.owner {
		ids = e.f.SearchHits[peer]
	} else {
		ids = e.batches(a, peer)[0]
	}
	var out []engine.Message
	for _, m := range e.byID(a, peer, ids) {
		if strings.Contains(strings.ToLower(m.Text), strings.ToLower(term)) {
			out = append(out, m)
		}
	}
	return out, nil
}

// Link returns the fixture's link for a message the account can read.
func (e *Engine) Link(_ context.Context, a engine.Account, ref engine.MsgRef) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "link"); err != nil {
		return "", err
	}
	e.count("link", ref.Peer)
	if !e.readable(a, ref.Peer) {
		return "", engine.ErrDenied
	}
	m, ok := e.f.Message(a.Tenant, a.User, ref.Peer, ref.ID)
	if !ok {
		return "", engine.ErrNotFound
	}
	return m.Link, nil
}

// Fetch returns the fixture's records for the given IDs.
func (e *Engine) Fetch(_ context.Context, a engine.Account, refs []engine.MsgRef) ([]engine.Message, []engine.MsgRef, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "fetch"); err != nil {
		return nil, nil, err
	}
	var found []engine.Message
	var gone []engine.MsgRef
	for _, ref := range refs {
		e.count("fetch", ref.Peer)
		if !e.readable(a, ref.Peer) {
			return nil, nil, engine.ErrDenied
		}
		if m, ok := e.f.Message(a.Tenant, a.User, ref.Peer, ref.ID); ok {
			found = append(found, e.convert(m))
		} else {
			gone = append(gone, ref)
		}
	}
	return found, gone, nil
}

var errNoReply = errors.New("fake: connection lost")

// Sent is one message the fake Telegram applied to an account's Saved
// Messages.
type Sent struct {
	Account engine.Account
	Text    string
}

// Delivered returns the applied sends in order.
func (e *Engine) Delivered() []Sent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Sent(nil), e.Sent...)
}

// Send appends to the sink unless the identifier was already used.
func (e *Engine) Send(_ context.Context, a engine.Account, id int64, text string) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.offline[a] {
		return 0, engine.ErrNotAuthorized
	}
	e.count("send", "self")
	if e.RejectSends {
		return 0, fmt.Errorf("%w: CHAT_WRITE_FORBIDDEN", engine.ErrRejected)
	}
	if e.DropNextSend {
		e.DropNextSend = false
		return 0, errNoReply
	}
	if _, used := e.sink[id]; used {
		return 0, engine.ErrDuplicateSend
	}
	e.sink[id] = 9001 + len(e.sink)
	e.Sent = append(e.Sent, Sent{Account: a, Text: text})
	if e.LoseNextAck {
		e.LoseNextAck = false
		return 0, errNoReply
	}
	return e.sink[id], nil
}

// SinkSize returns how many sends were applied.
func (e *Engine) SinkSize() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.sink)
}

// Break arms one fault for the next send.
func (e *Engine) Break(loseAck, drop bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.LoseNextAck, e.DropNextSend = loseAck, drop
}

var (
	_ engine.ChatList      = (*Engine)(nil)
	_ engine.ChatReader    = (*Engine)(nil)
	_ engine.ChatSearcher  = (*Engine)(nil)
	_ engine.ChatWaiter    = (*Engine)(nil)
	_ engine.ChatMarker    = (*Engine)(nil)
	_ engine.ChatSender    = (*Engine)(nil)
	_ engine.MessageEditor = (*Engine)(nil)
	_ engine.FileSender    = (*Engine)(nil)
	_ engine.FileFetcher   = (*Engine)(nil)
	_ engine.Directory     = (*Engine)(nil)
	_ engine.ChatExtras    = (*Engine)(nil)
)

// AfterReads makes the read of a chat after n more fail with err.
func (e *Engine) AfterReads(n int, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.readsLeft, e.failRead = n, err
}
