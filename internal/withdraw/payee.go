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
	// ErrInvalidPayeeVerification reports invalid verification review input.
	ErrInvalidPayeeVerification = errors.New("withdraw: invalid payee verification")
	// ErrPayeeVerificationNotFound reports that a payee has no verification history.
	ErrPayeeVerificationNotFound = errors.New("withdraw: payee verification not found")
	// ErrPayeeVerificationNotPending reports that a payee has no pending verification.
	ErrPayeeVerificationNotPending = errors.New("withdraw: payee verification not pending")
)

const (
	payeeVerificationPending  int16 = 1
	payeeVerificationApproved int16 = 2
	payeeVerificationRejected int16 = 3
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

// PayeeVerification is one submitted verification attempt for a payee.
type PayeeVerification struct {
	ID          string
	TenantID    string
	PayeeID     string
	UserID      string
	Status      int16
	SubmittedAt time.Time
	ReviewedAt  *time.Time
	ReviewerID  *string
	RejectCode  *string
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

// SubmitPayeeVerification creates a pending verification for an active payee
// owned by userID. A duplicate pending submission returns the existing ID.
func (s *Store) SubmitPayeeVerification(ctx context.Context, tenantID, userID, payeeID string) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("withdraw: begin payee verification: %w", err)
	}
	defer tx.Rollback(ctx)

	// Serialize submission with review and deletion through the payee row.
	if err := tx.QueryRow(ctx, `
		SELECT user_id FROM payee_accounts
		WHERE id = $1 AND tenant_id = $2 AND user_id = $3 AND status = 1
		FOR UPDATE`, payeeID, tenantID, userID).Scan(new(string)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrPayeeNotFound
		}
		return "", fmt.Errorf("withdraw: lock payee for verification: %w", err)
	}

	var id string
	err = tx.QueryRow(ctx, `
		SELECT id FROM payee_verifications
		WHERE tenant_id = $1 AND payee_id = $2 AND status = 1`, tenantID, payeeID).Scan(&id)
	if err == nil {
		if err := tx.Commit(ctx); err != nil {
			return "", fmt.Errorf("withdraw: commit payee verification: %w", err)
		}
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("withdraw: find pending payee verification: %w", err)
	}

	id = ulid.Make().String()
	if err := tx.QueryRow(ctx, `
		INSERT INTO payee_verifications (id, tenant_id, payee_id, user_id, status)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id`, id, tenantID, payeeID, userID, payeeVerificationPending).Scan(&id); err != nil {
		return "", fmt.Errorf("withdraw: submit payee verification: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("withdraw: commit payee verification: %w", err)
	}
	return id, nil
}

