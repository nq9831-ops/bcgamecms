// Package deposit implements the M1 deposit-order slice. CreateDepositOrder
// writes a status=1 (待支付) deposit_order and is idempotent on
// (tenant_id, idempotency_key).
package deposit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

// Hooks carries cross-domain side effects that accompany a successful credit.
// Credited runs after the order reaches status 4 and is also re-run by duplicate
// callbacks and retry sweeps, so implementations must be idempotent per order.
type Hooks struct {
	Credited func(ctx context.Context, tenantID, userID, currency, orderID string, creditMinor int64) error
}

// CreatePolicy gates new deposit orders. The responsible-gambling service
// satisfies it; it runs after idempotent replay resolution and before the row
// insert so a blocked deposit leaves no trace.
type CreatePolicy interface {
	CheckDeposit(ctx context.Context, tenantID, userID, currency string, amountMinor int64) error
}

type Store struct {
	pool   *pgxpool.Pool
	hooks  Hooks
	policy CreatePolicy
}

var ErrIdempotencyConflict = errors.New("deposit: idempotency key payload conflict")

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// NewStoreWithHooks returns a Store that also runs the given credit hooks.
// nil funcs are ignored.
func NewStoreWithHooks(pool *pgxpool.Pool, hooks Hooks) *Store {
	return &Store{pool: pool, hooks: hooks}
}

// WithCreatePolicy installs the responsible-gambling gate used for new orders.
// Replays of an existing idempotency key bypass it.
func (s *Store) WithCreatePolicy(p CreatePolicy) *Store {
	s.policy = p
	return s
}

func (s *Store) notifyCredited(ctx context.Context, tenantID, userID, currency, orderID string, creditMinor int64) error {
	if s.hooks.Credited == nil {
		return nil
	}
	if err := s.hooks.Credited(ctx, tenantID, userID, currency, orderID, creditMinor); err != nil {
		return fmt.Errorf("deposit: credit hook for order %s: %w", orderID, err)
	}
	return nil
}

// CreateDepositOrder idempotently creates a pending (status=1) deposit order.
// Repeating the call for the same (tenant_id, idempotency_key) returns the
// original order id without writing a new row. amountMinor must be positive
// and channelID must reference an existing payment_channels row.
func (s *Store) CreateDepositOrder(ctx context.Context, tenantID, userID, channelID, currency string, amountMinor int64, idempotencyKey string) (string, error) {
	if amountMinor <= 0 {
		return "", errors.New("deposit: amount_minor must be positive")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("deposit: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	loadExisting := func() (string, error) {
		var existingID, existingUser, existingChannel, existingCurrency string
		var existingAmount int64
		err := tx.QueryRow(ctx, `
			SELECT id, user_id, channel_id, currency, amount_minor FROM deposit_orders
			WHERE tenant_id = $1 AND idempotency_key = $2`,
			tenantID, idempotencyKey).Scan(&existingID, &existingUser, &existingChannel, &existingCurrency, &existingAmount)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", pgx.ErrNoRows
		}
		if err != nil {
			return "", fmt.Errorf("deposit: find existing order: %w", err)
		}
		if existingUser != userID || existingChannel != channelID || existingCurrency != currency || existingAmount != amountMinor {
			return "", ErrIdempotencyConflict
		}
		return existingID, nil
	}

	// Resolve an existing key before validating the new body so every changed
	// payload, including a now-missing channel, is reported as a conflict.
	existingID, err := loadExisting()
	if err == nil {
		if err := tx.Commit(ctx); err != nil {
			return "", fmt.Errorf("deposit: commit: %w", err)
		}
		return existingID, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}

	var channelTenant, channelCurrency string
	var channelStatus int16
	var minMinor, maxMinor int64
	if err := tx.QueryRow(ctx, `
		SELECT tenant_id, currency, status, min_minor, max_minor
		FROM payment_channels WHERE id = $1 FOR UPDATE`,
		channelID).Scan(&channelTenant, &channelCurrency, &channelStatus, &minMinor, &maxMinor); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("deposit: channel %q not found", channelID)
		}
		return "", fmt.Errorf("deposit: check channel: %w", err)
	}
	if channelTenant != tenantID {
		return "", errors.New("deposit: channel does not belong to tenant")
	}
	if channelCurrency != currency {
		return "", errors.New("deposit: channel currency mismatch")
	}
	if channelStatus != 1 {
		return "", errors.New("deposit: channel is not enabled")
	}
	if amountMinor < minMinor || amountMinor > maxMinor {
		return "", errors.New("deposit: amount is outside channel limits")
	}

	// A same-key retry returned above, so only genuinely new orders are gated.
	if s.policy != nil {
		if err := s.policy.CheckDeposit(ctx, tenantID, userID, currency, amountMinor); err != nil {
			return "", err
		}
	}

	id := ulid.Make().String()
	tag, err := tx.Exec(ctx, `
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, currency, status, idempotency_key, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, 1, $7, now() + interval '15 minutes')
		ON CONFLICT (tenant_id, idempotency_key) DO NOTHING`,
		id, tenantID, userID, channelID, amountMinor, currency, idempotencyKey)
	if err != nil {
		return "", fmt.Errorf("deposit: insert order: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// A concurrent duplicate won the claim; adopt it only for the same payload.
		existingID, err := loadExisting()
		if err != nil {
			return "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return "", fmt.Errorf("deposit: commit: %w", err)
		}
		return existingID, nil
	}

	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("deposit: commit: %w", err)
	}
	return id, nil
}
