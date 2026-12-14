package app

import (
	"context"
	"time"

	"github.com/i-Naji/gramux/internal/policy"
)

// Waits for new messages in a chat, in seconds. The longest stays inside
// the HTTP server's write timeout of a minute.
const (
	DefaultChatWait = 30
	MaxChatWait     = 50
)

// WaitQuery waits for messages newer than AfterID; 0 waits for the next
// message from now.
type WaitQuery struct {
	AfterID     int `json:"after_id,omitempty"`
	WaitSeconds int `json:"wait_seconds,omitempty"`
}

// WaitView is what arrived, oldest first. Pass NewestID as after_id to wait
// again from where this wait ended.
type WaitView struct {
	Chat     string        `json:"chat"`
	Messages []ChatMessage `json:"messages"`
	NewestID int           `json:"newest_id"`
	TimedOut bool          `json:"timed_out"`
}

// ChatWait waits until a chat of the read list has a message newer than
// AfterID, or the wait is over. It ends as soon as the account's updates
// bring one; it sends nothing and marks nothing as read.
func (s *Service) ChatWait(ctx context.Context, g policy.Grant, account, chat string, q WaitQuery) (view WaitView, err error) {
	c, err := s.enter("chat wait", g, account, chat)
	a := c.a
	defer func() {
		c.done(err, "chat", chat, "messages", len(view.Messages), "timed_out", view.TimedOut)
	}()
	if err != nil {
		return WaitView{}, err
	}
	switch {
	case q.AfterID < 0:
		return WaitView{}, bad("after_id", "must not be negative")
	case q.WaitSeconds < 0:
		return WaitView{}, bad("wait_seconds", "must not be negative")
	}
	seconds := size(q.WaitSeconds, DefaultChatWait, MaxChatWait)
	ms, newest, err := s.source(a).WaitMessages(ctx, a, chat, q.AfterID, time.Duration(seconds)*time.Second)
	if err == nil {
		err = s.stillAsked(ctx) // what came meanwhile is not for one that ended
	}
	if err != nil {
		return WaitView{}, err
	}
	return WaitView{Chat: chat, Messages: chatMessages(ms), NewestID: newest, TimedOut: len(ms) == 0}, nil
}
