package fake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/format"
)

// sentMessage is a message the account sent to a chat of the list.
type sentMessage struct {
	chat, text string
	edits      int
}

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
	e.sent[e.chatSink[id]] = sentMessage{chat: chatID, text: text}
	e.LastReply, e.LastOptions = o.ReplyTo, o
	e.Calls["send_to:"+chatID]++
	if e.loseSend > 0 {
		e.loseSend--
		return 0, errors.New("connection reset")
	}
	return e.chatSink[id], nil
}

// TextOf is the text of a message the account sent; "" once deleted.
func (e *Engine) TextOf(msgID int) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sent[msgID].text
}

// own reports whether every message is one the account sent to the chat.
func (e *Engine) own(chatID string, ids ...int) bool {
	for _, id := range ids {
		if m, ok := e.sent[id]; !ok || m.chat != chatID {
			return false
		}
	}
	return true
}

// EditMessage implements engine.MessageEditor for messages the account sent.
func (e *Engine) EditMessage(_ context.Context, a engine.Account, chatID string, msgID int, text string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "edit"); err != nil {
		return err
	}
	if !e.own(chatID, msgID) {
		return fmt.Errorf("%w: not the account's message", engine.ErrRejected)
	}
	e.sent[msgID] = sentMessage{chatID, text, e.sent[msgID].edits + 1}
	return nil
}

// DeleteMessages implements engine.MessageEditor for messages the account
// sent: all of them, or none.
func (e *Engine) DeleteMessages(_ context.Context, a engine.Account, chatID string, ids []int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "delete"); err != nil {
		return err
	}
	if !e.own(chatID, ids...) {
		return fmt.Errorf("%w: not the account's messages", engine.ErrRejected)
	}
	for _, id := range ids {
		delete(e.sent, id)
	}
	return nil
}

// MessagesByID implements engine.MessageEditor for what the account sent, the
// chat with Alice, and ChatMessages.
func (e *Engine) MessagesByID(_ context.Context, a engine.Account, chatID string, ids []int) ([]engine.ChatMessage, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.inList(a, "messages_by_id", chatID); err != nil {
		return nil, err
	}
	all := e.ChatMessages[chatID]
	if len(all) == 0 && chatID == "user:501" {
		all = e.alice()
	}
	var out []engine.ChatMessage
	for _, id := range ids {
		i := slices.IndexFunc(all, func(m engine.ChatMessage) bool { return m.ID == id })
		m := engine.ChatMessage{}
		switch sent, ok := e.sent[id]; {
		case i >= 0:
			m = all[i]
		case ok && sent.chat == chatID:
			m = engine.ChatMessage{ID: id, Out: true, Text: sent.text, Date: e.f.Now}
			if sent.edits > 0 {
				m.Edited = e.f.Now.Add(time.Duration(sent.edits) * time.Minute)
			}
		default:
			return nil, fmt.Errorf("%w: no message %d in %s", engine.ErrNotFound, id, chatID)
		}
		if m.Digest == "" {
			m.Digest = fmt.Sprint(m.Text, m.Media, m.Links, m.Buttons)
		}
		out = append(out, m)
	}
	return out, nil
}

// Forward implements engine.MessageEditor between chats of the list.
func (e *Engine) Forward(_ context.Context, a engine.Account, fromChat string, ids []int, toChat string, firstID int64) ([]int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "forward"); err != nil {
		return nil, err
	}
	if !e.listed(fromChat) || !e.listed(toChat) {
		return nil, fmt.Errorf("%w: not in the chat list", engine.ErrNotFound)
	}
	if e.chatSink == nil {
		e.chatSink = map[int64]int{}
		e.sent = map[int]sentMessage{}
	}
	for i := range ids {
		if _, dup := e.chatSink[firstID+int64(i)]; dup {
			return nil, engine.ErrDuplicateSend
		}
	}
	out := make([]int, len(ids))
	for i, id := range ids {
		out[i] = 7000 + len(e.chatSink)
		e.chatSink[firstID+int64(i)] = out[i]
		e.sent[out[i]] = sentMessage{chat: toChat, text: "forwarded " + strconv.Itoa(id)}
	}
	e.Calls["forward:"+toChat]++
	if e.loseSend > 0 {
		e.loseSend--
		return nil, errors.New("connection reset")
	}
	return out, nil
}

