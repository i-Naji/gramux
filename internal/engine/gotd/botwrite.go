package gotd

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/format"
)

// A bot account writes through its own connection, not the engine: these
// methods give it the engine's write surface, so the service journals and
// audits a bot's sends like any other.

func (l *Live) connectedBot(a engine.Account) (*botState, error) {
	if !l.isBot(a) {
		return nil, fmt.Errorf("%w: %s is not a bot", engine.ErrRejected, a)
	}
	s := l.account(a, true)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bot == nil && s.refused != nil {
		return nil, s.refused
	}
	if s.bot == nil {
		return nil, fmt.Errorf("%w: the bot %s is not connected", engine.ErrNotAuthorized, a)
	}
	return s.bot, nil
}

// botPeer addresses a chat the bot has seen, by the access hash it learned
// from the updates.
func (l *Live) botPeer(ctx context.Context, b *botState, chatID string) (tg.InputPeerClass, error) {
	ns, id, err := ParseChatID(chatID)
	if err != nil {
		return nil, err
	}
	switch kindOf(ns) {
	case chats.User:
		h, ok, err := l.Store.GetUserAccessHash(ctx, b.me.ID, id)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("%w: the bot has not heard from %s, so it cannot write to them; they must message the bot first", engine.ErrNotFound, chatID)
		}
		return &tg.InputPeerUser{UserID: id, AccessHash: h}, nil
	case chats.Group:
		return &tg.InputPeerChat{ChatID: id}, nil
	}
	h, ok, err := l.Store.GetChannelAccessHash(ctx, b.me.ID, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: the bot has not seen %s", engine.ErrNotFound, chatID)
	}
	return &tg.InputPeerChannel{ChannelID: id, AccessHash: h}, nil
}

func markup(rows [][]engine.OutButton) tg.ReplyMarkupClass {
	if len(rows) == 0 {
		return nil
	}
	out := &tg.ReplyInlineMarkup{}
	for _, row := range rows {
		var r tg.KeyboardInlineButtonRow
		for _, b := range row {
			btn := tg.KeyboardInlineButton{Text: b.Text}
			if b.URL != "" {
				btn.Type = &tg.InlineButtonTypeURL{URL: b.URL}
			} else {
				btn.Type = &tg.InlineButtonTypeCallback{Data: []byte(b.Data)}
			}
			r.Buttons = append(r.Buttons, btn)
		}
		out.Rows = append(out.Rows, r)
	}
	return out
}

// keepOwn stores what the bot itself sent, so its reads show both sides.
func (l *Live) keepOwn(ctx context.Context, a engine.Account, chatID string, id int, text string, replyTo int) {
	if l.BotStore == nil || id == 0 {
		return
	}
	m := engine.ChatMessage{ID: id, Date: l.now().UTC().Truncate(time.Second), Out: true, Text: text, ReplyTo: replyTo}
	if err := l.BotStore.Keep(ctx, a, []botstore.Incoming{{Chat: chatID, Msg: m}}); err != nil {
		l.log().Warn("bot message not kept", "account", a.String(), "err", err)
	}
}

// SendTo sends a bot's message, with its buttons.
func (l *Live) SendTo(ctx context.Context, a engine.Account, chatID string, id int64, text string, o engine.SendOptions) (int, error) {
	b, err := l.connectedBot(a)
	if err != nil {
		return 0, err
	}
	peer, err := l.botPeer(ctx, b, chatID)
	if err != nil {
		return 0, err
	}
	req := &tg.MessagesSendMessageRequest{Peer: peer, Message: text, RandomID: id}
	schedule(req, o)
	if m := markup(o.Buttons); m != nil {
		req.SetReplyMarkup(m)
	}
	if len(o.Entities) > 0 {
		req.SetEntities(entitiesOf(o.Entities))
	}
	res, err := b.api.MessagesSendMessage(ctx, req)
	if err != nil {
		return 0, sendErr(err)
	}
	msgID, err := sent(res, id)
	if err == nil {
		l.keepOwn(ctx, a, chatID, msgID, text, o.ReplyTo)
	}
	return msgID, err
}

// EditMessage implements the engine's edit for a bot, keeping its buttons.
func (l *Live) EditMessage(ctx context.Context, a engine.Account, chatID string, msgID int, text string) error {
	return l.BotEdit(ctx, a, chatID, msgID, text, nil, nil)
}

