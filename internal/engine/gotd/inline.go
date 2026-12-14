package gotd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/engine"
)

// offers asks a bot for its results to a query in a chat. Asked twice the
// bot may count twice, so the request is not repeated.
func (e *Engine) offers(ctx context.Context, a engine.Account, in tg.InputPeerClass, bot, query, cursor string) (*Client, *tg.MessagesBotResults, error) {
	c, b, _, err := e.botPeer(ctx, a, bot)
	if err != nil {
		return nil, nil, err
	}
	res, err := c.API.MessagesGetInlineBotResults(once(ctx), &tg.MessagesGetInlineBotResultsRequest{
		Bot: &tg.InputUser{UserID: b.ID, AccessHash: b.AccessHash}, Peer: in, Query: query, Offset: cursor,
	})
	return c, res, classify(err)
}

func inlineResult(rc tg.BotInlineResultClass) engine.InlineResult {
	out := engine.InlineResult{ID: rc.GetID(), Type: rc.GetType()}
	out.Title, _ = rc.GetTitle()
	out.Description, _ = rc.GetDescription()
	if v, ok := rc.(*tg.BotInlineResult); ok {
		out.URL = v.URL
	}
	out.Digest = digestOf(rc, out)
	msg := rc.GetSendMessage()
	if m, ok := msg.(interface{ GetMessage() string }); ok {
		out.Text = m.GetMessage()
	}
	if m, ok := msg.(interface {
		GetEntities() ([]tg.MessageEntityClass, bool)
	}); ok {
		ents, _ := m.GetEntities()
		out.Links = linksOf(out.Text, ents)
	}
	if m, ok := msg.(interface {
		GetReplyMarkup() (tg.ReplyMarkupClass, bool)
	}); ok {
		markup, _ := m.GetReplyMarkup()
		out.Buttons = chatMessage(&tg.Message{ReplyMarkup: markup}).Buttons
	}
	return out
}

// digestOf stands for what a result would send: its words, buttons and links,
// and which photo or file it carries. References that Telegram renews between
// two queries are left out.
func digestOf(rc tg.BotInlineResultClass, shown engine.InlineResult) string {
	sum := sha256.New()
	enc := json.NewEncoder(sum)
	_ = enc.Encode(shown)
	_ = enc.Encode(rc.GetSendMessage())
	switch v := rc.(type) {
	case *tg.BotInlineResult:
		_ = enc.Encode([]any{v.URL, v.Thumb, v.Content})
	case *tg.BotInlineMediaResult:
		if p, ok := v.Photo.(*tg.Photo); ok {
			_ = enc.Encode(p.ID)
		}
		if d, ok := v.Document.(*tg.Document); ok {
			_ = enc.Encode(d.ID)
		}
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// InlineQuery implements engine.Inline with messages.getInlineBotResults.
func (e *Engine) InlineQuery(ctx context.Context, a engine.Account, chatID, bot, query, cursor string) (engine.InlinePage, error) {
	_, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return engine.InlinePage{}, err
	}
	_, res, err := e.offers(ctx, a, in, bot, query, cursor)
	if err != nil {
		return engine.InlinePage{}, err
	}
	page := engine.InlinePage{Next: res.NextOffset, Results: []engine.InlineResult{}}
	for _, rc := range res.Results {
		page.Results = append(page.Results, inlineResult(rc))
	}
	return page, nil
}

// SendInline implements engine.Inline with messages.sendInlineBotResult.
func (e *Engine) SendInline(ctx context.Context, a engine.Account, chatID string, id int64, bot, query, resultID, title, digest string, o engine.SendOptions) (int, error) {
	_, in, err := e.sendTarget(ctx, a, chatID)
	if err != nil {
		return 0, err
	}
	c, res, err := e.offers(ctx, a, in, bot, query, "")
	if err != nil {
		return 0, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	offered := slices.ContainsFunc(res.Results, func(rc tg.BotInlineResultClass) bool {
		r := inlineResult(rc)
		return r.ID == resultID && r.Title == title && (digest == "" || digest == r.Digest)
	})
	if !offered {
		return 0, fmt.Errorf("%w: %s no longer offers the result %q titled %q", engine.ErrNotSent, bot, resultID, title)
	}
	req := &tg.MessagesSendInlineBotResultRequest{Peer: in, RandomID: id, QueryID: res.QueryID, ID: resultID}
	schedule(req, o)
	out, err := c.API.MessagesSendInlineBotResult(ctx, req)
	if err != nil {
		return 0, sendErr(err)
	}
	return sent(out, id)
}
