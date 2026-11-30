package deposit

import (
	"context"
	"os"
	"strings"
	"testing"

	"bcgame/internal/ledger"
)

func setupChainCredit(t *testing.T) (*Store, *ledger.Store) {
	t.Helper()
	depositPool := mustPool(t, os.Getenv("TEST_DEPOSIT_DATABASE_URL"), depositDSN)
	ledgerPool := mustPool(t, os.Getenv("TEST_LEDGER_DATABASE_URL"), depositLedgerDSN)
	t.Cleanup(func() {
		depositPool.Close()
		ledgerPool.Close()
	})
	unlock := lockDepositSchema(t, depositPool)
	t.Cleanup(unlock)
	ctx := context.Background()
	if _, err := depositPool.Exec(ctx, "DROP SCHEMA IF EXISTS deposit CASCADE; CREATE SCHEMA deposit;"); err != nil {
		t.Fatalf("reset deposit schema: %v", err)
	}
	for _, name := range []string{
		"001_init.sql", "002_diffs.sql", "003_channel_metadata.sql",
		"004_refunds.sql", "005_recon_indexes.sql", "007_usdt_chain.sql",
	} {
		runMigration(t, depositPool, "../../db/deposit/migrations/"+name)
	}
	if _, err := depositPool.Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('usdt_trc20', 't1', 'usdt_trc20', 'crypto', 'USDT', 1, 1000000000)`); err != nil {
		t.Fatalf("seed channel: %v", err)
	}
	if _, err := ledgerPool.Exec(ctx, "DROP SCHEMA IF EXISTS public_deposit CASCADE; CREATE SCHEMA public_deposit;"); err != nil {
		t.Fatalf("reset ledger schema: %v", err)
	}
	runMigration(t, ledgerPool, "../../db/ledger/migrations/001_init.sql")
	if _, err := ledgerPool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','test','CNY')`); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	return NewStore(depositPool), ledger.NewStore(ledgerPool)
}

// seedConfirmedTransfer binds an address to a fresh order and records a
// confirmed on-chain transfer of amountMinor into it.
func seedConfirmedTransfer(t *testing.T, s *Store, amountMinor int64, txid string) (string, string) {
	t.Helper()
	ctx := context.Background()
	body := strings.Repeat("11", 20)
	address := testBase58(t, body)
	if _, err := s.ImportAddresses(ctx, "t1", ChainTRC20, []string{address}, "batch-1"); err != nil {
		t.Fatalf("import: %v", err)
	}
	orderID, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 1000000, "credit-"+txid)
	if err != nil {
		t.Fatalf("create order: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO chain_transfers
			(tenant_id, chain, address, txid, log_index, block_number, block_hash, contract, amount_minor, currency, confirmed, confirmed_at)
		VALUES ('t1', $1, $2, $3, 0, 101, 'hash-101', $4, $5, 'USDT', true, now())`,
		ChainTRC20, address, txid, usdtContractHex, amountMinor); err != nil {
		t.Fatalf("seed transfer: %v", err)
	}
	return orderID, address
}

func TestTRC20AdapterReportsPendingWithoutTransfer(t *testing.T) {
	s, _ := setupChainCredit(t)
	ctx := context.Background()
	if _, err := s.ImportAddresses(ctx, "t1", ChainTRC20, []string{testBase58(t, strings.Repeat("11", 20))}, "b"); err != nil {
		t.Fatalf("import: %v", err)
	}
	orderID, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 1000000, "pending-1")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	result, err := NewTRC20Adapter(s.pool, ChainTRC20).QueryOrder(ctx, "usdt_trc20", orderID)
	if err != nil {
		t.Fatalf("QueryOrder: %v", err)
	}
	if result.State != ChannelOrderPending {
		t.Fatalf("state = %d, want pending", result.State)
	}
}

func TestTRC20AdapterReportsPaidWithConfirmedTransfer(t *testing.T) {
	s, _ := setupChainCredit(t)
	ctx := context.Background()
	orderID, _ := seedConfirmedTransfer(t, s, 1000000, "tx-paid")

	result, err := NewTRC20Adapter(s.pool, ChainTRC20).QueryOrder(ctx, "usdt_trc20", orderID)
	if err != nil {
		t.Fatalf("QueryOrder: %v", err)
	}
	if result.State != ChannelOrderPaid || result.PaidMinor != 1000000 || result.ChannelOrderID != "tx-paid" {
		t.Fatalf("result = %+v, want paid/1000000/tx-paid", result)
	}
}

func TestTRC20AdapterIgnoresUnconfirmedTransfer(t *testing.T) {
	s, _ := setupChainCredit(t)
	ctx := context.Background()
	orderID, _ := seedConfirmedTransfer(t, s, 1000000, "tx-unconf")
	if _, err := s.pool.Exec(ctx, `UPDATE chain_transfers SET confirmed=false, confirmed_at=NULL WHERE txid='tx-unconf'`); err != nil {
		t.Fatalf("unconfirm: %v", err)
	}

	result, err := NewTRC20Adapter(s.pool, ChainTRC20).QueryOrder(ctx, "usdt_trc20", orderID)
	if err != nil {
		t.Fatalf("QueryOrder: %v", err)
	}
	if result.State != ChannelOrderPending {
		t.Fatalf("state = %d, want pending for an unconfirmed transfer", result.State)
	}
}

func TestTRC20AdapterSumsMultipleTransfers(t *testing.T) {
	s, _ := setupChainCredit(t)
	ctx := context.Background()
	orderID, address := seedConfirmedTransfer(t, s, 600000, "tx-part-1")
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO chain_transfers
			(tenant_id, chain, address, txid, log_index, block_number, block_hash, contract, amount_minor, currency, confirmed, confirmed_at)
		VALUES ('t1', $1, $2, 'tx-part-2', 0, 102, 'hash-102', $3, 400000, 'USDT', true, now())`,
		ChainTRC20, address, usdtContractHex); err != nil {
		t.Fatalf("second transfer: %v", err)
	}

	result, err := NewTRC20Adapter(s.pool, ChainTRC20).QueryOrder(ctx, "usdt_trc20", orderID)
	if err != nil {
		t.Fatalf("QueryOrder: %v", err)
	}
	if result.State != ChannelOrderPaid || result.PaidMinor != 1000000 {
		t.Fatalf("result = %+v, want paid with the 1000000 total", result)
	}
}

