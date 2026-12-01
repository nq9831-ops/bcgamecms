package recon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// IntegrityKindBalanceMismatch identifies stored balances that differ from postings.
	IntegrityKindBalanceMismatch = "balance_mismatch"
	// IntegrityKindDepositMissingJournal identifies credited deposits without a journal.
	IntegrityKindDepositMissingJournal = "deposit_missing_journal"
	// IntegrityKindWithdrawMissingJournal identifies paid withdrawals without a settlement journal.
	IntegrityKindWithdrawMissingJournal = "withdraw_missing_journal"
	// IntegrityKindBetMissingSettleJournal identifies settled bets without a settlement journal.
	IntegrityKindBetMissingSettleJournal = "bet_missing_settle_journal"
)

// IntegrityFinding is one persisted, tenant-scoped reconciliation discrepancy.
type IntegrityFinding struct {
	ID        int64
	Kind      string
	Ref       string
	UserID    string
	Currency  string
	Details   map[string]any
	CreatedAt time.Time
}

// IntegrityReport summarizes the records inspected and discrepancies found by
// one integrity check. Findings contains the currently detected discrepancies,
// including the identifiers of any existing open findings.
type IntegrityReport struct {
	AccountsChecked int
	OrdersChecked   int
	Mismatches      int
	Findings        []IntegrityFinding
}

// CheckIntegrity compares user balances with ledger postings and verifies that
// effective terminal deposit, withdrawal, and bet orders have ledger journals.
// asOf limits posting and order scans only; balances are current snapshots.
// It only writes reconciliation findings; source business state is never changed.
func (s *Store) CheckIntegrity(ctx context.Context, tenantID string, asOf time.Time) (IntegrityReport, error) {
	if strings.TrimSpace(tenantID) == "" {
		return IntegrityReport{}, fmt.Errorf("recon: tenant_id is required")
	}
	asOf = asOf.UTC()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return IntegrityReport{}, fmt.Errorf("recon: begin integrity check: %w", err)
	}
	defer tx.Rollback(ctx)

	report, err := loadIntegrityBalances(ctx, tx, tenantID, asOf)
	if err != nil {
		return IntegrityReport{}, err
	}
	ordersChecked, orderFindings, err := loadIntegrityOrders(ctx, tx, tenantID, asOf)
	if err != nil {
		return IntegrityReport{}, err
	}
	report.OrdersChecked = ordersChecked
	report.Findings = append(report.Findings, orderFindings...)

	if err := persistIntegrityFindings(ctx, tx, tenantID, report.Findings); err != nil {
		return IntegrityReport{}, err
	}
	report.Mismatches = len(report.Findings)
	if err := tx.Commit(ctx); err != nil {
		return IntegrityReport{}, fmt.Errorf("recon: commit integrity check: %w", err)
	}
	return report, nil
}

