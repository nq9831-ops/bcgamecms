package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	ErrRegistrationConflict   = errors.New("auth: registration idempotency payload conflict")
	ErrRegistrationInProgress = errors.New("auth: registration is still in progress")
)

type RegistrationIdempotencyRecord struct {
	RequestHash string
	UserID      string
}

func (s *Store) ClaimRegistration(ctx context.Context, tenantID, key, requestHash string) (bool, RegistrationIdempotencyRecord, error) {
	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO `+s.table("registration_idempotency")+`
			(tenant_id,idempotency_key,request_hash,status,expires_at)
		VALUES ($1,$2,$3,1,$4)
		ON CONFLICT (tenant_id,idempotency_key) DO NOTHING`, tenantID, key, requestHash, expiresAt)
	if err != nil {
		return false, RegistrationIdempotencyRecord{}, fmt.Errorf("auth: claim registration: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return true, RegistrationIdempotencyRecord{RequestHash: requestHash}, nil
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		var record RegistrationIdempotencyRecord
		var userID *string
		var status int16
		var expiresAt time.Time
		err := s.pool.QueryRow(ctx, `
			SELECT request_hash,user_id,status,expires_at FROM `+s.table("registration_idempotency")+`
			WHERE tenant_id=$1 AND idempotency_key=$2`, tenantID, key).
			Scan(&record.RequestHash, &userID, &status, &expiresAt)
		if userID != nil {
			record.UserID = *userID
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return false, RegistrationIdempotencyRecord{}, fmt.Errorf("auth: registration claim disappeared")
		}
		if err != nil {
			return false, RegistrationIdempotencyRecord{}, fmt.Errorf("auth: load registration claim: %w", err)
		}
		if record.RequestHash != requestHash {
			return false, record, ErrRegistrationConflict
		}
		if expiresAt.Before(time.Now()) {
			tag, err := s.pool.Exec(ctx, `DELETE FROM `+s.table("registration_idempotency")+`
				WHERE tenant_id=$1 AND idempotency_key=$2 AND expires_at=$3 AND status=1 AND user_id IS NULL`, tenantID, key, expiresAt)
			if err != nil {
				return false, record, fmt.Errorf("auth: clear expired registration claim: %w", err)
			}
			if tag.RowsAffected() == 1 {
				return s.ClaimRegistration(ctx, tenantID, key, requestHash)
			}
			if record.UserID != "" {
				return false, record, nil
			}
			return false, record, ErrRegistrationInProgress
		}
		if status == 2 || (status == 1 && record.UserID != "") {
			return false, record, nil
		}
		if time.Now().After(deadline) {
			return false, record, ErrRegistrationInProgress
		}
		select {
		case <-ctx.Done():
			return false, record, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (s *Store) CompleteRegistration(ctx context.Context, tenantID, key, userID string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE `+s.table("registration_idempotency")+`
		SET user_id=$3,status=2,updated_at=now(),expires_at=now()+interval '24 hours'
		WHERE tenant_id=$1 AND idempotency_key=$2 AND status IN (1,2) AND (user_id IS NULL OR user_id=$3)`, tenantID, key, userID)
	if err != nil {
		return fmt.Errorf("auth: complete registration claim: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("auth: registration claim is not pending")
	}
	return nil
}

func (s *Store) AbandonRegistration(ctx context.Context, tenantID, key string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM `+s.table("registration_idempotency")+`
		WHERE tenant_id=$1 AND idempotency_key=$2 AND status=1`, tenantID, key)
	if err != nil {
		return fmt.Errorf("auth: abandon registration claim: %w", err)
	}
	return nil
}
