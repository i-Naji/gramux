package app

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/format"
)

// BotWriter writes as a bot account. The live engine implements it.
type BotWriter interface {
	SendTo(ctx context.Context, a engine.Account, chatID string, id int64, text string, o engine.SendOptions) (int, error)
	EditMessage(ctx context.Context, a engine.Account, chatID string, msgID int, text string) error
	BotEdit(ctx context.Context, a engine.Account, chatID string, msgID int, text string, ents []format.Entity, buttons [][]engine.OutButton) error
	DeleteMessages(ctx context.Context, a engine.Account, chatID string, ids []int) error
	React(ctx context.Context, a engine.Account, chatID string, msgID int, emoji string) error
	SetCommands(ctx context.Context, a engine.Account, cmds []engine.BotCommand) error
	BotUsername(a engine.Account) string
	// BotChat is the chat a user account has with the bot, "user:N", or ""
	// while the bot is not connected.
	BotChat(a engine.Account) string
	Upload(ctx context.Context, a engine.Account, chatID string, f engine.OutFile) (engine.Upload, error)
	SendFile(ctx context.Context, a engine.Account, chatID string, id int64, up engine.Upload, caption string, o engine.SendOptions) (int, error)
	SendPoll(ctx context.Context, a engine.Account, chatID string, id int64, p engine.OutPoll, o engine.SendOptions) (int, error)
	AnswerInline(ctx context.Context, a engine.Account, queryID int64, results []engine.InlineArticle, cache int) error
	DecideJoin(ctx context.Context, a engine.Account, chat, user string, approve bool) error
}

// chatWriter is what sends, edits, deletes and reacts for an account.
type chatWriter interface {
	SendTo(ctx context.Context, a engine.Account, chatID string, id int64, text string, o engine.SendOptions) (int, error)
	EditMessage(ctx context.Context, a engine.Account, chatID string, msgID int, text string) error
	DeleteMessages(ctx context.Context, a engine.Account, chatID string, ids []int) error
	React(ctx context.Context, a engine.Account, chatID string, msgID int, emoji string) error
	Upload(ctx context.Context, a engine.Account, chatID string, f engine.OutFile) (engine.Upload, error)
	SendFile(ctx context.Context, a engine.Account, chatID string, id int64, up engine.Upload, caption string, o engine.SendOptions) (int, error)
	SendPoll(ctx context.Context, a engine.Account, chatID string, id int64, p engine.OutPoll, o engine.SendOptions) (int, error)
}

func (s *Service) writer(a engine.Account) chatWriter {
	if s.Bots[a] && s.BotWriter != nil {
		return s.BotWriter
	}
	return s.Chats
}

// Limits of a bot's buttons, as Telegram takes them.
const (
	maxButtonRows   = 10
	maxButtonsInRow = 8
	maxButtonText   = 64
	maxButtonData   = 64 // bytes
)

// checkButtons checks an inline keyboard: only a bot sends one.
func (s *Service) checkButtons(a engine.Account, rows [][]engine.OutButton) error {
	if len(rows) == 0 {
		return nil
	}
	if !s.Bots[a] {
		return bad("buttons", "only a bot account sends buttons")
	}
	if len(rows) > maxButtonRows {
		return bad("buttons", "has at most %d rows", maxButtonRows)
	}
	for _, row := range rows {
		if len(row) == 0 || len(row) > maxButtonsInRow {
			return bad("buttons", "has 1 to %d buttons in a row", maxButtonsInRow)
		}
		for _, b := range row {
			switch {
			case strings.TrimSpace(b.Text) == "" || len([]rune(b.Text)) > maxButtonText:
				return bad("buttons", "each has a text of 1 to %d characters", maxButtonText)
			case (b.Data == "") == (b.URL == ""):
				return bad("buttons", "each has data, sent back when pressed, or a url, not both")
			case len(b.Data) > maxButtonData:
				return bad("buttons", "data is at most %d bytes", maxButtonData)
			case strings.HasPrefix(b.Data, engine.ApprovalPrefix):
				return bad("buttons", "data may not start with %q, which approval cards use", engine.ApprovalPrefix)
			case b.URL != "":
				u, err := url.Parse(b.URL)
				if err != nil || (u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "tg") || u.Host == "" && u.Scheme != "tg" {
					return bad("buttons", "a url is http, https or tg")
				}
			}
		}
	}
	return nil
}

// PressesView is what people pressed under the bot's messages, oldest
// first. Pass Next as after to wait for more.
type PressesView struct {
	Chat    string           `json:"chat"`
	Presses []botstore.Press `json:"presses"`
	Next    int              `json:"next"`
}