func loadIntegrityBalances(ctx context.Context, tx pgx.Tx, tenantID string, asOf time.Time) (IntegrityReport, error) {
	rows, err := tx.Query(ctx, `
		SELECT a.id, a.user_id, a.currency,
		       COALESCE(SUM(CASE WHEN p.bucket = 1 AND p.direction = 'C' THEN p.amount_minor
		                         WHEN p.bucket = 1 AND p.direction = 'D' THEN -p.amount_minor ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN p.bucket = 2 AND p.direction = 'C' THEN p.amount_minor
		                         WHEN p.bucket = 2 AND p.direction = 'D' THEN -p.amount_minor ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN p.bucket = 3 AND p.direction = 'C' THEN p.amount_minor
		                         WHEN p.bucket = 3 AND p.direction = 'D' THEN -p.amount_minor ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN p.bucket = 4 AND p.direction = 'C' THEN p.amount_minor
		                         WHEN p.bucket = 4 AND p.direction = 'D' THEN -p.amount_minor ELSE 0 END), 0),
		       b.available_minor, b.frozen_minor, b.pending_minor, b.bonus_locked_minor
		FROM ledger_accounts a
		LEFT JOIN account_balances b ON b.account_id = a.id
		LEFT JOIN ledger_postings p ON p.account_id = a.id AND p.created_at <= $2
		WHERE a.tenant_id = $1 AND a.owner_type = 1
		GROUP BY a.id, a.user_id, a.currency, b.available_minor, b.frozen_minor, b.pending_minor, b.bonus_locked_minor
		ORDER BY a.id`, tenantID, asOf)
	if err != nil {
		return IntegrityReport{}, fmt.Errorf("recon: check balances: %w", err)
	}
	defer rows.Close()

	var report IntegrityReport
	for rows.Next() {
		var accountID int64
		var finding IntegrityFinding
		var expected [4]int64
		var actual [4]*int64
		if err := rows.Scan(
			&accountID, &finding.UserID, &finding.Currency,
			&expected[0], &expected[1], &expected[2], &expected[3],
			&actual[0], &actual[1], &actual[2], &actual[3],
		); err != nil {
			return IntegrityReport{}, fmt.Errorf("recon: scan balance: %w", err)
		}
		report.AccountsChecked++
		if actual[0] != nil {
			values := [4]int64{*actual[0], *actual[1], *actual[2], *actual[3]}
			if expected == values {
				continue
			}
		}
		finding.Kind = IntegrityKindBalanceMismatch
		finding.Ref = fmt.Sprint(accountID)
		actualDetails := map[string]any{
			"available_minor": nil, "frozen_minor": nil,
			"pending_minor": nil, "bonus_locked_minor": nil,
		}
		if actual[0] != nil {
			actualDetails = map[string]any{
				"available_minor": *actual[0], "frozen_minor": *actual[1],
				"pending_minor": *actual[2], "bonus_locked_minor": *actual[3],
			}
		}
		finding.Details = map[string]any{
			"expected": map[string]int64{
				"available_minor": expected[0], "frozen_minor": expected[1],
				"pending_minor": expected[2], "bonus_locked_minor": expected[3],
			},
			"actual": actualDetails,
		}
		report.Findings = append(report.Findings, finding)
	}
	if err := rows.Err(); err != nil {
		return IntegrityReport{}, fmt.Errorf("recon: iterate balances: %w", err)
	}
	return report, nil
}

func loadIntegrityOrders(ctx context.Context, tx pgx.Tx, tenantID string, asOf time.Time) (int, []IntegrityFinding, error) {
	var findings []IntegrityFinding
	var checked int
	for _, loader := range []func(context.Context, pgx.Tx, string, time.Time) ([]IntegrityFinding, int, error){
		loadDepositIntegrityFindings, loadWithdrawIntegrityFindings, loadBetIntegrityFindings,
	} {
		loaded, count, err := loader(ctx, tx, tenantID, asOf)
		if err != nil {
			return 0, nil, err
		}
		checked += count
		findings = append(findings, loaded...)
	}
	return checked, findings, nil
}

func loadDepositIntegrityFindings(ctx context.Context, tx pgx.Tx, tenantID string, asOf time.Time) ([]IntegrityFinding, int, error) {
	rows, err := tx.Query(ctx, `
		SELECT o.id, o.user_id, o.currency,
		       NOT EXISTS (
			SELECT 1 FROM ledger_idempotency i
			WHERE i.journal_no = 'deposit:' || o.id AND i.tenant_id = o.tenant_id AND i.journal_id IS NOT NULL
		       ) AS missing
		FROM deposit_orders o
		WHERE o.tenant_id = $1 AND o.status = 4
		  AND COALESCE(o.credited_at, o.paid_at, o.created_at) <= $2
		ORDER BY o.id`, tenantID, asOf)
	if err != nil {
		return nil, 0, fmt.Errorf("recon: check deposit journals: %w", err)
	}
	defer rows.Close()
	return scanIntegrityOrderFindings(rows, IntegrityKindDepositMissingJournal)
}

