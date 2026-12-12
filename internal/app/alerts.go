package app

import (
	"context"
	"crypto/rand"
	"encoding/binary"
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
	pause := time.Second
	cursor := ""
	round := func() error {
		page, err := feed.Changes(ctx, a, cursor, keep, 45*time.Second, 200)
		if err != nil {
			return err
		}
		cursor = page.Cursor
		var lines []string
		// The owner bot's own messages, alerts among them, never alert.
		botChat := ""
		if s.BotWriter != nil {
			botChat = s.BotWriter.BotChat(s.OwnerBots[a.Tenant])
		}
		for _, ch := range page.Changes {
			if ch.Kind != engine.ChangeNew || ch.Message == nil || ch.Chat == botChat && botChat != "" {
				continue
			}
			for _, r := range rules {
				if why := r.match(ch.Chat, *ch.Message); why != "" {
					lines = append(lines, alertLine(r.Name, why, ch))
					break
				}
			}
		}
		if len(lines) == 0 {
			return nil
		}
		if err := s.tellOwner(ctx, a.Tenant, alertText(lines)); err != nil {
			log.Warn("alert not sent", "account", a.String(), "matches", len(lines), "err", err)
		}
		sleepCtx(ctx, alertGap)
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

// alertText puts up to ten matches in one message.
func alertText(lines []string) string {
	const most = 10
	out := strings.Join(lines[:min(len(lines), most)], "\n\n")
	if extra := len(lines) - most; extra > 0 {
		out += fmt.Sprintf("\n\n…and %d more", extra)
	}
	return out
}

// tellOwner sends the owner of a tenant a message from the service itself,
// through the tenant's owner bot.
func (s *Service) tellOwner(ctx context.Context, tenant, text string) error {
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
	var b [8]byte
	_, _ = rand.Read(b[:])
	id := int64(binary.BigEndian.Uint64(b[:]) >> 1)
	for _, part := range splitPlain(text) {
		if _, err := s.BotWriter.SendTo(ctx, bot, owner, id, part, engine.SendOptions{}); err != nil {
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
