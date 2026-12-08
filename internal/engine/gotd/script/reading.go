package script

import (
	"sort"
	"strings"

	"github.com/gotd/td/tg"
)

// GiveHistory fills a chat of the list with n messages, oldest first. In a
// private chat every third is a photo and every fifth a voice note; in a
// group the senders take turns.
func (s *Server) GiveHistory(peerID int64, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := "user:" + itoa(peerID)
	if s.dialogs[key] == nil {
		key = "chat:" + itoa(peerID)
	}
	d := s.dialogs[key]
	d.msgs = nil
	for i := range n {
		s.nextMsg++
		m := &tg.Message{ID: s.nextMsg, PeerID: d.peer, Message: "message " + itoa(int64(i)), Date: int(s.f.Now.Unix()) - (n-i)*60}
		switch d.peer.(type) {
		case *tg.PeerUser:
			m.Out = i%4 == 3
			if !m.Out {
				m.FromID = d.peer
			}
			switch {
			case i%3 == 0:
				m.Media = &tg.MessageMediaPhoto{Photo: &tg.PhotoEmpty{ID: int64(i)}}
			case i%5 == 1:
				doc := &tg.Document{ID: int64(i), MimeType: "audio/ogg", Thumbs: nil, VideoThumbs: nil,
					Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeAudio{Voice: true, Duration: 3}}}
				m.Media = &tg.MessageMediaDocument{Document: doc}
			}
		default:
			m.FromID = &tg.PeerUser{UserID: []int64{501, 502}[i%2]}
		}
		d.msgs = append(d.msgs, m)
	}
}

// dialogHistory answers messages.getHistory for a person or a basic group
// of the list: newest first, below OffsetID and above MinID.
func (s *Server) dialogHistory(req *tg.MessagesGetHistoryRequest) (tg.MessagesMessagesClass, bool, error) {
	var key string
	switch v := req.Peer.(type) {
	case *tg.InputPeerChannel:
		key = "channel:" + itoa(v.ChannelID)
		if s.dialogs[key] == nil {
			return nil, false, nil
		}
		if v.AccessHash != hashOf(v.ChannelID) {
			return nil, true, rpc("CHANNEL_INVALID")
		}
	case *tg.InputPeerUser:
		key = "user:" + itoa(v.UserID)
		if d := s.dialogs[key]; d == nil || d.bot {
			return nil, false, nil
		}
		if v.AccessHash != hashOf(v.UserID) {
			return nil, true, rpc("PEER_ID_INVALID")
		}
	case *tg.InputPeerChat:
		key = "chat:" + itoa(v.ChatID)
		if s.dialogs[key] == nil {
			return nil, true, rpc("PEER_ID_INVALID")
		}
	default:
		return nil, false, nil
	}
	s.calls["dialog_history"]++
	d := s.dialogs[key]
	out := &tg.MessagesMessages{}
	// Newest first from the first message below OffsetID, moved by
	// AddOffset: a negative one starts that many messages newer.
	start := 0
	if req.OffsetID != 0 {
		start = len(d.msgs)
		for i := len(d.msgs) - 1; i >= 0; i-- {
			if d.msgs[i].ID < req.OffsetID {
				start = len(d.msgs) - 1 - i
				break
			}
		}
	}
	start = max(0, start+req.AddOffset)
	for i := len(d.msgs) - 1 - start; i >= 0 && len(out.Messages) < req.Limit; i-- {
		m := d.msgs[i]
		if m.ID <= req.MinID {
			continue
		}
		out.Messages = append(out.Messages, m)
	}
	out.Users, out.Chats = s.entities("user:501", "user:502", key)
	return out, true, nil
}

