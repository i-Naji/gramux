package script

import (
	"fmt"
	"github.com/i-Naji/gramux/internal/fixture"
	"sort"
	"strings"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type channel struct {
	label, username, invite string
	id, hash                int64
	member, pending         bool
	needsApproval, closed   bool
	msgs                    map[int]fixture.Message
	edits                   map[int]int // message ID -> edit date
	pts                     int
	log                     []event
}

// event is one entry of a channel's update sequence.
type event struct {
	pts  int
	kind string // "new", "edit" or "delete"
	id   int
}

// Sources maps each label to the reference its owner would configure.
func (s *Server) Sources() map[string]string {
	out := map[string]string{}
	for l, c := range s.byLabel {
		if c.username != "" {
			out[l] = "@" + c.username
		} else {
			out[l] = "+" + c.invite
		}
	}
	return out
}

// Stall makes history of a source repeat its first batch forever.
func (s *Server) Stall(label string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stall[label] = true
}

func (s *Server) chat(c *channel) *tg.Channel {
	return &tg.Channel{
		ID: c.id, AccessHash: c.hash, Title: c.label, Username: c.username,
		Left: !c.member, Broadcast: true, Photo: &tg.ChatPhotoEmpty{}, Date: 1,
	}
}

func (s *Server) byInput(id, hash int64) (*channel, error) {
	c := s.byID[id]
	if c == nil || c.hash != hash {
		return nil, rpc("CHANNEL_INVALID")
	}
	return c, nil
}

func (s *Server) inputChannel(in tg.InputChannelClass) (*channel, error) {
	v, ok := in.(*tg.InputChannel)
	if !ok {
		return nil, rpc("CHANNEL_INVALID")
	}
	return s.byInput(v.ChannelID, v.AccessHash)
}

// readablePeer checks the access hash and that the account may read.
func (s *Server) readablePeer(in tg.InputPeerClass) (*channel, error) {
	v, ok := in.(*tg.InputPeerChannel)
	if !ok {
		return nil, rpc("PEER_ID_INVALID")
	}
	c, err := s.byInput(v.ChannelID, v.AccessHash)
	if err != nil {
		return nil, err
	}
	if !c.member && c.username == "" {
		return nil, rpc("CHANNEL_PRIVATE")
	}
	return c, nil
}

func (s *Server) message(c *channel, m fixture.Message) *tg.Message {
	out := &tg.Message{
		ID: m.ID, PeerID: &tg.PeerChannel{ChannelID: c.id}, Date: int(m.Date.Unix()),
		Message: m.Text, Post: true, PostAuthor: m.Author,
	}
	if peer, id, ok := m.ForwardOrigin(); ok {
		if origin := s.byLabel[peer]; origin != nil {
			out.FwdFrom = tg.MessageFwdHeader{FromID: &tg.PeerChannel{ChannelID: origin.id}, ChannelPost: id, Date: out.Date}
		}
	}
	if m.ReplyTo != 0 {
		out.ReplyTo = &tg.MessageReplyHeader{ReplyToMsgID: m.ReplyTo}
	}
	if at, ok := c.edits[m.ID]; ok {
		out.EditDate = at
	}
	return out
}

func (s *Server) page(c *channel, ids []int) *tg.MessagesChannelMessages {
	out := &tg.MessagesChannelMessages{Pts: c.pts, Chats: []tg.ChatClass{s.chat(c)}}
	for _, id := range ids {
		if m, ok := c.msgs[id]; ok {
			out.Messages = append(out.Messages, s.message(c, m))
		}
	}
	out.Count = len(out.Messages)
	return out
}

// batches returns the listed pages for the fixture's own account and one
// newest-first page for any other.
func (s *Server) batches(c *channel) [][]int {
	if s.owner {
		return s.f.HistoryPages[c.label]
	}
	ids := make([]int, 0, len(c.msgs))
	for id := range c.msgs {
		ids = append(ids, id)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(ids)))
	return [][]int{ids}
}

