package app_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/policy"
)

var inboxer = policy.Grant{Name: "inboxer", Tenant: "T1", Accounts: []string{"U1"},
	Scopes: []string{policy.ScopeChats, policy.ScopeRead}, ReadChats: []string{"user:501"}}

func inboxWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.svc.Chats = w.eng
	w.svc.Chats = w.eng
	return w
}

// The inbox is the unread chats with what others wrote since the account
// last read them. Chats off the read list show their counts only.
func TestTheInboxShowsWhatOthersWroteSinceTheLastRead(t *testing.T) {
	w := inboxWorld(t)
	view, err := w.svc.Inbox(ctx, inboxer, "U1", app.InboxQuery{})
	if err != nil {
		t.Fatal(err)
	}
	// The family chat is muted and left out.
	if len(view.Chats) != 1 || view.Chats[0].ID != "user:501" {
		t.Fatalf("chats: %+v", view.Chats)
	}
	alice := view.Chats[0]
	if !alice.Readable || len(alice.Messages) == 0 {
		t.Fatalf("Alice: %+v", alice)
	}
	for _, m := range alice.Messages {
		if m.ID <= alice.LastReadID || m.Out {
			t.Errorf("message %d (out %v) is not unread; last read %d", m.ID, m.Out, alice.LastReadID)
		}
	}
	if alice.More != alice.Unread-len(alice.Messages) {
		t.Errorf("more %d with %d unread and %d shown", alice.More, alice.Unread, len(alice.Messages))
	}
	reads := w.eng.Calls["chat_history"]
	muted, err := w.svc.Inbox(ctx, inboxer, "U1", app.InboxQuery{Muted: true})
	if err != nil || len(muted.Chats) != 2 || muted.Chats[0].ID != "chat:601" {
		t.Fatalf("with muted chats: %+v %v", muted.Chats, err)
	}
	if family := muted.Chats[0]; family.Readable || len(family.Messages) != 0 || family.Unread == 0 {
		t.Errorf("a chat off the read list: %+v", family)
	}
	if n := w.eng.Calls["chat_history"] - reads; n != 1 {
		t.Errorf("%d chats were read, want only Alice's", n)
	}
	if _, err := w.svc.Inbox(ctx, inboxer, "U1", app.InboxQuery{PerChat: 5000, Chats: 5000}); err != nil {
		t.Fatal(err)
	}
	if got := w.eng.LastHistory.Limit; got != app.MaxInboxPerChat {
		t.Errorf("asked the engine for %d messages, want %d", got, app.MaxInboxPerChat)
	}
	one, err := w.svc.Inbox(ctx, inboxer, "U1", app.InboxQuery{Muted: true, Chats: 1})
	if err != nil || len(one.Chats) != 1 {
		t.Errorf("one chat: %+v %v", one.Chats, err)
	}
}

func TestTheInboxNeedsTheChatsAndReadScopes(t *testing.T) {
	w := inboxWorld(t)
	for _, scopes := range [][]string{{policy.ScopeChats}, {policy.ScopeRead}} {
		g := inboxer
		g.Scopes = scopes
		if _, err := w.svc.Inbox(ctx, g, "U1", app.InboxQuery{}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("scopes %v: %v", scopes, err)
		}
	}
	var input *app.InputError
	for field, q := range map[string]app.InboxQuery{"chats": {Chats: -1}, "per_chat": {PerChat: -1}} {
		if _, err := w.svc.Inbox(ctx, inboxer, "U1", q); !errors.As(err, &input) || input.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
}

var marker = policy.Grant{Name: "marker", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeMark}, ReadChats: []string{"user:501"}}

