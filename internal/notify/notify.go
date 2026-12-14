// Package notify wakes the calls that wait for something to change in the
// database, so that they need not look again and again.
package notify

import (
	"context"
	"sync"
	"time"
)

// Fallback is how long a wait lasts at most without a wake: it covers a
// change that was made without a notification.
const Fallback = 10 * time.Second

// Hub keeps a counter for each key that someone waits on. The zero value is
// ready to use. A nil Hub notifies no one and waits out the time given.
type Hub struct {
	mu   sync.Mutex
	keys map[string]*key
}

type key struct {
	n       uint64
	waiters int
	wake    chan struct{} // closed at the next Notify
}

// Notify says that what key stands for changed. Call it after the change is
// committed. All waiters of the key wake.
func (h *Hub) Notify(k string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if e := h.keys[k]; e != nil {
		e.n++
		close(e.wake)
		e.wake = make(chan struct{})
	}
}

// Subscribe starts a wait on key and returns the counter as it is now. Look at
// what is waited for after Subscribe, then Wait with seen: a change between
// looking and waiting is not missed. stop ends the subscription; a key goes
// when its last subscriber does.
func (h *Hub) Subscribe(k string) (seen uint64, stop func()) {
	if h == nil {
		return 0, func() {}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.keys == nil {
		h.keys = map[string]*key{}
	}
	e := h.keys[k]
	if e == nil {
		e = &key{wake: make(chan struct{})}
		h.keys[k] = e
	}
	e.waiters++
	var once sync.Once
	return e.n, func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if e.waiters--; e.waiters == 0 && h.keys[k] == e {
				delete(h.keys, k)
			}
		})
	}
}

// Wait returns the counter once it passed seen, or seen when d is over, or
// the context's error. d is cut to Fallback.
func (h *Hub) Wait(ctx context.Context, k string, seen uint64, d time.Duration) (uint64, error) {
	d = min(d, Fallback)
	var wake chan struct{}
	if h != nil {
		h.mu.Lock()
		if e := h.keys[k]; e != nil {
			if e.n != seen {
				n := e.n
				h.mu.Unlock()
				return n, nil
			}
			wake = e.wake
		}
		h.mu.Unlock()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return seen, ctx.Err()
	case <-t.C:
		return seen, nil
	case <-wake: // nil, never ready, without a subscription
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if e := h.keys[k]; e != nil {
		return e.n, nil
	}
	return seen + 1, nil
}
