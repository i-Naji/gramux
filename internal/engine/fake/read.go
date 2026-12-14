package fake

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// ChatHistory implements engine.ChatReader: Alice's chat has six messages,
// the others none.
func (e *Engine) ChatHistory(_ context.Context, a engine.Account, chatID string, q engine.HistoryQuery) (page engine.HistoryPage, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.reading++; e.reading > e.MaxReads {
		e.MaxReads = e.reading
	}
	e.mu.Unlock()
	time.Sleep(e.SlowHistory)
	e.mu.Lock()
	e.reading--
	if e.failRead != nil {
		if e.readsLeft--; e.readsLeft < 0 {
			err := e.failRead
			e.failRead = nil
			return page, err
		}
	}
	if err := e.gate(a, "history"); err != nil {
		return page, err
	}
	e.Calls["chat_history"]++
	e.LastHistory = q
	known := false
	for _, c := range e.chatList() {
		known = known || c.ID == chatID
	}
	if !known {
		return page, fmt.Errorf("%w: %s is not in the chat list", engine.ErrNotFound, chatID)
	}
	ms, ok := e.ChatMessages[chatID]
	if !ok && chatID == "user:501" {
		ms = e.alice()
	}
	var ids []int
	take := func(m engine.ChatMessage) bool {
		return (q.BeforeID == 0 || m.ID < q.BeforeID) && m.ID > q.AfterID && (q.BeforeDate.IsZero() || q.BeforeID > 0 || m.Date.Before(q.BeforeDate))
	}
	for _, m := range ms {
		if take(m) {
			ids = append(ids, m.ID)
		}
	}
	slices.Sort(ids)
	if q.Limit > 0 && len(ids) > q.Limit {
		if q.AfterID > 0 && q.BeforeID == 0 {
			ids = ids[:q.Limit]
		} else {
			ids = ids[len(ids)-q.Limit:]
		}
	}
	page.Messages = []engine.ChatMessage{}
	for _, m := range ms {
		if slices.Contains(ids, m.ID) && m.Media != Hidden {
			page.Messages = append(page.Messages, m)
		}
	}
	return page, page.Turn(q, ids)
}

// Hidden marks a message of ChatMessages that Telegram has and that cannot be
// shown.
const Hidden = "hidden"

// alice is the chat with Alice: six messages, oldest first.
func (e *Engine) alice() []engine.ChatMessage {
	if e.long != nil {
		return e.long
	}
	var out []engine.ChatMessage
	for i := range 6 {
		m := engine.ChatMessage{ID: 7 + i, Date: e.f.Now.Add(time.Duration(i-6) * time.Minute), Text: "message " + strconv.Itoa(i), From: "Alice", FromID: "user:501", FromUsername: "alice"}
		if i == 2 {
			m.Media, m.Text = "photo", ""
		}
		if i == 5 {
			m.Out, m.From, m.FromID, m.FromUsername = true, "", "", ""
		}
		out = append(out, m)
	}
	return out
}

// SearchChat implements engine.ChatSearcher over Alice's chat.
func (e *Engine) SearchChat(_ context.Context, a engine.Account, chatID string, q engine.SearchQuery) ([]engine.ChatMessage, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "search"); err != nil {
		return nil, err
	}
	e.Calls["chat_search"]++
	e.LastSearch = q
	if !e.listed(chatID) {
		return nil, fmt.Errorf("%w: %s is not in the chat list", engine.ErrNotFound, chatID)
	}
	out := []engine.ChatMessage{}
	if chatID != "user:501" {
		return out, nil
	}
	ms := e.alice()
	for i := len(ms) - 1; i >= 0; i-- {
		m := ms[i]
		if (q.BeforeID == 0 || m.ID < q.BeforeID) && strings.Contains(m.Text, q.Text) && (q.Limit == 0 || len(out) < q.Limit) && within(m.Date, q.Since, q.Until) {
			out = append(out, m)
		}
	}
	return out, nil
}

// SearchAll implements engine.ChatSearcher: Alice's chat, two messages from
// Bob and one in the family group, in one page.
func (e *Engine) SearchAll(_ context.Context, a engine.Account, q engine.GlobalQuery) (engine.GlobalPage, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "search"); err != nil {
		return engine.GlobalPage{}, err
	}
	e.Calls["search_all"]++
	e.LastGlobal = q
	if q.Cursor != "" {
		return engine.GlobalPage{}, engine.ErrUnknownCursor
	}
	var all []engine.FoundMessage
	for _, m := range e.alice() {
		all = append(all, engine.FoundMessage{Chat: "user:501", ChatTitle: "Alice", ChatMessage: m})
	}
	for i, text := range []string{"a message for Bob", "another message for Bob"} {
		all = append(all, engine.FoundMessage{Chat: "user:502", ChatTitle: "Bob", ChatMessage: engine.ChatMessage{ID: 20 + i, Date: e.f.Now, Text: text, From: "Bob"}})
	}
	all = append(all, engine.FoundMessage{Chat: "chat:601", ChatTitle: "Family", ChatMessage: engine.ChatMessage{ID: 40, Date: e.f.Now, Text: "a message to the family", From: "Bob"}})
	page := engine.GlobalPage{Messages: []engine.FoundMessage{}}
	for i := len(all) - 1; i >= 0; i-- {
		f := all[i]
		kind := map[byte]string{'u': "user", 'c': "group"}[f.Chat[0]]
		if strings.Contains(f.Text, q.Text) && (q.Kind == "" || q.Kind == kind) && within(f.Date, q.Since, q.Until) {
			page.Messages = append(page.Messages, f)
		}
	}
	return page, nil
}

