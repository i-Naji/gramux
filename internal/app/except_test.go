package app_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/policy"
)

// everyone may read and send to every chat but the exceptions.
func everyone(except ...string) policy.Grant {
	return policy.Grant{Name: "all", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeRead, policy.ScopeSend},
		ReadChats: []string{"*"}, SendTo: []string{"*"}, ReadExcept: except, SendExcept: except}
}

func TestEveryChatButTheExceptions(t *testing.T) {
	w := sendWorld(t)
	g := everyone("user:501")
	read := func(chat string) error {
		_, err := w.svc.ChatRead(ctx, g, "U1", chat, app.HistoryQuery{})
		return err
	}
	send := func(chat string) error {
		_, err := w.svc.ChatSend(ctx, g, "U1", chat, app.ChatSendRequest{Text: "hi"})
		return err
	}
	if err := errors.Join(read("user:502"), send("user:502")); err != nil {
		t.Errorf("a chat that is no exception: %v", err)
	}
	if err := read("user:501"); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("reading an exception: %v", err)
	}
	if err := send("user:501"); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("sending to an exception: %v", err)
	}
	if w.eng.SentTo("user:501") != 0 || w.eng.SentTo("user:502") != 1 {
		t.Error("sent to the wrong chat")
	}
	// An exception holds against a list that names the chat as well.
	g.ReadChats = []string{"user:501", "user:502"}
	if err := read("user:501"); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("listed and excepted: %v", err)
	}
	for _, list := range [][]string{{"*"}, {"user:501", "user:502"}} {
		g.ReadChats = list
		// What goes over many chats leaves it out.
		up, err := w.svc.CatchUp(ctx, g, "U1", app.CatchUpQuery{Since: w.clk.Now().Add(-10 * 365 * 24 * time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(up.Chats, func(c app.CatchUpChat) bool { return c.Chat == "user:501" }) ||
			slices.ContainsFunc(up.NotRead, func(c app.NotRead) bool { return c.Chat == "user:501" }) {
			t.Errorf("%v: catch up tells of an exception: %+v", list, up)
		}
	}
}

// An exception that cannot be told could be any chat: nothing is allowed until
// it can, and the access says so.
func TestAnExceptionNobodyCanTellBlocksItsList(t *testing.T) {
	w := sendWorld(t)
	w.eng.FolderList = []engine.Folder{{ID: 2, Title: "Private", Include: []string{"user:501"}}}
	for _, name := range []string{"folder:private", "folder:Nope", "@nobody_here"} {
		g := everyone(name)
		if _, err := w.svc.ChatRead(ctx, g, "U1", "user:502", app.HistoryQuery{}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s before it was looked up, reading: %v", name, err)
		}
		if _, err := w.svc.ChatSend(ctx, g, "U1", "user:502", app.ChatSendRequest{Text: "hi"}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s before it was looked up, sending: %v", name, err)
		}
		w.svc.ResolveLists(ctx, g, "U1")
		_, other := w.svc.ChatRead(ctx, g, "U1", "user:502", app.HistoryQuery{})
		_, itself := w.svc.ChatRead(ctx, g, "U1", "user:501", app.HistoryQuery{})
		known := name == "folder:private"
		if (other == nil) != known || !errors.Is(itself, policy.ErrForbidden) {
			t.Errorf("%s once looked up: another chat %v, its own %v", name, other, itself)
		}
		v := w.svc.Access(g)
		if got := v.ReadExcept[0]; (len(got.Unknown) == 0) != known || !strings.EqualFold(got.Chat, name) {
			t.Errorf("%s: the access says %+v", name, got)
		}
	}
	if n := w.eng.SentTo("user:502"); n != 0 {
		t.Errorf("%d messages went out", n)
	}
}

// A name among the exceptions stands for its chat.
func TestAUsernameAsAnException(t *testing.T) {
	w := sendWorld(t)
	page, err := w.svc.ChatList(ctx, everyone(), "U1", app.ChatQuery{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(page.Chats, func(c engine.Chat) bool { return c.Username != "" })
	if i < 0 {
		t.Skip("no chat of the fixture has a username")
	}
	id, name := page.Chats[i].ID, "@"+strings.TrimPrefix(page.Chats[i].Username, "@")
	g := everyone(strings.ToUpper(name))
	w.svc.ResolveLists(ctx, g, "U1")
	if _, err := w.svc.ChatRead(ctx, g, "U1", id, app.HistoryQuery{}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("%s as an exception: %v", name, err)
	}
	if _, err := w.svc.ChatRead(ctx, g, "U1", "chat:601", app.HistoryQuery{}); err != nil {
		t.Errorf("another chat: %v", err)
	}
}

// Research is no way around an exception by name, nor is having the result
// delivered one around an exception to sending.
func TestExceptionsHoldForResearch(t *testing.T) {
	w := newWorld(t)
	f := w.f
	for name, c := range map[string]struct {
		read, send []string
		deliver    string
		ok         bool
	}{
		"another channel": {read: []string{"@Other_channel"}, send: []string{"me"}, ok: true},
		"the channel":     {read: []string{"@A_Channel"}},
		"the own chat":    {send: []string{"me"}, deliver: app.SavedMessages},
	} {
		g := policy.Grant{Name: name, Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeResearch, policy.ScopeDeliver},
			ReadChats: []string{"*"}, SendTo: []string{"*"}, ReadExcept: c.read, SendExcept: c.send}
		_, _, err := w.svc.Start(w.as(g), g, app.Request{Account: "U1", Question: "q", Sources: []string{"@a_channel"}, Terms: f.QueryTerms, Start: f.Start, End: f.EndExclusive,
			IdempotencyKey: name, DeliverTo: c.deliver})
		if (err == nil) != c.ok || !c.ok && !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The owner's card quotes the message at hand, but not where the agent can
// read the card and may not read the message.
func TestACardIsNoWayToReadAnException(t *testing.T) {
	for name, c := range map[string]struct {
		saved bool
		botID int64
		edit  func(g *policy.Grant)
		quote bool
	}{
		"Saved Messages, which it reads":    {saved: true},
		"the bot's chat, which it reads":    {botID: 9000},
		"a bot nobody can tell":             {},
		"the bot's chat, an exception too":  {botID: 9000, edit: func(g *policy.Grant) { g.ReadExcept = append(g.ReadExcept, "user:9000") }, quote: true},
		"the message is no exception":       {saved: true, edit: func(g *policy.Grant) { g.ReadExcept = []string{"user:501"} }, quote: true},
		"it reads nothing but another chat": {botID: 9000, edit: func(g *policy.Grant) { g.ReadChats = []string{"user:501"} }, quote: true},
	} {
		t.Run(name, func(t *testing.T) {
			w, f, _, msg := gateWorld(t)
			w.svc.ApprovalsInSaved = c.saved
			w.svc.BotID = func(engine.Account) int64 { return c.botID }
			g := writing("U1", "user:502")
			g.ReadChats, g.ReadExcept, g.Approve = []string{"*"}, []string{"user:502"}, []string{"react"}
			if c.edit != nil {
				c.edit(&g)
			}
			res, err := w.svc.ChatReact(w.as(g), g, "U1", "user:502", msg, app.ReactRequest{Emoji: "👍"})
			if err != nil || res.State != app.PendingApproval {
				t.Fatalf("%+v %v", res, err)
			}
			card := f.lastText
			if c.saved {
				ms, err := w.eng.MessagesByID(ctx, u1, "user:500", []int{w.eng.LastSentID("user:500")})
				if err != nil || len(ms) != 1 {
					t.Fatalf("the card in Saved Messages: %v %v", ms, err)
				}
				card = ms[0].Text
			}
			if strings.Contains(card, `"mine"`) != c.quote || strings.Contains(card, "may not read user:502") == c.quote {
				t.Errorf("the card:\n%s", card)
			}
		})
	}
}

// paged finds one message a page, and gives the place of it as the cursor.
type paged struct {
	*fake.Engine
	from *string
}

func (p paged) SearchAll(_ context.Context, _ engine.Account, q engine.GlobalQuery) (engine.GlobalPage, error) {
	*p.from = q.Cursor
	return engine.GlobalPage{Next: "123/user:501/77", Messages: []engine.FoundMessage{{Chat: "user:501"}}}, nil
}

func TestTheCursorOfASearchTellsNothing(t *testing.T) {
	w := searchWorld(t)
	from := ""
	w.svc.Chats = paged{w.eng, &from}
	g := everyone("user:501")
	page, err := w.svc.SearchAll(ctx, g, "U1", app.GlobalSearch{Text: "x", Limit: 1})
	if err != nil || len(page.Messages) != 0 || page.Next == "" || strings.Contains(page.Next, "501") || len(page.Next) > 200 {
		t.Fatalf("%+v %v", page, err)
	}
	if _, err := w.svc.SearchAll(ctx, g, "U1", app.GlobalSearch{Text: "x", Cursor: page.Next}); err != nil || from != "123/user:501/77" {
		t.Errorf("the next page went on from %q: %v", from, err)
	}
	var input *app.InputError
	if _, err := w.svc.SearchAll(ctx, g, "U1", app.GlobalSearch{Text: "x", Cursor: "123/user:501/77"}); !errors.As(err, &input) {
		t.Errorf("a cursor made up: %v", err)
	}
}

// A name that Telegram does not answer for stops standing for its old chat.
func TestAnExceptionByNameDoesNotOutliveItsAnswer(t *testing.T) {
	w := sendWorld(t)
	now := time.Now()
	w.svc.NamesClockForTest(func() time.Time { return now })
	g := everyone("@Alice")
	reads := func() error {
		w.eng.FailOnce("resolve_name", engine.FloodWait{Wait: time.Hour})
		w.svc.ResolveLists(ctx, g, "U1")
		_, err := w.svc.ChatRead(ctx, g, "U1", "user:502", app.HistoryQuery{})
		return err
	}
	w.svc.ResolveLists(ctx, g, "U1")
	for range 3 {
		now = now.Add(time.Hour)
		if err := reads(); err != nil {
			t.Fatalf("within the day: %v", err)
		}
	}
	now = now.Add(22 * time.Hour)
	if err := reads(); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("after a day without an answer: %v", err)
	}
}

// A folder of the owner's can hold Telegram's own chat, and an agent may be the
// one that sorts chats into folders. That does not open the login codes.
func TestAFolderDoesNotOpenLoginCodes(t *testing.T) {
	w := sendWorld(t)
	w.eng.FolderList = []engine.Folder{{ID: 2, Title: "Work", Include: []string{"user:501", policy.LoginCodes}}}
	g := everyone()
	g.ReadChats = []string{"folder:Work"}
	w.svc.ResolveLists(ctx, g, "U1")
	if _, err := w.svc.ChatRead(ctx, g, "U1", "user:501", app.HistoryQuery{}); err != nil {
		t.Errorf("a chat of the folder: %v", err)
	}
	if _, err := w.svc.ChatRead(ctx, g, "U1", policy.LoginCodes, app.HistoryQuery{}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("the login codes: %v", err)
	}
}
