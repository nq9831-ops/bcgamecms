package recon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type integrityFixture struct {
	reconFixture
	ledgerPool   *pgxpool.Pool
	withdrawPool *pgxpool.Pool
	gamePool     *pgxpool.Pool
}

func setupIntegrity(t testing.TB) integrityFixture {
	t.Helper()
	return setupIntegrityWithTracer(t, nil)
}

func setupIntegrityWithTracer(t testing.TB, tracer pgx.QueryTracer) integrityFixture {
	t.Helper()
	f := setupReconWithTracer(t, tracer)
	ledgerPool := mustReconPoolWithTracer(t, "", "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=ledger", tracer)
	withdrawPool := mustReconPoolWithTracer(t, "", "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=withdraw", tracer)
	gamePool := mustReconPoolWithTracer(t, "", "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=game", tracer)
	t.Cleanup(func() {
		ledgerPool.Close()
		withdrawPool.Close()
		gamePool.Close()
	})
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `
		DROP SCHEMA IF EXISTS ledger CASCADE;
		DROP SCHEMA IF EXISTS withdraw CASCADE;
		DROP SCHEMA IF EXISTS game CASCADE;
		CREATE SCHEMA ledger;
		CREATE SCHEMA withdraw;
		CREATE SCHEMA game;`); err != nil {
		t.Fatalf("create integrity schemas: %v", err)
	}
	t.Cleanup(func() {
		if _, err := f.pool.Exec(ctx, `
			DROP SCHEMA IF EXISTS ledger CASCADE;
			DROP SCHEMA IF EXISTS withdraw CASCADE;
			DROP SCHEMA IF EXISTS game CASCADE;`); err != nil {
			t.Errorf("cleanup integrity schemas: %v", err)
		}
	})
	runReconMigration(t, ledgerPool, "../../db/ledger/migrations/001_init.sql")
	runReconMigration(t, ledgerPool, "../../db/ledger/migrations/002_platform_subjects.sql")
	runReconMigration(t, withdrawPool, "../../db/withdraw/migrations/001_init.sql")
	runReconMigration(t, withdrawPool, "../../db/withdraw/migrations/002_payout.sql")
	runReconMigration(t, withdrawPool, "../../db/withdraw/migrations/006_recon_indexes.sql")
	runReconMigration(t, gamePool, "../../db/game/migrations/001_init.sql")
	runReconMigration(t, gamePool, "../../db/game/migrations/002_settlements.sql")
	runReconMigration(t, gamePool, "../../db/game/migrations/003_tables.sql")
	runReconMigration(t, gamePool, "../../db/game/migrations/004_active_round_unique.sql")
	runReconMigration(t, gamePool, "../../db/game/migrations/006_recon_indexes.sql")
	runReconMigration(t, f.pool, "../../db/recon/migrations/002_integrity.sql")
	return integrityFixture{
		reconFixture: f,
		ledgerPool:   ledgerPool,
		withdrawPool: withdrawPool,
		gamePool:     gamePool,
	}
}