// dialogSearch answers messages.search in a person's or basic group's chat:
// newest first, below OffsetID, plain substring match.
func (s *Server) dialogSearch(req *tg.MessagesSearchRequest) (tg.MessagesMessagesClass, bool, error) {
	key, handled, err := s.dialogKey(req.Peer)
	if !handled || err != nil {
		return nil, handled, err
	}
	s.calls["dialog_search"]++
	d := s.dialogs[key]
	_, pinnedOnly := req.Filter.(*tg.InputMessagesFilterPinned)
	out := &tg.MessagesMessagesSlice{}
	for i := len(d.msgs) - 1; i >= 0; i-- {
		m := d.msgs[i]
		if (req.OffsetID != 0 && m.ID >= req.OffsetID) || !strings.Contains(strings.ToLower(m.Message), strings.ToLower(req.Q)) {
			continue
		}
		if pinnedOnly && !d.pins[m.ID] {
			continue
		}
		out.Count++
		if len(out.Messages) < req.Limit {
			out.Messages = append(out.Messages, m)
		}
	}
	out.Users, out.Chats = s.entities("user:501", "user:502", key)
	return out, true, nil
}

// searchGlobal answers messages.searchGlobal over every chat of the list:
// newest first, continuing below (OffsetRate, OffsetID).
func (s *Server) searchGlobal(req *tg.MessagesSearchGlobalRequest) *tg.MessagesMessagesSlice {
	s.calls["search_global"]++
	type hit struct {
		key string
		m   *tg.Message
	}
	var hits []hit
	for k, d := range s.dialogs {
		_, user := d.peer.(*tg.PeerUser)
		switch {
		case req.UsersOnly && !user,
			req.GroupsOnly && !(isChat(d.peer) || (d.pts > 0 && !d.channel)),
			req.BroadcastsOnly && !d.channel:
			continue
		}
		for _, m := range d.msgs {
			if strings.Contains(strings.ToLower(m.Message), strings.ToLower(req.Q)) {
				hits = append(hits, hit{k, m})
			}
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].m.Date != hits[j].m.Date {
			return hits[i].m.Date > hits[j].m.Date
		}
		return hits[i].m.ID > hits[j].m.ID
	})
	out := &tg.MessagesMessagesSlice{Count: len(hits)}
	keys := []string{"user:501", "user:502"}
	for _, h := range hits {
		if req.OffsetRate != 0 && (h.m.Date > req.OffsetRate || (h.m.Date == req.OffsetRate && h.m.ID >= req.OffsetID)) {
			continue
		}
		if len(out.Messages) == req.Limit {
			break
		}
		out.Messages = append(out.Messages, h.m)
		keys = append(keys, h.key)
		out.SetNextRate(h.m.Date)
	}
	out.Users, out.Chats = s.entities(keys...)
	return out
}

// Say puts a text message in a private chat and returns its ID.
func (s *Server) Say(peerID int64, text string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.post(peerID, &tg.Message{Message: text})
}

// dialogMessages answers messages.getMessages for messages of the list's
// private chats and groups.
func (s *Server) dialogMessages(req *tg.MessagesGetMessagesRequest) (tg.MessagesMessagesClass, bool) {
	out := &tg.MessagesMessages{}
	for _, in := range req.ID {
		want, ok := in.(*tg.InputMessageID)
		if !ok {
			continue
		}
		for _, d := range s.dialogs {
			for _, m := range d.msgs {
				if _, user := d.peer.(*tg.PeerUser); (user || isChat(d.peer)) && m.ID == want.ID {
					out.Messages = append(out.Messages, m)
				}
			}
		}
	}
	if len(out.Messages) == 0 {
		return nil, false
	}
	return out, true
}

// channelMessages answers channels.getMessages for a supergroup of the list.
func (s *Server) channelMessages(req *tg.ChannelsGetMessagesRequest) (tg.MessagesMessagesClass, bool, error) {
	d, handled, err := s.dialogChannel(req.Channel)
	if !handled || err != nil {
		return nil, handled, err
	}
	out := &tg.MessagesChannelMessages{Pts: d.pts}
	for _, in := range req.ID {
		want, ok := in.(*tg.InputMessageID)
		if !ok {
			continue
		}
		found := false
		for _, m := range d.msgs {
			if m.ID == want.ID {
				out.Messages, found = append(out.Messages, m), true
			}
		}
		if !found {
			out.Messages = append(out.Messages, &tg.MessageEmpty{ID: want.ID})
		}
	}
	_, out.Chats = s.entities(d.key())
	return out, true, nil
}
