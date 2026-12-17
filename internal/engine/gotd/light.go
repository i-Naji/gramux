package gotd

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
)

// A light account runs functions and does nothing else. It is for an
// authorization that an app is using at the same time: the app follows the
// account, so this side asks for no updates, keeps no chat list and makes no
// request until a function needs one. What a normal account learns from
// updates, a light one looks up.

const (
	// lightList is how many of the newest chats one look at the list gives.
	lightList = 100
	// lightAgain is how long a chat that was not among them is taken as
	// not there.
	lightAgain = time.Minute
	// lightLook is how often a wait reads its chat.
	lightLook = 500 * time.Millisecond
)

// glance reads the newest chats of the main list or the archive with one
// request, and stores what is needed to address them.
func (c *Client) glance(ctx context.Context, folder int) ([]chats.Chat, error) {
	req := &tg.MessagesGetDialogsRequest{OffsetPeer: &tg.InputPeerEmpty{}, Limit: lightList}
	req.SetFolderID(folder)
	res, err := c.API.MessagesGetDialogs(ctx, req)
	if err != nil {
		return nil, classify(err)
	}
	v, ok := res.(interface {
		GetDialogs() []tg.DialogClass
		GetMessages() []tg.MessageClass
		GetUsers() []tg.UserClass
		GetChats() []tg.ChatClass
	})
	if !ok {
		return nil, fmt.Errorf("gotd: unexpected chat list %T", res)
	}
	ents := index(v.GetUsers(), v.GetChats())
	if err := c.remember(ctx, ents); err != nil {
		return nil, err
	}
	list, _, _, _ := described(v.GetDialogs(), v.GetMessages(), ents)
	for i := range list {
		list[i].Folder = folder
	}
	snapshot := make(map[string]chats.Chat, len(list))
	for _, ch := range list {
		snapshot[chatID(ch.Kind, ch.PeerID)] = ch
	}
	c.recentMu.Lock()
	c.recent[folder] = snapshot
	for key := range snapshot {
		delete(c.recent[1-folder], key)
	}
	c.recentMu.Unlock()
	return list, nil
}

// known runs find, and for a light account looks at the chat list once and
// runs it again when it finds nothing.
func (c *Client) known(ctx context.Context, find func() (bool, error)) (bool, error) {
	ok, err := find()
	if err != nil || ok || !c.Light || c.Chats == nil {
		return ok, err
	}
	c.glanceMu.Lock()
	defer c.glanceMu.Unlock()
	if time.Since(c.glanced) >= lightAgain {
		if _, err := c.glance(ctx, 0); err != nil {
			return false, err
		}
		c.glanced = time.Now()
	}
	return find()
}

// lightChats is the chat list of a light account: the newest chats, as
// Telegram has them now.
func (c *Client) lightChats(ctx context.Context, q engine.ChatQuery) (engine.ChatPage, error) {
	list, err := c.glance(ctx, 0)
	if err != nil {
		return engine.ChatPage{}, err
	}
	if q.Archived {
		archive, err := c.glance(ctx, 1)
		if err != nil {
			return engine.ChatPage{}, err
		}
		list = append(list, archive...)
	}
	slices.SortStableFunc(list, func(a, b chats.Chat) int {
		if a.Pinned != b.Pinned {
			return cmp.Compare(btoi(b.Pinned), btoi(a.Pinned))
		}
		return b.TopDate.Compare(a.TopDate)
	})
	page := engine.ChatPage{Chats: []engine.Chat{}, Counts: map[string]int{}, Updated: time.Now().UTC(), Partial: true}
	for _, ch := range list {
		unread := ch.Unread > 0 || ch.Marked
		page.Counts[ch.Kind]++
		page.Counts["all"]++
		page.Counts["unread"] += btoi(unread)
		page.Counts["archived"] += btoi(ch.Folder == 1)
		if (q.Kind != "" && ch.Kind != q.Kind) || (q.Unread && !unread) || (q.Limit > 0 && len(page.Chats) == q.Limit) ||
			(!q.NotMutedAt.IsZero() && ch.MutedUntil.After(q.NotMutedAt)) {
			continue
		}
		page.Chats = append(page.Chats, listed(ch))
	}
	return page, nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ticks stands in for the update stream: it says every lightLook that
// something may have changed.
func ticks() (changes <-chan struct{}, stop func()) {
	ch, done := make(chan struct{}, 1), make(chan struct{})
	go func() {
		interval := lightLook
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				interval = min(interval*2, 5*time.Second)
				t.Reset(interval)
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		}
	}()
	return ch, func() { close(done) }
}

// cachedChat looks up only the last page per folder on light connections.
func (c *Client) cachedChat(ctx context.Context, kind string, id int64) (chats.Chat, bool, error) {
	if !c.Light {
		return c.Chats.Get(ctx, c.UserID, kind, id)
	}
	c.recentMu.RLock()
	defer c.recentMu.RUnlock()
	key := chatID(kind, id)
	for _, page := range c.recent {
		if ch, ok := page[key]; ok {
			return ch, true, nil
		}
	}
	return chats.Chat{}, false, nil
}

// Forget stale metadata after a light-mode mutation. The next listing
// comes from Telegram and a targeted lookup can refresh it immediately.
func (c *Client) invalidateLight(id string) bool {
	if !c.Light {
		return false
	}
	c.glanceMu.Lock()
	defer c.glanceMu.Unlock()
	c.glanced = time.Time{}
	c.recentMu.Lock()
	defer c.recentMu.Unlock()
	for _, page := range c.recent {
		delete(page, id)
	}
	return true
}
