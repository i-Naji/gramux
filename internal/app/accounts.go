package app

import (
	"context"
	"errors"

	"github.com/i-Naji/gramux/internal/engine"
)

// ErrUnsupported means this instance cannot do what was asked.
var ErrUnsupported = errors.New("app: not supported by this instance")

type grantKey struct{}

// WithGrant binds a request to the grant its credential belongs to.
func WithGrant(ctx context.Context, g Grant) context.Context {
	return context.WithValue(ctx, grantKey{}, g)
}

// GrantFrom returns the grant of the request.
func GrantFrom(ctx context.Context) (Grant, bool) {
	g, ok := ctx.Value(grantKey{}).(Grant)
	return g, ok
}

// loginAccount checks that the caller may connect the account.
func (s *Service) loginAccount(g Grant, account string) (engine.Account, error) {
	a := engine.Account{Tenant: g.Tenant, User: account}
	switch {
	case !g.Can(ScopeAccounts) || !g.account(account):
		return a, ErrForbidden
	case !s.Accounts[a]:
		return a, ErrNotFound
	case s.Login == nil:
		return a, ErrUnsupported
	}
	return a, nil
}

// LoginStart begins connecting an account to Telegram and returns the link
// to show as a QR code.
func (s *Service) LoginStart(ctx context.Context, g Grant, account string) (engine.LoginState, error) {
	a, err := s.loginAccount(g, account)
	if err != nil {
		return engine.LoginState{}, err
	}
	return s.Login.StartLogin(ctx, a)
}

// LoginRepair forgets a bot account's paired owner and offers a new pairing
// link. It is an owner's call, like every login call.
func (s *Service) LoginRepair(ctx context.Context, g Grant, account string) (engine.LoginState, error) {
	a, err := s.loginAccount(g, account)
	if err != nil {
		return engine.LoginState{}, err
	}
	u, ok := s.Login.(engine.Unpairer)
	if !ok {
		return engine.LoginState{}, ErrUnsupported
	}
	if err := u.Unpair(ctx, a); err != nil {
		return engine.LoginState{}, err
	}
	return s.Login.StartLogin(ctx, a)
}

// LoginStatus reports where an account's login stands.
func (s *Service) LoginStatus(ctx context.Context, g Grant, account string) (engine.LoginState, error) {
	a, err := s.loginAccount(g, account)
	if err != nil {
		return engine.LoginState{}, err
	}
	return s.Login.LoginStatus(ctx, a)
}

// LoginPassword answers two-step verification.
func (s *Service) LoginPassword(ctx context.Context, g Grant, account, password string) (engine.LoginState, error) {
	a, err := s.loginAccount(g, account)
	if err != nil {
		return engine.LoginState{}, err
	}
	return s.Login.SubmitPassword(ctx, a, password)
}
