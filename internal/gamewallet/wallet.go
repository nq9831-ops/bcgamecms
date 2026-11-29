// Package gamewallet defines the money-movement port used by self-operated
// games and provides an idempotent ledger-backed implementation.
package gamewallet

import (
	"context"
	"errors"
	"fmt"

	"bcgame/internal/ledger"
)

// Wallet moves money through idempotent, reference-addressed operations.
// Implementations must treat a repeated reference with the same parameters as
// success and must reject reusing a reference for different parameters.
type Wallet interface {
	Freeze(ctx context.Context, tenantID, userID, currency string, amountMinor int64, reference string) error
	Settle(ctx context.Context, tenantID, userID, currency string, stakeMinor, payoutMinor int64, reference string) error
	Refund(ctx context.Context, tenantID, userID, currency string, amountMinor int64, reference string) error
}

// FreezeReader is the recovery port for a freeze whose response was lost.
// FreezePosted must report only committed journals, never merely claimed ones.
// Wallets without this port cannot be reconciled automatically and fail closed.
type FreezeReader interface {
	FreezePosted(ctx context.Context, reference string) (bool, error)
}

// RefundReader reconciles a refund whose response or local claim commit was
// lost. Activation must not place a bet whose freeze already has a refund journal.
type RefundReader interface {
	RefundPosted(ctx context.Context, reference string) (bool, error)
}

// LedgerWallet adapts ledger.Store to Wallet. Journal numbers are the
// idempotency boundary, so a crash after Post commits but before the caller
// records success is safely replayed.
type LedgerWallet struct {
	ledger *ledger.Store
}

func NewLedgerWallet(store *ledger.Store) *LedgerWallet {
	return &LedgerWallet{ledger: store}
}

func (w *LedgerWallet) Freeze(ctx context.Context, tenantID, userID, currency string, amountMinor int64, reference string) error {
	if w == nil || w.ledger == nil {
		return errors.New("gamewallet: ledger is not configured")
	}
	if err := validateWalletInput(tenantID, userID, currency, amountMinor, reference); err != nil {
		return err
	}
	walletID, err := w.ledger.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return fmt.Errorf("gamewallet: freeze wallet: %w", err)
	}
	return w.post(ctx, ledger.PostParams{
		TenantID: tenantID, JournalNo: reference, BizType: "bet", BizRef: reference, Currency: currency,
		OperatorType: 2, OperatorID: userID,
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 1, Direction: "D", Amount: amountMinor},
			{AccountID: walletID, Bucket: 2, Direction: "C", Amount: amountMinor},
		},
	})
}

func (w *LedgerWallet) FreezePosted(ctx context.Context, reference string) (bool, error) {
	if w == nil || w.ledger == nil {
		return false, errors.New("gamewallet: ledger is not configured")
	}
	if reference == "" {
		return false, errors.New("gamewallet: reference is required")
	}
	return w.ledger.JournalExists(ctx, reference)
}

func (w *LedgerWallet) RefundPosted(ctx context.Context, reference string) (bool, error) {
	if w == nil || w.ledger == nil {
		return false, errors.New("gamewallet: ledger is not configured")
	}
	if reference == "" {
		return false, errors.New("gamewallet: reference is required")
	}
	return w.ledger.JournalExists(ctx, reference)
}

func (w *LedgerWallet) Settle(ctx context.Context, tenantID, userID, currency string, stakeMinor, payoutMinor int64, reference string) error {
	if w == nil || w.ledger == nil {
		return errors.New("gamewallet: ledger is not configured")
	}
	if err := validateWalletInput(tenantID, userID, currency, stakeMinor, reference); err != nil {
		return err
	}
	if payoutMinor < 0 {
		return errors.New("gamewallet: payout must be non-negative")
	}
	walletID, err := w.ledger.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return fmt.Errorf("gamewallet: settle wallet: %w", err)
	}
	entries := []ledger.Entry{{AccountID: walletID, Bucket: 2, Direction: "D", Amount: stakeMinor}}
	if payoutMinor > 0 {
		entries = append(entries, ledger.Entry{AccountID: walletID, Bucket: 1, Direction: "C", Amount: payoutMinor})
	}
	revenueAmount := stakeMinor - payoutMinor
	if revenueAmount > 0 {
		revenueID, err := w.ledger.EnsurePlatformAccount(ctx, tenantID, "PLATFORM_REVENUE", currency)
		if err != nil {
			return fmt.Errorf("gamewallet: settle revenue: %w", err)
		}
		entries = append(entries, ledger.Entry{AccountID: revenueID, Bucket: 1, Direction: "C", Amount: revenueAmount})
	} else if revenueAmount < 0 {
		revenueID, err := w.ledger.EnsurePlatformAccount(ctx, tenantID, "PLATFORM_REVENUE", currency)
		if err != nil {
			return fmt.Errorf("gamewallet: settle revenue: %w", err)
		}
		entries = append(entries, ledger.Entry{AccountID: revenueID, Bucket: 1, Direction: "D", Amount: -revenueAmount})
	}
	return w.post(ctx, ledger.PostParams{
		TenantID: tenantID, JournalNo: reference, BizType: "payout", BizRef: reference, Currency: currency,
		OperatorType: 1, OperatorID: "system", Entries: entries,
	})
}

func (w *LedgerWallet) Refund(ctx context.Context, tenantID, userID, currency string, amountMinor int64, reference string) error {
	if w == nil || w.ledger == nil {
		return errors.New("gamewallet: ledger is not configured")
	}
	if err := validateWalletInput(tenantID, userID, currency, amountMinor, reference); err != nil {
		return err
	}
	walletID, err := w.ledger.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return fmt.Errorf("gamewallet: refund wallet: %w", err)
	}
	return w.post(ctx, ledger.PostParams{
		TenantID: tenantID, JournalNo: reference, BizType: "refund", BizRef: reference, Currency: currency,
		OperatorType: 1, OperatorID: "system",
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 2, Direction: "D", Amount: amountMinor},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: amountMinor},
		},
	})
}

func (w *LedgerWallet) post(ctx context.Context, params ledger.PostParams) error {
	if w == nil || w.ledger == nil {
		return errors.New("gamewallet: ledger is not configured")
	}
	exists, err := w.ledger.JournalExists(ctx, params.JournalNo)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	if _, err := w.ledger.Post(ctx, params); err != nil {
		// Post may have committed before returning a network-level error.
		exists, checkErr := w.ledger.JournalExists(ctx, params.JournalNo)
		if checkErr != nil {
			return fmt.Errorf("gamewallet: post %s: %v (journal state unknown: %w)", params.JournalNo, err, checkErr)
		}
		if exists {
			return nil
		}
		return err
	}
	return nil
}

func validateWalletInput(tenantID, userID, currency string, amountMinor int64, reference string) error {
	if tenantID == "" || userID == "" || currency == "" || reference == "" {
		return errors.New("gamewallet: tenant, user, currency and reference are required")
	}
	if amountMinor <= 0 {
		return errors.New("gamewallet: amount must be positive")
	}
	return nil
}
