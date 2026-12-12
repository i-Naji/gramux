package gotd

import (
	"context"
	"sync"

	"github.com/gotd/td/session"
)

// heldSession is the session storage of one connection. What the connection
// stores stays in memory until the account is known to be the right Telegram
// user; from then on it goes to the account's own storage. So a login as
// someone else leaves the stored session as it was.
type heldSession struct {
	own session.Storage

	mu     sync.Mutex
	kept   bool
	stored bool
	data   []byte
}

var _ session.Storage = (*heldSession)(nil)

func (h *heldSession) LoadSession(ctx context.Context) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.kept && h.stored {
		return append([]byte(nil), h.data...), nil
	}
	return h.own.LoadSession(ctx)
}

func (h *heldSession) StoreSession(ctx context.Context, data []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.kept {
		return h.own.StoreSession(ctx, data)
	}
	h.stored, h.data = true, append([]byte(nil), data...)
	return nil
}

// keep stores what was held back, and all that follows.
func (h *heldSession) keep(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.kept && h.stored {
		if err := h.own.StoreSession(ctx, h.data); err != nil {
			return err
		}
	}
	h.kept, h.data = true, nil
	return nil
}
