package deposit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

type fakeChainSource struct {
	head        int64
	blocks      map[int64]ChainBlock
	receipts    map[string]bool
	errOn       map[int64]bool
	beforeBlock func()
}

func (f *fakeChainSource) SolidHead(context.Context) (int64, error) { return f.head, nil }

func (f *fakeChainSource) BlockByNumber(_ context.Context, number int64) (ChainBlock, error) {
	if f.beforeBlock != nil {
		f.beforeBlock()
	}
	if f.errOn[number] {
		return ChainBlock{}, errors.New("node unavailable")
	}
	block, ok := f.blocks[number]
	if !ok {
		return ChainBlock{}, fmt.Errorf("no block %d", number)
	}
	return block, nil
}

func (f *fakeChainSource) Receipt(_ context.Context, txID string, number int64) (ChainReceipt, error) {
	ok, found := f.receipts[txID]
	if !found {
		return ChainReceipt{}, errors.New("receipt unavailable")
	}
	for _, tx := range f.blocks[number].Txs {
		if tx.TxID == txID {
			return ChainReceipt{Success: ok, Logs: []ChainLog{{
				Address: usdtContractHex[2:], Topics: []string{
					"ddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef",
					word20(tx.OwnerAddress[2:]), tx.Data[8:72],
				}, Data: tx.Data[72:],
			}}}, nil
		}
	}
	return ChainReceipt{}, errors.New("transaction not in requested block")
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
	orderID, bound, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 1000000, "scan-key-1")
	if err != nil {
		t.Fatalf("create order: %v", err)
	}
	if bound != address {
		t.Fatalf("bound %q, want %q", bound, address)
	}
	return s, body, orderID
}

