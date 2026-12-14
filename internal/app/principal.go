package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// errUnchecked means that nobody could say whether an access still stands.
// That is no reason to think that it ended, and none to act for it.
var errUnchecked = fmt.Errorf("%w: whether the access still stands could not be checked", engine.ErrNotSent)

// stands checks, just before acting for an access that asked earlier, that
// its credential is still good and still allows the same. A request without
// a credential is from before they were kept, and belongs to nobody. The
// error is ErrAccessEnded only when the access did end; any other says that it
// is not known.
func stands(ctx context.Context, auth policy.Authority, tenant, credential, digest string) error {
	_, err := standing(ctx, auth, tenant, credential, digest)
	return err
}

// standing is stands that also returns what the access allows now.
func standing(ctx context.Context, auth policy.Authority, tenant, credential, digest string) (policy.Grant, error) {
	if auth == nil || credential == "" {
		return policy.Grant{}, policy.ErrAccessEnded
	}
	g, err := auth.Current(ctx, tenant, credential)
	var expired *policy.ExpiredError
	switch {
	case err == nil && policy.GrantDigest(g) == digest:
		return g, nil
	case err == nil, errors.Is(err, policy.ErrUnknownToken), errors.As(err, &expired):
		return policy.Grant{}, policy.ErrAccessEnded
	}
	return policy.Grant{}, fmt.Errorf("%w: %w", errUnchecked, err)
}

// whyEnded tells a person why nothing more is done for an access.
func whyEnded(credential string) string {
	if credential == "" {
		return "it was asked for before an upgrade and belongs to no access now; the agent can ask again"
	}
	return "the access that asked was revoked or changed, or has expired"
}
