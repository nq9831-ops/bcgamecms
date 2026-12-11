package auth

import (
	"errors"
	"regexp"
)

var (
	ErrUsernameTaken      = errors.New("auth: username taken")
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	ErrAccountLocked      = errors.New("auth: account locked")
	// ErrRegistrationConsent reports a rejected optional registration consent
	// proof. The concrete policy error is kept behind this sentinel so auth
	// never needs to import the CMS domain.
	ErrRegistrationConsent = errors.New("auth: registration consent")

	// Err2FARequired reports that a password-only login was attempted for an
	// account with active TOTP; callers must complete the 2FA challenge.
	Err2FARequired = errors.New("auth: 2fa required")
	// Err2FAInvalidCode reports a wrong, expired or replayed TOTP code.
	Err2FAInvalidCode = errors.New("auth: invalid 2fa code")
	// ErrInvalidTOTP is the Store-level name for an invalid or replayed code.
	ErrInvalidTOTP = Err2FAInvalidCode
	// Err2FANotEnrolled reports a 2FA operation for a user without an
	// active enrollment.
	Err2FANotEnrolled = errors.New("auth: 2fa not enrolled")
	// Err2FAAlreadyActive reports an enroll attempt while 2FA is active.
	Err2FAAlreadyActive = errors.New("auth: 2fa already active")

	// ErrKeyringMissing reports a security operation that needs field
	// encryption but the Service was built without a cryptox keyring.
	ErrKeyringMissing = errors.New("auth: pii keyring not configured")
	// ErrKYCIndexKeyMissing reports a KYC operation that needs the independent
	// HMAC blind-index key but the Service was built without one.
	ErrKYCIndexKeyMissing = errors.New("auth: kyc index key not configured")
	// ErrKYCIndexKeyInvalid reports a malformed KYC_INDEX_KEY value.
	ErrKYCIndexKeyInvalid = errors.New("auth: invalid kyc index key")
	// ErrKYCIndexKeyMismatch reports a different key than the one persisted for this database.
	ErrKYCIndexKeyMismatch = errors.New("auth: kyc index key mismatch")
	// ErrKYCIndexMigrationRequired reports a legacy hash-only KYC record that
	// cannot be safely converted or approved without recollecting plaintext.
	ErrKYCIndexMigrationRequired = errors.New("auth: kyc index migration required")

	// ErrSessionInvalid reports a malformed, unknown or wrong-kind token.
	ErrSessionInvalid = errors.New("auth: invalid session token")
	// ErrSessionRevoked reports a token whose family was revoked.
	ErrSessionRevoked = errors.New("auth: session revoked")
	// ErrSessionReuse reports replay of an already rotated refresh token.
	ErrSessionReuse = errors.New("auth: refresh token reused")
	// ErrSessionExpired reports a token past its TTL.
	ErrSessionExpired = errors.New("auth: session expired")

	// ErrUserNotFound reports an operation on a user outside the tenant.
	ErrUserNotFound = errors.New("auth: user not found")
	// ErrContactTaken reports a phone/email blind-index collision.
	ErrContactTaken = errors.New("auth: phone or email already in use")
	// ErrKYCRecordNotFound reports a missing KYC record.
	ErrKYCRecordNotFound = errors.New("auth: kyc record not found")
	// ErrKYCNotPending reports a review attempted outside status 1.
	ErrKYCNotPending = errors.New("auth: kyc record not in pending status")
	// ErrKYCDuplicateApproved reports a document already approved in the tenant.
	ErrKYCDuplicateApproved = errors.New("auth: duplicate approved document")
	// ErrKYCFileNotConfigured reports missing KYC file storage.
	ErrKYCFileNotConfigured = errors.New("auth: kyc file directory not configured")
	// ErrKYCFileListUnsupported reports a backend without safe orphan enumeration.
	ErrKYCFileListUnsupported = errors.New("auth: kyc file listing unsupported")
	// ErrInvalidKYCDocument reports an unsupported or unsafe KYC upload.
	ErrInvalidKYCDocument = errors.New("auth: invalid kyc document")
	// ErrKYCDocumentTooLarge reports a KYC upload above the size limit.
	ErrKYCDocumentTooLarge = errors.New("auth: kyc document too large")
	// ErrKYCDocumentNotFound reports a missing or foreign KYC file id.
	ErrKYCDocumentNotFound = errors.New("auth: kyc document not found")
	// ErrInvalidLivenessResult reports a provider verdict without a provider
	// identity or with scores outside the supported 0..100 range.
	ErrInvalidLivenessResult = errors.New("auth: invalid liveness result")
	// ErrInvalidKYCCursor reports a malformed KYC pagination cursor.
	ErrInvalidKYCCursor = errors.New("auth: invalid kyc cursor")
	// ErrPIIUnavailable reports a record written before field encryption
	// (hash-only) whose plaintext cannot be recovered.
	ErrPIIUnavailable = errors.New("auth: pii ciphertext unavailable")
)

var usernameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{3,19}$`)

// ValidateUsername enforces AUTH-003: 4-20 chars, [A-Za-z0-9_], first char a letter.
func ValidateUsername(username string) error {
	if !usernameRe.MatchString(username) {
		return errors.New("auth: username must be 4-20 chars, start with a letter, use [A-Za-z0-9_]")
	}
	return nil
}