func TestTRC20AdapterNotFoundWithoutBoundAddress(t *testing.T) {
	s, _ := setupChainCredit(t)
	ctx := context.Background()

	result, err := NewTRC20Adapter(s.pool, ChainTRC20).QueryOrder(ctx, "usdt_trc20", "no-such-order")
	if err != nil {
		t.Fatalf("QueryOrder: %v", err)
	}
	if result.State != ChannelOrderNotFound {
		t.Fatalf("state = %d, want not found", result.State)
	}
}

func TestChainDepositCreditsOnceThroughExistingSweep(t *testing.T) {
	s, lg := setupChainCredit(t)
	ctx := context.Background()
	orderID, _ := seedConfirmedTransfer(t, s, 1000000, "tx-credit")
	adapters := map[string]Adapter{"usdt_trc20": NewTRC20Adapter(s.pool, ChainTRC20)}

	stats, err := s.SweepOpenDeposits(ctx, lg, adapters, 10)
	if err != nil {
		t.Fatalf("sweep: %v (stats %+v)", err, stats)
	}
	if stats.Paid != 1 {
		t.Fatalf("stats = %+v, want 1 paid", stats)
	}
	var status int16
	var credited int64
	if err := s.pool.QueryRow(ctx, `SELECT status, credited_minor FROM deposit_orders WHERE id=$1`, orderID).Scan(&status, &credited); err != nil {
		t.Fatalf("read order: %v", err)
	}
	if status != 4 || credited != 1000000 {
		t.Fatalf("order status=%d credited=%d, want 4/1000000", status, credited)
	}
	posted, err := lg.JournalExists(ctx, "deposit:"+orderID)
	if err != nil || !posted {
		t.Fatalf("journal posted=%v err=%v", posted, err)
	}

	// A second sweep must not credit again.
	if _, err := s.SweepOpenDeposits(ctx, lg, adapters, 10); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	var after int64
	if err := s.pool.QueryRow(ctx, `SELECT credited_minor FROM deposit_orders WHERE id=$1`, orderID).Scan(&after); err != nil {
		t.Fatalf("read credited: %v", err)
	}
	if after != 1000000 {
		t.Fatalf("credited after replay = %d, want unchanged 1000000", after)
	}
}

func TestChainDepositOverpaymentParksAndRecordsDiff(t *testing.T) {
	s, lg := setupChainCredit(t)
	ctx := context.Background()
	orderID, _ := seedConfirmedTransfer(t, s, 2000000, "tx-over")
	adapters := map[string]Adapter{"usdt_trc20": NewTRC20Adapter(s.pool, ChainTRC20)}

	if _, err := s.SweepOpenDeposits(ctx, lg, adapters, 10); err == nil {
		t.Fatal("overpayment must surface an error, not credit silently")
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id=$1`, orderID).Scan(&status); err != nil {
		t.Fatalf("read order: %v", err)
	}
	if status != 7 {
		t.Fatalf("order status = %d, want 7 (挂账)", status)
	}
	var diffs int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_diffs WHERE order_id=$1`, orderID).Scan(&diffs); err != nil {
		t.Fatalf("count diffs: %v", err)
	}
	if diffs != 1 {
		t.Fatalf("diffs = %d, want 1", diffs)
	}
	posted, err := lg.JournalExists(ctx, "deposit:"+orderID)
	if err != nil {
		t.Fatalf("JournalExists: %v", err)
	}
	if posted {
		t.Fatal("overpayment must not credit the wallet")
	}
}
