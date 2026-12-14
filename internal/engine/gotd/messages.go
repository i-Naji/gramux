package gotd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/format"
)

var _ engine.MessageEditor = (*Engine)(nil)

// EditMessage implements engine.MessageEditor with messages.editMessage. A
// message that is not in the chat is ErrNotFound.
func (e *Engine) EditMessage(ctx context.Context, a engine.Account, chatID string, msgID int, text string) error {
	return e.EditFormatted(ctx, a, chatID, msgID, text, nil)
}

// EditFormatted is EditMessage with formatting.
func (e *Engine) EditFormatted(ctx context.Context, a engine.Account, chatID string, msgID int, text string, ents []format.Entity) error {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return err
	}
	if _, channel := in.(*tg.InputPeerChannel); !channel {
		// Outside channels the number alone says which message it is.
		ns, id, _ := ParseChatID(chatID)
		if _, err := c.chatMessage(ctx, ns, id, msgID); err != nil {
			return err
		}
	}
	req := &tg.MessagesEditMessageRequest{Peer: in, ID: msgID}
	req.SetMessage(text)
	if len(ents) > 0 {
		req.SetEntities(entitiesOf(ents))
	}
	if _, err := c.API.MessagesEditMessage(ctx, req); err != nil && !tgerr.Is(err, "MESSAGE_NOT_MODIFIED") {
		return classify(err)
	}
	return nil
}

// DeleteMessages implements engine.MessageEditor. It reads the messages
// first and deletes nothing unless every one is the account's own and in
// the chat; then they are deleted for everyone.
func (e *Engine) DeleteMessages(ctx context.Context, a engine.Account, chatID string, ids []int) error {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return err
	}
	ns, id, _ := ParseChatID(chatID)
	found, err := c.chatMessages(ctx, ns, id, ids)
	if err != nil {
		return err
	}
	// In the account's own Saved Messages every message is its own, also a
	// forward, which Telegram does not mark outgoing (TDLib: any message of
	// the "my" dialog can be deleted).
	saved := ns == "user" && id == c.UserID
	for _, msgID := range ids {
		m, ok := found[msgID]
		switch {
		case !ok:
			return fmt.Errorf("%w: no message %d in %s", engine.ErrNotFound, msgID, chatID)
		case !m.Out && !saved:
			return fmt.Errorf("%w: message %d is not the account's own", engine.ErrRejected, msgID)
		}
	}
	if ch, ok := in.(*tg.InputPeerChannel); ok {
		_, err = c.API.ChannelsDeleteMessages(ctx, &tg.ChannelsDeleteMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: ch.ChannelID, AccessHash: ch.AccessHash}, ID: ids,
		})
	} else {
		_, err = c.API.MessagesDeleteMessages(ctx, &tg.MessagesDeleteMessagesRequest{Revoke: true, ID: ids})
	}
	if err != nil {
		return classify(err)
	}
	c.deleted(ctx, ns, id, ids)
	return nil
}

// inChat checks that messages are in a chat before something is done to them by
// their number: outside channels the number alone says which message it is, and
// the chat that a request names may not be looked at.
func (c *Client) inChat(ctx context.Context, in tg.InputPeerClass, chat string, ids ...int) error {
	if _, channel := in.(*tg.InputPeerChannel); channel {
		return nil
	}
	ns, id, err := ParseChatID(chat)
	if err != nil {
		return err
	}
	found, err := c.chatMessages(ctx, ns, id, ids)
	if err != nil {
		return notSent("look at the messages", err)
	}
	for _, msgID := range ids {
		if _, ok := found[msgID]; !ok {
			return fmt.Errorf("%w: no message %d in %s", engine.ErrNotFound, msgID, chat)
		}
	}
	return nil
}

