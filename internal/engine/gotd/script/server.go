// Package script is a scripted Telegram server for the gotd lane. It sits
// below gotd's generated client and answers from the fixture, so the adapter's
// mapping runs against real TL requests and replies without any network.
// A scripted reply is still a simulation of the server.
package script

import (
	"context"
	"errors"
	"github.com/i-Naji/gramux/internal/engine/botscript"
	"sort"
	"strings"
	"sync"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/fixture"
)

// Server answers for one account.
type Server struct {
	mu      sync.Mutex
	faults  map[uint32][]error
	answers map[uint32]handler
	faulted int
	f       *fixture.Fixture
	acct    engine.Account
	owner   bool
	byLabel map[string]*channel
	byID    map[int64]*channel
	calls   map[string]int
	stall   map[string]bool
	push    func(tg.UpdatesClass)

	sink            map[int64]int // applied sends: identifier -> message ID
	loseAck, dropTx bool
	loseJoin        bool

	bot      *botscript.Chat // this account's chat with the scripted bot
	botExtra []*tg.Message
	foreign  *tg.Message // a message in a chat that is not the bot's
	failGet  int         // messages.getMessages fails this many more times
	failCB   bool        // the next callback fails before it is passed on
	silent   bool
	rejectTx error

	// The account's chat list and its own update sequence.
	dialogs map[string]*dialog
	events  []commonEvent
	pts     int
	nextMsg int
	tooLong bool
	// DialogPage, when positive, caps a page of the chat list.
	DialogPage int
	// floodAfter counts down to a flood wait of floodSecs on the list.
	floodAfter, floodSecs int
	files                 map[int64][]byte
	revoked               bool
	premium               bool
	polls                 map[int]*tg.InputMediaPoll
	voices                map[int]string
	asked                 map[int]bool
	trials                int
	stored                map[int64]SentFile
	keptMedia             map[int64]tg.MessageMediaClass
	groups                int
	parts                 map[int64]map[int][]byte
	sentFiles             map[int]SentFile
	reactions             map[int]string
	partMu                sync.Mutex
	inFlight, maxParts    int

	// SliceLimit caps the events one channel difference returns.
	SliceLimit int
	// TooLongOver, when positive, makes the server refuse to replay a gap of
	// more events than this and answer with only the newest message.
	TooLongOver int
}

var _ tg.Invoker = (*Server)(nil)

// New builds the server for one account in the fixture's initial state.
func New(f *fixture.Fixture, a engine.Account) *Server {
	s := &Server{
		f: f, acct: a,
		owner:   a == engine.Account{Tenant: f.Destination[0], User: f.Destination[1]},
		byLabel: map[string]*channel{}, byID: map[int64]*channel{},
		calls: map[string]int{}, stall: map[string]bool{},
		SliceLimit: 100, sink: map[int64]int{}, trials: 10,
		bot: botscript.NewChat(f.Now),
	}
	s.seedDialogs()
	salt := int64(0)
	for _, b := range []byte(a.String()) {
		salt = salt*131 + int64(b)
	}
	private := map[string]bool{}
	for _, m := range f.Messages {
		if m.Tenant != a.Tenant || m.Account != a.User {
			continue
		}
		c := s.byLabel[m.Peer]
		if c == nil {
			c = &channel{label: m.Peer, msgs: map[int]fixture.Message{}, edits: map[int]int{}, pts: 10}
			s.byLabel[m.Peer] = c
		}
		c.msgs[m.ID] = m
		if !m.Public {
			private[m.Peer] = true
		}
	}
	labels := make([]string, 0, len(s.byLabel))
	for l := range s.byLabel {
		labels = append(labels, l)
	}
	sort.Strings(labels)
	for i, l := range labels {
		c := s.byLabel[l]
		// The same channel ID carries a different access hash per account,
		// as on Telegram.
		c.id = int64(1001 + i)
		c.hash = int64(f.Seed)*1_000_003 + c.id*31 + salt
		s.byID[c.id] = c
		if private[l] {
			c.invite = "inv" + l
		} else {
			c.username = strings.ToLower(l) + "_channel"
		}
		switch {
		case !s.owner:
			c.member = true
		case l == "B":
			c.member = true
		case l == "C":
			c.needsApproval = true
		case l == "D":
			c.closed = true
		}
	}
	return s
}

// Calls returns a copy of the request counters, keyed "op:label".
func (s *Server) Calls() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int, len(s.calls))
	for k, v := range s.calls {
		out[k] = v
	}
	return out
}

func rpc(msg string) error { return tgerr.New(400, msg) }

func reply(out bin.Decoder, resp bin.Encoder) error {
	var b bin.Buffer
	if err := resp.Encode(&b); err != nil {
		return err
	}
	return out.Decode(&b)
}

// Invoke answers one request. An unscripted method fails loudly.
func (s *Server) Invoke(_ context.Context, input bin.Encoder, output bin.Decoder) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if typed, ok := input.(interface{ TypeID() uint32 }); ok {
		if queue := s.faults[typed.TypeID()]; len(queue) > 0 {
			s.faults[typed.TypeID()] = queue[1:]
			s.faulted++
			return queue[0]
		}
		if answer := s.answers[typed.TypeID()]; answer != nil {
			res, _, err := answer(s, input)
			if err != nil {
				return err
			}
			return reply(output, res)
		}
		for _, h := range handlers()[typed.TypeID()] {
			res, handled, err := h(s, input)
			if !handled {
				continue
			}
			if err != nil {
				return err
			}
			return reply(output, res)
		}
	}
	if handled, err := s.botRequest(input, output); handled {
		return err
	}
	return s.research(input, output)
}

// Attach connects a client's update handler, or disconnects it with nil.
func (s *Server) Attach(push func(tg.UpdatesClass)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.push = push
}

// errNoReply is a transport failure: no answer from the server at all.
var errNoReply = errors.New("script: connection lost")

// Fault makes the next n requests of a type fail with err before they are
// served, as Telegram answers a flood wait or a failure of its own.
func (s *Server) Fault(typeID uint32, err error, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.faults == nil {
		s.faults = map[uint32][]error{}
	}
	for range n {
		s.faults[typeID] = append(s.faults[typeID], err)
	}
}

// Faulted is how many requests were answered with a fault.
func (s *Server) Faulted() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.faulted
}
