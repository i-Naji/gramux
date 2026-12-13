package script

import (
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
)

// pushCommon records an update of the account's own sequence and sends it
// to the attached client with the entities of the named chats.
func (s *Server) pushCommon(u tg.UpdateClass, keys ...string) {
	s.mu.Lock()
	s.events = append(s.events, commonEvent{pts: s.pts, upd: u})
	var shown []string
	for _, k := range keys {
		if !s.dialogs[k].hidden {
			shown = append(shown, k)
		}
	}
	users, chats := s.entities(shown...)
	push, wired := s.push, wire(&tg.Updates{Updates: []tg.UpdateClass{u}, Users: users, Chats: chats, Date: int(s.f.Now.Unix())})
	s.mu.Unlock()
	if push != nil {
		push(wired)
	}
}

// own records something the account itself did, which moves its position by n.
// Telegram says so in the answer to the request, and tells only its other
// devices by an update.
func (s *Server) own(n int, upd func(pts int) tg.UpdateClass) (pts int) {
	s.pts += n
	s.events = append(s.events, commonEvent{pts: s.pts, upd: upd(s.pts)})
	return s.pts
}

// wire crosses the wire encoding, as a pushed update does. It runs under
// the server's lock: encoding writes the flags of the objects it encodes,
// and a reply may be encoding the same message.
func wire(env *tg.Updates) tg.UpdatesClass {
	var buf bin.Buffer
	var box tg.UpdatesBox
	if err := env.Encode(&buf); err != nil {
		panic("script: encode pushed update: " + err.Error())
	}
	if err := box.Decode(&buf); err != nil {
		panic("script: decode pushed update: " + err.Error())
	}
	return box.Updates
}

func (s *Server) newMessage(key string, d *dialog, text string) tg.UpdateClass {
	s.nextMsg++
	s.pts++
	m := &tg.Message{ID: s.nextMsg, PeerID: d.peer, FromID: d.peer, Message: text, Date: int(s.f.Now.Unix())}
	d.msgs = append(d.msgs, m)
	d.unread++
	return &tg.UpdateNewMessage{Message: m, Pts: s.pts, PtsCount: 1}
}

// PersonWrites is a person writing to the account. A person not in the list
// yet starts a new chat.
func (s *Server) PersonWrites(userID int64, text string) {
	s.mu.Lock()
	key := "user:" + itoa(userID)
	d := s.dialogs[key]
	if d == nil {
		d = &dialog{peer: &tg.PeerUser{UserID: userID}, title: map[int64]string{503: "Carol"}[userID]}
		s.dialogs[key] = d
	}
	u := s.newMessage(key, d, text)
	s.mu.Unlock()
	s.pushCommon(u, key)
}

// StrangerWrites is a new person writing; the update carries no user object
// for them, as Telegram may send it.
func (s *Server) StrangerWrites(userID int64, name, text string) {
	s.mu.Lock()
	key := "user:" + itoa(userID)
	d := &dialog{peer: &tg.PeerUser{UserID: userID}, title: name, hidden: true}
	s.dialogs[key] = d
	u := s.newMessage(key, d, text)
	s.mu.Unlock()
	// The account has met the person before: the hash is known to the
	// client from an earlier contact.
	s.pushCommon(u, key)
}

// DeleteNewest deletes the newest message of a private chat. If it was
// unread, the chat has one unread message fewer.
func (s *Server) DeleteNewest(userID int64) {
	s.mu.Lock()
	d := s.dialogs["user:"+itoa(userID)]
	gone := d.top()
	d.msgs = d.msgs[:len(d.msgs)-1]
	if gone.ID > d.readIn && d.unread > 0 {
		d.unread--
	}
	s.pts++
	u := &tg.UpdateDeleteMessages{Messages: []int{gone.ID}, Pts: s.pts, PtsCount: 1}
	s.mu.Unlock()
	s.pushCommon(u)
}

// ReadOnAnotherDevice is the owner reading a chat in their own app.
func (s *Server) ReadOnAnotherDevice(userID int64) {
	s.mu.Lock()
	key := "user:" + itoa(userID)
	d := s.dialogs[key]
	d.unread, d.readIn = 0, d.top().ID
	s.pts++
	u := &tg.UpdateReadHistoryInbox{Peer: d.peer, MaxID: d.top().ID, Pts: s.pts, PtsCount: 1}
	s.mu.Unlock()
	s.pushCommon(u, key)
}

// MarkUnread is the owner marking a chat as unread in their own app.
func (s *Server) MarkUnread(userID int64) {
	s.mu.Lock()
	d := s.dialogs["user:"+itoa(userID)]
	d.marked = true
	u := &tg.UpdateDialogUnreadMark{Unread: true, Peer: &tg.DialogPeer{Peer: d.peer}}
	s.mu.Unlock()
	s.pushCommon(u)
}

// Mute is the owner muting a chat until a time.
func (s *Server) Mute(userID int64, until time.Time) {
	s.mu.Lock()
	d := s.dialogs["user:"+itoa(userID)]
	d.muted = int(until.Unix())
	settings := tg.PeerNotifySettings{}
	settings.SetMuteUntil(d.muted)
	u := &tg.UpdateNotifySettings{Peer: &tg.NotifyPeer{Peer: d.peer}, NotifySettings: settings}
	s.mu.Unlock()
	s.pushCommon(u)
}

