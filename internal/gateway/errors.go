package gateway

import (
	"errors"
	"net/http"
	"strings"

	"bcgame/internal/agent"
	"bcgame/internal/api"
	"bcgame/internal/auth"
	"bcgame/internal/compliance"
	"bcgame/internal/deposit"
	"bcgame/internal/game"
	"bcgame/internal/history"
	"bcgame/internal/ledger"
	"bcgame/internal/lobby"
	"bcgame/internal/promo"
	"bcgame/internal/responsible"
	"bcgame/internal/tablegame"
	"bcgame/internal/vip"
	"bcgame/internal/withdraw"

	"github.com/jackc/pgx/v5"
)

// domainMapping surfaces a whitelisted business error string to the client.
// Anything not listed is treated as internal so SQL/state details never leak
// (09 §1.2: 5xx 不暴露细节).
type domainMapping struct {
	match     string
	status    int
	code      string
	message   string
	sentinels []error
}

var domainMappings = []domainMapping{
	{"invalid cursor", http.StatusBadRequest, api.CodeValidationFailed, "invalid cursor", nil},
	{"invalid bet cursor", http.StatusBadRequest, api.CodeValidationFailed, "invalid cursor", []error{game.ErrInvalidBetCursor}},
	{"unknown transaction type", http.StatusBadRequest, api.CodeValidationFailed, "invalid transaction type", []error{history.ErrUnknownTransactionType}},
	{"deposit: order not found", http.StatusUnprocessableEntity, "CALLBACK_REJECTED", "order not found", []error{deposit.ErrCallbackOrderNotFound}},
	{"deposit: amount mismatch", http.StatusUnprocessableEntity, "CALLBACK_REJECTED", "amount mismatch", []error{deposit.ErrCallbackAmountMismatch}},
	{"insufficient balance", http.StatusUnprocessableEntity, "INSUFFICIENT_BALANCE", "insufficient balance", nil},
	{"payee not found", http.StatusNotFound, api.CodeNotFound, "payee not found", nil},
	{"payee not verified", http.StatusUnprocessableEntity, "PAYEE_NOT_VERIFIED", "payee is not verified", nil},
	{"withdraw: method not found or unavailable", http.StatusUnprocessableEntity, "METHOD_NOT_FOUND", "withdrawal method is unavailable", []error{withdraw.ErrWithdrawMethodNotFound}},
	{"withdraw: amount is outside method limits", http.StatusUnprocessableEntity, api.CodeValidationFailed, "amount is outside withdrawal method limits", nil},
	{"withdraw: configured fee must be less than amount", http.StatusUnprocessableEntity, api.CodeValidationFailed, "configured withdrawal fee must be less than amount", nil},
	{"round not found", http.StatusNotFound, api.CodeNotFound, "round not found", nil},
	{"round not open", http.StatusUnprocessableEntity, "ROUND_NOT_OPEN", "round is not open for betting", []error{game.ErrRoundNotOpen}},
	{"bet not found", http.StatusNotFound, api.CodeNotFound, "bet not found", nil},
	{"channel \"", http.StatusUnprocessableEntity, "CHANNEL_NOT_FOUND", "payment channel not found", nil},
	{"deposit: amount is outside channel limits", http.StatusUnprocessableEntity, "AMOUNT_OUT_OF_RANGE", "amount is outside channel limits", nil},
	{"deposit: chain deposit requires USDT", http.StatusUnprocessableEntity, api.CodeValidationFailed, "chain collection deposits require USDT", nil},
	{"outside table limits", http.StatusUnprocessableEntity, "STAKE_OUT_OF_RANGE", "stake is outside table limits", nil},
	{"amount_minor must be positive", http.StatusUnprocessableEntity, api.CodeValidationFailed, "amount_minor must be positive", nil},
	{"fee must be less than amount", http.StatusUnprocessableEntity, api.CodeValidationFailed, "fee must be less than amount", nil},
	{"stake must be positive", http.StatusUnprocessableEntity, api.CodeValidationFailed, "stake must be positive", nil},
	{"idempotency key reused with a different bet request", http.StatusConflict, api.CodeConflict, "idempotency key was reused with a different bet request", []error{game.ErrBetIdempotencyConflict, tablegame.ErrBetIdempotencyConflict}},
}

