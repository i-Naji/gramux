package gotd

import (
	"context"
	"fmt"
	"strings"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
)

func (e *Engine) Membership(ctx context.Context, a engine.Account, peer string) (engine.Membership, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return 0, err
	}
	p, err := c.peer(ctx, peer)
	if err != nil {
		return 0, err
	}
	// away is the answer when Telegram does not say that the account is in. It
	// never tells of a request that waits, so what is on record counts.
	away := func() (engine.Membership, error) {
		switch p.Join {
		case state.JoinRequested:
			return engine.Pending, nil
		case state.JoinUncertain:
			return engine.JoinUnknown, nil
		case state.JoinMember: // it left, or was removed
			cleared, err := c.Store.ClearMember(ctx, c.UserID, p.Name)
			if err == nil && !cleared { // someone asks to join just now
				return engine.JoinUnknown, nil
			}
			return engine.NotMember, err
		}
		return engine.NotMember, nil
	}
	if p.ChannelID == 0 {
		// Reconcile through the invite: once the request is approved it
		// reports the channel, and nothing else tells us.
		inv, err := c.API.MessagesCheckChatInvite(ctx, strings.TrimPrefix(p.Ref, "+"))
		if err != nil {
			return 0, classify(err)
		}
		if already, ok := inv.(*tg.ChatInviteAlready); ok {
			if ch, ok := already.Chat.(*tg.Channel); ok {
				p.Join = state.JoinMember
				return engine.Member, c.adopt(ctx, &p, ch)
			}
		}
		return away()
	}
	in, err := c.input(ctx, p)
	if err != nil {
		return 0, err
	}
	res, err := c.API.ChannelsGetChannels(ctx, []tg.InputChannelClass{in})
	if tgerr.Is(err, "CHANNEL_PRIVATE") {
		return away()
	} else if err != nil {
		return 0, classify(err)
	}
	ch, ok := firstChannel(res.GetChats())
	if !ok || ch.Left {
		return away()
	}
	if p.Join != state.JoinMember {
		if _, err := c.Store.SetJoin(ctx, c.UserID, p.Name, state.JoinMember); err != nil {
			return 0, err
		}
	}
	return engine.Member, nil
}

// known is the outcome of a join that a record answers without a request.
func known(join string) (o engine.JoinOutcome, ok bool) {
	switch join {
	case state.JoinMember:
		return engine.AlreadyMember, true
	case state.JoinRequested:
		return engine.Requested, true
	case state.JoinUncertain:
		return engine.Unanswered, true
	}
	return 0, false
}

func (e *Engine) Join(ctx context.Context, a engine.Account, peer string) (engine.JoinOutcome, error) {
	return e.join(ctx, a, peer, state.JoinNone)
}

// JoinAgain implements engine.Research.
func (e *Engine) JoinAgain(ctx context.Context, a engine.Account, peer string, was engine.Membership) (engine.JoinOutcome, error) {
	return e.join(ctx, a, peer, map[engine.Membership]string{engine.Pending: state.JoinRequested, engine.JoinUnknown: state.JoinUncertain}[was])
}

// join asks to join by the name that was given. A request on record stands in
// its way, unless it is in the state that is to be passed over.
func (e *Engine) join(ctx context.Context, a engine.Account, peer, over string) (engine.JoinOutcome, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return 0, err
	}
	// One at a time, so that a second call sees what came of the first and not
	// that it is under way. The record keeps it to one request in any case.
	done, err := c.turnToJoin(ctx)
	if err != nil {
		return 0, err
	}
	defer done()
	p, err := c.peer(ctx, peer)
	if err != nil {
		return 0, err
	}
	again := over != state.JoinNone && p.Join == over
	if o, ok := known(p.Join); ok && !again {
		return o, nil
	}
	hash, isInvite := strings.CutPrefix(c.asked(p, peer), "+")
	var in *tg.InputChannel
	if !isInvite {
		if in, err = c.input(ctx, p); err != nil {
			return 0, err
		}
	}
	// Telegram does not report a waiting join request, so the request is
	// recorded before it is sent. If no answer comes back, the record is
	// what keeps a restarted worker from sending a second one.
	claim := c.Store.ClaimJoin
	if again {
		claim = func(ctx context.Context, user int64, name string) (bool, error) {
			return c.Store.ClaimJoinAgain(ctx, user, name, over)
		}
	}
	claimed, err := claim(ctx, c.UserID, p.Name)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	if !claimed {
		if p, err = c.peer(ctx, peer); err != nil {
			return 0, err
		}
		o, _ := known(p.Join)
		return o, nil
	}
	settle := func(state string) error {
		_, err := c.Store.SetJoin(context.WithoutCancel(ctx), c.UserID, p.Name, state)
		return err
	}
	var res tg.MessagesChatInviteJoinResultClass
	if isInvite {
		res, err = c.API.MessagesImportChatInvite(ctx, hash)
	} else {
		res, err = c.API.ChannelsJoinChannel(ctx, &tg.ChannelsJoinChannelRequest{Channel: in})
	}
	// What cannot be recorded stays uncertain, which repeats nothing. The
	// answer is the same.
	switch {
	case tg.IsInviteRequestSent(err):
		c.logged("join: recording a request", settle(state.JoinRequested))
		return engine.Requested, nil
	case tgerr.Is(err, "USER_ALREADY_PARTICIPANT"):
		c.logged("join: recording a member", settle(state.JoinMember))
		return engine.AlreadyMember, nil
	case notApplied(classify(err)):
		c.logged("join: recording a refusal", settle(state.JoinRefused))
		return 0, classify(err)
	case err != nil:
		// No answer. The request may be waiting; the record stays.
		return 0, classify(err)
	}
	ok, isOK := res.(*tg.MessagesChatInviteJoinResultOk)
	if !isOK {
		c.logged("join: recording a refusal", settle(state.JoinRefused))
		return 0, fmt.Errorf("%w: join of %s returned %T, which needs a person", engine.ErrRejected, peer, res)
	}
	// The account is in, whatever fails from here on.
	c.logged("join: recording a member", settle(state.JoinMember))
	if u, isUpdates := ok.Updates.(*tg.Updates); isUpdates && p.ChannelID == 0 {
		if ch, found := firstChannel(u.Chats); found {
			p.Join = state.JoinMember
			c.logged("join: recording the channel", c.adopt(ctx, &p, ch))
		}
	}
	return engine.Joined, nil
}

// turnToJoin waits until no other join of the account is under way.
func (c *Client) turnToJoin(ctx context.Context) (done func(), err error) {
	c.joinOnce.Do(func() { c.joining = make(chan struct{}, 1) })
	select {
	case c.joining <- struct{}{}:
		return func() { <-c.joining }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %w", engine.ErrNotSent, ctx.Err())
	}
}
