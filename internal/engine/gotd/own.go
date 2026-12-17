package gotd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/telegram/updates/hook"
	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/recovery"
)

// What the account itself does moves its update position as well, and Telegram
// says so in the answer to the request and nowhere else. An update loop that
// does not hear of it takes the next update for a gap, waits half a second and
// asks for the difference. So each such answer goes to the loop, here and in no
// other place.

// Connect makes the client's requests go through inv, and what they change
// known to the client's update loop.
func (c *Client) Connect(inv tg.Invoker) {
	c.API = tg.NewClient(c.ownActions(inv))
}

func (c *Client) ownActions(next tg.Invoker) tg.Invoker {
	next = hook.AffectedHook(affected{c}).Handle(next)
	return telegram.InvokeFunc(func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		if err := next.Invoke(ctx, input, output); err != nil {
			return err
		}
		if u := updatesOf(input, output, c.UserID); u != nil {
			c.tell(ctx, "an own action", func(ctx context.Context, loop *Updates) error { return loop.Handle(ctx, u) })
		}
		return nil
	})
}

// affected takes the positions that reads and deletions return.
type affected struct{ c *Client }

func (a affected) HandleAffected(ctx context.Context, channelID int64, pts, ptsCount int) error {
	a.c.tell(ctx, "an own read or deletion", func(ctx context.Context, loop *Updates) error {
		return loop.HandleAffected(ctx, channelID, pts, ptsCount)
	})
	return nil
}

// tellTime is how long a request waits for the loop to take its answer. A loop
// that catches up with hundreds of channels takes nothing for minutes, and the
// answer follows then, behind those before it.
const tellTime = 50 * time.Millisecond

// mostTold is how many answers can wait for the loop.
const mostTold = 1000

// told are answers that wait for the loop, in the order they came.
type told struct {
	mu   sync.Mutex
	next []func()
	busy bool // someone hands them over
}

// tell hands something to the running loop. The request it comes from has been
// carried out: whatever fails here changes nothing about that, and the caller
// is not told. The chat list is read again then, since it may lack something.
func (c *Client) tell(ctx context.Context, what string, f func(ctx context.Context, loop *Updates) error) {
	loop := c.loop.Load()
	if loop == nil {
		return // nobody keeps a position: the next start asks for the difference
	}
	ctx = context.WithoutCancel(ctx)
	failed := func(err error) {
		if err == nil {
			return
		}
		c.logged("updates: "+what+" did not reach the loop", err)
		if c.Chats != nil {
			if err := c.Chats.MarkStale(ctx, c.UserID); err != nil {
				c.logged("updates: marking the chat list", fmt.Errorf("%s: %w", what, err))
			}
		}
	}
	q := &c.told
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.busy {
		now, cancel := context.WithTimeout(ctx, tellTime)
		err := f(now, loop)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			failed(err)
			return
		}
	}
	if len(q.next) >= mostTold {
		failed(errors.New("too many wait for it"))
		return
	}
	q.next = append(q.next, func() {
		// It ends with the loop at the latest. The next start asks for the
		// difference then, which has this too.
		if err := recovery.Do(c.Log, what, func() error { return f(ctx, loop) }); !errors.Is(err, updates.ErrStopped) {
			failed(err)
		}
	})
	if !q.busy {
		q.busy = true
		go q.handOver()
	}
}

func (q *told) handOver() {
	for {
		q.mu.Lock()
		if len(q.next) == 0 {
			q.busy = false
			q.mu.Unlock()
			return
		}
		f := q.next[0]
		q.next = q.next[1:]
		q.mu.Unlock()
		f()
	}
}

// updatesOf returns the updates that the answer to a request carries, if any.
func updatesOf(input bin.Encoder, output bin.Decoder, self int64) tg.UpdatesClass {
	var u tg.UpdatesClass
	switch v := output.(type) {
	case *tg.UpdatesBox:
		u = v.Updates
	case *tg.MessagesInvitedUsers: // a new basic group, or people added to one
		u = v.Updates
	case *tg.MessagesChatInviteJoinResultBox:
		if ok, joined := v.ChatInviteJoinResult.(*tg.MessagesChatInviteJoinResultOk); joined {
			u = ok.Updates
		}
	}
	if short, ok := u.(*tg.UpdateShortSentMessage); ok {
		return wholeSent(input, short, self)
	}
	return u
}

// wholeSent puts together the message that a short answer leaves to the one who
// sent it: the answer has only its number, date and formatting.
func wholeSent(input bin.Encoder, u *tg.UpdateShortSentMessage, self int64) tg.UpdatesClass {
	req, ok := input.(interface {
		GetPeer() tg.InputPeerClass
		GetMessage() string
	})
	if !ok {
		return u
	}
	m := &tg.Message{ID: u.ID, Out: true, Message: req.GetMessage(), Date: u.Date, Entities: u.Entities, Media: u.Media}
	switch p := req.GetPeer().(type) {
	case *tg.InputPeerUser:
		m.PeerID = &tg.PeerUser{UserID: p.UserID}
	case *tg.InputPeerSelf:
		m.PeerID = &tg.PeerUser{UserID: self}
	case *tg.InputPeerChat:
		m.PeerID = &tg.PeerChat{ChatID: p.ChatID}
	default:
		return u // a channel, which answers in full
	}
	if r, ok := input.(interface {
		GetReplyTo() (tg.InputReplyToClass, bool)
	}); ok {
		if to, ok := r.GetReplyTo(); ok {
			if to, ok := to.(*tg.InputReplyToMessage); ok {
				m.SetReplyTo(&tg.MessageReplyHeader{ReplyToMsgID: to.ReplyToMsgID})
			}
		}
	}
	return &tg.UpdateShort{Update: &tg.UpdateNewMessage{Message: m, Pts: u.Pts, PtsCount: u.PtsCount}, Date: u.Date}
}

// deleted applies the deletion of the account's own messages to the chat list,
// the waits and the change feed. Telegram reports it only as a new position,
// which the update loop takes without a difference, so nobody else would.
func (c *Client) deleted(ctx context.Context, space string, id int64, ids []int) {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()

	ids = slices.Clone(ids)
	var channel int64
	var u tg.UpdateClass = &tg.UpdateDeleteMessages{Messages: ids}
	if space == "channel" {
		channel = id
		u = &tg.UpdateDeleteChannelMessages{ChannelID: id, Messages: ids}
	}
	if c.loop.Load() != nil {
		for _, msg := range ids {
			c.gone.add(messageKey{channel, msg})
		}
	}
	list := []tg.UpdateClass{u}
	ents := index(nil, nil)
	ctx = context.WithoutCancel(ctx)
	if err := c.applyChats(ctx, ents, list); err != nil {
		c.logged("updates: an own deletion did not reach the chat list", err)
		if c.Chats != nil {
			_ = c.Chats.MarkStale(ctx, c.UserID)
		}
	}
	c.announce(list, ents)
	if c.Changes != nil {
		c.Changes.Add(engine.Change{Kind: engine.ChangeDelete, Chat: fmt.Sprintf("%s:%d", space, id), IDs: ids})
	}
}
