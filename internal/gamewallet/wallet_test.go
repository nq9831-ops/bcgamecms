package gamewallet

import (
	"context"
	"fmt"
	"os"
	"testing"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

const walletTestDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"

func TestLedgerWalletFailsClosedWithoutLedger(t *testing.T) {
	wallet := NewLedgerWallet(nil)
	if err := wallet.Freeze(context.Background(), "t1", "u1", "CNY", 100, "freeze"); err == nil {
		t.Fatal("Freeze without ledger must fail")
	}
	if err := wallet.Settle(context.Background(), "t1", "u1", "CNY", 100, 0, "settle"); err == nil {
		t.Fatal("Settle without ledger must fail")
	}
	if err := wallet.Refund(context.Background(), "t1", "u1", "CNY", 100, "refund"); err == nil {
		t.Fatal("Refund without ledger must fail")
	}
}

func TestLedgerWalletFreezeSettleAndRefundAreIdempotent(t *testing.T) {
	ctx := context.Background()
	schema := fmt.Sprintf("w47_wallet_%d", os.Getpid())
	base, err := pgxpool.New(ctx, walletTestDSN)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	if err := base.Ping(ctx); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}
	if _, err := base.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = base.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE`, schema))
		base.Close()
	})
	migration, err := os.ReadFile("../../db/ledger/migrations/001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(walletTestDSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatalf("apply ledger migration: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','wallet test','CNY')`); err != nil {
		t.Fatal(err)
	}
	ledgerStore := ledger.NewStore(pool)
	walletID, err := ledgerStore.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	transit, err := ledgerStore.EnsurePlatformAccount(ctx, "t1", "CHANNEL_IN_TRANSIT", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledgerStore.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: "seed", BizType: "adjust", BizRef: "u1", Currency: "CNY",
		OperatorType: 1, OperatorID: "test",
		Entries: []ledger.Entry{
			{AccountID: transit, Bucket: 1, Direction: "D", Amount: 10_000},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: 10_000},
		},
	}); err != nil {
		t.Fatal(err)
	}

	wallet := NewLedgerWallet(ledgerStore)
	if posted, err := wallet.FreezePosted(ctx, "freeze-1"); err != nil || posted {
		t.Fatalf("unposted freeze journal = %v, %v", posted, err)
	}
	for i := 0; i < 2; i++ {
		if err := wallet.Freeze(ctx, "t1", "u1", "CNY", 1_000, "freeze-1"); err != nil {
			t.Fatalf("freeze %d: %v", i, err)
		}
	}
	if posted, err := wallet.FreezePosted(ctx, "freeze-1"); err != nil || !posted {
		t.Fatalf("committed freeze journal = %v, %v", posted, err)
	}
	available, frozen, _, _, err := ledgerStore.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatal(err)
	}
	if available != 9_000 || frozen != 1_000 {
		t.Fatalf("after freeze available/frozen = %d/%d", available, frozen)
	}
	for i := 0; i < 2; i++ {
		if err := wallet.Settle(ctx, "t1", "u1", "CNY", 1_000, 1_500, "settle-1"); err != nil {
			t.Fatalf("settle %d: %v", i, err)
		}
	}
	available, frozen, _, _, err = ledgerStore.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatal(err)
	}
	if available != 10_500 || frozen != 0 {
		t.Fatalf("after settle available/frozen = %d/%d", available, frozen)
	}
	for i := 0; i < 2; i++ {
		if err := wallet.Freeze(ctx, "t1", "u1", "CNY", 500, "freeze-2"); err != nil {
			t.Fatal(err)
		}
		if err := wallet.Refund(ctx, "t1", "u1", "CNY", 500, "refund-2"); err != nil {
			t.Fatalf("refund %d: %v", i, err)
		}
	}
	available, frozen, _, _, err = ledgerStore.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatal(err)
	}
	if available != 10_500 || frozen != 0 {
		t.Fatalf("after refund available/frozen = %d/%d", available, frozen)
	}
	if posted, err := wallet.RefundPosted(ctx, "refund-2"); err != nil || !posted {
		t.Fatalf("committed refund journal = %v, %v", posted, err)
	}
	if posted, err := wallet.RefundPosted(ctx, "refund-missing"); err != nil || posted {
		t.Fatalf("absent refund journal = %v, %v", posted, err)
	}
}
