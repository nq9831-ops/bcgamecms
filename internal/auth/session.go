package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oklog/ulid/v2"
)

const (
	// accessTTL matches auth.session.access_ttl_sec (10 号 §9).
	accessTTL = 15 * time.Minute

	tokenKindAccess  int16 = 1
	tokenKindRefresh int16 = 2

	reasonRotated       = "ROTATED"
	reasonRevoked       = "REVOKED"
	reasonReuseDetected = "REUSE_DETECTED"
)

type sessionToken struct {
	id           string
	userID       string
	familyID     string
	kind         int16
	expiresAt    time.Time
	revokedAt    *time.Time
	revokeReason *string
	legacy       bool
}

// tokenExecer is satisfied by both *pgxpool.Pool and pgx.Tx so token rows can
// be written standalone or as part of a rotation transaction.
type tokenExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// LoginWithSession verifies credentials and issues a rotatable access/refresh
// pair (05 §4.1: access 15min, refresh 30d). Accounts with active TOTP get
// Err2FARequired; use LoginWithTOTP for those.
func (s *Service) LoginWithSession(ctx context.Context, tenantID, username, password string) (accessToken, refreshToken string, err error) {
	cred, err := s.authenticate(ctx, tenantID, username, password)
	if err != nil {
		return "", "", err
	}
	enabled, err := s.store.TOTPEnabled(ctx, cred.userID)
	if err != nil {
		return "", "", err
	}
	if enabled {
		return "", "", Err2FARequired
	}
	if err := s.store.ClearLoginFailures(ctx, cred.userID); err != nil {
		return "", "", err
	}
	return s.issueTokens(ctx, s.store.pool, cred.userID, "", nil)
}

