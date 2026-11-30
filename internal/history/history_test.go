package history

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const historyBaseDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

type historyFixture struct {
	store                     *Store
	ledger, deposit, withdraw *pgxpool.Pool
}

func setupHistory(t *testing.T) *historyFixture {
	t.Helper()
	ctx := context.Background()
	connect := func(schema string) *pgxpool.Pool {
		pool, err := pgxpool.New(ctx, historyBaseDSN+"&search_path="+schema)
		if err != nil {
			t.Fatalf("connect %s: %v", schema, err)
		}
		t.Cleanup(pool.Close)
		if _, err := pool.Exec(ctx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE; CREATE SCHEMA %s;", schema, schema)); err != nil {
			t.Fatalf("reset %s: %v", schema, err)
		}
		return pool
	}
	f := &historyFixture{ledger: connect("w11_ledger"), deposit: connect("w11_deposit"), withdraw: connect("w11_withdraw")}
	migrations := []struct {
		pool  *pgxpool.Pool
		dir   string
		names []string
	}{
		{f.ledger, "ledger", []string{"001_init.sql", "002_platform_subjects.sql"}},
		{f.deposit, "deposit", []string{"001_init.sql"}},
		{f.withdraw, "withdraw", []string{"001_init.sql"}},
	}
	for _, migration := range migrations {
		for _, name := range migration.names {
			data, err := os.ReadFile("../../db/" + migration.dir + "/migrations/" + name)
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			if _, err := migration.pool.Exec(ctx, string(data)); err != nil {
				t.Fatalf("apply %s: %v", name, err)
			}
		}
	}
	if _, err := f.ledger.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','T1','CNY'),('t2','T2','CNY');
		INSERT INTO ledger_accounts (tenant_id, owner_type, user_id, currency, kind, subject, normal_side) VALUES
		('t1',1,'u1','CNY',1,'USER_WALLET','C'), ('t1',1,'u2','CNY',1,'USER_WALLET','C'),
		('t2',1,'u1','CNY',1,'USER_WALLET','C'), ('t1',1,'u1','USD',1,'USER_WALLET','C'),
		('t1',2,NULL,'CNY',5,'SUSPENSE','D'), ('t1',2,NULL,'USD',5,'SUSPENSE','D'),
		('t2',2,NULL,'CNY',5,'SUSPENSE','D');`); err != nil {
		t.Fatal(err)
	}
	f.store = NewStore(f.ledger, f.deposit, f.withdraw)
	return f
}

func (f *historyFixture) post(t *testing.T, tenant, user, currency, bizType string, amount, balance int64, nullable bool, at time.Time) int64 {
	t.Helper()
	ctx := context.Background()
	var accountID, platformID int64
	if err := f.ledger.QueryRow(ctx, `SELECT id FROM ledger_accounts WHERE tenant_id=$1 AND user_id=$2 AND currency=$3 AND owner_type=1`, tenant, user, currency).Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	if err := f.ledger.QueryRow(ctx, `SELECT id FROM ledger_accounts WHERE tenant_id=$1 AND user_id IS NULL AND currency=$2 AND owner_type=2`, tenant, currency).Scan(&platformID); err != nil {
		t.Fatal(err)
	}
	var journalID int64
	if err := f.ledger.QueryRow(ctx, `INSERT INTO ledger_journals (journal_no, tenant_id, biz_type, biz_ref, currency, amount_minor, operator_type, memo, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,2,$7,$8) RETURNING id`, bizType+":"+fmt.Sprint(at.UnixNano()), tenant, bizType, "ref-"+bizType, currency, amount, "memo-"+bizType, at).Scan(&journalID); err != nil {
		t.Fatal(err)
	}
	var balanceAfter any
	if !nullable {
		balanceAfter = balance
	}
	if _, err := f.ledger.Exec(ctx, `INSERT INTO ledger_postings (journal_id, account_id, bucket, direction, amount_minor, balance_after, created_at)
		VALUES ($1,$2,1,'C',$3,$4,$5), ($1,$6,1,'D',$3,NULL,$5)`, journalID, accountID, amount, balanceAfter, at, platformID); err != nil {
		t.Fatal(err)
	}
	return journalID
}

func TestTransactionTypeMapping(t *testing.T) {
	f := setupHistory(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 29, 1, 2, 3, 0, time.UTC)
	cases := []struct{ filter, bizType string }{
		{"deposit", "deposit"}, {"deposit", "deposit_manual_credit"}, {"withdraw", "withdraw"},
		{"bet", "bet"}, {"bet", "refund"}, {"bet", "void"}, {"win", "payout"},
		{"bonus", "bonus"}, {"bonus", "rebate"}, {"commission", "commission"},
	}
	for i, tc := range cases {
		f.post(t, "t1", "u1", "CNY", tc.bizType, int64(i+1), int64(1000+i), i%2 == 0, at.Add(time.Duration(i)*time.Second))
		page, err := f.store.ListTransactions(ctx, "t1", "u1", "CNY", TxFilter{Type: tc.filter})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, tx := range page.Items {
			if tx.JournalNo == tc.bizType+":"+fmt.Sprint(at.Add(time.Duration(i)*time.Second).UnixNano()) {
				found = true
			}
		}
		if !found {
			t.Errorf("type %s does not include %s", tc.filter, tc.bizType)
		}
	}
	page, err := f.store.ListTransactions(ctx, "t1", "u1", "CNY", TxFilter{})
	if err != nil || len(page.Items) != len(cases) {
		t.Fatalf("all transactions = %d, %v", len(page.Items), err)
	}
	for i, tc := range cases {
		journalNo := tc.bizType + ":" + fmt.Sprint(at.Add(time.Duration(i)*time.Second).UnixNano())
		found := false
		for _, tx := range page.Items {
			if tx.JournalNo == journalNo {
				found = true
				if tx.Type != tc.filter {
					t.Errorf("%s mapped to %s, want %s", tc.bizType, tx.Type, tc.filter)
				}
				if tx.Memo != "memo-"+tc.bizType {
					t.Errorf("%s memo=%q want memo-%s", tc.bizType, tx.Memo, tc.bizType)
				}
			}
		}
		if !found {
			t.Errorf("missing transaction %s", journalNo)
		}
	}
	if _, err := f.store.ListTransactions(ctx, "t1", "u1", "CNY", TxFilter{Type: "unknown"}); err == nil {
		t.Fatal("unknown type must fail")
	} else {
		if !errors.Is(err, ErrUnknownTransactionType) {
			t.Fatalf("unknown type error = %v, want ErrUnknownTransactionType", err)
		}
		if err.Error() != `history: unknown transaction type "unknown"` {
			t.Fatalf("unknown type error = %q, want history: unknown transaction type %q", err, "unknown")
		}
	}
}

func TestTransactionPaginationIsolationAndValues(t *testing.T) {
	f := setupHistory(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 29, 5, 6, 7, 0, time.UTC)
	for i := 1; i <= 7; i++ {
		f.post(t, "t1", "u1", "CNY", "deposit", int64(i*100), int64(1000+i), i == 4, at)
	}
	f.post(t, "t1", "u2", "CNY", "deposit", 999, 999, false, at)
	f.post(t, "t2", "u1", "CNY", "deposit", 999, 999, false, at)
	f.post(t, "t1", "u1", "USD", "deposit", 999, 999, false, at)
	var got []int64
	cursor := ""
	for {
		page, err := f.store.ListTransactions(ctx, "t1", "u1", "CNY", TxFilter{Cursor: cursor, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		for _, tx := range page.Items {
			got = append(got, tx.AmountMinor)
		}
		if !page.HasMore {
			break
		}
		cursor = page.NextCursor
	}
	if !reflect.DeepEqual(got, []int64{700, 600, 500, 400, 300, 200, 100}) {
		t.Fatalf("paginated amounts = %v", got)
	}
	page, err := f.store.ListTransactions(ctx, "t1", "u1", "CNY", TxFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tx := range page.Items {
		if tx.AmountMinor == 400 {
			if tx.BalanceAfter != nil {
				t.Fatalf("balance_after = %v, want nil", *tx.BalanceAfter)
			}
		} else if tx.BalanceAfter == nil || tx.Direction != "C" || tx.Type != "deposit" || tx.Currency != "CNY" || !tx.CreatedAt.Equal(at) || tx.CreatedAt.Location() != time.UTC || tx.BizRef != "ref-deposit" {
			t.Fatalf("transaction values = %+v", tx)
		}
	}
	if _, err := f.store.ListTransactions(ctx, "t1", "u1", "CNY", TxFilter{Cursor: "bad!"}); err == nil {
		t.Fatal("invalid cursor must fail")
	}
}

func TestTransactionDirectionPreserved(t *testing.T) {
	f := setupHistory(t)
	at := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	f.post(t, "t1", "u1", "CNY", "withdraw", 500, 500, false, at)
	if _, err := f.ledger.Exec(context.Background(), `UPDATE ledger_postings SET direction='D' WHERE account_id=(SELECT id FROM ledger_accounts WHERE tenant_id='t1' AND user_id='u1' AND currency='CNY')`); err != nil {
		t.Fatal(err)
	}
	page, err := f.store.ListTransactions(context.Background(), "t1", "u1", "CNY", TxFilter{Type: "withdraw"})
	if err != nil || len(page.Items) != 1 || page.Items[0].Direction != "D" {
		t.Fatalf("direction = %+v, %v", page, err)
	}
}

func TestNormalizeLimit(t *testing.T) {
	for limit, want := range map[int]int{-1: 50, 0: 50, 1: 1, 200: 200, 201: 200} {
		if got := normalizeLimit(limit); got != want {
			t.Errorf("normalizeLimit(%d) = %d, want %d", limit, got, want)
		}
	}
}

func (f *historyFixture) seedDeposits(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.deposit.Exec(ctx, `INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor) VALUES ('ch1','t1','ch1','bank','CNY',1,1000000);
		INSERT INTO deposit_orders (id,tenant_id,user_id,channel_id,amount_minor,credited_minor,currency,status,idempotency_key,expires_at,created_at) VALUES
		('d1','t1','u1','ch1',10000,10000,'CNY',4,'k1',now(),'2026-11-29T00:00:00Z'),
		('d2','t1','u1','ch1',20000,NULL,'CNY',1,'k2',now(),'2026-11-29T00:00:00Z'),
		('d3','t1','u1','ch1',30000,30000,'CNY',5,'k3',now(),'2026-11-28T00:00:00Z'),
		('d4','t2','u1','ch1',40000,40000,'CNY',4,'k4',now(),'2026-11-29T00:00:00Z'),
		('d5','t1','u2','ch1',50000,50000,'CNY',4,'k5',now(),'2026-11-29T00:00:00Z');`); err != nil {
		t.Fatal(err)
	}
}

func TestDepositOrdersPaginationStatusAndIsolation(t *testing.T) {
	f := setupHistory(t)
	f.seedDeposits(t)
	ctx := context.Background()
	first, err := f.store.ListDepositOrders(ctx, "t1", "u1", []int16{4, 1}, "", 1)
	if err != nil || len(first.Items) != 1 || first.Items[0].ID != "d2" || !first.HasMore {
		t.Fatalf("first deposit page = %+v, %v", first, err)
	}
	second, err := f.store.ListDepositOrders(ctx, "t1", "u1", []int16{4, 1}, first.NextCursor, 10)
	if err != nil || len(second.Items) != 1 || second.Items[0].ID != "d1" || second.HasMore {
		t.Fatalf("second deposit page = %+v, %v", second, err)
	}
	order, err := f.store.GetDepositOrder(ctx, "t1", "u1", "d1")
	if err != nil || order.AmountMinor != 10000 || order.CreditedMinor != 10000 || order.Status != 4 || !order.CreatedAt.Equal(time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)) || order.CreatedAt.Location() != time.UTC {
		t.Fatalf("deposit detail = %+v, %v", order, err)
	}
	for _, args := range [][2]string{{"t2", "u1"}, {"t1", "u2"}} {
		if _, err := f.store.GetDepositOrder(ctx, args[0], args[1], "d1"); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("deposit isolation %v = %v", args, err)
		}
	}
	all, err := f.store.ListDepositOrders(ctx, "t1", "u1", nil, "", 200)
	if err != nil || len(all.Items) != 3 {
		t.Fatalf("all deposits = %+v, %v", all, err)
	}
}

func (f *historyFixture) seedWithdrawals(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.withdraw.Exec(ctx, `INSERT INTO payee_accounts (id,tenant_id,user_id,name_hash,account_no_hash) VALUES ('p1','t1','u1','\\x01','\\x01');
		INSERT INTO withdrawal_orders (id,tenant_id,user_id,payee_id,amount_minor,fee_minor,currency,status,idempotency_key,created_at) VALUES
		('w1','t1','u1','p1',10000,100,'CNY',5,'k1','2026-11-29T00:00:00Z'),
		('w2','t1','u1','p1',20000,200,'CNY',1,'k2','2026-11-29T00:00:00Z'),
		('w3','t1','u1','p1',30000,300,'CNY',8,'k3','2026-11-28T00:00:00Z'),
		('w4','t2','u1','p1',40000,400,'CNY',5,'k4','2026-11-29T00:00:00Z'),
		('w5','t1','u2','p1',50000,500,'CNY',5,'k5','2026-11-29T00:00:00Z');`); err != nil {
		t.Fatal(err)
	}
}

func TestWithdrawalOrdersPaginationStatusAndIsolation(t *testing.T) {
	f := setupHistory(t)
	f.seedWithdrawals(t)
	ctx := context.Background()
	first, err := f.store.ListWithdrawalOrders(ctx, "t1", "u1", []int16{5, 1}, "", 1)
	if err != nil || len(first.Items) != 1 || first.Items[0].ID != "w2" || !first.HasMore {
		t.Fatalf("first withdrawal page = %+v, %v", first, err)
	}
	second, err := f.store.ListWithdrawalOrders(ctx, "t1", "u1", []int16{5, 1}, first.NextCursor, 10)
	if err != nil || len(second.Items) != 1 || second.Items[0].ID != "w1" || second.HasMore {
		t.Fatalf("second withdrawal page = %+v, %v", second, err)
	}
	order, err := f.store.GetWithdrawalOrder(ctx, "t1", "u1", "w1")
	if err != nil || order.AmountMinor != 10000 || order.FeeMinor != 100 || order.Status != 5 || order.PayeeID != "p1" {
		t.Fatalf("withdrawal detail = %+v, %v", order, err)
	}
	for _, args := range [][2]string{{"t2", "u1"}, {"t1", "u2"}} {
		if _, err := f.store.GetWithdrawalOrder(ctx, args[0], args[1], "w1"); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("withdrawal isolation %v = %v", args, err)
		}
	}
	all, err := f.store.ListWithdrawalOrders(ctx, "t1", "u1", nil, "", 200)
	if err != nil || len(all.Items) != 3 {
		t.Fatalf("all withdrawals = %+v, %v", all, err)
	}
	if _, err := f.store.ListDepositOrders(ctx, "t1", "u1", nil, "bad!", 1); err == nil {
		t.Fatal("invalid deposit cursor must fail")
	}
	if _, err := f.store.ListWithdrawalOrders(ctx, "t1", "u1", nil, "bad!", 1); err == nil {
		t.Fatal("invalid withdrawal cursor must fail")
	}
}
