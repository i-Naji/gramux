package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Change kinds.
const (
	ChangeNew    = "new"
	ChangeEdit   = "edit"
	ChangeDelete = "delete"
	// ChangeGap says changes were lost: in Chat, or anywhere when Chat is
	// empty. What is there now has to be read again.
	ChangeGap = "gap"
)

// Change is one thing that happened in an account's chats.
type Change struct {
	Seq       int64        `json:"-"`
	Kind      string       `json:"kind"`
	Chat      string       `json:"chat,omitempty"`
	ChatTitle string       `json:"chat_title,omitempty"`
	Message   *ChatMessage `json:"message,omitempty"`
	IDs       []int        `json:"ids,omitempty"`
	Reason    string       `json:"reason,omitempty"`
	At        time.Time    `json:"at"`
}

// ChangePage is what came after a cursor.
type ChangePage struct {
	Changes []Change
	// Cursor is where the next call starts.
	Cursor string
	// Reset, when set, says the cursor no longer joins up with the log (the
	// service restarted, or more changed than the log keeps), so nothing
	// before Cursor can be told: read again what matters.
	Reset string
	// More says the page was cut at its limit.
	More bool
}

// ChangeFeed serves the changes an account's update stream brought.
type ChangeFeed interface {
	// Changes returns the changes after cursor in the chats keep accepts,
	// waiting up to wait for one. An empty cursor starts from now. keep is
	// asked with "" for a deletion whose chat is not known.
	Changes(ctx context.Context, a Account, cursor string, keep func(chatID string) bool, wait time.Duration, limit int) (ChangePage, error)
}

// ChangeLog keeps an account's latest changes in memory.
type ChangeLog struct {
	mu     sync.Mutex
	epoch  string
	seq    int64
	size   int
	ring   []Change // oldest first, at most size
	wake   chan struct{}
	chatOf map[int]string // message id to chat, for deletions that name no chat
}

// DefaultChangeLogSize is how many changes an account's log keeps.
const DefaultChangeLogSize = 5000

// NewChangeLog makes a log that keeps the latest size changes. Every log
// has its own epoch, so cursors of another log, or of an earlier run, are
// told apart.
func NewChangeLog(size int) *ChangeLog {
	if size <= 0 {
		size = DefaultChangeLogSize
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	return &ChangeLog{epoch: hex.EncodeToString(b[:]), size: size, wake: make(chan struct{}), chatOf: map[int]string{}}
}

// Add appends changes. A deletion without a chat takes the chat of a
// message with its id that the log has seen: in a user account, ids of
// private and basic group messages are unique.
func (l *ChangeLog) Add(cs ...Change) {
	if len(cs) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range cs {
		if c.At.IsZero() {
			c.At = time.Now().UTC()
		}
		switch {
		case c.Message != nil && c.Chat != "" && !strings.HasPrefix(c.Chat, "channel:"):
			l.chatOf[c.Message.ID] = c.Chat
		case c.Kind == ChangeDelete && c.Chat == "":
			c = l.place(c)
		}
		l.seq++
		c.Seq = l.seq
		l.ring = append(l.ring, c)
	}
	if over := len(l.ring) - l.size; over > 0 {
		for _, c := range l.ring[:over] {
			if c.Message != nil && l.chatOf[c.Message.ID] == c.Chat {
				delete(l.chatOf, c.Message.ID)
			}
		}
		l.ring = append([]Change(nil), l.ring[over:]...)
	}
	close(l.wake)
	l.wake = make(chan struct{})
}

// place gives a deletion the chat its messages were seen in, when they were
// all seen in one.
func (l *ChangeLog) place(c Change) Change {
	chat := ""
	for _, id := range c.IDs {
		seen, ok := l.chatOf[id]
		if !ok || chat != "" && seen != chat {
			return c
		}
		chat = seen
	}
	c.Chat = chat
	return c
}

// Page returns the changes after cursor in the chats keep accepts.
func (l *ChangeLog) Page(cursor string, keep func(string) bool, limit int) (ChangePage, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.page(cursor, keep, limit)
}

func (l *ChangeLog) now() string { return l.epoch + "-" + strconv.FormatInt(l.seq, 10) }

func (l *ChangeLog) page(cursor string, keep func(string) bool, limit int) (ChangePage, error) {
	out := ChangePage{Changes: []Change{}, Cursor: l.now()}
	if cursor == "" {
		return out, nil
	}
	epoch, n, ok := strings.Cut(cursor, "-")
	after, err := strconv.ParseInt(n, 10, 64)
	switch {
	case !ok || err != nil || after < 0:
		return ChangePage{}, fmt.Errorf("%w: cursor %q is not one this service gave", ErrRejected, cursor)
	case epoch != l.epoch || after > l.seq:
		out.Reset = "restarted"
		return out, nil
	}
	oldest := l.seq - int64(len(l.ring)) + 1
	if after < oldest-1 {
		out.Reset = "overrun"
		return out, nil
	}
	for _, c := range l.ring[after-oldest+1:] {
		if limit > 0 && len(out.Changes) == limit {
			out.More = true
			break
		}
		after = c.Seq
		if c.Kind == ChangeGap && c.Chat == "" || keep(c.Chat) {
			out.Changes = append(out.Changes, c)
		}
	}
	out.Cursor = l.epoch + "-" + strconv.FormatInt(after, 10)
	return out, nil
}

// look is page under the lock, with the channel that closes at the next
// change. The lock is given back also when keep panics.
func (l *ChangeLog) look(cursor string, keep func(string) bool, limit int) (ChangePage, <-chan struct{}, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	page, err := l.page(cursor, keep, limit)
	return page, l.wake, err
}

// Wait returns the changes after cursor as soon as there is one the chats
// keep accepts, or none when wait has passed.
func (l *ChangeLog) Wait(ctx context.Context, cursor string, keep func(string) bool, wait time.Duration, limit int) (ChangePage, error) {
	end := time.NewTimer(wait)
	defer end.Stop()
	for {
		page, wake, err := l.look(cursor, keep, limit)
		if err != nil || len(page.Changes) > 0 || page.Reset != "" || cursor == "" {
			return page, err
		}
		cursor = page.Cursor
		select {
		case <-ctx.Done():
			return page, WaitOver(ctx)
		case <-end.C:
			return page, nil
		case <-wake:
		}
	}
}
