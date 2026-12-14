package gotd

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
)

// entities indexes the users and chats a reply or an update carries.
type entities struct {
	users map[int64]*tg.User
	chats map[int64]*tg.Chat
	chans map[int64]*tg.Channel
	// titles of chats the account can no longer see
	gone map[string]string
}

func index(users []tg.UserClass, cs []tg.ChatClass) entities {
	e := entities{users: map[int64]*tg.User{}, chats: map[int64]*tg.Chat{}, chans: map[int64]*tg.Channel{}, gone: map[string]string{}}
	for _, u := range users {
		if v, ok := u.(*tg.User); ok {
			e.users[v.ID] = v
		}
	}
	for _, c := range cs {
		switch v := c.(type) {
		case *tg.Chat:
			e.chats[v.ID] = v
		case *tg.Channel:
			e.chans[v.ID] = v
		case *tg.ChatForbidden:
			e.gone["chat:"+strconv.FormatInt(v.ID, 10)] = v.Title
		case *tg.ChannelForbidden:
			e.gone["channel:"+strconv.FormatInt(v.ID, 10)] = v.Title
		}
	}
	return e
}

func userTitle(u *tg.User) string {
	if u.Deleted {
		return "Deleted account"
	}
	return strings.TrimSpace(u.FirstName + " " + u.LastName)
}

// describe returns what the entities say about a peer, or nil when they do
// not carry it.
func (e entities) describe(p tg.PeerClass) *chats.Chat {
	switch v := p.(type) {
	case *tg.PeerUser:
		u, ok := e.users[v.UserID]
		if !ok || u.Min {
			return nil
		}
		kind := chats.User
		if u.Bot {
			kind = chats.Bot
		}
		return &chats.Chat{Kind: kind, PeerID: u.ID, Title: userTitle(u), Username: u.Username}
	case *tg.PeerChat:
		if c, ok := e.chats[v.ChatID]; ok {
			return &chats.Chat{Kind: chats.Group, PeerID: c.ID, Title: c.Title}
		}
		if t, ok := e.gone["chat:"+strconv.FormatInt(v.ChatID, 10)]; ok {
			return &chats.Chat{Kind: chats.Group, PeerID: v.ChatID, Title: t}
		}
	case *tg.PeerChannel:
		if c, ok := e.chans[v.ChannelID]; ok {
			kind := chats.Supergroup
			if c.Broadcast {
				kind = chats.Channel
			}
			return &chats.Chat{Kind: kind, PeerID: c.ID, Title: c.Title, Username: c.Username}
		}
		if t, ok := e.gone["channel:"+strconv.FormatInt(v.ChannelID, 10)]; ok {
			return &chats.Chat{Kind: chats.Channel, PeerID: v.ChannelID, Title: t}
		}
	}
	return nil
}

// space returns the kind to address a peer by when its entity is not at
// hand: the store matches on the ID space.
func space(p tg.PeerClass) (string, int64) {
	switch v := p.(type) {
	case *tg.PeerUser:
		return chats.User, v.UserID
	case *tg.PeerChat:
		return chats.Group, v.ChatID
	case *tg.PeerChannel:
		return chats.Channel, v.ChannelID
	}
	return "", 0
}

// remember stores the access hashes a reply carries, so the peers can be
// addressed later.
func (c *Client) remember(ctx context.Context, e entities) error {
	hashes := make([]state.PeerHash, 0, len(e.users)+len(e.chans))
	for _, u := range e.users {
		if h, ok := u.GetAccessHash(); ok && !u.Min {
			hashes = append(hashes, state.PeerHash{Kind: "user", ID: u.ID, Hash: h})
		}
	}
	for _, ch := range e.chans {
		if h, ok := ch.GetAccessHash(); ok && !ch.Min {
			hashes = append(hashes, state.PeerHash{Kind: "channel", ID: ch.ID, Hash: h})
		}
	}
	return c.Store.SaveHashes(ctx, c.UserID, hashes)
}