// inBotChat checks that a message is in a chat of the bot before something is
// done to it: outside channels its number alone says which one it is. What is on
// record as seen there is, and Telegram is asked about any other.
func (l *Live) inBotChat(ctx context.Context, a engine.Account, b *botState, peer tg.InputPeerClass, chat string, msgID int) error {
	if _, channel := peer.(*tg.InputPeerChannel); channel {
		return nil
	}
	if l.BotStore != nil {
		if seen, err := l.BotStore.Seen(ctx, a, chat, msgID); err != nil {
			return fmt.Errorf("%w: %w", engine.ErrNotSent, err)
		} else if seen {
			return nil
		}
	}
	res, err := b.api.MessagesGetMessages(ctx, []tg.InputMessageClass{&tg.InputMessageID{ID: msgID}})
	if err != nil {
		return notSent("look at the message", err)
	}
	list, err := messages(res)
	if err != nil {
		return notSent("look at the message", err)
	}
	for _, mc := range list {
		if m, ok := mc.(*tg.Message); ok && m.ID == msgID {
			if kind, id := space(m.PeerID); chatID(kind, id) == chat {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: no message %d in %s", engine.ErrNotFound, msgID, chat)
}

// BotEdit changes the text of the bot's message. Telegram drops a message's
// buttons on an edit that leaves them out, so buttons must be given again
// to keep them; nil or an empty list removes them.
func (l *Live) BotEdit(ctx context.Context, a engine.Account, chatID string, msgID int, text string, ents []format.Entity, buttons [][]engine.OutButton) error {
	b, err := l.connectedBot(a)
	if err != nil {
		return err
	}
	peer, err := l.botPeer(ctx, b, chatID)
	if err != nil {
		return err
	}
	if err := l.inBotChat(ctx, a, b, peer, chatID, msgID); err != nil {
		return err
	}
	req := &tg.MessagesEditMessageRequest{Peer: peer, ID: msgID}
	if text != "" {
		req.SetMessage(text)
		if len(ents) > 0 {
			req.SetEntities(entitiesOf(ents))
		}
	}
	if m := markup(buttons); m != nil {
		req.SetReplyMarkup(m)
	}
	if _, err := b.api.MessagesEditMessage(ctx, req); err != nil {
		return classify(err)
	}
	if text != "" && l.BotStore != nil {
		m := engine.ChatMessage{ID: msgID, Out: true, Text: text, Date: l.now().UTC().Truncate(time.Second), Edited: l.now().UTC().Truncate(time.Second)}
		_ = l.BotStore.Keep(ctx, a, []botstore.Incoming{{Chat: chatID, Msg: m}})
	}
	return nil
}

// DeleteMessages deletes messages in a chat of the bot. Outside channels a
// deletion names no chat: the numbers are shared by all chats of the bot, and
// the owner's approval cards may be among them. There it deletes only what is
// on record as sent by the bot to this chat, and nothing if one of them is not.
func (l *Live) DeleteMessages(ctx context.Context, a engine.Account, chatID string, ids []int) error {
	b, err := l.connectedBot(a)
	if err != nil {
		return err
	}
	peer, err := l.botPeer(ctx, b, chatID)
	if err != nil {
		return err
	}
	ch, isChannel := peer.(*tg.InputPeerChannel)
	// In a group where the bot is an administrator Telegram would delete
	// anyone's messages.
	if l.BotStore == nil {
		return fmt.Errorf("%w: what the bot sent is not on record", engine.ErrRejected)
	}
	ids = slices.Clone(ids)
	other, err := l.BotStore.NotSent(ctx, a, chatID, ids)
	if err != nil {
		return fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	if len(other) > 0 {
		return fmt.Errorf("%w: the bot has no record of sending %v to %s, so nothing was deleted", engine.ErrRejected, other, chatID)
	}
	// The waiter can return on cancellation while the RPC still succeeds.
	// Keep the deletion inside it, before handing the position to the loop.
	var channelID int64
	if isChannel {
		channelID = ch.ChannelID
	}
	api := tg.NewClient(b.calls.Wrap(telegram.InvokeFunc(func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
		if err := b.raw.Invoke(ctx, in, out); err != nil {
			return err
		}
		keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := l.BotStore.Delete(keep, a, chatID, ids); err != nil {
			l.log().Error("a bot's own deletion is not on record", "account", a.String(), "chat", chatID, "err", err)
			if loop := b.client.loop.Load(); loop != nil {
				loop.fail(err)
			}
			return nil // Telegram did delete them
		}
		pos := out.(*tg.MessagesAffectedMessages)
		return (affected{b.client}).HandleAffected(ctx, channelID, pos.Pts, pos.PtsCount)
	})))
	if isChannel {
		_, err = api.ChannelsDeleteMessages(ctx, &tg.ChannelsDeleteMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: ch.ChannelID, AccessHash: ch.AccessHash}, ID: ids})
	} else {
		_, err = api.MessagesDeleteMessages(ctx, &tg.MessagesDeleteMessagesRequest{Revoke: true, ID: ids})
	}
	return classify(err)
}

// React sets the bot's reaction to a message; an empty emoji removes it.
func (l *Live) React(ctx context.Context, a engine.Account, chatID string, msgID int, emoji string) error {
	b, err := l.connectedBot(a)
	if err != nil {
		return err
	}
	peer, err := l.botPeer(ctx, b, chatID)
	if err != nil {
		return err
	}
	if err := l.inBotChat(ctx, a, b, peer, chatID, msgID); err != nil {
		return err
	}
	req := &tg.MessagesSendReactionRequest{Peer: peer, MsgID: msgID}
	if emoji != "" {
		req.Reaction = []tg.ReactionClass{&tg.ReactionEmoji{Emoticon: emoji}}
	}
	if _, err := b.api.MessagesSendReaction(ctx, req); err != nil {
		return classify(err)
	}
	return nil
}

// SetCommands replaces the bot's command menu; an empty list clears it.
func (l *Live) SetCommands(ctx context.Context, a engine.Account, cmds []engine.BotCommand) error {
	b, err := l.connectedBot(a)
	if err != nil {
		return err
	}
	list := make([]tg.BotCommand, len(cmds))
	for i, c := range cmds {
		list[i] = tg.BotCommand{Command: c.Command, Description: c.Description}
	}
	if len(list) == 0 {
		_, err = b.api.BotsResetBotCommands(ctx, &tg.BotsResetBotCommandsRequest{Scope: &tg.BotCommandScopeDefault{}})
	} else {
		_, err = b.api.BotsSetBotCommands(ctx, &tg.BotsSetBotCommandsRequest{Scope: &tg.BotCommandScopeDefault{}, Commands: list})
	}
	return classify(err)
}

// BotChat is the chat a user account has with a connected bot, or "".
func (l *Live) BotChat(a engine.Account) string {
	b, err := l.connectedBot(a)
	if err != nil {
		return ""
	}
	return chatID(chats.User, b.me.ID)
}

// BotUsername is a connected bot's username, or "".
func (l *Live) BotUsername(a engine.Account) string {
	b, err := l.connectedBot(a)
	if err != nil {
		return ""
	}
	return b.me.Username
}

// Upload implements a bot's upload: the file is the bot's to send.
func (l *Live) Upload(ctx context.Context, a engine.Account, chatID string, f engine.OutFile) (engine.Upload, error) {
	b, err := l.connectedBot(a)
	if err != nil {
		return engine.Upload{}, err
	}
	peer, err := l.botPeer(ctx, b, chatID)
	if err != nil {
		return engine.Upload{}, err
	}
	return uploadWith(ctx, b.api, peer, f)
}

// SendFile sends a file the bot uploaded.
func (l *Live) SendFile(ctx context.Context, a engine.Account, chatID string, id int64, up engine.Upload, caption string, o engine.SendOptions) (int, error) {
	b, err := l.connectedBot(a)
	if err != nil {
		return 0, err
	}
	peer, err := l.botPeer(ctx, b, chatID)
	if err != nil {
		return 0, err
	}
	msgID, err := sendFileWith(ctx, b.api, peer, id, up, caption, o)
	if err == nil {
		l.keepOwn(ctx, a, chatID, msgID, caption, o.ReplyTo)
	}
	return msgID, err
}

// SendPoll sends a poll as the bot.
func (l *Live) SendPoll(ctx context.Context, a engine.Account, chatID string, id int64, p engine.OutPoll, o engine.SendOptions) (int, error) {
	b, err := l.connectedBot(a)
	if err != nil {
		return 0, err
	}
	peer, err := l.botPeer(ctx, b, chatID)
	if err != nil {
		return 0, err
	}
	msgID, err := sendPollWith(ctx, b.api, peer, id, p, o)
	if err == nil {
		l.keepOwn(ctx, a, chatID, msgID, p.Question, o.ReplyTo)
	}
	return msgID, err
}

// AnswerInline answers an inline query with articles that send text.
func (l *Live) AnswerInline(ctx context.Context, a engine.Account, queryID int64, results []engine.InlineArticle, cache int) error {
	b, err := l.connectedBot(a)
	if err != nil {
		return err
	}
	req := &tg.MessagesSetInlineBotResultsRequest{QueryID: queryID, CacheTime: cache}
	for i, r := range results {
		req.Results = append(req.Results, &tg.InputBotInlineResult{ID: strconv.Itoa(i), Type: "article", Title: r.Title, Description: r.Description,
			SendMessage: &tg.InputBotInlineMessageText{Message: r.Text}})
	}
	_, err = b.api.MessagesSetInlineBotResults(ctx, req)
	return classify(err)
}

// DecideJoin approves or declines a request to join a chat the bot
// administers.
func (l *Live) DecideJoin(ctx context.Context, a engine.Account, chat, user string, approve bool) error {
	b, err := l.connectedBot(a)
	if err != nil {
		return err
	}
	peer, err := l.botPeer(ctx, b, chat)
	if err != nil {
		return err
	}
	who, err := l.botPeer(ctx, b, user)
	if err != nil {
		return err
	}
	u, ok := who.(*tg.InputPeerUser)
	if !ok {
		return fmt.Errorf("%w: %s is not a person", engine.ErrRejected, user)
	}
	_, err = b.api.MessagesHideChatJoinRequest(ctx, &tg.MessagesHideChatJoinRequestRequest{Approved: approve, Peer: peer,
		UserID: &tg.InputUser{UserID: u.UserID, AccessHash: u.AccessHash}})
	return classify(err)
}
