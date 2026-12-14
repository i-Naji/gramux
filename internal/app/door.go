package app

import (
	"context"
	"fmt"
	"time"

	"github.com/i-Naji/gramux/internal/policy"
)

// How long new remote clients can be let in at a time, in minutes.
const (
	DefaultOAuthOpen = 10
	MaxOAuthOpen     = 60
)

// OAuthDoor lets new remote clients register and ask the owner for consent.
type OAuthDoor interface {
	Open(d time.Duration) (until time.Time)
	Shut()
}

// OAuthOpen says until when new remote clients are let in. Nil is not at all.
type OAuthOpen struct {
	Until *time.Time `json:"open_until"`
}

// OpenOAuth lets new remote clients in for some minutes, 0 being the default.
// It is a call for the owner of the accesses that are offered.
func (s *Service) OpenOAuth(ctx context.Context, g policy.Grant, minutes int) (OAuthOpen, error) {
	if err := s.atDoor(g); err != nil {
		return OAuthOpen{}, err
	}
	if minutes == 0 {
		minutes = DefaultOAuthOpen
	}
	if minutes < 1 || minutes > MaxOAuthOpen {
		return OAuthOpen{}, bad("minutes", "is 1 to %d", MaxOAuthOpen)
	}
	until := s.OAuthDoor.Open(time.Duration(minutes) * time.Minute).UTC().Truncate(time.Second)
	s.logInfo("new remote clients are let in", "until", until, "by", g.Name)
	return OAuthOpen{&until}, nil
}

// CloseOAuth ends what OpenOAuth began.
func (s *Service) CloseOAuth(ctx context.Context, g policy.Grant) (OAuthOpen, error) {
	if err := s.atDoor(g); err != nil {
		return OAuthOpen{}, err
	}
	s.OAuthDoor.Shut()
	s.logInfo("new remote clients are not let in any more", "by", g.Name)
	return OAuthOpen{}, nil
}

func (s *Service) atDoor(g policy.Grant) error {
	switch {
	case !g.Can(policy.ScopeAccounts):
		return policy.ErrForbidden
	case s.OAuthDoor == nil || s.OAuthTenant == nil:
		return fmt.Errorf("%w: the configuration has no oauth block", ErrUnsupported)
	case s.OAuthTenant() != g.Tenant:
		return policy.ErrForbidden
	}
	return nil
}
