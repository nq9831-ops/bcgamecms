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
		"004_refunds.sql", "005_recon_indexes.sql", "007_usdt_chain.sql", "008_trc20_receipts.sql",
		"010_chain_readiness.sql",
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
	orderID, _, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 1000000, "credit-"+txid)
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
	orderID, _, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 1000000, "pending-1")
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
	if result.State != ChannelOrderPaid || result.PaidMinor != 1000000 || result.ChannelOrderID != "trc20:"+orderID {
		t.Fatalf("result = %+v, want paid/1000000/trc20:%s", result, orderID)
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

func chainSweep(t *testing.T, s *Store, lg *ledger.Store) SweepStats {
	t.Helper()
	stats, err := s.SweepOpenDeposits(context.Background(), lg,
		map[string]Adapter{"usdt_trc20": NewTRC20Adapter(s.pool, ChainTRC20)}, 10)
	if err != nil {
		t.Fatalf("sweep: %+v: %v", stats, err)
	}
	return stats
}

func addChainTransfer(t *testing.T, s *Store, address, txid string, index int, amount int64) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `
		INSERT INTO chain_transfers (tenant_id, chain, address, txid, log_index, block_number,
			contract, amount_minor, currency, confirmed, confirmed_at)
		VALUES ('t1', 'trc20', $1, $2, $3, 102, $4, $5, 'USDT', true, now())
		ON CONFLICT (chain, txid, log_index) DO NOTHING`, address, txid, index, usdtContractHex, amount); err != nil {
		t.Fatal(err)
	}
}

func assertChainBalance(t *testing.T, lg *ledger.Store, want int64) {
	t.Helper()
	ctx := context.Background()
	wallet, err := lg.CreateAccount(ctx, "t1", "u1", "USDT")
	if err != nil {
		t.Fatal(err)
	}
	got, _, _, _, err := lg.GetBalance(ctx, wallet)
	if err != nil || got != want {
		t.Fatalf("balance = %d, %v; want %d", got, err, want)
	}
}

