package app

import (
	"context"
	"errors"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// ErrUnsupported means this instance cannot do what was asked.
var ErrUnsupported = errors.New("app: not supported by this instance")

// loginAccount checks that the caller may connect the account.
func (s *Service) loginAccount(g policy.Grant, account string) (engine.Account, error) {
	a := engine.Account{Tenant: g.Tenant, User: account}
	switch {
	case !g.Can(policy.ScopeAccounts) || !g.Account(account):
		return a, policy.ErrForbidden
	case !s.Accounts[a]:
		return a, ErrNotFound
	case s.Login == nil:
		return a, ErrUnsupported
	}
	return a, nil
}

// LoginStart begins connecting an account to Telegram and returns the link
// to show as a QR code.
func (s *Service) LoginStart(ctx context.Context, g policy.Grant, account string) (engine.LoginState, error) {
	a, err := s.loginAccount(g, account)
	if err != nil {
		return engine.LoginState{}, err
	}
	return s.Login.StartLogin(ctx, a)
}

// LoginRepair forgets a bot account's paired owner and offers a new pairing
// link. It is an owner's call, like every login call.
func (s *Service) LoginRepair(ctx context.Context, g policy.Grant, account string) (engine.LoginState, error) {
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
func (s *Service) LoginStatus(ctx context.Context, g policy.Grant, account string) (engine.LoginState, error) {
	a, err := s.loginAccount(g, account)
	if err != nil {
		return engine.LoginState{}, err
	}
	return s.Login.LoginStatus(ctx, a)
}

// LoginPassword answers two-step verification.
func (s *Service) LoginPassword(ctx context.Context, g policy.Grant, account, password string) (engine.LoginState, error) {
	a, err := s.loginAccount(g, account)
	if err != nil {
		return engine.LoginState{}, err
	}
	return s.Login.SubmitPassword(ctx, a, password)
}

// byPhone is the phone login of an account that the caller may connect.
func (s *Service) byPhone(g policy.Grant, account string) (engine.PhoneLogin, engine.Account, error) {
	a, err := s.loginAccount(g, account)
	if err != nil {
		return nil, a, err
	}
	p, ok := s.Login.(engine.PhoneLogin)
	if !ok {
		return nil, a, ErrUnsupported
	}
	return p, a, nil
}

// LoginPhone has Telegram send a login code for a phone number.
func (s *Service) LoginPhone(ctx context.Context, g policy.Grant, account, phone string) (engine.LoginState, error) {
	p, a, err := s.byPhone(g, account)
	if err != nil {
		return engine.LoginState{}, err
	}
	return p.SubmitPhone(ctx, a, phone)
}

// LoginCode answers that code.
func (s *Service) LoginCode(ctx context.Context, g policy.Grant, account, code string) (engine.LoginState, error) {
	p, a, err := s.byPhone(g, account)
	if err != nil {
		return engine.LoginState{}, err
	}
	return p.SubmitCode(ctx, a, code)
}

// LoginResend has the code sent again, in another way if there is one.
func (s *Service) LoginResend(ctx context.Context, g policy.Grant, account string) (engine.LoginState, error) {
	p, a, err := s.byPhone(g, account)
	if err != nil {
		return engine.LoginState{}, err
	}
	return p.ResendCode(ctx, a)
}

// Logout ends the account's authorization at Telegram, if Gramux made it.
func (s *Service) Logout(ctx context.Context, g policy.Grant, account string) (engine.LoginState, error) {
	a, err := s.loginAccount(g, account)
	if err != nil {
		return engine.LoginState{}, err
	}
	out, ok := s.Login.(engine.SignOuter)
	if !ok {
		return engine.LoginState{}, ErrUnsupported
	}
	if err := out.SignOut(ctx, a); err != nil {
		return engine.LoginState{}, err
	}
	return engine.LoginState{State: engine.LoginNone, Reason: "signed_out"}, nil
}

// OpenActions counts the writes of the caller's accounts whose outcome nobody
// knows, or that were sent in part. They are kept until the owner forgets them.
func (s *Service) OpenActions(ctx context.Context, g policy.Grant) (n int, err error) {
	if s.Actions == nil {
		return 0, nil
	}
	all, err := s.Actions.Opens(ctx)
	for _, o := range all {
		if o.Tenant == g.Tenant && g.Account(o.Account) {
			n++
		}
	}
	return n, err
}
