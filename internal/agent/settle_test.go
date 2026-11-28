package agent

import (
	"context"
	"testing"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

func computeTestCommission(t *testing.T, pool *pgxpool.Pool, agentID string, base, rate int64) CommissionRecord {
	t.Helper()
	insertAgent(t, pool, "t1", agentID, "", 1)
	setAgentBasis(t, pool, "t1", agentID, BasisTurnover)
	insertPlan(t, pool, "t1", 1, BasisTurnover, int16(rate), "2026-11-01T00:00:00Z")
	s := NewStore(pool, "t1", staticSource{totals: PeriodTotals{TurnoverMinor: base, Currency: "CNY"}})
	record, err := s.ComputeCommission(context.Background(), agentID, "2026-W48")
	if err != nil {
		t.Fatalf("compute commission: %v", err)
	}
	return record
}

func assertJournalCount(t *testing.T, ledgerPool *pgxpool.Pool, journalNo string, want int) {
	t.Helper()
	var journals, postings int
	if err := ledgerPool.QueryRow(context.Background(), `SELECT count(*) FROM ledger_journals WHERE journal_no=$1`, journalNo).Scan(&journals); err != nil {
		t.Fatal(err)
	}
	if err := ledgerPool.QueryRow(context.Background(), `
		SELECT count(*) FROM ledger_postings p JOIN ledger_journals j ON j.id=p.journal_id
		WHERE j.journal_no=$1`, journalNo).Scan(&postings); err != nil {
		t.Fatal(err)
	}
	if journals != want || postings != 2*want {
		t.Fatalf("journal %s: journals=%d postings=%d want=%d", journalNo, journals, postings, want)
	}
}

func assertBalance(t *testing.T, lg *ledger.Store, tenantID, userID, currency string, want int64) {
	t.Helper()
	accountID, err := lg.CreateAccount(context.Background(), tenantID, userID, currency)
	if err != nil {
		t.Fatal(err)
	}
	available, frozen, pending, bonus, err := lg.GetBalance(context.Background(), accountID)
	if err != nil {
		t.Fatal(err)
	}
	if available != want || frozen != 0 || pending != 0 || bonus != 0 {
		t.Fatalf("user %s balance=%d/%d/%d/%d want available=%d", userID, available, frozen, pending, bonus, want)
	}
}

func TestSettleCommissionRetryPostsOnce(t *testing.T) {
	pool, lg, ledgerPool := setupAgent(t)
	record := computeTestCommission(t, pool, "a1", 1000, 1000)
	s := NewStore(pool, "t1", staticSource{})
	for i := 0; i < 2; i++ {
		got, err := s.SettleCommission(context.Background(), lg, record.ID)
		if err != nil || got.Status != StatusSettled || got.JournalNo != "commission:"+record.ID {
			t.Fatalf("settle %d: %+v %v", i, got, err)
		}
	}
	assertJournalCount(t, ledgerPool, "commission:"+record.ID, 1)
	assertBalance(t, lg, "t1", "a1", "CNY", 100)
	platformID, err := lg.EnsurePlatformAccount(context.Background(), "t1", "PLATFORM_REVENUE", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	available, _, _, _, err := lg.GetBalance(context.Background(), platformID)
	if err != nil || available != -100 {
		t.Fatalf("platform revenue=%d err=%v want=-100", available, err)
	}
}

func TestSettleCommissionHealsCommittedJournal(t *testing.T) {
	pool, lg, ledgerPool := setupAgent(t)
	record := computeTestCommission(t, pool, "a1", 1000, 1000)
	walletID, err := lg.CreateAccount(context.Background(), "t1", "a1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	platformID, err := lg.EnsurePlatformAccount(context.Background(), "t1", "PLATFORM_REVENUE", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	journalNo := "commission:" + record.ID
	if _, err := lg.Post(context.Background(), ledger.PostParams{
		TenantID: "t1", JournalNo: journalNo, BizType: "commission", BizRef: record.ID,
		Currency: "CNY", OperatorType: 1, OperatorID: "system",
		Entries: []ledger.Entry{
			{AccountID: platformID, Bucket: 1, Direction: "D", Amount: record.AmountMinor},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: record.AmountMinor},
		},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := NewStore(pool, "t1", staticSource{}).SettleCommission(context.Background(), lg, record.ID)
	if err != nil || got.Status != StatusSettled {
		t.Fatalf("heal=%+v err=%v", got, err)
	}
	assertJournalCount(t, ledgerPool, journalNo, 1)
	assertBalance(t, lg, "t1", "a1", "CNY", 100)
}

func TestSettleCommissionFailureRemainsRetryable(t *testing.T) {
	pool, lg, ledgerPool := setupAgent(t)
	record := computeTestCommission(t, pool, "a1", 1000, 1000)
	s := NewStore(pool, "t1", staticSource{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.SettleCommission(ctx, lg, record.ID); err == nil {
		t.Fatal("expected canceled settlement to fail")
	}
	pending, err := findCommissionRecord(context.Background(), pool, "t1", "a1", record.Period, record.Currency)
	if err != nil || pending.Status != StatusPending {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	got, err := s.SettleCommission(context.Background(), lg, record.ID)
	if err != nil || got.Status != StatusSettled {
		t.Fatalf("retry=%+v err=%v", got, err)
	}
	assertJournalCount(t, ledgerPool, "commission:"+record.ID, 1)
}

func TestSettleCommissionZeroAmountDoesNotPost(t *testing.T) {
	pool, lg, ledgerPool := setupAgent(t)
	record := computeTestCommission(t, pool, "a1", 1000, 0)
	got, err := NewStore(pool, "t1", staticSource{}).SettleCommission(context.Background(), lg, record.ID)
	if err != nil || got.Status != StatusSettled {
		t.Fatalf("settle=%+v err=%v", got, err)
	}
	assertJournalCount(t, ledgerPool, "commission:"+record.ID, 0)
}

func TestSettleCommissionRejectsReversedRecord(t *testing.T) {
	pool, lg, ledgerPool := setupAgent(t)
	record := computeTestCommission(t, pool, "a1", 1000, 1000)
	if _, err := pool.Exec(context.Background(), `UPDATE commission_records SET status=$2 WHERE id=$1`, record.ID, StatusReversed); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(pool, "t1", staticSource{}).SettleCommission(context.Background(), lg, record.ID); err == nil {
		t.Fatal("expected reversed commission to fail")
	}
	assertJournalCount(t, ledgerPool, "commission:"+record.ID, 0)
}
