package gotd

import (
	"context"
	"fmt"
	"math"
	"sort"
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

// Pin implements engine.ChatExtras with messages.updatePinnedMessage.
func (e *Engine) Pin(ctx context.Context, a engine.Account, chatID string, msgID int, unpin bool) error {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return err
	}
	if err := c.inChat(ctx, in, chatID, msgID); err != nil {
		return err
	}
	_, err = c.API.MessagesUpdatePinnedMessage(ctx, &tg.MessagesUpdatePinnedMessageRequest{Peer: in, ID: msgID, Unpin: unpin})
	return classify(err)
}

// Pinned implements engine.ChatExtras with messages.search for pinned
// messages.
func (e *Engine) Pinned(ctx context.Context, a engine.Account, chatID string) ([]engine.ChatMessage, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return nil, err
	}
	res, err := c.API.MessagesSearch(ctx, &tg.MessagesSearchRequest{Peer: in, Filter: &tg.InputMessagesFilterPinned{}, Limit: 100})
	if err != nil {
		return nil, classify(err)
	}
	out, _ := rendered(res)
	return out, nil
}

// Around implements engine.ChatExtras: one messages.getHistory from n
// messages above the message, and for a supergroup or channel
// channels.exportMessageLink.
func (e *Engine) Around(ctx context.Context, a engine.Account, chatID string, msgID, n int) ([]engine.ChatMessage, string, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return nil, "", err
	}
	res, err := c.API.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: in, OffsetID: msgID, AddOffset: -(n + 1), Limit: 2*n + 1})
	if err != nil {
		return nil, "", classify(err)
	}
	out, _ := rendered(res)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	link := ""
	if ch, ok := in.(*tg.InputPeerChannel); ok {
		exported, err := c.API.ChannelsExportMessageLink(ctx, &tg.ChannelsExportMessageLinkRequest{
			Channel: &tg.InputChannel{ChannelID: ch.ChannelID, AccessHash: ch.AccessHash}, ID: msgID,
		})
		if err == nil {
			link = exported.Link
		}
	}
	return out, link, nil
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
			return out, engine.WaitOver(ctx)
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

// Organize implements engine.ChatExtras, and keeps the chat list in step.
func (e *Engine) Organize(ctx context.Context, a engine.Account, chatID, op string, until time.Time) error {
	c, in, ch, err := e.listed(ctx, a, chatID)
	if err != nil {
		return err
	}
	switch op {
	case engine.Archive, engine.Unarchive:
		folder := map[string]int{engine.Archive: 1, engine.Unarchive: 0}[op]
		if _, err := c.API.FoldersEditPeerFolders(ctx, []tg.InputFolderPeer{{Peer: in, FolderID: folder}}); err != nil {
			return classify(err)
		}
		if c.invalidateLight(chatID) {
			return nil
		}
		return c.Chats.Fold(ctx, c.UserID, ch.Kind, ch.PeerID, folder)
	case engine.Mute, engine.Unmute:
		v, stored := 0, time.Time{}
		if op == engine.Mute {
			// Telegram's "for ever" is the largest time it takes.
			v, stored = math.MaxInt32, time.Unix(math.MaxInt32, 0).UTC()
			if !until.IsZero() {
				v, stored = int(until.Unix()), until.UTC()
			}
		}
		settings := tg.InputPeerNotifySettings{}
		settings.SetMuteUntil(v)
		if _, err := c.API.AccountUpdateNotifySettings(ctx, &tg.AccountUpdateNotifySettingsRequest{
			Peer: &tg.InputNotifyPeer{Peer: in}, Settings: settings,
		}); err != nil {
			return classify(err)
		}
		if c.invalidateLight(chatID) {
			return nil
		}
		return c.Chats.Mute(ctx, c.UserID, ch.Kind, ch.PeerID, stored)
	case engine.PinChat, engine.UnpinChat:
		pinned := op == engine.PinChat
		if _, err := c.API.MessagesToggleDialogPin(ctx, &tg.MessagesToggleDialogPinRequest{Pinned: pinned, Peer: &tg.InputDialogPeer{Peer: in}}); err != nil {
			return classify(err)
		}
		if c.invalidateLight(chatID) {
			return nil
		}
		return c.Chats.Pin(ctx, c.UserID, ch.Kind, ch.PeerID, pinned)
	case engine.Leave:
		switch v := in.(type) {
		case *tg.InputPeerChannel:
			_, err = c.API.ChannelsLeaveChannel(ctx, &tg.InputChannel{ChannelID: v.ChannelID, AccessHash: v.AccessHash})
		case *tg.InputPeerChat:
			_, err = c.API.MessagesDeleteChatUser(ctx, &tg.MessagesDeleteChatUserRequest{ChatID: v.ChatID, UserID: &tg.InputUserSelf{}})
		default:
			return fmt.Errorf("%w: a chat with a person cannot be left", engine.ErrRejected)
		}
		if err != nil {
			return classify(err)
		}
		// The list is read again on next use, without the chat.
		if c.invalidateLight(chatID) {
			return nil
		}
		return c.Chats.MarkStale(ctx, c.UserID)
	}
	return fmt.Errorf("%w: no such step %q", engine.ErrRejected, op)
}

// Transcribe implements engine.ChatExtras with messages.transcribeAudio.
func (e *Engine) Transcribe(ctx context.Context, a engine.Account, chatID string, msgID int) (string, bool, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return "", false, err
	}
	if err := c.inChat(ctx, in, chatID, msgID); err != nil {
		return "", false, err
	}
	res, err := c.API.MessagesTranscribeAudio(ctx, &tg.MessagesTranscribeAudioRequest{Peer: in, MsgID: msgID})
	if err != nil {
		return "", false, classify(err)
	}
	return res.Text, res.Pending, nil
}
