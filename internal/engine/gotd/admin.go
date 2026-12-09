package gotd

import (
	"context"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
)

var (
	_ engine.Copier = (*Engine)(nil)
)

// Copy implements engine.Copier: a forward that drops the author.
func (e *Engine) Copy(ctx context.Context, a engine.Account, fromChat string, ids []int, toChat string, firstID int64) ([]int, error) {
	c, from, err := e.target(ctx, a, fromChat)
	if err != nil {
		return nil, err
	}
	_, to, err := e.target(ctx, a, toChat)
	if err != nil {
		return nil, err
	}
	randoms := make([]int64, len(ids))
	for i := range ids {
		randoms[i] = firstID + int64(i)
	}
	res, err := c.API.MessagesForwardMessages(ctx, &tg.MessagesForwardMessagesRequest{FromPeer: from, ID: ids, RandomID: randoms, ToPeer: to, DropAuthor: true})
	if err != nil {
		return nil, sendErr(err)
	}
	return forwarded(res, randoms), nil
}
