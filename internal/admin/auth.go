package admin

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"
)

type actorContextKey struct{}

// Authenticate requires an exact Bearer token and stores the actor in context.
func Authenticate(token, actor string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values("Authorization")
		if len(values) != 1 {
			unauthorized(w, r)
			return
		}
		parts := strings.Split(values[0], " ")
		if len(parts) != 2 || parts[0] != "Bearer" || parts[1] == "" {
			unauthorized(w, r)
			return
		}
		if subtle.ConstantTimeCompare([]byte(parts[1]), []byte(token)) != 1 {
			unauthorized(w, r)
			return
		}
		*r = *r.WithContext(context.WithValue(r.Context(), actorContextKey{}, actor))
		next.ServeHTTP(w, r)
	})
}

// AuthenticateOperators maps per-operator bearer tokens to actor ids so audit
// fields are derived from the credential rather than a client-supplied body.
func AuthenticateOperators(tokens map[string]string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values("Authorization")
		if len(values) != 1 {
			unauthorized(w, r)
			return
		}
		parts := strings.Split(values[0], " ")
		if len(parts) != 2 || parts[0] != "Bearer" || parts[1] == "" {
			unauthorized(w, r)
			return
		}
		for token, actor := range tokens {
			if actor == "" || token == "" {
				continue
			}
			if subtle.ConstantTimeCompare([]byte(parts[1]), []byte(token)) == 1 {
				*r = *r.WithContext(context.WithValue(r.Context(), actorContextKey{}, actor))
				next.ServeHTTP(w, r)
				return
			}
		}
		unauthorized(w, r)
	})
}

// ActorFromContext returns the actor installed by Authenticate.
func ActorFromContext(ctx context.Context) (string, bool) {
	actor, ok := ctx.Value(actorContextKey{}).(string)
	return actor, ok
}

func unauthorized(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeAdminError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "unauthorized")
}
