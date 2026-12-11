package gotd_test

import (
	"testing"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
)

func TestUpdatesBecomeChanges(t *testing.T) {
	c := &gotd.Client{Changes: engine.NewChangeLog(10)}
	start, _ := c.Changes.Page("", func(string) bool { return true }, 0)
	alice := &tg.User{ID: 501, AccessHash: 1, FirstName: "Alice"}
	gotd.RecordForTest(c, &tg.Updates{Users: []tg.UserClass{alice}, Updates: []tg.UpdateClass{
		&tg.UpdateNewMessage{Message: &tg.Message{ID: 40, PeerID: &tg.PeerUser{UserID: 501}, FromID: &tg.PeerUser{UserID: 501}, Message: "hello"}},
		&tg.UpdateEditMessage{Message: &tg.Message{ID: 40, PeerID: &tg.PeerUser{UserID: 501}, Message: "hello!"}},
		&tg.UpdateDeleteMessages{Messages: []int{40}},
		&tg.UpdateDeleteChannelMessages{ChannelID: 7, Messages: []int{3, 4}},
		&tg.UpdateUserTyping{UserID: 501},
	}})
	p, _ := c.Changes.Page(start.Cursor, func(string) bool { return true }, 0)
	want := []string{"new user:501 Alice", "edit user:501 Alice", "delete user:501 ", "delete channel:7 "}
	if len(p.Changes) != len(want) {
		t.Fatalf("changes: %+v", p.Changes)
	}
	for i, ch := range p.Changes {
		if got := ch.Kind + " " + ch.Chat + " " + ch.ChatTitle; got != want[i] {
			t.Errorf("change %d: %q, want %q", i, got, want[i])
		}
	}
	if p.Changes[0].Message.Text != "hello" || p.Changes[0].Message.From != "Alice" || len(p.Changes[3].IDs) != 2 {
		t.Errorf("content: %+v %+v", p.Changes[0].Message, p.Changes[3])
	}
}