// ReviewPayeeVerification approves or rejects the pending verification for a
// payee and updates the payee's verified flag in the same transaction.
func (s *Store) ReviewPayeeVerification(ctx context.Context, tenantID, payeeID, reviewerID string, approve bool, rejectCode string) error {
	reviewerID = strings.TrimSpace(reviewerID)
	rejectCode = strings.TrimSpace(rejectCode)
	if reviewerID == "" || (!approve && rejectCode == "") {
		return ErrInvalidPayeeVerification
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("withdraw: begin payee verification review: %w", err)
	}
	defer tx.Rollback(ctx)

	// Use the same lock order as submission so a deleted payee cannot be
	// approved and review cannot race a new submission.
	if err := tx.QueryRow(ctx, `
		SELECT id FROM payee_accounts
		WHERE id = $1 AND tenant_id = $2 AND status = 1
		FOR UPDATE`, payeeID, tenantID).Scan(new(string)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPayeeNotFound
		}
		return fmt.Errorf("withdraw: lock payee for verification review: %w", err)
	}

	var id string
	if err := tx.QueryRow(ctx, `
		SELECT id FROM payee_verifications
		WHERE tenant_id = $1 AND payee_id = $2 AND status = 1
		FOR UPDATE`, tenantID, payeeID).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPayeeVerificationNotPending
		}
		return fmt.Errorf("withdraw: lock pending payee verification: %w", err)
	}

	status := payeeVerificationApproved
	if !approve {
		status = payeeVerificationRejected
	}
	tag, err := tx.Exec(ctx, `
		UPDATE payee_verifications
		SET status = $1, reviewed_at = now(), reviewer_id = $2, reject_code = $3
		WHERE id = $4 AND tenant_id = $5 AND payee_id = $6 AND status = 1`,
		status, reviewerID, nullableRejectCode(approve, rejectCode), id, tenantID, payeeID)
	if err != nil {
		return fmt.Errorf("withdraw: review payee verification: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrPayeeVerificationNotPending
	}

	tag, err = tx.Exec(ctx, `
		UPDATE payee_accounts SET verified = $1
		WHERE id = $2 AND tenant_id = $3 AND status = 1`, approve, payeeID, tenantID)
	if err != nil {
		return fmt.Errorf("withdraw: update payee verification status: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrPayeeNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("withdraw: commit payee verification review: %w", err)
	}
	return nil
}

// GetPayeeVerification returns the latest verification attempt for a payee.
func (s *Store) GetPayeeVerification(ctx context.Context, tenantID, payeeID string) (PayeeVerification, error) {
	var verification PayeeVerification
	err := s.pool.QueryRow(ctx, `
		SELECT id, tenant_id, payee_id, user_id, status, submitted_at, reviewed_at, reviewer_id, reject_code
		FROM payee_verifications
		WHERE tenant_id = $1 AND payee_id = $2
		ORDER BY submitted_at DESC, id DESC
		LIMIT 1`, tenantID, payeeID).
		Scan(&verification.ID, &verification.TenantID, &verification.PayeeID, &verification.UserID,
			&verification.Status, &verification.SubmittedAt, &verification.ReviewedAt,
			&verification.ReviewerID, &verification.RejectCode)
	if errors.Is(err, pgx.ErrNoRows) {
		return PayeeVerification{}, ErrPayeeVerificationNotFound
	}
	if err != nil {
		return PayeeVerification{}, fmt.Errorf("withdraw: get payee verification: %w", err)
	}
	return verification, nil
}

func (s *Store) GetPayeeVerificationForUser(ctx context.Context, tenantID, userID, payeeID string) (PayeeVerification, error) {
	var verification PayeeVerification
	err := s.pool.QueryRow(ctx, `
		SELECT id, tenant_id, payee_id, user_id, status, submitted_at, reviewed_at, reviewer_id, reject_code
		FROM payee_verifications
		WHERE tenant_id = $1 AND payee_id = $2 AND user_id = $3
		ORDER BY submitted_at DESC, id DESC
		LIMIT 1`, tenantID, payeeID, userID).
		Scan(&verification.ID, &verification.TenantID, &verification.PayeeID, &verification.UserID,
			&verification.Status, &verification.SubmittedAt, &verification.ReviewedAt,
			&verification.ReviewerID, &verification.RejectCode)
	if errors.Is(err, pgx.ErrNoRows) {
		return PayeeVerification{}, ErrPayeeVerificationNotFound
	}
	if err != nil {
		return PayeeVerification{}, fmt.Errorf("withdraw: get payee verification: %w", err)
	}
	return verification, nil
}

// ListPayeeVerifications returns tenant-scoped review attempts, newest first.
func (s *Store) ListPayeeVerifications(ctx context.Context, tenantID string, status int16, limit int) ([]PayeeVerification, error) {
	items, _, err := s.ListPayeeVerificationsPage(ctx, tenantID, status, "", limit)
	return items, err
}

var ErrInvalidPayeeVerificationCursor = errors.New("withdraw: invalid payee verification cursor")

func (s *Store) ListPayeeVerificationsPage(ctx context.Context, tenantID string, status int16, cursor string, limit int) ([]PayeeVerification, string, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	args := []any{tenantID, status, limit + 1}
	where := "tenant_id=$1 AND ($2::smallint=0 OR status=$2)"
	if cursor != "" {
		parts := strings.SplitN(cursor, "|", 2)
		if len(parts) != 2 || parts[1] == "" {
			return nil, "", ErrInvalidPayeeVerificationCursor
		}
		at, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return nil, "", ErrInvalidPayeeVerificationCursor
		}
		args = append(args, at, parts[1])
		where += " AND (submitted_at,id) < ($4,$5)"
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id,tenant_id,payee_id,user_id,status,submitted_at,reviewed_at,reviewer_id,reject_code
		FROM payee_verifications
		WHERE `+where+`
		ORDER BY submitted_at DESC,id DESC LIMIT $3`, args...)
	if err != nil {
		return nil, "", fmt.Errorf("withdraw: list payee verifications: %w", err)
	}
	defer rows.Close()
	items := make([]PayeeVerification, 0)
	for rows.Next() {
		var item PayeeVerification
		if err := rows.Scan(&item.ID, &item.TenantID, &item.PayeeID, &item.UserID, &item.Status,
			&item.SubmittedAt, &item.ReviewedAt, &item.ReviewerID, &item.RejectCode); err != nil {
			return nil, "", fmt.Errorf("withdraw: scan payee verification: %w", err)
		}
		item.SubmittedAt = item.SubmittedAt.UTC()
		if item.ReviewedAt != nil {
			at := item.ReviewedAt.UTC()
			item.ReviewedAt = &at
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("withdraw: iterate payee verifications: %w", err)
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		next = last.SubmittedAt.Format(time.RFC3339Nano) + "|" + last.ID
	}
	return items, next, nil
}

func nullableRejectCode(approve bool, rejectCode string) *string {
	if approve {
		return nil
	}
	return &rejectCode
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