func loadWithdrawIntegrityFindings(ctx context.Context, tx pgx.Tx, tenantID string, asOf time.Time) ([]IntegrityFinding, int, error) {
	rows, err := tx.Query(ctx, `
		SELECT o.id, o.user_id, o.currency,
		       NOT EXISTS (
			SELECT 1 FROM ledger_idempotency i
			WHERE i.journal_no = 'withdraw-settle:' || o.id AND i.tenant_id = o.tenant_id AND i.journal_id IS NOT NULL
		       ) AS missing
		FROM withdrawal_orders o
		WHERE o.tenant_id = $1 AND o.status = 5
		  AND COALESCE(o.paid_at, o.created_at) <= $2
		ORDER BY o.id`, tenantID, asOf)
	if err != nil {
		return nil, 0, fmt.Errorf("recon: check withdrawal journals: %w", err)
	}
	defer rows.Close()
	return scanIntegrityOrderFindings(rows, IntegrityKindWithdrawMissingJournal)
}

func loadBetIntegrityFindings(ctx context.Context, tx pgx.Tx, tenantID string, asOf time.Time) ([]IntegrityFinding, int, error) {
	rows, err := tx.Query(ctx, `
		SELECT o.id, o.user_id, o.currency,
		       NOT EXISTS (
			SELECT 1 FROM ledger_idempotency i
			WHERE i.journal_no = 'settle:' || o.id AND i.tenant_id = o.tenant_id AND i.journal_id IS NOT NULL
		       ) AS missing
		FROM bets o
		WHERE o.tenant_id = $1 AND o.status = 4
		  AND COALESCE(o.settled_at, o.placed_at) <= $2
		ORDER BY o.id`, tenantID, asOf)
	if err != nil {
		return nil, 0, fmt.Errorf("recon: check bet settlement journals: %w", err)
	}
	defer rows.Close()
	return scanIntegrityOrderFindings(rows, IntegrityKindBetMissingSettleJournal)
}

func scanIntegrityOrderFindings(rows pgx.Rows, kind string) ([]IntegrityFinding, int, error) {
	var findings []IntegrityFinding
	checked := 0
	for rows.Next() {
		var finding IntegrityFinding
		var missing bool
		if err := rows.Scan(&finding.Ref, &finding.UserID, &finding.Currency, &missing); err != nil {
			return nil, 0, fmt.Errorf("recon: scan order integrity finding: %w", err)
		}
		checked++
		if !missing {
			continue
		}
		finding.Kind = kind
		finding.Details = map[string]any{}
		findings = append(findings, finding)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("recon: iterate order integrity findings: %w", err)
	}
	return findings, checked, nil
}

func persistIntegrityFindings(ctx context.Context, tx pgx.Tx, tenantID string, findings []IntegrityFinding) error {
	if len(findings) == 0 {
		return nil
	}
	for start := 0; start < len(findings); start += reconLookupBatchSize {
		end := min(start+reconLookupBatchSize, len(findings))
		var query strings.Builder
		query.WriteString(`
			INSERT INTO recon_integrity_findings (tenant_id, kind, ref, user_id, currency, details)
			VALUES `)
		args := make([]any, 0, (end-start)*6)
		for i := range findings[start:end] {
			finding := &findings[start+i]
			details, err := json.Marshal(finding.Details)
			if err != nil {
				return fmt.Errorf("recon: encode integrity finding: %w", err)
			}
			if i > 0 {
				query.WriteByte(',')
			}
			base := len(args)
			fmt.Fprintf(&query, "($%d,$%d,$%d,$%d,$%d,$%d)", base+1, base+2, base+3, base+4, base+5, base+6)
			args = append(args, tenantID, finding.Kind, finding.Ref, finding.UserID, finding.Currency, details)
		}
		query.WriteString(` ON CONFLICT DO NOTHING`)
		if _, err := tx.Exec(ctx, query.String(), args...); err != nil {
			return fmt.Errorf("recon: persist integrity findings: %w", err)
		}
	}

	kinds := make([]string, 0, len(findings))
	refs := make([]string, 0, len(findings))
	for _, finding := range findings {
		kinds = append(kinds, finding.Kind)
		refs = append(refs, finding.Ref)
	}
	rows, err := tx.Query(ctx, `
		SELECT id, kind, ref, created_at, details
		FROM recon_integrity_findings
		WHERE tenant_id = $1 AND status = 1
		  AND (kind, ref) IN (SELECT * FROM unnest($2::text[], $3::text[]))`,
		tenantID, kinds, refs)
	if err != nil {
		return fmt.Errorf("recon: load persisted integrity findings: %w", err)
	}
	defer rows.Close()
	persisted := make(map[string]IntegrityFinding, len(findings))
	for rows.Next() {
		var finding IntegrityFinding
		var raw []byte
		if err := rows.Scan(&finding.ID, &finding.Kind, &finding.Ref, &finding.CreatedAt, &raw); err != nil {
			return fmt.Errorf("recon: scan persisted integrity finding: %w", err)
		}
		finding.Details, err = decodeIntegrityDetails(raw)
		if err != nil {
			return fmt.Errorf("recon: decode persisted integrity finding: %w", err)
		}
		persisted[finding.Kind+"\x00"+finding.Ref] = finding
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("recon: iterate persisted integrity findings: %w", err)
	}
	for i := range findings {
		finding, ok := persisted[findings[i].Kind+"\x00"+findings[i].Ref]
		if !ok {
			return fmt.Errorf("recon: open integrity finding disappeared during check")
		}
		finding.CreatedAt = finding.CreatedAt.UTC()
		findings[i].ID = finding.ID
		findings[i].CreatedAt = finding.CreatedAt
		findings[i].Details = finding.Details
	}
	return nil
}

