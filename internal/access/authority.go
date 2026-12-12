package access

import (
	"context"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/oauth"
)

// Authority answers for both kinds of token: those in the configuration, and
// those OAuth issued, which stand for an access of the configuration.
type Authority struct {
	Config *config.Config
	OAuth  *oauth.Server // nil when remote clients cannot connect
}

var _ app.Authority = (*Authority)(nil)

// Authenticate implements app.Authority.
func (a *Authority) Authenticate(token string) (app.Principal, error) {
	if !strings.HasPrefix(token, oauth.Prefix) {
		return a.Config.Authenticate(token)
	}
	if a.OAuth == nil {
		return app.Principal{}, app.ErrUnknownToken
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return a.OAuth.Authenticate(ctx, token)
}

// Current implements app.Authority.
func (a *Authority) Current(ctx context.Context, tenant, credential string) (app.Grant, error) {
	if !strings.HasPrefix(credential, oauth.Credential) {
		return a.Config.Current(ctx, tenant, credential)
	}
	if a.OAuth == nil {
		return app.Grant{}, app.ErrUnknownToken
	}
	return a.OAuth.Current(ctx, tenant, credential)
}

// ResourceMetadata is where a remote client learns how to connect, or "".
func (a *Authority) ResourceMetadata() string {
	if a.OAuth == nil {
		return ""
	}
	return a.OAuth.ResourceMetadata()
}
