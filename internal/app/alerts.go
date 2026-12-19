package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/recovery"
)

// AlertRule is an owner's rule: a new message from someone else in Chats
// ("*" for any) that comes from one of From, holds one of Keywords, or
// mentions the account is pushed to the owner through the owner bot. With
// none of From, Keywords and Mentions every new message in Chats is.
type AlertRule struct {
	Name     string
	Account  engine.Account
	Chats    []string
	From     []string
	Keywords []string
	Mentions bool
}

// match says why a message matches the rule, or "".
func (r AlertRule) match(chat string, m engine.ChatMessage) string {
	if m.Out || !slices.Contains(r.Chats, "*") && !slices.Contains(r.Chats, chat) {
		return ""
	}
	if len(r.From) == 0 && len(r.Keywords) == 0 && !r.Mentions {
		return "new message"
	}
	if r.Mentions && m.MentionsMe {
		return "mentions you"
	}
	if slices.Contains(r.From, m.FromID) {
		return "from " + m.From
	}
	text := strings.ToLower(m.Text)
	for _, k := range r.Keywords {
		if strings.Contains(text, strings.ToLower(k)) {
			return "“" + k + "”"
		}
	}
	return ""
}

// alertGap is the least time between two alert messages of one account.
const alertGap = 3 * time.Second

// RunAlerts pushes what the rules match to the owner until ctx ends. Rules
// of one account share a reading of its change feed.
func (s *Service) RunAlerts(ctx context.Context, rules []AlertRule, log *slog.Logger) {
	byAccount := map[engine.Account][]AlertRule{}
	for _, r := range rules {
		byAccount[r.Account] = append(byAccount[r.Account], r)
	}
	var wg sync.WaitGroup
	for a, rs := range byAccount {
		wg.Go(func() { s.alertLoop(ctx, a, rs, log) })
	}
	wg.Wait()
}

func (s *Service) alertLoop(ctx context.Context, a engine.Account, rules []AlertRule, log *slog.Logger) {
	feed, ok := s.Chats.(engine.ChangeFeed)
	if !ok {
		log.Error("alerts need an engine with a change feed")
		return
	}
	keep := func(chat string) bool {
		for _, r := range rules {
			if slices.Contains(r.Chats, "*") || slices.Contains(r.Chats, chat) {
				return true
			}
		}
		return false
	}
	queue := &alertQueue{more: make(chan struct{}, 1)}
	var sender sync.WaitGroup
	defer sender.Wait()
	sender.Go(func() { s.sendAlerts(ctx, a, queue, log) })
	pause := time.Second
	cursor := ""
	round := func() error {
		page, err := feed.Changes(ctx, a, cursor, keep, 45*time.Second, 200)
		if err != nil {
			return err
		}
		cursor = page.Cursor
		if page.Reset != "" {
			queue.lose()
		}
		// The owner bot's own messages, alerts among them, never alert.
		botChat := ""
		if s.BotWriter != nil {
			botChat = s.BotWriter.BotChat(s.OwnerBots[a.Tenant])
		}
		for _, ch := range page.Changes {
			if ch.Kind == engine.ChangeGap {
				queue.lose()
			}
			if ch.Kind != engine.ChangeNew || ch.Message == nil || ch.Chat == botChat && botChat != "" {
				continue
			}
			for _, r := range rules {
				if why := r.match(ch.Chat, *ch.Message); why != "" {
					queue.add(alertLine(r.Name, why, ch))
					break
				}
			}
		}
		return nil
	}
	for ctx.Err() == nil {
		err := recovery.Do(log, "alerts", round)
		if err == nil {
			pause = time.Second
			continue
		}
		if ctx.Err() == nil {
			log.Warn("alerts cannot read changes", "account", a.String(), "err", err, "retry_in", pause)
			sleepCtx(ctx, pause)
			pause = min(2*pause, time.Minute)
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// alertLine is one match: the rule, why, where and an excerpt.
func alertLine(rule, why string, ch engine.Change) string {
	where := ch.ChatTitle
	if where == "" {
		where = ch.Chat
	}
	who := ch.Message.From
	text := strings.Join(strings.Fields(ch.Message.Text), " ")
	if text == "" && ch.Message.Media != "" {
		text = "[" + ch.Message.Media + "]"
	}
	if r := []rune(text); len(r) > 280 {
		text = string(r[:280]) + "…"
	}
	line := fmt.Sprintf("🔔 %s (%s) · %s", rule, why, where)
	if who != "" && who != where {
		line += " · " + who
	}
	line += "\n" + text
	if n, ok := strings.CutPrefix(ch.Chat, "channel:"); ok {
		line += fmt.Sprintf("\nhttps://t.me/c/%s/%d", n, ch.Message.ID)
	}
	return line
}

// maxAlerts is how many matches wait to be sent, for one account.
const maxAlerts = 200

// alertsLost tells the owner that matches are missing.
const alertsLost = "⚠️ Some alerts may be missing: more happened than could be followed. Look into the chats that matter."

// alertQueue holds the matches of an account until the owner has them. It is in
// memory only.
type alertQueue struct {
	mu    sync.Mutex
	lines []string
	lost  bool // since the owner was last told
	more  chan struct{}
}

func (q *alertQueue) add(line string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.lines) == maxAlerts {
		q.lost = true
	} else {
		q.lines = append(q.lines, line)
	}
	q.wake()
}

// lose notes that the feed left something out.
func (q *alertQueue) lose() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.lost = true
	q.wake()
}

func (q *alertQueue) wake() {
	select {
	case q.more <- struct{}{}:
	default:
	}
}

// take returns the next message for the owner, with up to ten matches, or "".
func (q *alertQueue) take() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := min(len(q.lines), 10)
	text := strings.Join(q.lines[:n], "\n\n")
	q.lines = q.lines[n:]
	if len(q.lines) == 0 && q.lost {
		q.lost = false
		text = strings.TrimPrefix(text+"\n\n"+alertsLost, "\n\n")
	}
	return text
}