// BotPresses returns the presses of the bot's buttons in a chat after an
// id, waiting up to seconds for one. Every press was answered when it
// came: the agent replies by sending or editing a message.
func (s *Service) BotPresses(ctx context.Context, g Grant, account, chat string, after, seconds int) (view PressesView, err error) {
	c, err := s.enter("bot presses", g, account, chat)
	defer func() { c.done(err, "chat", chat, "presses", len(view.Presses)) }()
	if err != nil {
		return PressesView{}, err
	}
	if !s.Bots[c.a] {
		return PressesView{}, fmt.Errorf("%w: %s is not a bot account", ErrUnsupported, account)
	}
	switch {
	case after < 0:
		return PressesView{}, bad("after", "must not be negative")
	case seconds < 0 || seconds > MaxChatWait:
		return PressesView{}, bad("wait_seconds", "is 0 to %d", MaxChatWait)
	}
	list, err := s.BotStore.Presses(ctx, c.a, chat, after, time.Duration(seconds)*time.Second)
	if err != nil {
		return PressesView{}, err
	}
	view = PressesView{Chat: chat, Presses: list, Next: after}
	if len(list) > 0 {
		view.Next = list[len(list)-1].ID
	}
	return view, nil
}

var commandName = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

// BotCommandsSet replaces the bot's command menu, shown to everyone who
// writes to it; an empty list clears it.
func (s *Service) BotCommandsSet(ctx context.Context, g Grant, account string, cmds []engine.BotCommand) (res Changed, err error) {
	c, err := s.enter("commands set", g, account, "")
	defer func() { c.done(err, "chat", "", "commands", len(cmds)) }()
	if err != nil {
		return Changed{}, err
	}
	if !s.Bots[c.a] || s.BotWriter == nil {
		return Changed{}, fmt.Errorf("%w: only a bot account has a command menu", ErrUnsupported)
	}
	if len(cmds) > 100 {
		return Changed{}, bad("commands", "has at most 100 entries")
	}
	for _, cmd := range cmds {
		switch {
		case !commandName.MatchString(cmd.Command):
			return Changed{}, bad("commands", "names are 1 to 32 lower-case letters, digits or _, without the /")
		case strings.TrimSpace(cmd.Description) == "" || len([]rune(cmd.Description)) > 256:
			return Changed{}, bad("commands", "each has a description of 1 to 256 characters")
		}
	}
	if _, err := s.gate(ctx, c, cmds, ""); err != nil {
		return Changed{}, err
	}
	if err := s.perform(ctx, c, func(ctx context.Context) ([]int, error) {
		return nil, s.BotWriter.SetCommands(ctx, c.a, cmds)
	}); err != nil {
		return Changed{}, err
	}
	done := "commands set"
	if len(cmds) == 0 {
		done = "commands cleared"
	}
	return Changed{Done: done}, nil
}

// BotHealthView is how one bot account is doing.
type BotHealthView struct {
	Account string `json:"account"`
	engine.BotHealth
	// Paired says the bot has an owner; it answers only them and AllowUsers.
	Paired bool `json:"paired"`
}

// BotHealth reports on the owner's bot accounts.
func (s *Service) BotHealth(ctx context.Context, g Grant) ([]BotHealthView, error) {
	if !g.Can(ScopeAccounts) {
		return nil, ErrForbidden
	}
	reader, _ := s.BotWriter.(interface {
		BotHealth(engine.Account) engine.BotHealth
	})
	out := []BotHealthView{}
	for _, id := range g.Accounts {
		a := engine.Account{Tenant: g.Tenant, User: id}
		if !s.Bots[a] {
			continue
		}
		v := BotHealthView{Account: id}
		if reader != nil {
			v.BotHealth = reader.BotHealth(a)
		}
		if s.BotStore != nil {
			_, v.Paired, _ = s.BotStore.Owner(ctx, a)
		}
		out = append(out, v)
	}
	return out, nil
}

// BotEventsView is what happened to a bot after a cursor.
type BotEventsView struct {
	Events []botstore.Event `json:"events"`
	Next   int              `json:"next"`
}

// shows reports whether the grant may see an event: one in a chat by the chat,
// and an inline query, which is in none, by the person who typed it.
func (g Grant) shows(e botstore.Event) bool {
	if e.Chat == "" {
		return g.readable(e.FromID)
	}
	return g.readable(e.Chat)
}

