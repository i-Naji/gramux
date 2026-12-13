package gotd_test

import (
	"errors"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
)

func listedLane(t *testing.T) (*script.Lane, *script.Server) {
	t.Helper()
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	return l, l.Servers[t1]
}

func TestTheAccountsOwnMessageIsEdited(t *testing.T) {
	l, srv := listedLane(t)
	mine, err := l.Engine.SendTo(ctx, t1, "user:502", 90, "see you at six", engine.SendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Engine.EditMessage(ctx, t1, "user:502", mine, "see you at seven"); err != nil {
		t.Fatal(err)
	}
	if got := srv.Text(mine); got != "see you at seven" {
		t.Errorf("the message reads %q", got)
	}
	// The same text again changes nothing and is no error.
	if err := l.Engine.EditMessage(ctx, t1, "user:502", mine, "see you at seven"); err != nil {
		t.Errorf("the same text again: %v", err)
	}
	theirs := srv.Say(502, "ok")
	if err := l.Engine.EditMessage(ctx, t1, "user:502", theirs, "not ok"); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("Bob's message: %v", err)
	}
	// Numbers are shared by the account's chats. One of another chat is not
	// taken for this one's, whatever Telegram would make of it.
	asked := srv.Calls()["edit_request"]
	if err := l.Engine.EditMessage(ctx, t1, "user:501", mine, "ok"); !errors.Is(err, engine.ErrNotFound) || srv.Calls()["edit_request"] != asked {
		t.Errorf("Bob's chat by the name of Alice's: %v, %d requests", err, srv.Calls()["edit_request"]-asked)
	}
	if err := l.Engine.EditMessage(ctx, t1, "chat:999", mine, "x"); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a chat off the list: %v", err)
	}
}

// Only the account's own messages are deleted, for everyone; a list with
// anyone else's message deletes nothing.
func TestOnlyTheAccountsOwnMessagesAreDeleted(t *testing.T) {
	l, srv := listedLane(t)
	a, _ := l.Engine.SendTo(ctx, t1, "user:502", 91, "one", engine.SendOptions{})
	b, _ := l.Engine.SendTo(ctx, t1, "user:502", 92, "two", engine.SendOptions{})
	theirs := srv.Say(502, "three")
	if err := l.Engine.DeleteMessages(ctx, t1, "user:502", []int{a, theirs}); !errors.Is(err, engine.ErrRejected) {
		t.Fatalf("with Bob's message among them: %v", err)
	}
	if n := srv.Calls()["delete"]; n != 0 {
		t.Fatalf("%d messages were deleted", n)
	}
	if err := l.Engine.DeleteMessages(ctx, t1, "user:502", []int{a, b}); err != nil {
		t.Fatal(err)
	}
	if srv.Text(a) != "" || srv.Text(b) != "" || srv.Text(theirs) != "three" {
		t.Errorf("after deleting: %q %q %q", srv.Text(a), srv.Text(b), srv.Text(theirs))
	}
	if !srv.Revoked() {
		t.Error("the messages were deleted for the account only, not for everyone")
	}
	// A message of another chat is not in this one.
	other, _ := l.Engine.SendTo(ctx, t1, "chat:601", 93, "family", engine.SendOptions{})
	if err := l.Engine.DeleteMessages(ctx, t1, "user:502", []int{other}); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a message of another chat: %v", err)
	}
	// A supergroup deletes through its own method.
	mine := srv.GroupSays(701, "mine", true)
	if err := l.Engine.DeleteMessages(ctx, t1, "channel:701", []int{mine}); err != nil || srv.Calls()["channel_delete"] != 1 {
		t.Errorf("the supergroup: %v, %d", err, srv.Calls()["channel_delete"])
	}
	theirsThere := srv.GroupSays(701, "theirs", false)
	if err := l.Engine.DeleteMessages(ctx, t1, "channel:701", []int{theirsThere}); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("someone else's message in the supergroup: %v", err)
	}
}

