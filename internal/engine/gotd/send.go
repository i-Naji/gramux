package gotd

import (
	"context"
	"errors"
	"fmt"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
)

var _ engine.ChatSender = (*Engine)(nil)

// SendTo implements engine.ChatSender.
func (e *Engine) SendTo(ctx context.Context, a engine.Account, chatID string, id int64, text string, o engine.SendOptions) (int, error) {
	c, in, err := e.sendTarget(ctx, a, chatID)
	if err != nil {
		return 0, err
	}
	req := &tg.MessagesSendMessageRequest{Peer: in, Message: text, RandomID: id}
	schedule(req, o)
	if len(o.Entities) > 0 {
		req.SetEntities(entitiesOf(o.Entities))
	}
	res, err := c.API.MessagesSendMessage(ctx, req)
	if err != nil {
		return 0, sendErr(err)
	}
	return sent(res, id)
}

// schedule puts what goes with any send on its request.
func schedule(req interface {
	SetReplyTo(tg.InputReplyToClass)
	SetScheduleDate(int)
}, o engine.SendOptions) {
	if o.ReplyTo > 0 {
		req.SetReplyTo(&tg.InputReplyToMessage{ReplyToMsgID: o.ReplyTo})
	}
}

// sendTarget addresses a chat to send to: a chat off the list is
// ErrNotFound, any other failure ErrNotSent.
func (e *Engine) sendTarget(ctx context.Context, a engine.Account, chatID string) (*Client, tg.InputPeerClass, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil && !errors.Is(err, engine.ErrNotFound) {
		err = fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	return c, in, err
}
