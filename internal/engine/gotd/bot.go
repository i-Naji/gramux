package gotd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/format"
)

var _ engine.BotChat = (*Engine)(nil)

var botName = regexp.MustCompile(`^@[a-z0-9_]{3,32}$`)

// bot returns what is needed to address a bot. A name is resolved once and
// then kept: Telegram limits how often names may be resolved.
func (c *Client) bot(ctx context.Context, username string) (state.Bot, error) {
	name := strings.ToLower(username)
	if !botName.MatchString(name) {
		return state.Bot{}, fmt.Errorf("%w: %q is not a bot username", engine.ErrNotFound, username)
	}
	if b, found, err := c.Store.Bot(ctx, c.UserID, name); err != nil || found {
		return b, err
	}
	notABot := fmt.Errorf("%w: %s is not a bot", engine.ErrNotFound, name)
	if c.missed(name) {
		return state.Bot{}, notABot
	}
	res, err := c.API.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: name[1:]})
	if err != nil {
		if err = classify(err); errors.Is(err, engine.ErrNotFound) {
			c.miss(name)
		}
		return state.Bot{}, err
	}
	if peer, ok := res.Peer.(*tg.PeerUser); ok {
		for _, u := range res.Users {
			if user, isUser := u.(*tg.User); isUser && user.ID == peer.UserID && user.Bot {
				b := state.Bot{Username: name, ID: user.ID, AccessHash: user.AccessHash, Title: user.FirstName}
				return b, c.Store.SaveBot(ctx, c.UserID, b)
			}
		}
	}
	// A person's account or a channel is never a target.
	c.miss(name)
	return state.Bot{}, notABot
}

// A name that turned out not to be a bot's is not asked about again for a
// while: a caller that repeats a mistyped name would otherwise spend the
// account's small allowance of lookups.
const missFor = 10 * time.Minute

func (c *Client) missed(name string) bool {
	c.missMu.Lock()
	defer c.missMu.Unlock()
	until, ok := c.misses[name]
	return ok && time.Now().Before(until)
}

func (c *Client) miss(name string) {
	c.missMu.Lock()
	defer c.missMu.Unlock()
	if c.misses == nil || len(c.misses) >= 256 {
		c.misses = map[string]time.Time{}
	}
	c.misses[name] = time.Now().Add(missFor)
}

func (e *Engine) botPeer(ctx context.Context, a engine.Account, bot string) (*Client, state.Bot, *tg.InputPeerUser, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return nil, state.Bot{}, nil, err
	}
	b, err := c.bot(ctx, bot)
	if err != nil {
		return nil, state.Bot{}, nil, err
	}
	return c, b, &tg.InputPeerUser{UserID: b.ID, AccessHash: b.AccessHash}, nil
}

// ResolveBot implements engine.BotChat.
func (e *Engine) ResolveBot(ctx context.Context, a engine.Account, username string) (engine.BotInfo, error) {
	_, b, _, err := e.botPeer(ctx, a, username)
	if err != nil {
		return engine.BotInfo{}, err
	}
	return engine.BotInfo{ID: chatID(chats.User, b.ID), Username: b.Username, Title: b.Title}, nil
}

// button reports a button as the contract describes it. data is set only
// for a button that may be pressed.
func button(b tg.KeyboardInlineButton) (out engine.Button, data []byte) {
	out = engine.Button{Text: b.Text, Kind: engine.ButtonOther}
	switch v := b.Type.(type) {
	case *tg.InlineButtonTypeCallback:
		// A callback that asks for the account's password transfers
		// something of value; it is not pressed from here.
		if !v.RequiresPassword {
			out.Kind, data = engine.ButtonCallback, v.Data
			sum := sha256.Sum256(data)
			out.Digest = hex.EncodeToString(sum[:])
		}
	case *tg.InlineButtonTypeURL:
		out.Kind, out.URL = engine.ButtonURL, v.URL
	}
	return out, data
}

// linksOf are the links of a text whose address it does not show.
func linksOf(text string, ents []tg.MessageEntityClass) []engine.TextLink {
	var out []engine.TextLink
	for _, e := range ents {
		if l, ok := e.(*tg.MessageEntityTextURL); ok {
			out = append(out, engine.TextLink{Text: format.Slice(text, l.Offset, l.Length), URL: l.URL})
		}
	}
	return out
}