func TestChainSameTransactionSettlesEachOrderOnce(t *testing.T) {
	s, lg := setupChainCredit(t)
	ctx := context.Background()
	first, _ := seedConfirmedTransfer(t, s, 1000000, "shared-tx")
	address := testBase58(t, strings.Repeat("22", 20))
	if _, err := s.ImportAddresses(ctx, "t1", ChainTRC20, []string{address}, "b"); err != nil {
		t.Fatal(err)
	}
	second, _, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 1000000, "shared-second")
	if err != nil {
		t.Fatal(err)
	}
	addChainTransfer(t, s, address, "shared-tx", 1, 1000000)
	if stats := chainSweep(t, s, lg); stats.Paid != 2 {
		t.Fatalf("paid = %d, want 2", stats.Paid)
	}
	for _, order := range []string{first, second} {
		var key string
		var status int16
		if err := s.pool.QueryRow(ctx, `SELECT channel_order_id, status FROM deposit_orders WHERE id=$1`, order).Scan(&key, &status); err != nil {
			t.Fatal(err)
		}
		if key != "trc20:"+order || status != 4 {
			t.Errorf("order %s: channel key=%q status=%d", order, key, status)
		}
		if err := s.ProcessCallback(ctx, lg, "t1", "usdt_trc20", "trc20:"+order, order, "paid", 1000000); err != nil {
			t.Errorf("replay %s: %v", order, err)
		}
	}
	chainSweep(t, s, lg)
	var callbacks int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM payment_callbacks WHERE order_id IN ($1,$2)`, first, second).Scan(&callbacks); err != nil || callbacks != 2 {
		t.Errorf("callbacks = %d, %v; want 2", callbacks, err)
	}
	assertChainBalance(t, lg, 2000000)
}

func TestChainFinalizationRetryUsesFrozenCreditAndRecordsEachIncrement(t *testing.T) {
	s, lg := setupChainCredit(t)
	ctx := context.Background()
	order, address := seedConfirmedTransfer(t, s, 1000000, "original-tx")
	// Fail the deposit-side commit boundary, not ledger.Post.
	if _, err := s.pool.Exec(ctx, `ALTER TABLE deposit_orders ADD CONSTRAINT test_fail_finalize CHECK (status <> 4)`); err != nil {
		t.Fatal(err)
	}
	adapters := map[string]Adapter{"usdt_trc20": NewTRC20Adapter(s.pool, ChainTRC20)}
	if stats, err := s.SweepOpenDeposits(ctx, lg, adapters, 10); err == nil || !strings.Contains(err.Error(), "test_fail_finalize") || stats.Paid != 0 {
		t.Fatalf("first sweep = %+v, %v; want finalization failure", stats, err)
	}
	assertChainBalance(t, lg, 1000000)
	addChainTransfer(t, s, address, "original-tx", 1, 200000)
	addChainTransfer(t, s, address, "original-tx", 2, 300000)
	if _, err := s.pool.Exec(ctx, `ALTER TABLE deposit_orders DROP CONSTRAINT test_fail_finalize;
		UPDATE deposit_orders SET expires_at=now()-interval '2 days' WHERE status=3`); err != nil {
		t.Fatal(err)
	}
	if scanned, credited, err := s.RetryUncredited(ctx, lg, 10); err != nil || scanned != 1 || credited != 1 {
		t.Fatalf("retry = %d/%d, %v; want 1/1", scanned, credited, err)
	}
	chainSweep(t, s, lg)
	addChainTransfer(t, s, address, "original-tx", 2, 300000)
	chainSweep(t, s, lg)
	var status int16
	var credit int64
	if err := s.pool.QueryRow(ctx, `SELECT status, credited_minor FROM deposit_orders WHERE id=$1`, order).Scan(&status, &credit); err != nil || status != 4 || credit != 1000000 {
		t.Fatalf("order = %d/%d, %v; want 4/1000000", status, credit, err)
	}
	assertChainBalance(t, lg, 1000000)
	diffs, err := s.ListDiffs(ctx, "t1", 0, 10)
	if err != nil || len(diffs) != 2 {
		t.Fatalf("diffs = %+v, %v; want two independent increments", diffs, err)
	}
	if diffs[0].DiffMinor+diffs[1].DiffMinor != -500000 || diffs[0].DiffMinor == diffs[1].DiffMinor {
		t.Fatalf("increment diffs = %d, %d", diffs[0].DiffMinor, diffs[1].DiffMinor)
	}
}

func TestChainLateTransfersDoNotSettleOrChangeTerminalOrder(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int16
	}{{"expired", 1}, {"closed", 6}, {"credited_legacy", 4}} {
		t.Run(tc.name, func(t *testing.T) {
			s, lg := setupChainCredit(t)
			ctx := context.Background()
			order, address := seedConfirmedTransfer(t, s, 1000000, "late")
			if _, err := s.pool.Exec(ctx, `UPDATE deposit_orders SET status=$2,
				expires_at=CASE WHEN $2::smallint=1 THEN now()-interval '2 days' ELSE expires_at END WHERE id=$1`, order, tc.status); err != nil {
				t.Fatal(err)
			}
			addChainTransfer(t, s, address, "late", 1, 500000)
			chainSweep(t, s, lg)
			chainSweep(t, s, lg)
			var status int16
			if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id=$1`, order).Scan(&status); err != nil || status != tc.status {
				t.Fatalf("status = %d, %v; want %d", status, err, tc.status)
			}
			diffs, err := s.ListDiffs(ctx, "t1", 0, 10)
			if err != nil || len(diffs) != 2 {
				t.Fatalf("diffs = %+v, %v; want two", diffs, err)
			}
			assertChainBalance(t, lg, 0)
		})
	}
}

func TestChainFrozenTransferSetRejectsAppend(t *testing.T) {
	s, lg := setupChainCredit(t)
	ctx := context.Background()
	order, address := seedConfirmedTransfer(t, s, 1000000, "sealed")
	chainSweep(t, s, lg)
	addChainTransfer(t, s, address, "sealed", 1, 200000)
	_, err := s.pool.Exec(ctx, `INSERT INTO trc20_receipt_transfers (chain,txid,log_index,order_id,amount_minor)
		VALUES ('trc20','sealed',1,$1,200000)`, order)
	if err == nil {
		t.Fatal("a frozen receipt accepted another transfer")
	}
	if !strings.Contains(err.Error(), "frozen") {
		t.Fatalf("append error = %v, want the freeze guard trigger", err)
	}
}

