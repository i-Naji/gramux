package gotd

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/recovery"
)

// botIngest keeps what a bot receives, in the order the update loop applies
// it, so messages that arrived while it was away are kept too. A private
// chat is kept only with the paired owner and the allowed users: anyone else
// who writes to the bot is ignored, so strangers cannot reach its agents.
type botIngest struct {
	l    *Live
	a    engine.Account
	next telegram.UpdateHandler
}

func (b botIngest) Handle(ctx context.Context, u tg.UpdatesClass) error {
	if st, err := b.l.connectedBot(b.a); err == nil {
		st.last.Store(time.Now().Unix())
	}
	if b.l.BotStore != nil {
		if err := recovery.Do(b.l.log(), "bot update", func() error { return b.keep(ctx, u) }); err != nil {
			// The checkpoint does not move past it: the bot reconnects, and
			// Telegram brings it again.
			b.l.log().Error("bot update not kept", "account", b.a.String(), "err", err)
			return err
		}
	}
	return b.next.Handle(ctx, u)
}

// allowed reports whether a person may reach the bot in private.
func (b botIngest) allowed(ctx context.Context, id int64) (bool, error) {
	if slices.Contains(b.l.Bots[b.a].AllowUsers, id) {
		return true, nil
	}
	o, ok, err := b.l.Store.BotOwner(ctx, b.a)
	return err == nil && ok && o.ID == id, err
}

func (b botIngest) keep(ctx context.Context, u tg.UpdatesClass) error {
	var list []tg.UpdateClass
	var ents entities
	switch v := u.(type) {
	case *tg.Updates:
		list, ents = v.Updates, index(v.Users, v.Chats)
	case *tg.UpdatesCombined:
		list, ents = v.Updates, index(v.Users, v.Chats)
	case *tg.UpdateShort:
		list, ents = []tg.UpdateClass{v.Update}, index(nil, nil)
	default:
		return nil
	}
	// Remember who the bot hears from, so it can write back to them.
	s := b.l.account(b.a, true)
	s.mu.Lock()
	bot := s.bot
	s.mu.Unlock()
	if bot != nil && bot.client != nil {
		if err := bot.client.remember(ctx, ents); err != nil {
			return err
		}
	}
	var batch []botstore.Item
	var answers []func() // to presses, once they are stored
	add := func(mc tg.MessageClass) error {
		var peer tg.PeerClass
		switch v := mc.(type) {
		case *tg.Message:
			peer = v.PeerID
		case *tg.MessageService:
			peer = v.PeerID
		default:
			return nil
		}
		cm, ok := ents.render(mc)
		kind, id := space(peer)
		if !ok || kind == "" {
			return nil
		}
		if kind == chats.User {
			if ok, err := b.allowed(ctx, id); err != nil || !ok {
				return err // a stranger writing to the bot in private
			}
		}
		item := botstore.Incoming{Chat: chatRef(kind, id), Kind: kind, Msg: cm}
		if ch := ents.describe(peer); ch != nil {
			item.Kind, item.Title, item.Username = ch.Kind, ch.Title, ch.Username
		}
		batch = append(batch, botstore.Item{Message: &item})
		return nil
	}
	event := func(e botstore.Event, userID int64) {
		e.FromID = "user:" + strconv.FormatInt(userID, 10)
		if u, found := ents.users[userID]; found {
			e.From = strings.TrimSpace(u.FirstName + " " + u.LastName)
		}
		batch = append(batch, botstore.Item{Event: &e})
	}
	for _, x := range list {
		var err error
		switch v := x.(type) {
		case *tg.UpdateNewMessage:
			err = add(v.Message)
		case *tg.UpdateNewChannelMessage:
			err = add(v.Message)
		case *tg.UpdateEditMessage:
			err = add(v.Message)
		case *tg.UpdateEditChannelMessage:
			err = add(v.Message)
		case *tg.UpdateBotCallbackQuery:
			var item botstore.Item
			var ok bool
			if item, ok, err = b.press(ctx, ents, v); ok {
				batch = append(batch, item)
			}
			answers = append(answers, func() { b.answer(bot, v.QueryID, ok) })
		case *tg.UpdateBotInlineQuery:
			// Only those allowed to drive the bot get answers.
			var ok bool
			if ok, err = b.allowed(ctx, v.UserID); ok {
				id := strconv.FormatInt(v.QueryID, 10)
				event(botstore.Event{Kind: "inline_query", Data: v.Query, QueryID: id, Once: id}, v.UserID)
			}
		case *tg.UpdateChannelParticipant:
			event(botstore.Event{Kind: memberChange(v.PrevParticipant == nil, v.NewParticipant == nil), Chat: chatRef(chats.Channel, v.ChannelID), Once: numbered(v.Date, v.Qts)}, v.UserID)
		case *tg.UpdateChatParticipant:
			event(botstore.Event{Kind: memberChange(v.PrevParticipant == nil, v.NewParticipant == nil), Chat: chatRef(chats.Group, v.ChatID), Once: numbered(v.Date, v.Qts)}, v.UserID)
		case *tg.UpdateBotChatInviteRequester:
			kind, id := space(v.Peer)
			event(botstore.Event{Kind: "join_request", Chat: chatRef(kind, id), Data: v.About, Once: numbered(v.Date, v.Qts)}, v.UserID)
		case *tg.UpdateDeleteMessages:
			batch = append(batch, botstore.Item{Deleted: &botstore.Deletion{IDs: v.Messages}})
		case *tg.UpdateDeleteChannelMessages:
			batch = append(batch, botstore.Item{Deleted: &botstore.Deletion{Chat: chatRef(chats.Channel, v.ChannelID), IDs: v.Messages}})
		}
		if err != nil {
			return err
		}
	}
	if err := b.l.BotStore.Apply(ctx, b.a, batch); err != nil {
		return err
	}
	for _, answer := range answers {
		answer()
	}
	if slices.ContainsFunc(batch, func(x botstore.Item) bool { return x.Approval != nil }) {
		b.l.takeApprovals(b.a)
	}
	return nil
}

