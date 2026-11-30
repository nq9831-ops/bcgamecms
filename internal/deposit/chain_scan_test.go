package deposit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type fakeChainSource struct {
	head     int64
	blocks   map[int64]ChainBlock
	receipts map[string]bool
	errOn    map[int64]bool
}

func (f *fakeChainSource) SolidHead(context.Context) (int64, error) { return f.head, nil }

func (f *fakeChainSource) BlockByNumber(_ context.Context, number int64) (ChainBlock, error) {
	if f.errOn[number] {
		return ChainBlock{}, errors.New("node unavailable")
	}
	block, ok := f.blocks[number]
	if !ok {
		return ChainBlock{}, fmt.Errorf("no block %d", number)
	}
	return block, nil
}

func (f *fakeChainSource) ReceiptSuccess(_ context.Context, txID string) (bool, error) {
	return f.receipts[txID], nil
}

func testBase58(t *testing.T, body string) string {
	t.Helper()
	address, err := TronHexToBase58(tronAddressPrefix + body)
	if err != nil {
		t.Fatalf("test address: %v", err)
	}
	return address
}

func usdtTx(txID, toBody string, amountWord string) ChainTx {
	return ChainTx{
		TxID:            txID,
		ContractRet:     "SUCCESS",
		Type:            "TriggerSmartContract",
		ContractAddress: usdtContractHex,
		OwnerAddress:    tronAddressPrefix + strings.Repeat("7", 40),
		Data:            transferData(word20(toBody), amountWord),
	}
}

func blockAt(number int64, parent string, txs ...ChainTx) ChainBlock {
	return ChainBlock{
		Number:     number,
		Hash:       fmt.Sprintf("hash-%d", number),
		ParentHash: parent,
		Txs:        txs,
	}
}

// setupScan binds one collection address to a live order and returns the store,
// the address body used in calldata, and the order id.
func setupScan(t *testing.T) (*Store, string, string) {
	t.Helper()
	s := setupChainDeposit(t)
	ctx := context.Background()
	body := strings.Repeat("11", 20)
	address := testBase58(t, body)
	if _, err := s.ImportAddresses(ctx, "t1", ChainTRC20, []string{address}, "batch-1"); err != nil {
		t.Fatalf("import: %v", err)
	}
	orderID, bound, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 1000000, "scan-key-1")
	if err != nil {
		t.Fatalf("create order: %v", err)
	}
	if bound != address {
		t.Fatalf("bound %q, want %q", bound, address)
	}
	return s, body, orderID
}

func TestScanInitializesCursorAtSolidHead(t *testing.T) {
	s, _, _ := setupScan(t)
	ctx := context.Background()
	source := &fakeChainSource{head: 500, blocks: map[int64]ChainBlock{}}

	stats, err := s.ScanChain(ctx, "t1", ChainTRC20, source, usdtContractHex, 10)
	if err != nil {
		t.Fatalf("ScanChain: %v", err)
	}
	if stats.Scanned != 0 {
		t.Fatalf("scanned = %d, want 0 (history must not be replayed)", stats.Scanned)
	}
	var lastBlock int64
	if err := s.pool.QueryRow(ctx, `SELECT last_block FROM chain_scan_cursors WHERE tenant_id='t1' AND chain=$1`, ChainTRC20).Scan(&lastBlock); err != nil {
		t.Fatalf("read cursor: %v", err)
	}
	if lastBlock != 500 {
		t.Fatalf("cursor = %d, want solid head 500", lastBlock)
	}
}

