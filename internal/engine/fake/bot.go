package fake

import (
	"context"
	"fmt"
	"strings"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/botscript"
)

var _ engine.BotChat = (*Engine)(nil)

// BotChat returns the account's chat with the scripted bot, for tests that
// need to look behind the engine or slow the bot down.
func (e *Engine) BotChat(a engine.Account) *botscript.Chat {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.bots == nil {
		e.bots = map[engine.Account]*botscript.Chat{}
	}
	c := e.bots[a]
	if c == nil {
		c = botscript.NewChat(e.f.Now)
		e.bots[a] = c
	}
	return c
}

// bot checks the account and the name, and returns the chat.
func (e *Engine) bot(a engine.Account, op, bot string) (*botscript.Chat, error) {
	e.mu.Lock()
	err := e.gate(a, op)
	e.Calls[op+":"+bot]++
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if bot != botscript.Username {
		return nil, fmt.Errorf("%w: %s is not a bot", engine.ErrNotFound, bot)
	}
	return e.BotChat(a), nil
}

// ResolveBot implements engine.BotChat.
func (e *Engine) ResolveBot(_ context.Context, a engine.Account, username string) (engine.BotInfo, error) {
	if _, err := e.bot(a, "resolve_bot", strings.ToLower(username)); err != nil {
		return engine.BotInfo{}, err
	}
	return engine.BotInfo{ID: "user:7777", Username: botscript.Username, Title: botscript.Title}, nil
}

func chatMessage(m botscript.Message) engine.ChatMessage {
	out := engine.ChatMessage{ID: m.ID, Date: m.Date, Edited: m.Edited, Out: m.Out, Text: m.Text, Keyboard: m.Reply}
	for _, row := range m.Inline {
		var r []engine.Button
		for _, b := range row {
			btn := engine.Button{Text: b.Text, Kind: engine.ButtonCallback}
			if b.URL != "" {
				btn.Kind, btn.URL = engine.ButtonURL, b.URL
			}
			r = append(r, btn)
		}
		out.Buttons = append(out.Buttons, r)
	}
	out.Buttons = engine.Placed(out.Buttons)
	return out
}

// BotMessages implements engine.BotChat.
func (e *Engine) BotMessages(_ context.Context, a engine.Account, bot string, afterID, limit int) ([]engine.ChatMessage, error) {
	c, err := e.bot(a, "bot_messages", bot)
	if err != nil {
		return nil, err
	}
	var out []engine.ChatMessage
	for _, m := range c.Messages() {
		if m.ID > afterID {
			out = append(out, chatMessage(m))
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// SendToBot implements engine.BotChat.
func (e *Engine) SendToBot(_ context.Context, a engine.Account, bot string, id int64, text string) (int, error) {
	c, err := e.bot(a, "bot_send", bot)
	if err != nil {
		return 0, err
	}
	msgID, dup := c.Send(id, text)
	if dup {
		return 0, engine.ErrDuplicateSend
	}
	return msgID, nil
}

// StartBot implements engine.BotChat.
func (e *Engine) StartBot(_ context.Context, a engine.Account, bot string, id int64, param string) (int, error) {
	c, err := e.bot(a, "bot_start", bot)
	if err != nil {
		return 0, err
	}
	msgID, dup := c.Start(id, param)
	if dup {
		return 0, engine.ErrDuplicateSend
	}
	return msgID, nil
}

// FindButton implements engine.BotChat.
func (e *Engine) FindButton(_ context.Context, a engine.Account, bot string, msgID, row, col int, expect string) (engine.Button, error) {
	c, err := e.bot(a, "bot_button", bot)
	if err != nil {
		return engine.Button{}, err
	}
	for _, m := range c.Messages() {
		if m.ID != msgID || row < 0 || row >= len(m.Inline) || col < 0 || col >= len(m.Inline[row]) {
			continue
		}
		if b := m.Inline[row][col]; b.Text == expect && b.Data != "" {
			return engine.Button{Text: b.Text, Kind: engine.ButtonCallback, Digest: b.Data}, nil
		}
		return engine.Button{}, fmt.Errorf("%w: the button there is another", engine.ErrRejected)
	}
	return engine.Button{}, fmt.Errorf("%w: no such button on message %d", engine.ErrNotFound, msgID)
}

// PressButton implements engine.BotChat.
func (e *Engine) PressButton(_ context.Context, a engine.Account, bot string, msgID, row, col int, expect, digest string) (engine.CallbackAnswer, error) {
	c, err := e.bot(a, "bot_press", bot)
	if err != nil {
		return engine.CallbackAnswer{}, err
	}
	for _, m := range c.Messages() {
		if m.ID != msgID {
			continue
		}
		if row < 0 || row >= len(m.Inline) || col < 0 || col >= len(m.Inline[row]) {
			break
		}
		b := m.Inline[row][col]
		switch {
		case b.Text != expect:
			return engine.CallbackAnswer{}, fmt.Errorf("%w: the button there now reads %q", engine.ErrRejected, b.Text)
		case strings.HasPrefix(b.Data, engine.ApprovalPrefix):
			return engine.CallbackAnswer{}, engine.ErrReserved
		case digest != "" && digest != b.Data:
			return engine.CallbackAnswer{}, fmt.Errorf("%w: the button does something else now", engine.ErrRejected)
		case b.Data == "":
			return engine.CallbackAnswer{}, fmt.Errorf("%w: %q is not a callback button", engine.ErrRejected, b.Text)
		}
		ans, found := c.Press(msgID, b.Data)
		if !found {
			break
		}
		return engine.CallbackAnswer{Text: ans.Text, Alert: ans.Alert}, nil
	}
	return engine.CallbackAnswer{}, fmt.Errorf("%w: no such button on message %d", engine.ErrNotFound, msgID)
}

// WatchBot implements engine.BotChat: the channel receives on BotChanged.
func (e *Engine) WatchBot(_ context.Context, a engine.Account, bot string) (<-chan struct{}, func(), error) {
	if _, err := e.bot(a, "bot_watch", bot); err != nil {
		return nil, nil, err
	}
	ch := make(chan struct{}, 1)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.watches == nil {
		e.watches = map[chan struct{}]bool{}
	}
	e.watches[ch] = true
	return ch, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		delete(e.watches, ch)
	}, nil
}

// BotChanged tells every watch that a bot's chat changed.
func (e *Engine) BotChanged() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for ch := range e.watches {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
