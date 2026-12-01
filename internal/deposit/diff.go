package deposit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
)

// Diff types (deposit_diffs.type) and lifecycle statuses
// (14 号 REC-020/021/024: 差异池只追加，人工复核闭环).
const (
	DiffTypeAmountMismatch int16 = 1 // 金额不符
	DiffTypeOverpayment    int16 = 2 // 长款（平台无单）
	DiffTypeStatusMismatch int16 = 3 // 状态不符

	DiffStatusPending   int16 = 1 // 待处理
	DiffStatusRequested int16 = 2 // 待复核
	DiffStatusClosed    int16 = 3 // 已关闭
)

// Diff is one row of the deposit discrepancy pool.
type Diff struct {
	ID             int64      `json:"id"`
	TenantID       string     `json:"tenant_id"`
	Type           int16      `json:"type"`
	OrderID        *string    `json:"order_id"`
	UserID         *string    `json:"user_id"`
	ChannelID      *string    `json:"channel_id"`
	ChannelOrderID *string    `json:"channel_order_id"`
	PlatformMinor  *int64     `json:"platform_minor"`
	ChannelMinor   *int64     `json:"channel_minor"`
	DiffMinor      int64      `json:"diff_minor"`
	Currency       *string    `json:"currency"`
	Status         int16      `json:"status"`
	ReasonCode     *string    `json:"reason_code"`
	Resolution     *string    `json:"resolution"`
	SubmittedBy    *string    `json:"submitted_by"`
	ApprovedBy     *string    `json:"approved_by"`
	CreatedAt      time.Time  `json:"created_at"`
	ResolvedAt     *time.Time `json:"resolved_at"`
}

// DiffStatusCount is the number of discrepancy rows in one lifecycle status.
type DiffStatusCount struct {
	Status int16 `json:"status"`
	Count  int64 `json:"count"`
}

// Overpayment is a channel receipt with no matching platform deposit order.
type Overpayment struct {
	TenantID       string
	ChannelID      string
	ChannelOrderID string
	Currency       string
	AmountMinor    int64
}

// DiffClosure records the operator and conclusion of a manual diff closure.
type DiffClosure struct {
	OperatorID string
	Resolution string
}

// diffInsert is the input for recordDiff. DiffMinor is derived:
// COALESCE(platform_minor,0) - COALESCE(channel_minor,0), so positive means
// 短款 (platform charged more than the channel received) and negative 长款.
type diffInsert struct {
	TenantID       string
	Type           int16
	OrderID        *string
	UserID         *string
	ChannelID      *string
	ChannelOrderID *string
	PlatformMinor  *int64
	ChannelMinor   *int64
	Currency       *string
}

// recordDiff appends a discrepancy row, deduplicated by the partial unique
// indexes on (tenant_id, order_id, type) and (tenant_id, channel_id,
// channel_order_id, type) for orderless overpayments. A duplicate callback
// records nothing new.
func (s *Store) recordDiff(ctx context.Context, d diffInsert) error {
	var platform, channel int64
	if d.PlatformMinor != nil {
		platform = *d.PlatformMinor
	}
	if d.ChannelMinor != nil {
		channel = *d.ChannelMinor
	}
	diffMinor := platform - channel
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO deposit_diffs
			(tenant_id, type, order_id, user_id, channel_id, channel_order_id,
			 platform_minor, channel_minor, diff_minor, currency)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT DO NOTHING`,
		d.TenantID, d.Type, d.OrderID, d.UserID, d.ChannelID, d.ChannelOrderID,
		d.PlatformMinor, d.ChannelMinor, diffMinor, d.Currency); err != nil {
		return fmt.Errorf("deposit: record diff: %w", err)
	}
	return nil
}

// recordTRC20EventDiff records the incremental amount, not the frozen or
// expected principal. It runs under the order lock with receipt allocation.
func recordTRC20EventDiff(ctx context.Context, tx pgx.Tx, tenantID, channelID, orderID, userID, currency, reason string, e chainTransferEvidence) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO deposit_diffs (tenant_id,type,order_id,user_id,channel_id,
			channel_minor,diff_minor,currency,chain,txid,log_index,chain_reason)
		VALUES ($1,$2,$3,$4,$5,$6,-($6::bigint),$7,'trc20',$8,$9,$10)
		ON CONFLICT (chain,txid,log_index) WHERE chain IS NOT NULL DO NOTHING`,
		tenantID, DiffTypeStatusMismatch, orderID, userID, channelID, e.amount, currency, e.txid, e.index, reason)
	return err
}

