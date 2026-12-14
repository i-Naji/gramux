package gotd

import (
	"context"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// ownBan looks at a person in a channel: whether a ban by the account itself
// stands, and if not whether they are in.
func (c *Client) ownBan(ctx context.Context, ch *tg.InputChannel, u *tg.InputUser) (stands, in bool, err error) {
	res, err := c.API.ChannelsGetParticipant(ctx, &tg.ChannelsGetParticipantRequest{Channel: ch, Participant: &tg.InputPeerUser{UserID: u.UserID, AccessHash: u.AccessHash}})
	if tgerr.Is(err, "USER_NOT_PARTICIPANT") {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	switch p := res.Participant.(type) {
	case *tg.ChannelParticipantBanned:
		out := p.BannedRights.ViewMessages
		return out && p.KickedBy == c.UserID, !out && !p.Left, nil
	case *tg.ChannelParticipantLeft:
		return false, false, nil
	}
	return false, true, nil
}