func TestAListedChatIsMarkedReadOrUnread(t *testing.T) {
	w := newWorld(t)
	w.svc.Chats = w.eng
	log := logged(w)
	for _, c := range []struct {
		in   app.MarkRequest
		want string
	}{
		{app.MarkRequest{As: "read"}, "read:0"},
		{app.MarkRequest{As: "read", UpToID: 11}, "read:11"},
		{app.MarkRequest{As: "unread"}, "unread"},
	} {
		res, err := w.svc.ChatMark(ctx, marker, "U1", "user:501", c.in)
		if err != nil || res.Chat != "user:501" || res.As != c.in.As {
			t.Fatalf("%+v: %+v %v", c.in, res, err)
		}
		if got := w.eng.LastMark; got != "user:501 "+c.want {
			t.Errorf("%+v reached the engine as %q", c.in, got)
		}
	}
	if !strings.Contains(log.String(), "chat mark") {
		t.Errorf("the log:\n%s", log.String())
	}
	noScope := marker
	noScope.Scopes = []string{policy.ScopeRead, policy.ScopeChats, policy.ScopeSend}
	for name, c := range map[string]struct {
		g    policy.Grant
		chat string
	}{"no mark scope": {noScope, "user:501"}, "a chat not on the read list": {marker, "user:502"}} {
		if _, err := w.svc.ChatMark(ctx, c.g, "U1", c.chat, app.MarkRequest{As: "read"}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var input *app.InputError
	for field, in := range map[string]app.MarkRequest{
		"as": {As: "seen"}, "up_to_id": {As: "read", UpToID: -1},
	} {
		if _, err := w.svc.ChatMark(ctx, marker, "U1", "user:501", in); !errors.As(err, &input) || input.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
	if _, err := w.svc.ChatMark(ctx, marker, "U1", "user:501", app.MarkRequest{As: "unread", UpToID: 5}); !errors.As(err, &input) || input.Field != "up_to_id" {
		t.Errorf("up_to_id with unread: %v", err)
	}
	w.svc.Chats = nil
	if _, err := w.svc.ChatMark(ctx, marker, "U1", "user:501", app.MarkRequest{As: "read"}); !errors.Is(err, app.ErrUnsupported) {
		t.Errorf("without a marker: %v", err)
	}
}

// Each chat is one round trip to Telegram. The inbox makes three at a time
// and still answers in the order of the chat list.
func TestTheInboxReadsThreeChatsAtATime(t *testing.T) {
	w := inboxWorld(t)
	for i := range 7 {
		w.eng.ExtraChats = append(w.eng.ExtraChats, engine.Chat{ID: fmt.Sprintf("user:%d", 900+i), Kind: "user",
			Unread: 1, LastDate: w.clk.Now().Add(time.Duration(-i) * time.Hour)})
	}
	w.eng.SlowHistory = 30 * time.Millisecond
	g := inboxer
	g.ReadChats = []string{"*"}
	view, err := w.svc.Inbox(ctx, g, "U1", app.InboxQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if w.eng.MaxReads != 3 {
		t.Errorf("%d chats were read at once, want 3", w.eng.MaxReads)
	}
	var order []string
	for _, c := range view.Chats {
		order = append(order, c.ID)
		if !c.Readable || c.Error != "" {
			t.Errorf("%s: %+v", c.ID, c)
		}
	}
	if !slices.IsSortedFunc(view.Chats, func(a, b app.InboxChat) int { return b.LastDate.Compare(a.LastDate) }) || len(order) != 8 {
		t.Errorf("the order of the list was lost: %v", order)
	}
	// Only as many chats are asked for as are shown.
	if _, err := w.svc.Inbox(ctx, g, "U1", app.InboxQuery{Chats: 2}); err != nil {
		t.Fatal(err)
	}
	if q := w.eng.LastChatQuery; q.Limit != 2 || !q.NotMutedAt.Equal(w.clk.Now()) {
		t.Errorf("asked the engine for %+v, want two chats not muted now", q)
	}
}

// A chat that cannot be read says why and does not hide the others. A
// caller that went away gets no half inbox.
func TestTheInboxTellsWhichChatFailed(t *testing.T) {
	w := inboxWorld(t)
	w.eng.FailOnce("history", engine.ErrUnavailable)
	view, err := w.svc.Inbox(ctx, inboxer, "U1", app.InboxQuery{Muted: true})
	if err != nil || len(view.Chats) != 2 {
		t.Fatalf("inbox: %+v %v", view, err)
	}
	for _, c := range view.Chats {
		if want := map[bool]string{true: "unavailable"}[c.Readable]; c.Error != want {
			t.Errorf("%s: error %q, want %q", c.ID, c.Error, want)
		}
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if view, err := w.svc.Inbox(gone, inboxer, "U1", app.InboxQuery{}); !errors.Is(err, context.Canceled) || len(view.Chats) != 0 {
		t.Errorf("a cancelled call: %+v %v", view, err)
	}
}

// unreadable panics on the history of one chat.
type unreadable struct {
	*fake.Engine
	chat string
}

func (u unreadable) ChatHistory(ctx context.Context, a engine.Account, chat string, q engine.HistoryQuery) (engine.HistoryPage, error) {
	if chat == u.chat {
		panic("odd message")
	}
	return u.Engine.ChatHistory(ctx, a, chat, q)
}

func TestAPanicOnOneChatOfTheInboxIsThatChatsError(t *testing.T) {
	w := sendWorld(t)
	w.svc.Chats = unreadable{w.eng, "user:501"}
	g := policy.Grant{Name: "x", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeRead}, ReadChats: []string{"*"}}
	view, err := w.svc.Inbox(ctx, g, "U1", app.InboxQuery{Muted: true})
	if err != nil || len(view.Chats) < 2 {
		t.Fatalf("inbox: %+v %v", view, err)
	}
	for _, ch := range view.Chats {
		if want := map[bool]string{true: "internal"}[ch.ID == "user:501"]; ch.Error != want {
			t.Errorf("%s: error %q, want %q", ch.ID, ch.Error, want)
		}
	}
}
