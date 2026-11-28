package gateway

import (
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"

	"bcgame/internal/api"
)

const userStatusActive int16 = 1

// authenticate resolves the bearer credential against the auth sessions and
// stores the identity in the request context.
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r.Header.Get("Authorization"))
		if !ok {
			api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated,
				"missing or malformed bearer token")
			return
		}
		hash := sha256.Sum256([]byte(token))
		sess, err := s.sessions.Lookup(r.Context(), hash)
		switch {
		case errors.Is(err, errSessionNotFound):
			api.WriteError(w, r, http.StatusUnauthorized, api.CodeUnauthenticated,
				"invalid or expired session")
			return
		case err != nil:
			s.logger.Error("gateway: session lookup",
				"request_id", api.RequestIDFromContext(r.Context()), "err", err)
			api.WriteError(w, r, http.StatusInternalServerError, api.CodeInternal, "internal error")
			return
		}
		if sess.UserStatus != userStatusActive {
			api.WriteError(w, r, http.StatusForbidden, api.CodeForbidden, "account is not active")
			return
		}
		ctx := api.WithIdentity(r.Context(), api.Identity{TenantID: sess.TenantID, UserID: sess.UserID})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

const bearerPrefix = "Bearer "

func bearerToken(header string) (string, bool) {
	if len(header) <= len(bearerPrefix) || !strings.EqualFold(header[:len(bearerPrefix)], bearerPrefix) {
		return "", false
	}
	token := strings.TrimSpace(header[len(bearerPrefix):])
	if token == "" || strings.ContainsAny(token, " \t") {
		return "", false
	}
	return token, true
}