// RefreshSession rotates a refresh token: the presented token is revoked
// (reason ROTATED) and a fresh access/refresh pair is issued into the same
// family. Presenting an already rotated token is treated as theft and revokes
// the whole family (04 §4.2 replay detection).
func (s *Service) RefreshSession(ctx context.Context, refreshToken string) (accessToken, newRefreshToken string, err error) {
	tok, err := s.store.GetSessionToken(ctx, sha256Hex(refreshToken))
	if err != nil {
		return "", "", err
	}
	if tok.kind != tokenKindRefresh {
		return "", "", ErrSessionInvalid
	}
	if tok.revokedAt != nil {
		if tok.revokeReason != nil && *tok.revokeReason == reasonRotated {
			if err := s.store.RevokeTokenFamily(ctx, tok.familyID, reasonReuseDetected); err != nil {
				return "", "", fmt.Errorf("auth: revoke family after refresh reuse: %w", err)
			}
			return "", "", ErrSessionReuse
		}
		return "", "", ErrSessionRevoked
	}
	if !tok.expiresAt.After(s.now()) {
		return "", "", ErrSessionExpired
	}

	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return "", "", fmt.Errorf("auth: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		UPDATE session_tokens SET revoked_at = now(), revoke_reason = $2
		WHERE id = $1 AND revoked_at IS NULL`,
		tok.id, reasonRotated)
	if err != nil {
		return "", "", fmt.Errorf("auth: rotate token: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// Lost the race: another request already rotated this token, which is
		// the same signal as a replay.
		if err := tx.Rollback(ctx); err != nil {
			return "", "", fmt.Errorf("auth: rollback raced refresh: %w", err)
		}
		if err := s.store.RevokeTokenFamily(ctx, tok.familyID, reasonReuseDetected); err != nil {
			return "", "", fmt.Errorf("auth: revoke family after refresh reuse: %w", err)
		}
		return "", "", ErrSessionReuse
	}
	rotatedFrom := tok.id
	accessToken, newRefreshToken, err = s.issueTokens(ctx, tx, tok.userID, tok.familyID, &rotatedFrom)
	if err != nil {
		return "", "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", fmt.Errorf("auth: commit: %w", err)
	}
	return accessToken, newRefreshToken, nil
}

// RevokeSession revokes a token. Revoking a refresh token revokes its whole
// family, so the paired access token stops working immediately (AUTH-025).
func (s *Service) RevokeSession(ctx context.Context, token string) error {
	tok, err := s.revocableToken(ctx, token)
	if err != nil {
		return err
	}
	if tok.legacy {
		return s.store.RevokeLegacySessionByID(ctx, tok.id, reasonRevoked)
	}
	if tok.kind == tokenKindRefresh {
		return s.store.RevokeTokenFamily(ctx, tok.familyID, reasonRevoked)
	}
	return s.store.RevokeTokenByID(ctx, tok.id, reasonRevoked)
}

func (s *Service) revocableToken(ctx context.Context, token string) (sessionToken, error) {
	tok, err := s.store.GetSessionToken(ctx, sha256Hex(token))
	if errors.Is(err, ErrSessionInvalid) {
		tok, err = s.store.GetLegacySessionToken(ctx, sha256Hex(token))
	}
	return tok, err
}

// Logout revokes the refresh token's family. When a live access token is also
// supplied, it must belong to the same user; mismatched credentials are
// rejected without revoking either session. Unknown tokens are idempotent.
func (s *Service) Logout(ctx context.Context, refreshToken, accessToken string) (string, error) {
	if refreshToken == "" {
		return "", ErrSessionInvalid
	}
	tok, err := s.revocableToken(ctx, refreshToken)
	if errors.Is(err, ErrSessionInvalid) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if tok.kind != tokenKindRefresh {
		return "", ErrSessionInvalid
	}
	if accessToken != "" {
		accessUser, accessErr := s.ValidateAccessToken(ctx, accessToken)
		if accessErr == nil && accessUser != tok.userID {
			return "", ErrSessionInvalid
		}
		if accessErr != nil && !errors.Is(accessErr, ErrSessionInvalid) &&
			!errors.Is(accessErr, ErrSessionRevoked) && !errors.Is(accessErr, ErrSessionExpired) {
			return "", accessErr
		}
	}
	if tok.legacy {
		return tok.userID, s.store.RevokeLegacySessionByID(ctx, tok.id, reasonRevoked)
	}
	return tok.userID, s.store.RevokeTokenFamily(ctx, tok.familyID, reasonRevoked)
}

// RevokeUserSessions revokes every current and legacy session for a user.
func (s *Service) RevokeUserSessions(ctx context.Context, userID string) error {
	return s.store.RevokeUserSessions(ctx, userID, reasonRevoked)
}

// RevokeSessionByID resolves a family id, token row id or legacy session id and
// revokes that logical session in both session tables.
func (s *Service) RevokeSessionByID(ctx context.Context, sessionID string) error {
	return s.store.RevokeSessionByID(ctx, sessionID, reasonRevoked)
}

// ValidateAccessToken resolves an access token to its user for gateways.
func (s *Service) ValidateAccessToken(ctx context.Context, accessToken string) (userID string, err error) {
	tok, err := s.store.GetSessionToken(ctx, sha256Hex(accessToken))
	if err != nil {
		return "", err
	}
	if tok.kind != tokenKindAccess {
		return "", ErrSessionInvalid
	}
	if tok.revokedAt != nil {
		return "", ErrSessionRevoked
	}
	if !tok.expiresAt.After(s.now()) {
		return "", ErrSessionExpired
	}
	return tok.userID, nil
}

// Authenticate resolves an access token to its tenant and user.
func (s *Service) Authenticate(ctx context.Context, accessToken string) (tenantID, userID string, err error) {
	userID, err = s.ValidateAccessToken(ctx, accessToken)
	if err != nil {
		return "", "", err
	}
	tenantID, err = s.store.GetUserTenant(ctx, userID)
	if err != nil {
		return "", "", err
	}
	return tenantID, userID, nil
}

// issueTokens creates one access and one refresh row. An empty familyID starts
// a new rotation family.
func (s *Service) issueTokens(ctx context.Context, exec tokenExecer, userID, familyID string, rotatedFrom *string) (accessToken, refreshToken string, err error) {
	if familyID == "" {
		familyID = ulid.Make().String()
	}
	accessToken, err = randomToken()
	if err != nil {
		return "", "", err
	}
	refreshToken, err = randomToken()
	if err != nil {
		return "", "", err
	}
	now := s.now()
	if err := insertSessionToken(ctx, exec, userID, familyID, accessToken, tokenKindAccess, now.Add(accessTTL), nil); err != nil {
		return "", "", err
	}
	if err := insertSessionToken(ctx, exec, userID, familyID, refreshToken, tokenKindRefresh, now.Add(refreshTTL), rotatedFrom); err != nil {
		return "", "", err
	}
	return accessToken, refreshToken, nil
}

func insertSessionToken(ctx context.Context, exec tokenExecer, userID, familyID, token string, kind int16, expiresAt time.Time, rotatedFrom *string) error {
	hash := sha256.Sum256([]byte(token))
	if _, err := exec.Exec(ctx, `
		INSERT INTO session_tokens (id, token_hash, user_id, family_id, kind, expires_at, rotated_from)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		ulid.Make().String(), hash[:], userID, familyID, kind, expiresAt, rotatedFrom); err != nil {
		return fmt.Errorf("auth: insert session token: %w", err)
	}
	return nil
}