// research answers the requests about the fixture's public channels.
func (s *Server) research(input bin.Encoder, output bin.Decoder) error {
	switch req := input.(type) {
	case *tg.ContactsResolveUsernameRequest:
		for _, c := range s.byLabel {
			if c.username != "" && c.username == req.Username {
				s.calls["resolve:"+c.label]++
				return reply(output, &tg.ContactsResolvedPeer{
					Peer: &tg.PeerChannel{ChannelID: c.id}, Chats: []tg.ChatClass{s.chat(c)},
				})
			}
		}
		s.calls["resolve_unknown"]++
		return rpc("USERNAME_NOT_OCCUPIED")

	case *tg.MessagesCheckChatInviteRequest:
		c := s.byInvite(req.Hash)
		if c == nil {
			return rpc("INVITE_HASH_INVALID")
		}
		s.calls["check_invite:"+c.label]++
		if c.member {
			return reply(output, &tg.ChatInviteAlready{Chat: s.chat(c)})
		}
		return reply(output, &tg.ChatInvite{
			Channel: true, Broadcast: true, RequestNeeded: c.needsApproval,
			Title: c.label, Photo: &tg.PhotoEmpty{}, ParticipantsCount: 1,
		})

	case *tg.MessagesImportChatInviteRequest:
		c := s.byInvite(req.Hash)
		switch {
		case c == nil:
			return rpc("INVITE_HASH_INVALID")
		case c.member:
			return rpc("USER_ALREADY_PARTICIPANT")
		case c.closed:
			s.calls["join:"+c.label]++
			return rpc("INVITE_HASH_EXPIRED")
		case c.needsApproval:
			// Counted every time, so a repeated request is visible.
			s.calls["join_request:"+c.label]++
			c.pending = true
			if s.loseJoin {
				s.loseJoin = false
				return errNoReply
			}
			return rpc("INVITE_REQUEST_SENT")
		}
		s.calls["join:"+c.label]++
		c.member = true
		return reply(output, &tg.MessagesChatInviteJoinResultOk{
			Updates: &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateChannel{ChannelID: c.id}}, Chats: []tg.ChatClass{s.chat(c)}, Date: 1},
		})

	case *tg.ChannelsJoinChannelRequest:
		c, err := s.inputChannel(req.Channel)
		if err != nil {
			return err
		}
		s.calls["join:"+c.label]++
		c.member = true
		return reply(output, &tg.MessagesChatInviteJoinResultOk{
			Updates: &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateChannel{ChannelID: c.id}}, Chats: []tg.ChatClass{s.chat(c)}, Date: 1},
		})

	case *tg.ChannelsGetChannelsRequest:
		res := &tg.MessagesChats{}
		for _, in := range req.ID {
			c, err := s.inputChannel(in)
			if err != nil {
				return err
			}
			s.calls["membership:"+c.label]++
			res.Chats = append(res.Chats, s.chat(c))
		}
		return reply(output, res)

	case *tg.MessagesSearchRequest:
		c, err := s.readablePeer(req.Peer)
		if err != nil {
			return err
		}
		s.calls["search:"+c.label]++
		listed := s.batches(c)[0]
		if s.owner {
			listed = s.f.SearchHits[c.label]
		}
		// Raw substring only: server search does not fold Persian forms.
		var hits []int
		for _, id := range listed {
			if m, ok := c.msgs[id]; ok && strings.Contains(strings.ToLower(m.Text), strings.ToLower(req.Q)) {
				hits = append(hits, id)
			}
		}
		return reply(output, s.page(c, hits))

	case *tg.MessagesGetHistoryRequest:
		c, err := s.readablePeer(req.Peer)
		if err != nil {
			return err
		}
		s.calls["history:"+c.label]++
		// The fixture lists the exact batches of its initial state. Once a
		// channel has changed, or where none are listed, pages follow the
		// server rule instead: newest first, and an offset with add_offset
		// -1 starts at the offset record itself.
		if listed := s.f.HistoryPages[c.label]; s.owner && len(c.log) == 0 && len(listed) > 0 {
			next := 0
			if req.OffsetID != 0 {
				next = -1
				for i, b := range listed {
					if len(b) > 0 && b[len(b)-1] == req.OffsetID {
						next = i + 1
					}
				}
				if next < 0 || req.AddOffset != -1 {
					return rpc("MSG_ID_INVALID")
				}
			}
			switch {
			case s.stall[c.label]:
				return reply(output, s.page(c, listed[0]))
			case next >= len(listed):
				return reply(output, s.page(c, nil))
			}
			return reply(output, s.page(c, listed[next]))
		}
		if req.OffsetID != 0 && req.AddOffset != -1 {
			return rpc("MSG_ID_INVALID")
		}
		var ids []int
		for id := range c.msgs {
			if req.OffsetID == 0 || s.stall[c.label] || id <= req.OffsetID {
				ids = append(ids, id)
			}
		}
		sort.Sort(sort.Reverse(sort.IntSlice(ids)))
		if limit := max(req.Limit, 1); len(ids) > limit {
			ids = ids[:limit]
		}
		return reply(output, s.page(c, ids))

	case *tg.ChannelsExportMessageLinkRequest:
		c, err := s.inputChannel(req.Channel)
		if err != nil {
			return err
		}
		if !c.member && c.username == "" {
			return rpc("CHANNEL_PRIVATE")
		}
		m, ok := c.msgs[req.ID]
		if !ok {
			return rpc("MESSAGE_ID_INVALID")
		}
		s.calls["link:"+c.label]++
		return reply(output, &tg.ExportedMessageLink{Link: m.Link, HTML: m.Link})

	case *tg.ChannelsGetMessagesRequest:
		c, err := s.inputChannel(req.Channel)
		if err != nil {
			return err
		}
		if !c.member && c.username == "" {
			return rpc("CHANNEL_PRIVATE")
		}
		s.calls["fetch:"+c.label]++
		res := &tg.MessagesChannelMessages{Pts: c.pts, Chats: []tg.ChatClass{s.chat(c)}}
		for _, in := range req.ID {
			id, ok := in.(*tg.InputMessageID)
			if !ok {
				return rpc("MESSAGE_ID_INVALID")
			}
			if m, ok := c.msgs[id.ID]; ok {
				res.Messages = append(res.Messages, s.message(c, m))
			} else {
				res.Messages = append(res.Messages, &tg.MessageEmpty{ID: id.ID})
			}
		}
		res.Count = len(res.Messages)
		return reply(output, res)

	case *tg.ChannelsGetFullChannelRequest:
		c, err := s.inputChannel(req.Channel)
		if err != nil {
			return err
		}
		if !c.member && c.username == "" {
			return rpc("CHANNEL_PRIVATE")
		}
		s.calls["full:"+c.label]++
		return reply(output, &tg.MessagesChatFull{
			FullChat: &tg.ChannelFull{ID: c.id, ChatPhoto: &tg.PhotoEmpty{}, Pts: c.pts},
			Chats:    []tg.ChatClass{s.chat(c)},
		})

	case *tg.MessagesSendMessageRequest:
		if _, self := req.Peer.(*tg.InputPeerSelf); !self {
			return rpc("PEER_ID_INVALID")
		}
		s.calls["send:self"]++
		if s.dropTx {
			s.dropTx = false
			return errNoReply
		}
		if err := s.rejectTx; err != nil {
			s.rejectTx = nil
			return err
		}
		if _, used := s.sink[req.RandomID]; used {
			return rpc("RANDOM_ID_DUPLICATE")
		}
		// The sink is written first, so a lost reply still leaves a record
		// of the side effect.
		s.sink[req.RandomID] = 9001 + len(s.sink)
		if s.loseAck {
			s.loseAck = false
			return errNoReply
		}
		id := s.sink[req.RandomID]
		return reply(output, &tg.UpdateShortSentMessage{Out: true, ID: id, Pts: s.ownMessage(id, &tg.PeerUser{UserID: 1}, req.Message), PtsCount: 1, Date: 1})

	case *tg.UpdatesGetStateRequest:
		return reply(output, &tg.UpdatesState{Pts: s.pts, Date: 1})

	case *tg.UpdatesGetDifferenceRequest:
		return reply(output, s.difference(req))

	case *tg.MessagesGetDialogsRequest:
		res, err := s.getDialogs(req)
		if err != nil {
			return err
		}
		return reply(output, res)

	case *tg.MessagesGetPeerDialogsRequest:
		res, err := s.getPeerDialogs(req)
		if err != nil {
			return err
		}
		return reply(output, res)

	case *tg.UpdatesGetChannelDifferenceRequest:
		if res, listed := s.channelDifference(req); listed {
			return reply(output, res)
		}
		c, err := s.inputChannel(req.Channel)
		if err != nil {
			return err
		}
		if !c.member && c.username == "" {
			return rpc("CHANNEL_PRIVATE")
		}
		s.calls["channel_diff:"+c.label]++
		var pending []event
		for _, e := range c.log {
			if e.pts > req.Pts {
				pending = append(pending, e)
			}
		}
		chats := []tg.ChatClass{s.chat(c)}
		switch {
		case len(pending) == 0:
			return reply(output, &tg.UpdatesChannelDifferenceEmpty{Final: true, Pts: c.pts})
		case s.TooLongOver > 0 && len(pending) > s.TooLongOver:
			// Only the newest message comes back. Edits and deletions
			// inside the gap are not described anywhere in this reply.
			top := 0
			for id := range c.msgs {
				top = max(top, id)
			}
			res := &tg.UpdatesChannelDifferenceTooLong{
				Final: true, Chats: chats,
				Dialog: &tg.Dialog{Peer: &tg.PeerChannel{ChannelID: c.id}, TopMessage: top, Pts: c.pts},
			}
			if m, ok := c.msgs[top]; ok {
				res.Messages = []tg.MessageClass{s.message(c, m)}
			}
			return reply(output, res)
		}
		n := min(len(pending), max(s.SliceLimit, 1))
		res := &tg.UpdatesChannelDifference{Final: n == len(pending), Pts: pending[n-1].pts, Chats: chats}
		for _, e := range pending[:n] {
			if u := s.update(c, e); u != nil {
				if nm, ok := u.(*tg.UpdateNewChannelMessage); ok {
					res.NewMessages = append(res.NewMessages, nm.Message)
				} else {
					res.OtherUpdates = append(res.OtherUpdates, u)
				}
			}
		}
		return reply(output, res)
	}
	return tgerr.New(500, "METHOD_NOT_SCRIPTED")
}

