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
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
)

var _ engine.ChatReader = (*Engine)(nil)

// ChatHistory implements engine.ChatReader with messages.getHistory. It
// sends no read receipt.
func (e *Engine) ChatHistory(ctx context.Context, a engine.Account, chatID string, q engine.HistoryQuery) (page engine.HistoryPage, err error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return page, err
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
		return page, classify(err)
	}
	raw, err := messages(res)
	if err != nil {
		return page, err
	}
	ids := make([]int, len(raw))
	for i, m := range raw {
		ids[i] = m.GetID()
	}
	if err := page.Turn(q, ids); err != nil {
		return page, err
	}
	page.Messages, _ = rendered(res)
	sort.Slice(page.Messages, func(i, j int) bool { return page.Messages[i].ID < page.Messages[j].ID })
	c.previewReplies(ctx, in, page.Messages)
	return page, nil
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
	list, err := messages(res)
	if err != nil {
		return
	}
	_, ents := rendered(res)
	text := map[int]string{}
	for _, mc := range list {
		if m, ok := ents.render(mc); ok && inPeer(mc, in) {
			text[m.ID] = preview(m)
		}
	}
	for i, m := range page {
		if p, ok := text[m.ReplyTo]; ok && !onPage[m.ReplyTo] {
			page[i].ReplyPreview = p
		}
	}
}

// inPeer reports whether a message is in a chat. Outside channels Telegram
// looks messages up by number alone, and answers with one of any chat.
func inPeer(mc tg.MessageClass, in tg.InputPeerClass) bool {
	m, ok := mc.(interface{ GetPeerID() tg.PeerClass })
	if !ok {
		return false
	}
	kind, id := space(m.GetPeerID())
	switch v := in.(type) {
	case *tg.InputPeerUser:
		return kind == chats.User && id == v.UserID
	case *tg.InputPeerChat:
		return kind == chats.Group && id == v.ChatID
	case *tg.InputPeerChannel:
		return kind == chats.Channel && id == v.ChannelID
	}
	return false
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

func (c *Client) convert(ctx context.Context, p state.Peer, list []tg.MessageClass) ([]engine.Message, error) {
	origin := func(channelID int64) (string, bool, error) {
		name, _, found, err := c.Store.PeerName(ctx, c.UserID, channelID)
		return name, found, err
	}
	out := make([]engine.Message, 0, len(list))
	for _, mc := range list {
		if msg, ok := mc.(*tg.Message); ok {
			m, err := FromMessage(msg, p.Name, origin)
			if err != nil {
				return nil, err
			}
			m.Public = p.Public
			out = append(out, m)
		}
	}
	return out, nil
}

func messages(res tg.MessagesMessagesClass) ([]tg.MessageClass, error) {
	mod, ok := res.AsModified()
	if !ok {
		return nil, fmt.Errorf("gotd: unexpected messages reply %T", res)
	}
	return mod.GetMessages(), nil
}

func (e *Engine) readable(ctx context.Context, a engine.Account, peer string) (*Client, state.Peer, *tg.InputChannel, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return nil, state.Peer{}, nil, err
	}
	p, err := c.peer(ctx, peer)
	if err != nil {
		return nil, p, nil, err
	}
	in, err := c.input(ctx, p)
	p.Name = peer // what it reads is named as it was asked for
	return c, p, in, err
}

func cursor(a engine.Account, peer string, oldest int) engine.Cursor {
	return engine.Cursor(fmt.Sprintf("%s/%s/%d", a, peer, oldest))
}

func (e *Engine) History(ctx context.Context, a engine.Account, peer string, cur engine.Cursor) (engine.Page, error) {
	req := &tg.MessagesGetHistoryRequest{}
	if cur != "" {
		// The cursor names its account and peer, so one issued elsewhere is
		// refused before any request is made.
		rest, ok := strings.CutPrefix(string(cur), a.String()+"/"+peer+"/")
		oldest, err := strconv.Atoi(rest)
		if !ok || err != nil || oldest <= 0 {
			return engine.Page{}, engine.ErrUnknownCursor
		}
		// Start one record above the last one seen, so each page overlaps
		// the previous by its boundary record.
		req.OffsetID, req.AddOffset = oldest, -1
	}
	c, p, in, err := e.readable(ctx, a, peer)
	if err != nil {
		return engine.Page{}, err
	}
	req.Peer, req.Limit = asPeer(in), c.PageSize
	if req.OffsetID != 0 {
		// The first record of a later page is the overlap, so a limit of
		// one would never move.
		req.Limit = max(req.Limit, 2)
	}
	res, err := c.API.MessagesGetHistory(ctx, req)
	if err != nil {
		return engine.Page{}, classify(err)
	}
	list, err := messages(res)
	if err != nil {
		return engine.Page{}, err
	}
	if len(list) == 0 {
		return engine.Page{End: true}, nil
	}
	oldest := list[0].GetID()
	for _, m := range list {
		oldest = min(oldest, m.GetID())
	}
	if len(list) == 1 && oldest == req.OffsetID {
		// Only the overlap record came back: nothing older exists. A page
		// that repeats more than that record is a stall, and is returned
		// as it is so the caller sees a cursor that did not advance.
		return engine.Page{End: true}, nil
	}
	msgs, err := c.convert(ctx, p, list)
	if err != nil {
		return engine.Page{}, err
	}
	return engine.Page{Messages: msgs, Next: cursor(a, peer, oldest)}, nil
}

func (e *Engine) Link(ctx context.Context, a engine.Account, ref engine.MsgRef) (string, error) {
	c, _, in, err := e.readable(ctx, a, ref.Peer)
	if err != nil {
		return "", err
	}
	res, err := c.API.ChannelsExportMessageLink(ctx, &tg.ChannelsExportMessageLinkRequest{Channel: in, ID: ref.ID})
	if err != nil {
		return "", classify(err)
	}
	return res.Link, nil
}

// Fetch re-reads messages by ID, one request per peer and hundred IDs.
func (e *Engine) Fetch(ctx context.Context, a engine.Account, refs []engine.MsgRef) ([]engine.Message, []engine.MsgRef, error) {
	var found []engine.Message
	var gone []engine.MsgRef
	byPeer := map[string][]int{}
	var order []string
	for _, r := range refs {
		if _, ok := byPeer[r.Peer]; !ok {
			order = append(order, r.Peer)
		}
		byPeer[r.Peer] = append(byPeer[r.Peer], r.ID)
	}
	for _, peer := range order {
		c, p, in, err := e.readable(ctx, a, peer)
		if err != nil {
			return nil, nil, err
		}
		for ids := byPeer[peer]; len(ids) > 0; {
			n := min(len(ids), 100)
			req := &tg.ChannelsGetMessagesRequest{Channel: in}
			for _, id := range ids[:n] {
				req.ID = append(req.ID, &tg.InputMessageID{ID: id})
			}
			res, err := c.API.ChannelsGetMessages(ctx, req)
			if err != nil {
				return nil, nil, classify(err)
			}
			list, err := messages(res)
			if err != nil {
				return nil, nil, err
			}
			got, err := c.convert(ctx, p, list)
			if err != nil {
				return nil, nil, err
			}
			have := map[int]bool{}
			for _, m := range got {
				have[m.Ref.ID] = true
			}
			found = append(found, got...)
			// An emptied or absent entry means the message is gone.
			for _, id := range ids[:n] {
				if !have[id] {
					gone = append(gone, engine.MsgRef{Peer: peer, ID: id})
				}
			}
			ids = ids[n:]
		}
	}
	return found, gone, nil
}
