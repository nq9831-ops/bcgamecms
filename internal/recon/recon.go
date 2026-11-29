// Package recon imports channel deposit statements and classifies them against
// platform deposit orders without changing order or ledger state.
package recon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"bcgame/internal/deposit"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

const reconLookupBatchSize = 500

const (
	// BatchPending is the initial batch state.
	BatchPending int16 = 1
	// BatchFetched indicates that the source file has been obtained.
	BatchFetched int16 = 2
	// BatchParsed indicates that CSV validation succeeded.
	BatchParsed int16 = 3
	// BatchMatched indicates that platform/channel classification completed.
	BatchMatched int16 = 4
	// BatchClosed indicates that operations finished the batch.
	BatchClosed int16 = 5
	// BatchFailed indicates a failed reconciliation stage.
	BatchFailed int16 = 6

	// MatchMatched means one platform order and channel row have equal amounts.
	MatchMatched = "matched"
	// MatchPlatformOnly means a paid platform order has no channel row.
	MatchPlatformOnly = "platform_only"
	// MatchAmountMismatch means the matched order amounts differ.
	MatchAmountMismatch = "amount_mismatch"
	// MatchChannelOnly means a channel receipt has no platform order.
	MatchChannelOnly = "channel_only"
)

// Batch is one channel statement reconciliation run.
type Batch struct {
	ID         string     `json:"id"`
	TenantID   string     `json:"tenant_id"`
	BizDate    string     `json:"biz_date"`
	ChannelID  string     `json:"channel_id"`
	Type       string     `json:"type"`
	FileName   string     `json:"file_name"`
	FileHash   string     `json:"file_hash"`
	RowCount   int        `json:"row_count"`
	TotalMinor int64      `json:"total_minor"`
	Status     int16      `json:"status"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

// Entry is one platform-only or channel-side reconciliation record.
type Entry struct {
	ID                  int64      `json:"id"`
	TenantID            string     `json:"tenant_id"`
	BatchID             string     `json:"batch_id"`
	PlatformOrderID     *string    `json:"platform_order_id"`
	ChannelOrderID      *string    `json:"channel_order_id"`
	PlatformAmountMinor *int64     `json:"platform_amount_minor"`
	ChannelAmountMinor  *int64     `json:"channel_amount_minor"`
	Currency            string     `json:"currency"`
	Direction           string     `json:"direction"`
	MatchResult         string     `json:"match_result"`
	DepositDiffID       *int64     `json:"deposit_diff_id"`
	CreatedAt           time.Time  `json:"created_at"`
	ClosedAt            *time.Time `json:"closed_at"`
	ClosedBy            *string    `json:"closed_by"`
	Resolution          *string    `json:"resolution"`
}

// ImportInput contains the tenant/channel identity and original statement bytes.
type ImportInput struct {
	TenantID  string
	ChannelID string
	BizDate   string
	FileName  string
	CSV       []byte
}

// EntryFilter narrows an entry listing. A non-positive Limit defaults to 100.
type EntryFilter struct {
	BatchID     string
	MatchResult string
	Limit       int
}

// Store reconciles channel statements using pool and records discrepancies through
// the deposit store's transaction contracts.
type Store struct {
	pool  *pgxpool.Pool
	diffs *deposit.Store
}

// NewStore returns a reconciliation store backed by pool. The transaction
// search_path used by pool must include both recon and deposit schemas.
func NewStore(pool *pgxpool.Pool, diffs *deposit.Store) *Store {
	return &Store{pool: pool, diffs: diffs}
}

// ImportCSV validates and imports a deposit statement atomically. Reimporting
// the same batch key and SHA-256 returns the existing batch without new entries
// or discrepancies; changed content for that key is a conflict.
func (s *Store) ImportCSV(ctx context.Context, in ImportInput) (string, error) {
	if strings.TrimSpace(in.TenantID) == "" || strings.TrimSpace(in.ChannelID) == "" {
		return "", fmt.Errorf("recon: tenant_id and channel_id are required")
	}
	bizDate, err := time.Parse("2006-01-02", in.BizDate)
	if err != nil || bizDate.Format("2006-01-02") != in.BizDate {
		return "", fmt.Errorf("recon: biz_date must be YYYY-MM-DD")
	}
	parsed, err := parseCSV(in.CSV)
	if err != nil {
		return "", err
	}
	for _, row := range parsed.rows {
		if row.occurredAt.UTC().Format("2006-01-02") != in.BizDate {
			return "", fmt.Errorf("recon: channel order %q occurred_at UTC date must equal biz_date %s", row.channelOrderID, in.BizDate)
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("recon: begin import: %w", err)
	}
	defer tx.Rollback(ctx)

	batchID := ulid.Make().String()
	err = tx.QueryRow(ctx, `
		INSERT INTO recon_batches
			(id, tenant_id, biz_date, channel_id, type, file_name, file_hash, status)
		VALUES ($1, $2, $3, $4, 'deposit', $5, $6, $7)
		ON CONFLICT (tenant_id, biz_date, channel_id, type) DO NOTHING
		RETURNING id`,
		batchID, in.TenantID, in.BizDate, in.ChannelID, in.FileName, parsed.hash, BatchMatched).Scan(&batchID)
	if errors.Is(err, pgx.ErrNoRows) {
		var existingHash string
		if err := tx.QueryRow(ctx, `
			SELECT id, file_hash FROM recon_batches
			WHERE tenant_id = $1 AND biz_date = $2 AND channel_id = $3 AND type = 'deposit'
			FOR UPDATE`, in.TenantID, in.BizDate, in.ChannelID).Scan(&batchID, &existingHash); err != nil {
			return "", fmt.Errorf("recon: find existing batch: %w", err)
		}
		if existingHash != parsed.hash {
			return "", fmt.Errorf("recon: batch content conflict for tenant %q date %q channel %q", in.TenantID, in.BizDate, in.ChannelID)
		}
		if err := tx.Commit(ctx); err != nil {
			return "", fmt.Errorf("recon: commit duplicate import: %w", err)
		}
		return batchID, nil
	}
	if err != nil {
		return "", fmt.Errorf("recon: insert batch: %w", err)
	}

	entries := make([]Entry, 0, len(parsed.rows))
	for start := 0; start < len(parsed.rows); start += reconLookupBatchSize {
		end := min(start+reconLookupBatchSize, len(parsed.rows))
		matches, err := findPlatformOrdersBatch(ctx, tx, in.TenantID, in.ChannelID, parsed.rows[start:end])
		if err != nil {
			return "", err
		}
		for _, row := range parsed.rows[start:end] {
			orders := matches[row.channelOrderID]
			if len(orders) > 1 {
				return "", fmt.Errorf("recon: ambiguous platform references for channel order %q", row.channelOrderID)
			}

			entry := Entry{
				TenantID:           in.TenantID,
				BatchID:            batchID,
				ChannelOrderID:     &row.channelOrderID,
				ChannelAmountMinor: &row.amountMinor,
				Currency:           row.currency,
				Direction:          "in",
			}
			if len(orders) == 0 {
				entry.MatchResult = MatchChannelOnly
				diffID, err := s.diffs.RecordOverpaymentInTx(ctx, tx, deposit.Overpayment{
					TenantID:       in.TenantID,
					ChannelID:      in.ChannelID,
					ChannelOrderID: row.channelOrderID,
					Currency:       row.currency,
					AmountMinor:    row.amountMinor,
				})
				if err != nil {
					return "", err
				}
				entry.DepositDiffID = &diffID
			} else {
				order := orders[0]
				entry.PlatformOrderID = &order.id
				entry.PlatformAmountMinor = &order.amountMinor
				if order.amountMinor == row.amountMinor && order.currency == row.currency {
					entry.MatchResult = MatchMatched
				} else {
					entry.MatchResult = MatchAmountMismatch
				}
			}
			entries = append(entries, entry)
		}
	}
	if err := insertEntries(ctx, tx, entries); err != nil {
		return "", err
	}

	dayStart := bizDate.UTC()
	dayEnd := dayStart.AddDate(0, 0, 1)
	orders, err := findPlatformOnlyOrders(ctx, tx, in.TenantID, in.ChannelID, batchID, dayStart, dayEnd)
	if err != nil {
		return "", err
	}
	platformOnlyEntries := make([]Entry, 0, len(orders))
	for _, order := range orders {
		platformOnlyEntries = append(platformOnlyEntries, Entry{
			TenantID:            in.TenantID,
			BatchID:             batchID,
			PlatformOrderID:     &order.id,
			PlatformAmountMinor: &order.amountMinor,
			Currency:            order.currency,
			Direction:           "in",
			MatchResult:         MatchPlatformOnly,
		})
	}
	if err := insertEntries(ctx, tx, platformOnlyEntries); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE recon_batches
		SET row_count = $2, total_minor = $3, finished_at = now()
		WHERE id = $1`, batchID, len(parsed.rows), parsed.totalMinor); err != nil {
		return "", fmt.Errorf("recon: finish batch: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("recon: commit import: %w", err)
	}
	return batchID, nil
}