// MessagesByID implements engine.MessageEditor.
func (e *Engine) MessagesByID(ctx context.Context, a engine.Account, chatID string, ids []int) ([]engine.ChatMessage, error) {
	c, _, err := e.target(ctx, a, chatID)
	if err != nil {
		return nil, err
	}
	ns, id, err := ParseChatID(chatID)
	if err != nil {
		return nil, err
	}
	found, ents, err := c.chatMessagesWith(ctx, ns, id, ids)
	if err != nil {
		return nil, err
	}
	out := make([]engine.ChatMessage, 0, len(ids))
	for _, msgID := range ids {
		m, ok := found[msgID]
		if !ok {
			return nil, fmt.Errorf("%w: no message %d in %s", engine.ErrNotFound, msgID, chatID)
		}
		cm, _ := ents.render(m)
		cm.Digest = contentDigest(m)
		out = append(out, cm)
	}
	return out, nil
}

// contentDigest stands for what a forward of a message carries: its words and
// how they are formatted, its buttons, and which photo, file or other thing is
// in it. What changes by itself, such as views, votes and file references, is
// left out.
func contentDigest(m *tg.Message) string {
	sum := sha256.New()
	enc := json.NewEncoder(sum)
	_ = enc.Encode([]any{m.Message, m.Entities, m.ReplyMarkup, m.EditDate, mediaKind(m.Media)})
	switch v := m.Media.(type) {
	case *tg.MessageMediaPhoto:
		if p, ok := v.Photo.(*tg.Photo); ok {
			_ = enc.Encode(p.ID)
		}
	case *tg.MessageMediaDocument:
		if d, ok := v.Document.(*tg.Document); ok {
			_ = enc.Encode(d.ID)
		}
	case *tg.MessageMediaWebPage:
		if p, ok := v.Webpage.(*tg.WebPage); ok {
			_ = enc.Encode(p.URL)
		}
	case *tg.MessageMediaPoll:
		_ = enc.Encode([]any{v.Poll.ID, v.Poll.Question, v.Poll.Answers})
	case *tg.MessageMediaGeoLive:
		// It moves by itself.
	case nil:
	default:
		_ = enc.Encode(v)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// Forward implements engine.MessageEditor with messages.forwardMessages.
func (e *Engine) Forward(ctx context.Context, a engine.Account, fromChat string, ids []int, toChat string, firstID int64) ([]int, error) {
	c, from, err := e.target(ctx, a, fromChat)
	if err == nil {
		_, to, terr := e.target(ctx, a, toChat)
		if terr != nil {
			err = terr
		} else {
			if err := c.inChat(ctx, from, fromChat, ids...); err != nil {
				return nil, err
			}
			randoms := make([]int64, len(ids))
			for i := range ids {
				randoms[i] = firstID + int64(i)
			}
			res, ferr := c.API.MessagesForwardMessages(ctx, &tg.MessagesForwardMessagesRequest{
				FromPeer: from, ID: ids, RandomID: randoms, ToPeer: to,
			})
			if ferr != nil {
				return nil, sendErr(ferr)
			}
			return forwarded(res, randoms), nil
		}
	}
	if errors.Is(err, engine.ErrNotFound) {
		return nil, err
	}
	return nil, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
}

// forwarded maps each identifier to the message Telegram made under it.
func forwarded(res tg.UpdatesClass, randoms []int64) []int {
	byRandom := map[int64]int{}
	var list []tg.UpdateClass
	switch v := res.(type) {
	case *tg.Updates:
		list = v.Updates
	case *tg.UpdatesCombined:
		list = v.Updates
	}
	for _, u := range list {
		if m, ok := u.(*tg.UpdateMessageID); ok {
			byRandom[m.RandomID] = m.ID
		}
	}
	out := make([]int, len(randoms))
	for i, r := range randoms {
		out[i] = byRandom[r]
	}
	return out
}

// React implements engine.MessageEditor with messages.sendReaction.
func (e *Engine) React(ctx context.Context, a engine.Account, chatID string, msgID int, emoji string) error {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return err
	}
	if err := c.inChat(ctx, in, chatID, msgID); err != nil {
		return err
	}
	req := &tg.MessagesSendReactionRequest{Peer: in, MsgID: msgID}
	if emoji != "" {
		req.SetReaction([]tg.ReactionClass{&tg.ReactionEmoji{Emoticon: emoji}})
	}
	if _, err := c.API.MessagesSendReaction(ctx, req); err != nil {
		return classify(err)
	}
	return nil
}
