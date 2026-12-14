package gotd

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
)

var _ engine.ChatSearcher = (*Engine)(nil)

// SearchChat implements engine.ChatSearcher with messages.search.
func (e *Engine) SearchChat(ctx context.Context, a engine.Account, chatID string, q engine.SearchQuery) ([]engine.ChatMessage, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return nil, err
	}
	req := &tg.MessagesSearchRequest{
		Peer: in, Q: q.Text, Filter: messagesFilter(q.Filter), OffsetID: q.BeforeID, Limit: pageOf(q.Limit),
		MinDate: unixTime(q.Since), MaxDate: unixTime(q.Until),
	}
	if q.From != "" {
		_, id, err := ParseChatID(q.From)
		if err != nil {
			return nil, err
		}
		from, known, err := c.chatInput(ctx, chats.User, id)
		if err != nil {
			return nil, err
		}
		if !known {
			return nil, fmt.Errorf("%w: %s has not been seen by this account yet; read a chat they wrote in first", engine.ErrRejected, q.From)
		}
		req.SetFromID(from)
	}
	res, err := c.API.MessagesSearch(ctx, req)
	if err != nil {
		return nil, classify(err)
	}
	out, _ := rendered(res)
	return out, nil
}

func pageOf(limit int) int {
	if limit <= 0 || limit > 100 {
		return 100
	}
	return limit
}

// SearchAll implements engine.ChatSearcher with messages.searchGlobal. Its
// cursor is the date, chat and ID of the last message of a page, where
// Telegram continues from.
func (e *Engine) SearchAll(ctx context.Context, a engine.Account, q engine.GlobalQuery) (engine.GlobalPage, error) {
	req := &tg.MessagesSearchGlobalRequest{
		Q: q.Text, Filter: messagesFilter(q.Filter), OffsetPeer: &tg.InputPeerEmpty{}, Limit: pageOf(q.Limit),
		MinDate: unixTime(q.Since), MaxDate: unixTime(q.Until),
	}
	switch q.Kind {
	case "user":
		req.SetUsersOnly(true)
	case "group":
		req.SetGroupsOnly(true)
	case "channel":
		req.SetBroadcastsOnly(true)
	}
	from, err := parsePlace(q.Cursor)
	if err != nil {
		return engine.GlobalPage{}, err
	}
	c, err := e.client(ctx, a)
	if err != nil {
		return engine.GlobalPage{}, err
	}
	if from.id > 0 {
		req.OffsetRate, req.OffsetID = from.date, from.id
		if in := c.offsetPeer(ctx, from); in != nil {
			req.OffsetPeer = in
		}
	}
	res, err := c.API.MessagesSearchGlobal(ctx, req)
	if err != nil {
		return engine.GlobalPage{}, classify(err)
	}
	return c.foundPage(ctx, res, req.Limit)
}

// place is where a list that Telegram pages by date, message and chat goes
// on. Its text is the cursor callers pass back.
type place struct {
	date, id int
	chat     string
}

func (p place) String() string { return strconv.Itoa(p.date) + "/" + p.chat + "/" + strconv.Itoa(p.id) }

// parsePlace reads a cursor; no cursor is the zero place.
func parsePlace(cursor string) (place, error) {
	if cursor == "" {
		return place{}, nil
	}
	bad := fmt.Errorf("%w: %q", engine.ErrUnknownCursor, cursor)
	parts := strings.Split(cursor, "/")
	if len(parts) != 3 {
		return place{}, bad
	}
	date, err1 := strconv.Atoi(parts[0])
	id, err2 := strconv.Atoi(parts[2])
	if _, _, err := ParseChatID(parts[1]); err != nil || err1 != nil || err2 != nil || date <= 0 || id <= 0 {
		return place{}, bad
	}
	return place{date: date, id: id, chat: parts[1]}, nil
}

