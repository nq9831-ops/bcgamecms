package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"bcgame/internal/deposit"

	"github.com/jackc/pgx/v5/pgxpool"
)

const chainTestContractHex = "41a614f803b6fd780986a42c78ec9c7f77e6ded13c"

// fakeChainNode is a stand-in for java-tron: it serves solid blocks and receipts
// without any network access, and can fail one block height on demand.
type fakeChainNode struct {
	head     int64
	headErr  error
	blocks   map[int64]deposit.ChainBlock
	receipts map[string]bool
	errOn    map[int64]bool
}

func (f *fakeChainNode) SolidHead(context.Context) (int64, error) { return f.head, f.headErr }

func (f *fakeChainNode) BlockByNumber(_ context.Context, number int64) (deposit.ChainBlock, error) {
	if f.errOn[number] {
		return deposit.ChainBlock{}, fmt.Errorf("node unavailable at %d", number)
	}
	block, ok := f.blocks[number]
	if !ok {
		return deposit.ChainBlock{}, fmt.Errorf("no block %d", number)
	}
	return block, nil
}

func (f *fakeChainNode) Receipt(_ context.Context, txID string, number int64) (deposit.ChainReceipt, error) {
	ok, found := f.receipts[txID]
	if !found {
		return deposit.ChainReceipt{}, fmt.Errorf("missing receipt for %s", txID)
	}
	for _, tx := range f.blocks[number].Txs {
		if tx.TxID == txID {
			return deposit.ChainReceipt{Success: ok, Logs: []deposit.ChainLog{{
				Address: chainTestContractHex[2:], Topics: []string{
					"ddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef",
					strings.Repeat("0", 24) + tx.OwnerAddress[2:], tx.Data[8:72],
				}, Data: tx.Data[72:],
			}}}, nil
		}
	}
	return deposit.ChainReceipt{}, fmt.Errorf("transaction %s not in requested block %d", txID, number)
}

// schedulerChainEnv is an isolated deposit schema with the chain tables, the
// operator-configured USDT channel and a store over it.
type schedulerChainEnv struct {
	ctx   context.Context
	pool  *pgxpool.Pool
	store *deposit.Store
}