// sendAlerts sends what the queue holds until ctx ends. A message keeps its
// identifier over all tries, so that none arrives twice.
func (s *Service) sendAlerts(ctx context.Context, a engine.Account, q *alertQueue, log *slog.Logger) {
	for ctx.Err() == nil {
		text := q.take()
		if text == "" {
			select {
			case <-ctx.Done():
			case <-q.more:
			}
			continue
		}
		id, pause := randomID(), time.Second
		for ctx.Err() == nil {
			err := recovery.Do(log, "alert", func() error { return s.tellOwner(ctx, a.Tenant, text, id) })
			if err == nil {
				break
			}
			pause = max(pause, time.Duration(retryAfter(err))*time.Second)
			log.Warn("alert not sent", "account", a.String(), "err", err, "retry_in", pause)
			sleepCtx(ctx, pause)
			pause = min(2*pause, time.Minute)
		}
		sleepCtx(ctx, alertGap)
	}
}

// loginEndedTries is how often the news of an ended login is tried: the owner
// bot may still be connecting.
const loginEndedTries = 8

// LoginEnded tells the owner that Telegram ended an account's login. Agents
// that need the account learn it when they call; the owner would not.
func (s *Service) LoginEnded(e *engine.LoginEnded) {
	a := e.Account
	log := s.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	log.Warn("login ended", "account", a.String(), "reason", e.Reason)
	if _, has := s.OwnerBots[a.Tenant]; !has {
		return
	}
	text := "Gramux can't use your account " + a.User + ": " + e.Message() + ".\n\n" + e.Advice() + "."
	err := s.Work.Go("tell the owner of an ended login", func(ctx context.Context) {
		id, pause := randomID(), 2*time.Second
		for range loginEndedTries {
			err := s.tellOwner(ctx, a.Tenant, text, id)
			if err == nil || ctx.Err() != nil {
				return
			}
			pause = max(pause, time.Duration(retryAfter(err))*time.Second)
			log.Warn("the owner was not told of the ended login", "account", a.String(), "err", err, "retry_in", pause)
			sleepCtx(ctx, pause)
			pause = min(2*pause, 5*time.Minute)
		}
	})
	if err != nil {
		log.Warn("the owner was not told of the ended login", "account", a.String(), "err", err)
	}
}

// tellOwner sends the owner of a tenant a message from the service itself,
// through the tenant's owner bot. Its parts go out under id and the numbers
// after it, so that it can be sent again.
func (s *Service) tellOwner(ctx context.Context, tenant, text string, id int64) error {
	ctx, end, err := s.Work.Write(ctx)
	if err != nil {
		return err
	}
	defer end()
	bot, has := s.OwnerBots[tenant]
	if !has || s.BotWriter == nil || s.BotStore == nil {
		return fmt.Errorf("%w: no owner bot is running", ErrUnsupported)
	}
	owner, ok, err := s.BotStore.Owner(ctx, bot)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: the owner bot has no paired owner", ErrUnsupported)
	}
	for _, part := range splitPlain(text) {
		if _, err := s.BotWriter.SendTo(ctx, bot, owner, id, part, engine.SendOptions{}); err != nil && !errors.Is(err, engine.ErrDuplicateSend) {
			return err
		}
		id++
	}
	return nil
}

// splitPlain cuts text into Telegram-sized parts.
func splitPlain(text string) []string {
	parts, err := formatted(text, "")
	if err != nil {
		return []string{text}
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, p.Text)
	}
	return out
}
