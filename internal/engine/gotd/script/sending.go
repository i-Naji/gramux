package script

import (
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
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
	pts := s.own(1, func(pts int) tg.UpdateClass { return &tg.UpdateNewMessage{Message: m, Pts: pts, PtsCount: 1} })
	return &tg.UpdateShortSentMessage{Out: true, ID: s.nextMsg, Pts: pts, PtsCount: 1, Date: m.Date}, true, nil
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

// Text is the text of a message of a person's or group's chat; "" when
// there is no such message.
func (s *Server) Text(id int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, i := s.find(id); d != nil {
		return d.msgs[i].Message
	}
	return ""
}

// Revoked reports whether the last deletion was for everyone.
func (s *Server) Revoked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revoked
}

// Reaction is the account's reaction to a message.
func (s *Server) Reaction(id int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reactions[id]
}

// editMessage answers messages.editMessage in a person's or group's chat.
func (s *Server) editMessage(req *tg.MessagesEditMessageRequest) (tg.UpdatesClass, bool, error) {
	key, handled, err := s.dialogKey(req.Peer)
	if !handled || err != nil {
		return nil, handled, err
	}
	s.calls["edit_request"]++
	d, i := s.find(req.ID)
	if d == nil || d.key() != key {
		return nil, true, rpc("MESSAGE_ID_INVALID")
	}
	m := d.msgs[i]
	text, _ := req.GetMessage()
	switch {
	case !m.Out:
		return nil, true, tgerr.New(403, "MESSAGE_AUTHOR_REQUIRED")
	case text == m.Message:
		return nil, true, rpc("MESSAGE_NOT_MODIFIED")
	}
	s.calls["edit"]++
	m.Message = text
	m.SetEditDate(int(s.f.Now.Unix()))
	pts := s.own(1, func(pts int) tg.UpdateClass { return &tg.UpdateEditMessage{Message: m, Pts: pts, PtsCount: 1} })
	return &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateEditMessage{Message: m, Pts: pts, PtsCount: 1}}, Date: 1}, true, nil
}

// deleteMessages answers messages.deleteMessages for the chats of people
// and basic groups.
func (s *Server) deleteMessages(req *tg.MessagesDeleteMessagesRequest) *tg.MessagesAffectedMessages {
	for _, id := range req.ID {
		if d, i := s.find(id); d != nil {
			d.msgs = append(d.msgs[:i], d.msgs[i+1:]...)
			s.calls["delete"]++
		}
	}
	s.revoked = req.Revoke
	n := len(req.ID)
	pts := s.own(n, func(pts int) tg.UpdateClass { return &tg.UpdateDeleteMessages{Messages: req.ID, Pts: pts, PtsCount: n} })
	return &tg.MessagesAffectedMessages{Pts: pts, PtsCount: n}
}

// channelDelete answers channels.deleteMessages for a supergroup of the list.
func (s *Server) channelDelete(req *tg.ChannelsDeleteMessagesRequest) (*tg.MessagesAffectedMessages, bool, error) {
	d, handled, err := s.dialogChannel(req.Channel)
	if !handled || err != nil {
		return nil, handled, err
	}
	s.calls["channel_delete"]++
	kept := d.msgs[:0]
	for _, m := range d.msgs {
		gone := false
		for _, id := range req.ID {
			gone = gone || m.ID == id
		}
		if !gone {
			kept = append(kept, m)
		}
	}
	d.msgs = kept
	d.pts += len(req.ID)
	return &tg.MessagesAffectedMessages{Pts: d.pts, PtsCount: len(req.ID)}, true, nil
}

// forwardMessages answers messages.forwardMessages between chats of people
// and basic groups. Identifiers used before are refused as duplicates.
func (s *Server) forwardMessages(req *tg.MessagesForwardMessagesRequest) (tg.UpdatesClass, bool, error) {
	fromKey, handled, err := s.dialogKey(req.FromPeer)
	if !handled || err != nil {
		return nil, handled, err
	}
	toKey, handled, err := s.dialogKey(req.ToPeer)
	if !handled || err != nil {
		return nil, true, err
	}
	if len(req.ID) != len(req.RandomID) {
		return nil, true, rpc("RANDOM_ID_INVALID")
	}
	for _, r := range req.RandomID {
		if _, used := s.sink[r]; used {
			return nil, true, rpc("RANDOM_ID_DUPLICATE")
		}
	}
	to := s.dialogs[toKey]
	out := &tg.Updates{Date: 1}
	for i, id := range req.ID {
		d, at := s.find(id)
		if d == nil || d.key() != fromKey {
			return nil, true, rpc("MESSAGE_ID_INVALID")
		}
		s.nextMsg++
		m := &tg.Message{ID: s.nextMsg, Out: true, PeerID: to.peer, Message: d.msgs[at].Message, Date: int(s.f.Now.Unix())}
		m.SetFwdFrom(tg.MessageFwdHeader{FromID: d.peer, Date: d.msgs[at].Date})
		to.msgs = append(to.msgs, m)
		s.sink[req.RandomID[i]] = m.ID
		s.calls["forward:"+toKey]++
		s.own(1, func(pts int) tg.UpdateClass { return &tg.UpdateNewMessage{Message: m, Pts: pts, PtsCount: 1} })
		out.Updates = append(out.Updates, &tg.UpdateMessageID{ID: m.ID, RandomID: req.RandomID[i]},
			&tg.UpdateNewMessage{Message: m, Pts: s.pts, PtsCount: 1})
	}
	return out, true, nil
}

