package script

import (
	"sort"

	"github.com/gotd/td/tgerr"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine/botscript"
)

// BotID is the user ID of the scripted bot.
const BotID = 7777

// botHash is the bot's access hash as this account sees it.
func (s *Server) botHash() int64 {
	h := int64(s.f.Seed)*7919 + BotID
	for _, b := range []byte(s.acct.String()) {
		h = h*131 + int64(b)
	}
	return h
}

// Bot returns this account's chat with the scripted bot.
func (s *Server) Bot() *botscript.Chat { return s.bot }

// SilenceNextCallback makes the bot take the next press and not answer it.
func (s *Server) SilenceNextCallback() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.silent = true
}

// FailNextGetMessages makes the next read of a message by ID fail with a
// server error.
func (s *Server) FailNextGetMessages() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failGet = 2
}

// FailNextCallback makes the next press fail with a server error, without
// saying whether the bot was told.
func (s *Server) FailNextCallback() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failCB = true
}

// BotSays adds a message of the bot with one row of buttons of the named
// kinds: "buy", "login", "password" (a callback that needs the account's
// password), "approve" (of an approval card) and "webapp". It returns the message ID.
func (s *Server) BotSays(text string, kinds ...string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var row []tg.KeyboardInlineButton
	for _, k := range kinds {
		switch k {
		case "buy":
			row = append(row, tg.KeyboardInlineButton{Text: "Pay", Type: &tg.InlineButtonTypeBuy{}})
		case "login":
			row = append(row, tg.KeyboardInlineButton{Text: "Log in", Type: &tg.InlineButtonTypeURLAuth{URL: "https://example.org/login", ButtonID: 1}})
		case "password":
			row = append(row, tg.KeyboardInlineButton{Text: "Transfer", Type: &tg.InlineButtonTypeCallback{Data: []byte("transfer"), RequiresPassword: true}})
		case "approve":
			row = append(row, tg.KeyboardInlineButton{Text: "✅ Approve", Type: &tg.InlineButtonTypeCallback{Data: []byte("apv:y:1a2b3c4d5e:nonce")}})
		case "webapp":
			row = append(row, tg.KeyboardInlineButton{Text: "Open app", Type: &tg.InlineButtonTypeWebView{URL: "https://example.org/app"}})
		}
	}
	id := 4001 + len(s.botExtra)
	s.botExtra = append(s.botExtra, &tg.Message{
		ID: id, PeerID: &tg.PeerUser{UserID: BotID}, FromID: &tg.PeerUser{UserID: BotID}, Message: text, Date: 1,
		ReplyMarkup: &tg.ReplyInlineMarkup{Rows: []tg.KeyboardInlineButtonRow{{Buttons: row}}},
	})
	return id
}

// PersonSays adds a message with a callback button to the account's chat
// with a person, and returns its ID. Message IDs outside channels are shared
// by all of an account's chats, so a request can name it.
func (s *Server) PersonSays(text, button string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.foreign = &tg.Message{
		ID: 3001, PeerID: &tg.PeerUser{UserID: 4242}, FromID: &tg.PeerUser{UserID: 4242}, Message: text, Date: 1,
		ReplyMarkup: &tg.ReplyInlineMarkup{Rows: []tg.KeyboardInlineButtonRow{{Buttons: []tg.KeyboardInlineButton{
			{Text: button, Type: &tg.InlineButtonTypeCallback{Data: []byte("x")}},
		}}}},
	}
	return s.foreign.ID
}

func (s *Server) botUser() *tg.User {
	return &tg.User{ID: BotID, AccessHash: s.botHash(), Bot: true, Username: botscript.Username[1:], FirstName: botscript.Title}
}

func botMessage(m botscript.Message) *tg.Message {
	out := &tg.Message{
		ID: m.ID, Out: m.Out, PeerID: &tg.PeerUser{UserID: BotID}, Message: m.Text, Date: int(m.Date.Unix()),
	}
	if !m.Out {
		out.FromID = &tg.PeerUser{UserID: BotID}
	}
	if !m.Edited.IsZero() {
		out.EditDate = int(m.Edited.Unix())
	}
	switch {
	case len(m.Inline) > 0:
		var rows []tg.KeyboardInlineButtonRow
		for _, r := range m.Inline {
			var row []tg.KeyboardInlineButton
			for _, b := range r {
				if b.URL != "" {
					row = append(row, tg.KeyboardInlineButton{Text: b.Text, Type: &tg.InlineButtonTypeURL{URL: b.URL}})
				} else {
					row = append(row, tg.KeyboardInlineButton{Text: b.Text, Type: &tg.InlineButtonTypeCallback{Data: []byte(b.Data)}})
				}
			}
			rows = append(rows, tg.KeyboardInlineButtonRow{Buttons: row})
		}
		out.ReplyMarkup = &tg.ReplyInlineMarkup{Rows: rows}
	case len(m.Reply) > 0:
		var rows []tg.KeyboardButtonRow
		for _, r := range m.Reply {
			var row []tg.KeyboardButton
			for _, text := range r {
				row = append(row, tg.KeyboardButton{Text: text, Type: &tg.ButtonTypeDefault{}})
			}
			rows = append(rows, tg.KeyboardButtonRow{Buttons: row})
		}
		out.ReplyMarkup = &tg.ReplyKeyboardMarkup{Rows: rows}
	}
	return out
}