type platformOrder struct {
	id             string
	amountMinor    int64
	currency       string
	channelOrderID string
}

func findPlatformOrdersBatch(ctx context.Context, tx pgx.Tx, tenantID, channelID string, rows []channelRow) (map[string][]platformOrder, error) {
	channelIDs := make([]string, 0, len(rows))
	merchantIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		channelIDs = append(channelIDs, row.channelOrderID)
		if row.merchantOrder != "" {
			merchantIDs = append(merchantIDs, row.merchantOrder)
		}
	}
	orderRows, err := tx.Query(ctx, `
		SELECT id, amount_minor, currency, COALESCE(channel_order_id, '')
		FROM deposit_orders
		WHERE tenant_id = $1 AND channel_id = $2 AND status IN (3, 4)
		  AND (channel_order_id = ANY($3::text[]) OR id = ANY($4::text[]))
		ORDER BY id`, tenantID, channelID, channelIDs, merchantIDs)
	if err != nil {
		return nil, fmt.Errorf("recon: find platform orders: %w", err)
	}
	defer orderRows.Close()

	byChannel := make(map[string][]platformOrder)
	byID := make(map[string]platformOrder)
	for orderRows.Next() {
		var order platformOrder
		if err := orderRows.Scan(&order.id, &order.amountMinor, &order.currency, &order.channelOrderID); err != nil {
			return nil, fmt.Errorf("recon: scan platform order: %w", err)
		}
		if order.channelOrderID != "" {
			byChannel[order.channelOrderID] = append(byChannel[order.channelOrderID], order)
		}
		byID[order.id] = order
	}
	if err := orderRows.Err(); err != nil {
		return nil, fmt.Errorf("recon: iterate platform orders: %w", err)
	}

	matches := make(map[string][]platformOrder, len(rows))
	for _, row := range rows {
		seen := make(map[string]struct{}, 2)
		for _, order := range byChannel[row.channelOrderID] {
			seen[order.id] = struct{}{}
			matches[row.channelOrderID] = append(matches[row.channelOrderID], order)
		}
		if order, ok := byID[row.merchantOrder]; ok {
			if _, exists := seen[order.id]; !exists {
				matches[row.channelOrderID] = append(matches[row.channelOrderID], order)
			}
		}
	}
	return matches, nil
}