func TestMessagesAreForwardedOnce(t *testing.T) {
	l, srv := listedLane(t)
	srv.GiveHistory(501, 5)
	page, err := shown(l.Engine.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{Limit: 2}))
	if err != nil || len(page) != 2 {
		t.Fatal(page, err)
	}
	ids, err := l.Engine.Forward(ctx, t1, "user:501", []int{page[0].ID, page[1].ID}, "user:502", 500)
	if err != nil || len(ids) != 2 || ids[0] == 0 || ids[1] == 0 || ids[0] == ids[1] {
		t.Fatalf("forward: %v %v", ids, err)
	}
	if srv.Text(ids[0]) != page[0].Text || srv.Text(ids[1]) != page[1].Text {
		t.Errorf("forwarded %q %q", srv.Text(ids[0]), srv.Text(ids[1]))
	}
	if !srv.SentUnder(500) || !srv.SentUnder(501) {
		t.Error("the forwards did not go out under the identifiers the caller stored")
	}
	if _, err := l.Engine.Forward(ctx, t1, "user:501", []int{page[0].ID, page[1].ID}, "user:502", 500); !errors.Is(err, engine.ErrDuplicateSend) {
		t.Errorf("the same identifiers again: %v", err)
	}
	if n := srv.Calls()["forward:user:502"]; n != 2 {
		t.Errorf("Bob got %d forwards, want 2", n)
	}
	if _, err := l.Engine.Forward(ctx, t1, "user:501", []int{page[0].ID}, "chat:999", 600); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("to a chat off the list: %v", err)
	}
}

func TestAReactionIsSetAndTakenAway(t *testing.T) {
	l, srv := listedLane(t)
	theirs := srv.Say(502, "good news")
	if err := l.Engine.React(ctx, t1, "user:502", theirs, "👍"); err != nil {
		t.Fatal(err)
	}
	if got := srv.Reaction(theirs); got != "👍" {
		t.Errorf("the reaction is %q", got)
	}
	if err := l.Engine.React(ctx, t1, "user:502", theirs, ""); err != nil || srv.Reaction(theirs) != "" {
		t.Errorf("taking it away: %q %v", srv.Reaction(theirs), err)
	}
	if err := l.Engine.React(ctx, t1, "user:502", theirs, "🦄"); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("a reaction Telegram does not allow: %v", err)
	}
}

// In Saved Messages every message is the account's own, also a forward
// Telegram does not mark outgoing.
func TestEverythingInSavedMessagesCanBeDeleted(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv, self := l.Servers[t1], l.UserIDs[t1]
	saved := srv.SavedForward(self, "a forwarded post")
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	me := "user:" + strconv.FormatInt(self, 10)
	if err := l.Engine.DeleteMessages(ctx, t1, me, []int{saved}); err != nil {
		t.Fatalf("delete in Saved Messages: %v", err)
	}
	if srv.Text(saved) != "" {
		t.Error("the forward is still there")
	}
	// A reaction there needs Premium: Telegram's refusal, said as such.
	mine, err := l.Engine.SendTo(ctx, t1, me, 95, "a note", engine.SendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	err = l.Engine.React(ctx, t1, me, mine, "👍")
	var refusal *engine.Refusal
	if !errors.Is(err, engine.ErrDenied) || !errors.As(err, &refusal) || refusal.Reason != "PREMIUM_ACCOUNT_REQUIRED" {
		t.Errorf("a reaction in Saved Messages without Premium: %v", err)
	}
}

// Outside channels the number alone says which message it is. A request that
// names another chat than the message is in is refused before Telegram gets it.
func TestAMessageIsNotTakenFromAnotherChatThanTheOneNamed(t *testing.T) {
	l, srv := listedLane(t)
	secret, here := srv.Say(502, "for Bob's chat only"), srv.Say(501, "hello")
	before := srv.Calls()
	for name, do := range map[string]func(id int) error{
		"forward": func(id int) error {
			_, err := l.Engine.Forward(ctx, t1, "user:501", []int{id}, "chat:601", 500+int64(id))
			return err
		},
		"copy": func(id int) error {
			_, err := l.Engine.Copy(ctx, t1, "user:501", []int{id}, "chat:601", 600+int64(id))
			return err
		},
		"pin":   func(id int) error { return l.Engine.Pin(ctx, t1, "user:501", id, false) },
		"unpin": func(id int) error { return l.Engine.Pin(ctx, t1, "user:501", id, true) },
		"react": func(id int) error { return l.Engine.React(ctx, t1, "user:501", id, "👍") },
		"read":  func(id int) error { _, err := l.Engine.MessagesByID(ctx, t1, "user:501", []int{id}); return err },
	} {
		if err := do(secret); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("%s of a message in another chat: %v", name, err)
		}
		if err := do(9999); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("%s of one that is not there: %v", name, err)
		}
		if err := do(here); err != nil {
			t.Errorf("%s of one that is there: %v", name, err)
		}
	}
	if n := srv.Calls()["forward:chat:601"] - before["forward:chat:601"]; n != 2 || srv.Reaction(secret) != "" {
		t.Errorf("%d forwards went out, want 2; the other chat's message has %q", n, srv.Reaction(secret))
	}
	// Telegram itself takes any number the account has, whichever chat is named.
	// So the request must not go out at all.
	reached := 0
	script.Answer(srv, func(*tg.MessagesForwardMessagesRequest) (*tg.Updates, error) { reached++; return &tg.Updates{}, nil })
	script.Answer(srv, func(*tg.MessagesUpdatePinnedMessageRequest) (*tg.Updates, error) {
		reached++
		return &tg.Updates{}, nil
	})
	script.Answer(srv, func(*tg.MessagesSendReactionRequest) (*tg.Updates, error) { reached++; return &tg.Updates{}, nil })
	for name, do := range map[string]func() error{
		"forward": func() error {
			_, err := l.Engine.Forward(ctx, t1, "user:501", []int{secret}, "chat:601", 800)
			return err
		},
		"copy":  func() error { _, err := l.Engine.Copy(ctx, t1, "user:501", []int{secret}, "chat:601", 801); return err },
		"pin":   func() error { return l.Engine.Pin(ctx, t1, "user:501", secret, false) },
		"react": func() error { return l.Engine.React(ctx, t1, "user:501", secret, "👍") },
	} {
		if err := do(); !errors.Is(err, engine.ErrNotFound) || reached != 0 {
			t.Errorf("%s reached Telegram %d times: %v", name, reached, err)
		}
	}
	// Their words are not told under another chat's name, either.
	if texts, err := l.Engine.Translate(ctx, t1, "user:501", []int{here, secret}, "en"); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a translation: %q %v", texts, err)
	}
	if text, _, err := l.Engine.Transcribe(ctx, t1, "user:501", secret); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a transcript: %q %v", text, err)
	}
	// All of several, or none.
	if _, err := l.Engine.Forward(ctx, t1, "user:501", []int{here, secret}, "chat:601", 700); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("one of two: %v", err)
	}
	// When Telegram cannot be asked, nothing is done.
	srv.Fault(tg.MessagesGetMessagesRequestTypeID, tgerr.New(400, "SOMETHING"), 1)
	if err := l.Engine.Pin(ctx, t1, "user:501", here, false); !errors.Is(err, engine.ErrNotSent) {
		t.Errorf("unchecked: %v", err)
	}
}

