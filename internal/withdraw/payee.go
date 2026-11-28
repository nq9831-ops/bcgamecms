package withdraw

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

var (
	// ErrInvalidPayee reports missing payee fields or an unsupported method.
	ErrInvalidPayee = errors.New("withdraw: invalid payee")
	// ErrPayeeNotFound reports a missing, inactive, unowned, or unverified payee.
	ErrPayeeNotFound = errors.New("withdraw: payee not found")
)

// Payee is a user's withdrawal account with sensitive fields masked.
type Payee struct {
	ID            string
	UserID        string
	NameMasked    string
	AccountMasked string
	Method        string
	Verified      bool
	CreatedAt     time.Time
}

// CreatePayee creates an unverified payee or returns the user's existing account.
func (s *Store) CreatePayee(ctx context.Context, tenantID, userID, name, accountNo, method string) (Payee, error) {
	name = strings.TrimSpace(name)
	accountNo = strings.TrimSpace(accountNo)
	if name == "" || accountNo == "" {
		return Payee{}, ErrInvalidPayee
	}
	switch method {
	case "bank", "alipay", "wechat", "usdt":
	default:
		return Payee{}, ErrInvalidPayee
	}

	id := ulid.Make().String()
	nameHash := sha256.Sum256([]byte(name))
	accountHash := sha256.Sum256([]byte(accountNo))
	err := s.pool.QueryRow(ctx, `
		INSERT INTO payee_accounts
			(id, tenant_id, user_id, name_hash, account_no_hash, method, name_masked, account_masked)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (tenant_id, user_id, account_no_hash) DO NOTHING
		RETURNING id`,
		id, tenantID, userID, nameHash[:], accountHash[:], method, maskPayeeName(name), maskPayeeAccount(accountNo)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = s.pool.QueryRow(ctx, `
			SELECT id FROM payee_accounts
			WHERE tenant_id = $1 AND user_id = $2 AND account_no_hash = $3`,
			tenantID, userID, accountHash[:]).Scan(&id)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return Payee{}, ErrPayeeNotFound
	}
	if err != nil {
		return Payee{}, fmt.Errorf("withdraw: create payee: %w", err)
	}
	return s.payeeByID(ctx, tenantID, userID, id)
}

// ListPayees returns the user's active payees, newest first.
func (s *Store) ListPayees(ctx context.Context, tenantID, userID string) ([]Payee, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, user_id, name_masked, account_masked, method, verified, created_at
		FROM payee_accounts
		WHERE tenant_id = $1 AND user_id = $2 AND status = 1
		ORDER BY created_at DESC, id DESC`, tenantID, userID)
	if err != nil {
		return nil, fmt.Errorf("withdraw: list payees: %w", err)
	}
	defer rows.Close()

	payees := make([]Payee, 0)
	for rows.Next() {
		var p Payee
		if err := rows.Scan(&p.ID, &p.UserID, &p.NameMasked, &p.AccountMasked, &p.Method, &p.Verified, &p.CreatedAt); err != nil {
			return nil, fmt.Errorf("withdraw: scan payee: %w", err)
		}
		payees = append(payees, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("withdraw: list payees: %w", err)
	}
	return payees, nil
}

// DeletePayee soft-deletes a payee owned by the user.
func (s *Store) DeletePayee(ctx context.Context, tenantID, userID, payeeID string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE payee_accounts SET status = 2
		WHERE id = $1 AND tenant_id = $2 AND user_id = $3 AND status = 1`, payeeID, tenantID, userID)
	if err != nil {
		return fmt.Errorf("withdraw: delete payee: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrPayeeNotFound
	}
	return nil
}

func (s *Store) payeeByID(ctx context.Context, tenantID, userID, id string) (Payee, error) {
	var p Payee
	err := s.pool.QueryRow(ctx, `
		SELECT id, user_id, name_masked, account_masked, method, verified, created_at
		FROM payee_accounts
		WHERE id = $1 AND tenant_id = $2 AND user_id = $3`, id, tenantID, userID).
		Scan(&p.ID, &p.UserID, &p.NameMasked, &p.AccountMasked, &p.Method, &p.Verified, &p.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Payee{}, ErrPayeeNotFound
	}
	if err != nil {
		return Payee{}, fmt.Errorf("withdraw: get payee: %w", err)
	}
	return p, nil
}

func maskPayeeName(name string) string {
	r, _ := utf8.DecodeRuneInString(name)
	return string(r) + "*"
}

func maskPayeeAccount(account string) string {
	if utf8.RuneCountInString(account) <= 6 {
		return strings.Repeat("*", utf8.RuneCountInString(account))
	}
	runes := []rune(account)
	return string(runes[:2]) + strings.Repeat("*", len(runes)-6) + string(runes[len(runes)-4:])
}
