package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/i-Naji/gramux/internal/actions"
	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/engine"
)

// outcome is how a journaled send ended.
type outcome int

const (
	delivered outcome = iota
	// duplicate: Telegram refused the identifier as used, so an earlier
	// attempt arrived; what it answered was lost.
	duplicate
	// uncertain: no answer said whether it arrived. The journal entry
	// stays open, so the same key settles it.
	uncertain
	// partly: stopped after some messages of several went out. err is the
	// *PartlySent.
	partly
)

// deliver journals a request and sends it under the journal's identifier:
// once, then once more when no answer said whether it arrived. Telegram
// refuses a second copy under the same identifier. done is the stored
// outcome when the key was used before; nothing is sent then. A refusal is
// recorded and returned as err. After delivered, duplicate or partly the caller
// stores the result with s.finish.
func (s *Service) deliver(ctx context.Context, c *call, kind, key string, request any,
	send func(id int64) error) (act actions.Action, done *ActionResult, o outcome, err error) {
	g, a, target := c.g, c.a, c.target
	if !c.passed {
		return act, nil, delivered, fmt.Errorf("%w: %w: %s", engine.ErrNotSent, errOperation, c.what)
	}
	if s.Actions == nil {
		return act, nil, delivered, ErrUnsupported
	}
	act, done, err = s.begin(ctx, g, a, kind, target, key, request)
	if err != nil || done != nil {
		return act, done, delivered, err
	}
	// A cap is checked only for what will be sent: a repeated key answers
	// from the journal without counting.
	release, err := s.spend(ctx, g, a, caps.Message, target, 1)
	if err != nil {
		return act, nil, delivered, s.refuse(ctx, act, err)
	}
	if err := s.jitter(ctx, a); err != nil {
		release()
		return act, nil, delivered, s.refuse(ctx, act, err)
	}
	defer func() {
		if err != nil && o == delivered {
			release() // refused: nothing went out
		}
	}()
	if err = s.stillAsked(ctx); err != nil {
		return act, nil, delivered, s.refuse(ctx, act, err)
	}
	var part *PartlySent
	err = send(act.RandomID)
	if err != nil && !errors.As(err, &part) && !notApplied(err) && !errors.Is(err, engine.ErrDuplicateSend) && ctx.Err() == nil && s.stillAsked(ctx) == nil {
		err = send(act.RandomID)
	}
	switch {
	case errors.As(err, &part):
		return act, nil, partly, err
	case err == nil:
		return act, nil, delivered, nil
	case errors.Is(err, engine.ErrDuplicateSend):
		return act, nil, duplicate, nil
	case notApplied(err):
		return act, nil, delivered, s.refuse(ctx, act, err)
	}
	s.note(kind+": outcome unknown", err, "action", act.ID)
	return act, nil, uncertain, nil
}

// journaled is deliver for a send whose result is whole once it is sent:
// a message, a file, an album, a forward, a poll.
func (s *Service) journaled(ctx context.Context, c *call, kind, key string, request any,
	send func(id int64) (ActionResult, error)) (ActionResult, error) {
	target := c.target
	var res ActionResult
	act, done, o, err := s.deliver(ctx, c, kind, key, request, func(id int64) error {
		r, err := send(id)
		var part *PartlySent
		if err == nil || errors.As(err, &part) {
			res = r
		}
		return err
	})
	if done != nil {
		if done.Chat == "" {
			done.Chat = target // a receipt kept before Chat existed
		}
		if done.State == ActionPartly {
			return *done, &PartlySent{Sent: done.MessageIDs, Total: done.Parts, Err: errStopped}
		}
		return *done, nil
	}
	if err != nil && o != partly {
		return ActionResult{}, err
	}
	res.ActionID, res.Bot, res.Chat, res.State = act.ID, target, target, ActionDone
	if res.Messages == nil {
		res.Messages = []ChatMessage{}
	}
	switch o {
	case uncertain:
		res.State = ActionUncertain
		return res, nil
	case partly:
		res.State = ActionPartly // kept, so that the key does not send the first parts again
	}
	s.finish(ctx, act, res)
	return res, err
}
