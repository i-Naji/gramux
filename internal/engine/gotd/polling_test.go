package gotd

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/recovery"
)

func TestSharedWaitCancellation(t *testing.T) {
	c := new(Client)
	key := pollKey{"user:501", 7}
	started := make(chan struct{}, 10)
	release := make(chan struct{})
	var calls atomic.Int32
	read := func(ctx context.Context) ([]engine.ChatMessage, error) {
		calls.Add(1)
		started <- struct{}{}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return []engine.ChatMessage{{ID: 8}}, nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	first, leave := context.WithCancel(ctx)
	defer leave()
	results := make(chan error, 10)
	run := func(ctx context.Context) { _, _, err := c.poll(ctx, key, time.Second, read); results <- err }
	go run(first)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for range 9 {
		go run(ctx)
	}
	for {
		c.pollMu.Lock()
		p := c.polls[key]
		ready := p != nil && p.users == 10
		c.pollMu.Unlock()
		if ready {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Millisecond)
	}
	leave()
	if err := <-results; err != context.Canceled {
		t.Fatal(err)
	}
	close(release)
	for range 9 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 || len(c.polls) != 0 {
		t.Fatal("poll was duplicated or retained")
	}
}

func TestFiftySecondIdleRPCBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := new(Client)
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
		defer cancel()
		var calls atomic.Int32
		_, _, err := c.poll(ctx, pollKey{"user:501", 7}, time.Second, func(context.Context) ([]engine.ChatMessage, error) {
			calls.Add(1)
			return nil, nil
		})
		synctest.Wait()
		if err != context.DeadlineExceeded || calls.Load() != 12 {
			t.Fatalf("50 second poll made %d reads, err %v", calls.Load(), err)
		}
	})
}

func TestAPanicInASharedPollReachesEveryWait(t *testing.T) {
	c := new(Client)
	_, _, err := c.poll(t.Context(), pollKey{"user:501", 7}, time.Second, func(context.Context) ([]engine.ChatMessage, error) { panic("odd message") })
	if !errors.Is(err, recovery.ErrPanic) || len(c.polls) != 0 {
		t.Errorf("poll: %v, %d left", err, len(c.polls))
	}
}
