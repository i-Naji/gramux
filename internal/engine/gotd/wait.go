package gotd

import (
	"context"
	"strings"
	"time"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
)

var _ engine.ChatWaiter = (*Engine)(nil)

// watch registers a wait on a chat. The channel receives when an update
// brings a new message there; stop ends the wait.
func (c *Client) watch(chat string) (news <-chan struct{}, stop func()) {
	ch := make(chan struct{}, 1)
	c.newsMu.Lock()
	if c.news == nil {
		c.news = map[string]map[chan struct{}]bool{}
	}
	if c.news[chat] == nil {
		c.news[chat] = map[chan struct{}]bool{}
	}
	c.news[chat][ch] = true
	c.newsMu.Unlock()
	return ch, func() {
		c.newsMu.Lock()
		delete(c.news[chat], ch)
		if len(c.news[chat]) == 0 {
			delete(c.news, chat)
		}
		c.newsMu.Unlock()
	}
}

// watchAll registers a wait on every chat: the channel receives each new
// message others write.
func (c *Client) watchAll() (news <-chan engine.FoundMessage, stop func()) {
	ch := make(chan engine.FoundMessage, 64)
	c.newsMu.Lock()
	if c.anyNews == nil {
		c.anyNews = map[chan engine.FoundMessage]bool{}
	}
	c.anyNews[ch] = true
	c.newsMu.Unlock()
	return ch, func() {
		c.newsMu.Lock()
		delete(c.anyNews, ch)
		c.newsMu.Unlock()
	}
}

// changesIn is the key of a wait on any change in a chat, not only on a new
// message.
func changesIn(chat string) string { return "~" + chat }

// WatchBot implements engine.BotChat from the account's update stream.
func (e *Engine) WatchBot(ctx context.Context, a engine.Account, bot string) (<-chan struct{}, func(), error) {
	c, b, _, err := e.botPeer(ctx, a, bot)
	if err != nil {
		return nil, nil, err
	}
	if c.Light {
		changes, stop := ticks()
		return changes, stop, nil
	}
	changes, stop := c.watch(changesIn(chatID(chats.Bot, b.ID)))
	return changes, stop, nil
}

// announce wakes the waits on the chats that updates brought something to,
// and hands what others wrote to the waits on every chat.
func (c *Client) announce(list []tg.UpdateClass, ents entities) {
	c.newsMu.Lock()
	defer c.newsMu.Unlock()
	if len(c.news) == 0 && len(c.anyNews) == 0 {
		return
	}
	wake := func(key string) {
		for ch := range c.news[key] {
			select {
			case ch <- struct{}{}:
			default: // already woken
			}
		}
	}
	for _, up := range list {
		var mc tg.MessageClass
		edit := false
		switch v := up.(type) {
		case *tg.UpdateNewMessage:
			mc = v.Message
		case *tg.UpdateNewChannelMessage:
			mc = v.Message
		case *tg.UpdateEditMessage:
			mc, edit = v.Message, true
		case *tg.UpdateEditChannelMessage:
			mc, edit = v.Message, true
		case *tg.UpdateDeleteMessages:
			// It names messages, not their chat: any private one.
			for key := range c.news {
				if strings.HasPrefix(key, changesIn("")) {
					wake(key)
				}
			}
			continue
		default:
			continue
		}
		m, ok := mc.(interface{ GetPeerID() tg.PeerClass })
		if !ok {
			continue
		}
		kind, id := space(m.GetPeerID())
		chat := chatID(kind, id)
		wake(changesIn(chat))
		if edit {
			continue
		}
		wake(chat)
		if cm, ok := ents.render(mc); ok && !cm.Out && len(c.anyNews) > 0 {
			f := engine.FoundMessage{Chat: chat, ChatMessage: cm}
			if ch := ents.describe(m.GetPeerID()); ch != nil {
				f.Chat, f.ChatTitle = chatID(ch.Kind, ch.PeerID), ch.Title
			}
			for ch := range c.anyNews {
				select {
				case ch <- f:
				default: // a wait that has its fill
				}
			}
		}
	}
}

// WaitMessages implements engine.ChatWaiter. It looks at the chat once,
// then again whenever the account's updates bring a message there, and
// every WaitLook in case an update was missed.
func (e *Engine) WaitMessages(ctx context.Context, a engine.Account, chatID string, afterID int, wait time.Duration) ([]engine.ChatMessage, int, error) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, wait+5*time.Second)
	defer cancel()
	c, _, err := e.target(ctx, a, chatID)
	if err != nil {
		return nil, 0, err
	}
	var news <-chan struct{}
	if !c.Light {
		var stop func()
		news, stop = c.watch(chatID)
		defer stop()
	}
	look := e.WaitLook
	if look <= 0 {
		look = 10 * time.Second
	}
	if c.Light {
		look = min(look, lightLook)
	}
	if afterID <= 0 {
		newest, err := e.ChatHistory(ctx, a, chatID, engine.HistoryQuery{Limit: 1})
		if err != nil {
			return nil, 0, err
		}
		for _, m := range newest.Messages {
			afterID = max(afterID, m.ID)
		}
	}
	if c.Light {

		waitCtx, stop := context.WithTimeout(ctx, wait-time.Since(started))
		defer stop()
		ms, last, err := c.poll(waitCtx, pollKey{chatID, afterID}, look, func(run context.Context) ([]engine.ChatMessage, error) {
			page, err := e.ChatHistory(run, a, chatID, engine.HistoryQuery{AfterID: afterID, Limit: 100})
			return page.Messages, err
		})
		if waitCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil && len(ms) == 0 && err == context.DeadlineExceeded {
			return []engine.ChatMessage{}, afterID, nil
		}
		return ms, last, err
	}

	end := time.NewTimer(wait - time.Since(started))
	defer end.Stop()
	for {
		page, err := e.ChatHistory(ctx, a, chatID, engine.HistoryQuery{AfterID: afterID, Limit: 100})
		if err != nil {
			return nil, afterID, err
		}
		ms := page.Messages
		if len(ms) > 0 {
			return ms, ms[len(ms)-1].ID, nil
		}
		again := time.NewTimer(look)
		select {
		case <-ctx.Done():
			again.Stop()
			return []engine.ChatMessage{}, afterID, engine.WaitOver(ctx)
		case <-end.C:
			again.Stop()
			return []engine.ChatMessage{}, afterID, nil

		case <-news:
		case <-again.C:
		}
		again.Stop()
	}
}
