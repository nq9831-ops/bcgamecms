package betops

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// fakeLedger records posted journals in memory. It models the real ledger's
// journal_no idempotency so tests can assert no double-charge on retry.
type fakeLedger struct {
	mu       sync.Mutex
	journals map[string][]LedgerEntry
	calls    int
}

func newFakeLedger() *fakeLedger { return &fakeLedger{journals: map[string][]LedgerEntry{}} }

func (f *fakeLedger) Post(ctx context.Context, tenantID, journalNo, bizType, bizRef, currency, operatorID, memo string, entries []LedgerEntry) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.journals[journalNo]; exists {
		return 1, nil // idempotent replay
	}
	cp := append([]LedgerEntry(nil), entries...)
	f.journals[journalNo] = cp
	f.calls++
	return int64(f.calls), nil
}

func (f *fakeLedger) entry(journal string) []LedgerEntry {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.journals[journal]
}

type fakeNotifier struct {
	mu    sync.Mutex
	calls []string
}

func (n *fakeNotifier) Notify(ctx context.Context, tenantID, userID, topic, subject, body string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = append(n.calls, topic)
	return nil
}

type fakeAudit struct {
	mu    sync.Mutex
	count int
}

func (a *fakeAudit) Record(ctx context.Context, tenantID, actor, action, objectType, objectID string, before, after any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.count++
	return nil
}

func moneyStore(t *testing.T) (*Store, *fakeLedger) {
	t.Helper()
	pool, schema := newTestEnv(t)
	s, err := NewStore(pool, Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	lg := newFakeLedger()
	s.WithLedger(lg).WithRevenueAccount(func(ctx context.Context, tenantID, currency string) (int64, error) {
		return 9999, nil // fixed platform revenue account id
	})
	return s, lg
}

// seedRoundWithOdds inserts a source=1 bet carrying the authoritative odds
// snapshot so a supplement can reference it.
func seedRoundWithOdds(t *testing.T, pool *pgxpool.Pool, betID, roundID, betType, selection string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO bets
		(id,tenant_id,user_id,round_id,game_id,table_id,currency,total_stake_minor,odds_snapshot,status,source)
		VALUES ($1,'t1','u1',$2,'dice','tb1','CNY',100,'{"odds":2.0}',2,1)`, betID, roundID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO bet_items
		(bet_id,item_no,placed_at,bet_type,selection,stake_minor,odds_snapshot,status)
		VALUES ($1,1,now(),$2,$3,100,'{"odds":2.0}',1)`, betID, betType, selection); err != nil {
		t.Fatal(err)
	}
}

