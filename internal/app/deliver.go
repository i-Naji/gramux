package app

import (
	"context"
	"errors"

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
)

// deliver journals a request and sends it under the journal's identifier:
// once, then once more when no answer said whether it arrived. Telegram
// refuses a second copy under the same identifier. done is the stored
// outcome when the key was used before; nothing is sent then. A refusal is
// recorded and returned as err. After delivered or duplicate the caller
// stores the result with s.finish.
func (s *Service) deliver(ctx context.Context, g Grant, a engine.Account, kind, target, key string, request any,
	send func(id int64) error) (act actions.Action, done *ActionResult, o outcome, err error) {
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
	err = send(act.RandomID)
	if err != nil && !notApplied(err) && !errors.Is(err, engine.ErrDuplicateSend) && ctx.Err() == nil {
		err = send(act.RandomID)
	}
	switch {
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
func (s *Service) journaled(ctx context.Context, g Grant, a engine.Account, kind, target, key string, request any,
	send func(id int64) (ActionResult, error)) (ActionResult, error) {
	var res ActionResult
	act, done, o, err := s.deliver(ctx, g, a, kind, target, key, request, func(id int64) error {
		r, err := send(id)
		if err == nil {
			res = r
		}
		return err
	})
	if done != nil {
		if done.Chat == "" {
			done.Chat = target // a receipt kept before Chat existed
		}
		return *done, nil
	}
	if err != nil {
		return ActionResult{}, err
	}
	res.ActionID, res.Bot, res.Chat, res.State = act.ID, target, target, ActionDone
	s.noteSent(a, target, append([]int{res.MessageID}, res.MessageIDs...)...)
	if res.Messages == nil {
		res.Messages = []ChatMessage{}
	}
	if o == uncertain {
		res.State = ActionUncertain
		return res, nil
	}
	s.finish(ctx, act, res)
	return res, nil
}