// sameChat reports whether a reply answers a message of the chat it is in. One
// that quotes a message of another chat has that chat's number for it, which
// means another message here.
func sameChat(h *tg.MessageReplyHeader, chat tg.PeerClass) bool {
	other, ok := h.GetReplyToPeerID()
	if !ok {
		return true
	}
	kind, id := space(other)
	here, hereID := space(chat)
	return kind == here && id == hereID
}

func chatMessage(m *tg.Message) engine.ChatMessage {
	out := engine.ChatMessage{ID: m.ID, Date: time.Unix(int64(m.Date), 0).UTC(), Out: m.Out, Text: m.Message, MentionsMe: m.Mentioned}
	if m.EditDate != 0 {
		out.Edited = time.Unix(int64(m.EditDate), 0).UTC()
	}
	if h, ok := m.ReplyTo.(*tg.MessageReplyHeader); ok && sameChat(h, m.PeerID) {
		out.ReplyTo = h.ReplyToMsgID
	}
	if p, ok := m.Media.(*tg.MessageMediaPoll); ok {
		out.Poll = pollOf(p)
	}
	out.Links = linksOf(m.Message, m.Entities)
	if w, ok := m.Media.(*tg.MessageMediaWebPage); ok {
		if page, ok := w.Webpage.(*tg.WebPage); ok && !strings.Contains(m.Message, page.URL) && !strings.Contains(m.Message, page.DisplayURL) {
			out.Links = append(out.Links, engine.TextLink{URL: page.URL})
		}
	}
	switch markup := m.ReplyMarkup.(type) {
	case *tg.ReplyInlineMarkup:
		for _, row := range markup.Rows {
			var r []engine.Button
			for _, b := range row.Buttons {
				btn, _ := button(b)
				r = append(r, btn)
			}
			out.Buttons = append(out.Buttons, r)
		}
		out.Buttons = engine.Placed(out.Buttons)
	case *tg.ReplyKeyboardMarkup:
		for _, row := range markup.Rows {
			var r []string
			for _, b := range row.Buttons {
				r = append(r, b.Text)
			}
			out.Keyboard = append(out.Keyboard, r)
		}
	}
	return out
}

// BotMessages implements engine.BotChat.
func (e *Engine) BotMessages(ctx context.Context, a engine.Account, bot string, afterID, limit int) ([]engine.ChatMessage, error) {
	c, _, peer, err := e.botPeer(ctx, a, bot)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	res, err := c.API.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, Limit: limit, MinID: afterID})
	if err != nil {
		return nil, classify(err)
	}
	list, err := messages(res)
	if err != nil {
		return nil, err
	}
	out := make([]engine.ChatMessage, 0, len(list))
	// Telegram lists newest first.
	for i := len(list) - 1; i >= 0; i-- {
		if m, ok := list[i].(*tg.Message); ok && m.ID > afterID {
			out = append(out, chatMessage(m))
		}
	}
	return out, nil
}

// sent reads the new message's ID out of the reply to a send.
func sent(res tg.UpdatesClass, id int64) (int, error) {
	switch u := res.(type) {
	case *tg.UpdateShortSentMessage:
		return u.ID, nil
	case interface{ GetUpdates() []tg.UpdateClass }:
		for _, upd := range u.GetUpdates() {
			if m, ok := upd.(*tg.UpdateMessageID); ok && m.RandomID == id {
				return m.ID, nil
			}
		}
	}
	return 0, fmt.Errorf("gotd: send reply %T carried no message ID", res)
}

// SendToBot implements engine.BotChat.
func (e *Engine) SendToBot(ctx context.Context, a engine.Account, bot string, id int64, text string) (int, error) {
	c, _, peer, err := e.botPeer(ctx, a, bot)
	if err != nil {
		return 0, err
	}
	res, err := c.API.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{Peer: peer, Message: text, RandomID: id})
	if err != nil {
		return 0, sendErr(err)
	}
	return sent(res, id)
}

// StartBot implements engine.BotChat.
func (e *Engine) StartBot(ctx context.Context, a engine.Account, bot string, id int64, param string) (int, error) {
	if param == "" {
		return e.SendToBot(ctx, a, bot, id, "/start")
	}
	c, b, peer, err := e.botPeer(ctx, a, bot)
	if err != nil {
		return 0, err
	}
	res, err := c.API.MessagesStartBot(ctx, &tg.MessagesStartBotRequest{
		Bot: &tg.InputUser{UserID: b.ID, AccessHash: b.AccessHash}, Peer: peer, RandomID: id, StartParam: param,
	})
	if err != nil {
		return 0, sendErr(err)
	}
	return sent(res, id)
}