func findPlatformOnlyOrders(ctx context.Context, tx pgx.Tx, tenantID, channelID, batchID string, dayStart, dayEnd time.Time) ([]platformOrder, error) {
	rows, err := tx.Query(ctx, `
		SELECT o.id, o.amount_minor, o.currency
		FROM deposit_orders o
		WHERE o.tenant_id = $1 AND o.channel_id = $2 AND o.status IN (3, 4)
		  AND COALESCE(o.paid_at, o.created_at) >= $4
		  AND COALESCE(o.paid_at, o.created_at) < $5
		  AND NOT EXISTS (
			SELECT 1 FROM recon_entries e
			WHERE e.batch_id = $3 AND e.platform_order_id = o.id
		  )
		ORDER BY o.id`, tenantID, channelID, batchID, dayStart, dayEnd)
	if err != nil {
		return nil, fmt.Errorf("recon: find platform-only orders: %w", err)
	}
	defer rows.Close()
	var orders []platformOrder
	for rows.Next() {
		var order platformOrder
		if err := rows.Scan(&order.id, &order.amountMinor, &order.currency); err != nil {
			return nil, fmt.Errorf("recon: scan platform-only order: %w", err)
		}
		orders = append(orders, order)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("recon: iterate platform-only orders: %w", err)
	}
	return orders, nil
}

