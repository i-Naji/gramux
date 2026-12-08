package gotd

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
)

var _ engine.ChatReader = (*Engine)(nil)

// ChatHistory implements engine.ChatReader with messages.getHistory. It
// sends no read receipt.
func (e *Engine) ChatHistory(ctx context.Context, a engine.Account, chatID string, q engine.HistoryQuery) ([]engine.ChatMessage, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	req := &tg.MessagesGetHistoryRequest{
		Peer: in, OffsetID: q.BeforeID, MinID: q.AfterID, Limit: limit,
	}
	if q.AfterID > 0 && q.BeforeID == 0 {
		req.OffsetID = q.AfterID + 1
		req.AddOffset = -limit
	}
	if !q.BeforeDate.IsZero() && q.BeforeID == 0 && q.AfterID == 0 {
		req.OffsetDate = int(q.BeforeDate.Unix())
	}
	res, err := c.API.MessagesGetHistory(ctx, req)
	if err != nil {
		return nil, classify(err)
	}
	out, _ := rendered(res)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	c.previewReplies(ctx, in, out)
	return out, nil
}

// previewLen is how much of a replied-to message a preview shows.
const previewLen = 60

// maxPreviews bounds the messages one page looks up for its previews.
const maxPreviews = 20

// previewReplies gives each message that answers one off the page the
// beginning of that message, in one lookup. It is a courtesy: when the
// lookup fails the page goes out without previews.
func (c *Client) previewReplies(ctx context.Context, in tg.InputPeerClass, page []engine.ChatMessage) {
	onPage := map[int]bool{}
	for _, m := range page {
		onPage[m.ID] = true
	}
	var want []tg.InputMessageClass
	seen := map[int]bool{}
	for _, m := range page {
		if m.ReplyTo > 0 && !onPage[m.ReplyTo] && !seen[m.ReplyTo] && len(want) < maxPreviews {
			seen[m.ReplyTo] = true
			want = append(want, &tg.InputMessageID{ID: m.ReplyTo})
		}
	}
	if len(want) == 0 {
		return
	}
	var res tg.MessagesMessagesClass
	var err error
	if ch, ok := in.(*tg.InputPeerChannel); ok {
		res, err = c.API.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: ch.ChannelID, AccessHash: ch.AccessHash}, ID: want})
	} else {
		res, err = c.API.MessagesGetMessages(ctx, want)
	}
	if err != nil {
		return
	}
	found, _ := rendered(res)
	text := map[int]string{}
	for _, m := range found {
		text[m.ID] = preview(m)
	}
	for i, m := range page {
		if p, ok := text[m.ReplyTo]; ok && !onPage[m.ReplyTo] {
			page[i].ReplyPreview = p
		}
	}
}

// preview is the beginning of a message, or what it carries.
func preview(m engine.ChatMessage) string {
	t := strings.Join(strings.Fields(m.Text), " ")
	if t == "" && m.Media != "" {
		return "[" + m.Media + "]"
	}
	if r := []rune(t); len(r) > previewLen {
		return string(r[:previewLen]) + "…"
	}
	return t
}

// kindOf is the kind to address a chat of an ID space by.
func kindOf(space string) string {
	switch space {
	case "user":
		return chats.User
	case "chat":
		return chats.Group
	}
	return chats.Channel
}

// target addresses a chat of the account's list.
func (e *Engine) target(ctx context.Context, a engine.Account, chatID string) (*Client, tg.InputPeerClass, error) {
	ns, id, err := ParseChatID(chatID)
	if err != nil {
		return nil, nil, err
	}
	c, err := e.client(ctx, a)
	if err != nil {
		return nil, nil, err
	}
	kind := kindOf(ns)
	var in tg.InputPeerClass
	ok, err := c.known(ctx, func() (ok bool, err error) {
		in, ok, err = c.chatInput(ctx, kind, id)
		if err == nil && ok && kind == chats.Group {
			// A basic group needs no access hash: only the list knows it.
			_, ok, err = c.cachedChat(ctx, kind, id)
		}
		return ok, err
	})
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, fmt.Errorf("%w: %s is not in the account's chat list", engine.ErrNotFound, chatID)
	}
	return c, in, nil
}

// rendered turns a reply's messages into chat messages, in the reply's
// order, and returns the reply's entities.
func rendered(res tg.MessagesMessagesClass) ([]engine.ChatMessage, entities) {
	var msgs []tg.MessageClass
	var ents entities
	switch v := res.(type) {
	case *tg.MessagesMessages:
		msgs, ents = v.Messages, index(v.Users, v.Chats)
	case *tg.MessagesMessagesSlice:
		msgs, ents = v.Messages, index(v.Users, v.Chats)
	case *tg.MessagesChannelMessages:
		msgs, ents = v.Messages, index(v.Users, v.Chats)
	default:
		ents = index(nil, nil)
	}
	out := make([]engine.ChatMessage, 0, len(msgs))
	for _, mc := range msgs {
		if cm, ok := ents.render(mc); ok {
			out = append(out, cm)
		}
	}
	return out, ents
}

