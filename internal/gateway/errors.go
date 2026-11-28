package gateway

import (
	"errors"
	"net/http"
	"strings"

	"bcgame/internal/api"
)

// domainMapping surfaces a whitelisted business error string to the client.
// Anything not listed is treated as internal so SQL/state details never leak
// (09 §1.2: 5xx 不暴露细节).
type domainMapping struct {
	match   string
	status  int
	code    string
	message string
}

var domainMappings = []domainMapping{
	{"deposit: order not found", http.StatusUnprocessableEntity, "CALLBACK_REJECTED", "order not found"},
	{"deposit: amount mismatch", http.StatusUnprocessableEntity, "CALLBACK_REJECTED", "amount mismatch"},
	{"insufficient balance", http.StatusUnprocessableEntity, "INSUFFICIENT_BALANCE", "insufficient balance"},
	{"payee not found", http.StatusNotFound, api.CodeNotFound, "payee not found"},
	{"payee not verified", http.StatusUnprocessableEntity, "PAYEE_NOT_VERIFIED", "payee is not verified"},
	{"round not found", http.StatusNotFound, api.CodeNotFound, "round not found"},
	{"round not open", http.StatusUnprocessableEntity, "ROUND_NOT_OPEN", "round is not open for betting"},
	{"bet not found", http.StatusNotFound, api.CodeNotFound, "bet not found"},
	{"channel ", http.StatusUnprocessableEntity, "CHANNEL_NOT_FOUND", "payment channel not found"},
	{"amount_minor must be positive", http.StatusUnprocessableEntity, api.CodeValidationFailed, "amount_minor must be positive"},
	{"fee must be less than amount", http.StatusUnprocessableEntity, api.CodeValidationFailed, "fee must be less than amount"},
	{"stake must be positive", http.StatusUnprocessableEntity, api.CodeValidationFailed, "stake must be positive"},
}

// apiError maps sentinel and whitelisted domain errors; nil means the error is
// an unexpected failure that must be logged and hidden behind a 500.
func apiError(err error) *api.APIError {
	switch {
	case errors.Is(err, errNotFound):
		return api.Errorf(http.StatusNotFound, api.CodeNotFound, "not found")
	case errors.Is(err, errInvalidCursor):
		return api.Errorf(http.StatusBadRequest, api.CodeValidationFailed, "invalid cursor")
	}
	message := err.Error()
	for _, m := range domainMappings {
		if strings.Contains(message, m.match) {
			return &api.APIError{Status: m.status, Code: m.code, Message: m.message}
		}
	}
	return nil
}

// respondError writes the mapped envelope, logging unexpected errors instead
// of leaking them.
func (s *Server) respondError(w http.ResponseWriter, r *http.Request, op string, err error) {
	if apiErr := apiError(err); apiErr != nil {
		api.WriteAPIError(w, r, apiErr)
		return
	}
	s.logger.Error("gateway: handler error",
		"op", op,
		"request_id", api.RequestIDFromContext(r.Context()),
		"err", err,
	)
	api.WriteError(w, r, http.StatusInternalServerError, api.CodeInternal, "internal error")
}
