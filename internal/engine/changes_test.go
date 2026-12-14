package engine_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

func all(string) bool { return true }

func msg(chat string, id int) engine.Change {
	return engine.Change{Kind: engine.ChangeNew, Chat: chat, Message: &engine.ChatMessage{ID: id, Text: "m"}}
}

func TestTheChangeLogPagesFromACursor(t *testing.T) {
	l := engine.NewChangeLog(10)
	start, _ := l.Page("", all, 0)
	if len(start.Changes) != 0 || start.Cursor == "" {
		t.Fatalf("no cursor starts from now: %+v", start)
	}
	l.Add(msg("user:1", 5), msg("chat:2", 6), engine.Change{Kind: engine.ChangeDelete, IDs: []int{5}})
	p, err := l.Page(start.Cursor, func(c string) bool { return c == "user:1" }, 0)
	if err != nil || len(p.Changes) != 2 || p.Changes[1].Kind != engine.ChangeDelete || p.Changes[1].Chat != "user:1" {
		t.Fatalf("a deletion takes the chat its message was seen in: %+v %v", p.Changes, err)
	}
	if next, _ := l.Page(p.Cursor, all, 0); len(next.Changes) != 0 || next.Reset != "" {
		t.Errorf("after the cursor: %+v", next)
	}
	// A limit cuts the page; the next one carries on.
	first, _ := l.Page(start.Cursor, all, 2)
	rest, _ := l.Page(first.Cursor, all, 2)
	if len(first.Changes) != 2 || !first.More || len(rest.Changes) != 1 || rest.More {
		t.Errorf("pages: %+v / %+v", first, rest)
	}
}

func TestACursorThatNoLongerJoinsUpSaysReset(t *testing.T) {
	l := engine.NewChangeLog(3)
	start, _ := l.Page("", all, 0)
	for i := range 5 {
		l.Add(msg("user:1", i+1))
	}
	if p, _ := l.Page(start.Cursor, all, 0); p.Reset != "overrun" || len(p.Changes) != 0 {
		t.Errorf("an overrun cursor: %+v", p)
	}
	other := engine.NewChangeLog(3)
	if p, _ := other.Page(start.Cursor, all, 0); p.Reset != "restarted" {
		t.Errorf("another run's cursor: %+v", p)
	}
	if _, err := l.Page("nonsense", all, 0); err == nil {
		t.Error("a made-up cursor accepted")
	}
	// A gap anywhere is shown to every reader; a deletion of an unknown
	// chat only to one that reads every chat.
	now, _ := l.Page("", all, 0)
	l.Add(engine.Change{Kind: engine.ChangeGap, Reason: "too_long"}, engine.Change{Kind: engine.ChangeDelete, IDs: []int{99}})
	p, _ := l.Page(now.Cursor, func(c string) bool { return c == "user:1" }, 0)
	if len(p.Changes) != 1 || p.Changes[0].Kind != engine.ChangeGap {
		t.Errorf("a reader of one chat: %+v", p.Changes)
	}
}

func TestWaitingWakesOnAChangeInAKeptChat(t *testing.T) {
	l := engine.NewChangeLog(10)
	start, _ := l.Page("", all, 0)
	go func() {
		time.Sleep(50 * time.Millisecond)
		l.Add(msg("user:9", 1))
		time.Sleep(50 * time.Millisecond)
		l.Add(msg("user:1", 2))
	}()
	began := time.Now()
	p, err := l.Wait(context.Background(), start.Cursor, func(c string) bool { return c == "user:1" }, 5*time.Second, 0)
	if err != nil || len(p.Changes) != 1 || p.Changes[0].Message.ID != 2 || time.Since(began) > 2*time.Second {
		t.Fatalf("wait: %+v %v", p, err)
	}
	if !strings.Contains(p.Cursor, "-2") {
		t.Errorf("cursor %q", p.Cursor)
	}
	if p, _ := l.Wait(context.Background(), p.Cursor, all, 30*time.Millisecond, 0); len(p.Changes) != 0 || p.Reset != "" {
		t.Errorf("a quiet wait: %+v", p)
	}
}

func TestMessageStaysMappedWhileAnyChangeOfItIsLogged(t *testing.T) {
	l := engine.NewChangeLog(2)
	msg := &engine.ChatMessage{ID: 7}
	l.Add(engine.Change{Kind: engine.ChangeNew, Chat: "user:1", Message: msg})
	l.Add(engine.Change{Kind: engine.ChangeEdit, Chat: "user:1", Message: msg})
	l.Add(engine.Change{Kind: engine.ChangeNew, Chat: "user:2", Message: &engine.ChatMessage{ID: 8}}) // pushes out the first
	cur, _ := l.Page("", all, 0)
	l.Add(engine.Change{Kind: engine.ChangeDelete, IDs: []int{7}})
	p, err := l.Page(cur.Cursor, all, 0)
	if err != nil || len(p.Changes) != 1 || p.Changes[0].Chat != "user:1" {
		t.Fatalf("deletion not placed: %+v %v", p, err)
	}
}