func decodeIntegrityDetails(data []byte) (map[string]any, error) {
	var details map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&details); err != nil {
		return nil, err
	}
	return normalizeIntegrityNumbers(details).(map[string]any), nil
}

func normalizeIntegrityNumbers(value any) any {
	switch value := value.(type) {
	case json.Number:
		if integer, err := strconv.ParseInt(value.String(), 10, 64); err == nil {
			return integer
		}
		return value
	case map[string]any:
		for key, child := range value {
			value[key] = normalizeIntegrityNumbers(child)
		}
		return value
	case []any:
		for i, child := range value {
			value[i] = normalizeIntegrityNumbers(child)
		}
		return value
	default:
		return value
	}
}

// ListIntegrityFindings lists only open findings for a tenant in ascending id
// order. A non-positive limit defaults to 100.
func (s *Store) ListIntegrityFindings(ctx context.Context, tenantID string, limit int) ([]IntegrityFinding, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, kind, ref, user_id, currency, details, created_at
		FROM recon_integrity_findings
		WHERE tenant_id = $1 AND status = 1
		ORDER BY id ASC LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("recon: list integrity findings: %w", err)
	}
	defer rows.Close()
	var findings []IntegrityFinding
	for rows.Next() {
		var finding IntegrityFinding
		var userID, currency *string
		var details []byte
		if err := rows.Scan(&finding.ID, &finding.Kind, &finding.Ref, &userID, &currency, &details, &finding.CreatedAt); err != nil {
			return nil, fmt.Errorf("recon: scan integrity finding: %w", err)
		}
		finding.Details, err = decodeIntegrityDetails(details)
		if err != nil {
			return nil, fmt.Errorf("recon: decode integrity finding %d: %w", finding.ID, err)
		}
		if userID != nil {
			finding.UserID = *userID
		}
		if currency != nil {
			finding.Currency = *currency
		}
		finding.CreatedAt = finding.CreatedAt.UTC()
		findings = append(findings, finding)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("recon: iterate integrity findings: %w", err)
	}
	return findings, nil
}

// CloseIntegrityFinding closes an open finding. Missing, already closed, and
// other-tenant findings are errors.
func (s *Store) CloseIntegrityFinding(ctx context.Context, tenantID string, id int64, operatorID, resolution string) error {
	if strings.TrimSpace(operatorID) == "" || strings.TrimSpace(resolution) == "" {
		return fmt.Errorf("recon: operator_id and resolution are required")
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE recon_integrity_findings
		SET status = 2, closed_at = now(), operator_id = $3, resolution = $4
		WHERE tenant_id = $2 AND id = $1 AND status = 1`, id, tenantID, operatorID, resolution)
	if err != nil {
		return fmt.Errorf("recon: close integrity finding: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("recon: integrity finding is not open")
	}
	return nil
}