func TestScanRequiresExplicitCheckpointWithoutSkippingHistory(t *testing.T) {
	s, _, _ := setupScan(t)
	ctx := context.Background()
	for _, legacy := range []bool{false, true} {
		if legacy {
			if _, err := s.pool.Exec(ctx, `INSERT INTO chain_scan_cursors (tenant_id, chain, last_block) VALUES ('t1',$1,100)`, ChainTRC20); err != nil {
				t.Fatal(err)
			}
		}
		source := &fakeChainSource{head: 500, blocks: map[int64]ChainBlock{101: blockAt(101, "hash-100")}}
		if _, err := s.ScanChain(ctx, "t1", ChainTRC20, source, usdtContractHex, 1); err == nil {
			t.Errorf("legacy=%v: expected explicit checkpoint error", legacy)
		}
		var n int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM chain_scan_cursors WHERE last_block <> 100 OR last_block_hash IS NOT NULL`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("checkpoint was implicitly set: %d, %v", n, err)
		}
	}
}

func TestScanStaleWorkerCannotMoveCursorBack(t *testing.T) {
	s, body, _ := setupScan(t)
	seedScanCheckpoint(t, s)
	ctx := context.Background()
	fast := &fakeChainSource{head: 102, blocks: map[int64]ChainBlock{
		101: blockAt(101, "hash-100"), 102: blockAt(102, "hash-101"),
	}}
	stale := &fakeChainSource{head: 101, blocks: map[int64]ChainBlock{
		101: blockAt(101, "hash-100", usdtTx("stale-fact", body, fmt.Sprintf("%064x", 123))),
	}, receipts: map[string]bool{"stale-fact": true}}
	stale.beforeBlock = func() {
		if _, err := s.ScanChain(ctx, "t1", ChainTRC20, fast, usdtContractHex, 2); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ScanChain(ctx, "t1", ChainTRC20, stale, usdtContractHex, 1); err != nil {
		t.Fatal(err)
	}
	assertScanState(t, s, 102, 0)
}

func TestScanSeesAddressBoundDuringBatch(t *testing.T) {
	s, _, _ := setupScan(t)
	seedScanCheckpoint(t, s)
	ctx := context.Background()
	body := strings.Repeat("22", 20)
	source := &fakeChainSource{
		head: 102, blocks: map[int64]ChainBlock{
			101: blockAt(101, "hash-100"),
			102: blockAt(102, "hash-101", usdtTx("new-binding", body, fmt.Sprintf("%064x", 123))),
		}, receipts: map[string]bool{"new-binding": true},
	}
	source.beforeBlock = func() {
		source.beforeBlock = nil
		address := testBase58(t, body)
		if _, err := s.ImportAddresses(ctx, "t1", ChainTRC20, []string{address}, "batch-2"); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := s.CreateChainDepositOrder(ctx, "t1", "u2", "usdt_trc20", "USDT", 123, "scan-key-2"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ScanChain(ctx, "t1", ChainTRC20, source, usdtContractHex, 2); err != nil {
		t.Fatal(err)
	}
	assertScanState(t, s, 102, 1)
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
	assertScanState(t, s, 101, 0)
}

func TestScanPreservesCheckpointOnSolidParentMismatch(t *testing.T) {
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
	if err == nil {
		t.Error("solid parent mismatch must stop the scan with an error")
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
	var hash string
	if err := s.pool.QueryRow(ctx, `SELECT COALESCE(last_block_hash,'') FROM chain_scan_cursors WHERE tenant_id='t1'`).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if lastBlock != 100 || hash != "hash-100" {
		t.Fatalf("cursor = %d/%q, want unchanged checkpoint 100/hash-100", lastBlock, hash)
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

func TestScanRetriesMissingReceiptWithoutPublishingPartialBlock(t *testing.T) {
	s, body, _ := setupScan(t)
	ctx := context.Background()
	seedScanCheckpoint(t, s)
	amount := fmt.Sprintf("%064x", 1000000)
	source := &fakeChainSource{
		head:     101,
		blocks:   map[int64]ChainBlock{101: blockAt(101, "hash-100", usdtTx("first", body, amount), usdtTx("second", body, amount))},
		receipts: map[string]bool{"first": true},
	}
	stats, err := s.ScanChain(ctx, "t1", ChainTRC20, source, usdtContractHex, 10)
	if err == nil || stats.Recorded != 0 {
		t.Errorf("scan = %+v, %v; want retryable error without publishing facts", stats, err)
	}
	assertScanState(t, s, 100, 0)
	source.receipts["second"] = true
	if _, err := s.ScanChain(ctx, "t1", ChainTRC20, source, usdtContractHex, 10); err != nil {
		t.Fatal(err)
	}
	assertScanState(t, s, 101, 2)
}

func TestScanRollsBackFactsOnPersistenceError(t *testing.T) {
	s, body, _ := setupScan(t)
	ctx := context.Background()
	seedScanCheckpoint(t, s)
	if _, err := s.pool.Exec(ctx, `ALTER TABLE chain_transfers ADD CHECK (txid <> 'second')`); err != nil {
		t.Fatal(err)
	}
	amount := fmt.Sprintf("%064x", 1000000)
	source := &fakeChainSource{
		head:     101,
		blocks:   map[int64]ChainBlock{101: blockAt(101, "hash-100", usdtTx("first", body, amount), usdtTx("second", body, amount))},
		receipts: map[string]bool{"first": true, "second": true},
	}
	stats, err := s.ScanChain(ctx, "t1", ChainTRC20, source, usdtContractHex, 10)
	if err == nil || stats.Recorded != 0 {
		t.Errorf("scan = %+v, %v; want persistence error without publishing facts", stats, err)
	}
	assertScanState(t, s, 100, 0)
}

func seedScanCheckpoint(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash) VALUES ('t1',$1,100,'hash-100')`, ChainTRC20); err != nil {
		t.Fatal(err)
	}
}

