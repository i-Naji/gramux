package gotd

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/i-Naji/gramux/internal/engine"
)

var _ engine.Threads = (*Engine)(nil)

// countOf is how many messages a reply says there are in all.
func countOf(res tg.MessagesMessagesClass) int {
	switch v := res.(type) {
	case *tg.MessagesChannelMessages:
		return v.Count
	case *tg.MessagesMessagesSlice:
		return v.Count
	case *tg.MessagesMessages:
		return len(v.Messages)
	}
	return 0
}

// Thread implements engine.Threads with messages.getReplies. Asked about a
// channel's post, Telegram answers with messages of the discussion group.
func (e *Engine) Thread(ctx context.Context, a engine.Account, chat string, rootID int, q engine.HistoryQuery) (engine.Thread, error) {
	c, in, err := e.target(ctx, a, chat)
	if err != nil {
		return engine.Thread{}, err
	}
	res, err := c.API.MessagesGetReplies(ctx, &tg.MessagesGetRepliesRequest{
		Peer: in, MsgID: rootID, OffsetID: q.BeforeID, MinID: q.AfterID, Limit: pageOf(q.Limit),
	})
	if tgerr.Is(err, "MSG_ID_INVALID") {
		// Also said of a message that is there and takes no answers.
		ns, id, _ := ParseChatID(chat)
		if _, err := c.chatMessage(ctx, ns, id, rootID); err != nil {
			return engine.Thread{}, err
		}
		return engine.Thread{Chat: chat, Messages: []engine.ChatMessage{}}, nil
	}
	if err != nil {
		return engine.Thread{}, classify(err)
	}
	ms, ents := rendered(res)
	if err := c.remember(ctx, ents); err != nil {
		return engine.Thread{}, err
	}
	slices.Reverse(ms)
	out := engine.Thread{Chat: chat, Messages: ms, Count: countOf(res)}
	if raw, _ := messages(res); len(raw) > 0 {
		if m, ok := raw[0].(interface{ GetPeerID() tg.PeerClass }); ok {
			kind, id := space(m.GetPeerID())
			out.Chat = chatID(kind, id)
		}
	}
	return out, nil
}

// topicPlace is where a list of topics goes on: after the topic whose last
// message has this date and ID.
type topicPlace struct{ date, msg, topic int }

func (p topicPlace) String() string { return fmt.Sprintf("%d/%d/%d", p.date, p.msg, p.topic) }

func parseTopicPlace(cursor string) (p topicPlace, err error) {
	if cursor == "" {
		return p, nil
	}
	bad := fmt.Errorf("%w: %q", engine.ErrUnknownCursor, cursor)
	parts := strings.Split(cursor, "/")
	if len(parts) != 3 {
		return p, bad
	}
	for i, to := range []*int{&p.date, &p.msg, &p.topic} {
		if *to, err = strconv.Atoi(parts[i]); err != nil || *to <= 0 {
			return p, bad
		}
	}
	return p, nil
}

// Topics implements engine.Threads with messages.getForumTopics.
func (e *Engine) Topics(ctx context.Context, a engine.Account, chat, text, cursor string, limit int) (engine.TopicPage, error) {
	from, err := parseTopicPlace(cursor)
	if err != nil {
		return engine.TopicPage{}, err
	}
	c, in, err := e.target(ctx, a, chat)
	if err != nil {
		return engine.TopicPage{}, err
	}
	req := &tg.MessagesGetForumTopicsRequest{Peer: in, OffsetDate: from.date, OffsetID: from.msg, OffsetTopic: from.topic, Limit: pageOf(limit)}
	if text != "" {
		req.SetQ(text)
	}
	res, err := c.API.MessagesGetForumTopics(ctx, req)
	if tgerr.Is(err, "CHANNEL_INVALID", "PEER_ID_INVALID") {
		// The chat is known by now: Telegram means that it has no topics.
		return engine.TopicPage{}, refusal(engine.ErrRejected, err)
	}
	if err != nil {
		return engine.TopicPage{}, classify(err)
	}
	if err := c.remember(ctx, index(res.Users, res.Chats)); err != nil {
		return engine.TopicPage{}, err
	}
	dates := messageDates(res.Messages)
	page := engine.TopicPage{Topics: []engine.Topic{}, Count: res.Count}
	last := from
	for _, tc := range res.Topics {
		t, ok := tc.(*tg.ForumTopic)
		if !ok {
			continue // deleted
		}
		last = topicPlace{date: dates[t.TopMessage], msg: t.TopMessage, topic: t.ID}
		out := engine.Topic{ID: t.ID, Title: t.Title, Unread: t.UnreadCount, Mentions: t.UnreadMentionsCount,
			LastMessageID: t.TopMessage, LastReadID: t.ReadInboxMaxID, Pinned: t.Pinned, Closed: t.Closed}
		if last.date > 0 {
			out.LastDate = time.Unix(int64(last.date), 0).UTC()
		}
		page.Topics = append(page.Topics, out)
	}
	// A page can be short for other reasons than being the last, so the
	// end is where a page leads nowhere new.
	if last != from && last.date > 0 {
		page.Next = last.String()
	}
	return page, nil
}

// messageDates is the date of each message, by ID.
func messageDates(list []tg.MessageClass) map[int]int {
	out := make(map[int]int, len(list))
	for _, mc := range list {
		switch m := mc.(type) {
		case *tg.Message:
			out[m.ID] = m.Date
		case *tg.MessageService:
			out[m.ID] = m.Date
		}
	}
	return out
}

// MarkTopicRead implements engine.Threads with messages.readDiscussion.
func (e *Engine) MarkTopicRead(ctx context.Context, a engine.Account, chat string, topicID, upToID int) error {
	c, in, err := e.target(ctx, a, chat)
	if err != nil {
		return err
	}
	_, err = c.API.MessagesReadDiscussion(ctx, &tg.MessagesReadDiscussionRequest{Peer: in, MsgID: topicID, ReadMaxID: upToID})
	return classify(err)
}