// What a forward carries has one digest, and any change of it another.
func TestAMessageIsReadWithAllThatAForwardCarries(t *testing.T) {
	l, srv := listedLane(t)
	read := func(change func(m *tg.Message)) engine.ChatMessage {
		t.Helper()
		script.Answer(srv, func(*tg.MessagesGetMessagesRequest) (*tg.MessagesMessages, error) {
			m := &tg.Message{ID: 5, PeerID: &tg.PeerUser{UserID: 501}, Message: "👋 pay here", Date: 1, EditDate: 2, Views: 3,
				Entities:    []tg.MessageEntityClass{&tg.MessageEntityTextURL{Offset: 3, Length: 3, URL: "https://one.example/"}},
				Media:       &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 7, FileReference: []byte("a")}},
				ReplyMarkup: &tg.ReplyInlineMarkup{Rows: []tg.KeyboardInlineButtonRow{{Buttons: []tg.KeyboardInlineButton{{Text: "Go", Type: &tg.InlineButtonTypeURL{URL: "https://two.example/"}}}}}}}
			if change != nil {
				change(m)
			}
			return &tg.MessagesMessages{Messages: []tg.MessageClass{m}}, nil
		})
		ms, err := l.Engine.MessagesByID(ctx, t1, "user:501", []int{5})
		if err != nil || len(ms) != 1 {
			t.Fatal(ms, err)
		}
		return ms[0]
	}
	m := read(nil)
	if m.Digest == "" || len(m.Links) != 1 || m.Links[0] != (engine.TextLink{Text: "pay", URL: "https://one.example/"}) || m.Buttons[0][0].URL != "https://two.example/" || m.Media != "photo" || m.FromID != "user:501" {
		t.Errorf("%+v", m)
	}
	for name, change := range map[string]func(m *tg.Message){
		"text": func(m *tg.Message) { m.Message = "👋 pay there" },
		"link": func(m *tg.Message) {
			m.Entities = []tg.MessageEntityClass{&tg.MessageEntityTextURL{Offset: 3, Length: 3, URL: "https://evil.example/"}}
		},
		"photo":  func(m *tg.Message) { m.Media = &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 8}} },
		"button": func(m *tg.Message) { m.ReplyMarkup = nil },
		"edit":   func(m *tg.Message) { m.EditDate = 9 },
	} {
		if read(change).Digest == m.Digest {
			t.Errorf("another %s has the same digest", name)
		}
	}
	if read(func(m *tg.Message) {
		m.Views, m.Media = 99, &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 7, FileReference: []byte("b")}}
	}).Digest != m.Digest {
		t.Error("views and file references change the digest")
	}
}