// described turns dialogs into chats of the list, and returns the last
// dialog's top message and peer, from which the next page starts.
func described(ds []tg.DialogClass, msgs []tg.MessageClass, e entities) (out []chats.Chat, lastTop *tg.Message, lastPeer tg.PeerClass, positions map[int64]int) {
	positions = map[int64]int{}
	tops := map[string]*tg.Message{}
	for _, m := range msgs {
		switch v := m.(type) {
		case *tg.MessageService:
			kind, id := space(v.PeerID)
			tops[chatID(kind, id)+"/"+strconv.Itoa(v.ID)] = &tg.Message{Date: v.Date, ID: v.ID}
		case *tg.Message:
			kind, id := space(v.PeerID)
			tops[chatID(kind, id)+"/"+strconv.Itoa(v.ID)] = v
		}
	}
	for _, dc := range ds {
		d, ok := dc.(*tg.Dialog)
		if !ok {
			continue // a folder entry; its chats come with the folder
		}
		ch := e.describe(d.Peer)
		if ch == nil {
			continue
		}
		ch.TopID, ch.Unread, ch.Mentions = d.TopMessage, d.UnreadCount, d.UnreadMentionsCount
		ch.ReadIn, ch.ReadOut, ch.Pinned, ch.Marked = d.ReadInboxMaxID, d.ReadOutboxMaxID, d.Pinned, d.UnreadMark
		ch.Folder, _ = d.GetFolderID()
		if until, ok := d.NotifySettings.GetMuteUntil(); ok && until > 0 {
			ch.MutedUntil = time.Unix(int64(until), 0).UTC()
		}
		if top := tops[chatID(ch.Kind, ch.PeerID)+"/"+strconv.Itoa(d.TopMessage)]; top != nil {
			ch.TopDate = time.Unix(int64(top.Date), 0).UTC()
			if !d.Pinned {
				lastTop, lastPeer = top, d.Peer
			}
		}
		if p, ok := d.Peer.(*tg.PeerChannel); ok {
			if pts, ok := d.GetPts(); ok && pts > 0 {
				positions[p.ChannelID] = pts
			}
		}
		out = append(out, *ch)
	}
	return out, lastTop, lastPeer, positions
}

// applyChats keeps the chat list current from one batch of updates, in one
// transaction: a failure drops the whole batch, which is delivered again.
func (c *Client) applyChats(ctx context.Context, e entities, list []tg.UpdateClass) error {
	if c.Chats == nil {
		return nil
	}
	st, err := c.Chats.Status(ctx, c.UserID)
	if err != nil || !st.Loaded && !st.Loading {
		return err // nothing to keep current yet
	}
	return c.Chats.Batch(ctx, func(chs *chats.Store) error { return c.applyChatsIn(ctx, chs, e, list) })
}

