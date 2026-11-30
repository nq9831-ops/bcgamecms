package history

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultLimit = 50
	maxLimit     = 200
)

// ErrUnknownTransactionType indicates that the requested transaction filter is unsupported.
var ErrUnknownTransactionType = errors.New("history: unknown transaction type")

type unknownTransactionTypeError struct {
	transactionType string
}

func (e *unknownTransactionTypeError) Error() string {
	return fmt.Sprintf("history: unknown transaction type %q", e.transactionType)
}

func (e *unknownTransactionTypeError) Unwrap() error {
	return ErrUnknownTransactionType
}

// Store reads ledger, deposit, and withdrawal history from separate pools.
type Store struct {
	ledger, deposit, withdraw *pgxpool.Pool
}

// NewStore creates a history store using the three domain pools.
func NewStore(ledger, deposit, withdraw *pgxpool.Pool) *Store {
	return &Store{ledger: ledger, deposit: deposit, withdraw: withdraw}
}

// TxFilter narrows a wallet transaction query.
type TxFilter struct {
	Type, Cursor string
	Limit        int
}

// Transaction is a user wallet posting with its journal context.
type Transaction struct {
	ID                                           int64
	Type, Direction, JournalNo, BizRef, Currency string
	Memo                                         string
	AmountMinor                                  int64
	BalanceAfter                                 *int64
	CreatedAt                                    time.Time
}

// Page is a keyset-paginated result.
type Page[T any] struct {
	Items      []T
	NextCursor string
	HasMore    bool
}

// DepositOrder is a user-visible deposit order.
type DepositOrder struct {
	ID, ChannelID, Currency    string
	AmountMinor, CreditedMinor int64
	Status                     int16
	CreatedAt                  time.Time
}

// WithdrawalOrder is a user-visible withdrawal order.
type WithdrawalOrder struct {
	ID, PayeeID, Currency string
	AmountMinor, FeeMinor int64
	Status                int16
	CreatedAt             time.Time
}

var transactionTypes = map[string][]string{
	"deposit":    {"deposit", "deposit_manual_credit"},
	"withdraw":   {"withdraw"},
	"bet":        {"bet", "refund", "void"},
	"win":        {"payout"},
	"bonus":      {"bonus", "rebate"},
	"commission": {"commission"},
}

