// Package gotd adapts gotd to the engine contract. This file is the update
// path: it turns the update stream into mirror writes.
package gotd

import (
	"context"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/mirror"
)

// PeerNames maps a channel ID to the name its owner requested it by.
type PeerNames interface {
	PeerName(ctx context.Context, userID, channelID int64) (name string, public, found bool, err error)
}

// Ingest applies channel posts, edits and deletions to the mirror.
//
// gotd calls the handler first and stores the checkpoint afterwards, and it
// redelivers everything after the last stored checkpoint. The two writes are
// therefore never one transaction, and correctness rests on the mirror being
// idempotent. Run the manager with StopOnApplyError so a failed write here
// keeps the checkpoint where it was.
type Ingest struct {
	Account engine.Account
	UserID  int64
	Mirror  *mirror.Mirror
	Peers   PeerNames
	// Client, when set, keeps its chat list current from the same updates.
	Client *Client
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
	if h.Client != nil {
		if err := h.Client.applyChats(ctx, ents, list); err != nil {
			return err
		}
		h.Client.announce(list, ents)
		h.Client.record(ctx, list, ents)
	}
	if h.Mirror == nil {
		return nil
	}
	for _, up := range list {
		var err error
		switch v := up.(type) {
		case *tg.UpdateNewChannelMessage:
			err = h.upsert(ctx, v.Message)
		case *tg.UpdateEditChannelMessage:
			err = h.upsert(ctx, v.Message)
		case *tg.UpdateDeleteChannelMessages:
			err = h.delete(ctx, v.ChannelID, v.Messages)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (h *Ingest) name(ctx context.Context, channelID int64) (string, bool, error) {
	name, _, found, err := h.Peers.PeerName(ctx, h.UserID, channelID)
	return name, found, err
}

func (h *Ingest) upsert(ctx context.Context, mc tg.MessageClass) error {
	msg, ok := mc.(*tg.Message)
	if !ok {
		return nil // service and empty messages carry no evidence
	}
	ch, ok := msg.PeerID.(*tg.PeerChannel)
	if !ok {
		return nil
	}
	name, found, err := h.name(ctx, ch.ChannelID)
	if err != nil || !found {
		return err // a channel nobody asked for is not mirrored
	}
	m, err := FromMessage(msg, name, func(id int64) (string, bool, error) { return h.name(ctx, id) })
	if err != nil {
		return err
	}
	return h.Mirror.Upsert(ctx, h.Account, m)
}

func (h *Ingest) delete(ctx context.Context, channelID int64, ids []int) error {
	name, found, err := h.name(ctx, channelID)
	if err != nil || !found {
		return err
	}
	for _, id := range ids {
		if err := h.Mirror.Delete(ctx, h.Account, engine.MsgRef{Peer: name, ID: id}); err != nil {
			return err
		}
	}
	return nil
}

// FromMessage maps a gotd channel message to the engine-neutral record.
// origin resolves the channel a forward came from; a forward from a channel
// it does not know keeps no forward identity.
func FromMessage(msg *tg.Message, peer string, origin func(channelID int64) (string, bool, error)) (engine.Message, error) {
	out := engine.Message{
		Ref:  engine.MsgRef{Peer: peer, ID: msg.ID},
		Date: time.Unix(int64(msg.Date), 0).UTC(),
		Text: msg.Message,
	}
	if author, ok := msg.GetPostAuthor(); ok {
		out.Author = author
	}
	if edit, ok := msg.GetEditDate(); ok {
		out.Edited = time.Unix(int64(edit), 0).UTC()
	}
	if r, ok := msg.ReplyTo.(*tg.MessageReplyHeader); ok {
		out.ReplyTo = r.ReplyToMsgID
	}
	if fwd, ok := msg.GetFwdFrom(); ok && origin != nil {
		if from, ok := fwd.FromID.(*tg.PeerChannel); ok {
			name, ok, err := origin(from.ChannelID)
			if err != nil {
				return out, err
			}
			if ok {
				out.Forward = &engine.MsgRef{Peer: name, ID: fwd.ChannelPost}
			}
		}
	}
	return out, nil
}