// sendReaction answers messages.sendReaction in a person's or group's chat.
func (s *Server) sendReaction(req *tg.MessagesSendReactionRequest) (tg.UpdatesClass, bool, error) {
	key, handled, err := s.dialogKey(req.Peer)
	if !handled || err != nil {
		return nil, handled, err
	}
	if d, _ := s.find(req.MsgID); d == nil || d.key() != key {
		return nil, true, rpc("MESSAGE_ID_INVALID")
	}
	if s.dialogs[key].self {
		// Reactions in Saved Messages are tags, a Premium feature.
		return nil, true, tgerr.New(403, "PREMIUM_ACCOUNT_REQUIRED")
	}
	if s.reactions == nil {
		s.reactions = map[int]string{}
	}
	list, _ := req.GetReaction()
	if len(list) == 0 {
		delete(s.reactions, req.MsgID)
		return &tg.Updates{Date: 1}, true, nil
	}
	e, ok := list[0].(*tg.ReactionEmoji)
	allowed := map[string]bool{"👍": true, "👎": true, "❤": true, "🔥": true, "😁": true}
	if !ok || !allowed[e.Emoticon] {
		return nil, true, rpc("REACTION_INVALID")
	}
	s.reactions[req.MsgID] = e.Emoticon
	return &tg.Updates{Date: 1}, true, nil
}

// pin answers messages.updatePinnedMessage in a person's or group's chat.
func (s *Server) pin(req *tg.MessagesUpdatePinnedMessageRequest) (tg.UpdatesClass, bool, error) {
	key, handled, err := s.dialogKey(req.Peer)
	if !handled || err != nil {
		return nil, handled, err
	}
	d := s.dialogs[key]
	if found, _ := s.find(req.ID); found != d {
		return nil, true, rpc("MESSAGE_ID_INVALID")
	}
	s.calls["pin"]++
	if d.pins == nil {
		d.pins = map[int]bool{}
	}
	if req.Unpin {
		delete(d.pins, req.ID)
	} else {
		d.pins[req.ID] = true
	}
	return &tg.Updates{Date: 1}, true, nil
}

// pollOf builds the poll a message carries from what was sent.
func pollMedia(in *tg.InputMediaPoll) *tg.MessageMediaPoll {
	p := in.Poll
	res := tg.PollResults{}
	var results []tg.PollAnswerVoters
	for _, a := range p.Answers {
		if v, ok := a.(*tg.PollAnswer); ok {
			results = append(results, tg.PollAnswerVoters{Option: v.Option})
		}
	}
	res.SetResults(results)
	res.SetTotalVoters(0)
	return &tg.MessageMediaPoll{Poll: p, Results: res}
}

// vote answers messages.sendVote.
func (s *Server) vote(req *tg.MessagesSendVoteRequest) (tg.UpdatesClass, bool, error) {
	key, handled, err := s.dialogKey(req.Peer)
	if !handled || err != nil {
		return nil, handled, err
	}
	d, i := s.find(req.MsgID)
	if d == nil || d.key() != key {
		return nil, true, rpc("MESSAGE_ID_INVALID")
	}
	media, ok := d.msgs[i].Media.(*tg.MessageMediaPoll)
	if !ok {
		return nil, true, rpc("MESSAGE_POLL_CLOSED")
	}
	if len(req.Options) > 1 && !media.Poll.MultipleChoice {
		return nil, true, rpc("OPTIONS_TOO_MUCH")
	}
	chosen := map[string]bool{}
	for _, o := range req.Options {
		known := false
		for _, r := range media.Results.Results {
			known = known || string(r.Option) == string(o)
		}
		if !known {
			return nil, true, rpc("OPTION_INVALID")
		}
		chosen[string(o)] = true
	}
	total := 0
	for j := range media.Results.Results {
		r := &media.Results.Results[j]
		if r.Chosen {
			r.Voters--
		}
		r.Chosen = chosen[string(r.Option)]
		if r.Chosen {
			r.Voters++
		}
		total += r.Voters
	}
	if len(chosen) > 0 {
		media.Results.SetTotalVoters(1)
	} else {
		media.Results.SetTotalVoters(0)
	}
	_ = total
	s.calls["vote"]++
	return &tg.Updates{Date: 1}, true, nil
}

// PollOf is the poll as the account sent it.
func (s *Server) PollOf(id int) *tg.InputMediaPoll {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.polls[id]
}

// ownMessage records a message the account sent to a chat that is not in the
// list, and returns its position.
func (s *Server) ownMessage(id int, peer tg.PeerClass, text string) int {
	m := &tg.Message{ID: id, Out: true, PeerID: peer, Message: text, Date: int(s.f.Now.Unix())}
	return s.own(1, func(pts int) tg.UpdateClass { return &tg.UpdateNewMessage{Message: m, Pts: pts, PtsCount: 1} })
}