// ListTransactions returns wallet postings ordered by journal time and posting ID descending.
func (s *Store) ListTransactions(ctx context.Context, tenantID, userID, currency string, f TxFilter) (Page[Transaction], error) {
	page := Page[Transaction]{Items: make([]Transaction, 0)}
	args := []any{tenantID, userID, currency}
	where := `a.tenant_id=$1 AND a.user_id=$2 AND a.currency=$3 AND a.owner_type=1`
	if f.Type != "" {
		types, ok := transactionTypes[f.Type]
		if !ok {
			return page, &unknownTransactionTypeError{transactionType: f.Type}
		}
		args = append(args, types)
		where += fmt.Sprintf(" AND j.biz_type = ANY($%d)", len(args))
	}
	if f.Cursor != "" {
		at, rawID, err := decodeCursor(f.Cursor)
		if err != nil {
			return page, fmt.Errorf("history: invalid transaction cursor: %w", err)
		}
		id, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil || id < 0 {
			return page, errors.New("history: invalid transaction cursor")
		}
		args = append(args, at, id)
		where += fmt.Sprintf(" AND (j.created_at, p.id) < ($%d, $%d)", len(args)-1, len(args))
	}
	limit := normalizeLimit(f.Limit)
	args = append(args, limit+1)
	rows, err := s.ledger.Query(ctx, `SELECT p.id, j.biz_type, p.direction, j.journal_no, j.biz_ref, j.currency,
		p.amount_minor, p.balance_after, j.created_at, COALESCE(j.memo, '')
		FROM ledger_postings p
		JOIN ledger_journals j ON j.id=p.journal_id
		JOIN ledger_accounts a ON a.id=p.account_id
		WHERE `+where+` ORDER BY j.created_at DESC, p.id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return page, fmt.Errorf("history: list transactions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item Transaction
		var bizType string
		if err := rows.Scan(&item.ID, &bizType, &item.Direction, &item.JournalNo, &item.BizRef, &item.Currency,
			&item.AmountMinor, &item.BalanceAfter, &item.CreatedAt, &item.Memo); err != nil {
			return page, fmt.Errorf("history: scan transaction: %w", err)
		}
		item.Type = transactionType(bizType)
		item.CreatedAt = item.CreatedAt.UTC()
		if f.Type != "" {
			item.Type = f.Type
		}
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return page, fmt.Errorf("history: iterate transactions: %w", err)
	}
	if len(page.Items) > limit {
		page.HasMore = true
		page.Items = page.Items[:limit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = encodeCursor(last.CreatedAt, strconv.FormatInt(last.ID, 10))
	}
	return page, nil
}

// ListDepositOrders returns deposit orders ordered by creation time and ID descending.
func (s *Store) ListDepositOrders(ctx context.Context, tenantID, userID string, statuses []int16, cursor string, limit int) (Page[DepositOrder], error) {
	page := Page[DepositOrder]{Items: make([]DepositOrder, 0)}
	args := []any{tenantID, userID}
	where := `tenant_id=$1 AND user_id=$2`
	if len(statuses) > 0 {
		args = append(args, statuses)
		where += fmt.Sprintf(" AND status = ANY($%d::smallint[])", len(args))
	}
	if cursor != "" {
		at, id, err := decodeCursor(cursor)
		if err != nil {
			return page, fmt.Errorf("history: invalid deposit cursor: %w", err)
		}
		args = append(args, at, id)
		where += fmt.Sprintf(" AND (created_at, id) < ($%d, $%d)", len(args)-1, len(args))
	}
	pageLimit := normalizeLimit(limit)
	args = append(args, pageLimit+1)
	rows, err := s.deposit.Query(ctx, `SELECT id, channel_id, currency, amount_minor, COALESCE(credited_minor, 0), status, created_at
		FROM deposit_orders WHERE `+where+` ORDER BY created_at DESC, id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return page, fmt.Errorf("history: list deposit orders: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item DepositOrder
		if err := rows.Scan(&item.ID, &item.ChannelID, &item.Currency, &item.AmountMinor, &item.CreditedMinor, &item.Status, &item.CreatedAt); err != nil {
			return page, fmt.Errorf("history: scan deposit order: %w", err)
		}
		item.CreatedAt = item.CreatedAt.UTC()
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return page, fmt.Errorf("history: iterate deposit orders: %w", err)
	}
	if len(page.Items) > pageLimit {
		page.HasMore = true
		page.Items = page.Items[:pageLimit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	return page, nil
}

// GetDepositOrder returns an order owned by the requested tenant and user.
func (s *Store) GetDepositOrder(ctx context.Context, tenantID, userID, orderID string) (DepositOrder, error) {
	var item DepositOrder
	err := s.deposit.QueryRow(ctx, `SELECT id, channel_id, currency, amount_minor, COALESCE(credited_minor, 0), status, created_at
		FROM deposit_orders WHERE tenant_id=$1 AND user_id=$2 AND id=$3`, tenantID, userID, orderID).
		Scan(&item.ID, &item.ChannelID, &item.Currency, &item.AmountMinor, &item.CreditedMinor, &item.Status, &item.CreatedAt)
	if err != nil {
		return DepositOrder{}, fmt.Errorf("history: get deposit order: %w", err)
	}
	item.CreatedAt = item.CreatedAt.UTC()
	return item, nil
}

// ListWithdrawalOrders returns withdrawal orders ordered by creation time and ID descending.
func (s *Store) ListWithdrawalOrders(ctx context.Context, tenantID, userID string, statuses []int16, cursor string, limit int) (Page[WithdrawalOrder], error) {
	page := Page[WithdrawalOrder]{Items: make([]WithdrawalOrder, 0)}
	args := []any{tenantID, userID}
	where := `tenant_id=$1 AND user_id=$2`
	if len(statuses) > 0 {
		args = append(args, statuses)
		where += fmt.Sprintf(" AND status = ANY($%d::smallint[])", len(args))
	}
	if cursor != "" {
		at, id, err := decodeCursor(cursor)
		if err != nil {
			return page, fmt.Errorf("history: invalid withdrawal cursor: %w", err)
		}
		args = append(args, at, id)
		where += fmt.Sprintf(" AND (created_at, id) < ($%d, $%d)", len(args)-1, len(args))
	}
	pageLimit := normalizeLimit(limit)
	args = append(args, pageLimit+1)
	rows, err := s.withdraw.Query(ctx, `SELECT id, payee_id, currency, amount_minor, fee_minor, status, created_at
		FROM withdrawal_orders WHERE `+where+` ORDER BY created_at DESC, id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return page, fmt.Errorf("history: list withdrawal orders: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item WithdrawalOrder
		if err := rows.Scan(&item.ID, &item.PayeeID, &item.Currency, &item.AmountMinor, &item.FeeMinor, &item.Status, &item.CreatedAt); err != nil {
			return page, fmt.Errorf("history: scan withdrawal order: %w", err)
		}
		item.CreatedAt = item.CreatedAt.UTC()
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return page, fmt.Errorf("history: iterate withdrawal orders: %w", err)
	}
	if len(page.Items) > pageLimit {
		page.HasMore = true
		page.Items = page.Items[:pageLimit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	return page, nil
}

// GetWithdrawalOrder returns an order owned by the requested tenant and user.
func (s *Store) GetWithdrawalOrder(ctx context.Context, tenantID, userID, orderID string) (WithdrawalOrder, error) {
	var item WithdrawalOrder
	err := s.withdraw.QueryRow(ctx, `SELECT id, payee_id, currency, amount_minor, fee_minor, status, created_at
		FROM withdrawal_orders WHERE tenant_id=$1 AND user_id=$2 AND id=$3`, tenantID, userID, orderID).
		Scan(&item.ID, &item.PayeeID, &item.Currency, &item.AmountMinor, &item.FeeMinor, &item.Status, &item.CreatedAt)
	if err != nil {
		return WithdrawalOrder{}, fmt.Errorf("history: get withdrawal order: %w", err)
	}
	item.CreatedAt = item.CreatedAt.UTC()
	return item, nil
}

func normalizeLimit(limit int) int {
	if limit <= 0 {
		return defaultLimit
	}
	if limit > maxLimit {
		return maxLimit
	}
	return limit
}

func transactionType(bizType string) string {
	for name, types := range transactionTypes {
		for _, candidate := range types {
			if candidate == bizType {
				return name
			}
		}
	}
	return bizType
}

func encodeCursor(at time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(at.UTC().Format(time.RFC3339Nano) + "|" + id))
}

func decodeCursor(cursor string) (time.Time, string, error) {
	data, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		// 兼容历史 StdEncoding 游标，避免部署后令在途分页失效。
		data, err = base64.StdEncoding.DecodeString(cursor)
	}
	if err != nil {
		return time.Time{}, "", err
	}
	parts := strings.SplitN(string(data), "|", 2)
	if len(parts) != 2 || parts[1] == "" {
		return time.Time{}, "", errors.New("malformed cursor")
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", err
	}
	return at, parts[1], nil
}