func TestCheckIntegrityCleanAndFourMismatches(t *testing.T) {
	f := setupIntegrity(t)
	ctx := context.Background()
	asOf := time.Now().UTC()
	clean, err := f.store.CheckIntegrity(ctx, "t1", asOf)
	if err != nil || clean.Mismatches != 0 {
		t.Fatalf("clean=%+v err=%v", clean, err)
	}

	seedBalancedAccount(t, f)
	seedDepositWithoutJournal(t, f, "d-missing", "t1", 4, asOf.Add(-time.Minute))
	seedWithdrawalWithoutJournal(t, f, "w-missing", "t1", 5, asOf.Add(-time.Minute))
	seedBetWithoutJournal(t, f, "b-missing", "t1", 4, asOf.Add(-time.Minute))
	// A journal belonging to another tenant must not satisfy the deposit check.
	seedJournal(t, f, "t2", "deposit:d-missing", 100)
	tamperBalance(t, f)

	report, err := f.store.CheckIntegrity(ctx, "t1", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if report.Mismatches != 4 || len(report.Findings) != 4 {
		t.Fatalf("mismatches=%d findings=%+v", report.Mismatches, report.Findings)
	}
	if report.AccountsChecked != 1 || report.OrdersChecked != 3 {
		t.Fatalf("accounts=%d orders=%d, want 1 and 3", report.AccountsChecked, report.OrdersChecked)
	}
	balance := assertFinding(t, report, "balance_mismatch", "1")
	if balance.UserID != "u1" || balance.Currency != "CNY" {
		t.Fatalf("balance identity=%+v", balance)
	}
	assertFindingBuckets(t, balance, map[string]int64{
		"available_minor": 1000, "frozen_minor": 200, "pending_minor": 300, "bonus_locked_minor": 400,
	}, map[string]int64{
		"available_minor": 1001, "frozen_minor": 200, "pending_minor": 300, "bonus_locked_minor": 400,
	})
	for _, tc := range []struct{ kind, ref string }{
		{kind: "deposit_missing_journal", ref: "d-missing"},
		{kind: "withdraw_missing_journal", ref: "w-missing"},
		{kind: "bet_missing_settle_journal", ref: "b-missing"},
	} {
		finding := assertFinding(t, report, tc.kind, tc.ref)
		if finding.UserID != "u1" || finding.Currency != "CNY" {
			t.Fatalf("order identity=%+v", finding)
		}
	}
}

func TestIntegrityFindingDetailsPreserveInt64BeyondFloat64Precision(t *testing.T) {
	f := setupIntegrity(t)
	ctx := context.Background()
	seedBalancedAccount(t, f)
	const amount = int64(9007199254740993)
	if _, err := f.ledgerPool.Exec(ctx, `UPDATE account_balances SET available_minor=$1`, amount); err != nil {
		t.Fatal(err)
	}

	report, err := f.store.CheckIntegrity(ctx, "t1", time.Now().UTC())
	if err != nil || report.Mismatches != 1 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	finding := assertFinding(t, report, IntegrityKindBalanceMismatch, "1")
	actual, ok := finding.Details["actual"].(map[string]any)
	if !ok {
		t.Fatalf("actual=%#v, want object", finding.Details["actual"])
	}
	if got, ok := actual["available_minor"].(int64); !ok || got != amount {
		t.Fatalf("check actual.available_minor=%#v, want int64(%d)", actual["available_minor"], amount)
	}

	listed, err := f.store.ListIntegrityFindings(ctx, "t1", 0)
	if err != nil || len(listed) != 1 {
		t.Fatalf("listed=%+v err=%v", listed, err)
	}
	actual, ok = listed[0].Details["actual"].(map[string]any)
	if !ok {
		t.Fatalf("listed actual=%#v, want object", listed[0].Details["actual"])
	}
	if got, ok := actual["available_minor"].(int64); !ok || got != amount {
		t.Fatalf("list actual.available_minor=%#v, want int64(%d)", actual["available_minor"], amount)
	}
}

func TestCheckIntegrityIdempotentAndReappearsAfterClosure(t *testing.T) {
	f := setupIntegrity(t)
	ctx := context.Background()
	asOf := time.Now().UTC()
	seedDepositWithoutJournal(t, f, "d-missing", "t1", 4, asOf.Add(-time.Minute))

	first, err := f.store.CheckIntegrity(ctx, "t1", asOf)
	if err != nil || first.Mismatches != 1 {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	second, err := f.store.CheckIntegrity(ctx, "t1", asOf)
	if err != nil || second.Mismatches != 1 || second.Findings[0].ID != first.Findings[0].ID {
		t.Fatalf("second=%+v first=%+v err=%v", second, first, err)
	}
	if got := queryCount(t, f.pool, `SELECT count(*) FROM recon_integrity_findings`); got != 1 {
		t.Fatalf("persisted findings=%d, want 1", got)
	}

	if err := f.store.CloseIntegrityFinding(ctx, "t1", first.Findings[0].ID, "operator-1", "journal repaired"); err != nil {
		t.Fatalf("CloseIntegrityFinding: %v", err)
	}
	open, err := f.store.ListIntegrityFindings(ctx, "t1", 0)
	if err != nil || len(open) != 0 {
		t.Fatalf("open after close=%+v err=%v", open, err)
	}
	var operatorID, resolution string
	var closedAt *time.Time
	if err := f.pool.QueryRow(ctx, `
		SELECT operator_id, resolution, closed_at FROM recon_integrity_findings WHERE id = $1`, first.Findings[0].ID).
		Scan(&operatorID, &resolution, &closedAt); err != nil {
		t.Fatal(err)
	}
	if operatorID != "operator-1" || resolution != "journal repaired" || closedAt == nil {
		t.Fatalf("closure=%q %q %v", operatorID, resolution, closedAt)
	}

	third, err := f.store.CheckIntegrity(ctx, "t1", asOf)
	if err != nil || third.Mismatches != 1 || third.Findings[0].ID == first.Findings[0].ID {
		t.Fatalf("third=%+v err=%v", third, err)
	}
	if got := queryCount(t, f.pool, `SELECT count(*) FROM recon_integrity_findings`); got != 2 {
		t.Fatalf("persisted findings after recurrence=%d, want 2", got)
	}
}

func TestListIntegrityFindingsDefaultLimitOpenAndTenantIsolation(t *testing.T) {
	f := setupIntegrity(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO recon_integrity_findings (tenant_id, kind, ref)
		SELECT 't1', 'balance_mismatch', 'account-' || n FROM generate_series(1, 105) AS n;
		INSERT INTO recon_integrity_findings (tenant_id, kind, ref)
		VALUES ('t2', 'balance_mismatch', 'account-1');`); err != nil {
		t.Fatal(err)
	}
	findings, err := f.store.ListIntegrityFindings(ctx, "t1", 0)
	if err != nil || len(findings) != 100 {
		t.Fatalf("default findings=%d err=%v, want 100", len(findings), err)
	}
	limited, err := f.store.ListIntegrityFindings(ctx, "t1", 2)
	if err != nil || len(limited) != 2 {
		t.Fatalf("limited findings=%d err=%v, want 2", len(limited), err)
	}
	otherTenant, err := f.store.ListIntegrityFindings(ctx, "t2", 0)
	if err != nil || len(otherTenant) != 1 {
		t.Fatalf("other tenant findings=%+v err=%v", otherTenant, err)
	}
	if err := f.store.CloseIntegrityFinding(ctx, "t1", limited[0].ID, "operator", "done"); err != nil {
		t.Fatal(err)
	}
	remaining, err := f.store.ListIntegrityFindings(ctx, "t1", 0)
	if err != nil || len(remaining) != 100 {
		t.Fatalf("remaining findings=%d err=%v, want 100", len(remaining), err)
	}
	for _, finding := range remaining {
		if finding.ID == limited[0].ID {
			t.Fatal("closed finding must not be listed")
		}
	}
}

func TestCloseIntegrityFindingRejectsMissingClosedAndBlank(t *testing.T) {
	f := setupIntegrity(t)
	ctx := context.Background()
	seedDepositWithoutJournal(t, f, "d-missing", "t1", 4, time.Now().UTC())
	report, err := f.store.CheckIntegrity(ctx, "t1", time.Now().UTC())
	if err != nil || len(report.Findings) != 1 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	id := report.Findings[0].ID
	if err := f.store.CloseIntegrityFinding(ctx, "t2", id, "operator", "done"); err == nil {
		t.Fatal("other tenant must not close finding")
	}
	if err := f.store.CloseIntegrityFinding(ctx, "t1", id, "", "done"); err == nil {
		t.Fatal("empty operator must fail")
	}
	if err := f.store.CloseIntegrityFinding(ctx, "t1", id, "operator", " "); err == nil {
		t.Fatal("blank resolution must fail")
	}
	if err := f.store.CloseIntegrityFinding(ctx, "t1", id, "operator", "done"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CloseIntegrityFinding(ctx, "t1", id, "operator", "again"); err == nil {
		t.Fatal("repeated closure must fail")
	}
	if err := f.store.CloseIntegrityFinding(ctx, "t1", id+1000, "operator", "done"); err == nil {
		t.Fatal("missing finding must fail")
	}
}

func TestCheckIntegrityAcceptsJournalsAndRespectsCutoffAndStatuses(t *testing.T) {
	f := setupIntegrity(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seedBalancedAccount(t, f)
	seedDepositWithoutJournal(t, f, "d-ok", "t1", 4, now.Add(-time.Hour))
	seedWithdrawalWithoutJournal(t, f, "w-ok", "t1", 5, now.Add(-time.Hour))
	seedBetWithoutJournal(t, f, "b-ok", "t1", 4, now.Add(-time.Hour))
	seedJournal(t, f, "t1", "deposit:d-ok", 100)
	seedJournal(t, f, "t1", "withdraw-settle:w-ok", 100)
	seedJournal(t, f, "t1", "settle:b-ok", 100)
	// Non-terminal orders do not require journals.
	seedDepositWithoutJournal(t, f, "d-paid", "t1", 3, now.Add(-time.Hour))
	seedWithdrawalWithoutJournal(t, f, "w-paying", "t1", 4, now.Add(-time.Hour))
	seedBetWithoutJournal(t, f, "b-accepted", "t1", 2, now.Add(-time.Hour))
	// Terminal orders after the cutoff are excluded.
	seedDepositWithoutJournal(t, f, "d-future", "t1", 4, now.Add(time.Hour))
	seedWithdrawalWithoutJournal(t, f, "w-future", "t1", 5, now.Add(time.Hour))
	seedBetWithoutJournal(t, f, "b-future", "t1", 4, now.Add(time.Hour))

	report, err := f.store.CheckIntegrity(ctx, "t1", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if report.Mismatches != 0 || report.OrdersChecked != 3 || report.AccountsChecked != 1 {
		t.Fatalf("report=%+v, want three checked terminal orders and no mismatches", report)
	}
	earlier, err := f.store.CheckIntegrity(ctx, "t1", now.Add(-2*time.Hour))
	if err != nil || earlier.AccountsChecked != 1 || earlier.OrdersChecked != 0 {
		t.Fatalf("earlier=%+v err=%v", earlier, err)
	}
	// The current balance is intentionally compared with an empty posting scan;
	// this asserts the cutoff boundary, not a historical balance snapshot.
	if earlier.Mismatches != 1 || earlier.Findings[0].Kind != IntegrityKindBalanceMismatch {
		t.Fatalf("earlier findings=%+v, want current snapshot vs cutoff postings", earlier.Findings)
	}
}

func TestCheckIntegrityAsOfOnlyLimitsPostingScan(t *testing.T) {
	f := setupIntegrity(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seedBalancedAccount(t, f)
	if _, err := f.ledgerPool.Exec(ctx, `UPDATE ledger_accounts SET created_at=$1::timestamptz WHERE id=1`, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ledgerPool.Exec(ctx, `UPDATE ledger_postings SET created_at=$1::timestamptz WHERE account_id=1`, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	report, err := f.store.CheckIntegrity(ctx, "t1", now)
	if err != nil {
		t.Fatal(err)
	}
	if report.AccountsChecked != 1 || report.Mismatches != 0 {
		t.Fatalf("report=%+v, want current account checked against cutoff postings", report)
	}
}

func TestCheckIntegrityReportsMissingBalanceSnapshot(t *testing.T) {
	f := setupIntegrity(t)
	ctx := context.Background()
	seedBalancedAccount(t, f)
	var accountID int64
	if err := f.ledgerPool.QueryRow(ctx, `
		INSERT INTO ledger_accounts (tenant_id, owner_type, user_id, currency, kind, subject, normal_side)
		VALUES ('t1', 1, 'u2', 'CNY', 1, 'USER_WALLET', 'C') RETURNING id`).Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	report, err := f.store.CheckIntegrity(ctx, "t1", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if report.AccountsChecked != 2 || report.Mismatches != 1 {
		t.Fatalf("report=%+v, want missing snapshot finding", report)
	}
	finding := assertFinding(t, report, IntegrityKindBalanceMismatch, fmt.Sprint(accountID))
	actual, ok := finding.Details["actual"].(map[string]any)
	if !ok || len(actual) != 4 {
		t.Fatalf("actual=%#v, want four missing buckets", finding.Details["actual"])
	}
	for _, bucket := range []string{"available_minor", "frozen_minor", "pending_minor", "bonus_locked_minor"} {
		if value, exists := actual[bucket]; !exists || value != nil {
			t.Fatalf("actual[%s]=%#v (exists=%v), want nil", bucket, value, exists)
		}
	}
}

func TestCheckIntegrityRollsBackAllFindingsOnPersistenceFailure(t *testing.T) {
	f := setupIntegrity(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seedDepositWithoutJournal(t, f, "d-missing", "t1", 4, now.Add(-time.Minute))
	seedWithdrawalWithoutJournal(t, f, "w-missing", "t1", 5, now.Add(-time.Minute))
	if _, err := f.pool.Exec(ctx, `
		CREATE FUNCTION recon.reject_integrity_finding() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.ref = 'w-missing' THEN RAISE EXCEPTION 'forced integrity persistence failure'; END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER reject_integrity_finding BEFORE INSERT ON recon.recon_integrity_findings
		FOR EACH ROW EXECUTE FUNCTION recon.reject_integrity_finding();`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CheckIntegrity(ctx, "t1", now); err == nil {
		t.Fatal("forced persistence failure must fail the check")
	}
	if got := queryCount(t, f.pool, `SELECT count(*) FROM recon_integrity_findings`); got != 0 {
		t.Fatalf("partial findings=%d, want 0", got)
	}
}

func seedBalancedAccount(t *testing.T, f integrityFixture) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := f.ledgerPool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1', 'test', 'CNY'), ('t2', 'test', 'CNY')`); err != nil {
		t.Fatal(err)
	}
	var accountID int64
	if err := f.ledgerPool.QueryRow(ctx, `
		INSERT INTO ledger_accounts (tenant_id, owner_type, user_id, currency, kind, subject, normal_side)
		VALUES ('t1', 1, 'u1', 'CNY', 1, 'USER_WALLET', 'C') RETURNING id`).Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ledgerPool.Exec(ctx, `
		INSERT INTO account_balances (account_id, available_minor, frozen_minor, pending_minor, bonus_locked_minor)
		VALUES ($1, 1000, 200, 300, 400)`, accountID); err != nil {
		t.Fatal(err)
	}
	platformID := ensurePlatformAccount(t, f, "t1", "PLATFORM_REVENUE")
	var journalID int64
	if err := f.ledgerPool.QueryRow(ctx, `
		INSERT INTO ledger_journals
			(journal_no, tenant_id, biz_type, biz_ref, currency, amount_minor, operator_type)
		VALUES ('seed:balanced', 't1', 'adjust', 'u1', 'CNY', 1900, 1) RETURNING id`).Scan(&journalID); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct {
		bucket int16
		amount int64
	}{{1, 1000}, {2, 200}, {3, 300}, {4, 400}} {
		if _, err := f.ledgerPool.Exec(ctx, `
			INSERT INTO ledger_postings (journal_id, account_id, bucket, direction, amount_minor)
			VALUES ($1, $2, $3, 'C', $4)`, journalID, accountID, entry.bucket, entry.amount); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.ledgerPool.Exec(ctx, `
		INSERT INTO ledger_postings (journal_id, account_id, bucket, direction, amount_minor)
		VALUES ($1, $2, 1, 'D', 1900)`, journalID, platformID); err != nil {
		t.Fatal(err)
	}
	return accountID
}

func tamperBalance(t *testing.T, f integrityFixture) {
	t.Helper()
	if _, err := f.ledgerPool.Exec(context.Background(), `UPDATE account_balances SET available_minor = available_minor + 1`); err != nil {
		t.Fatal(err)
	}
}

func seedDepositWithoutJournal(t *testing.T, f integrityFixture, id, tenantID string, status int16, effectiveAt time.Time) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.depositPool.Exec(ctx, `
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, currency, status, idempotency_key, expires_at, paid_at, credited_at, created_at)
		VALUES ($1, $2, 'u1', $3, 100, 'CNY', $4, $5, $6::timestamptz + interval '1 day', $6, $6, $6)`,
		id, tenantID, map[bool]string{true: "ch-t2", false: "ch1"}[tenantID == "t2"], status, "key-"+id, effectiveAt); err != nil {
		t.Fatal(err)
	}
}

func seedWithdrawalWithoutJournal(t *testing.T, f integrityFixture, id, tenantID string, status int16, effectiveAt time.Time) {
	t.Helper()
	ctx := context.Background()
	payeeID := "payee-" + id
	if _, err := f.withdrawPool.Exec(ctx, `
		INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash)
		VALUES ($1, $2, 'u1', convert_to($1, 'UTF8'), convert_to($1, 'UTF8'))`, payeeID, tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.withdrawPool.Exec(ctx, `
		INSERT INTO withdrawal_orders
			(id, tenant_id, user_id, payee_id, amount_minor, currency, status, idempotency_key, paid_at, created_at)
		VALUES ($1, $2, 'u1', $3, 100, 'CNY', $4, $5, $6, $6)`,
		id, tenantID, payeeID, status, "key-"+id, effectiveAt); err != nil {
		t.Fatal(err)
	}
}

func seedBetWithoutJournal(t *testing.T, f integrityFixture, id, tenantID string, status int16, effectiveAt time.Time) {
	t.Helper()
	if _, err := f.gamePool.Exec(context.Background(), `
		INSERT INTO bets
			(id, tenant_id, user_id, round_id, game_id, table_id, currency, total_stake_minor,
			 odds_snapshot, status, placed_at, settled_at)
		VALUES ($1, $2, 'u1', 'round-1', 'dice', 'table-1', 'CNY', 100, '{}', $3, $4, $4)`,
		id, tenantID, status, effectiveAt); err != nil {
		t.Fatal(err)
	}
}

func ensurePlatformAccount(t *testing.T, f integrityFixture, tenantID, subject string) int64 {
	t.Helper()
	var id int64
	if err := f.ledgerPool.QueryRow(context.Background(), `
		INSERT INTO ledger_accounts (tenant_id, owner_type, currency, kind, subject, normal_side)
		VALUES ($1, 2, 'CNY', 5, $2, 'D')
		ON CONFLICT (tenant_id, subject, currency) WHERE owner_type = 2
		DO UPDATE SET subject = EXCLUDED.subject RETURNING id`, tenantID, subject).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func seedJournal(t *testing.T, f integrityFixture, tenantID, journalNo string, amount int64) {
	t.Helper()
	ctx := context.Background()
	debitID := ensurePlatformAccount(t, f, tenantID, "CHANNEL_IN_TRANSIT")
	creditID := ensurePlatformAccount(t, f, tenantID, "BANK_SETTLEMENT")
	var journalID int64
	if err := f.ledgerPool.QueryRow(ctx, `
		INSERT INTO ledger_journals
			(journal_no, tenant_id, biz_type, biz_ref, currency, amount_minor, operator_type)
		VALUES ($1, $2, 'adjust', 'test', 'CNY', $3, 1) RETURNING id`, journalNo, tenantID, amount).Scan(&journalID); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct {
		accountID int64
		direction string
	}{{debitID, "D"}, {creditID, "C"}} {
		if _, err := f.ledgerPool.Exec(ctx, `
			INSERT INTO ledger_postings (journal_id, account_id, bucket, direction, amount_minor)
			VALUES ($1, $2, 1, $3, $4)`, journalID, entry.accountID, entry.direction, amount); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.ledgerPool.Exec(ctx, `
		INSERT INTO ledger_idempotency (journal_no, tenant_id, journal_id) VALUES ($1, $2, $3)`, journalNo, tenantID, journalID); err != nil {
		t.Fatal(err)
	}
}

func assertFinding(t *testing.T, report IntegrityReport, kind, ref string) IntegrityFinding {
	t.Helper()
	for _, finding := range report.Findings {
		if finding.Kind == kind && finding.Ref == ref {
			if finding.ID == 0 || finding.CreatedAt.IsZero() {
				t.Fatalf("finding lacks persisted metadata: %+v", finding)
			}
			return finding
		}
	}
	t.Fatalf("missing finding %s/%s in %+v", kind, ref, report.Findings)
	return IntegrityFinding{}
}

func assertFindingBuckets(t *testing.T, finding IntegrityFinding, expected, actual map[string]int64) {
	t.Helper()
	for name, values := range map[string]map[string]int64{"expected": expected, "actual": actual} {
		raw, ok := finding.Details[name].(map[string]any)
		if !ok {
			t.Fatalf("details[%q]=%#v, want four-bucket object", name, finding.Details[name])
		}
		if len(raw) != 4 {
			t.Fatalf("details[%q]=%#v, want exactly four buckets", name, raw)
		}
		for bucket, want := range values {
			got, ok := raw[bucket].(int64)
			if !ok || got != want {
				t.Fatalf("details[%q][%q]=%#v, want %d", name, bucket, raw[bucket], want)
			}
		}
	}
}
