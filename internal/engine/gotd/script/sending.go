package script

import (
	"github.com/gotd/td/tg"
)

// dialogSend answers messages.sendMessage to a person or a basic group of
// the list. An identifier used before is refused as a duplicate.
func (s *Server) dialogSend(req *tg.MessagesSendMessageRequest) (tg.UpdatesClass, bool, error) {
	var key string
	switch v := req.Peer.(type) {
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
	if _, used := s.sink[req.RandomID]; used {
		return nil, true, rpc("RANDOM_ID_DUPLICATE")
	}
	d := s.dialogs[key]
	s.nextMsg++
	m := &tg.Message{ID: s.nextMsg, Out: true, PeerID: d.peer, Message: req.Message, Date: int(s.f.Now.Unix())}
	if r, ok := req.ReplyTo.(*tg.InputReplyToMessage); ok {
		m.SetReplyTo(&tg.MessageReplyHeader{ReplyToMsgID: r.ReplyToMsgID})
	}
	d.msgs = append(d.msgs, m)
	s.sink[req.RandomID] = s.nextMsg
	s.calls["dialog_send:"+key]++
	return &tg.UpdateShortSentMessage{Out: true, ID: s.nextMsg, Pts: 1, PtsCount: 1, Date: 1}, true, nil
}

// SentUnder reports whether a send to a chat of the list went out under
// this identifier.
func (s *Server) SentUnder(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.sink[id]
	return ok
}

// Sent is how many messages the account sent to a person through the
// service.
func (s *Server) Sent(peerID int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls["dialog_send:user:"+itoa(peerID)]
}

// ReplyOf is the message a message of a person's or group's chat answers.
func (s *Server) ReplyOf(id int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, i := s.find(id)
	if d == nil {
		return 0
	}
	if h, ok := d.msgs[i].ReplyTo.(*tg.MessageReplyHeader); ok {
		return h.ReplyToMsgID
	}
	return 0
}
