package gateway

import (
	"net/http"
	"strings"
)

const maxKYCUploadBytes = 6 << 20

// security applies response hardening and a route-aware request body cap before
// authentication or handlers can consume untrusted input.
func (s *Server) security(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		limit := int64(maxRequestBody)
		if r.URL.Path == "/v1/kyc/files" {
			limit = maxKYCUploadBytes
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}