func insertEntries(ctx context.Context, tx pgx.Tx, entries []Entry) error {
	for start := 0; start < len(entries); start += reconLookupBatchSize {
		end := min(start+reconLookupBatchSize, len(entries))
		var query strings.Builder
		query.WriteString(`
			INSERT INTO recon_entries
				(tenant_id, batch_id, platform_order_id, channel_order_id,
				 platform_amount_minor, channel_amount_minor, currency, direction,
				 match_result, deposit_diff_id)
			VALUES `)
		args := make([]any, 0, (end-start)*10)
		for i, entry := range entries[start:end] {
			if i > 0 {
				query.WriteByte(',')
			}
			base := len(args)
			fmt.Fprintf(&query, "($%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d)",
				base+1, base+2, base+3, base+4, base+5, base+6, base+7, base+8, base+9, base+10)
			args = append(args, entry.TenantID, entry.BatchID, entry.PlatformOrderID, entry.ChannelOrderID,
				entry.PlatformAmountMinor, entry.ChannelAmountMinor, entry.Currency,
				entry.Direction, entry.MatchResult, entry.DepositDiffID)
		}
		if _, err := tx.Exec(ctx, query.String(), args...); err != nil {
			return fmt.Errorf("recon: insert %s entries: %w", entries[start].MatchResult, err)
		}
	}
	return nil
}

// ListEntries returns a tenant's entries in ascending id order.
func (s *Store) ListEntries(ctx context.Context, tenantID string, filter EntryFilter) ([]Entry, error) {
	if filter.Limit <= 0 {
		filter.Limit = 100
	}
	query := `
		SELECT id, tenant_id, batch_id, platform_order_id, channel_order_id,
		       platform_amount_minor, channel_amount_minor, currency, direction,
		       match_result, deposit_diff_id, created_at, closed_at, closed_by, resolution
		FROM recon_entries WHERE tenant_id = $1`
	args := []any{tenantID}
	if filter.BatchID != "" {
		args = append(args, filter.BatchID)
		query += fmt.Sprintf(" AND batch_id = $%d", len(args))
	}
	if filter.MatchResult != "" {
		args = append(args, filter.MatchResult)
		query += fmt.Sprintf(" AND match_result = $%d", len(args))
	}
	args = append(args, filter.Limit)
	query += fmt.Sprintf(" ORDER BY id ASC LIMIT $%d", len(args))

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("recon: list entries: %w", err)
	}
	defer rows.Close()
	var entries []Entry
	for rows.Next() {
		var entry Entry
		if err := rows.Scan(
			&entry.ID, &entry.TenantID, &entry.BatchID, &entry.PlatformOrderID, &entry.ChannelOrderID,
			&entry.PlatformAmountMinor, &entry.ChannelAmountMinor, &entry.Currency, &entry.Direction,
			&entry.MatchResult, &entry.DepositDiffID, &entry.CreatedAt, &entry.ClosedAt, &entry.ClosedBy, &entry.Resolution,
		); err != nil {
			return nil, fmt.Errorf("recon: scan entry: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("recon: iterate entries: %w", err)
	}
	return entries, nil
}

// CloseEntry closes a non-matched, open entry and its linked deposit diff in the
// same transaction. Repeated closure is an error.
func (s *Store) CloseEntry(ctx context.Context, tenantID string, entryID int64, operatorID, resolution string) error {
	if strings.TrimSpace(operatorID) == "" || strings.TrimSpace(resolution) == "" {
		return fmt.Errorf("recon: operator_id and resolution are required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("recon: begin close entry: %w", err)
	}
	defer tx.Rollback(ctx)

	var matchResult string
	var depositDiffID *int64
	var closedAt *time.Time
	err = tx.QueryRow(ctx, `
		SELECT match_result, deposit_diff_id, closed_at FROM recon_entries
		WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, entryID, tenantID).
		Scan(&matchResult, &depositDiffID, &closedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("recon: entry %d not found", entryID)
	}
	if err != nil {
		return fmt.Errorf("recon: load entry for closure: %w", err)
	}
	if closedAt != nil {
		return fmt.Errorf("recon: entry %d already closed", entryID)
	}
	if matchResult == MatchMatched {
		return fmt.Errorf("recon: matched entry %d cannot be closed", entryID)
	}
	if depositDiffID != nil {
		if err := s.diffs.CloseDiffInTx(ctx, tx, tenantID, *depositDiffID, deposit.DiffClosure{
			OperatorID: operatorID,
			Resolution: resolution,
		}); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `
		UPDATE recon_entries
		SET closed_at = now(), closed_by = $3, resolution = $4
		WHERE id = $1 AND tenant_id = $2 AND closed_at IS NULL`,
		entryID, tenantID, operatorID, resolution)
	if err != nil {
		return fmt.Errorf("recon: close entry: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("recon: entry %d already closed", entryID)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("recon: commit close entry: %w", err)
	}
	return nil
}
