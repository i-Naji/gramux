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
			b.l.log().Error("bot message not kept", "account", b.a.String(), "err", err)
		}
	}
	return b.next.Handle(ctx, u)
}

// allowed reports whether a person may reach the bot in private.
func (b botIngest) allowed(ctx context.Context, id int64) bool {
	if slices.Contains(b.l.Bots[b.a].AllowUsers, id) {
		return true
	}
	o, ok, err := b.l.Store.BotOwner(ctx, b.a)
	return err == nil && ok && o.ID == id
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
	var in []botstore.Incoming
	add := func(mc tg.MessageClass) {
		var peer tg.PeerClass
		switch v := mc.(type) {
		case *tg.Message:
			peer = v.PeerID
		case *tg.MessageService:
			peer = v.PeerID
		default:
			return
		}
		cm, ok := ents.render(mc)
		if !ok {
			return
		}
		kind, id := space(peer)
		if kind == "" {
			return
		}
		if kind == chats.User && !b.allowed(ctx, id) {
			return // a stranger writing to the bot in private
		}
		item := botstore.Incoming{Chat: chatRef(kind, id), Kind: kind, Msg: cm}
		if ch := ents.describe(peer); ch != nil {
			item.Kind, item.Title, item.Username = ch.Kind, ch.Title, ch.Username
		}
		in = append(in, item)
	}
	for _, x := range list {
		switch v := x.(type) {
		case *tg.UpdateNewMessage:
			add(v.Message)
		case *tg.UpdateNewChannelMessage:
			add(v.Message)
		case *tg.UpdateEditMessage:
			add(v.Message)
		case *tg.UpdateEditChannelMessage:
			add(v.Message)
		case *tg.UpdateBotCallbackQuery:
			b.press(ctx, bot, ents, v)
		case *tg.UpdateBotInlineQuery:
			// Only those allowed to drive the bot get answers.
			if b.allowed(ctx, v.UserID) {
				b.event(ctx, ents, botstore.Event{Kind: "inline_query", Data: v.Query, QueryID: strconv.FormatInt(v.QueryID, 10)}, v.UserID)
			}
		case *tg.UpdateChannelParticipant:
			b.event(ctx, ents, botstore.Event{Kind: memberChange(v.PrevParticipant == nil, v.NewParticipant == nil), Chat: chatRef(chats.Channel, v.ChannelID)}, v.UserID)
		case *tg.UpdateChatParticipant:
			b.event(ctx, ents, botstore.Event{Kind: memberChange(v.PrevParticipant == nil, v.NewParticipant == nil), Chat: chatRef(chats.Group, v.ChatID)}, v.UserID)
		case *tg.UpdateBotChatInviteRequester:
			kind, id := space(v.Peer)
			b.event(ctx, ents, botstore.Event{Kind: "join_request", Chat: chatRef(kind, id), Data: v.About}, v.UserID)
		case *tg.UpdateDeleteMessages:
			if err := b.l.BotStore.Delete(ctx, b.a, "", v.Messages); err != nil {
				return err
			}
		case *tg.UpdateDeleteChannelMessages:
			if err := b.l.BotStore.Delete(ctx, b.a, chatRef(chats.Channel, v.ChannelID), v.Messages); err != nil {
				return err
			}
		}
	}
	return b.l.BotStore.Keep(ctx, b.a, in)
}

// chatRef is the chat id of a kind and number, as the chat list names it.
func chatRef(kind string, id int64) string {
	prefix := map[string]string{chats.User: "user:", chats.Group: "chat:", chats.Channel: "channel:"}[kind]
	return prefix + strconv.FormatInt(id, 10)
}

// press keeps a button press from someone allowed to drive the bot and
// answers every press at once, so the button stops spinning; the agent
// answers by sending or editing messages. Presses from anyone else are
// answered as not allowed and not kept.
func (b botIngest) press(ctx context.Context, bot *botState, ents entities, q *tg.UpdateBotCallbackQuery) {
	ok := b.allowed(ctx, q.UserID)
	if ok {
		kind, id := space(q.Peer)
		p := botstore.Press{Chat: chatRef(kind, id), Message: q.MsgID, FromID: "user:" + strconv.FormatInt(q.UserID, 10), Data: string(q.Data)}
		if u, found := ents.users[q.UserID]; found {
			p.From = strings.TrimSpace(u.FirstName + " " + u.LastName)
		}
		switch {
		case strings.HasPrefix(p.Data, engine.ApprovalPrefix):
			// An approval card: decided by the service, never shown to agents.
			if hook := b.l.OnApprovalPress; hook != nil {
				if err := b.l.Go.run(b.l.log(), "approval press", func(ctx context.Context) { hook(ctx, b.a, p) }); err != nil {
					b.l.log().Warn("approval press not taken", "account", b.a.String(), "err", err)
				}
			}
		default:
			if err := b.l.BotStore.KeepPress(ctx, b.a, p); err != nil {
				b.l.log().Error("button press not kept", "account", b.a.String(), "err", err)
			}
		}
	}
	if bot == nil {
		return
	}
	answer := &tg.MessagesSetBotCallbackAnswerRequest{QueryID: q.QueryID}
	if !ok {
		answer.SetMessage("Not allowed")
	}
	// While the service stops, the button just goes on spinning for a while.
	_ = b.l.Go.run(b.l.log(), "press answer", func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if _, err := bot.api.MessagesSetBotCallbackAnswer(ctx, answer); err != nil {
			b.l.log().Warn("button press not answered", "account", b.a.String(), "err", err)
		}
	})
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

// event keeps an event, naming who it is about.
func (b botIngest) event(ctx context.Context, ents entities, e botstore.Event, userID int64) {
	if b.l.BotStore == nil {
		return
	}
	e.FromID = "user:" + strconv.FormatInt(userID, 10)
	if u, found := ents.users[userID]; found {
		e.From = strings.TrimSpace(u.FirstName + " " + u.LastName)
	}
	if err := b.l.BotStore.KeepEvent(ctx, b.a, e); err != nil {
		b.l.log().Error("bot event not kept", "account", b.a.String(), "err", err)
	}
}
