package gotd

import (
	"context"

	"github.com/gotd/td/tg"
)

// chatMessages fetches messages by ID and keeps the ones in the chat: the
// message IDs of private chats and basic groups are the account's, shared
// across chats. A message that is not there is missing from the result.
func (c *Client) chatMessages(ctx context.Context, ns string, id int64, msgIDs []int) (map[int]*tg.Message, error) {
	kind := kindOf(ns)
	in, ok, err := c.chatInput(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	found := map[int]*tg.Message{}
	if !ok {
		return found, nil
	}
	ids := make([]tg.InputMessageClass, 0, len(msgIDs))
	for _, m := range msgIDs {
		ids = append(ids, &tg.InputMessageID{ID: m})
	}
	var res tg.MessagesMessagesClass
	if ch, isChannel := in.(*tg.InputPeerChannel); isChannel {
		res, err = c.API.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: ch.ChannelID, AccessHash: ch.AccessHash}, ID: ids,
		})
	} else {
		res, err = c.API.MessagesGetMessages(ctx, ids)
	}
	if err != nil {
		return nil, classify(err)
	}
	msgs, _ := messages(res)
	want := map[int]bool{}
	for _, m := range msgIDs {
		want[m] = true
	}
	for _, mc := range msgs {
		m, ok := mc.(*tg.Message)
		if !ok || !want[m.ID] {
			continue
		}
		k, pid := space(m.PeerID)
		if chatID(k, pid) == chatID(kind, id) {
			found[m.ID] = m
		}
	}
	return found, nil
}
