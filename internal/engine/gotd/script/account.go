package script

import (
	"github.com/i-Naji/gramux/internal/engine"
	"sort"
	"strings"
	"time"

	"github.com/gotd/td/tg"
)

// contacts answers contacts.getContacts: Alice, who has the account in her
// contacts too, and Carol. Both carry phone numbers, as on Telegram.
func (s *Server) contacts() *tg.ContactsContacts {
	s.calls["contacts"]++
	alice := &tg.User{ID: 501, FirstName: "Alice", Contact: true, MutualContact: true}
	alice.SetAccessHash(hashOf(501))
	alice.SetUsername("alice")
	alice.SetPhone("15550000501")
	carol := &tg.User{ID: 503, FirstName: "Carol", Contact: true}
	carol.SetAccessHash(hashOf(503))
	carol.SetPhone("15550000503")
	return &tg.ContactsContacts{
		Contacts: []tg.Contact{{UserID: 501, Mutual: true}, {UserID: 503}},
		Users:    []tg.UserClass{alice, carol}, SavedCount: 2,
	}
}

// contactsSearch answers contacts.search: chats of the list whose title or
// username holds the words, then public channels whose username does.
func (s *Server) contactsSearch(req *tg.ContactsSearchRequest) *tg.ContactsFound {
	s.calls["contacts_search"]++
	q := strings.ToLower(req.Q)
	out := &tg.ContactsFound{}
	var keys []string
	for k, d := range s.dialogs {
		if strings.Contains(strings.ToLower(d.title), q) || (d.username != "" && strings.Contains(d.username, q)) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) > req.Limit {
		keys = keys[:req.Limit]
	}
	for _, k := range keys {
		out.MyResults = append(out.MyResults, s.dialogs[k].peer)
	}
	out.Users, out.Chats = s.entities(keys...)
	var labels []string
	for l, c := range s.byLabel {
		if c.username != "" && strings.Contains(c.username, q) {
			labels = append(labels, l)
		}
	}
	sort.Strings(labels)
	for _, l := range labels {
		c := s.byLabel[l]
		out.Results = append(out.Results, &tg.PeerChannel{ChannelID: c.id})
		out.Chats = append(out.Chats, s.chat(c))
	}
	return out
}

// resolveDialog answers contacts.resolveUsername for a person or bot of the
// list.
func (s *Server) resolveDialog(username string) (*tg.ContactsResolvedPeer, bool) {
	for k, d := range s.dialogs {
		if d.username != "" && d.username == username {
			users, chats := s.entities(k)
			return &tg.ContactsResolvedPeer{Peer: d.peer, Users: users, Chats: chats}, true
		}
	}
	return nil, false
}

// SetPremium makes the account a Premium one, or not.
func (s *Server) SetPremium(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.premium = on
}

// organize answers the requests that archive, mute, pin and leave chats.
func (s *Server) organize(input any) (tg.UpdatesClass, bool, error) {
	switch req := input.(type) {
	case *tg.FoldersEditPeerFoldersRequest:
		for _, fp := range req.FolderPeers {
			key, handled, err := s.dialogKey(fp.Peer)
			if !handled || err != nil {
				return nil, true, rpc("PEER_ID_INVALID")
			}
			s.dialogs[key].folder = fp.FolderID
		}
		s.calls["folders"]++
		return &tg.Updates{Date: 1}, true, nil
	case *tg.MessagesToggleDialogPinRequest:
		in, ok := req.Peer.(*tg.InputDialogPeer)
		if !ok {
			return nil, true, rpc("PEER_ID_INVALID")
		}
		key, handled, err := s.dialogKey(in.Peer)
		if !handled || err != nil {
			return nil, true, rpc("PEER_ID_INVALID")
		}
		s.dialogs[key].pinned = req.Pinned
		return nil, true, nil
	case *tg.AccountUpdateNotifySettingsRequest:
		np, ok := req.Peer.(*tg.InputNotifyPeer)
		if !ok {
			return nil, true, rpc("PEER_ID_INVALID")
		}
		key, handled, err := s.dialogKey(np.Peer)
		if !handled || err != nil {
			return nil, true, rpc("PEER_ID_INVALID")
		}
		s.dialogs[key].muted, _ = req.Settings.GetMuteUntil()
		return nil, true, nil
	case *tg.ChannelsLeaveChannelRequest:
		d, handled, err := s.dialogChannel(req.Channel)
		if !handled || err != nil {
			return nil, handled, err
		}
		s.calls["leave:"+d.key()]++
		delete(s.dialogs, d.key())
		return &tg.Updates{Date: 1}, true, nil
	case *tg.MessagesDeleteChatUserRequest:
		key := "chat:" + itoa(req.ChatID)
		if _, self := req.UserID.(*tg.InputUserSelf); !self || s.dialogs[key] == nil {
			return nil, true, rpc("PEER_ID_INVALID")
		}
		s.calls["leave:"+key]++
		delete(s.dialogs, key)
		return &tg.Updates{Date: 1}, true, nil
	}
	return nil, false, nil
}

// DialogState is how Telegram has a chat of the list: archived, muted,
// pinned.
func (s *Server) DialogState(key string) engine.Chat {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.dialogs[key]
	c := engine.Chat{Archived: d.folder == 1, Pinned: d.pinned}
	if d.muted > 0 {
		c.MutedUntil = time.Unix(int64(d.muted), 0).UTC()
	}
	return c
}