func assertScanState(t *testing.T, s *Store, wantBlock int64, wantFacts int) {
	t.Helper()
	var block int64
	var facts int
	if err := s.pool.QueryRow(context.Background(), `SELECT last_block, (SELECT count(*) FROM chain_transfers) FROM chain_scan_cursors WHERE tenant_id='t1' AND chain=$1`, ChainTRC20).Scan(&block, &facts); err != nil {
		t.Fatal(err)
	}
	if block != wantBlock || facts != wantFacts {
		t.Fatalf("cursor=%d facts=%d, want %d/%d", block, facts, wantBlock, wantFacts)
	}
}

func TestScanRecordsOnlyReceiptLogsAtOriginalIndices(t *testing.T) {
	s, body, orderID := setupScan(t)
	seedScanCheckpoint(t, s)
	emitter := usdtContractHex[2:]
	from := strings.Repeat("3", 40)
	topics := []string{"ddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef", word20(from), word20(body)}
	oldCall := usdtTx("calldata-only", body, fmt.Sprintf("%064x", 1000000))
	tx := usdtTx("router", strings.Repeat("9", 40), fmt.Sprintf("%064x", 99))
	tx.ContractAddress = "41" + strings.Repeat("8", 40)
	block, err := json.Marshal(map[string]any{
		"blockID": "hash-101", "block_header": map[string]any{"raw_data": map[string]any{"number": 101, "parentHash": "hash-100"}},
		"transactions": []any{nodeTestTransaction(tx), nodeTestTransaction(oldCall)},
	})
	if err != nil {
		t.Fatal(err)
	}
	source := newNodeSourceForTest(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/walletsolidity/getnowblock":
			_, _ = w.Write(block)
		case "/wallet/getblockbynum", "/walletsolidity/getblockbynum":
			_, _ = w.Write(block)
		case "/wallet/gettransactioninfobyid", "/walletsolidity/gettransactioninfobyid":
			var request map[string]string
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			receipt := map[string]any{"id": request["value"], "blockNumber": 101, "receipt": map[string]string{"result": "SUCCESS"}}
			if request["value"] == "router" {
				receipt["log"] = []any{
					map[string]any{"address": strings.Repeat("8", 40), "topics": topics, "data": fmt.Sprintf("%064x", 9)},
					map[string]any{"address": emitter, "topics": topics, "data": fmt.Sprintf("%064x", 12)},
					map[string]any{"address": emitter, "topics": topics, "data": fmt.Sprintf("%064x", 23)},
				}
			}
			_ = json.NewEncoder(w).Encode(receipt)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := context.Background()
	if _, err := s.ScanChain(ctx, "t1", ChainTRC20, source, usdtContractHex, 10); err != nil {
		t.Fatal(err)
	}
	assertScanState(t, s, 101, 2)
	for index, want := range map[int]int64{1: 12, 2: 23} {
		var sender string
		var amount int64
		if err := s.pool.QueryRow(ctx, `SELECT from_address, amount_minor FROM chain_transfers WHERE txid='router' AND log_index=$1`, index).Scan(&sender, &amount); err != nil {
			t.Fatal(err)
		}
		if sender != testBase58(t, from) || amount != want {
			t.Fatalf("log %d: sender=%s amount=%d, want log sender and amount=%d", index, sender, amount, want)
		}
	}
	query, err := NewTRC20Adapter(s.pool, ChainTRC20).QueryOrder(ctx, "usdt_trc20", orderID)
	if err != nil || query.State != ChannelOrderPaid || query.PaidMinor != 35 {
		t.Fatalf("existing adapter sees %+v, %v; want paid with summed log amount 35", query, err)
	}
}

func nodeTestTransaction(tx ChainTx) map[string]any {
	return map[string]any{"txID": tx.TxID, "ret": []map[string]string{{"contractRet": tx.ContractRet}},
		"raw_data": map[string]any{"contract": []map[string]any{{"type": tx.Type, "parameter": map[string]any{
			"value": map[string]string{"contract_address": tx.ContractAddress, "owner_address": tx.OwnerAddress, "data": tx.Data},
		}}}}}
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
	if err == nil {
		t.Fatal("expected block fetch error")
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
