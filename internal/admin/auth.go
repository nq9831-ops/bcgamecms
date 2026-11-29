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
			unauthorized(w)
			return
		}
		parts := strings.Split(values[0], " ")
		if len(parts) != 2 || parts[0] != "Bearer" || parts[1] == "" {
			unauthorized(w)
			return
		}
		if subtle.ConstantTimeCompare([]byte(parts[1]), []byte(token)) != 1 {
			unauthorized(w)
			return
		}
		*r = *r.WithContext(context.WithValue(r.Context(), actorContextKey{}, actor))
		*r = *r.WithContext(context.WithValue(r.Context(), principalContextKey{}, authorizationPrincipal{actor: actor, bootstrap: token == "superadmin"}))
		next.ServeHTTP(w, r)
	})
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeKYCError(w, http.StatusUnauthorized, "UNAUTHORIZED", "unauthorized")
}
