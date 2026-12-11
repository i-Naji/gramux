package app

import (
	"context"
	"math/rand/v2"
	"time"

	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/engine"
)

// spend counts a write against the account's and the caller's caps. The
// write is made only when it returns no error; release gives the place
// back when the write was not made after all.
func (s *Service) spend(ctx context.Context, g Grant, a engine.Account, class, target string, n int) (release func(), err error) {
	limits := s.AccountCaps[a]
	if s.Caps == nil || limits.None() && g.Caps.None() {
		return func() {}, nil
	}
	sp := caps.Spend{Tenant: a.Tenant, Account: a.User, Caller: g.Name, Class: class, Target: target, Count: n}
	sp.Known = target != "" && target == s.ownChat(ctx, a)
	return s.Caps.Reserve(ctx, sp, limits, g.Caps)
}

// ownChat is the account's own chat, or a bot's owner, when it is known.
func (s *Service) ownChat(ctx context.Context, a engine.Account) string {
	if v, ok := s.aliases.Load(aliasKey{a, Me}); ok && !s.Bots[a] {
		return v.(string)
	}
	if s.Bots[a] {
		if s.BotStore != nil {
			if owner, ok, err := s.BotStore.Owner(ctx, a); err == nil && ok {
				return owner
			}
		}
		return ""
	}
	if self, ok := s.Chats.(engine.Self); ok {
		if id, err := self.SelfChat(ctx, a); err == nil {
			return id
		}
	}
	return ""
}

// jitter waits the account's random pause before a message, if it has one.
func (s *Service) jitter(ctx context.Context, a engine.Account) error {
	most := s.Jitter[a]
	if most <= 0 {
		return nil
	}
	t := time.NewTimer(rand.N(most))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// UsageView is where the caller's caps and its account's stand.
type UsageView struct {
	Account string     `json:"account"`
	Caps    []caps.Use `json:"caps"`
	Note    string     `json:"note,omitempty"`
}

// Usage reports the caps that apply to the caller's writes on an account:
// the account's own, shared with every caller, and the caller's.
func (s *Service) Usage(ctx context.Context, g Grant, account string) (view UsageView, err error) {
	a := engine.Account{Tenant: g.Tenant, User: account}
	if !g.account(account) || !s.Accounts[a] {
		return UsageView{}, ErrForbidden
	}
	view = UsageView{Account: account, Caps: []caps.Use{}}
	if s.Caps == nil {
		view.Note = "this instance caps nothing"
		return view, nil
	}
	view.Caps, err = s.Caps.Report(ctx, a.Tenant, a.User, g.Name, s.AccountCaps[a], g.Caps)
	if err == nil && len(view.Caps) == 0 {
		view.Note = "nothing is capped for this account and access"
	}
	return view, err
}
