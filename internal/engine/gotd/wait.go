package gotd

import (
	"strings"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
)

// changesIn is the key of a wait on any change in a chat, not only on a new
// message.
func changesIn(chat string) string { return "~" + chat }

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