// applyChatsIn writes the batch's effects on the list to chs.
func (c *Client) applyChatsIn(ctx context.Context, chs *chats.Store, e entities, list []tg.UpdateClass) error {
	message := func(mc tg.MessageClass) error {
		var peer tg.PeerClass
		var id, date int
		var out, mention bool
		switch m := mc.(type) {
		case *tg.Message:
			peer, id, date, out, mention = m.PeerID, m.ID, m.Date, m.Out, m.Mentioned
		case *tg.MessageService:
			peer, id, date, out, mention = m.PeerID, m.ID, m.Date, m.Out, m.Mentioned
		default:
			return nil
		}
		kind, pid := space(peer)
		known := e.describe(peer)
		if known != nil {
			kind = known.Kind
		}
		if ch, ok := peer.(*tg.PeerChannel); ok {
			// Updates of a channel the account only reads, without being
			// in it, do not make it a chat of the account.
			if v, have := e.chans[ch.ChannelID]; !have || v.Left {
				known = nil
			}
		}
		return chs.Message(ctx, c.UserID, chats.Message{
			Kind: kind, PeerID: pid, ID: id, Date: time.Unix(int64(date), 0).UTC(), Out: out, Mention: mention,
		}, known)
	}
	for _, up := range list {
		var err error
		switch v := up.(type) {
		case *tg.UpdateNewMessage:
			err = message(v.Message)
		case *tg.UpdateNewChannelMessage:
			err = message(v.Message)
		case *tg.UpdateReadHistoryInbox:
			kind, id := space(v.Peer)
			err = chs.ReadInbox(ctx, c.UserID, kind, id, v.MaxID, v.StillUnreadCount)
		case *tg.UpdateReadChannelInbox:
			err = chs.ReadInbox(ctx, c.UserID, chats.Channel, v.ChannelID, v.MaxID, v.StillUnreadCount)
		case *tg.UpdateReadHistoryOutbox:
			kind, id := space(v.Peer)
			err = chs.ReadOutbox(ctx, c.UserID, kind, id, v.MaxID)
		case *tg.UpdateReadChannelOutbox:
			err = chs.ReadOutbox(ctx, c.UserID, chats.Channel, v.ChannelID, v.MaxID)
		case *tg.UpdateDialogPinned:
			if p, ok := v.Peer.(*tg.DialogPeer); ok {
				kind, id := space(p.Peer)
				err = chs.Pin(ctx, c.UserID, kind, id, v.Pinned)
			}
		case *tg.UpdatePinnedDialogs:
			// The new order is not in the update; read the list again.
			err = chs.MarkStale(ctx, c.UserID)
		case *tg.UpdateFolderPeers:
			for _, fp := range v.FolderPeers {
				kind, id := space(fp.Peer)
				if err = chs.Fold(ctx, c.UserID, kind, id, fp.FolderID); err != nil {
					break
				}
			}
		case *tg.UpdateChannel:
			if ch, ok := e.chans[v.ChannelID]; ok && ch.Left {
				err = chs.MarkStale(ctx, c.UserID)
			}
		case *tg.UpdateDeleteMessages:
			err = chs.Deleted(ctx, c.UserID, v.Messages)
		case *tg.UpdateDeleteChannelMessages:
			err = chs.DeletedInChannel(ctx, c.UserID, v.ChannelID, v.Messages)
		case *tg.UpdateDialogUnreadMark:
			if p, ok := v.Peer.(*tg.DialogPeer); ok {
				kind, id := space(p.Peer)
				err = chs.Mark(ctx, c.UserID, kind, id, v.Unread)
			}
		case *tg.UpdateNotifySettings:
			if p, ok := v.Peer.(*tg.NotifyPeer); ok {
				var until time.Time
				if u, ok := v.NotifySettings.GetMuteUntil(); ok && u > 0 {
					until = time.Unix(int64(u), 0).UTC()
				}
				kind, id := space(p.Peer)
				err = chs.Mute(ctx, c.UserID, kind, id, until)
			}
		case *tg.UpdateReadMessagesContents:
			err = chs.ContentsRead(ctx, c.UserID, v.Messages)
		case *tg.UpdateChannelReadMessagesContents:
			err = chs.Repair(ctx, c.UserID, chats.Channel, v.ChannelID)
		case *tg.UpdateChannelAvailableMessages:
			// History before a point was cleared: the counts are not known.
			err = chs.Repair(ctx, c.UserID, chats.Channel, v.ChannelID)
		case *tg.UpdateChannelTooLong:
			err = chs.Repair(ctx, c.UserID, chats.Channel, v.ChannelID)
		}
		if err != nil {
			return err
		}
	}
	// Names change without an update of their own: the entities that come
	// with any update carry the current ones.
	for _, u := range e.users {
		if ch := e.describe(&tg.PeerUser{UserID: u.ID}); ch != nil {
			if err := chs.Rename(ctx, c.UserID, ch.Kind, ch.PeerID, ch.Title, ch.Username); err != nil {
				return err
			}
		}
	}
	for id := range e.chats {
		if ch := e.describe(&tg.PeerChat{ChatID: id}); ch != nil {
			if err := chs.Rename(ctx, c.UserID, ch.Kind, ch.PeerID, ch.Title, ch.Username); err != nil {
				return err
			}
		}
	}
	for id := range e.chans {
		if ch := e.describe(&tg.PeerChannel{ChannelID: id}); ch != nil {
			if err := chs.Rename(ctx, c.UserID, ch.Kind, ch.PeerID, ch.Title, ch.Username); err != nil {
				return err
			}
		}
	}
	return nil
}