// GetSessionToken looks a token up by SHA-256 hash. Unknown tokens return
// ErrSessionInvalid so callers cannot distinguish them from malformed ones.
func (s *Store) GetSessionToken(ctx context.Context, hash []byte) (sessionToken, error) {
	var tok sessionToken
	err := s.pool.QueryRow(ctx, `
		SELECT id, user_id, family_id, kind, expires_at, revoked_at, revoke_reason
		FROM session_tokens WHERE token_hash = $1`, hash).
		Scan(&tok.id, &tok.userID, &tok.familyID, &tok.kind, &tok.expiresAt, &tok.revokedAt, &tok.revokeReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return sessionToken{}, ErrSessionInvalid
	}
	if err != nil {
		return sessionToken{}, fmt.Errorf("auth: get session token: %w", err)
	}
	return tok, nil
}

// GetLegacySessionToken looks up a refresh token in the legacy sessions table.
func (s *Store) GetLegacySessionToken(ctx context.Context, hash []byte) (sessionToken, error) {
	var tok sessionToken
	err := s.pool.QueryRow(ctx, `
		SELECT id, user_id, family_id, expires_at, revoked_at, revoke_reason
		FROM sessions WHERE refresh_hash = $1`, hash).
		Scan(&tok.id, &tok.userID, &tok.familyID, &tok.expiresAt, &tok.revokedAt, &tok.revokeReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return sessionToken{}, ErrSessionInvalid
	}
	if err != nil {
		return sessionToken{}, fmt.Errorf("auth: get legacy session token: %w", err)
	}
	tok.kind = tokenKindRefresh
	tok.legacy = true
	return tok, nil
}

// RevokeLegacySessionByID revokes one legacy session row.
func (s *Store) RevokeLegacySessionByID(ctx context.Context, id, reason string) error {
	if _, err := s.pool.Exec(ctx, `
		UPDATE sessions SET revoked_at = now(), revoke_reason = $2
		WHERE id = $1 AND revoked_at IS NULL`, id, reason); err != nil {
		return fmt.Errorf("auth: revoke legacy session: %w", err)
	}
	return nil
}

// RevokeTokenByID revokes a single token row.
func (s *Store) RevokeTokenByID(ctx context.Context, id, reason string) error {
	if _, err := s.pool.Exec(ctx, `
		UPDATE session_tokens SET revoked_at = now(), revoke_reason = $2
		WHERE id = $1 AND revoked_at IS NULL`, id, reason); err != nil {
		return fmt.Errorf("auth: revoke token: %w", err)
	}
	return nil
}

// RevokeTokenFamily revokes every live token in a rotation family.
func (s *Store) RevokeTokenFamily(ctx context.Context, familyID, reason string) error {
	if _, err := s.pool.Exec(ctx, `
		UPDATE session_tokens SET revoked_at = now(), revoke_reason = $2
		WHERE family_id = $1 AND revoked_at IS NULL`, familyID, reason); err != nil {
		return fmt.Errorf("auth: revoke token family: %w", err)
	}
	return nil
}

// RevokeUserSessions atomically revokes all token and legacy session rows.
func (s *Store) RevokeUserSessions(ctx context.Context, userID, reason string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("auth: begin revoke user sessions: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		UPDATE session_tokens SET revoked_at = now(), revoke_reason = $2
		WHERE user_id = $1 AND revoked_at IS NULL`, userID, reason); err != nil {
		return fmt.Errorf("auth: revoke user tokens: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE sessions SET revoked_at = now(), revoke_reason = $2
		WHERE user_id = $1 AND revoked_at IS NULL`, userID, reason); err != nil {
		return fmt.Errorf("auth: revoke user legacy sessions: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("auth: commit revoke user sessions: %w", err)
	}
	return nil
}

// RevokeSessionByID atomically revokes a logical session in both tables.
func (s *Store) RevokeSessionByID(ctx context.Context, sessionID, reason string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("auth: begin revoke session: %w", err)
	}
	defer tx.Rollback(ctx)
	var familyID string
	err = tx.QueryRow(ctx, `
		SELECT family_id FROM session_tokens
		WHERE family_id = $1 OR id = $1 LIMIT 1`, sessionID).Scan(&familyID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `
			SELECT family_id FROM sessions
			WHERE family_id = $1 OR id = $1 LIMIT 1`, sessionID).Scan(&familyID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("auth: resolve session id: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE session_tokens SET revoked_at = now(), revoke_reason = $2
		WHERE family_id = $1 AND revoked_at IS NULL`, familyID, reason); err != nil {
		return fmt.Errorf("auth: revoke session tokens: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE sessions SET revoked_at = now(), revoke_reason = $2
		WHERE family_id = $1 AND revoked_at IS NULL`, familyID, reason); err != nil {
		return fmt.Errorf("auth: revoke session legacy rows: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("auth: commit revoke session: %w", err)
	}
	return nil
}
