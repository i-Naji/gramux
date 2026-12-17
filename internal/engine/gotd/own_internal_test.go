package gotd

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/gotd/td/tg"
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

func TestADeletionOnlyFiltersMessagesInItsIDSpace(t *testing.T) {
	var gone recentDeletions
	gone.add(messageKey{channel: 701, id: 12})
	channel := func(id int64) *tg.Message {
		return &tg.Message{ID: 12, PeerID: &tg.PeerChannel{ChannelID: id}}
	}
	list := []tg.UpdateClass{
		&tg.UpdateNewMessage{Message: &tg.Message{ID: 12, PeerID: &tg.PeerUser{UserID: 501}}},
		&tg.UpdateNewChannelMessage{Message: channel(701)},
		&tg.UpdateEditChannelMessage{Message: channel(701)},
		&tg.UpdateNewChannelMessage{Message: channel(702)},
	}
	original := slices.Clone(list)
	if got := gone.filter(list); !slices.Equal(got, []tg.UpdateClass{original[0], original[3]}) {
		t.Errorf("kept %v", got)
	}
	if !slices.Equal(original, list) {
		t.Error("changed the update manager's batch")
	}
}