// WaitMessages implements engine.ChatWaiter without waiting: it returns
// Alice's messages after afterID, and none for any other chat or for
// afterID 0, which waits from her newest message.
func (e *Engine) WaitMessages(_ context.Context, a engine.Account, chatID string, afterID int, wait time.Duration) ([]engine.ChatMessage, int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "wait"); err != nil {
		return nil, 0, err
	}
	e.LastWait = wait
	if !e.listed(chatID) {
		return nil, 0, fmt.Errorf("%w: %s is not in the chat list", engine.ErrNotFound, chatID)
	}
	out := []engine.ChatMessage{}
	newest := afterID
	for _, m := range e.alice() {
		if chatID != "user:501" {
			break
		}
		if afterID == 0 {
			newest = m.ID
			continue
		}
		if m.ID > afterID {
			out = append(out, m)
			newest = m.ID
		}
	}
	return out, newest, nil
}

// Pinned implements engine.ChatExtras over Alice's chat.
func (e *Engine) Pinned(_ context.Context, a engine.Account, chatID string) ([]engine.ChatMessage, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.inList(a, "pinned", chatID); err != nil {
		return nil, err
	}
	out := []engine.ChatMessage{}
	for _, id := range e.pins[chatID] {
		for _, m := range e.alice() {
			if m.ID == id && chatID == "user:501" {
				out = append(out, m)
			}
		}
	}
	return out, nil
}

// Around implements engine.ChatExtras over Alice's chat.
func (e *Engine) Around(_ context.Context, a engine.Account, chatID string, msgID, n int) ([]engine.ChatMessage, string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.inList(a, "around", chatID); err != nil {
		return nil, "", err
	}
	e.LastAround = n
	out := []engine.ChatMessage{}
	for _, m := range e.alice() {
		if chatID == "user:501" && m.ID >= msgID-n && m.ID <= msgID+n {
			out = append(out, m)
		}
	}
	return out, "", nil
}

// WaitAny implements engine.ChatExtras without waiting: one message from
// Alice and one from Bob have just arrived. Like a careless engine it
// returns both whatever keep says, so the caller's own check is what holds.
func (e *Engine) WaitAny(_ context.Context, a engine.Account, _ func(string) bool, wait time.Duration) ([]engine.FoundMessage, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "wait_any"); err != nil {
		return nil, err
	}
	e.LastWait = wait
	return []engine.FoundMessage{
		{Chat: "user:501", ChatTitle: "Alice", ChatMessage: engine.ChatMessage{ID: 13, Date: e.f.Now, Text: "are you there?", From: "Alice"}},
		{Chat: "user:502", ChatTitle: "Bob", ChatMessage: engine.ChatMessage{ID: 21, Date: e.f.Now, Text: "lunch?", From: "Bob"}},
	}, nil
}

// Transcribe implements engine.ChatExtras: Alice's message 8 is a voice
// note; Telegram is at work on it the first time it is asked.
func (e *Engine) Transcribe(_ context.Context, a engine.Account, chatID string, msgID int) (string, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.inList(a, "transcribe", chatID); err != nil {
		return "", false, err
	}
	e.Calls["transcribe"]++
	if chatID != "user:501" || msgID != 8 {
		return "", false, &engine.Refusal{Kind: engine.ErrRejected, Reason: "MSG_VOICE_MISSING"}
	}
	if e.transcribing == nil {
		e.transcribing = map[int]bool{}
	}
	if !e.transcribing[msgID] {
		e.transcribing[msgID] = true
		return "", true, nil
	}
	return "hello from a voice note", false, nil
}

// within reports whether t is in [since, until), either bound optional.
func within(t, since, until time.Time) bool {
	return (since.IsZero() || !t.Before(since)) && (until.IsZero() || t.Before(until))
}

// Changes implements engine.ChangeFeed from Log.
func (e *Engine) Changes(ctx context.Context, a engine.Account, cursor string, keep func(string) bool, wait time.Duration, limit int) (engine.ChangePage, error) {
	e.mu.Lock()
	err := e.gate(a, "changes")
	e.LastWait = wait
	e.mu.Unlock()
	if err != nil {
		return engine.ChangePage{}, err
	}
	return e.Log.Wait(ctx, cursor, keep, wait, limit)
}

// Folders implements engine.Folders from FolderList.
func (e *Engine) Folders(_ context.Context, a engine.Account) ([]engine.Folder, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "folders"); err != nil {
		return nil, err
	}
	return append([]engine.Folder(nil), e.FolderList...), nil
}

// Admin implements engine.Admin: it records the operation and answers
// what Telegram would, in outline.
func (e *Engine) Admin(_ context.Context, a engine.Account, op engine.AdminOp) (engine.AdminResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "admin"); err != nil {
		return engine.AdminResult{}, err
	}
	e.LastAdmin = op
	e.Calls["admin:"+op.Op]++
	switch op.Op {
	case "members", "blocked", "invites", "join_requests", "admin_log", "sessions", "folders":
		return engine.AdminResult{Done: "listed", Chat: op.Chat, Items: []engine.AdminItem{{ID: "user:501", Name: "Alice"}}}, nil
	case "invite_create":
		return engine.AdminResult{Done: "created", Chat: op.Chat, Link: "https://t.me/+fake"}, nil
	case "group_create":
		return engine.AdminResult{Done: "created", Chat: "channel:900"}, nil
	}
	return engine.AdminResult{Done: op.Op, Chat: op.Chat}, nil
}

// Copy implements engine.Copier like Forward.
func (e *Engine) Copy(ctx context.Context, a engine.Account, fromChat string, ids []int, toChat string, firstID int64) ([]int, error) {
	e.mu.Lock()
	e.Calls["copy"]++
	e.mu.Unlock()
	return e.Forward(ctx, a, fromChat, ids, toChat, firstID)
}