// ListDiffs returns the tenant's discrepancy rows, newest first. status=0
// returns all statuses.
func (s *Store) ListDiffs(ctx context.Context, tenantID string, status int16, limit int) ([]Diff, error) {
	return s.listDiffs(ctx, tenantID, status, nil, limit)
}

// ListDiffsBefore returns discrepancies created strictly before before, newest
// first. status=0 returns all statuses.
func (s *Store) ListDiffsBefore(ctx context.Context, tenantID string, status int16, before time.Time, limit int) ([]Diff, error) {
	return s.listDiffs(ctx, tenantID, status, &before, limit)
}

func (s *Store) listDiffs(ctx context.Context, tenantID string, status int16, before *time.Time, limit int) ([]Diff, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, tenant_id, type, order_id, user_id, channel_id, channel_order_id,
		       platform_minor, channel_minor, diff_minor, currency, status,
		       reason_code, resolution, submitted_by, approved_by, created_at, resolved_at
		FROM deposit_diffs
		WHERE tenant_id = $1 AND ($2 = 0 OR status = $2)
		  AND ($4::timestamptz IS NULL OR created_at < $4)
		ORDER BY id DESC
		LIMIT $3`,
		tenantID, status, limit, before)
	if err != nil {
		return nil, fmt.Errorf("deposit: list diffs: %w", err)
	}
	defer rows.Close()

	var diffs []Diff
	for rows.Next() {
		var d Diff
		if err := rows.Scan(
			&d.ID, &d.TenantID, &d.Type, &d.OrderID, &d.UserID, &d.ChannelID, &d.ChannelOrderID,
			&d.PlatformMinor, &d.ChannelMinor, &d.DiffMinor, &d.Currency, &d.Status,
			&d.ReasonCode, &d.Resolution, &d.SubmittedBy, &d.ApprovedBy, &d.CreatedAt, &d.ResolvedAt,
		); err != nil {
			return nil, fmt.Errorf("deposit: scan diff: %w", err)
		}
		diffs = append(diffs, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("deposit: iterate diffs: %w", err)
	}
	return diffs, nil
}

// DiffStatusCounts groups a tenant's discrepancies by status, ascending.
func (s *Store) DiffStatusCounts(ctx context.Context, tenantID string) ([]DiffStatusCount, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT status, count(*) FROM deposit_diffs
		WHERE tenant_id = $1 GROUP BY status ORDER BY status`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("deposit: count diff statuses: %w", err)
	}
	defer rows.Close()
	var counts []DiffStatusCount
	for rows.Next() {
		var count DiffStatusCount
		if err := rows.Scan(&count.Status, &count.Count); err != nil {
			return nil, fmt.Errorf("deposit: scan diff status count: %w", err)
		}
		counts = append(counts, count)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("deposit: iterate diff status counts: %w", err)
	}
	return counts, nil
}

// RecordOverpaymentInTx appends an orderless channel-only discrepancy in tx.
// The channel unique index deduplicates identical open discrepancies; a changed
// amount or currency, or any non-open status, is a conflict.
func (s *Store) RecordOverpaymentInTx(ctx context.Context, tx pgx.Tx, in Overpayment) (int64, error) {
	return s.recordOverpaymentInTx(ctx, tx, in, &in.Currency)
}