func TestScanRecordsConfirmedTransferIntoBoundAddress(t *testing.T) {
	s, body, _ := setupScan(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash) VALUES ('t1',$1,100,'hash-100')`, ChainTRC20); err != nil {
		t.Fatalf("seed cursor: %v", err)
	}
	source := &fakeChainSource{
		head:     101,
		blocks:   map[int64]ChainBlock{101: blockAt(101, "hash-100", usdtTx("tx-a", body, strings.Repeat("0", 58)+"0f4240"))},
		receipts: map[string]bool{"tx-a": true},
	}

	stats, err := s.ScanChain(ctx, "t1", ChainTRC20, source, usdtContractHex, 10)
	if err != nil {
		t.Fatalf("ScanChain: %v", err)
	}
	if stats.Recorded != 1 {
		t.Fatalf("recorded = %d, want 1 (stats %+v)", stats.Recorded, stats)
	}
	var amount int64
	var confirmed bool
	var blockNumber int64
	var blockHash, txid string
	if err := s.pool.QueryRow(ctx, `
		SELECT amount_minor, confirmed, block_number, block_hash, txid FROM chain_transfers WHERE address=$1`,
		testBase58(t, body)).Scan(&amount, &confirmed, &blockNumber, &blockHash, &txid); err != nil {
		t.Fatalf("read transfer: %v", err)
	}
	if amount != 1000000 || !confirmed || blockNumber != 101 || blockHash != "hash-101" || txid != "tx-a" {
		t.Fatalf("transfer = %d/%v/%d/%s/%s", amount, confirmed, blockNumber, blockHash, txid)
	}
	var lastBlock int64
	var lastHash string
	if err := s.pool.QueryRow(ctx, `SELECT last_block, last_block_hash FROM chain_scan_cursors WHERE tenant_id='t1' AND chain=$1`, ChainTRC20).Scan(&lastBlock, &lastHash); err != nil {
		t.Fatalf("read cursor: %v", err)
	}
	if lastBlock != 101 || lastHash != "hash-101" {
		t.Fatalf("cursor = %d/%s, want 101/hash-101", lastBlock, lastHash)
	}
}

func TestScanIgnoresTransferToUnboundAddress(t *testing.T) {
	s, _, _ := setupScan(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash) VALUES ('t1',$1,100,'hash-100')`, ChainTRC20); err != nil {
		t.Fatalf("seed cursor: %v", err)
	}
	source := &fakeChainSource{
		head:     101,
		blocks:   map[int64]ChainBlock{101: blockAt(101, "hash-100", usdtTx("tx-b", strings.Repeat("99", 20), strings.Repeat("0", 58)+"0f4240"))},
		receipts: map[string]bool{"tx-b": true},
	}

	if _, err := s.ScanChain(ctx, "t1", ChainTRC20, source, usdtContractHex, 10); err != nil {
		t.Fatalf("ScanChain: %v", err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM chain_transfers`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatalf("recorded %d transfers to unbound addresses, want 0", count)
	}
}

func TestScanSkipsTransferWithFailedReceipt(t *testing.T) {
	s, body, _ := setupScan(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash) VALUES ('t1',$1,100,'hash-100')`, ChainTRC20); err != nil {
		t.Fatalf("seed cursor: %v", err)
	}
	source := &fakeChainSource{
		head:     101,
		blocks:   map[int64]ChainBlock{101: blockAt(101, "hash-100", usdtTx("tx-c", body, strings.Repeat("0", 58)+"0f4240"))},
		receipts: map[string]bool{"tx-c": false},
	}

	stats, err := s.ScanChain(ctx, "t1", ChainTRC20, source, usdtContractHex, 10)
	if err != nil {
		t.Fatalf("ScanChain: %v", err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM chain_transfers`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 || stats.Recorded != 0 {
		t.Fatalf("failed receipt recorded %d rows (stats %+v), want 0", count, stats)
	}
}

func TestScanRollsBackCursorOnReorg(t *testing.T) {
	s, body, _ := setupScan(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash) VALUES ('t1',$1,100,'hash-100')`, ChainTRC20); err != nil {
		t.Fatalf("seed cursor: %v", err)
	}
	source := &fakeChainSource{
		head: 101,
		// parentHash does not match the stored cursor hash: block 101 is on another branch.
		blocks:   map[int64]ChainBlock{101: blockAt(101, "hash-OTHER", usdtTx("tx-d", body, strings.Repeat("0", 58)+"0f4240"))},
		receipts: map[string]bool{"tx-d": true},
	}

	stats, err := s.ScanChain(ctx, "t1", ChainTRC20, source, usdtContractHex, 10)
	if err != nil {
		t.Fatalf("ScanChain: %v", err)
	}
	if stats.Reorgs != 1 {
		t.Fatalf("reorgs = %d, want 1", stats.Reorgs)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM chain_transfers`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatalf("orphan branch recorded %d transfers, want 0", count)
	}
	var lastBlock int64
	if err := s.pool.QueryRow(ctx, `SELECT last_block FROM chain_scan_cursors WHERE tenant_id='t1' AND chain=$1`, ChainTRC20).Scan(&lastBlock); err != nil {
		t.Fatalf("read cursor: %v", err)
	}
	if lastBlock >= 101 {
		t.Fatalf("cursor = %d, want rolled back below 101", lastBlock)
	}
}

func TestScanRescanDoesNotDuplicateTransfer(t *testing.T) {
	s, body, _ := setupScan(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash) VALUES ('t1',$1,100,'hash-100')`, ChainTRC20); err != nil {
		t.Fatalf("seed cursor: %v", err)
	}
	block := blockAt(101, "hash-100", usdtTx("tx-e", body, strings.Repeat("0", 58)+"0f4240"))
	source := &fakeChainSource{head: 101, blocks: map[int64]ChainBlock{101: block}, receipts: map[string]bool{"tx-e": true}}

	if _, err := s.ScanChain(ctx, "t1", ChainTRC20, source, usdtContractHex, 10); err != nil {
		t.Fatalf("first scan: %v", err)
	}
	// Rewind the cursor as a crash-recovery replay would and scan the same block again.
	if _, err := s.pool.Exec(ctx, `UPDATE chain_scan_cursors SET last_block=100, last_block_hash='hash-100' WHERE tenant_id='t1'`); err != nil {
		t.Fatalf("rewind: %v", err)
	}
	if _, err := s.ScanChain(ctx, "t1", ChainTRC20, source, usdtContractHex, 10); err != nil {
		t.Fatalf("second scan: %v", err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM chain_transfers WHERE txid='tx-e'`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("tx-e stored %d times, want 1", count)
	}
}

func TestScanStopsOnBlockErrorWithoutAdvancingCursor(t *testing.T) {
	s, body, _ := setupScan(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash) VALUES ('t1',$1,100,'hash-100')`, ChainTRC20); err != nil {
		t.Fatalf("seed cursor: %v", err)
	}
	source := &fakeChainSource{
		head: 102,
		blocks: map[int64]ChainBlock{
			102: blockAt(102, "hash-101", usdtTx("tx-f", body, strings.Repeat("0", 58)+"0f4240")),
		},
		receipts: map[string]bool{"tx-f": true},
		errOn:    map[int64]bool{101: true},
	}

	stats, err := s.ScanChain(ctx, "t1", ChainTRC20, source, usdtContractHex, 10)
	if err != nil {
		t.Fatalf("ScanChain: %v", err)
	}
	if stats.Errors == 0 {
		t.Fatalf("block error not counted: %+v", stats)
	}
	// Skipping the failed block would break the parentHash chain, so the run must
	// stop and leave the cursor where it was for the next attempt.
	var lastBlock int64
	if err := s.pool.QueryRow(ctx, `SELECT last_block FROM chain_scan_cursors WHERE tenant_id='t1' AND chain=$1`, ChainTRC20).Scan(&lastBlock); err != nil {
		t.Fatalf("read cursor: %v", err)
	}
	if lastBlock != 100 {
		t.Fatalf("cursor = %d, want unchanged 100", lastBlock)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM chain_transfers`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatalf("recorded %d transfers past a failed block, want 0", count)
	}
}
