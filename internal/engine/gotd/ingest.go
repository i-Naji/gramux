// Package gotd adapts gotd to the engine contract. This file is the update
// path: what the update stream brings.
package gotd

import (
	"context"
	"slices"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/engine"
)

// ingest keeps what an account's client knows current from its updates: the chat
// list, the waits for messages and the change log.
//
// gotd calls the handler first and stores the checkpoint afterwards, and it
// redelivers everything after the last stored checkpoint. The two writes are
// therefore never one transaction, and what is written here has to bear coming
// twice. Run the manager with StopOnApplyError so a failed write here
// keeps the checkpoint where it was.
type ingest struct{ client *Client }

var _ telegram.UpdateHandler = ingest{}

func (h ingest) Handle(ctx context.Context, u tg.UpdatesClass) error {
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
	h.client.applyMu.Lock()
	defer h.client.applyMu.Unlock()
	list = h.client.gone.filter(list)
	if err := h.client.applyChats(ctx, ents, list); err != nil {
		return err
	}
	if h.client.Beat != nil {
		h.client.Beat()
	}
	h.client.announce(list, ents)
	h.client.record(ctx, list, ents)
	return nil
}

// A send can still be queued when its deletion succeeds. Keep two batches
// of recent deletions so a delayed send or edit cannot restore the message.
// Private chats and basic groups share one sequence of message IDs.
type messageKey struct {
	channel int64
	id      int
}

type recentDeletions struct {
	current, previous map[messageKey]bool
}

func (d *recentDeletions) add(k messageKey) {
	if d.current == nil || len(d.current) >= engine.DefaultChangeLogSize {
		d.previous, d.current = d.current, make(map[messageKey]bool)
	}
	d.current[k] = true
}

func (d *recentDeletions) filter(list []tg.UpdateClass) []tg.UpdateClass {
	if len(d.current) == 0 {
		return list
	}
	late := func(u tg.UpdateClass) bool {
		v, ok := u.(interface{ GetMessage() tg.MessageClass })
		if !ok {
			return false
		}
		m, ok := v.GetMessage().(*tg.Message)
		if !ok {
			return false
		}
		k := messageKey{id: m.ID}
		if ch, ok := m.PeerID.(*tg.PeerChannel); ok {
			k.channel = ch.ChannelID
		}
		return d.current[k] || d.previous[k]
	}
	if slices.ContainsFunc(list, late) {
		// gotd owns the batch and still needs its positions.
		return slices.DeleteFunc(slices.Clone(list), late)
	}
	return list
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