// found is a button as it is in its message now.
type found struct {
	c     *Client
	peer  *tg.InputPeerUser
	shown engine.Button
	data  []byte
}

// callback finds the callback button at a place of a bot's message. The message
// is read anew, so it is the button that is there now and not one that the
// caller saw earlier. Nothing is pressed by it, which its errors say.
func (e *Engine) callback(ctx context.Context, a engine.Account, bot string, msgID, row, col int, expect string) (found, error) {
	unsent := func(err error) (found, error) {
		if err = classify(err); notApplied(err) {
			return found{}, err
		}
		return found{}, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	c, b, peer, err := e.botPeer(ctx, a, bot)
	if err != nil {
		return unsent(err)
	}
	none := fmt.Errorf("%w: no such button on message %d of %s", engine.ErrNotFound, msgID, bot)
	res, err := c.API.MessagesGetMessages(ctx, []tg.InputMessageClass{&tg.InputMessageID{ID: msgID}})
	if err != nil {
		return unsent(err)
	}
	list, err := messages(res)
	if err != nil {
		return unsent(err)
	}
	var msg *tg.Message
	for _, m := range list {
		// Message IDs outside channels are shared by all of an account's
		// chats: the message must be the bot's, in the chat with the bot.
		if found, ok := m.(*tg.Message); ok && found.ID == msgID && !found.Out {
			if from, isUser := found.PeerID.(*tg.PeerUser); isUser && from.UserID == b.ID {
				msg = found
			}
		}
	}
	if msg == nil {
		return found{}, none
	}
	markup, ok := msg.ReplyMarkup.(*tg.ReplyInlineMarkup)
	if !ok || row < 0 || row >= len(markup.Rows) || col < 0 || col >= len(markup.Rows[row].Buttons) {
		return found{}, none
	}
	shown, data := button(markup.Rows[row].Buttons[col])
	switch {
	case shown.Text != expect:
		return found{}, fmt.Errorf("%w: the button there now reads %q", engine.ErrRejected, shown.Text)
	case shown.Kind != engine.ButtonCallback:
		return found{}, fmt.Errorf("%w: %q is not a plain callback button", engine.ErrRejected, shown.Text)
	case bytes.HasPrefix(data, []byte(engine.ApprovalPrefix)):
		return found{}, fmt.Errorf("%w: %q is a button of an approval card", engine.ErrReserved, shown.Text)
	}
	return found{c, peer, shown, data}, nil
}

// FindButton implements engine.BotChat.
func (e *Engine) FindButton(ctx context.Context, a engine.Account, bot string, msgID, row, col int, expect string) (engine.Button, error) {
	f, err := e.callback(ctx, a, bot, msgID, row, col, expect)
	return f.shown, err
}

// PressButton implements engine.BotChat.
func (e *Engine) PressButton(ctx context.Context, a engine.Account, bot string, msgID, row, col int, expect, digest string) (engine.CallbackAnswer, error) {
	f, err := e.callback(ctx, a, bot, msgID, row, col, expect)
	if err != nil {
		return engine.CallbackAnswer{}, err
	}
	if digest != "" && digest != f.shown.Digest {
		return engine.CallbackAnswer{}, fmt.Errorf("%w: %q does something else now", engine.ErrRejected, f.shown.Text)
	}
	req := &tg.MessagesGetBotCallbackAnswerRequest{Peer: f.peer, MsgID: msgID}
	req.SetData(f.data)
	// A press is never sent twice: Telegram cannot tell it from its repeat.
	ans, err := f.c.API.MessagesGetBotCallbackAnswer(once(ctx), req)
	switch {
	case tgerr.Is(err, "BOT_RESPONSE_TIMEOUT"):
		// Telegram passed the press on; the bot did not answer in time.
		return engine.CallbackAnswer{NoAnswer: true}, nil
	case tgerr.Is(err, "DATA_INVALID"):
		return engine.CallbackAnswer{}, fmt.Errorf("%w: no such button on message %d of %s", engine.ErrNotFound, msgID, bot)
	case err != nil:
		// Telegram's "-503 Timeout" and any failure without a clear
		// refusal end here: the bot may have been told.
		return engine.CallbackAnswer{}, classify(err)
	}
	return engine.CallbackAnswer{Text: ans.Message, Alert: ans.Alert, URL: ans.URL}, nil
}
