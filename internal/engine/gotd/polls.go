package gotd

import (
	"context"
	"fmt"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/engine"
)

// pollIn fetches the poll a message carries.
func (c *Client) pollIn(ctx context.Context, chat string, msgID int) (*tg.MessageMediaPoll, error) {
	ns, id, err := ParseChatID(chat)
	if err != nil {
		return nil, err
	}
	m, err := c.chatMessage(ctx, ns, id, msgID)
	if err != nil {
		return nil, err
	}
	media, ok := m.Media.(*tg.MessageMediaPoll)
	if !ok {
		return nil, fmt.Errorf("%w: message %d carries no poll", engine.ErrRejected, msgID)
	}
	return media, nil
}

// ClosePoll implements engine.Polls: the message is edited to carry the
// same poll, closed.
func (e *Engine) ClosePoll(ctx context.Context, a engine.Account, chatID string, msgID int) error {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return err
	}
	media, err := c.pollIn(ctx, chatID, msgID)
	if err != nil {
		return err
	}
	poll := media.Poll
	poll.Closed = true
	req := &tg.MessagesEditMessageRequest{Peer: in, ID: msgID}
	req.SetMedia(&tg.InputMediaPoll{Poll: poll})
	if _, err = c.API.MessagesEditMessage(ctx, req); tgerr.Is(err, "MESSAGE_NOT_MODIFIED") {
		err = nil // closed already
	}
	return classify(err)
}

// maxBallots is Telegram's largest page of votes.
const maxBallots = 50

// Ballots implements engine.Polls with messages.getPollVotes.
func (e *Engine) Ballots(ctx context.Context, a engine.Account, chat string, msgID int, cursor string, limit int) (engine.BallotPage, error) {
	c, in, err := e.target(ctx, a, chat)
	if err != nil {
		return engine.BallotPage{}, err
	}
	media, err := c.pollIn(ctx, chat, msgID)
	if err != nil {
		return engine.BallotPage{}, err
	}
	place := map[string]int{}
	for i, ac := range media.Poll.Answers {
		if answer, ok := ac.(*tg.PollAnswer); ok {
			place[string(answer.Option)] = i
		}
	}
	req := &tg.MessagesGetPollVotesRequest{Peer: in, ID: msgID, Limit: min(pageOf(limit), maxBallots)}
	if cursor != "" {
		req.SetOffset(cursor)
	}
	res, err := c.API.MessagesGetPollVotes(ctx, req)
	if err != nil {
		return engine.BallotPage{}, classify(err)
	}
	ents := index(res.Users, res.Chats)
	if err := c.remember(ctx, ents); err != nil {
		return engine.BallotPage{}, err
	}
	page := engine.BallotPage{Count: res.Count, Next: res.NextOffset, Ballots: []engine.Ballot{}}
	for _, vc := range res.Votes {
		var chosen [][]byte
		switch v := vc.(type) {
		case *tg.MessagePeerVote:
			chosen = [][]byte{v.Option}
		case *tg.MessagePeerVoteMultiple:
			chosen = v.Options
		}
		kind, id := space(vc.GetPeer())
		b := engine.Ballot{ID: chatID(kind, id), Date: at(vc.GetDate()), Options: []int{}}
		if ch := ents.describe(vc.GetPeer()); ch != nil {
			b.Name = ch.Title
		}
		for _, o := range chosen {
			if i, ok := place[string(o)]; ok {
				b.Options = append(b.Options, i)
			}
		}
		page.Ballots = append(page.Ballots, b)
	}
	return page, nil
}
