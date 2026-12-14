package app

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// spend counts a write against the account's and the caller's caps. The
// write is made only when it returns no error; release gives the place
// back when the write was not made after all. action is its id in the journal,
// or "": one that is counted already is not counted again.
func (s *Service) spend(ctx context.Context, g policy.Grant, a engine.Account, class, target string, n int, action string) (release func(), err error) {
	limits := s.AccountCaps[a]
	if s.Caps == nil || limits.None() && g.Caps.None() {
		return func() {}, nil
	}
	sp := s.spent(ctx, g, a, class, target)
	sp.Count, sp.Action = n, action
	return s.Caps.Reserve(ctx, sp, limits, g.Caps)
}

func (s *Service) spent(ctx context.Context, g policy.Grant, a engine.Account, class, target string) caps.Spend {
	return caps.Spend{Tenant: a.Tenant, Account: a.User, Caller: g.Name, Class: class, Target: target,
		Known: target != "" && target == s.ownChat(ctx, a)}
}

// arrived records that something reached the target of a call, who is no new
// recipient from now on.
func (s *Service) arrived(ctx context.Context, c *call) error {
	if s.Caps == nil || s.AccountCaps[c.a].None() && c.g.Caps.None() {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	return s.Caps.Arrived(ctx, s.spent(ctx, c.g, c.a, caps.Message, c.target))
}

// ownChat is the account's own chat, or a bot's owner, when it is known.
func (s *Service) ownChat(ctx context.Context, a engine.Account) string {
	if v, ok := s.aliases.Load(aliasKey{a, policy.Me}); ok && !s.Bots[a] {
		return v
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
	ctx, done := s.Work.Calm(ctx)
	defer done()
	t := time.NewTimer(rand.N(most))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", engine.ErrNotSent, context.Cause(ctx))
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
func (s *Service) Usage(ctx context.Context, g policy.Grant, account string) (view UsageView, err error) {
	a := engine.Account{Tenant: g.Tenant, User: account}
	if !g.Account(account) || !s.Accounts[a] {
		return UsageView{}, policy.ErrForbidden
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
