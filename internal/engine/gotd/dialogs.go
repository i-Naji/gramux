package gotd

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/recovery"
)

const (
	dialogPage = 100
	// maxDialogPages bounds one load: 100 pages of 100 chats.
	maxDialogPages = 100
)

var _ engine.ChatList = (*Engine)(nil)

// Chats implements engine.ChatList. The list is read from Telegram when it
// was never loaded, when updates may have been missed, or on request; it is
// served from the database otherwise.
func (e *Engine) Chats(ctx context.Context, a engine.Account, q engine.ChatQuery) (engine.ChatPage, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return engine.ChatPage{}, err
	}
	if c.Chats == nil {
		return engine.ChatPage{}, errors.New("gotd: this client keeps no chat list")
	}
	if c.Light {
		return c.lightChats(ctx, q)
	}
	st, err := c.current(ctx, q.Refresh)
	if err != nil {
		return engine.ChatPage{}, err
	}
	list, counts, err := c.Chats.List(ctx, c.UserID, chats.Query{Kind: q.Kind, Unread: q.Unread, Archived: q.Archived, NotMutedAt: q.NotMutedAt, Limit: q.Limit})
	if err != nil {
		return engine.ChatPage{}, err
	}
	page := engine.ChatPage{Chats: make([]engine.Chat, 0, len(list)), Counts: counts, Updated: st.Updated}
	for _, ch := range list {
		page.Chats = append(page.Chats, listed(ch))
	}
	return page, nil
}

// currentRounds bounds how often the list is brought up to date for one call.
// In a busy account something can change during each round.
const currentRounds = 3

// current brings the chat list up to date: it is read if it was never loaded, if
// updates may have been missed, or on request, and the chats whose counts
// updates could not settle are corrected, with one request for all of them. Both
// take time, so it looks again afterwards.
func (c *Client) current(ctx context.Context, refresh bool) (st chats.Status, err error) {
	for range currentRounds {
		if st, err = c.Chats.Status(ctx, c.UserID); err != nil {
			return st, err
		}
		if refresh || !st.Loaded || st.Stale || st.Loading {
			if err := c.awaitLoad(ctx); err != nil {
				return st, err
			}
			refresh = false
			continue
		}
		due, err := c.Chats.Repairs(ctx, c.UserID)
		if err != nil || len(due) == 0 {
			return st, err
		}
		if err := c.repairChats(ctx, due); err != nil {
			return st, classify(err)
		}
	}
	return c.Chats.Status(ctx, c.UserID)
}

// listed is a chat of the list as the contract describes it.
func listed(ch chats.Chat) engine.Chat {
	return engine.Chat{
		ID: chatID(ch.Kind, ch.PeerID), Kind: ch.Kind, Title: ch.Title, Username: ch.Username,
		Unread: ch.Unread, Mentions: ch.Mentions, LastMessageID: ch.TopID, LastDate: ch.TopDate, LastReadID: ch.ReadIn,
		Pinned: ch.Pinned, Archived: ch.Folder == 1, MarkedUnread: ch.Marked, MutedUntil: ch.MutedUntil,
	}
}

func chatID(kind string, id int64) string {
	switch kind {
	case chats.User, chats.Bot:
		return "user:" + strconv.FormatInt(id, 10)
	case chats.Group:
		return "chat:" + strconv.FormatInt(id, 10)
	}
	return "channel:" + strconv.FormatInt(id, 10)
}

// ParseChatID splits an ID of the chat list into its space and number.
func ParseChatID(id string) (space string, n int64, err error) {
	space, num, ok := strings.Cut(id, ":")
	n, perr := strconv.ParseInt(num, 10, 64)
	if !ok || perr != nil || n <= 0 || (space != "user" && space != "chat" && space != "channel") {
		return "", 0, fmt.Errorf("%w: %q is not a chat id", engine.ErrNotFound, id)
	}
	return space, n, nil
}

func (c *Client) inputPeer(ctx context.Context, p tg.PeerClass) (tg.InputPeerClass, error) {
	switch v := p.(type) {
	case *tg.PeerUser:
		h, _, err := c.Store.GetUserAccessHash(ctx, c.UserID, v.UserID)
		return &tg.InputPeerUser{UserID: v.UserID, AccessHash: h}, err
	case *tg.PeerChat:
		return &tg.InputPeerChat{ChatID: v.ChatID}, nil
	case *tg.PeerChannel:
		h, _, err := c.Store.GetChannelAccessHash(ctx, c.UserID, v.ChannelID)
		return &tg.InputPeerChannel{ChannelID: v.ChannelID, AccessHash: h}, err
	}
	return &tg.InputPeerEmpty{}, nil
}

// listLoad is one reading of the list, shared by every call that needs it.
type listLoad struct {
	done chan struct{}
	err  error
}