// recordOverpayment opens a transaction for callback writers. A nil currency
// preserves the existing evidence behavior when the channel is not configured.
func (s *Store) recordOverpayment(ctx context.Context, in Overpayment, currency *string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("deposit: begin record overpayment: %w", err)
	}
	defer tx.Rollback(ctx)

	id, err := s.recordOverpaymentInTx(ctx, tx, in, currency)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("deposit: commit record overpayment: %w", err)
	}
	return id, nil
}

func (s *Store) recordOverpaymentInTx(ctx context.Context, tx pgx.Tx, in Overpayment, currency *string) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO deposit_diffs
			(tenant_id, type, channel_id, channel_order_id, channel_minor,
			 diff_minor, currency, status, reason_code)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'RECON_CHANNEL_ONLY')
		ON CONFLICT (tenant_id, channel_id, channel_order_id, type)
			WHERE order_id IS NULL AND channel_order_id IS NOT NULL
		DO NOTHING
		RETURNING id`,
		in.TenantID, DiffTypeOverpayment, in.ChannelID, in.ChannelOrderID,
		in.AmountMinor, -in.AmountMinor, currency, DiffStatusPending).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("deposit: record recon overpayment: %w", err)
	}
	var (
		channelMinor     int64
		existingCurrency *string
		status           int16
	)
	if err := tx.QueryRow(ctx, `
		SELECT id, channel_minor, currency, status FROM deposit_diffs
		WHERE tenant_id = $1 AND channel_id = $2 AND channel_order_id = $3
		  AND type = $4 AND order_id IS NULL
		FOR UPDATE`,
		in.TenantID, in.ChannelID, in.ChannelOrderID, DiffTypeOverpayment).
		Scan(&id, &channelMinor, &existingCurrency, &status); err != nil {
		return 0, fmt.Errorf("deposit: find existing recon overpayment: %w", err)
	}
	if channelMinor != in.AmountMinor ||
		(currency == nil) != (existingCurrency == nil) ||
		(currency != nil && existingCurrency != nil && *existingCurrency != *currency) {
		return 0, fmt.Errorf("deposit: recon overpayment conflict for channel order %q: amount or currency differs", in.ChannelOrderID)
	}
	if status != DiffStatusPending && status != DiffStatusRequested {
		return 0, fmt.Errorf("deposit: recon overpayment conflict for channel order %q: diff is not open (status %d)", in.ChannelOrderID, status)
	}
	return id, nil
}

// maxDiffNoteLen bounds every operator-supplied diff note (reason/resolution).
const maxDiffNoteLen = 500

// validateDiffNote trims and requires an operator note. The field name appears
// in the error so callers can map it (reason for requests/rejects, resolution
// for closures).
func validateDiffNote(field, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("deposit: diff %s is required", field)
	}
	if len([]rune(value)) > maxDiffNoteLen {
		return "", fmt.Errorf("deposit: diff %s exceeds %d characters", field, maxDiffNoteLen)
	}
	return value, nil
}

// CloseDiffInTx closes a pending or requested discrepancy inside the caller's
// transaction. An already closed discrepancy is an idempotent success. Once a
// credit has been requested, closing is maker-checker: the requester cannot
// close their own request, and the resolution note is mandatory.
func (s *Store) CloseDiffInTx(ctx context.Context, tx pgx.Tx, tenantID string, diffID int64, closure DiffClosure) error {
	resolution, err := validateDiffNote("resolution", closure.Resolution)
	if err != nil {
		return err
	}
	var status int16
	var submittedBy *string
	err = tx.QueryRow(ctx, `
		SELECT status, submitted_by FROM deposit_diffs
		WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, diffID, tenantID).Scan(&status, &submittedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("deposit: diff %d not found", diffID)
	}
	if err != nil {
		return fmt.Errorf("deposit: load diff for closure: %w", err)
	}
	if status == DiffStatusClosed {
		return nil
	}
	if status != DiffStatusPending && status != DiffStatusRequested {
		return fmt.Errorf("deposit: diff %d cannot be closed from status %d", diffID, status)
	}
	if status == DiffStatusRequested && submittedBy != nil && *submittedBy == closure.OperatorID {
		return fmt.Errorf("deposit: diff %d was requested by submitted_by %s; a different operator must close it", diffID, closure.OperatorID)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE deposit_diffs
		SET status = $3, approved_by = $4, resolution = $5, resolved_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status IN ($6, $7)`,
		diffID, tenantID, DiffStatusClosed, closure.OperatorID, resolution,
		DiffStatusPending, DiffStatusRequested); err != nil {
		return fmt.Errorf("deposit: close diff: %w", err)
	}
	return nil
}

// RequestManualCredit moves a pending diff (1 → 2) and records the submitting
// operator. Approval is a separate step by a different operator (DEP-025).
func (s *Store) RequestManualCredit(ctx context.Context, tenantID string, diffID int64, operatorID, reason string) error {
	reason, err := validateDiffNote("reason", reason)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE deposit_diffs
		SET status = $3, submitted_by = $4, reason_code = $5
		WHERE id = $1 AND tenant_id = $2 AND status = $6`,
		diffID, tenantID, DiffStatusRequested, operatorID, reason, DiffStatusPending)
	if err != nil {
		return fmt.Errorf("deposit: request manual credit: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("deposit: diff %d not found or not pending", diffID)
	}
	return nil
}