// offsetPeer addresses the chat of a place, or is nil when the account does
// not know it.
func (c *Client) offsetPeer(ctx context.Context, p place) tg.InputPeerClass {
	ns, id, err := ParseChatID(p.chat)
	if err != nil {
		return nil
	}
	in, ok, err := c.chatInput(ctx, kindOf(ns), id)
	if err != nil || !ok {
		return nil
	}
	return in
}

// foundPage turns a reply with messages of several chats into a page, with
// the place the next one goes on from when this one is full.
func (c *Client) foundPage(ctx context.Context, res tg.MessagesMessagesClass, limit int) (engine.GlobalPage, error) {
	raw, _ := messages(res)
	_, ents := rendered(res)
	if err := c.remember(ctx, ents); err != nil {
		return engine.GlobalPage{}, err
	}
	page := engine.GlobalPage{Messages: make([]engine.FoundMessage, 0, len(raw))}
	var last *tg.Message
	for _, mc := range raw {
		cm, ok := ents.render(mc)
		peer, hasPeer := mc.(interface{ GetPeerID() tg.PeerClass })
		if !ok || !hasPeer {
			continue
		}
		kind, id := space(peer.GetPeerID())
		f := engine.FoundMessage{Chat: chatID(kind, id), ChatMessage: cm}
		if ch := ents.describe(peer.GetPeerID()); ch != nil {
			f.Chat, f.ChatTitle = chatID(ch.Kind, ch.PeerID), ch.Title
			if ch.Username != "" && (ch.Kind == chats.Channel || ch.Kind == chats.Supergroup) {
				f.Link = "https://t.me/" + ch.Username + "/" + strconv.Itoa(cm.ID)
			}
		}
		page.Messages = append(page.Messages, f)
		if v, ok := mc.(*tg.Message); ok {
			last = v
		}
	}
	if len(raw) >= limit && last != nil {
		kind, id := space(last.PeerID)
		next := place{date: last.Date, id: last.ID, chat: chatID(kind, id)}
		if s, ok := res.(*tg.MessagesMessagesSlice); ok {
			if rate, ok := s.GetNextRate(); ok && rate > 0 {
				next.date = rate
			}
		}
		page.Next = next.String()
	}
	return page, nil
}

// unixTime is a time as Telegram takes it in a date bound: 0 for none.
func unixTime(t time.Time) int {
	if t.IsZero() {
		return 0
	}
	return int(t.Unix())
}

// messagesFilter is Telegram's filter for an engine.SearchFilters key.
func messagesFilter(name string) tg.MessagesFilterClass {
	switch name {
	case "photo":
		return &tg.InputMessagesFilterPhotos{}
	case "video":
		return &tg.InputMessagesFilterVideo{}
	case "voice":
		return &tg.InputMessagesFilterVoice{}
	case "round":
		return &tg.InputMessagesFilterRoundVideo{}
	case "file":
		return &tg.InputMessagesFilterDocument{}
	case "link":
		return &tg.InputMessagesFilterURL{}
	case "music":
		return &tg.InputMessagesFilterMusic{}
	case "gif":
		return &tg.InputMessagesFilterGif{}
	case "mentions":
		return &tg.InputMessagesFilterMyMentions{}
	case "pinned":
		return &tg.InputMessagesFilterPinned{}
	}
	return &tg.InputMessagesFilterEmpty{}
}

func (e *Engine) Search(ctx context.Context, a engine.Account, peer, term string) ([]engine.Message, error) {
	c, p, in, err := e.readable(ctx, a, peer)
	if err != nil {
		return nil, err
	}
	res, err := c.API.MessagesSearch(ctx, &tg.MessagesSearchRequest{
		Peer: asPeer(in), Q: term, Filter: &tg.InputMessagesFilterEmpty{}, Limit: 100,
	})
	if err != nil {
		return nil, classify(err)
	}
	list, err := messages(res)
	if err != nil {
		return nil, err
	}
	return c.convert(ctx, p, list)
}
