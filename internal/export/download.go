package export

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// IssueToken hands out a one-time download token for a rendered job. The token
// is jobID|tenant|expiry|HMAC-SHA256(payload, SigningKey); it embeds LinkTTL
// and mirrors the expiry into expires_at so revocation stays possible.
func (s *Store) IssueToken(ctx context.Context, tenantID, jobID string) (string, time.Time, error) {
	job, err := s.Get(ctx, tenantID, jobID)
	if err != nil {
		return "", time.Time{}, err
	}
	if job.Status != JobReady || job.FileID == nil {
		return "", time.Time{}, &Violation{Code: "EXP_NOT_APPROVED", HTTPStatus: 409, Detail: "export not rendered"}
	}
	expires := time.Now().UTC().Add(s.cfg.LinkTTL)
	payload := jobID + "|" + tenantID + "|" + expires.Format(time.RFC3339)
	mac := hmac.New(sha256.New, s.cfg.SigningKey)
	_, _ = mac.Write([]byte(payload))
	token := payload + "|" + hex.EncodeToString(mac.Sum(nil))
	if _, err := s.pool.Exec(ctx, fmt.Sprintf(`UPDATE %s SET expires_at=$1 WHERE id=$2`, s.tables.jobs), expires, jobID); err != nil {
		return "", time.Time{}, err
	}
	return token, expires, nil
}

// ConsumeToken validates the HMAC, the embedded tenant and expiry, then claims
// the download under a FOR UPDATE row lock so the token is usable exactly once.
// A tampered or foreign token answers EXP_TOKEN_INVALID, a lapsed one
// EXP_TOKEN_EXPIRED and a replayed one EXP_TOKEN_USED, all 403.
func (s *Store) ConsumeToken(ctx context.Context, tenantID, token string) (io.ReadCloser, error) {
	parts := strings.Split(token, "|")
	if len(parts) != 4 {
		return nil, &Violation{Code: "EXP_TOKEN_INVALID", HTTPStatus: 403}
	}
	jobID, tokenTenant, expiresRaw, signature := parts[0], parts[1], parts[2], parts[3]
	if tokenTenant != tenantID {
		return nil, &Violation{Code: "EXP_TOKEN_INVALID", HTTPStatus: 403}
	}
	mac := hmac.New(sha256.New, s.cfg.SigningKey)
	_, _ = mac.Write([]byte(jobID + "|" + tokenTenant + "|" + expiresRaw))
	expected := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expected), []byte(signature)) {
		return nil, &Violation{Code: "EXP_TOKEN_INVALID", HTTPStatus: 403}
	}
	expires, err := time.Parse(time.RFC3339, expiresRaw)
	if err != nil {
		return nil, &Violation{Code: "EXP_TOKEN_INVALID", HTTPStatus: 403}
	}
	if time.Now().UTC().After(expires) {
		return nil, &Violation{Code: "EXP_TOKEN_EXPIRED", HTTPStatus: 403}
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var fileID string
	var consumed bool
	var dbExpires *time.Time
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT file_id, consumed_at IS NOT NULL, expires_at FROM %s
		WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, s.tables.jobs), jobID, tenantID).Scan(&fileID, &consumed, &dbExpires)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &Violation{Code: "EXP_TOKEN_INVALID", HTTPStatus: 403}
	}
	if err != nil {
		return nil, err
	}
	if consumed {
		return nil, &Violation{Code: "EXP_TOKEN_USED", HTTPStatus: 403}
	}
	if dbExpires != nil && time.Now().UTC().After(*dbExpires) {
		return nil, &Violation{Code: "EXP_TOKEN_EXPIRED", HTTPStatus: 403}
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET consumed_at=now(), status=$1 WHERE id=$2`, s.tables.jobs),
		JobConsumed, jobID); err != nil {
		return nil, err
	}
	if s.files == nil {
		return nil, errors.New("export: file store not configured")
	}
	rc, err := s.files.Open(ctx, fileID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		_ = rc.Close()
		return nil, err
	}
	return rc, nil
}
