package fake

import (
	"context"
	"errors"
	"fmt"

	"github.com/i-Naji/gramux/internal/engine"
)

// sentMessage is a message the account sent to a chat of the list.
type sentMessage struct{}

// SendTo implements engine.ChatSender for the chats of the fixture's list.
func (e *Engine) SendTo(_ context.Context, a engine.Account, chatID string, id int64, text string, o engine.SendOptions) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "send_to"); err != nil {
		return 0, err
	}
	if !e.listed(chatID) {
		return 0, fmt.Errorf("%w: %s is not in the chat list", engine.ErrNotFound, chatID)
	}
	if e.chatSink == nil {
		e.chatSink = map[int64]int{}
		e.sent = map[int]sentMessage{}
	}
	if _, dup := e.chatSink[id]; dup {
		if e.loseSend > 0 {
			e.loseSend--
			return 0, errors.New("connection reset")
		}
		return 0, engine.ErrDuplicateSend
	}
	e.chatSink[id] = 7000 + len(e.chatSink)
	e.sent[e.chatSink[id]] = sentMessage{}
	e.LastReply, e.LastOptions = o.ReplyTo, o
	e.Calls["send_to:"+chatID]++
	if e.loseSend > 0 {
		e.loseSend--
		return 0, errors.New("connection reset")
	}
	return e.chatSink[id], nil
}
