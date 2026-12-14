package access

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/oauth"
	"github.com/i-Naji/gramux/internal/policy"
)

// Grants answers for both kinds of token: those in the configuration, and
// those OAuth issued, which stand for an access of the configuration. What it
// answers from can be replaced while requests are served: each question is
// answered from one table, the old one or the new one.
type Grants struct {
	p     atomic.Pointer[table]
	OAuth *oauth.Server // nil when remote clients cannot connect; set before serving
}

// table is a configuration whose accesses count. It is never changed.
type table struct{ cfg *config.Config }

var _ policy.Authority = (*Grants)(nil)

// NewGrants answers from the accesses of cfg.
func NewGrants(cfg *config.Config) *Grants {
	a := &Grants{}
	a.p.Store(&table{cfg})
	return a
}

// Replace puts the accesses of a checked configuration in the place of those
// that count now. Its other settings change nothing.
func (a *Grants) Replace(next *config.Config) error {
	if next == nil || !next.Checked() {
		return errors.New("a configuration that was not checked replaces nothing")
	}
	a.p.Store(&table{a.cfg().WithAccesses(next)})
	return nil
}

func (a *Grants) cfg() *config.Config { return a.p.Load().cfg }

// Config is the configuration that counts now: the one the service started
// with, with the accesses of the last Replace.
func (a *Grants) Config() *config.Config { return a.cfg() }

// Offered are the accesses that a remote client may be given.
func (a *Grants) Offered() []policy.Principal { return a.cfg().OAuthAccesses() }

// OfferedIn is the tenant of the accesses that are offered, or "" if none are.
func (a *Grants) OfferedIn() string {
	if offers := a.Offered(); len(offers) > 0 {
		return offers[0].Tenant
	}
	return ""
}

// All are the grants of all accesses.
func (a *Grants) All() []policy.Grant { return a.cfg().Grants() }

// Elicits reports whether the client of a caller may ask the person to approve.
func (a *Grants) Elicits(p policy.Principal) bool { return a.cfg().Elicits(p) }

// Authenticate implements policy.Authority.
func (a *Grants) Authenticate(token string) (policy.Principal, error) {
	if !strings.HasPrefix(token, oauth.Prefix) {
		return a.cfg().Authenticate(token)
	}
	if a.OAuth == nil {
		return policy.Principal{}, policy.ErrUnknownToken
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return a.OAuth.Authenticate(ctx, token)
}

// Current implements policy.Authority.
func (a *Grants) Current(ctx context.Context, tenant, credential string) (policy.Grant, error) {
	if !strings.HasPrefix(credential, oauth.Credential) {
		return a.cfg().Current(ctx, tenant, credential)
	}
	if a.OAuth == nil {
		return policy.Grant{}, policy.ErrUnknownToken
	}
	return a.OAuth.Current(ctx, tenant, credential)
}

// ResourceMetadata is where a remote client learns how to connect, or "".
func (a *Grants) ResourceMetadata() string {
	if a.OAuth == nil {
		return ""
	}
	return a.OAuth.ResourceMetadata()
}
