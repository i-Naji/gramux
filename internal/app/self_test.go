package app_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/policy"
)

var noter = policy.Grant{Name: "noter", Tenant: "T1", Accounts: []string{"U1"},
	Scopes: []string{policy.ScopeChats, policy.ScopeRead, policy.ScopeSend}, ReadChats: []string{policy.Me}, SendTo: []string{policy.Me}}

func TestMeOnAGrantIsTheAccountsOwnChatOnceKnown(t *testing.T) {
	w := sendWorld(t)
	// Before the service knows the account's own chat, "me" matches nothing.
	if _, err := w.svc.ChatSend(ctx, noter, "U1", fake.SelfID, app.ChatSendRequest{Text: "note", IdempotencyKey: "n1"}); !errors.Is(err, policy.ErrForbidden) {
		t.Fatalf("send before the own chat is known: %v", err)
	}
	self, err := w.svc.SelfChat(ctx, noter, "U1")
	if err != nil || self != fake.SelfID {
		t.Fatalf("self chat: %q %v", self, err)
	}
	res, err := w.svc.ChatSend(ctx, noter, "U1", self, app.ChatSendRequest{Text: "note to self", IdempotencyKey: "n2"})
	if err != nil || res.State != app.ActionDone {
		t.Fatalf("send to own chat: %+v %v", res, err)
	}
	if n := w.eng.SentTo(fake.SelfID); n != 1 {
		t.Errorf("Saved Messages got %d, want 1", n)
	}
	// "me" never reaches anyone else.
	for _, chat := range []string{"user:501", "user:502", "chat:601"} {
		if _, err := w.svc.ChatSend(ctx, noter, "U1", chat, app.ChatSendRequest{Text: "x", IdempotencyKey: "x-" + chat}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("send to %s with only me listed: %v", chat, err)
		}
		if _, err := w.svc.ChatRead(ctx, noter, "U1", chat, app.HistoryQuery{}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("read %s with only me listed: %v", chat, err)
		}
	}
	if n := w.eng.SentTo("user:501") + w.eng.SentTo("user:502"); n != 0 {
		t.Errorf("refused sends went out: %d", n)
	}
}

func TestSelfChatKeepsToTheGrant(t *testing.T) {
	w := sendWorld(t)
	other := noter
	other.Tenant = "T2"
	if _, err := w.svc.SelfChat(ctx, other, "U1"); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("another tenant: %v", err)
	}
	if _, err := w.svc.SelfChat(ctx, noter, "U9"); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("an account outside the grant: %v", err)
	}
	if !noter.NamesSelf() || sender.NamesSelf() {
		t.Error("NamesSelf")
	}
}

func TestUsernamesOnAGrantResolveToTheirChats(t *testing.T) {
	w := sendWorld(t)
	friend := policy.Grant{Name: "friend", Tenant: "T1", Accounts: []string{"U1"},
		Scopes: []string{policy.ScopeRead, policy.ScopeSend}, ReadChats: []string{"@Alice"}, SendTo: []string{"@alice"}}
	// Before resolution the username matches nothing.
	if _, err := w.svc.ChatRead(ctx, friend, "U1", "user:501", app.HistoryQuery{}); !errors.Is(err, policy.ErrForbidden) {
		t.Fatalf("read before resolution: %v", err)
	}
	// A listed name resolves without the chats scope, in any case.
	id, err := w.svc.ResolveChat(ctx, friend, "U1", "@ALICE")
	if err != nil || id != "user:501" {
		t.Fatalf("resolve: %q %v", id, err)
	}
	if _, err := w.svc.ChatRead(ctx, friend, "U1", "user:501", app.HistoryQuery{}); err != nil {
		t.Errorf("read after resolution: %v", err)
	}
	if _, err := w.svc.ChatSend(ctx, friend, "U1", "user:501", app.ChatSendRequest{Text: "hi", IdempotencyKey: "a1"}); err != nil {
		t.Errorf("send after resolution: %v", err)
	}
	// Names not on the lists need the chats scope to resolve, and resolving
	// one never widens the grant.
	if _, err := w.svc.ResolveChat(ctx, friend, "U1", "@shop_bot"); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("unlisted name without the chats scope: %v", err)
	}
	browser := friend
	browser.Scopes = append(browser.Scopes, policy.ScopeChats)
	if id, err := w.svc.ResolveChat(ctx, browser, "U1", "@shop_bot"); err != nil || id != "user:7777" {
		t.Errorf("unlisted name with the chats scope: %q %v", id, err)
	}
	if _, err := w.svc.ChatSend(ctx, browser, "U1", "user:7777", app.ChatSendRequest{Text: "x", IdempotencyKey: "a2"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("send to a resolved but unlisted chat: %v", err)
	}
	for _, bad := range []string{"alice", "@a", "user:501", "@al ice"} {
		if _, err := w.svc.ResolveChat(ctx, browser, "U1", bad); err == nil {
			t.Errorf("resolved %q", bad)
		}
	}
	if got := friend.Aliases(); len(got) != 1 || got[0] != "@alice" {
		t.Errorf("aliases %v", got)
	}
}

func TestABotAccountRefusesToolsItCannotServeYet(t *testing.T) {
	w := sendWorld(t)
	w.svc.Bots = map[engine.Account]bool{{Tenant: "T1", User: "U1"}: true}
	// Without a store of what the bot received, even reads are refused.
	if _, err := w.svc.ChatRead(ctx, reader, "U1", "user:501", app.HistoryQuery{}); !errors.Is(err, app.ErrUnsupported) {
		t.Errorf("read on a bot without its store: %v", err)
	}
	lister := reader
	lister.Scopes = []string{policy.ScopeChats, policy.ScopeRead}
	if _, err := w.svc.Inbox(ctx, lister, "U1", app.InboxQuery{}); !errors.Is(err, app.ErrUnsupported) {
		t.Errorf("inbox on a bot: %v", err)
	}
	if v := w.svc.Access(reader); v.Accounts[0].Kind != "bot" {
		t.Errorf("access kind: %+v", v.Accounts)
	}
}

// A name that stood for a chat goes on doing so when Telegram cannot say what
// it stands for now, and stops only when the name is gone.
func TestAUsernameKeepsItsChatWhenItCannotBeLookedUpAgain(t *testing.T) {
	w := sendWorld(t)
	friend := policy.Grant{Name: "friend", Tenant: "T1", Accounts: []string{"U1"},
		Scopes: []string{policy.ScopeRead}, ReadChats: []string{"@Alice"}}
	now := time.Now()
	w.svc.NamesClockForTest(func() time.Time { return now })
	if _, err := w.svc.ResolveChat(ctx, friend, "U1", "@alice"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(61 * time.Minute)
	w.eng.FailOnce("resolve_name", engine.FloodWait{Wait: time.Hour})
	w.svc.ResolveLists(ctx, friend, "U1")
	if _, err := w.svc.ChatRead(ctx, friend, "U1", "user:501", app.HistoryQuery{}); err != nil {
		t.Errorf("read after a failed lookup: %v", err)
	}
	now = now.Add(6 * time.Minute)
	w.eng.FailOnce("resolve_name", fmt.Errorf("%w: @alice", engine.ErrNotFound))
	w.svc.ResolveLists(ctx, friend, "U1")
	if _, err := w.svc.ChatRead(ctx, friend, "U1", "user:501", app.HistoryQuery{}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("read after the name was gone: %v", err)
	}
}