// GroupWrites is a message in a supergroup or channel of the list.
func (s *Server) GroupWrites(channelID int64, text string) {
	s.mu.Lock()
	key := "channel:" + itoa(channelID)
	d := s.dialogs[key]
	d.pts++
	m := &tg.Message{ID: d.top().ID + 1, PeerID: d.peer, FromID: &tg.PeerUser{UserID: 501}, Message: text, Date: int(s.f.Now.Unix())}
	d.msgs = append(d.msgs, m)
	d.unread++
	u := &tg.UpdateNewChannelMessage{Message: m, Pts: d.pts, PtsCount: 1}
	d.log = append(d.log, commonEvent{pts: d.pts, upd: u})
	users, chats := s.entities(key, "user:501")
	push, wired := s.push, wire(&tg.Updates{Updates: []tg.UpdateClass{u}, Users: users, Chats: chats, Date: int(s.f.Now.Unix())})
	s.mu.Unlock()
	if push != nil {
		push(wired)
	}
}

// ChannelTooLong is n messages posted in a supergroup or channel that the
// server will not replay one by one; it says only that the channel has news.
func (s *Server) ChannelTooLong(channelID int64, n int) {
	s.mu.Lock()
	key := "channel:" + itoa(channelID)
	d := s.dialogs[key]
	for range n {
		d.msgs = append(d.msgs, &tg.Message{ID: d.top().ID + 1, PeerID: d.peer, FromID: &tg.PeerUser{UserID: 501}, Message: "missed", Date: int(s.f.Now.Unix())})
		d.unread++
	}
	d.pts += n
	d.tooLong = true
	u := &tg.UpdateChannelTooLong{ChannelID: channelID}
	u.SetPts(d.pts)
	_, chats := s.entities(key)
	push, wired := s.push, wire(&tg.Updates{Updates: []tg.UpdateClass{u}, Chats: chats, Date: int(s.f.Now.Unix())})
	s.mu.Unlock()
	if push != nil {
		push(wired)
	}
}

// channelDifference answers for a supergroup or channel of the chat list.
func (s *Server) channelDifference(req *tg.UpdatesGetChannelDifferenceRequest) (tg.UpdatesChannelDifferenceClass, bool) {
	in, ok := req.Channel.(*tg.InputChannel)
	if !ok {
		return nil, false
	}
	key := "channel:" + itoa(in.ChannelID)
	d := s.dialogs[key]
	if d == nil {
		return nil, false
	}
	s.calls["channel_diff:"+d.title]++
	_, chats := s.entities(key)
	if d.tooLong {
		d.tooLong = false
		ds, ms := s.render([]string{key})
		return &tg.UpdatesChannelDifferenceTooLong{Final: true, Dialog: ds[0], Messages: ms, Chats: chats}, true
	}
	res := &tg.UpdatesChannelDifference{Final: true, Pts: d.pts, Chats: chats}
	for _, e := range d.log {
		if e.pts > req.Pts {
			res.NewMessages = append(res.NewMessages, e.upd.(*tg.UpdateNewChannelMessage).Message)
		}
	}
	if len(res.NewMessages) == 0 {
		return &tg.UpdatesChannelDifferenceEmpty{Final: true, Pts: d.pts}, true
	}
	return res, true
}

// SkipAhead moves the account's position far ahead, as after a long time
// offline: the server will not replay what lies in between.
func (s *Server) SkipAhead() {
	s.mu.Lock()
	s.pts += 10_000
	s.tooLong = true
	key := "user:502"
	d := s.dialogs[key]
	s.nextMsg++
	m := &tg.Message{ID: s.nextMsg, PeerID: d.peer, FromID: d.peer, Message: "much later", Date: int(s.f.Now.Unix())}
	d.msgs = append(d.msgs, m)
	u := &tg.UpdateNewMessage{Message: m, Pts: s.pts, PtsCount: 1}
	s.mu.Unlock()
	s.pushCommon(u, key)
}

// difference answers updates.getDifference from the account's sequence.
func (s *Server) difference(req *tg.UpdatesGetDifferenceRequest) tg.UpdatesDifferenceClass {
	s.calls["difference"]++
	state := tg.UpdatesState{Pts: s.pts, Date: int(s.f.Now.Unix())}
	if s.tooLong {
		s.tooLong = false
		return &tg.UpdatesDifferenceTooLong{Pts: s.pts}
	}
	out := &tg.UpdatesDifference{State: state}
	var keys []string
	for _, e := range s.events {
		if e.pts <= req.Pts {
			continue
		}
		if nm, ok := e.upd.(*tg.UpdateNewMessage); ok {
			out.NewMessages = append(out.NewMessages, nm.Message)
		} else {
			out.OtherUpdates = append(out.OtherUpdates, e.upd)
		}
	}
	for k, d := range s.dialogs {
		if _, user := d.peer.(*tg.PeerUser); user && !d.hidden {
			keys = append(keys, k)
		}
	}
	out.Users, _ = s.entities(keys...)
	if len(out.NewMessages)+len(out.OtherUpdates) == 0 {
		return &tg.UpdatesDifferenceEmpty{Date: state.Date}
	}
	return out
}

// OwnWrites is the account writing to a person from another of its devices.
func (s *Server) OwnWrites(userID int64, text string) {
	s.mu.Lock()
	key := "user:" + itoa(userID)
	d := s.dialogs[key]
	s.nextMsg++
	s.pts++
	m := &tg.Message{ID: s.nextMsg, Out: true, PeerID: d.peer, Message: text, Date: int(s.f.Now.Unix())}
	d.msgs = append(d.msgs, m)
	u := &tg.UpdateNewMessage{Message: m, Pts: s.pts, PtsCount: 1}
	s.mu.Unlock()
	s.pushCommon(u, key)
}
