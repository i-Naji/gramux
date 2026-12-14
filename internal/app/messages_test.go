package app_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
)

func TestAReplyNamesTheMessageItAnswers(t *testing.T) {
	w := sendWorld(t)
	res, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "yes", ReplyTo: 20, IdempotencyKey: "r"})
	if err != nil || res.State != app.ActionDone || w.eng.LastReply != 20 {
		t.Fatalf("reply: %+v %v, engine reply_to %d", res, err, w.eng.LastReply)
	}
	var input *app.InputError
	if _, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "yes", ReplyTo: -1}); !errors.As(err, &input) || input.Field != "reply_to" {
		t.Errorf("a negative reply_to: %v", err)
	}
}

func TestTheAccountsOwnMessageIsEditedInAListedChat(t *testing.T) {
	w := sendWorld(t)
	w.svc.Chats = w.eng
	sent, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "at six", IdempotencyKey: "six"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := w.svc.ChatEdit(ctx, sender, "U1", "user:502", sent.MessageID, app.EditRequest{Text: "at seven"})
	if err != nil || res.Done != "edited" || res.MessageIDs[0] != sent.MessageID || w.eng.TextOf(sent.MessageID) != "at seven" {
		t.Fatalf("edit: %+v %v", res, err)
	}
	if _, err := w.svc.ChatEdit(ctx, sender, "U1", "user:502", 20, app.EditRequest{Text: "x"}); app.Code(err) != "rejected" {
		t.Errorf("Bob's message: %v", err)
	}
	noScope := sender
	noScope.Scopes = []string{policy.ScopeRead, policy.ScopeDelete}
	for name, c := range map[string]struct {
		g    policy.Grant
		chat string
	}{"no send scope": {noScope, "user:502"}, "a chat not on the send list": {sender, "user:501"}} {
		if _, err := w.svc.ChatEdit(ctx, c.g, "U1", c.chat, sent.MessageID, app.EditRequest{Text: "x"}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var input *app.InputError
	if _, err := w.svc.ChatEdit(ctx, sender, "U1", "user:502", sent.MessageID, app.EditRequest{Text: " "}); !errors.As(err, &input) || input.Field != "text" {
		t.Errorf("empty text: %v", err)
	}
	if _, err := w.svc.ChatEdit(ctx, sender, "U1", "user:502", 0, app.EditRequest{Text: "x"}); !errors.As(err, &input) || input.Field != "message_id" {
		t.Errorf("no message: %v", err)
	}
}

var deleter = policy.Grant{Name: "deleter", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeSend, policy.ScopeDelete}, SendTo: []string{"user:502"}}

func TestOnlyTheAccountsOwnMessagesAreDeletedInAListedChat(t *testing.T) {
	w := sendWorld(t)
	w.svc.Chats = w.eng
	log := logged(w)
	a, _ := w.svc.ChatSend(ctx, deleter, "U1", "user:502", app.ChatSendRequest{Text: "one", IdempotencyKey: "a"})
	b, _ := w.svc.ChatSend(ctx, deleter, "U1", "user:502", app.ChatSendRequest{Text: "two", IdempotencyKey: "b"})
	if _, err := w.svc.ChatDelete(ctx, deleter, "U1", "user:502", app.DeleteRequest{IDs: []int{a.MessageID, 20}}); app.Code(err) != "rejected" {
		t.Fatalf("with Bob's message: %v", err)
	}
	if w.eng.TextOf(a.MessageID) != "one" {
		t.Fatal("a message went when the deletion was refused")
	}
	res, err := w.svc.ChatDelete(ctx, deleter, "U1", "user:502", app.DeleteRequest{IDs: []int{a.MessageID, b.MessageID}})
	if err != nil || res.Done != "deleted" || len(res.MessageIDs) != 2 || w.eng.TextOf(a.MessageID) != "" || w.eng.TextOf(b.MessageID) != "" {
		t.Fatalf("delete: %+v %v", res, err)
	}
	if !strings.Contains(log.String(), "chat delete") {
		t.Errorf("the log:\n%s", log.String())
	}
	noScope := deleter
	noScope.Scopes = []string{policy.ScopeSend}
	for name, c := range map[string]struct {
		g    policy.Grant
		chat string
	}{"no delete scope": {noScope, "user:502"}, "a chat not on the send list": {deleter, "user:501"}} {
		if _, err := w.svc.ChatDelete(ctx, c.g, "U1", c.chat, app.DeleteRequest{IDs: []int{1}}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var input *app.InputError
	many := make([]int, app.MaxMessageIDs+1)
	for i := range many {
		many[i] = i + 1
	}
	for name, ids := range map[string][]int{"none": nil, "too many": many, "twice": {5, 5}, "zero": {0}} {
		if _, err := w.svc.ChatDelete(ctx, deleter, "U1", "user:502", app.DeleteRequest{IDs: ids}); !errors.As(err, &input) || input.Field != "message_ids" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

var forwarder = policy.Grant{Name: "forwarder", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeSend, policy.ScopeRead},
	ReadChats: []string{"user:501"}, SendTo: []string{"user:502"}}

func TestMessagesAreForwardedFromAReadChatToASendChatOnce(t *testing.T) {
	w := sendWorld(t)
	w.svc.Chats = w.eng
	in := app.ForwardRequest{From: "user:501", IDs: []int{10, 11}, IdempotencyKey: "fw"}
	res, err := w.svc.ChatForward(ctx, forwarder, "U1", "user:502", in)
	if err != nil || res.State != app.ActionDone || len(res.MessageIDs) != 2 || res.MessageIDs[0] == 0 {
		t.Fatalf("forward: %+v %v", res, err)
	}
	again, err := w.svc.ChatForward(ctx, forwarder, "U1", "user:502", in)
	if err != nil || !again.Repeated || len(again.MessageIDs) != 2 {
		t.Errorf("the same key again: %+v %v", again, err)
	}
	if n := w.eng.Calls["forward:user:502"]; n != 1 {
		t.Errorf("forwarded %d times", n)
	}
	for name, c := range map[string]struct {
		from, to string
	}{"from a chat off the read list": {"user:502", "user:502"}, "to a chat off the send list": {"user:501", "user:501"}} {
		if _, err := w.svc.ChatForward(ctx, forwarder, "U1", c.to, app.ForwardRequest{From: c.from, IDs: []int{10}}); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A lost answer is asked about again under the same identifiers.
	w.eng.LoseNextSendAnswer()
	lost, err := w.svc.ChatForward(ctx, forwarder, "U1", "user:502", app.ForwardRequest{From: "user:501", IDs: []int{9}, IdempotencyKey: "lost"})
	if err != nil || lost.State != app.ActionDone || w.eng.Calls["forward:user:502"] != 2 {
		t.Errorf("a lost answer: %+v %v, %d forwards", lost, err, w.eng.Calls["forward:user:502"])
	}
	var input *app.InputError
	if _, err := w.svc.ChatForward(ctx, forwarder, "U1", "user:502", app.ForwardRequest{From: "alice", IDs: []int{1}}); !errors.As(err, &input) || input.Field != "from" {
		t.Errorf("a from that is no chat id: %v", err)
	}
	if _, err := w.svc.ChatForward(ctx, forwarder, "U1", "user:502", app.ForwardRequest{From: "user:501"}); !errors.As(err, &input) || input.Field != "message_ids" {
		t.Errorf("no messages: %v", err)
	}
}

func TestAReactionIsSetInAListedChat(t *testing.T) {
	w := sendWorld(t)
	w.svc.Chats = w.eng
	res, err := w.svc.ChatReact(ctx, sender, "U1", "user:502", 20, app.ReactRequest{Emoji: "👍"})
	if err != nil || res.Done != "reacted" || res.Emoji != "👍" || w.eng.LastReaction != "user:502 20 👍" {
		t.Fatalf("react: %+v %v, engine %q", res, err, w.eng.LastReaction)
	}
	if res, err := w.svc.ChatReact(ctx, sender, "U1", "user:502", 20, app.ReactRequest{}); err != nil || res.Done != "unreacted" || w.eng.LastReaction != "user:502 20 " {
		t.Errorf("taking it away: %+v %v", res, err)
	}
	if _, err := w.svc.ChatReact(ctx, sender, "U1", "user:502", 20, app.ReactRequest{Emoji: "🦄"}); app.Code(err) != "rejected" {
		t.Errorf("a reaction Telegram refuses: %v", err)
	}
	if _, err := w.svc.ChatReact(ctx, sender, "U1", "user:501", 11, app.ReactRequest{Emoji: "👍"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a chat off the send list: %v", err)
	}
	var input *app.InputError
	if _, err := w.svc.ChatReact(ctx, sender, "U1", "user:502", 20, app.ReactRequest{Emoji: strings.Repeat("👍", 20)}); !errors.As(err, &input) || input.Field != "emoji" {
		t.Errorf("a long emoji: %v", err)
	}
}