// numbered tells an update from others about the same person and chat, by its date
// and its own number.
func numbered(date, number int) string { return strconv.Itoa(date) + "/" + strconv.Itoa(number) }

// chatRef is the chat id of a kind and number, as the chat list names it. A
// kind that is none of the three gives the bare number, unlike chatID.
func chatRef(kind string, id int64) string {
	prefix := map[string]string{chats.User: "user:", chats.Group: "chat:", chats.Channel: "channel:"}[kind]
	return prefix + strconv.FormatInt(id, 10)
}

// press is a button press from someone allowed to drive the bot. ok is false for
// one from anyone else, which is not kept.
func (b botIngest) press(ctx context.Context, ents entities, q *tg.UpdateBotCallbackQuery) (item botstore.Item, ok bool, err error) {
	if ok, err = b.allowed(ctx, q.UserID); err != nil || !ok {
		return item, false, err
	}
	kind, id := space(q.Peer)
	p := &botstore.Press{Chat: chatRef(kind, id), Message: q.MsgID, FromID: "user:" + strconv.FormatInt(q.UserID, 10), Data: string(q.Data),
		Once: strconv.FormatInt(q.QueryID, 10)}
	if u, found := ents.users[q.UserID]; found {
		p.From = strings.TrimSpace(u.FirstName + " " + u.LastName)
	}
	if strings.HasPrefix(p.Data, engine.ApprovalPrefix) {
		// An approval card: decided by the service, never shown to agents.
		return botstore.Item{Approval: p}, true, nil
	}
	return botstore.Item{Press: p}, true, nil
}

// answer answers a press at once, so the button stops spinning; the agent
// answers by sending or editing messages.
func (b botIngest) answer(bot *botState, queryID int64, allowed bool) {
	if bot == nil {
		return
	}
	req := &tg.MessagesSetBotCallbackAnswerRequest{QueryID: queryID}
	if !allowed {
		req.SetMessage("Not allowed")
	}
	// While the service stops, the button just goes on spinning for a while.
	_ = b.l.Go.run(b.l.log(), "press answer", func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if _, err := bot.api.MessagesSetBotCallbackAnswer(ctx, req); err != nil {
			b.l.log().Warn("button press not answered", "account", b.a.String(), "err", err)
		}
	})
}

// takeApprovals hands the stored presses on approval cards to the service. One
// that it does not take, because it stops, waits for the next start.
func (l *Live) takeApprovals(a engine.Account) {
	if l.OnApprovalPress == nil || l.BotStore == nil {
		return
	}
	if err := l.Go.run(l.log(), "approval press", func(ctx context.Context) {
		waiting, err := l.BotStore.Approvals(ctx, a)
		if err != nil {
			l.log().Error("presses on approval cards not read", "account", a.String(), "err", err)
		}
		for _, p := range waiting {
			if err := l.OnApprovalPress(ctx, a, p); err != nil {
				l.log().Warn("approval press not taken", "account", a.String(), "err", err)
				return
			}
			if err := l.BotStore.Took(context.WithoutCancel(ctx), p.ID); err != nil {
				l.log().Error("approval press not settled", "account", a.String(), "err", err)
			}
		}
	}); err != nil {
		l.log().Warn("approval press not taken", "account", a.String(), "err", err)
	}
}

func memberChange(wasOut, isOut bool) string {
	switch {
	case wasOut && !isOut:
		return "joined"
	case !wasOut && isOut:
		return "left"
	}
	return "changed"
}
