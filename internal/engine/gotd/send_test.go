package gotd_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
)

func TestAMessageIsSentToAChatOfTheListOnce(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	id, err := l.Engine.SendTo(ctx, t1, "user:502", 77, "see you at six", engine.SendOptions{})
	if err != nil || id == 0 {
		t.Fatalf("send: %d %v", id, err)
	}
	if !srv.SentUnder(77) {
		t.Error("the send did not go out under the identifier the caller stored")
	}
	if got := srv.LastText(502); got != "see you at six" {
		t.Errorf("Bob's chat ends with %q", got)
	}
	// The same identifier again is refused by Telegram as a duplicate.
	if _, err := l.Engine.SendTo(ctx, t1, "user:502", 77, "see you at six", engine.SendOptions{}); !errors.Is(err, engine.ErrDuplicateSend) {
		t.Errorf("the same identifier again: %v", err)
	}
	if n := srv.Sent(502); n != 1 {
		t.Errorf("Bob got %d messages, want 1", n)
	}
	if _, err := l.Engine.SendTo(ctx, t1, "chat:601", 78, "hello family", engine.SendOptions{}); err != nil || srv.LastText(601) != "hello family" {
		t.Errorf("a group: %v", err)
	}
	for _, id := range []string{"user:999", "chat:999"} {
		if _, err := l.Engine.SendTo(ctx, t1, id, 79, "who are you", engine.SendOptions{}); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("%s, not in the list: %v", id, err)
		}
	}
}

func TestAReplyNamesTheMessageItAnswers(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	asked := srv.Say(502, "dinner?")
	id, err := l.Engine.SendTo(ctx, t1, "user:502", 81, "yes", engine.SendOptions{ReplyTo: asked})
	if err != nil {
		t.Fatal(err)
	}
	if got := srv.ReplyOf(id); got != asked {
		t.Errorf("the reply answers message %d, want %d", got, asked)
	}
}

func TestASendCarriesTheChannelItGoesOutAs(t *testing.T) {
	l, srv := listedLane(t)
	var as tg.InputPeerClass
	script.Answer(srv, func(req *tg.MessagesSendMessageRequest) (*tg.UpdateShortSentMessage, error) {
		as, _ = req.GetSendAs()
		return &tg.UpdateShortSentMessage{Out: true, ID: 1, Pts: 1, PtsCount: 1, Date: 1}, nil
	})
	if _, err := l.Engine.SendTo(ctx, t1, "chat:601", 90, "news", engine.SendOptions{SendAs: "channel:701"}); err != nil {
		t.Fatal(err)
	}
	if ch, ok := as.(*tg.InputPeerChannel); !ok || ch.ChannelID != 701 || ch.AccessHash == 0 {
		t.Errorf("the request names %v as its sender", as)
	}
}
