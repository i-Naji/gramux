package app_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

func TestScheduledMessagesAreReadAndDeletedUnderTheirOwnScopes(t *testing.T) {
	w := extrasWorld(t)
	list := func(g policy.Grant) error { _, err := w.svc.ScheduledList(ctx, g, "U1", "user:502"); return err }
	change := func(g policy.Grant, do string) error {
		_, err := w.svc.ScheduledChange(ctx, g, "U1", "user:502", app.ScheduledRequest{MessageIDs: []int{3}, Do: do})
		return err
	}
	sends := policy.Grant{Name: "s", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeSend}, SendTo: []string{"user:502"}}
	reads := policy.Grant{Name: "r", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeRead}, ReadChats: []string{"user:502"}}
	elsewhere := policy.Grant{Name: "e", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeSend, policy.ScopeRead, policy.ScopeDelete},
		SendTo: []string{"user:501"}, ReadChats: []string{"user:501"}}
	deletes := sends
	deletes.Scopes = []string{policy.ScopeSend, policy.ScopeDelete}
	for name, c := range map[string]struct {
		err  error
		goes bool
	}{
		"listing with send alone":          {list(sends), false},
		"listing with read":                {list(reads), true},
		"listing with read of other chats": {list(elsewhere), false},
		"deleting with send alone":         {change(sends, "delete"), false},
		"deleting with read alone":         {change(reads, "delete"), false},
		"deleting with delete":             {change(deletes, "delete"), true},
		"deleting in another chat":         {change(elsewhere, "delete"), false},
		"sending now with send":            {change(sends, "send_now"), true},
	} {
		if c.goes && c.err != nil || !c.goes && !errors.Is(c.err, policy.ErrForbidden) {
			t.Errorf("%s: %v", name, c.err)
		}
	}
}

// The comments under a post are messages of the channel's discussion group,
// which the access may not read.
func TestCommentsNeedTheirGroupOnTheReadList(t *testing.T) {
	w := extrasWorld(t)
	read := func(chats ...string) (app.ThreadView, error) {
		g := scholar
		g.ReadChats = chats
		return w.svc.ThreadRead(ctx, g, "U1", "user:501", 11, app.HistoryQuery{})
	}
	view, err := read("user:501")
	if p := app.Explain(err); p.Code != "forbidden" || !strings.Contains(p.Message, "channel:790") {
		t.Errorf("without the group: %+v", p)
	}
	if len(view.Messages) != 0 || view.Count != 0 {
		t.Errorf("it got %+v", view)
	}
	for _, chats := range [][]string{{"user:501", "channel:790"}, {"*"}} {
		if view, err := read(chats...); err != nil || view.Chat != "channel:790" || len(view.Messages) != 2 {
			t.Errorf("with %v: %+v %v", chats, view, err)
		}
	}
}

func TestAnInlineQueryReachesThoseWhoMayReadThePersonWhoTypedIt(t *testing.T) {
	w, f := botWriterWorld(t)
	bot := engine.Account{Tenant: "T1", User: "U1"}
	for _, e := range []botstore.Event{{Kind: "inline_query", FromID: "user:42", Data: "weather", QueryID: "77"},
		{Kind: "inline_query", FromID: "user:43", Data: "a secret", QueryID: "78"}} {
		if err := w.svc.BotStore.KeepEvent(ctx, bot, e); err != nil {
			t.Fatal(err)
		}
	}
	answer := func(g policy.Grant, id string) error {
		_, err := w.svc.InlineAnswer(ctx, g, "U1", id, []engine.InlineArticle{{Title: "Sunny", Text: id}}, 0)
		return err
	}
	everyone := botAgent
	everyone.ReadChats = []string{"*"}
	for name, c := range map[string]struct {
		g     policy.Grant
		sees  []string
		hides []string
	}{"one of them": {botAgent, []string{"77"}, []string{"78", "79"}}, "all": {everyone, []string{"77", "78"}, []string{"79"}}} {
		v, err := w.svc.BotEvents(ctx, c.g, "U1", 0, 0)
		if err != nil || len(v.Events) != len(c.sees) || v.Next != 2 {
			t.Errorf("%s: %+v %v", name, v, err)
		}
		for _, id := range c.sees {
			if err := answer(c.g, id); err != nil || f.lastText != id {
				t.Errorf("%s answers %s: %v", name, id, err)
			}
		}
		for _, id := range c.hides {
			f.lastText = ""
			if err := answer(c.g, id); app.Code(err) != "not_found" || f.lastText != "" {
				t.Errorf("%s answers %s, which it was not shown: %v", name, id, err)
			}
		}
	}
	// One that cannot read was shown nothing.
	if err := answer(without(everyone, policy.ScopeRead), "77"); app.Code(err) != "not_found" {
		t.Errorf("without the read scope: %v", err)
	}
}
