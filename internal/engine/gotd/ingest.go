// Package gotd adapts gotd to the engine contract. This file is the update
// path.
package gotd

import (
	"context"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
)

// PeerNames maps a channel ID to the name its owner requested it by.

// Ingest applies the account's updates to its chat list and tells the calls
// that wait for a message.
//
// gotd calls the handler first and stores the checkpoint afterwards, so after
// a crash it delivers some updates twice.
type Ingest struct {
	Account engine.Account
	UserID  int64
	Client  *Client
}

var _ telegram.UpdateHandler = (*Ingest)(nil)

func (h *Ingest) Handle(ctx context.Context, u tg.UpdatesClass) error {
	var list []tg.UpdateClass
	var ents entities
	switch v := u.(type) {
	case *tg.Updates:
		list, ents = v.Updates, index(v.Users, v.Chats)
	case *tg.UpdatesCombined:
		list, ents = v.Updates, index(v.Users, v.Chats)
	case *tg.UpdateShort:
		list, ents = []tg.UpdateClass{v.Update}, index(nil, nil)
	}
	if err := h.Client.applyChats(ctx, ents, list); err != nil {
		return err
	}
	h.Client.announce(list, ents)
	return nil
}