// React implements engine.MessageEditor; Telegram's set of reactions here
// leaves out the unicorn.
func (e *Engine) React(_ context.Context, a engine.Account, chatID string, msgID int, emoji string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "react"); err != nil {
		return err
	}
	if emoji == "🦄" {
		return fmt.Errorf("%w: REACTION_INVALID", engine.ErrRejected)
	}
	e.LastReaction = chatID + " " + strconv.Itoa(msgID) + " " + emoji
	return nil
}

// SentTo is how many messages went to a chat.
func (e *Engine) SentTo(chatID string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.Calls["send_to:"+chatID]
}

// LoseNextSendAnswer applies the next send to a chat and loses its answer.
func (e *Engine) LoseNextSendAnswer() { e.LoseSendAnswers(1) }

// LoseSendAnswers loses the answers of the next n attempts to send to a
// chat; the first is applied.
func (e *Engine) LoseSendAnswers(n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.loseSend = n
}

// Pin implements engine.ChatExtras; LastPin records it.
func (e *Engine) Pin(_ context.Context, a engine.Account, chatID string, msgID int, unpin bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.inList(a, "pin", chatID); err != nil {
		return err
	}
	if e.pins == nil {
		e.pins = map[string][]int{}
	}
	how := "pin"
	if unpin {
		how = "unpin"
		kept := []int{}
		for _, id := range e.pins[chatID] {
			if id != msgID {
				kept = append(kept, id)
			}
		}
		e.pins[chatID] = kept
	} else {
		e.pins[chatID] = append([]int{msgID}, e.pins[chatID]...)
	}
	e.LastPin = chatID + " " + strconv.Itoa(msgID) + " " + how
	return nil
}

// SendPoll implements engine.ChatExtras once per identifier.
func (e *Engine) SendPoll(_ context.Context, a engine.Account, chatID string, id int64, p engine.OutPoll, o engine.SendOptions) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.inList(a, "poll", chatID); err != nil {
		return 0, err
	}
	if e.chatSink == nil {
		e.chatSink = map[int64]int{}
		e.sent = map[int]sentMessage{}
	}
	if _, dup := e.chatSink[id]; dup {
		return 0, engine.ErrDuplicateSend
	}
	e.chatSink[id] = 7000 + len(e.chatSink)
	e.sent[e.chatSink[id]] = sentMessage{chat: chatID, text: p.Question}
	e.LastPoll, e.LastOptions = p, o
	e.Calls["poll:"+chatID]++
	return e.chatSink[id], nil
}

// Vote implements engine.ChatExtras for polls of two answers.
func (e *Engine) Vote(_ context.Context, a engine.Account, chatID string, msgID int, options []int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.inList(a, "vote", chatID); err != nil {
		return err
	}
	for _, o := range options {
		if o > 1 {
			return fmt.Errorf("%w: no answer %d", engine.ErrRejected, o)
		}
	}
	e.LastVote = fmt.Sprintf("%s %v", chatID, options)
	return nil
}

// EditFormatted is EditMessage with formatting; LastEntities records it.
func (e *Engine) EditFormatted(ctx context.Context, a engine.Account, chatID string, msgID int, text string, ents []format.Entity) error {
	if err := e.EditMessage(ctx, a, chatID, msgID, text); err != nil {
		return err
	}
	e.mu.Lock()
	e.LastEntities = ents
	e.mu.Unlock()
	return nil
}

// LastSentID is the id of the newest message sent to a chat, or 0.
func (e *Engine) LastSentID(chatID string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	last := 0
	for id, m := range e.sent {
		if m.chat == chatID && id > last {
			last = id
		}
	}
	return last
}
