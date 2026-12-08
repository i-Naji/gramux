package gotd

import (
	"testing"

	"github.com/gotd/td/tg"
)

// A wait that ends leaves nothing behind, and an update wakes only the
// waits on its chat.
func TestAFinishedWaitIsForgotten(t *testing.T) {
	c := &Client{}
	alice, stopAlice := c.watch("user:501")
	bob, stopBob := c.watch("user:502")
	c.announce([]tg.UpdateClass{&tg.UpdateNewMessage{Message: &tg.Message{PeerID: &tg.PeerUser{UserID: 501}}}}, index(nil, nil))
	select {
	case <-alice:
	default:
		t.Error("Alice's wait was not woken")
	}
	select {
	case <-bob:
		t.Error("Bob's wait was woken by Alice's message")
	default:
	}
	stopAlice()
	stopBob()
	if len(c.news) != 0 {
		t.Errorf("waits left behind: %v", c.news)
	}
}
