package compliance

import (
	"errors"
	"net/http"
	"testing"
)

func TestViolationError(t *testing.T) {
	tests := []struct {
		code   string
		status int
	}{
		{CodeKYCRequired, http.StatusUnprocessableEntity},
		{CodeTOTPRequired, http.StatusUnprocessableEntity},
		{CodeWageringUnfulfilled, http.StatusUnprocessableEntity},
		{CodeLimitExceeded, http.StatusUnprocessableEntity},
		{CodeTooFrequent, http.StatusTooManyRequests},
		{CodeRiskDenied, http.StatusForbidden},
		{CodeRiskReview, http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.code, func(t *testing.T) {
			v := &Violation{Code: tc.code, HTTPStatus: tc.status}
			if got, want := v.Error(), "compliance: "+tc.code; got != want {
				t.Fatalf("Error() = %q, want %q", got, want)
			}

			var target *Violation
			if !errors.As(error(v), &target) {
				t.Fatalf("errors.As failed to recover *Violation")
			}
			if target.Code != tc.code || target.HTTPStatus != tc.status {
				t.Fatalf("recovered %+v, want code=%s status=%d", target, tc.code, tc.status)
			}
		})
	}
}