func TestThirdPartyUSDTCallbackKeepsOrdinarySettlement(t *testing.T) {
	s, lg := setupChainCredit(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('provider','t1','provider','crypto','USDT',1,1000000000)`); err != nil {
		t.Fatal(err)
	}
	order, err := s.CreateDepositOrder(ctx, "t1", "u1", "provider", "USDT", 1000000, "third-party")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessCallback(ctx, lg, "t1", "provider", "provider-ref", order, "paid", 1000000); err != nil {
		t.Fatal(err)
	}
	assertChainBalance(t, lg, 1000000)
}

// A channel whose fee consumes the whole receipt leaves credit 0. That must
// park the order with event diffs and stay sweep-stable, not freeze a receipt
// the CHECK rejects and make every sweep fail.
func TestChainFullReceiptWithZeroCreditParksWithoutSweepError(t *testing.T) {
	s, lg := setupChainCredit(t)
	ctx := context.Background()
	order, _ := seedConfirmedTransfer(t, s, 1000000, "zero-credit")
	// A persisted fee that consumes the whole receipt (mirrors the fee-injection
	// style of the callback tests) must park, not break every sweep pass.
	if _, err := s.pool.Exec(ctx, `UPDATE deposit_orders SET fee_minor = amount_minor WHERE id=$1`, order); err != nil {
		t.Fatalf("set fee: %v", err)
	}

	if stats := chainSweep(t, s, lg); stats.Errors != 0 {
		t.Fatalf("first sweep = %+v, want no errors", stats)
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id=$1`, order).Scan(&status); err != nil {
		t.Fatalf("read order: %v", err)
	}
	if status != 7 {
		t.Fatalf("order status = %d, want 7 (挂账)", status)
	}
	var receipts, diffs int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM trc20_deposit_receipts WHERE order_id=$1`, order).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if receipts != 0 {
		t.Fatalf("receipts = %d, want 0 (zero credit is not a frozen settlement)", receipts)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_diffs WHERE order_id=$1`, order).Scan(&diffs); err != nil {
		t.Fatal(err)
	}
	if diffs != 1 {
		t.Fatalf("diffs = %d, want 1", diffs)
	}
	assertChainBalance(t, lg, 0)

	if stats := chainSweep(t, s, lg); stats.Errors != 0 {
		t.Fatalf("second sweep = %+v, want stable no errors", stats)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_diffs WHERE order_id=$1`, order).Scan(&diffs); err != nil {
		t.Fatal(err)
	}
	if diffs != 1 {
		t.Fatalf("diffs after replay = %d, want 1 (event diffs stay deduplicated)", diffs)
	}
}

func TestChainCallbackCannotCreditWithoutFrozenReceipt(t *testing.T) {
	s, lg := setupChainCredit(t)
	ctx := context.Background()
	order, _ := seedConfirmedTransfer(t, s, 1000000, "unfrozen")
	// Even a callback guessing the final order key must not settle mutable facts.
	if err := s.ProcessCallback(ctx, lg, "t1", "usdt_trc20", "trc20:"+order, order, "paid", 1000000); err == nil {
		t.Fatal("callback without frozen receipt succeeded")
	}
	assertChainBalance(t, lg, 0)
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
	items, err := s.ListDiffs(ctx, "t1", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RequestManualCredit(ctx, "t1", items[0].ID, "maker", "review"); err != nil {
		t.Fatal(err)
	}
	if err := s.ApproveManualCredit(ctx, lg, "t1", items[0].ID, "checker", "review"); err == nil || !strings.Contains(err.Error(), "TRC20") {
		t.Errorf("manual approval = %v, want explicit TRC20 rejection", err)
	}
	assertChainBalance(t, lg, 0)
	posted, err := lg.JournalExists(ctx, "deposit:"+orderID)
	if err != nil {
		t.Fatalf("JournalExists: %v", err)
	}
	if posted {
		t.Fatal("overpayment must not credit the wallet")
	}
}
