package gotd

import (
	"context"
	"slices"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/engine"
)

// Scheduled implements engine.Composer with messages.getScheduledHistory.
func (e *Engine) Scheduled(ctx context.Context, a engine.Account, chatID string) ([]engine.ChatMessage, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return nil, err
	}
	res, err := c.API.MessagesGetScheduledHistory(ctx, &tg.MessagesGetScheduledHistoryRequest{Peer: in})
	if err != nil {
		return nil, classify(err)
	}
	out, _ := rendered(res)
	if found, ok := res.AsModified(); ok {
		digests := map[int]string{}
		for _, m := range found.GetMessages() {
			if m, ok := m.(*tg.Message); ok {
				digests[m.ID] = contentDigest(m)
			}
		}
		for i := range out {
			out[i].Digest = digests[out[i].ID]
		}
	}
	slices.SortStableFunc(out, func(a, b engine.ChatMessage) int { return a.Date.Compare(b.Date) })
	return out, nil
}

// SendScheduled implements engine.Composer.
func (e *Engine) SendScheduled(ctx context.Context, a engine.Account, chatID string, ids []int) ([]int, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return nil, err
	}
	res, err := c.API.MessagesSendScheduledMessages(ctx, &tg.MessagesSendScheduledMessagesRequest{Peer: in, ID: ids})
	if err != nil {
		return nil, classify(err)
	}
	var sent []int
	if u, ok := res.(interface{ GetUpdates() []tg.UpdateClass }); ok {
		for _, up := range u.GetUpdates() {
			if gone, ok := up.(*tg.UpdateDeleteScheduledMessages); ok {
				sent = append(sent, gone.SentMessages...)
			}
		}
	}
	return sent, nil
}

// DropScheduled implements engine.Composer.
func (e *Engine) DropScheduled(ctx context.Context, a engine.Account, chatID string, ids []int) error {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return err
	}
	_, err = c.API.MessagesDeleteScheduledMessages(ctx, &tg.MessagesDeleteScheduledMessagesRequest{Peer: in, ID: ids})
	return classify(err)
}

// Drafts implements engine.Composer with messages.getAllDrafts, which
// answers with one update for each.
func (e *Engine) Drafts(ctx context.Context, a engine.Account) ([]engine.Draft, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return nil, err
	}
	res, err := c.API.MessagesGetAllDrafts(ctx)
	if err != nil {
		return nil, classify(err)
	}
	out := []engine.Draft{}
	u, ok := res.(*tg.Updates)
	if !ok {
		return out, nil
	}
	ents := index(u.Users, u.Chats)
	if err := c.remember(ctx, ents); err != nil {
		return nil, err
	}
	for _, up := range u.Updates {
		v, ok := up.(*tg.UpdateDraftMessage)
		if !ok {
			continue
		}
		m, ok := v.Draft.(*tg.DraftMessage)
		if !ok {
			continue // none any more
		}
		kind, id := space(v.Peer)
		d := engine.Draft{Chat: chatID(kind, id), Text: m.Message, Date: at(m.Date)}
		if ch := ents.describe(v.Peer); ch != nil {
			d.Title = ch.Title
		}
		if r, ok := m.ReplyTo.(*tg.InputReplyToMessage); ok {
			d.ReplyTo = r.ReplyToMsgID
		}
		out = append(out, d)
	}
	return out, nil
}

// SaveDraft implements engine.Composer with messages.saveDraft.
func (e *Engine) SaveDraft(ctx context.Context, a engine.Account, chatID, text string, replyTo int) error {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return err
	}
	req := &tg.MessagesSaveDraftRequest{Peer: in, Message: text}
	if replyTo > 0 {
		req.SetReplyTo(&tg.InputReplyToMessage{ReplyToMsgID: replyTo})
	}
	if _, err = c.API.MessagesSaveDraft(ctx, req); tgerr.Is(err, "MESSAGE_NOT_MODIFIED") {
		err = nil
	}
	return classify(err)
}