// update renders one event as the update a client receives. An event about a
// message that has since been deleted renders as nothing, as on Telegram.
func (s *Server) update(c *channel, e event) tg.UpdateClass {
	if e.kind == "delete" {
		return &tg.UpdateDeleteChannelMessages{ChannelID: c.id, Messages: []int{e.id}, Pts: e.pts, PtsCount: 1}
	}
	m, ok := c.msgs[e.id]
	if !ok {
		return nil
	}
	if e.kind == "edit" {
		return &tg.UpdateEditChannelMessage{Message: s.message(c, m), Pts: e.pts, PtsCount: 1}
	}
	return &tg.UpdateNewChannelMessage{Message: s.message(c, m), Pts: e.pts, PtsCount: 1}
}

// record appends an event and returns the envelope to push to a connected
// client, if one is attached.
func (s *Server) record(c *channel, kind string, id int) func() {
	c.pts++
	e := event{pts: c.pts, kind: kind, id: id}
	c.log = append(c.log, e)
	push, u := s.push, s.update(c, e)
	if push == nil || u == nil || (!c.member && c.username == "") {
		return func() {}
	}
	// A pushed update crosses the wire like a reply does. Without the round
	// trip the optional fields would carry no flags and gotd would read the
	// channel as having no access hash.
	var (
		buf bin.Buffer
		box tg.UpdatesBox
	)
	env := &tg.Updates{Updates: []tg.UpdateClass{u}, Chats: []tg.ChatClass{s.chat(c)}, Date: 1}
	if err := env.Encode(&buf); err != nil {
		panic("script: encode pushed update: " + err.Error())
	}
	if err := box.Decode(&buf); err != nil {
		panic("script: decode pushed update: " + err.Error())
	}
	return func() { push(box.Updates) }
}