// ApproveManualCredit closes a requested diff (2 → 3) by crediting the user
// wallet from the SUSPENSE account (14 号 REC-024). Maker-checker is enforced
// here: the approver must differ from the submitter. Only a diff whose order
// exists and is parked at status 7 can be credited; overpayment diffs (type 2,
// no order) can never be credited. The ledger journal is keyed
// "manual-deposit:<diff_id>", so a retry after an ambiguous failure credits
// exactly once. The order (7→4) and diff (2→3) updates commit atomically.
func (s *Store) ApproveManualCredit(ctx context.Context, lg *ledger.Store, tenantID string, diffID int64, operatorID, note string) error {
	note, err := validateDiffNote("resolution", note)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("deposit: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	var (
		status      int16
		orderID     *string
		submittedBy *string
	)
	err = tx.QueryRow(ctx, `
		SELECT status, order_id, submitted_by
		FROM deposit_diffs
		WHERE id = $1 AND tenant_id = $2
		FOR UPDATE`, diffID, tenantID).Scan(&status, &orderID, &submittedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("deposit: diff %d not found", diffID)
	}
	if err != nil {
		return fmt.Errorf("deposit: load diff: %w", err)
	}
	if status != DiffStatusRequested {
		return fmt.Errorf("deposit: diff %d is not awaiting approval (status %d)", diffID, status)
	}
	if submittedBy == nil || *submittedBy == operatorID {
		return errors.New("deposit: maker-checker violated, approver must differ from submitter")
	}
	if orderID == nil {
		return fmt.Errorf("deposit: diff %d has no linked order, cannot credit", diffID)
	}

	var (
		userID      string
		amount, fee int64
		currency    string
		orderStatus int16
		channelID   string
	)
	err = tx.QueryRow(ctx, `
		SELECT user_id, amount_minor, fee_minor, currency, status, channel_id
		FROM deposit_orders
		WHERE id = $1 AND tenant_id = $2
		FOR UPDATE`, *orderID, tenantID).Scan(&userID, &amount, &fee, &currency, &orderStatus, &channelID)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("deposit: order %s not found", *orderID)
	}
	if err != nil {
		return fmt.Errorf("deposit: load order: %w", err)
	}
	chain, err := isTRC20Order(ctx, tx, *orderID, tenantID, channelID)
	if err != nil {
		return fmt.Errorf("deposit: classify manual credit order: %w", err)
	}
	if chain {
		return errors.New("deposit: TRC20 manual credit is not supported")
	}
	if orderStatus != 7 {
		return fmt.Errorf("deposit: order %s is not parked (status %d)", *orderID, orderStatus)
	}
	credit := amount - fee
	if credit <= 0 {
		return fmt.Errorf("deposit: order %s has non-positive credit %d", *orderID, credit)
	}

	walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return fmt.Errorf("deposit: ensure wallet: %w", err)
	}
	suspenseID, err := lg.EnsurePlatformAccount(ctx, tenantID, "SUSPENSE", currency)
	if err != nil {
		return fmt.Errorf("deposit: ensure suspense account: %w", err)
	}
	if _, err := lg.Post(ctx, ledger.PostParams{
		TenantID:     tenantID,
		JournalNo:    fmt.Sprintf("manual-deposit:%d", diffID),
		BizType:      "deposit_manual_credit",
		BizRef:       *orderID,
		Currency:     currency,
		OperatorType: 3,
		OperatorID:   operatorID,
		Memo:         note,
		Entries: []ledger.Entry{
			{AccountID: suspenseID, Bucket: 1, Direction: "D", Amount: credit},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: credit},
		},
	}); err != nil {
		// Diff stays at 2 and the approval is retryable; the journal is idempotent.
		return fmt.Errorf("deposit: ledger post manual credit: %w", err)
	}

	tag, err := tx.Exec(ctx, `
		UPDATE deposit_orders SET status = 4, credited_minor = $3, credited_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status = 7`,
		*orderID, tenantID, credit)
	if err != nil {
		return fmt.Errorf("deposit: mark order credited: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("deposit: order %s left parked state concurrently", *orderID)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE deposit_diffs
		SET status = $3, resolution = $4, approved_by = $5, resolved_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status = $6`,
		diffID, tenantID, DiffStatusClosed, note, operatorID, DiffStatusRequested); err != nil {
		return fmt.Errorf("deposit: close diff: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("deposit: commit: %w", err)
	}
	return nil
}

// RejectDiff closes a diff (1/2 → 3) without crediting. If the linked order is
// parked (7), it is closed as 6 so it stops waiting for manual handling.
func (s *Store) RejectDiff(ctx context.Context, tenantID string, diffID int64, operatorID, reason string) error {
	reason, err := validateDiffNote("reason", reason)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("deposit: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	var (
		status      int16
		orderID     *string
		submittedBy *string
	)
	err = tx.QueryRow(ctx, `
		SELECT status, order_id, submitted_by
		FROM deposit_diffs
		WHERE id = $1 AND tenant_id = $2
		FOR UPDATE`, diffID, tenantID).Scan(&status, &orderID, &submittedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("deposit: diff %d not found", diffID)
	}
	if err != nil {
		return fmt.Errorf("deposit: load diff: %w", err)
	}
	if status == DiffStatusClosed {
		return fmt.Errorf("deposit: diff %d already closed", diffID)
	}
	if status == DiffStatusRequested && submittedBy != nil && *submittedBy == operatorID {
		return fmt.Errorf("deposit: diff %d was requested by submitted_by %s; a different operator must reject it", diffID, operatorID)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE deposit_diffs
		SET status = $3, resolution = $4, approved_by = $5, resolved_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status IN ($6, $7)`,
		diffID, tenantID, DiffStatusClosed, reason, operatorID, DiffStatusPending, DiffStatusRequested); err != nil {
		return fmt.Errorf("deposit: close diff: %w", err)
	}
	if orderID != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE deposit_orders SET status = 6
			WHERE id = $1 AND tenant_id = $2 AND status = 7`,
			*orderID, tenantID); err != nil {
			return fmt.Errorf("deposit: close parked order: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("deposit: commit: %w", err)
	}
	return nil
}
