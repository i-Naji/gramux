package gotd

import (
	"context"
	"fmt"

	"github.com/i-Naji/gramux/internal/engine"
)

// SelfChat implements engine.Self: the account's own user, whose chat is
// its Saved Messages. It connects the account when it is not connected.
func (e *Engine) SelfChat(ctx context.Context, a engine.Account) (string, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return "", err
	}
	if c.UserID <= 0 {
		return "", fmt.Errorf("%w: the account's own user is not known yet", engine.ErrNotAuthorized)
	}
	return fmt.Sprintf("user:%d", c.UserID), nil
}
