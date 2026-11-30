// Package withdraw implements the M1 withdrawal slice: create a withdrawal
// order and freeze the funds. Refund (unfreeze) is in refund.go.
package withdraw

import (
	"context"
	"errors"
	"fmt"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

type Store struct {
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// basisPoints is the scale for rates expressed in hundredths of a percent.
const basisPoints = 10_000

var ErrIdempotencyConflict = errors.New("withdraw: idempotency key payload conflict")
var ErrWithdrawMethodNotFound = errors.New("withdraw: method not found or unavailable")

func (s *Store) existingWithdrawalPayload(ctx context.Context, tenantID, idempotencyKey, userID, payeeID, currency string, amountMinor int64, methodID string) (string, int16, int64, error) {
	var orderID, existingUser, existingPayee, existingCurrency string
	var existingMethodID *string
	var status int16
	var existingAmount, existingFee int64
	err := s.pool.QueryRow(ctx, `
		SELECT id, status, user_id, payee_id, currency, amount_minor, fee_minor, method_id
		FROM withdrawal_orders WHERE tenant_id=$1 AND idempotency_key=$2`,
		tenantID, idempotencyKey).Scan(&orderID, &status, &existingUser, &existingPayee, &existingCurrency, &existingAmount, &existingFee, &existingMethodID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, 0, pgx.ErrNoRows
	}
	if err != nil {
		return "", 0, 0, fmt.Errorf("withdraw: find existing: %w", err)
	}
	if existingUser != userID || existingPayee != payeeID || existingCurrency != currency || existingAmount != amountMinor {
		return "", 0, 0, ErrIdempotencyConflict
	}
	if existingMethodID != nil && *existingMethodID != "" && methodID != "" && *existingMethodID != methodID {
		return "", 0, 0, ErrIdempotencyConflict
	}
	return orderID, status, existingFee, nil
}

func (s *Store) existingWithdrawal(ctx context.Context, tenantID, idempotencyKey, userID, payeeID, currency string, amountMinor, feeMinor int64, methodID string) (string, int16, error) {
	orderID, status, existingFee, err := s.existingWithdrawalPayload(ctx, tenantID, idempotencyKey, userID, payeeID, currency, amountMinor, methodID)
	if err != nil {
		return "", 0, err
	}
	if existingFee != feeMinor {
		return "", 0, ErrIdempotencyConflict
	}
	return orderID, status, nil
}

func (s *Store) FindWithdrawalByIdempotencyKey(ctx context.Context, tenantID, idempotencyKey, userID, payeeID, methodID, currency string, amountMinor int64) (string, int16, int64, bool, error) {
	orderID, status, existingFee, err := s.existingWithdrawalPayload(ctx, tenantID, idempotencyKey, userID, payeeID, currency, amountMinor, methodID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, 0, false, nil
	}
	if err != nil {
		return "", 0, 0, false, err
	}
	return orderID, status, existingFee, true, nil
}

// ResumeWithdrawalFreeze replays the freeze step for a claimed order whose
// previous attempt died before the freeze committed. ensureFreeze serializes
// on the claim row, so replaying a completed freeze is a no-op.
func (s *Store) ResumeWithdrawalFreeze(ctx context.Context, lg *ledger.Store, tenantID, orderID, userID, currency string, amountMinor int64) error {
	_, err := s.ensureFreeze(ctx, lg, tenantID, orderID, userID, currency, amountMinor)
	return err
}

// CreateWithdrawalOrder creates a pending (status=1) withdrawal order and
// freezes amountMinor from available into frozen (13 号 WDR-001/002).
//
// The order row and the ledger freeze live in different schemas (ADR-002), so
// creation runs as a two-step saga: the order row commits first as the local
// claim, then the freeze posts under journal number "withdraw:<order_id>".
// Repeating the call for the same (tenant, idempotency_key) returns the
// original order and resumes the freeze if a previous attempt died between
// claim and freeze. A freeze that provably never committed removes the claim
// (WDR-002: 冻结失败 → 不创建单); if the ledger journal exists despite an error
// response, the freeze is treated as committed and the order is kept.
func (s *Store) CreateWithdrawalOrder(ctx context.Context, lg *ledger.Store, tenantID, userID, payeeID, currency string, amountMinor, feeMinor int64, idempotencyKey string) (string, error) {
	return s.createWithdrawalOrder(ctx, lg, tenantID, userID, payeeID, "", currency, amountMinor, feeMinor, idempotencyKey)
}

// CreateWithdrawalOrderWithMethod validates the tenant's enabled withdrawal
// product and derives the fee from its server-side configuration.
func (s *Store) CreateWithdrawalOrderWithMethod(ctx context.Context, lg *ledger.Store, tenantID, userID, payeeID, methodID, currency string, amountMinor int64, idempotencyKey string) (string, int64, error) {
	// Resolve a replay before consulting current method configuration. Limits,
	// availability and fees may change after the original order was created;
	// they must not change that order's idempotent response. The common create
	// path still revalidates the payee and resumes an unfinished freeze.
	orderID, _, existingFee, err := s.existingWithdrawalPayload(ctx, tenantID, idempotencyKey, userID, payeeID, currency, amountMinor, methodID)
	if err == nil {
		orderID, err = s.createWithdrawalOrder(ctx, lg, tenantID, userID, payeeID, methodID, currency, amountMinor, existingFee, idempotencyKey)
		return orderID, existingFee, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", 0, err
	}

	feeMinor, err := s.QuoteWithdrawalMethodForPayee(ctx, tenantID, methodID, payeeID, currency, amountMinor)
	if err != nil {
		return "", 0, err
	}
	orderID, err = s.createWithdrawalOrder(ctx, lg, tenantID, userID, payeeID, methodID, currency, amountMinor, feeMinor, idempotencyKey)
	return orderID, feeMinor, err
}

func (s *Store) QuoteWithdrawalMethodForPayee(ctx context.Context, tenantID, methodID, payeeID, currency string, amountMinor int64) (int64, error) {
	var methodCurrency, methodKind string
	var status int16
	var minMinor, maxMinor, fixedFee int64
	var feeBP int
	if err := s.pool.QueryRow(ctx, `
		SELECT method, currency, status, min_minor, max_minor, fee_bp, fee_minor
		FROM withdraw_methods WHERE id=$1 AND tenant_id=$2`, methodID, tenantID).
		Scan(&methodKind, &methodCurrency, &status, &minMinor, &maxMinor, &feeBP, &fixedFee); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrWithdrawMethodNotFound
		}
		return 0, fmt.Errorf("withdraw: load method: %w", err)
	}
	if status != 1 || methodCurrency != currency {
		return 0, ErrWithdrawMethodNotFound
	}
	if amountMinor < minMinor || amountMinor > maxMinor {
		return 0, errors.New("withdraw: amount is outside method limits")
	}
	percentageFee := amountMinor/basisPoints*int64(feeBP) + amountMinor%basisPoints*int64(feeBP)/basisPoints
	if fixedFee >= amountMinor || percentageFee > amountMinor-fixedFee {
		return 0, errors.New("withdraw: configured fee must be less than amount")
	}
	var payeeMethod string
	if err := s.pool.QueryRow(ctx, `SELECT method FROM payee_accounts WHERE id=$1 AND tenant_id=$2`, payeeID, tenantID).Scan(&payeeMethod); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrPayeeNotFound
		}
		return 0, fmt.Errorf("withdraw: load payee method: %w", err)
	}
	if payeeMethod != methodKind {
		return 0, ErrWithdrawMethodNotFound
	}
	return percentageFee + fixedFee, nil
}

