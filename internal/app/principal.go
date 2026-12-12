package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// Principal is who is calling. What a caller leaves behind for later, such as
// a session, a write that waits for approval or a job, belongs to its
// credential and not to its name: a name can be given again, a credential
// never is.
type Principal struct {
	Tenant string
	Access string // the name of the access in the configuration
	// Credential is "t:" and the SHA-256 of a static token, or "o:" and an
	// OAuth token family. It comes from a secret: it is never shown, logged
	// or put in an error.
	Credential string
	// Expires, when set, is when the token stops working.
	Expires time.Time
	// Grant is all that the access allows, as configured. A request can work
	// with less of it, never with more.
	Grant Grant
}

// Authority knows who a token belongs to and what a credential may do now.
// It is the only holder of grants: work that outlives its request asks again
// just before it acts.
type Authority interface {
	// Authenticate fails with ErrUnknownToken or *ExpiredError, or with
	// another error when it cannot tell.
	Authenticate(token string) (Principal, error)
	// Current fails like Authenticate: ErrUnknownToken and *ExpiredError say
	// that the credential was revoked or has expired. Any other error says
	// nothing about it.
	Current(ctx context.Context, tenant, credential string) (Grant, error)
}

// ErrUnknownToken means that a token belongs to nobody.
var ErrUnknownToken = errors.New("a valid bearer token is required")

// ExpiredError means that a token's access has expired.
type ExpiredError struct{ At time.Time }

func (e *ExpiredError) Error() string {
	return "this access expired at " + e.At.UTC().Format(time.RFC3339) + "; ask the owner to renew it with gramux access add --expires"
}

// ErrAccessEnded means that an access is no longer the one that asked for
// what is about to be done.
var ErrAccessEnded = fmt.Errorf("%w: the access that asked was revoked or changed, or has expired", ErrForbidden)

// errUnchecked means that nobody could say whether an access still stands.
// That is no reason to think that it ended, and none to act for it.
var errUnchecked = fmt.Errorf("%w: whether the access still stands could not be checked", engine.ErrNotSent)

type principalKey struct{}

// WithPrincipal binds a request to its caller.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the caller of the request.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// GrantDigest names what a grant allows: equal permissions have equal
// digests, whatever the order of their lists. The expiry is not in it, so an
// access can be prolonged without ending its work. The name is: caps, the
// journal and the audit log go by it. Digests are kept in the database, so
// their form must not change: that ends every client, job and waiting
// approval. A field of Grant that is not set leaves no trace, so a new one
// changes no digest until it is used. The fields inside Caps are written as
// its JSON has them: a new one there needs omitempty for the same.
func GrantDigest(g Grant) string {
	set := map[string]any{}
	v := reflect.ValueOf(g)
	for i := range v.NumField() {
		name, field := v.Type().Field(i).Name, v.Field(i)
		if name == "Expires" || field.IsZero() {
			continue
		}
		if list, ok := field.Interface().([]string); ok {
			if len(list) == 0 {
				continue
			}
			sorted := slices.Clone(list)
			slices.Sort(sorted)
			set[name] = slices.Compact(sorted)
			continue
		}
		set[name] = field.Interface()
	}
	raw, err := json.Marshal(set) // writes the keys in order
	if err != nil {
		panic(err) // a grant is plain data
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// stands checks, just before acting for an access that asked earlier, that
// its credential is still good and still allows the same. A request without
// a credential is from before they were kept, and belongs to nobody. The
// error is ErrAccessEnded only when the access did end; any other says that it
// is not known.
func stands(ctx context.Context, auth Authority, tenant, credential, digest string) error {
	_, err := standing(ctx, auth, tenant, credential, digest)
	return err
}

// standing is stands that also returns what the access allows now.
func standing(ctx context.Context, auth Authority, tenant, credential, digest string) (Grant, error) {
	if auth == nil || credential == "" {
		return Grant{}, ErrAccessEnded
	}
	g, err := auth.Current(ctx, tenant, credential)
	var expired *ExpiredError
	switch {
	case err == nil && GrantDigest(g) == digest:
		return g, nil
	case err == nil, errors.Is(err, ErrUnknownToken), errors.As(err, &expired):
		return Grant{}, ErrAccessEnded
	}
	return Grant{}, fmt.Errorf("%w: %w", errUnchecked, err)
}

// whyEnded tells a person why nothing more is done for an access.
func whyEnded(credential string) string {
	if credential == "" {
		return "it was asked for before an upgrade and belongs to no access now; the agent can ask again"
	}
	return "the access that asked was revoked or changed, or has expired"
}
