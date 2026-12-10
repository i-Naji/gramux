package gotd

import (
	"context"
	"fmt"
	"time"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
)

var _ engine.ChatExtras = (*Engine)(nil)

// limitsFor is how long an account's file limits are taken as known:
// Premium is bought and runs out rarely.
const limitsFor = 10 * time.Minute

// FileLimits implements engine.ChatExtras: users.getUsers for the account
// itself says whether it has Premium.
func (e *Engine) FileLimits(ctx context.Context, a engine.Account) (engine.FileLimits, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return engine.FileLimits{}, err
	}
	c.limitsMu.Lock()
	defer c.limitsMu.Unlock()
	if time.Since(c.limitsAt) < limitsFor {
		return c.limits, nil
	}
	users, err := c.API.UsersGetUsers(ctx, []tg.InputUserClass{&tg.InputUserSelf{}})
	if err != nil {
		return engine.FileLimits{}, classify(err)
	}
	out := engine.FileLimits{Upload: engine.MaxUpload, Download: engine.MaxDownload}
	for _, u := range users {
		if me, ok := u.(*tg.User); ok && me.Self && me.Premium {
			out.Upload, out.Premium = engine.MaxPremiumUpload, true
		}
	}
	c.limits, c.limitsAt = out, time.Now()
	return out, nil
}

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

// SendPoll implements engine.ChatExtras with messages.sendMedia.
func (e *Engine) SendPoll(ctx context.Context, a engine.Account, chatID string, id int64, p engine.OutPoll, o engine.SendOptions) (int, error) {
	c, in, err := e.sendTarget(ctx, a, chatID)
	if err != nil {
		return 0, err
	}
	return sendPollWith(ctx, c.API, in, id, p, o)
}

// sendPollWith sends a poll as the account api is.
func sendPollWith(ctx context.Context, api *tg.Client, in tg.InputPeerClass, id int64, p engine.OutPoll, o engine.SendOptions) (int, error) {
	poll := tg.Poll{ID: id, Question: tg.TextWithEntities{Text: p.Question}, MultipleChoice: p.Multiple, Quiz: p.Quiz, PublicVoters: p.Public}
	for i, answer := range p.Options {
		poll.Answers = append(poll.Answers, &tg.PollAnswer{Text: tg.TextWithEntities{Text: answer}, Option: []byte{byte('0' + i)}})
	}
	media := &tg.InputMediaPoll{Poll: poll}
	if p.Quiz {
		media.SetCorrectAnswers([]int{p.Correct})
	}
	req := &tg.MessagesSendMediaRequest{Peer: in, Media: media, RandomID: id}
	schedule(req, o)
	res, err := api.MessagesSendMedia(ctx, req)
	if err != nil {
		return 0, sendErr(err)
	}
	return sent(res, id)
}

// Vote implements engine.ChatExtras with messages.sendVote.
func (e *Engine) Vote(ctx context.Context, a engine.Account, chatID string, msgID int, options []int) error {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return err
	}
	media, err := c.pollIn(ctx, chatID, msgID)
	if err != nil {
		return err
	}
	chosen := [][]byte{}
	for _, o := range options {
		if o < 0 || o >= len(media.Poll.Answers) {
			return fmt.Errorf("%w: the poll has no answer %d", engine.ErrRejected, o)
		}
		answer, ok := media.Poll.Answers[o].(*tg.PollAnswer)
		if !ok {
			return fmt.Errorf("%w: the poll has no answer %d", engine.ErrRejected, o)
		}
		chosen = append(chosen, answer.Option)
	}
	_, err = c.API.MessagesSendVote(ctx, &tg.MessagesSendVoteRequest{Peer: in, MsgID: msgID, Options: chosen})
	return classify(err)
}

// Transcribe implements engine.ChatExtras with messages.transcribeAudio.
func (e *Engine) Transcribe(ctx context.Context, a engine.Account, chatID string, msgID int) (string, bool, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return "", false, err
	}
	res, err := c.API.MessagesTranscribeAudio(ctx, &tg.MessagesTranscribeAudioRequest{Peer: in, MsgID: msgID})
	if err != nil {
		return "", false, classify(err)
	}
	return res.Text, res.Pending, nil
}