// Post publishes a new message in a channel.
func (s *Server) Post(label string, id int, text string, at time.Time) {
	s.mu.Lock()
	c := s.byLabel[label]
	c.msgs[id] = fixture.Message{
		Tenant: s.acct.Tenant, Account: s.acct.User, Peer: label, ID: id, Date: at, Text: text,
		Author: "author-" + label, Link: fmt.Sprintf("fixture://%s/%s/%d", s.acct, label, id), Public: c.username != "",
	}
	push := s.record(c, "new", id)
	s.mu.Unlock()
	push()
}

// Edit replaces the text of a message.
func (s *Server) Edit(label string, id int, text string) {
	s.mu.Lock()
	c := s.byLabel[label]
	m := c.msgs[id]
	m.Text = text
	c.msgs[id] = m
	c.edits[id] = int(m.Date.Unix()) + 3600
	push := s.record(c, "edit", id)
	s.mu.Unlock()
	push()
}

// Delete removes a message.
func (s *Server) Delete(label string, id int) {
	s.mu.Lock()
	c := s.byLabel[label]
	delete(c.msgs, id)
	push := s.record(c, "delete", id)
	s.mu.Unlock()
	push()
}

// Approve accepts the account's pending join request.
func (s *Server) Approve(label string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.byLabel[label]
	c.member, c.pending = true, false
}

func (s *Server) byInvite(hash string) *channel {
	for _, c := range s.byLabel {
		if c.invite != "" && c.invite == hash {
			return c
		}
	}
	return nil
}

// Break arms one fault for the next send: apply it and lose the reply, or
// lose the request before it is applied.
func (s *Server) Break(loseAck, drop bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loseAck, s.dropTx = loseAck, drop
}

// LoseNextJoinAnswer makes the server apply the next join request and never
// answer it, as when the connection or the process dies in between.
func (s *Server) LoseNextJoinAnswer() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loseJoin = true
}

// CloseInvite makes the invite link of a channel stop working.
func (s *Server) CloseInvite(label string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byLabel[label].closed = true
}

// SinkSize returns how many sends the server applied.
func (s *Server) SinkSize() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sink)
}

// RejectNextSend answers the next send with an RPC error, without applying it.
func (s *Server) RejectNextSend(code int, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejectTx = tgerr.New(code, msg)
}

// ChannelID returns the server's ID of a source, which a client learns only
// once Telegram reveals the channel.
func (s *Server) ChannelID(label string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byLabel[label].id
}
