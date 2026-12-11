// Package caps counts writes against the owner's caps: messages per hour
// and per day, new people messaged per day, and deletions per day, for an
// account and for an access.
//
// A write reserves its place before it is made and gives it back when it
// was not made, so writes made at the same moment cannot pass a cap
// together.
package caps

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// Classes of write.
const (
	Message = "message"
	Delete  = "delete"
)

// Limits are caps; zero is no cap.
type Limits struct {
	PerHour   int `json:"messages_per_hour,omitempty"`
	PerDay    int `json:"messages_per_day,omitempty"`
	NewPerDay int `json:"new_recipients_per_day,omitempty"`
	Deletes   int `json:"deletes_per_day,omitempty"`
}

// None reports whether nothing is capped.
func (l Limits) None() bool { return l == Limits{} }

// Spend is one write to count.
type Spend struct {
	Tenant, Account, Caller string
	Class                   string
	// Target is the chat written to; a message to a person ("user:...")
	// not messaged in the last Memory is to a new recipient.
	Target string
	// Count is how many writes it is, 1 when zero.
	Count int
	// Known says the target is never a new recipient: the account's own
	// chat, or a bot's owner.
	Known bool
}

// Exceeded is a cap that a write would pass.
type Exceeded struct {
	Cap     string    // such as "messages_per_hour"
	Limit   int       //
	Of      string    // "account qr" or "access claude"
	ResetAt time.Time // when a place frees up
}

func (e *Exceeded) Error() string {
	return fmt.Sprintf("the %s cap of %d for %s is reached; a place frees up at %s",
		e.Cap, e.Limit, e.Of, e.ResetAt.UTC().Format(time.RFC3339))
}

// Memory is how long a person messaged stays known, and what is kept.
const Memory = 30 * 24 * time.Hour

// Store keeps the counted writes.
type Store struct {
	db  *sqlite.DB
	now func() time.Time
	mu  sync.Mutex
}

// New wraps an open database whose schema is applied.
func New(db *sqlite.DB, now func() time.Time) *Store { return &Store{db: db, now: now} }

// window is one cap to check.
type window struct {
	name  string
	limit int
	span  time.Duration
	of    string
	where string // condition on cap_use
	args  []any
}

func (s *Store) windows(sp Spend, account, access Limits, fresh bool) []window {
	acc := []any{sp.Tenant, sp.Account}
	who := []any{sp.Tenant, sp.Caller}
	byAccount := "tenant = ? AND account = ?"
	byCaller := "tenant = ? AND caller = ?"
	var out []window
	add := func(l Limits, of, where string, args []any) {
		switch sp.Class {
		case Message:
			out = append(out,
				window{"messages_per_hour", l.PerHour, time.Hour, of, where + " AND class = 'message'", args},
				window{"messages_per_day", l.PerDay, 24 * time.Hour, of, where + " AND class = 'message'", args})
			if fresh {
				out = append(out, window{"new_recipients_per_day", l.NewPerDay, 24 * time.Hour, of, where + " AND class = 'message' AND fresh = 1", args})
			}
		case Delete:
			out = append(out, window{"deletes_per_day", l.Deletes, 24 * time.Hour, of, where + " AND class = 'delete'", args})
		}
	}
	add(account, "account "+sp.Account, byAccount, acc)
	add(access, "access "+sp.Caller, byCaller, who)
	return out
}

// Reserve counts a write unless it would pass a cap, which it returns as
// *Exceeded. release gives the place back when the write was not made.
func (s *Store) Reserve(ctx context.Context, sp Spend, account, access Limits) (release func(), err error) {
	if sp.Count <= 0 {
		sp.Count = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	fresh := false
	if sp.Class == Message && !sp.Known && strings.HasPrefix(sp.Target, "user:") {
		var known int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cap_use WHERE tenant = ? AND account = ? AND class = 'message' AND target = ? AND at > ?`,
			sp.Tenant, sp.Account, sp.Target, now.Add(-Memory).Unix()).Scan(&known); err != nil {
			return nil, err
		}
		fresh = known == 0
	}
	for _, w := range s.windows(sp, account, access, fresh) {
		if w.limit <= 0 {
			continue
		}
		since := now.Add(-w.span).Unix()
		var used int
		var oldest int64
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(n), 0), COALESCE(MIN(at), 0) FROM cap_use WHERE `+w.where+` AND at > ?`,
			append(append([]any{}, w.args...), since)...).Scan(&used, &oldest); err != nil {
			return nil, err
		}
		if used+sp.Count > w.limit {
			reset := time.Unix(oldest, 0).Add(w.span)
			if !reset.After(now) {
				reset = now.Add(time.Second)
			}
			return nil, &Exceeded{Cap: w.name, Limit: w.limit, Of: w.of, ResetAt: reset}
		}
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO cap_use (at, tenant, account, caller, class, target, fresh, n) VALUES (?,?,?,?,?,?,?,?)`,
		now.Unix(), sp.Tenant, sp.Account, sp.Caller, sp.Class, sp.Target, fresh, sp.Count)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	_, _ = s.db.ExecContext(ctx, `DELETE FROM cap_use WHERE at < ?`, now.Add(-Memory).Unix())
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = s.db.ExecContext(ctx, `DELETE FROM cap_use WHERE id = ?`, id)
	}, nil
}

// Use is where one cap stands.
type Use struct {
	Cap     string `json:"cap"`
	Of      string `json:"of"`
	Used    int    `json:"used"`
	Limit   int    `json:"limit"`
	Left    int    `json:"left"`
	ResetAt string `json:"frees_up_at,omitempty"` // when the oldest counted write leaves the window
}

// Report says where every cap that applies stands.
func (s *Store) Report(ctx context.Context, tenant, account, caller string, accountCaps, accessCaps Limits) ([]Use, error) {
	now := s.now()
	out := []Use{}
	for _, class := range []string{Message, Delete} {
		for _, w := range s.windows(Spend{Tenant: tenant, Account: account, Caller: caller, Class: class}, accountCaps, accessCaps, true) {
			if w.limit <= 0 {
				continue
			}
			var used int
			var oldest int64
			if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(n), 0), COALESCE(MIN(at), 0) FROM cap_use WHERE `+w.where+` AND at > ?`,
				append(append([]any{}, w.args...), now.Add(-w.span).Unix())...).Scan(&used, &oldest); err != nil {
				return nil, err
			}
			u := Use{Cap: w.name, Of: w.of, Used: used, Limit: w.limit, Left: max(0, w.limit-used)}
			if used > 0 {
				u.ResetAt = time.Unix(oldest, 0).Add(w.span).UTC().Format(time.RFC3339)
			}
			out = append(out, u)
		}
	}
	return out, nil
}
