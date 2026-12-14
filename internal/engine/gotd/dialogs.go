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
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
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

// followChannels makes the update loop follow the supergroups and channels
// of the list from the positions the list gave. Without a stored position
// gotd ignores a channel's updates until it is pushed one, and a
// "too long" signal for it is dropped. A channel already followed keeps
// its own position.
func (c *Client) followChannels(ctx context.Context, positions map[int64]int, e entities) error {
	c.hookMu.Lock()
	follow := c.follow
	c.hookMu.Unlock()
	type join struct {
		id   int64
		pts  int
		hash int64
	}
	var want []join
	seed := map[int64]int{}
	for id, pts := range positions {
		ch, ok := e.chans[id]
		if !ok || ch.Left || ch.Min {
			continue
		}
		hash, ok := ch.GetAccessHash()
		if !ok {
			continue
		}
		if _, found, err := c.Store.GetChannelPts(ctx, c.UserID, id); err != nil {
			return err
		} else if found {
			continue
		}
		seed[id] = pts
		want = append(want, join{id, pts, hash})
	}
	// One write for all; it also keeps a position that arrived meanwhile.
	if err := c.Store.SeedChannelPts(ctx, c.UserID, seed); err != nil {
		return err
	}
	for _, w := range want {
		if follow == nil {
			break
		}
		if err := follow(ctx, w.id, w.hash, w.pts); err != nil {
			return err
		}
	}
	return nil
}

// repairChats corrects the chats waiting for it with messages.getPeerDialogs.
// A chat the account cannot address yet makes the whole list be read again,
// which names it.
func (c *Client) repairChats(ctx context.Context, due []chats.Repair) error {
	for len(due) > 0 {
		batch := due[:min(len(due), dialogPage)]
		due = due[len(batch):]
		var peers []tg.InputDialogPeerClass
		for _, r := range batch {
			ns, id, err := ParseChatID(r.Chat)
			if err != nil {
				return err
			}
			in, ok, err := c.chatInput(ctx, kindOf(ns), id)
			if err != nil {
				return err
			}
			if !ok {
				return c.Chats.MarkStale(ctx, c.UserID)
			}
			peers = append(peers, &tg.InputDialogPeer{Peer: in})
		}
		res, err := c.API.MessagesGetPeerDialogs(ctx, peers)
		if tgerr.Is(err, "PEER_ID_INVALID", "CHANNEL_INVALID", "CHANNEL_PRIVATE") {
			return c.Chats.MarkStale(ctx, c.UserID)
		}
		if err != nil {
			return err
		}
		e := index(res.Users, res.Chats)
		if err := c.remember(ctx, e); err != nil {
			return err
		}
		found, _, _, positions := described(res.Dialogs, res.Messages, e)
		if err := c.followChannels(ctx, positions, e); err != nil {
			return err
		}
		if err := c.Chats.Repaired(ctx, c.UserID, found, batch); err != nil {
			return err
		}
	}
	return nil
}

// chatInput addresses a chat of the list; ok is false when its access hash
// is not known.
func (c *Client) chatInput(ctx context.Context, kind string, id int64) (tg.InputPeerClass, bool, error) {
	switch kind {
	case chats.User, chats.Bot:
		h, ok, err := c.Store.GetUserAccessHash(ctx, c.UserID, id)
		return &tg.InputPeerUser{UserID: id, AccessHash: h}, ok, err
	case chats.Group:
		return &tg.InputPeerChat{ChatID: id}, true, nil
	}
	h, ok, err := c.Store.GetChannelAccessHash(ctx, c.UserID, id)
	return &tg.InputPeerChannel{ChannelID: id, AccessHash: h}, ok, err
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
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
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
