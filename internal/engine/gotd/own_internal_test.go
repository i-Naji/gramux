package gotd

import (
	"context"
	"testing"
	"time"
)

// A loop that catches up takes nothing for minutes. The requests whose answers
// it should have do not wait for that, and it gets them in their order.
func TestARequestDoesNotWaitForABusyLoop(t *testing.T) {
	c := &Client{}
	c.loop.Store(&Updates{})
	free, got := make(chan struct{}), make(chan int, 3)
	began := time.Now()
	for i := range 3 {
		c.tell(t.Context(), "a test", func(ctx context.Context, _ *Updates) error {
			select {
			case <-free:
				got <- i
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}
	if d := time.Since(began); d > time.Second {
		t.Errorf("three requests waited %s", d)
	}
	close(free)
	for want := range 3 {
		if i := <-got; i != want {
			t.Errorf("number %d came in place of %d", i, want)
		}
	}
}