// BotEvents returns a bot's inline queries and the comings and goings in
// its groups, after a cursor, waiting up to seconds for one. Events of
// chats and people off the read list are left out.
func (s *Service) BotEvents(ctx context.Context, g Grant, account string, after, seconds int) (view BotEventsView, err error) {
	c, err := s.enter("bot events", g, account, "")
	defer func() { c.done(err, "events", len(view.Events)) }()
	if err != nil {
		return BotEventsView{}, err
	}
	if !s.Bots[c.a] || s.BotStore == nil {
		return BotEventsView{}, fmt.Errorf("%w: events are a bot account's", ErrUnsupported)
	}
	if after < 0 || seconds < 0 || seconds > MaxChatWait {
		return BotEventsView{}, bad("wait_seconds", "is 0 to %d", MaxChatWait)
	}
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	view = BotEventsView{Events: []botstore.Event{}, Next: after}
	for {
		evs, err := s.BotStore.Events(ctx, c.a, view.Next, time.Until(deadline))
		if err != nil {
			return BotEventsView{}, err
		}
		for _, e := range evs {
			view.Next = e.ID
			if c.g.shows(e) {
				view.Events = append(view.Events, e)
			}
		}
		if len(view.Events) > 0 || len(evs) == 0 || !time.Now().Before(deadline) {
			return view, nil
		}
	}
}

// InlineAnswer answers an inline query of the bot's with up to 20 articles.
func (s *Service) InlineAnswer(ctx context.Context, g Grant, account, queryID string, results []engine.InlineArticle, cache int) (res ActionResult, err error) {
	c, err := s.enter("inline answer", g, account, "")
	defer func() { c.done(err, "state", res.State) }()
	if err != nil {
		return ActionResult{}, err
	}
	if !s.Bots[c.a] || s.BotWriter == nil {
		return ActionResult{}, fmt.Errorf("%w: inline answers are a bot account's", ErrUnsupported)
	}
	id, perr := strconv.ParseInt(queryID, 10, 64)
	switch {
	case perr != nil:
		return ActionResult{}, bad("query_id", "is the query_id of an inline_query event")
	case len(results) == 0 || len(results) > 20:
		return ActionResult{}, bad("results", "are 1 to 20 articles")
	case cache < 0 || cache > 3600:
		return ActionResult{}, bad("cache_seconds", "is 0 to 3600")
	}
	for _, r := range results {
		if strings.TrimSpace(r.Title) == "" || strings.TrimSpace(r.Text) == "" || len([]rune(r.Text)) > 4096 {
			return ActionResult{}, bad("results", "each has a title and a text of at most 4096 characters")
		}
	}
	if _, err := s.gate(ctx, c, results, ""); err != nil {
		return ActionResult{}, err
	}
	// Only a query that BotEvents has for this access.
	asked, found, err := s.BotStore.InlineQuery(ctx, c.a, queryID)
	if err != nil {
		return ActionResult{}, err
	}
	if !found || !g.Can(ScopeRead) || !c.g.shows(asked) {
		return ActionResult{}, fmt.Errorf("%w: no inline query %s", ErrNotFound, queryID)
	}
	if err := s.perform(ctx, c, func(ctx context.Context) ([]int, error) {
		return nil, s.BotWriter.AnswerInline(ctx, c.a, id, results, cache)
	}); err != nil {
		return ActionResult{}, err
	}
	return ActionResult{State: ActionDone}, nil
}

// JoinDecide approves or declines a request to join a chat the bot
// administers, on the send list.
func (s *Service) JoinDecide(ctx context.Context, g Grant, account, chat, user string, approve bool) (res ActionResult, err error) {
	c, err := s.enter("join decide", g, account, chat)
	defer func() { c.done(err, "chat", chat, "state", res.State) }()
	if err != nil {
		return ActionResult{}, err
	}
	if !s.Bots[c.a] || s.BotWriter == nil {
		return ActionResult{}, fmt.Errorf("%w: a user account decides join requests with chat_manage", ErrUnsupported)
	}
	if !strings.HasPrefix(user, "user:") || !chatID.MatchString(user) {
		return ActionResult{}, bad("user", "is a person, such as user:123")
	}
	verb := "decline"
	if approve {
		verb = "approve"
	}
	parked, err := s.gate(ctx, c, joinDecision{user, approve}, verb+" the request of "+user+" to join")
	if err != nil || parked != nil {
		return parkedAction(c, parked), err
	}
	if err := s.perform(ctx, c, func(ctx context.Context) ([]int, error) {
		return nil, s.BotWriter.DecideJoin(ctx, c.a, chat, user, approve)
	}); err != nil {
		return ActionResult{}, err
	}
	return ActionResult{State: ActionDone, Chat: chat}, nil
}
