package api

import "context"

// Identity is the authenticated caller as resolved by the gateway auth
// middleware. It travels in the request context so downstream handlers and the
// rate limiter never re-parse credentials.
type Identity struct {
	TenantID string
	UserID   string
}

type identityKey struct{}

// WithIdentity stores the authenticated identity in ctx.
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

// IdentityFromContext returns the identity set by the auth middleware.
func IdentityFromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityKey{}).(Identity)
	return id, ok
}
