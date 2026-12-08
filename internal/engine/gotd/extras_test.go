package gotd_test

import (
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine/gotd"
)

func TestAWaitOnAllChatsKeepsToTheChatsItMayRead(t *testing.T) {
	l, srv := listedLane(t)
	run, err := l.Start(ctx, t1, gotd.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Stop()
	keep := func(id string) bool { return id == "user:501" || id == "channel:701" }
	go func() {
		time.Sleep(100 * time.Millisecond)
		srv.PersonWrites(502, "not for this wait")
		srv.OwnWrites(501, "the account's own, from another device")
		time.Sleep(100 * time.Millisecond)
		srv.PersonWrites(501, "for this wait")
	}()
	began := time.Now()
	found, err := l.Engine.WaitAny(ctx, t1, keep, 5*time.Second)
	if err != nil || len(found) != 1 || found[0].Chat != "user:501" || found[0].Text != "for this wait" || found[0].ChatTitle != "Alice" || found[0].From != "Alice" {
		t.Fatalf("wait: %+v %v", found, err)
	}
	if time.Since(began) > 2*time.Second {
		t.Errorf("the wait took %s", time.Since(began))
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		srv.GroupWrites(701, "in the group")
	}()
	if found, err := l.Engine.WaitAny(ctx, t1, keep, 5*time.Second); err != nil || len(found) != 1 || found[0].Chat != "channel:701" {
		t.Errorf("a supergroup's message: %+v %v", found, err)
	}
	began = time.Now()
	if found, err := l.Engine.WaitAny(ctx, t1, keep, 200*time.Millisecond); err != nil || len(found) != 0 || time.Since(began) < 200*time.Millisecond {
		t.Errorf("a quiet wait: %+v %v after %s", found, err, time.Since(began))
	}
}
