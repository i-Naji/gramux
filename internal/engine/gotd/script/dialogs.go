package script

import (
	"sort"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// dialog is one chat of the scripted account's chat list.
type dialog struct {
	peer     tg.PeerClass
	msgs     []*tg.Message // oldest first
	unread   int
	readIn   int
	folder   int
	pinned   bool
	channel  bool // broadcast
	bot      bool
	marked   bool
	muted    int
	pts      int // for a supergroup or a channel
	log      []commonEvent
	tooLong  bool
	title    string
	username string
	// self is the account's own Saved Messages.
	self bool
	pins map[int]bool // pinned messages
	// hidden makes the user absent from every update's entities, as for a
	// sender the server sends no user object for.
	hidden bool
}

func (d *dialog) top() *tg.Message { return d.msgs[len(d.msgs)-1] }

// commonEvent is one entry of the account's own update sequence.
type commonEvent struct {
	pts int
	upd tg.UpdateClass
}

// seedDialogs gives the account a chat list next to its channels: two
// people, a bot, a basic group, a supergroup and an archived channel. Each
// chat has two messages.
func (s *Server) seedDialogs() {
	s.pts, s.nextMsg = 1, 100
	s.dialogs = map[string]*dialog{}
	at := func(min int) int { return int(s.f.Now.Add(time.Duration(min) * time.Minute).Unix()) }
	add := func(key string, d *dialog, date, unread int) {
		for i := range 2 {
			s.nextMsg++
			if d.pts > 0 {
				d.msgs = append(d.msgs, &tg.Message{ID: 10 + i, PeerID: d.peer, FromID: d.peer, Message: "earlier", Date: date - 60 + i*60})
				continue
			}
			d.msgs = append(d.msgs, &tg.Message{ID: s.nextMsg, PeerID: d.peer, FromID: d.peer, Message: "earlier", Date: date - 60 + i*60})
		}
		d.unread, d.readIn = unread, d.top().ID-unread
		s.dialogs[key] = d
	}
	add("user:501", &dialog{peer: &tg.PeerUser{UserID: 501}, title: "Alice", username: "alice"}, at(-5), 2)
	add("user:502", &dialog{peer: &tg.PeerUser{UserID: 502}, title: "Bob"}, at(-30), 0)
	add("user:801", &dialog{peer: &tg.PeerUser{UserID: 801}, title: "Weather", username: "weather_bot", bot: true}, at(-40), 0)
	add("chat:601", &dialog{peer: &tg.PeerChat{ChatID: 601}, title: "Family", pinned: true, muted: at(600)}, at(-60), 3)
	add("channel:701", &dialog{peer: &tg.PeerChannel{ChannelID: 701}, title: "Big group", pts: 50}, at(-10), 1)
	add("channel:702", &dialog{peer: &tg.PeerChannel{ChannelID: 702}, title: "Old news", channel: true, folder: 1, pts: 80}, at(-90), 0)
}

// Now is the scripted server's clock.
func (s *Server) Now() time.Time { return s.f.Now }

func hashOf(id int64) int64 { return id*7 + 3 }

func (s *Server) entities(keys ...string) ([]tg.UserClass, []tg.ChatClass) {
	var users []tg.UserClass
	var chats []tg.ChatClass
	for _, k := range keys {
		d := s.dialogs[k]
		switch p := d.peer.(type) {
		case *tg.PeerUser:
			u := &tg.User{ID: p.UserID, FirstName: d.title, Bot: d.bot}
			u.SetAccessHash(hashOf(p.UserID))
			if d.username != "" {
				u.SetUsername(d.username)
			}
			users = append(users, u)
		case *tg.PeerChat:
			chats = append(chats, &tg.Chat{ID: p.ChatID, Title: d.title, ParticipantsCount: 4, Photo: &tg.ChatPhotoEmpty{}})
		case *tg.PeerChannel:
			ch := &tg.Channel{ID: p.ChannelID, Title: d.title, Broadcast: d.channel, Megagroup: !d.channel, Photo: &tg.ChatPhotoEmpty{}}
			ch.SetAccessHash(hashOf(p.ChannelID))
			chats = append(chats, ch)
		}
	}
	return users, chats
}

func (s *Server) render(keys []string) ([]tg.DialogClass, []tg.MessageClass) {
	var ds []tg.DialogClass
	var ms []tg.MessageClass
	for _, k := range keys {
		d := s.dialogs[k]
		dl := &tg.Dialog{Peer: d.peer, TopMessage: d.top().ID, UnreadCount: d.unread, ReadInboxMaxID: d.readIn, Pinned: d.pinned,
			UnreadMark: d.marked, NotifySettings: tg.PeerNotifySettings{}}
		if d.muted > 0 {
			dl.NotifySettings.SetMuteUntil(d.muted)
		}
		if d.pts > 0 {
			dl.SetPts(d.pts)
		}
		if d.folder != 0 {
			dl.SetFolderID(d.folder)
		}
		ds = append(ds, dl)
		ms = append(ms, d.top())
	}
	return ds, ms
}

// FloodDialogs makes the request for the list after the next n answer with
// a flood wait of secs seconds, once.
func (s *Server) FloodDialogs(n, secs int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.floodAfter, s.floodSecs = n+1, secs
}

// getDialogs answers messages.getDialogs, newest first, in pages of
// DialogPage at most.
func (s *Server) getDialogs(req *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
	s.calls["dialogs"]++
	if s.floodAfter > 0 {
		if s.floodAfter--; s.floodAfter == 0 {
			return nil, tgerr.New(420, "FLOOD_WAIT_"+itoa(int64(s.floodSecs)))
		}
	}
	folder, _ := req.GetFolderID()
	var keys []string
	for k, d := range s.dialogs {
		if d.folder == folder {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if s.dialogs[keys[i]].pinned != s.dialogs[keys[j]].pinned {
			return s.dialogs[keys[i]].pinned
		}
		a, b := s.dialogs[keys[i]].top(), s.dialogs[keys[j]].top()
		if a.Date != b.Date {
			return a.Date > b.Date
		}
		return a.ID > b.ID
	})
	var page []string
	for _, k := range keys {
		if req.ExcludePinned && s.dialogs[k].pinned {
			continue
		}
		top := s.dialogs[k].top()
		if req.OffsetDate != 0 && (top.Date > req.OffsetDate || (top.Date == req.OffsetDate && top.ID >= req.OffsetID)) {
			continue
		}
		page = append(page, k)
	}
	limit := req.Limit
	if s.DialogPage > 0 {
		limit = min(limit, s.DialogPage)
	}
	if len(page) > limit {
		page = page[:limit]
	}
	out := &tg.MessagesDialogsSlice{Count: len(keys)}
	out.Dialogs, out.Messages = s.render(page)
	out.Users, out.Chats = s.entities(page...)
	return out, nil
}

// getPeerDialogs answers messages.getPeerDialogs for the chats named.
func (s *Server) getPeerDialogs(req *tg.MessagesGetPeerDialogsRequest) (*tg.MessagesPeerDialogs, error) {
	s.calls["peer_dialogs"]++
	var keys []string
	for _, p := range req.Peers {
		in, ok := p.(*tg.InputDialogPeer)
		if !ok {
			return nil, rpc("PEER_ID_INVALID")
		}
		var key string
		switch v := in.Peer.(type) {
		case *tg.InputPeerUser:
			if v.AccessHash != hashOf(v.UserID) {
				return nil, rpc("PEER_ID_INVALID")
			}
			key = "user:" + itoa(v.UserID)
		case *tg.InputPeerChat:
			key = "chat:" + itoa(v.ChatID)
		case *tg.InputPeerChannel:
			if v.AccessHash != hashOf(v.ChannelID) {
				return nil, rpc("CHANNEL_INVALID")
			}
			key = "channel:" + itoa(v.ChannelID)
		default:
			return nil, rpc("PEER_ID_INVALID")
		}
		if s.dialogs[key] != nil {
			keys = append(keys, key)
		}
	}
	out := &tg.MessagesPeerDialogs{State: tg.UpdatesState{Pts: s.pts, Date: 1}}
	out.Dialogs, out.Messages = s.render(keys)
	out.Users, out.Chats = s.entities(keys...)
	return out, nil
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// dialogKey names the chat of the list an input peer addresses: handled is
// false for a peer that is no person or basic group of the list.
func (s *Server) dialogKey(peer tg.InputPeerClass) (key string, handled bool, err error) {
	switch v := peer.(type) {
	case *tg.InputPeerUser:
		key = "user:" + itoa(v.UserID)
		if d := s.dialogs[key]; d == nil || d.bot {
			return "", false, nil
		}
		if v.AccessHash != hashOf(v.UserID) {
			return "", true, rpc("PEER_ID_INVALID")
		}
	case *tg.InputPeerChat:
		key = "chat:" + itoa(v.ChatID)
		if s.dialogs[key] == nil {
			return "", true, rpc("PEER_ID_INVALID")
		}
	default:
		return "", false, nil
	}
	return key, true, nil
}

// unreadAfter counts the messages of a chat the account received after an ID.
func (d *dialog) unreadAfter(id int) int {
	n := 0
	for _, m := range d.msgs {
		if m.ID > id && !m.Out {
			n++
		}
	}
	return n
}

// files are the bytes of documents and photos given to chats, by ID.
func (s *Server) addFile(id int64, data []byte) {
	if s.files == nil {
		s.files = map[int64][]byte{}
	}
	s.files[id] = data
}

func (s *Server) post(peerID int64, m *tg.Message) int {
	key := "user:" + itoa(peerID)
	d := s.dialogs[key]
	var from tg.PeerClass = &tg.PeerUser{UserID: 502}
	if d == nil {
		d = s.dialogs["chat:"+itoa(peerID)]
	} else {
		from = d.peer
	}
	s.nextMsg++
	m.ID, m.PeerID, m.FromID, m.Date = s.nextMsg, d.peer, from, int(s.f.Now.Unix())
	d.msgs = append(d.msgs, m)
	return m.ID
}

func isChat(p tg.PeerClass) bool { _, ok := p.(*tg.PeerChat); return ok }

// find returns a message of a person's or basic group's chat by its ID,
// which the account's chats share.
func (s *Server) find(id int) (*dialog, int) {
	for _, d := range s.dialogs {
		if _, user := d.peer.(*tg.PeerUser); !user && !isChat(d.peer) {
			continue
		}
		for i, m := range d.msgs {
			if m.ID == id {
				return d, i
			}
		}
	}
	return nil, -1
}

// dialogChannel returns a supergroup or channel of the list; handled is
// false for any other channel.
func (s *Server) dialogChannel(in tg.InputChannelClass) (*dialog, bool, error) {
	v, ok := in.(*tg.InputChannel)
	if !ok {
		return nil, false, nil
	}
	d := s.dialogs["channel:"+itoa(v.ChannelID)]
	if d == nil {
		return nil, false, nil
	}
	if v.AccessHash != hashOf(v.ChannelID) {
		return nil, true, rpc("CHANNEL_INVALID")
	}
	return d, true, nil
}

func (d *dialog) key() string {
	kind, id := "user:", int64(0)
	switch p := d.peer.(type) {
	case *tg.PeerUser:
		id = p.UserID
	case *tg.PeerChat:
		kind, id = "chat:", p.ChatID
	case *tg.PeerChannel:
		kind, id = "channel:", p.ChannelID
	}
	return kind + itoa(id)
}