// awaitLoad starts reading the list, or joins the reading in progress, and
// waits for it at most LoadWait. The reading does not belong to the call:
// it goes on when the caller leaves, and the next call finds it done.
func (c *Client) awaitLoad(ctx context.Context) error {
	c.loadMu.Lock()
	l := c.load
	if l == nil {
		l = &listLoad{done: make(chan struct{})}
		c.load = l
		if err := c.Go.run(c.Log, "chat list", func(ctx context.Context) {
			ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
			defer cancel()
			l.err = recovery.Do(c.Log, "chat list", func() error { return c.loadDialogs(ctx) })
			c.loadMu.Lock()
			c.load = nil
			c.loadMu.Unlock()
			close(l.done)
		}); err != nil {
			c.load = nil
			c.loadMu.Unlock()
			return err
		}
	}
	c.loadMu.Unlock()
	wait := c.LoadWait
	if wait <= 0 {
		wait = 45 * time.Second
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-l.done:
		return classify(l.err)
	case <-t.C:
		return engine.ErrLoading
	case <-ctx.Done():
		return ctx.Err()
	}
}

// maxListWait is the longest flood wait a list load waits out by itself.
// A longer one ends the call; the next call goes on from the same page.
const maxListWait = 30 * time.Second

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	return engine.Sleep(ctx, d)
}

// loadDialogs reads the whole chat list, the main list and the archive, page
// by page. Each page is stored with the position of the next one, so a load
// that stops goes on from there.
func (c *Client) loadDialogs(ctx context.Context) error {
	cur, err := c.Chats.BeginLoad(ctx, c.UserID)
	if err != nil {
		return err
	}
	for folder := cur.Folder; folder <= 1; folder++ {
		offDate, offID := 0, 0
		var offPeer tg.InputPeerClass = &tg.InputPeerEmpty{}
		if folder == cur.Folder && cur.Date != 0 {
			in, _, err := c.chatInput(ctx, cur.Kind, cur.PeerID)
			if err != nil {
				return err
			}
			offDate, offID, offPeer = cur.Date, cur.ID, in
		}
		// Only distinct dialogs count toward a complete folder. After a
		// restart the count starts over, so a resumed load may need an empty page.
		seen := map[string]bool{}
		cursors := map[chats.Cursor]bool{}
		complete := false
		expected := 0
		for range maxDialogPages {
			req := &tg.MessagesGetDialogsRequest{OffsetDate: offDate, OffsetID: offID, OffsetPeer: offPeer, Limit: dialogPage}
			req.SetFolderID(folder)
			req.ExcludePinned = offDate != 0
			asked, err := c.Chats.Revs(ctx, c.UserID)
			if err != nil {
				return err
			}
			res, err := c.API.MessagesGetDialogs(ctx, req)
			if d, ok := tgerr.AsFloodWait(err); ok && d <= maxListWait {
				if err := c.sleep(ctx, d); err != nil {
					return err
				}
				continue
			}
			if err != nil {
				return err
			}
			var ds []tg.DialogClass
			var msgs []tg.MessageClass
			var e entities
			last := true
			switch v := res.(type) {
			case *tg.MessagesDialogs:
				ds, msgs, e = v.Dialogs, v.Messages, index(v.Users, v.Chats)
			case *tg.MessagesDialogsSlice:
				ds, msgs, e = v.Dialogs, v.Messages, index(v.Users, v.Chats)
				last = len(v.Dialogs) == 0
				expected = max(expected, v.Count)
			default:
				return errors.New("unexpected dialog response")
			}
			if err := c.remember(ctx, e); err != nil {
				return err
			}
			got, lastTop, lastPeer, positions := described(ds, msgs, e)
			for _, row := range got {
				seen[chatID(row.Kind, row.PeerID)] = true
			}
			if expected > 0 && len(seen) >= expected {
				last = true
			}
			if !last && lastTop == nil {
				return errors.New("dialog page has no usable continuation")
			}
			if err := c.followChannels(ctx, positions, e); err != nil {
				return err
			}
			for i := range got {
				got[i].Folder = folder
			}
			next := chats.Cursor{Folder: folder + 1}
			if !last && lastTop != nil {
				kind, id := space(lastPeer)
				if ch := e.describe(lastPeer); ch != nil {
					kind = ch.Kind
				}
				next = chats.Cursor{Folder: folder, Date: lastTop.Date, ID: lastTop.ID, Kind: kind, PeerID: id}
				if cursors[next] || next == cur {
					return errors.New("dialog cursor repeated")
				}
				cursors[next] = true
				in, err := c.inputPeer(ctx, lastPeer)
				if err != nil {
					return err
				}
				offDate, offID, offPeer = lastTop.Date, lastTop.ID, in
			}
			if err := c.Chats.SavePage(ctx, c.UserID, got, next, asked); err != nil {
				return err
			}
			if next.Folder != folder {
				complete = true
				break
			}
		}
		if !complete {
			return engine.ErrLoading
		}
	}
	return c.Chats.EndLoad(ctx, c.UserID)
}
