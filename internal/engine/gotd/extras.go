package gotd

import (
	"context"
	"fmt"
	"time"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
)

var _ engine.ChatExtras = (*Engine)(nil)

// WaitAny implements engine.ChatExtras from the account's update stream.
func (e *Engine) WaitAny(ctx context.Context, a engine.Account, keep func(chatID string) bool, wait time.Duration) ([]engine.FoundMessage, error) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, wait+5*time.Second)
	defer cancel()
	c, err := e.client(ctx, a)
	if err != nil {
		return nil, err
	}
	if c.Light {
		return nil, fmt.Errorf("%w: a light account hears no updates; wait on one chat", engine.ErrRejected)
	}
	news, stop := c.watchAll()
	defer stop()

	end := time.NewTimer(wait - time.Since(started))
	defer end.Stop()
	out := []engine.FoundMessage{}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-end.C:
			return out, nil
		case f := <-news:
			if !keep(f.Chat) {
				continue
			}
			out = append(out, f)
			// Messages that came in the same moment go with it.
			for {
				select {
				case f := <-news:
					if keep(f.Chat) {
						out = append(out, f)
					}
				default:
					return out, nil
				}
			}
		}
	}
}

// pollOf describes a poll and its results.
func pollOf(m *tg.MessageMediaPoll) *engine.Poll {
	p := &engine.Poll{Question: m.Poll.Question.Text, Multiple: m.Poll.MultipleChoice, Quiz: m.Poll.Quiz,
		Public: m.Poll.PublicVoters, Closed: m.Poll.Closed, Voters: m.Results.TotalVoters}
	for _, ac := range m.Poll.Answers {
		a, ok := ac.(*tg.PollAnswer)
		if !ok {
			continue
		}
		opt := engine.PollOption{Text: a.Text.Text}
		for _, r := range m.Results.Results {
			if string(r.Option) == string(a.Option) {
				opt.Voters, opt.Chosen, opt.Correct = r.Voters, r.Chosen, r.Correct
			}
		}
		p.Options = append(p.Options, opt)
	}
	return p
}