func (s *Store) createWithdrawalOrder(ctx context.Context, lg *ledger.Store, tenantID, userID, payeeID, methodID, currency string, amountMinor, feeMinor int64, idempotencyKey string) (string, error) {
	if amountMinor <= 0 {
		return "", errors.New("withdraw: amount_minor must be positive")
	}
	if feeMinor >= amountMinor {
		return "", errors.New("withdraw: fee must be less than amount")
	}

	// Validate every attempt, including idempotent retries: a previously valid
	// payee may have been deleted or its verification may have been revoked.
	var verified bool
	err := s.pool.QueryRow(ctx, `
		SELECT verified FROM payee_accounts
		WHERE id = $1 AND tenant_id = $2 AND user_id = $3 AND status = 1`,
		payeeID, tenantID, userID).Scan(&verified)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrPayeeNotFound
	}
	if err != nil {
		return "", fmt.Errorf("withdraw: payee: %w", err)
	}
	if !verified {
		return "", ErrPayeeNotFound
	}

	// Fast path: the key already owns an order with the same payload.
	orderID, status, err := s.existingWithdrawal(ctx, tenantID, idempotencyKey, userID, payeeID, currency, amountMinor, feeMinor, methodID)
	switch {
	case err == nil:
		if status != 1 {
			return orderID, nil
		}
		return s.ensureFreeze(ctx, lg, tenantID, orderID, userID, currency, amountMinor)
	case !errors.Is(err, pgx.ErrNoRows):
		return "", err
	}

	// Local claim: the order row must exist before the freeze so a committed
	// freeze can never be left without an order to reference it.
	orderID = ulid.Make().String()
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO withdrawal_orders (id, tenant_id, user_id, payee_id, method_id, amount_minor, fee_minor, currency, status, idempotency_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, $9)
		ON CONFLICT (tenant_id, idempotency_key) DO NOTHING`,
		orderID, tenantID, userID, payeeID, methodID, amountMinor, feeMinor, currency, idempotencyKey)
	if err != nil {
		return "", fmt.Errorf("withdraw: claim order: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// A concurrent duplicate won the claim; adopt it only for the same payload.
		orderID, status, err = s.existingWithdrawal(ctx, tenantID, idempotencyKey, userID, payeeID, currency, amountMinor, feeMinor, methodID)
		if err != nil {
			return "", err
		}
		if status != 1 {
			return orderID, nil
		}
	}
	return s.ensureFreeze(ctx, lg, tenantID, orderID, userID, currency, amountMinor)
}

// ensureFreeze locks the claimed order row and freezes the funds unless the
// freeze journal already committed. The row lock serializes concurrent
// retries of the same order so only one attempt resolves the freeze.
func (s *Store) ensureFreeze(ctx context.Context, lg *ledger.Store, tenantID, orderID, userID, currency string, amountMinor int64) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("withdraw: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	var status int16
	if err := tx.QueryRow(ctx, `
		SELECT status FROM withdrawal_orders
		WHERE id = $1 AND tenant_id = $2 FOR UPDATE`,
		orderID, tenantID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errors.New("withdraw: claim removed by a concurrent attempt, retry")
		}
		return "", fmt.Errorf("withdraw: lock claim: %w", err)
	}
	if status != 1 {
		if err := tx.Commit(ctx); err != nil {
			return "", fmt.Errorf("withdraw: commit: %w", err)
		}
		return orderID, nil
	}

	frozen, err := lg.JournalExists(ctx, "withdraw:"+orderID)
	if err != nil {
		// Cannot prove the freeze is absent, so keep the claim; a later retry
		// with the same key resolves it. Deleting here could orphan a freeze.
		return "", fmt.Errorf("withdraw: check freeze state: %w", err)
	}
	if frozen {
		if err := tx.Commit(ctx); err != nil {
			return "", fmt.Errorf("withdraw: commit: %w", err)
		}
		return orderID, nil
	}

	// abandon removes the claim when no freeze committed. The journal re-check
	// resolves the ambiguous case where Post errored after committing.
	abandon := func(cause error) (string, error) {
		if f, ferr := lg.JournalExists(ctx, "withdraw:"+orderID); ferr == nil && f {
			if cerr := tx.Commit(ctx); cerr != nil {
				return "", fmt.Errorf("withdraw: %v (and commit failed: %v)", cause, cerr)
			}
			return orderID, nil
		}
		if _, derr := tx.Exec(ctx, `DELETE FROM withdrawal_orders WHERE id = $1`, orderID); derr != nil {
			return "", fmt.Errorf("withdraw: %v (and cleanup failed: %v)", cause, derr)
		}
		if cerr := tx.Commit(ctx); cerr != nil {
			return "", fmt.Errorf("withdraw: %v (and cleanup commit failed: %v)", cause, cerr)
		}
		return "", cause
	}

	walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return abandon(fmt.Errorf("withdraw: ensure wallet: %w", err))
	}
	// Advisory precheck; the ledger's non-negative balance trigger is the
	// authoritative guard against races between concurrent withdrawals.
	available, _, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		return abandon(fmt.Errorf("withdraw: balance: %w", err))
	}
	if available < amountMinor {
		return abandon(errors.New("withdraw: insufficient balance"))
	}

	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID:     tenantID,
		JournalNo:    "withdraw:" + orderID,
		BizType:      "withdraw",
		BizRef:       orderID,
		Currency:     currency,
		OperatorType: 2,
		OperatorID:   userID,
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 1, Direction: "D", Amount: amountMinor}, // available down
			{AccountID: walletID, Bucket: 2, Direction: "C", Amount: amountMinor}, // frozen up
		},
	}); err != nil {
		return abandon(fmt.Errorf("withdraw: freeze: %w", err))
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("withdraw: commit claim: %w", err)
	}
	return orderID, nil
}
