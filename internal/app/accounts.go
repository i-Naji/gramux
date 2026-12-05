package app

import (
	"context"
	"errors"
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