// botChat lists the chat, oldest first.
func (s *Server) botChat() []*tg.Message {
	out := append([]*tg.Message(nil), s.botExtra...)
	for _, m := range s.bot.Messages() {
		out = append(out, botMessage(m))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Server) isBot(p tg.InputPeerClass) bool {
	u, ok := p.(*tg.InputPeerUser)
	return ok && u.UserID == BotID && u.AccessHash == s.botHash()
}

// botRequest answers the requests of a chat with the bot. handled is false
// for every other request.
func (s *Server) botRequest(input bin.Encoder, output bin.Decoder) (handled bool, err error) {
	switch req := input.(type) {
	case *tg.ContactsResolveUsernameRequest:
		if req.Username == botscript.Person {
			s.calls["resolve_person"]++
			return true, reply(output, &tg.ContactsResolvedPeer{
				Peer:  &tg.PeerUser{UserID: 4242},
				Users: []tg.UserClass{&tg.User{ID: 4242, AccessHash: 99, Username: botscript.Person, FirstName: "Some"}},
			})
		}
		if req.Username != botscript.Username[1:] {
			return false, nil
		}
		s.calls["resolve_bot"]++
		return true, reply(output, &tg.ContactsResolvedPeer{
			Peer: &tg.PeerUser{UserID: BotID}, Users: []tg.UserClass{s.botUser()},
		})

	case *tg.MessagesGetHistoryRequest:
		if _, user := req.Peer.(*tg.InputPeerUser); !user {
			return false, nil
		}
		if !s.isBot(req.Peer) {
			return true, rpc("PEER_ID_INVALID")
		}
		s.calls["bot_history"]++
		var list []tg.MessageClass
		all := s.botChat()
		for i := len(all) - 1; i >= 0 && (req.Limit <= 0 || len(list) < req.Limit); i-- {
			if all[i].ID > req.MinID {
				list = append(list, all[i])
			}
		}
		return true, reply(output, &tg.MessagesMessages{Messages: list, Users: []tg.UserClass{s.botUser()}})

	case *tg.MessagesGetMessagesRequest:
		if s.failGet > 0 {
			// It keeps failing, through every retry of a read.
			s.failGet--
			return true, tgerr.New(500, "INTERNAL")
		}
		s.calls["bot_get_messages"]++
		var list []tg.MessageClass
		for _, in := range req.ID {
			id, ok := in.(*tg.InputMessageID)
			if !ok {
				return true, rpc("MESSAGE_ID_INVALID")
			}
			var found tg.MessageClass = &tg.MessageEmpty{ID: id.ID}
			if s.foreign != nil && s.foreign.ID == id.ID {
				found = s.foreign
			}
			for _, m := range s.botChat() {
				if m.ID == id.ID {
					found = m
				}
			}
			list = append(list, found)
		}
		return true, reply(output, &tg.MessagesMessages{Messages: list, Users: []tg.UserClass{s.botUser()}})

	case *tg.MessagesSendMessageRequest:
		if _, user := req.Peer.(*tg.InputPeerUser); !user {
			return false, nil
		}
		if !s.isBot(req.Peer) {
			return true, rpc("PEER_ID_INVALID")
		}
		s.calls["bot_send"]++
		id, dup := s.bot.Send(req.RandomID, req.Message)
		if dup {
			return true, rpc("RANDOM_ID_DUPLICATE")
		}
		return true, reply(output, &tg.UpdateShortSentMessage{Out: true, ID: id, Pts: s.ownMessage(id, &tg.PeerUser{UserID: BotID}, req.Message), PtsCount: 1, Date: 1})

	case *tg.MessagesStartBotRequest:
		bot, ok := req.Bot.(*tg.InputUser)
		if !ok || bot.UserID != BotID || bot.AccessHash != s.botHash() || !s.isBot(req.Peer) {
			return true, rpc("BOT_INVALID")
		}
		s.calls["bot_start"]++
		id, dup := s.bot.Start(req.RandomID, req.StartParam)
		if dup {
			return true, rpc("RANDOM_ID_DUPLICATE")
		}
		return true, reply(output, &tg.Updates{
			Updates: []tg.UpdateClass{&tg.UpdateMessageID{ID: id, RandomID: req.RandomID}}, Date: 1,
		})

	case *tg.MessagesGetBotCallbackAnswerRequest:
		if !s.isBot(req.Peer) {
			return true, rpc("PEER_ID_INVALID")
		}
		if s.failCB {
			s.failCB = false
			return true, tgerr.New(500, "INTERNAL")
		}
		s.calls["bot_callback"]++
		ans, found := s.bot.Press(req.MsgID, string(req.Data))
		if !found {
			return true, rpc("DATA_INVALID")
		}
		if s.silent {
			s.silent = false
			return true, rpc("BOT_RESPONSE_TIMEOUT")
		}
		return true, reply(output, &tg.MessagesBotCallbackAnswer{Alert: ans.Alert, Message: ans.Text, CacheTime: 0})
	}
	return false, nil
}

// BotWrites is BotSays with the update Telegram pushes for it.
func (s *Server) BotWrites(text string) int {
	id := s.BotSays(text)
	s.mu.Lock()
	s.pts++
	u := &tg.UpdateNewMessage{Message: s.botExtra[len(s.botExtra)-1], Pts: s.pts, PtsCount: 1}
	s.mu.Unlock()
	s.pushCommon(u)
	return id
}

// BotEdits is the bot changing a message BotWrites made.
func (s *Server) BotEdits(id int, text string) {
	s.mu.Lock()
	s.pts++
	m := *s.botExtra[id-4001]
	m.Message = text
	s.botExtra[id-4001] = &m
	u := &tg.UpdateEditMessage{Message: &m, Pts: s.pts, PtsCount: 1}
	s.mu.Unlock()
	s.pushCommon(u)
}

// BotDeletes is the bot taking a message back; the update names no chat.
func (s *Server) BotDeletes(id int) {
	s.mu.Lock()
	s.pts++
	u := &tg.UpdateDeleteMessages{Messages: []int{id}, Pts: s.pts, PtsCount: 1}
	s.mu.Unlock()
	s.pushCommon(u)
}
