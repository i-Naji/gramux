package script

import (
	"github.com/gotd/td/tg"
)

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
