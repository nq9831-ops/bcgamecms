package recon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

var withdrawalCSVColumns = []string{
	"channel_order_id", "order_id", "amount", "currency", "status", "occurred_at",
}

type withdrawalRow struct {
	channelOrderID string
	orderID        string
	amountMinor    int64
	currency       string
	occurredAt     time.Time
}

// ImportWithdrawalCSV classifies a successful withdrawal channel statement
// without changing withdrawal or ledger state. Its batch key and content hash
// provide the same idempotency and conflict semantics as deposit imports.
func (s *Store) ImportWithdrawalCSV(ctx context.Context, in ImportInput) (string, error) {
	if strings.TrimSpace(in.TenantID) == "" || strings.TrimSpace(in.ChannelID) == "" {
		return "", fmt.Errorf("recon: tenant_id and channel_id are required")
	}
	bizDate, err := time.Parse(time.DateOnly, in.BizDate)
	if err != nil || bizDate.Format(time.DateOnly) != in.BizDate {
		return "", fmt.Errorf("recon: biz_date must be YYYY-MM-DD")
	}
	parsed, err := parseWithdrawalCSV(in.CSV)
	if err != nil {
		return "", err
	}
	for _, row := range parsed.rows {
		if row.occurredAt.UTC().Format(time.DateOnly) != in.BizDate {
			return "", fmt.Errorf("recon: channel order %q occurred_at UTC date must equal biz_date %s", row.channelOrderID, in.BizDate)
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("recon: begin withdrawal import: %w", err)
	}
	defer tx.Rollback(ctx)

	batchID := ulid.Make().String()
	err = tx.QueryRow(ctx, `
		INSERT INTO recon_batches
			(id, tenant_id, biz_date, channel_id, type, file_name, file_hash, status)
		VALUES ($1, $2, $3, $4, 'withdrawal', $5, $6, $7)
		ON CONFLICT (tenant_id, biz_date, channel_id, type) DO NOTHING
		RETURNING id`,
		batchID, in.TenantID, in.BizDate, in.ChannelID, in.FileName, parsed.hash, BatchMatched).Scan(&batchID)
	if errors.Is(err, pgx.ErrNoRows) {
		var existingHash string
		if err := tx.QueryRow(ctx, `
			SELECT id, file_hash FROM recon_batches
			WHERE tenant_id = $1 AND biz_date = $2 AND channel_id = $3 AND type = 'withdrawal'
			FOR UPDATE`, in.TenantID, in.BizDate, in.ChannelID).Scan(&batchID, &existingHash); err != nil {
			return "", fmt.Errorf("recon: find existing withdrawal batch: %w", err)
		}
		if existingHash != parsed.hash {
			return "", fmt.Errorf("recon: batch content conflict for tenant %q date %q channel %q", in.TenantID, in.BizDate, in.ChannelID)
		}
		if err := tx.Commit(ctx); err != nil {
			return "", fmt.Errorf("recon: commit duplicate withdrawal import: %w", err)
		}
		return batchID, nil
	}
	if err != nil {
		return "", fmt.Errorf("recon: insert withdrawal batch: %w", err)
	}

	entries := make([]Entry, 0, len(parsed.rows))
	for start := 0; start < len(parsed.rows); start += reconLookupBatchSize {
		end := min(start+reconLookupBatchSize, len(parsed.rows))
		matches, err := findWithdrawalOrdersBatch(ctx, tx, in.TenantID, in.ChannelID, parsed.rows[start:end])
		if err != nil {
			return "", err
		}
		for _, row := range parsed.rows[start:end] {
			orders := matches[row.channelOrderID]
			if len(orders) > 1 {
				return "", fmt.Errorf("recon: ambiguous withdrawal references for channel order %q", row.channelOrderID)
			}
			entry := Entry{
				TenantID: in.TenantID, BatchID: batchID,
				ChannelOrderID: &row.channelOrderID, ChannelAmountMinor: &row.amountMinor,
				Currency: row.currency, Direction: "out",
			}
			if len(orders) == 0 {
				entry.MatchResult = MatchChannelOnly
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
	orders, err := findWithdrawalOnlyOrders(ctx, tx, in.TenantID, in.ChannelID, batchID, dayStart, dayEnd)
	if err != nil {
		return "", err
	}
	platformOnlyEntries := make([]Entry, 0, len(orders))
	for _, order := range orders {
		platformOnlyEntries = append(platformOnlyEntries, Entry{
			TenantID: in.TenantID, BatchID: batchID,
			PlatformOrderID: &order.id, PlatformAmountMinor: &order.amountMinor,
			Currency: order.currency, Direction: "out", MatchResult: MatchPlatformOnly,
		})
	}
	if err := insertEntries(ctx, tx, platformOnlyEntries); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE recon_batches SET row_count = $2, total_minor = $3, finished_at = now()
		WHERE id = $1`, batchID, len(parsed.rows), parsed.totalMinor); err != nil {
		return "", fmt.Errorf("recon: finish withdrawal batch: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("recon: commit withdrawal import: %w", err)
	}
	return batchID, nil
}

type parsedWithdrawalCSV struct {
	rows       []withdrawalRow
	hash       string
	totalMinor int64
}

func parseWithdrawalCSV(data []byte) (parsedWithdrawalCSV, error) {
	if len(data) > maxCSVSize {
		return parsedWithdrawalCSV{}, fmt.Errorf("recon: CSV exceeds %d bytes", maxCSVSize)
	}
	if !utf8.Valid(data) {
		return parsedWithdrawalCSV{}, fmt.Errorf("recon: CSV must be valid UTF-8")
	}
	reader := csv.NewReader(bytes.NewReader(data))
	reader.FieldsPerRecord = len(withdrawalCSVColumns)
	header, err := reader.Read()
	if err != nil {
		return parsedWithdrawalCSV{}, fmt.Errorf("recon: read withdrawal CSV header: %w", err)
	}
	for i, column := range withdrawalCSVColumns {
		if header[i] != column {
			return parsedWithdrawalCSV{}, fmt.Errorf("recon: withdrawal CSV column %d must be %q", i+1, column)
		}
	}
	var parsed parsedWithdrawalCSV
	seen := make(map[string]struct{})
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return parsedWithdrawalCSV{}, fmt.Errorf("recon: read withdrawal CSV row: %w", err)
		}
		if strings.TrimSpace(record[0]) == "" {
			return parsedWithdrawalCSV{}, fmt.Errorf("recon: withdrawal channel_order_id is required")
		}
		if _, exists := seen[record[0]]; exists {
			return parsedWithdrawalCSV{}, fmt.Errorf("recon: duplicate withdrawal channel_order_id %q", record[0])
		}
		seen[record[0]] = struct{}{}
		amount, err := strconv.ParseInt(record[2], 10, 64)
		if err != nil || amount <= 0 {
			return parsedWithdrawalCSV{}, fmt.Errorf("recon: withdrawal amount must be a positive integer")
		}
		if strings.TrimSpace(record[3]) == "" {
			return parsedWithdrawalCSV{}, fmt.Errorf("recon: withdrawal currency is required")
		}
		if !strings.EqualFold(record[4], "SUCCESS") {
			return parsedWithdrawalCSV{}, fmt.Errorf("recon: unsupported withdrawal channel status %q", record[4])
		}
		occurredAt, err := time.Parse(time.RFC3339, record[5])
		if err != nil {
			return parsedWithdrawalCSV{}, fmt.Errorf("recon: withdrawal occurred_at must be RFC3339: %w", err)
		}
		if amount > math.MaxInt64-parsed.totalMinor {
			return parsedWithdrawalCSV{}, fmt.Errorf("recon: withdrawal total_minor overflows int64")
		}
		parsed.totalMinor += amount
		parsed.rows = append(parsed.rows, withdrawalRow{
			channelOrderID: record[0], orderID: record[1], amountMinor: amount,
			currency: record[3], occurredAt: occurredAt,
		})
	}
	parsed.hash = fmt.Sprintf("%x", sha256.Sum256(data))
	return parsed, nil
}

func findWithdrawalOrdersBatch(ctx context.Context, tx pgx.Tx, tenantID, channelID string, rows []withdrawalRow) (map[string][]platformOrder, error) {
	channelIDs := make([]string, 0, len(rows))
	orderIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		channelIDs = append(channelIDs, row.channelOrderID)
		if row.orderID != "" {
			orderIDs = append(orderIDs, row.orderID)
		}
	}
	orderRows, err := tx.Query(ctx, `
		SELECT id, amount_minor, currency, COALESCE(payout_ref, '')
		FROM withdrawal_orders
		WHERE tenant_id = $1 AND payout_channel = $2 AND status IN (3, 4)
		  AND (payout_ref = ANY($3::text[]) OR id = ANY($4::text[]))
		ORDER BY id`, tenantID, channelID, channelIDs, orderIDs)
	if err != nil {
		return nil, fmt.Errorf("recon: find withdrawal orders: %w", err)
	}
	defer orderRows.Close()

	byChannel := make(map[string][]platformOrder)
	byID := make(map[string]platformOrder)
	for orderRows.Next() {
		var order platformOrder
		if err := orderRows.Scan(&order.id, &order.amountMinor, &order.currency, &order.channelOrderID); err != nil {
			return nil, fmt.Errorf("recon: scan withdrawal order: %w", err)
		}
		if order.channelOrderID != "" {
			byChannel[order.channelOrderID] = append(byChannel[order.channelOrderID], order)
		}
		byID[order.id] = order
	}
	if err := orderRows.Err(); err != nil {
		return nil, fmt.Errorf("recon: iterate withdrawal orders: %w", err)
	}

	matches := make(map[string][]platformOrder, len(rows))
	for _, row := range rows {
		seen := make(map[string]struct{}, 2)
		for _, order := range byChannel[row.channelOrderID] {
			seen[order.id] = struct{}{}
			matches[row.channelOrderID] = append(matches[row.channelOrderID], order)
		}
		if order, ok := byID[row.orderID]; ok {
			if _, exists := seen[order.id]; !exists {
				matches[row.channelOrderID] = append(matches[row.channelOrderID], order)
			}
		}
	}
	return matches, nil
}

func findWithdrawalOnlyOrders(ctx context.Context, tx pgx.Tx, tenantID, channelID, batchID string, dayStart, dayEnd time.Time) ([]platformOrder, error) {
	rows, err := tx.Query(ctx, `
		SELECT o.id, o.amount_minor, o.currency FROM withdrawal_orders o
		WHERE o.tenant_id = $1 AND o.payout_channel = $2 AND o.status IN (3, 4)
		  AND COALESCE(o.paid_at, o.created_at) >= $4
		  AND COALESCE(o.paid_at, o.created_at) < $5
		  AND NOT EXISTS (
			SELECT 1 FROM recon_entries e WHERE e.batch_id = $3 AND e.platform_order_id = o.id
		  )
		ORDER BY o.id`, tenantID, channelID, batchID, dayStart, dayEnd)
	if err != nil {
		return nil, fmt.Errorf("recon: find withdrawal-only orders: %w", err)
	}
	defer rows.Close()
	return scanPlatformOrders(rows)
}

func scanPlatformOrders(rows pgx.Rows) ([]platformOrder, error) {
	var orders []platformOrder
	for rows.Next() {
		var order platformOrder
		if err := rows.Scan(&order.id, &order.amountMinor, &order.currency); err != nil {
			return nil, fmt.Errorf("recon: scan withdrawal order: %w", err)
		}
		orders = append(orders, order)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("recon: iterate withdrawal orders: %w", err)
	}
	return orders, nil
}
