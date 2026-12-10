package report

import (
	"context"
	"strings"

	"bcgame/internal/api"
)

type w64ScopeKey struct{}

// WithW64Scope injects the server-resolved scope into the request context.
// Callers behind authentication must populate it from the session, never from
// untrusted query parameters.
func WithW64Scope(ctx context.Context, scope W64Scope) context.Context {
	return context.WithValue(ctx, w64ScopeKey{}, scope)
}

// W64ScopeFromContext returns an explicitly injected scope, falling back to the
// gateway identity so existing admin wiring keeps working.
func W64ScopeFromContext(ctx context.Context) (W64Scope, bool) {
	if scope, ok := ctx.Value(w64ScopeKey{}).(W64Scope); ok {
		return scope, scope.TenantID != "" && scope.UserID != ""
	}
	id, ok := api.IdentityFromContext(ctx)
	if !ok || id.TenantID == "" || id.UserID == "" {
		return W64Scope{}, false
	}
	return W64Scope{TenantID: id.TenantID, UserID: id.UserID}, true
}

// HasPermission reports whether the scope carries a permission code.
func (s W64Scope) HasPermission(code string) bool {
	for _, permission := range s.Permissions {
		if permission == code {
			return true
		}
	}
	return false
}

// MatchesAgent filters a dimension by the caller's agency line and region.
// An empty line/region on the caller means unrestricted.
func (s W64Scope) MatchesAgent(line, region string) bool {
	if s.AgentLine != "" && line != "" && line != s.AgentLine {
		return false
	}
	if s.Region != "" && region != "" && region != s.Region {
		return false
	}
	return true
}

// MatchesAgentID parses a "line:region:id" dimension id and applies the same
// row-level filter.
func (s W64Scope) MatchesAgentID(id string) bool {
	parts := strings.Split(id, ":")
	if len(parts) < 3 {
		return s.MatchesAgent("", "")
	}
	return s.MatchesAgent(parts[0], parts[1])
}