// render turns one message into a chat message; ok is false for an empty
// message.
func (e entities) render(mc tg.MessageClass) (engine.ChatMessage, bool) {
	switch m := mc.(type) {
	case *tg.Message:
		cm := chatMessage(m)
		cm.Media = mediaKind(m.Media)
		if !m.Out {
			cm.From, cm.FromID, cm.FromUsername = e.senderOf(m.FromID, m.PeerID)
		}
		return cm, true
	case *tg.MessageService:
		return engine.ChatMessage{ID: m.ID, Out: m.Out, Media: "service", Date: time.Unix(int64(m.Date), 0).UTC()}, true
	}
	return engine.ChatMessage{}, false
}

// sender names who wrote a message: its author, or in a private chat the
// person the chat is with.
// senderOf names who sent a message, by title, chat id and username. The id
// comes from the message itself, so it is there even when Telegram left the
// sender's details out.
func (e entities) senderOf(from, peer tg.PeerClass) (title, id, username string) {
	if from == nil {
		from = peer
	}
	if kind, n := space(from); kind != "" {
		id = map[string]string{chats.User: "user:", chats.Group: "chat:", chats.Channel: "channel:"}[kind] + strconv.FormatInt(n, 10)
	}
	if ch := e.describe(from); ch != nil {
		title, username = ch.Title, ch.Username
	}
	return title, id, username
}

// mediaKind names what a message carries besides its text.
func mediaKind(m tg.MessageMediaClass) string {
	switch v := m.(type) {
	case nil, *tg.MessageMediaEmpty, *tg.MessageMediaWebPage:
		return ""
	case *tg.MessageMediaPhoto:
		return "photo"
	case *tg.MessageMediaPoll:
		return "poll"
	case *tg.MessageMediaGeo, *tg.MessageMediaGeoLive, *tg.MessageMediaVenue:
		return "location"
	case *tg.MessageMediaContact:
		return "contact"
	case *tg.MessageMediaDocument:
		doc, ok := v.Document.(*tg.Document)
		if !ok {
			return "file"
		}
		kind := "file"
		for _, a := range doc.Attributes {
			switch at := a.(type) {
			case *tg.DocumentAttributeAudio:
				kind = "audio"
				if at.Voice {
					return "voice"
				}
			case *tg.DocumentAttributeVideo:
				kind = "video"
				if at.RoundMessage {
					return "video_note"
				}
			case *tg.DocumentAttributeSticker:
				return "sticker"
			case *tg.DocumentAttributeAnimated:
				return "gif"
			}
		}
		return kind
	}
	return "other"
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
		}
	case *tg.InlineButtonTypeURL:
		out.Kind, out.URL = engine.ButtonURL, v.URL
	}
	return out, data
}

func chatMessage(m *tg.Message) engine.ChatMessage {
	out := engine.ChatMessage{ID: m.ID, Date: time.Unix(int64(m.Date), 0).UTC(), Out: m.Out, Text: m.Message, MentionsMe: m.Mentioned}
	if m.EditDate != 0 {
		out.Edited = time.Unix(int64(m.EditDate), 0).UTC()
	}
	if h, ok := m.ReplyTo.(*tg.MessageReplyHeader); ok {
		out.ReplyTo = h.ReplyToMsgID
	}
	if p, ok := m.Media.(*tg.MessageMediaPoll); ok {
		out.Poll = pollOf(p)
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

// pollOf describes a poll and its results.
func pollOf(m *tg.MessageMediaPoll) *engine.Poll {
	p := &engine.Poll{Question: m.Poll.Question.Text, Multiple: m.Poll.MultipleChoice, Quiz: m.Poll.Quiz,
		Public: m.Poll.PublicVoters, Closed: m.Poll.Closed, Voters: m.Results.TotalVoters}
	for _, ac := range m.Poll.Answers {
		a, ok := ac.(*tg.PollAnswer)
		if !ok {
			continue
		}
		opt := engine.PollOption{Text: a.Text.Text}
		for _, r := range m.Results.Results {
			if string(r.Option) == string(a.Option) {
				opt.Voters, opt.Chosen, opt.Correct = r.Voters, r.Chosen, r.Correct
			}
		}
		p.Options = append(p.Options, opt)
	}
	return p
}
