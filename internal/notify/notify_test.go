package notify_test

import (
	"context"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/notify"
)

func TestAChangeBetweenLookingAndWaitingIsNotMissed(t *testing.T) {
	var h notify.Hub
	seen, stop := h.Subscribe("k")
	defer stop()
	h.Notify("k") // lands after the subscription, before the wait
	start := time.Now()
	if n, _ := h.Wait(context.Background(), "k", seen, time.Second); n == seen || time.Since(start) > 50*time.Millisecond {
		t.Fatalf("missed it: n=%d after %v", n, time.Since(start))
	}
}

func TestAWaitEndsAtItsTimeAndOnItsContext(t *testing.T) {
	var h notify.Hub
	seen, stop := h.Subscribe("k")
	defer stop()
	if n, err := h.Wait(context.Background(), "k", seen, 20*time.Millisecond); err != nil || n != seen {
		t.Fatalf("n=%d err=%v", n, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.Wait(ctx, "k", seen, time.Second); err == nil {
		t.Fatal("a cancelled context did not end the wait")
	}
}

func TestOnlyTheKeyThatChangedWakes(t *testing.T) {
	var h notify.Hub
	a, stopA := h.Subscribe("a")
	defer stopA()
	h.Notify("b")
	if n, _ := h.Wait(context.Background(), "a", a, 20*time.Millisecond); n != a {
		t.Fatal("another key woke it")
	}
}

func TestAllWaitersOfAKeyWake(t *testing.T) {
	var h notify.Hub
	done := make(chan uint64, 3)
	for range 3 {
		seen, stop := h.Subscribe("k")
		defer stop()
		go func() { n, _ := h.Wait(context.Background(), "k", seen, time.Second); done <- n }()
	}
	time.Sleep(10 * time.Millisecond)
	h.Notify("k")
	for range 3 {
		select {
		case n := <-done:
			if n == 0 {
				t.Fatal("not woken")
			}
		case <-time.After(100 * time.Millisecond):
			t.Fatal("a waiter stayed asleep")
		}
	}
}
