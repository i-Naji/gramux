package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/journal"
)

// write is a send that goes through the journal. It is written down before it
// goes out, and goes out under the journal's identifier, which Telegram
// refuses a second time: so a key that is used again, or a try after a lost
// answer, never sends a second copy.
//
// Which request it is stands in the call's entry, since the gate asks the journal
// about it first.
type write struct {
	// texts are the messages of a text. Any other write is one request, and
	// has none.
	texts []message
	// ready gets ready what the request needs, such as an upload, and is asked
	// before the first one. Nothing was sent if it fails.
	ready func(ctx context.Context) error
	// send makes one request under an identifier: for m, where there are texts.
	send func(ctx context.Context, id int64, m message) (ActionResult, error)
	// result is what the answer says besides what send returns.
	result ActionResult
}

// clockSlip is how far ahead of the clock an attempt may be on record. One that
// is further ahead was made while the clock was wrong, so its age is not known.
const clockSlip = 5 * time.Minute

// tooOld reports whether a request without an answer is too old to be made
// again.
func tooOld(attempted, now time.Time) bool {
	age := now.Sub(attempted)
	return age >= journal.AnswerKept || age < -clockSlip
}

// begin takes the action of a call in the journal, for this call alone. An
// approved write that is taken up again goes on with the action it had.
func (s *Service) begin(ctx context.Context, c *call) (*journal.Held, error) {
	if !c.passed {
		return nil, fmt.Errorf("%w: %w: %s", engine.ErrNotSent, errOperation, c.what)
	}
	if s.Actions == nil {
		return nil, ErrUnsupported
	}
	request, err := c.request(ctx)
	if err != nil {
		return nil, err
	}
	m, _ := approvedFrom(ctx)
	h, err := s.Actions.Begin(ctx, journal.New{Tenant: c.a.Tenant, Account: c.a.User, Caller: c.g.Name, Key: c.entry.key,
		Kind: c.entry.kind, Bot: c.target, Request: request, ID: m.run.actionID()})
	switch {
	case err == nil && c.onlyTold && (!h.Again || h.State == journal.Reserved):
		// The gate let it through for its outcome alone, and that was forgotten
		// just now.
		h.Release()
		return nil, fmt.Errorf("%w: the outcome of this key is not kept any more", engine.ErrNotSent)
	case err == nil || errors.Is(err, jobs.ErrKeyReused):
		return h, err
	case ctx.Err() != nil:
		// Another call is at the same request, and may well succeed.
		return nil, fmt.Errorf("%w: the same request is still under way: %w", engine.ErrUnavailable, err)
	}
	return nil, fmt.Errorf("%w: %w", engine.ErrNotSent, err) // nothing is on record, so nothing is done
}

// before is the outcome of an action that is over, for a key that is used
// again. ok is false when there is something left to do.
func before(h *journal.Held, target string) (res ActionResult, ok bool, err error) {
	if !h.Again || h.State == journal.Reserved {
		return res, false, nil
	}
	if len(h.Result) > 0 {
		if err := json.Unmarshal(h.Result, &res); err != nil {
			return res, true, err
		}
	}
	res.ActionID, res.Repeated = h.ID, true
	if res.Chat == "" {
		res.Chat = target // a receipt kept before Chat existed
	}
	switch {
	case h.State == journal.Uncertain:
		res.State, res.Bot = ActionUncertain, target
		if len(h.Result) == 0 { // nobody asked within the day
			res.tell(h.Parts())
		}
	case res.State == ActionPartly: // of an previously stored request, which did not keep the rest
		return res, true, &PartlySent{Sent: res.MessageIDs, Total: res.Parts, Err: errStopped}
	}
	return res, true, nil
}

