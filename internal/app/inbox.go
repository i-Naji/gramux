package app

import (
	"context"
	"errors"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/recovery"

	"golang.org/x/sync/errgroup"
)

// ScopeMark allows marking the chats on the grant's ReadChats list as read
// or unread. Marking as read sends read receipts.
const ScopeMark = "mark"

// Sizes of the inbox.
const (
	InboxChats      = 10
	MaxInboxChats   = 50
	InboxPerChat    = 10
	MaxInboxPerChat = 50
)

// InboxQuery selects the inbox: at most Chats unread chats, each with at
// most PerChat of its unread messages. Muted and archived chats are left
// out unless asked for.
type InboxQuery struct {
	Chats    int  `json:"chats,omitempty"`
	PerChat  int  `json:"per_chat,omitempty"`
	Muted    bool `json:"muted,omitempty"`
	Archived bool `json:"archived,omitempty"`
}

// InboxChat is an unread chat. Readable says whether the grant may read
// it: only then are its messages shown. More is how many unread messages
// are not shown. Error, when set, is the code of a failed read of this
// chat; the others are still shown.
type InboxChat struct {
	engine.Chat
	Readable bool          `json:"readable"`
	Messages []ChatMessage `json:"messages,omitempty"`
	More     int           `json:"more,omitempty"`
	// MentionedIn are the messages with unread mentions of the account,
	// which can be further back than Messages goes.
	MentionedIn []ChatMessage `json:"mentioned_in,omitempty"`
	Error       string        `json:"error,omitempty"`
}

// InboxView is the inbox, in the chat list's order.
type InboxView struct {
	Chats []InboxChat `json:"chats"`
}

func size(asked, byDefault, most int) int {
	if asked == 0 {
		return byDefault
	}
	return min(asked, most)
}

// inboxReads is how many chats the inbox reads at once.
const inboxReads = 3

// Inbox returns the unread chats of the account with the messages others
// wrote since the account last read each one. It reads each listed chat
// from Telegram, marks nothing as read and keeps nothing.
func (s *Service) Inbox(ctx context.Context, g Grant, account string, q InboxQuery) (view InboxView, err error) {
	c, err := s.enter("inbox", g, account, "")
	g = c.g
	a := c.a
	defer func() {
		c.done(err, "chats", len(view.Chats))
	}()
	if err != nil {
		return InboxView{}, err
	}
	if !c.g.Can(ScopeRead) {
		return InboxView{}, ErrForbidden
	}
	switch {
	case q.Chats < 0:
		return InboxView{}, bad("chats", "must not be negative")
	case q.PerChat < 0:
		return InboxView{}, bad("per_chat", "must not be negative")
	}
	ask := engine.ChatQuery{Unread: true, Archived: q.Archived, Limit: size(q.Chats, InboxChats, MaxInboxChats)}
	if !q.Muted {
		ask.NotMutedAt = s.Now()
	}
	page, err := s.Chats.Chats(ctx, a, ask)
	if err != nil {
		return InboxView{}, err
	}
	per := size(q.PerChat, InboxPerChat, MaxInboxPerChat)
	view.Chats = make([]InboxChat, len(page.Chats))
	var group errgroup.Group
	group.SetLimit(inboxReads)
	for i, ch := range page.Chats {
		in := &view.Chats[i]
		in.Chat, in.Readable = ch, g.readable(ch.ID)
		if !in.Readable {
			continue
		}
		group.Go(func() error {
			err := recovery.Do(s.Log, "inbox", func() error {
				page, err := s.Chats.ChatHistory(ctx, a, ch.ID, engine.HistoryQuery{AfterID: ch.LastReadID, Limit: per})
				for _, m := range page.Messages {
					if !m.Out {
						in.Messages = append(in.Messages, m)
					}
				}
				in.More = max(0, ch.Unread-len(in.Messages))
				if err == nil && ch.Mentions > 0 {
					in.MentionedIn, err = s.Chats.Unseen(ctx, a, ch.ID, engine.UnseenMentions, per)
				}
				return err
			})
			if err != nil {
				in.Error = Code(err)
			}
			return nil
		})
	}
	// A chat that fails says so in its place, so this is none of theirs.
	if err := errors.Join(group.Wait(), ctx.Err()); err != nil {
		return InboxView{}, err
	}
	return view, nil
}

// MarkRequest says how to mark a chat: "read", up to UpToID when it is
// set, or only the topic TopicID up to it; "unread"; or "mentions_read" or
// "reactions_read", which clears those the account has not seen.
type MarkRequest struct {
	As      string `json:"as"`
	UpToID  int    `json:"up_to_id,omitempty"`
	TopicID int    `json:"topic_id,omitempty"`
}

// Marked is a chat marked.
type Marked struct {
	Chat string `json:"chat"`
	MarkRequest
}

// ChatMark marks a chat of the read list as read or unread, as the owner
// does in their own app. Marking as read tells the other side its messages
// were read.
func (s *Service) ChatMark(ctx context.Context, g Grant, account, chat string, in MarkRequest) (res Marked, err error) {
	c, err := s.enter("chat mark", g, account, chat)
	a := c.a
	defer func() {
		c.done(err, "chat", chat, "as", in.As, "up_to", in.UpToID, "topic", in.TopicID)
	}()
	if err != nil {
		return Marked{}, err
	}
	switch {
	case in.As != "read" && in.As != "unread" && in.As != "mentions_read" && in.As != "reactions_read":
		return Marked{}, bad("as", "is read, unread, mentions_read or reactions_read")
	case in.UpToID < 0:
		return Marked{}, bad("up_to_id", "must not be negative")
	case in.TopicID < 0:
		return Marked{}, bad("topic_id", "must not be negative")
	case in.As != "read" && in.UpToID != 0:
		return Marked{}, bad("up_to_id", "goes with read only")
	case in.As != "read" && in.TopicID != 0:
		return Marked{}, bad("topic_id", "goes with read only")
	case in.TopicID != 0 && in.UpToID == 0:
		return Marked{}, bad("up_to_id", "is required with topic_id: the topic's last_message_id, or an earlier one")
	}
	if in.As == "read" || in.As == "unread" {
		if err := s.checkKinds(ctx, g, a, func(f engine.Folder) bool { return f.ExcludeRead }); err != nil {
			return Marked{}, err
		}
	}
	if _, err := s.gate(ctx, c, in, ""); err != nil {
		return Marked{}, err
	}
	switch {
	case in.TopicID != 0:
		err = s.Chats.MarkTopicRead(ctx, a, chat, in.TopicID, in.UpToID)
	case in.As == "read":
		err = s.Chats.MarkRead(ctx, a, chat, in.UpToID)
	case in.As == "unread":
		err = s.Chats.MarkUnread(ctx, a, chat)
	case in.As == "mentions_read":
		err = s.Chats.ClearUnseen(ctx, a, chat, engine.UnseenMentions)
	default:
		err = s.Chats.ClearUnseen(ctx, a, chat, engine.UnseenReactions)
	}
	if err != nil {
		return Marked{}, err
	}
	return Marked{Chat: chat, MarkRequest: in}, nil
}
