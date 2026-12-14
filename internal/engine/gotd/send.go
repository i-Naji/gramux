package gotd

import (
	"context"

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
	if o.SendAs != "" {
		_, as, err := e.sendTarget(ctx, a, o.SendAs)
		if err != nil {
			return 0, err
		}
		req.SetSendAs(as)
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
	if !o.At.IsZero() {
		req.SetScheduleDate(int(o.At.Unix()))
	}
}

// Send posts to Saved Messages under the caller's stored identifier.
func (e *Engine) Send(ctx context.Context, a engine.Account, id int64, text string) (int, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return 0, err
	}
	res, err := c.API.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
		Peer: &tg.InputPeerSelf{}, Message: text, RandomID: id,
	})
	if err != nil {
		return 0, sendErr(err)
	}
	return sent(res, id)
}