// apiError maps sentinel and whitelisted domain errors; nil means the error is
// an unexpected failure that must be logged and hidden behind a 500.
func apiError(err error) *api.APIError {
	var rgViolation *responsible.Violation
	if errors.As(err, &rgViolation) {
		return api.Errorf(rgViolation.HTTPStatus, rgViolation.Code, rgViolation.Message())
	}
	var violation *compliance.Violation
	if errors.As(err, &violation) {
		return api.Errorf(violation.HTTPStatus, violation.Code, violation.Code)
	}
	switch {
	case errors.Is(err, errNotFound), errors.Is(err, lobby.ErrNotFound), errors.Is(err, game.ErrTableNotFound),
		errors.Is(err, game.ErrBetNotFound), errors.Is(err, withdraw.ErrPayeeNotFound), errors.Is(err, pgx.ErrNoRows):
		return api.Errorf(http.StatusNotFound, api.CodeNotFound, "not found")
	case errors.Is(err, errInvalidCursor), errors.Is(err, auth.ErrInvalidKYCCursor):
		return api.Errorf(http.StatusBadRequest, api.CodeValidationFailed, "invalid cursor")
	case errors.Is(err, auth.ErrRegistrationConsent):
		return api.Errorf(http.StatusUnprocessableEntity, "CONSENT_REQUIRED", "valid legal consent is required")
	case errors.Is(err, auth.ErrAccountLocked):
		return api.Errorf(http.StatusForbidden, "ACCOUNT_LOCKED", "account is locked")
	case errors.Is(err, auth.Err2FARequired):
		return api.Errorf(http.StatusUnauthorized, "TOTP_REQUIRED", "totp code is required")
	case errors.Is(err, auth.Err2FAInvalidCode):
		return api.Errorf(http.StatusUnauthorized, "INVALID_CODE", "invalid totp code")
	case errors.Is(err, auth.Err2FAAlreadyActive):
		return api.Errorf(http.StatusConflict, "TOTP_ALREADY_ACTIVE", "totp is already active")
	case errors.Is(err, auth.Err2FANotEnrolled):
		return api.Errorf(http.StatusUnprocessableEntity, "TOTP_NOT_ENROLLED", "totp is not enrolled")
	case errors.Is(err, auth.ErrKYCRecordNotFound):
		return api.Errorf(http.StatusNotFound, "KYC_NOT_FOUND", "kyc record not found")
	case errors.Is(err, auth.ErrKYCFileNotConfigured):
		return api.Errorf(http.StatusServiceUnavailable, "KYC_UPLOAD_UNAVAILABLE", "kyc upload is not configured")
	case errors.Is(err, auth.ErrKYCIndexKeyMissing):
		return api.Errorf(http.StatusServiceUnavailable, "KYC_INDEX_UNAVAILABLE", "kyc identity index is not configured")
	case errors.Is(err, auth.ErrKYCDuplicateApproved):
		return api.Errorf(http.StatusConflict, "KYC_DOCUMENT_ALREADY_VERIFIED", "kyc document is already verified")
	case errors.Is(err, auth.ErrKYCIndexMigrationRequired):
		return api.Errorf(http.StatusConflict, "KYC_MIGRATION_REQUIRED", "legacy kyc record must be migrated or re-collected")
	case errors.Is(err, auth.ErrKYCDocumentTooLarge):
		return api.Errorf(http.StatusRequestEntityTooLarge, "KYC_FILE_TOO_LARGE", "kyc document exceeds 5 MiB")
	case errors.Is(err, auth.ErrInvalidKYCDocument):
		return api.Errorf(http.StatusUnprocessableEntity, "INVALID_KYC_DOCUMENT", "invalid kyc document")
	case errors.Is(err, auth.ErrKYCDocumentNotFound):
		return api.Errorf(http.StatusNotFound, "KYC_FILE_NOT_FOUND", "kyc document not found")
	case errors.Is(err, auth.ErrKeyringMissing):
		return api.Errorf(http.StatusServiceUnavailable, "SECURITY_UNAVAILABLE", "security keyring is not configured")
	case errors.Is(err, promo.ErrAlreadyClaimed):
		return api.Errorf(http.StatusUnprocessableEntity, "ALREADY_CLAIMED", "campaign already claimed")
	case errors.Is(err, promo.ErrCampaignExpired):
		return api.Errorf(http.StatusUnprocessableEntity, "PROMO_EXPIRED", "campaign expired")
	case errors.Is(err, promo.ErrCampaignInactive):
		return api.Errorf(http.StatusUnprocessableEntity, "PROMO_INACTIVE", "campaign inactive")
	case errors.Is(err, promo.ErrCampaignNotFound):
		return api.Errorf(http.StatusNotFound, api.CodeNotFound, "campaign not found")
	case errors.Is(err, agent.ErrNotAgent):
		return api.Errorf(http.StatusUnprocessableEntity, "NOT_AGENT", "user is not an agent")
	case errors.Is(err, vip.ErrNotFound):
		return api.Errorf(http.StatusNotFound, api.CodeNotFound, "vip member not found")
	case errors.Is(err, withdraw.ErrInvalidPayee):
		return api.Errorf(http.StatusUnprocessableEntity, api.CodeValidationFailed, "invalid payee")
	case errors.Is(err, deposit.ErrIdempotencyConflict):
		return api.Errorf(http.StatusConflict, api.CodeConflict, "idempotency key was reused with a different deposit request")
	case errors.Is(err, deposit.ErrNoAddress):
		// The collection pool is exhausted: the order was closed, so the player
		// must retry with a new idempotency key once operators refill the pool.
		return api.Errorf(http.StatusServiceUnavailable, "COLLECTION_ADDRESS_UNAVAILABLE",
			"no collection address is available, please try again later")
	case errors.Is(err, withdraw.ErrIdempotencyConflict):
		return api.Errorf(http.StatusConflict, api.CodeConflict, "idempotency key was reused with a different withdrawal request")
	case errors.Is(err, ledger.ErrIdempotencyConflict):
		return api.Errorf(http.StatusConflict, api.CodeConflict, "idempotency key was reused with a different ledger request")
	case errors.Is(err, responsible.ErrLimitChangeNotFound):
		return api.Errorf(http.StatusNotFound, api.CodeNotFound, "limit change not found")
	case errors.Is(err, responsible.ErrInvalidLimit):
		return api.Errorf(http.StatusBadRequest, "RG_INVALID_REQUEST", "invalid responsible-gambling request")
	case errors.Is(err, responsible.ErrInvalidRestriction):
		return api.Errorf(http.StatusUnprocessableEntity, "RG_INVALID_REQUEST", "invalid responsible-gambling request")
	case errors.Is(err, responsible.ErrInvalidSession):
		return api.Errorf(http.StatusBadRequest, "RG_INVALID_REQUEST", "invalid responsible-gambling request")
	case errors.Is(err, responsible.ErrReminderNotFound):
		return api.Errorf(http.StatusNotFound, api.CodeNotFound, "reminder not found")
	}
	var sentinelCandidate *domainMapping
	for _, m := range domainMappings {
		for _, sentinel := range m.sentinels {
			if errors.Is(err, sentinel) {
				sentinelCandidate = &m
				break
			}
		}
		if sentinelCandidate != nil {
			break
		}
	}
	// A wrapped sentinel identifies the error more precisely than any text
	// match, so it must win over loose legacy substrings.
	if sentinelCandidate != nil {
		return &api.APIError{Status: sentinelCandidate.status, Code: sentinelCandidate.code, Message: sentinelCandidate.message}
	}
	message := err.Error()
	for _, m := range domainMappings {
		if strings.Contains(message, m.match) {
			return &api.APIError{Status: m.status, Code: m.code, Message: m.message}
		}
	}
	return nil
}

// writeResponsibleViolation writes the responsible-gambling envelope when err
// carries a *responsible.Violation: the violation supplies the status, the
// stable machine code and the neutral player message. It reports whether it
// handled the error so every custom writer can return before its own generic
// classifiers turn a limit rejection into a 400 or a 500.
func writeResponsibleViolation(w http.ResponseWriter, r *http.Request, err error) bool {
	var violation *responsible.Violation
	if !errors.As(err, &violation) {
		return false
	}
	api.WriteError(w, r, violation.HTTPStatus, violation.Code, violation.Message())
	return true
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
