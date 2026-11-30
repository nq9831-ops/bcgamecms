package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bcgame/internal/responsible"
)

// TestResponsibleViolationMapping pins the responsible-gambling envelope: the
// violation supplies the status, the stable code and the neutral message, and
// no generic classifier may override them.
func TestResponsibleViolationMapping(t *testing.T) {
	env := newTestEnv(t, testConfig())
	violation := &responsible.Violation{
		Code:       "RG_SELF_EXCLUDED",
		HTTPStatus: http.StatusForbidden,
		Detail:     "self-excluded",
	}

	t.Run("respondError", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/deposits", nil)
		rec := httptest.NewRecorder()
		env.server.respondError(rec, req, "test", violation)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "RG_SELF_EXCLUDED") {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "self-excluded") {
			t.Fatalf("body lost the violation message: %s", rec.Body.String())
		}
	})

	t.Run("writeGameError", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/bets", nil)
		rec := httptest.NewRecorder()
		writeGameError(rec, req, violation)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "RG_SELF_EXCLUDED") {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	})
}