func newSchedulerChainEnv(t *testing.T) *schedulerChainEnv {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	}
	schema := fmt.Sprintf("chain_sched_%d_%d", os.Getpid(), time.Now().UnixNano())
	cfg, err := pgxpool.ParseConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("ping postgres: %v (integration tests require a live database)", err)
	}
	t.Cleanup(pool.Close)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
	})
	for _, name := range []string{
		"001_init.sql", "002_diffs.sql", "003_channel_metadata.sql", "004_refunds.sql",
		"005_recon_indexes.sql", "006_rg_indexes.sql", "007_usdt_chain.sql",
		"010_chain_readiness.sql",
	} {
		applyFile(t, pool, "../../db/deposit/migrations/"+name)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('usdt_trc20', 't1', 'usdt_trc20', 'crypto', 'USDT', 1, 1000000000),
			('usdt_trc20_t2', 't2', 'usdt_trc20', 'crypto', 'USDT', 1, 1000000000)`); err != nil {
		t.Fatalf("seed channels: %v", err)
	}
	return &schedulerChainEnv{ctx: ctx, pool: pool, store: deposit.NewStore(pool)}
}

// bindCollectionAddress imports one address and binds it to a fresh order.
func (e *schedulerChainEnv) bindCollectionAddress(t *testing.T, tenantID, channelID, body, key string) (string, string) {
	t.Helper()
	address, err := deposit.TronHexToBase58("41" + body)
	if err != nil {
		t.Fatalf("collection address: %v", err)
	}
	if _, err := e.store.ImportAddresses(e.ctx, tenantID, deposit.ChainTRC20, []string{address}, "batch-1"); err != nil {
		t.Fatalf("import: %v", err)
	}
	orderID, bound, _, err := e.store.CreateChainDepositOrder(e.ctx, tenantID, "u1", channelID, "USDT", 1000000, key)
	if err != nil {
		t.Fatalf("create chain order: %v", err)
	}
	if bound != address {
		t.Fatalf("bound %q, want %q", bound, address)
	}
	return address, orderID
}

func (e *schedulerChainEnv) seedCursor(t *testing.T, tenantID string, lastBlock int64) {
	t.Helper()
	if _, err := e.pool.Exec(e.ctx, `
		INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash)
		VALUES ($1, $2, $3, $4)`, tenantID, deposit.ChainTRC20, lastBlock, fmt.Sprintf("hash-%d", lastBlock)); err != nil {
		t.Fatalf("seed cursor: %v", err)
	}
}

func chainTestBlock(number int64, txs ...deposit.ChainTx) deposit.ChainBlock {
	return deposit.ChainBlock{
		Number: number, Hash: fmt.Sprintf("hash-%d", number),
		ParentHash: fmt.Sprintf("hash-%d", number-1), Txs: txs,
	}
}

func chainTestTransfer(txID, toBody string, amountMinor int64) deposit.ChainTx {
	return deposit.ChainTx{
		TxID: txID, ContractRet: "SUCCESS", Type: "TriggerSmartContract",
		ContractAddress: chainTestContractHex,
		OwnerAddress:    "41" + strings.Repeat("7", 40),
		Data:            "a9059cbb" + strings.Repeat("0", 24) + toBody + fmt.Sprintf("%064x", amountMinor),
	}
}

func chainTestJob(env *schedulerChainEnv, source deposit.ChainSource, tenants []string, maxBlocks int) chainScanJob {
	return chainScanJob{
		store: env.store, tenants: tenants, chain: deposit.ChainTRC20, source: source,
		contract: chainTestContractHex, maxBlocks: maxBlocks, interval: time.Minute,
	}
}

func TestChainScanJobRecordsConfirmedTransferOnce(t *testing.T) {
	env := newSchedulerChainEnv(t)
	body := strings.Repeat("11", 20)
	env.bindCollectionAddress(t, "t1", "usdt_trc20", body, "scan-key-1")
	env.seedCursor(t, "t1", 100)
	source := &fakeChainNode{
		head:     101,
		blocks:   map[int64]deposit.ChainBlock{101: chainTestBlock(101, chainTestTransfer("tx-1", body, 1000000))},
		receipts: map[string]bool{"tx-1": true},
	}
	job := chainTestJob(env, source, []string{"t1"}, 10)
	if err := job.Run(env.ctx); err != nil {
		t.Fatalf("first run: %v", err)
	}
	if err := job.Run(env.ctx); err != nil {
		t.Fatalf("second run: %v", err)
	}
	var transfers int
	var amount int64
	var confirmed bool
	if err := env.pool.QueryRow(env.ctx, `SELECT count(*) FROM chain_transfers`).Scan(&transfers); err != nil {
		t.Fatalf("count transfers: %v", err)
	}
	if transfers != 1 {
		t.Fatalf("transfers = %d, want 1 (a replayed scan must not duplicate facts)", transfers)
	}
	if err := env.pool.QueryRow(env.ctx, `SELECT amount_minor, confirmed FROM chain_transfers WHERE txid='tx-1'`).Scan(&amount, &confirmed); err != nil {
		t.Fatalf("read transfer: %v", err)
	}
	if amount != 1000000 || !confirmed {
		t.Fatalf("transfer amount=%d confirmed=%v, want 1000000/true", amount, confirmed)
	}
	var lastBlock int64
	if err := env.pool.QueryRow(env.ctx, `SELECT last_block FROM chain_scan_cursors WHERE tenant_id='t1'`).Scan(&lastBlock); err != nil {
		t.Fatalf("read cursor: %v", err)
	}
	if lastBlock != 101 {
		t.Fatalf("cursor = %d, want 101", lastBlock)
	}
}

func TestChainScanJobBoundsBlocksPerPass(t *testing.T) {
	env := newSchedulerChainEnv(t)
	env.seedCursor(t, "t1", 100)
	blocks := make(map[int64]deposit.ChainBlock, 5)
	for number := int64(101); number <= 105; number++ {
		blocks[number] = chainTestBlock(number)
	}
	job := chainTestJob(env, &fakeChainNode{head: 105, blocks: blocks}, []string{"t1"}, 2)
	for _, want := range []int64{102, 104, 105} {
		if err := job.Run(env.ctx); err != nil {
			t.Fatalf("run: %v", err)
		}
		var lastBlock int64
		if err := env.pool.QueryRow(env.ctx, `SELECT last_block FROM chain_scan_cursors WHERE tenant_id='t1'`).Scan(&lastBlock); err != nil {
			t.Fatalf("read cursor: %v", err)
		}
		if lastBlock != want {
			t.Fatalf("cursor = %d, want %d (bounded pass)", lastBlock, want)
		}
	}
}

func TestChainScanJobRequiresExplicitCheckpoint(t *testing.T) {
	env := newSchedulerChainEnv(t)
	body := strings.Repeat("22", 20)
	env.bindCollectionAddress(t, "t1", "usdt_trc20", body, "scan-key-head")
	source := &fakeChainNode{
		head:     500,
		blocks:   map[int64]deposit.ChainBlock{500: chainTestBlock(500, chainTestTransfer("tx-old", body, 1000000))},
		receipts: map[string]bool{"tx-old": true},
	}
	if err := chainTestJob(env, source, []string{"t1"}, 10).Run(env.ctx); err == nil || !strings.Contains(err.Error(), "checkpoint") {
		t.Fatalf("run = %v, want explicit checkpoint error", err)
	}
	var cursors int
	if err := env.pool.QueryRow(env.ctx, `SELECT count(*) FROM chain_scan_cursors`).Scan(&cursors); err != nil || cursors != 0 {
		t.Fatalf("cursors = %d, %v; scan must not jump to the head", cursors, err)
	}
	var transfers int
	if err := env.pool.QueryRow(env.ctx, `SELECT count(*) FROM chain_transfers`).Scan(&transfers); err != nil {
		t.Fatalf("count transfers: %v", err)
	}
	if transfers != 0 {
		t.Fatalf("transfers = %d, want 0 (history must not be replayed)", transfers)
	}
}

// TestChainScanJobTenantFailureIsNotFatal proves one tenant's node failure is
// logged and returned without stopping the other tenants or the next tick.
func TestChainScanJobTenantFailureIsNotFatal(t *testing.T) {
	env := newSchedulerChainEnv(t)
	body2 := strings.Repeat("33", 20)
	env.bindCollectionAddress(t, "t2", "usdt_trc20_t2", body2, "scan-key-t2")
	env.seedCursor(t, "t1", 100)
	env.seedCursor(t, "t2", 200)
	source := &fakeChainNode{
		head:  201,
		errOn: map[int64]bool{101: true},
		blocks: map[int64]deposit.ChainBlock{
			201: chainTestBlock(201, chainTestTransfer("tx-t2", body2, 1000000)),
		},
		receipts: map[string]bool{"tx-t2": true},
	}
	job := chainTestJob(env, source, []string{"t1", "t2"}, 1)
	err := job.Run(env.ctx)
	if err == nil || !strings.Contains(err.Error(), "t1") {
		t.Fatalf("run error = %v, want the failing tenant t1 reported", err)
	}
	var transfers int
	if err := env.pool.QueryRow(env.ctx, `SELECT count(*) FROM chain_transfers WHERE tenant_id='t2'`).Scan(&transfers); err != nil {
		t.Fatalf("count t2 transfers: %v", err)
	}
	if transfers != 1 {
		t.Fatalf("t2 transfers = %d, want 1 (the healthy tenant still progressed)", transfers)
	}
	var lastBlock int64
	if err := env.pool.QueryRow(env.ctx, `SELECT last_block FROM chain_scan_cursors WHERE tenant_id='t1'`).Scan(&lastBlock); err != nil {
		t.Fatalf("read t1 cursor: %v", err)
	}
	if lastBlock != 100 {
		t.Fatalf("t1 cursor = %d, want 100 (a failed block must not advance the cursor)", lastBlock)
	}
	// The next tick retries the failed tenant once the node recovers.
	source.errOn = nil
	source.blocks[101] = chainTestBlock(101)
	if err := job.Run(env.ctx); err != nil {
		t.Fatalf("recovered run: %v", err)
	}
	if err := env.pool.QueryRow(env.ctx, `SELECT last_block FROM chain_scan_cursors WHERE tenant_id='t1'`).Scan(&lastBlock); err != nil {
		t.Fatalf("read t1 cursor after recovery: %v", err)
	}
	if lastBlock != 101 {
		t.Fatalf("t1 cursor after recovery = %d, want 101", lastBlock)
	}
}

func TestNewChainScanJobValidatesConfiguration(t *testing.T) {
	env := newSchedulerChainEnv(t)
	tests := []struct {
		name    string
		chain   ChainConfig
		wantJob bool
		wantErr string
	}{
		{name: "disabled without node URL", chain: ChainConfig{}, wantJob: false},
		{
			name:    "valid node and contract",
			chain:   ChainConfig{NodeURL: "https://node.example", Contract: chainTestContractHex, MaxBlocks: 20, Timeout: 5 * time.Second},
			wantJob: true,
		},
		{
			name:    "missing contract",
			chain:   ChainConfig{NodeURL: "https://node.example", MaxBlocks: 20, Timeout: 5 * time.Second},
			wantErr: "contract",
		},
		{
			name:    "malformed contract",
			chain:   ChainConfig{NodeURL: "https://node.example", Contract: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", MaxBlocks: 20, Timeout: 5 * time.Second},
			wantErr: "contract",
		},
		{
			name:    "invalid node URL",
			chain:   ChainConfig{NodeURL: "ftp://node.example", Contract: chainTestContractHex, MaxBlocks: 20, Timeout: 5 * time.Second},
			wantErr: "node",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := schedulerTestConfig()
			cfg.Chain = tt.chain
			job, err := newChainScanJob(cfg, env.store, discardLogger())
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantJob && job == nil {
				t.Fatal("configured chain scan must produce a job")
			}
			if !tt.wantJob && job != nil {
				t.Fatalf("unconfigured chain scan produced %v", job)
			}
		})
	}
}

func TestNewJobsRegistersChainScanJob(t *testing.T) {
	cfg := schedulerTestConfig()
	cfg.Intervals.ChainScan = 15 * time.Second
	cfg.Chain = ChainConfig{
		NodeURL: "https://node.example", Contract: chainTestContractHex,
		MaxBlocks: 25, Timeout: 5 * time.Second,
	}
	jobs, closePools, err := newJobs(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closePools)
	var found Job
	for _, job := range jobs {
		if job.Name() == "chainScan" {
			found = job
		}
	}
	if found == nil {
		t.Fatal("chainScan job is not registered")
	}
	scheduled, ok := found.(intervalJob)
	if !ok || scheduled.Interval() != 15*time.Second {
		t.Fatalf("chainScan interval = %v, want 15s", scheduled)
	}

	// Without a node URL the job stays disabled, exactly like the HTTP jobs.
	cfg.Chain = ChainConfig{}
	jobs, closePools2, err := newJobs(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closePools2)
	for _, job := range jobs {
		if job.Name() == "chainScan" {
			t.Fatal("chainScan must stay disabled without a node URL")
		}
	}
}

func readScanHeartbeat(t *testing.T, env *schedulerChainEnv, tenantID string) (detail string, ageSeconds float64, found bool) {
	t.Helper()
	err := env.pool.QueryRow(env.ctx, `
		SELECT COALESCE(detail, ''), EXTRACT(EPOCH FROM (now() - last_success_at))::float8
		FROM chain_service_heartbeats WHERE tenant_id = $1 AND service = 'scan'`, tenantID).
		Scan(&detail, &ageSeconds)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, false
	}
	if err != nil {
		t.Fatalf("read scan heartbeat: %v", err)
	}
	return detail, ageSeconds, true
}

// TestChainScanJobWritesScanHeartbeat pins the readiness producer: only a clean
// per-tenant pass refreshes the scan heartbeat, and the detail carries the
// scanned/recorded counters for operators.
func TestChainScanJobWritesScanHeartbeat(t *testing.T) {
	env := newSchedulerChainEnv(t)
	body := strings.Repeat("91", 20)
	env.bindCollectionAddress(t, "t1", "usdt_trc20", body, "hb-scan-key")
	env.seedCursor(t, "t1", 100)
	env.seedCursor(t, "t2", 100)
	source := &fakeChainNode{
		head:     101,
		blocks:   map[int64]deposit.ChainBlock{101: chainTestBlock(101, chainTestTransfer("tx-hb", body, 1000000))},
		receipts: map[string]bool{"tx-hb": true},
	}
	job := chainTestJob(env, source, []string{"t1", "t2"}, 10)

	source.errOn = map[int64]bool{101: true}
	if err := job.Run(env.ctx); err == nil {
		t.Fatal("node failure must fail the pass")
	}
	if _, _, found := readScanHeartbeat(t, env, "t1"); found {
		t.Fatal("a failing scan round must not write the scan heartbeat")
	}
	if _, _, found := readScanHeartbeat(t, env, "t2"); found {
		t.Fatal("a failing tenant round must not write that tenant's heartbeat")
	}

	source.errOn = nil
	if err := job.Run(env.ctx); err != nil {
		t.Fatalf("clean run: %v", err)
	}
	detail, age, found := readScanHeartbeat(t, env, "t1")
	if !found || age > 60 {
		t.Fatalf("heartbeat found=%v age=%.0fs, want a fresh row", found, age)
	}
	if !strings.Contains(detail, "scanned=") || !strings.Contains(detail, "recorded=") {
		t.Fatalf("detail = %q, want scanned/recorded counters", detail)
	}
	// The idle next pass (cursor already at head) still proves the scanner runs.
	if err := job.Run(env.ctx); err != nil {
		t.Fatalf("idle run: %v", err)
	}
	var rows int
	if err := env.pool.QueryRow(env.ctx, `SELECT count(*) FROM chain_service_heartbeats WHERE service='scan'`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("scan heartbeat rows = %d err = %v; want one fresh row per scanned tenant", rows, err)
	}
}