func TestSupplementNetEntryAndIdempotency(t *testing.T) {
	s, lg := moneyStore(t)
	seedRoundWithOdds(t, s.pool, "orig1", "r1", "big", "x")
	req := SupplementRequest{
		TenantID: "t1", UserID: "u1", RoundID: "r1", GameID: "dice", TableID: "tb1",
		Currency: "CNY", AmountMinor: 500, BetType: "big", Selection: "x",
		ReasonCode: "BOB_SUPP_SUPPLIER_MISS", TicketID: "T-1", OperatorID: "ops1",
		WalletAccountID: 100,
	}
	adj1, err := s.Supplement(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if adj1.Status != AdjustmentExecuted || adj1.JournalNo == nil {
		t.Fatalf("adjustment not executed: %+v", adj1)
	}
	entries := lg.entry(*adj1.JournalNo)
	if len(entries) != 2 {
		t.Fatalf("want 2 ledger entries, got %d", len(entries))
	}
	// available down on wallet, revenue up
	if !(entries[0].AccountID == 100 && entries[0].Bucket == 1 && entries[0].Direction == "D" && entries[0].Amount == 500) {
		t.Fatalf("bad wallet entry: %+v", entries[0])
	}
	if !(entries[1].AccountID == 9999 && entries[1].Direction == "C" && entries[1].Amount == 500) {
		t.Fatalf("bad revenue entry: %+v", entries[1])
	}
	// retry with same ticket returns original, no second post
	adj2, err := s.Supplement(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if adj2.ID != adj1.ID {
		t.Fatalf("idempotency broken: %s != %s", adj2.ID, adj1.ID)
	}
	if lg.calls != 1 {
		t.Fatalf("duplicate ledger post calls=%d want 1", lg.calls)
	}
}

func TestSupplementRejectsBadInputs(t *testing.T) {
	s, _ := moneyStore(t)
	seedRoundWithOdds(t, s.pool, "orig2", "r2", "big", "x")
	base := SupplementRequest{
		TenantID: "t1", RoundID: "r2", Currency: "CNY", AmountMinor: 100,
		BetType: "big", Selection: "x", ReasonCode: "BOB_SUPP_SUPPLIER_MISS",
		TicketID: "T-2", OperatorID: "ops", WalletAccountID: 100,
	}
	if _, err := s.Supplement(context.Background(), func() SupplementRequest { r := base; r.ReasonCode = "free text"; return r }()); err == nil {
		t.Fatal("free-text reason must be rejected")
	}
	if _, err := s.Supplement(context.Background(), func() SupplementRequest { r := base; r.TicketID = ""; return r }()); err == nil {
		t.Fatal("missing ticket must be rejected")
	}
	if _, err := s.Supplement(context.Background(), func() SupplementRequest { r := base; r.AmountMinor = 99999999; return r }()); err == nil {
		t.Fatal("over-max amount must be rejected")
	}
	if _, err := s.Supplement(context.Background(), func() SupplementRequest { r := base; r.Selection = "unknown"; return r }()); err == nil {
		t.Fatal("missing odds snapshot must be rejected")
	}
}

func TestCancelRefundAndStateGuard(t *testing.T) {
	s, lg := moneyStore(t)
	notifier := &fakeNotifier{}
	s.WithNotifier(notifier)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `INSERT INTO bets
		(id,tenant_id,user_id,round_id,game_id,table_id,currency,total_stake_minor,odds_snapshot,status,source)
		VALUES ('bc1','t1','u1','r1','dice','tb1','CNY',300,'{}',2,1)`); err != nil {
		t.Fatal(err)
	}
	req := CancelRequest{TenantID: "t1", BetID: "bc1", UserID: "u1", ReasonCode: "BOB_CANCEL_SYSTEM_FAULT",
		OperatorID: "ops", WalletAccountID: 100, StakeMinor: 300, Currency: "CNY", TicketID: "T-3"}
	adj, err := s.CancelBet(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if adj.Type != AdjustCancel || adj.Status != AdjustmentExecuted {
		t.Fatalf("bad cancel adjustment: %+v", adj)
	}
	entries := lg.entry("bob-cancel:" + adj.ID)
	if len(entries) != 2 || entries[0].Bucket != 2 || entries[0].Direction != "D" || entries[1].Bucket != 1 || entries[1].Direction != "C" {
		t.Fatalf("bad refund entries: %+v", entries)
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM bets WHERE id='bc1'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != 5 {
		t.Fatalf("bet status=%d want 5 (cancelled)", status)
	}
	if len(notifier.calls) != 1 {
		t.Fatalf("notification calls=%d want 1", len(notifier.calls))
	}
	// second cancel must be rejected by state guard
	if _, err := s.CancelBet(ctx, req); err == nil {
		t.Fatal("second cancel must be rejected")
	}
}

func TestBatchCancelPartialFailure(t *testing.T) {
	s, _ := moneyStore(t)
	ctx := context.Background()
	for _, id := range []string{"bb1", "bb2"} {
		if _, err := s.pool.Exec(ctx, `INSERT INTO bets
			(id,tenant_id,user_id,round_id,game_id,table_id,currency,total_stake_minor,odds_snapshot,status,source)
			VALUES ($1,'t1','u1','r1','dice','tb1','CNY',100,'{}',2,1)`, id); err != nil {
			t.Fatal(err)
		}
	}
	items := []CancelRequest{
		{BetID: "bb1", ReasonCode: "BOB_CANCEL_TICKET", WalletAccountID: 100, StakeMinor: 100, Currency: "CNY"},
		{BetID: "bb2", ReasonCode: "BOB_CANCEL_TICKET", WalletAccountID: 100, StakeMinor: 100, Currency: "CNY"},
		{BetID: "missing", ReasonCode: "BOB_CANCEL_TICKET", WalletAccountID: 100, StakeMinor: 100, Currency: "CNY"},
	}
	res, err := s.BatchCancel(ctx, BatchCancelRequest{TenantID: "t1", Items: items, OperatorID: "ops", ApprovedBy: "supervisor"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Succeeded) != 2 || len(res.Failed) != 1 {
		t.Fatalf("want 2 succeeded 1 failed, got %d/%d", len(res.Succeeded), len(res.Failed))
	}
	if res.Failed[0].BetID != "missing" || res.Failed[0].Code != "BOB_BET_NOT_FOUND" {
		t.Fatalf("bad failure record: %+v", res.Failed[0])
	}
	// supervisor approval required
	if _, err := s.BatchCancel(ctx, BatchCancelRequest{TenantID: "t1", Items: items, OperatorID: "ops"}); err == nil {
		t.Fatal("batch without supervisor approval must be rejected")
	}
}