// journaled makes a write of the journal. Its result is whole once everything
// is sent. If some messages of a text are not, the error is *PartlySent and the
// same key sends the rest. The state is uncertain when no answer said whether
// something arrived; the same key settles it, for a day.
func (s *Service) journaled(ctx context.Context, c *call, w write) (ActionResult, error) {
	h, err := s.begin(ctx, c)
	if err != nil {
		return ActionResult{}, err
	}
	defer h.Release()
	if res, over, err := before(h, c.target); over {
		return res, err
	}
	parts, err := h.Plan(ctx, bodies(w.texts))
	if err != nil {
		return ActionResult{}, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	res := w.result
	res.ActionID, res.Bot, res.Chat, res.Messages = h.ID, c.target, c.target, []ChatMessage{}

	release := func() {}
	// unknown is the answer when something may have arrived.
	unknown := func(cause error) (ActionResult, error) {
		s.note(c.entry.kind+": outcome unknown", cause, "action", h.ID)
		res.State, res.RetryAfter = ActionUncertain, retryAfter(cause)
		res.tell(h.Parts())
		return res, nil
	}
	// stop is the answer when part i was not taken.
	stop := func(i int, cause error) (ActionResult, error) {
		over, err := h.Refuse(context.WithoutCancel(ctx), i)
		if err != nil {
			s.note(c.entry.kind+": recording a refusal", err, "action", h.ID)
		}
		if over {
			release() // nothing went out
			return ActionResult{}, cause
		}
		now := h.Parts()
		if now[i].State == journal.Attempted { // an earlier request for it has no answer
			return unknown(cause)
		}
		res.State = ActionPartly
		res.tell(now)
		return res, &PartlySent{Sent: arrived(now), Total: len(now), Err: cause}
	}

	next := len(parts)
	for i, p := range parts {
		if p.State == journal.Attempted && tooOld(p.Attempted, s.Now()) {
			res.State = ActionUncertain
			res.tell(parts)
			s.finish(ctx, h, journal.Uncertain, res)
			return res, nil
		}
		if !p.Over() {
			next = min(next, i)
		}
	}
	if next < len(parts) {
		// A cap is checked only for what will be sent: a key that is used again
		// answers from the journal without counting.
		if release, err = s.spend(ctx, c.g, c.a, caps.Message, c.target, 1, h.ID); err != nil {
			release = func() {}
			return stop(next, err)
		}
		if err := s.jitter(ctx, c.a); err != nil {
			return stop(next, err)
		}
		if w.ready != nil {
			if err := w.ready(ctx); err != nil {
				if !notApplied(err) {
					err = fmt.Errorf("%w: %w", engine.ErrNotSent, err)
				}
				return stop(next, err)
			}
		}
	}
	for i := next; i < len(parts); i++ {
		if parts[i].Over() {
			continue
		}
		var m message
		if len(w.texts) > 0 {
			if err := json.Unmarshal(parts[i].Body, &m); err != nil {
				return stop(i, fmt.Errorf("%w: %w", engine.ErrNotSent, err))
			}
		}
		for again := false; ; again = true {
			// The access has to stand at each request, not only at the first.
			if err := s.stillAsked(ctx); err != nil {
				return stop(i, err)
			}
			if err := s.carrying(ctx, h.ID); err != nil {
				return stop(i, err)
			}
			if err := h.Attempt(ctx, i); err != nil {
				return stop(i, fmt.Errorf("%w: %w", engine.ErrNotSent, err))
			}
			got, err := w.send(ctx, h.RandomID+int64(i), m)
			if err == nil {
				res.take(got)
			}
			switch {
			case err == nil || errors.Is(err, engine.ErrDuplicateSend): // arrived now, or before
				if err := h.PartDone(context.WithoutCancel(ctx), i, got.MessageID); err != nil {
					s.note(c.entry.kind+": recording a receipt", err, "action", h.ID)
				}
			case notApplied(err):
				return stop(i, err)
			default:
				h.Unanswered(i)
				if !again && ctx.Err() == nil {
					continue // once more, under the same identifier
				}
				return unknown(err)
			}
			break
		}
	}
	if err := s.arrived(ctx, c); err != nil {
		s.note("caps: recording a recipient", err)
	}
	if len(w.texts) > 0 {
		res.tell(h.Parts())
	}
	res.State, res.Parts = ActionDone, 0
	s.finish(ctx, h, journal.Done, res)
	return res, nil
}

// take adds what one request returned.
func (r *ActionResult) take(got ActionResult) {
	r.MessageID, r.MessageIDs, r.Value = got.MessageID, got.MessageIDs, got.Value
}

// tell says which messages of an action that sends several arrived.
func (r *ActionResult) tell(parts []journal.Part) {
	ids := arrived(parts)
	r.MessageID, r.MessageIDs = first(ids), partsSent(ids, len(parts))
	if len(parts) > 1 {
		r.Parts = len(parts)
	}
}

// arrived are the message ids of the parts that did, 0 for one whose receipt
// was lost.
func arrived(parts []journal.Part) []int {
	var ids []int
	for _, p := range parts {
		if p.Over() {
			ids = append(ids, p.MessageID)
		}
	}
	return ids
}

// retryAfter is how long Telegram asked to wait, in seconds, or 0.
func retryAfter(err error) int {
	var flood engine.FloodWait
	if errors.As(err, &flood) {
		return int(math.Ceil(flood.Wait.Seconds()))
	}
	return 0
}

// finish stores how an action ended for a later call with the same key. It
// has ended whether or not that record is written.
func (s *Service) finish(ctx context.Context, h *journal.Held, state string, res ActionResult) {
	res.Messages, res.Answer, res.Deleted, res.RetryAfter = nil, nil, nil, 0
	body, err := json.Marshal(res)
	if err == nil {
		err = h.Finish(context.WithoutCancel(ctx), state, body)
	}
	if err != nil {
		s.note("action: recording the outcome", err, "action", h.ID)
	}
}
