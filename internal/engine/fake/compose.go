package fake

import (
	"context"
	"fmt"

	"github.com/i-Naji/gramux/internal/engine"
)

// put records one send of a kind under its identifier, like SendTo.
func (e *Engine) put(a engine.Account, kind, chatID string, id int64, o engine.SendOptions) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.inList(a, kind, chatID); err != nil {
		return 0, err
	}
	ids, err := e.take(id, 1, kind+":"+chatID)
	if err != nil {
		return 0, err
	}
	e.LastOptions = o
	e.sent[ids[0]] = sentMessage{chat: chatID, text: kind}
	return ids[0], nil
}

// SendCard implements engine.Composer; every throw of dice is a five.
func (e *Engine) SendCard(_ context.Context, a engine.Account, chatID string, id int64, card engine.Card, o engine.SendOptions) (int, int, error) {
	msgID, err := e.put(a, "card", chatID, id, o)
	if err != nil {
		return 0, 0, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.LastCard = card
	if card.Dice != "" {
		return msgID, 5, nil
	}
	return msgID, 0, nil
}

// Scheduled implements engine.Composer: one message, due tomorrow.
func (e *Engine) Scheduled(_ context.Context, a engine.Account, chatID string) ([]engine.ChatMessage, error) {
	return []engine.ChatMessage{{ID: 3, Text: "good morning", Out: true, Date: e.f.Now.AddDate(0, 0, 1)}}, e.ask(a, "scheduled", chatID, "")
}

// SendScheduled implements engine.Composer.
func (e *Engine) SendScheduled(_ context.Context, a engine.Account, chatID string, ids []int) ([]int, error) {
	return []int{88}, e.ask(a, "scheduled now", chatID, "%v", ids)
}

// DropScheduled implements engine.Composer.
func (e *Engine) DropScheduled(_ context.Context, a engine.Account, chatID string, ids []int) error {
	return e.ask(a, "scheduled drop", chatID, "%v", ids)
}

// Drafts implements engine.Composer: one in the chat DraftIn names, or none
// when it is empty.
func (e *Engine) Drafts(_ context.Context, a engine.Account) ([]engine.Draft, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "drafts"); err != nil {
		return nil, err
	}
	if e.DraftIn == "" {
		return []engine.Draft{}, nil
	}
	return []engine.Draft{{Chat: e.DraftIn, Text: "half a thought", Date: e.f.Now}}, nil
}

// SaveDraft implements engine.Composer.
func (e *Engine) SaveDraft(_ context.Context, a engine.Account, chatID, text string, replyTo int) error {
	return e.ask(a, "draft", chatID, "%q %d", text, replyTo)
}

// ShowDoing implements engine.Composer; Doings lists what was shown.
func (e *Engine) ShowDoing(ctx context.Context, a engine.Account, chatID, what string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.inList(a, "doing", chatID); err != nil {
		return err
	}
	e.Doings = append(e.Doings, what)
	return nil
}

// UnpinAll implements engine.Composer.
func (e *Engine) UnpinAll(_ context.Context, a engine.Account, chatID string) error {
	return e.ask(a, "unpin all", chatID, "")
}

// ClosePoll implements engine.Polls.
func (e *Engine) ClosePoll(_ context.Context, a engine.Account, chatID string, msgID int) error {
	return e.ask(a, "close", chatID, "%d", msgID)
}

// Ballots implements engine.Polls.
func (e *Engine) Ballots(_ context.Context, a engine.Account, chatID string, msgID int, cursor string, limit int) (engine.BallotPage, error) {
	return engine.BallotPage{Count: 1, Ballots: []engine.Ballot{{ID: "user:501", Name: "Alice", Options: []int{1}}}},
		e.ask(a, "voters", chatID, "%d %q %d", msgID, cursor, limit)
}

// InlineQuery implements engine.Inline.
func (e *Engine) InlineQuery(_ context.Context, a engine.Account, chatID, bot, query, cursor string) (engine.InlinePage, error) {
	return engine.InlinePage{Results: []engine.InlineResult{{ID: "a1", Type: "article", Title: "Cat", Text: e.offer(), Digest: e.offer()}}},
		e.ask(a, "inline", chatID, "%s %q %q", bot, query, cursor)
}

// offer is what the bot's only result sends.
func (e *Engine) offer() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.Offer == "" {
		return "meow"
	}
	return e.Offer
}

// SendInline implements engine.Inline.
func (e *Engine) SendInline(_ context.Context, a engine.Account, chatID string, id int64, bot, query, resultID, title, digest string, o engine.SendOptions) (int, error) {
	if resultID != "a1" || title != "Cat" || digest != "" && digest != e.offer() {
		return 0, fmt.Errorf("%w: no such result", engine.ErrNotSent)
	}
	return e.put(a, "inline", chatID, id, o)
}

// LinkPreview implements engine.Language.
func (e *Engine) LinkPreview(_ context.Context, a engine.Account, url string) (engine.LinkPreview, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return engine.LinkPreview{URL: url, Site: "Example", Title: "A title"}, e.gate(a, "preview")
}

// Translate implements engine.Language.
func (e *Engine) Translate(_ context.Context, a engine.Account, chatID string, msgIDs []int, to string) ([]string, error) {
	var out []string
	for _, id := range msgIDs {
		out = append(out, fmt.Sprintf("%s of %d", to, id))
	}
	return out, e.ask(a, "translate", chatID, "%v %s", msgIDs, to)
}

// SendTables implements engine.Composer.
func (e *Engine) SendTables(_ context.Context, a engine.Account, chatID string, id int64, tables []engine.Table, o engine.SendOptions) (int, error) {
	msgID, err := e.put(a, "table", chatID, id, o)
	if err == nil {
		e.mu.Lock()
		e.LastTables = tables
		e.mu.Unlock()
	}
	return msgID, err
}
