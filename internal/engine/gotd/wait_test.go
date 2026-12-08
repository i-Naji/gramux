package gotd_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
)

// A wait ends when the account's updates bring a message in the chat, not
// at the next look.
func TestAWaitEndsWithTheNewMessage(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	run, err := l.Start(ctx, t1, gotd.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Stop()
	before := srv.Calls()["dialog_history"]
	go func() {
		time.Sleep(100 * time.Millisecond)
		srv.PersonWrites(502, "not this chat")
		time.Sleep(100 * time.Millisecond)
		srv.PersonWrites(501, "are you there?")
	}()
	began := time.Now()
	ms, newest, err := l.Engine.WaitMessages(ctx, t1, "user:501", 0, 5*time.Second)
	if err != nil || len(ms) != 1 || ms[0].Text != "are you there?" || ms[0].From != "Alice" || newest != ms[0].ID {
		t.Fatalf("wait: %+v %d %v", ms, newest, err)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the wait took %s: it did not end with the update", took)
	}
	// One look to find where the chat was, one when another chat's message
	// arrived (as gotd may batch), one when Alice's did: no polling.
	if n := srv.Calls()["dialog_history"] - before; n > 3 {
		t.Errorf("the chat was read %d times during the wait", n)
	}

	// Nothing new: the wait ends empty when its time is up.
	began = time.Now()
	ms, again, err := l.Engine.WaitMessages(ctx, t1, "user:501", newest, 200*time.Millisecond)
	if err != nil || len(ms) != 0 || again != newest {
		t.Errorf("an empty wait: %+v %d %v", ms, again, err)
	}
	if took := time.Since(began); took < 200*time.Millisecond {
		t.Errorf("an empty wait ended after %s", took)
	}

	// A message that came before the wait began is returned at once.
	srv.Say(501, "already here")
	last := srv.Say(501, "and this")
	began = time.Now()
	ms, newest, err = l.Engine.WaitMessages(ctx, t1, "user:501", newest, 5*time.Second)
	if err != nil || len(ms) != 2 || ms[0].Text != "already here" || time.Since(began) > time.Second {
		t.Errorf("messages that were already there: %+v %v after %s", ms, err, time.Since(began))
	}
	if newest != last {
		t.Errorf("newest %d, the last message is %d", newest, last)
	}
	if _, _, err := l.Engine.WaitMessages(ctx, t1, "chat:999", 0, time.Millisecond); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a chat off the list: %v", err)
	}
}

// Without updates a wait still looks at the chat now and then.
func TestAWaitLooksAgainWhenNoUpdateComes(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	l.Engine.WaitLook = 50 * time.Millisecond
	go func() {
		time.Sleep(150 * time.Millisecond)
		srv.Say(501, "no update for this one")
	}()
	ms, _, err := l.Engine.WaitMessages(ctx, t1, "user:501", 0, 3*time.Second)
	if err != nil || len(ms) != 1 || ms[0].Text != "no update for this one" {
		t.Fatalf("wait: %+v %v", ms, err)
	}
}
