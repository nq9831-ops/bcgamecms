package deposit

import (
	"context"
	"strings"
	"testing"
	"time"
)

// seedFreshCursor installs the trc20 scan cursor row that ChainReady requires:
// the row exists and its last_block_hash is non-empty.
func seedFreshCursor(t *testing.T, s *Store, tenantID string) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `
		INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash)
		VALUES ($1, $2, 100, '0xdeadbeef')
		ON CONFLICT (tenant_id, chain) DO UPDATE SET last_block_hash = EXCLUDED.last_block_hash`,
		tenantID, ChainTRC20); err != nil {
		t.Fatalf("seed cursor: %v", err)
	}
}

func heartbeatAge(t *testing.T, s *Store, tenantID, service string) (age time.Duration, found bool) {
	t.Helper()
	var last time.Time
	err := s.pool.QueryRow(context.Background(),
		`SELECT last_success_at FROM chain_service_heartbeats WHERE tenant_id=$1 AND service=$2`,
		tenantID, service).Scan(&last)
	if err != nil {
		return 0, false
	}
	return time.Since(last), true
}

func TestRecordChainHeartbeatUpsertsPerService(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	old := time.Now().UTC().Add(-time.Hour)
	if err := s.RecordChainHeartbeat(ctx, "t1", HeartbeatScan, old, "scanned=1 recorded=1"); err != nil {
		t.Fatalf("first heartbeat: %v", err)
	}
	age, found := heartbeatAge(t, s, "t1", HeartbeatScan)
	if !found || age < 59*time.Minute {
		t.Fatalf("scan heartbeat age = %v found=%v, want the supplied timestamp", age, found)
	}
	if err := s.RecordChainHeartbeat(ctx, "t1", HeartbeatScan, time.Now().UTC(), "scanned=2 recorded=0"); err != nil {
		t.Fatalf("upsert heartbeat: %v", err)
	}
	if age, found = heartbeatAge(t, s, "t1", HeartbeatScan); !found || age > time.Minute {
		t.Fatalf("after upsert age = %v found=%v, want a fresh single row", age, found)
	}
	var count, services int
	if err := s.pool.QueryRow(ctx, `SELECT count(*), count(DISTINCT service) FROM chain_service_heartbeats WHERE tenant_id='t1'`).
		Scan(&count, &services); err != nil || count != 1 || services != 1 {
		t.Fatalf("rows = %d services = %d err = %v; want 1/1", count, services, err)
	}
	// The sweep service is an independent row for the same tenant.
	if err := s.RecordChainHeartbeat(ctx, "t1", HeartbeatSweep, time.Now().UTC(), "scanned=0"); err != nil {
		t.Fatalf("sweep heartbeat: %v", err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM chain_service_heartbeats WHERE tenant_id='t1'`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("rows = %d err = %v; want 2", count, err)
	}
}

func TestRecordChainHeartbeatRejectsInvalidArguments(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	if err := s.RecordChainHeartbeat(ctx, "t1", "reorg", time.Now(), ""); err == nil {
		t.Fatal("unknown service must be rejected")
	}
	if err := s.RecordChainHeartbeat(ctx, "", HeartbeatScan, time.Now(), ""); err == nil {
		t.Fatal("empty tenant must be rejected")
	}
	if err := s.RecordChainHeartbeat(ctx, "t1", HeartbeatScan, time.Time{}, ""); err == nil {
		t.Fatal("zero timestamp must be rejected")
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM chain_service_heartbeats`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rows = %d err = %v; want 0", count, err)
	}
}

func TestChainReadyRequiresCursorAndTwoFreshHeartbeats(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	now := time.Now().UTC()

	ready, reason, err := s.ChainReady(ctx, "t1", 10*time.Minute, 10*time.Minute)
	if err != nil {
		t.Fatalf("ChainReady: %v", err)
	}
	if ready || !strings.Contains(reason, "cursor") {
		t.Fatalf("ready=%v reason=%q, want not ready for a missing cursor", ready, reason)
	}

	// A cursor row without a verified hash does not prove checkpoint binding.
	if _, err := s.pool.Exec(ctx, `INSERT INTO chain_scan_cursors (tenant_id, chain, last_block) VALUES ('t2', $1, 100)`, ChainTRC20); err != nil {
		t.Fatal(err)
	}
	if ready, reason, err = s.ChainReady(ctx, "t2", 10*time.Minute, 10*time.Minute); err != nil || ready || !strings.Contains(reason, "cursor") {
		t.Fatalf("blank-hash cursor: ready=%v reason=%q err=%v", ready, reason, err)
	}

	seedFreshCursor(t, s, "t1")
	if ready, reason, err = s.ChainReady(ctx, "t1", 10*time.Minute, 10*time.Minute); err != nil || ready || !strings.Contains(reason, HeartbeatScan) {
		t.Fatalf("no heartbeats: ready=%v reason=%q err=%v, want the scan heartbeat reported", ready, reason, err)
	}

	if err := s.RecordChainHeartbeat(ctx, "t1", HeartbeatScan, now, "scanned=1 recorded=1"); err != nil {
		t.Fatal(err)
	}
	if ready, reason, err = s.ChainReady(ctx, "t1", 10*time.Minute, 10*time.Minute); err != nil || ready || !strings.Contains(reason, HeartbeatSweep) {
		t.Fatalf("scan only: ready=%v reason=%q err=%v, want the sweep heartbeat reported", ready, reason, err)
	}

	if err := s.RecordChainHeartbeat(ctx, "t1", HeartbeatSweep, now, "scanned=0"); err != nil {
		t.Fatal(err)
	}
	if ready, reason, err = s.ChainReady(ctx, "t1", 10*time.Minute, 10*time.Minute); err != nil || !ready {
		t.Fatalf("both fresh: ready=%v reason=%q err=%v, want ready", ready, reason, err)
	}

	// The scan heartbeat aging past its own threshold fails readiness.
	if err := s.RecordChainHeartbeat(ctx, "t1", HeartbeatScan, now.Add(-15*time.Minute), "stale"); err != nil {
		t.Fatal(err)
	}
	if ready, reason, err = s.ChainReady(ctx, "t1", 10*time.Minute, 10*time.Minute); err != nil || ready || !strings.Contains(reason, HeartbeatScan) {
		t.Fatalf("stale scan: ready=%v reason=%q err=%v", ready, reason, err)
	}
	if ready, reason, err = s.ChainReady(ctx, "t1", 30*time.Minute, 10*time.Minute); err != nil || !ready {
		t.Fatalf("wide scan window: ready=%v reason=%q err=%v, want ready", ready, reason, err)
	}

	// The sweep heartbeat aging past its threshold fails readiness too.
	if err := s.RecordChainHeartbeat(ctx, "t1", HeartbeatSweep, now.Add(-20*time.Minute), "stale"); err != nil {
		t.Fatal(err)
	}
	if ready, reason, err = s.ChainReady(ctx, "t1", 30*time.Minute, 10*time.Minute); err != nil || ready || !strings.Contains(reason, HeartbeatSweep) {
		t.Fatalf("stale sweep: ready=%v reason=%q err=%v", ready, reason, err)
	}
}

// P1 心跳时钟：写入方机器时钟超前时，last_success_at 必须以数据库时钟钳制，
// detail 保留调用方原值；钳制后的行按库时钟计算 age，正常通过就绪门禁。
func TestRecordChainHeartbeatClampsFutureTimestampToDatabaseClock(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	future := time.Now().UTC().Add(2 * time.Hour)
	if err := s.RecordChainHeartbeat(ctx, "t1", HeartbeatScan, future, "clock=writer-ahead"); err != nil {
		t.Fatalf("future heartbeat: %v", err)
	}
	var stored, dbNow time.Time
	var detail string
	if err := s.pool.QueryRow(ctx, `
		SELECT last_success_at, now(), detail FROM chain_service_heartbeats
		WHERE tenant_id='t1' AND service=$1`, HeartbeatScan).Scan(&stored, &dbNow, &detail); err != nil {
		t.Fatal(err)
	}
	if stored.After(dbNow) {
		t.Fatalf("stored last_success_at %v is ahead of the database clock %v; must be clamped", stored, dbNow)
	}
	if detail != "clock=writer-ahead" {
		t.Fatalf("detail = %q, want the caller's original value", detail)
	}
	// The clamped row ages on the database clock: a freshly clamped write is ready.
	if err := s.RecordChainHeartbeat(ctx, "t1", HeartbeatSweep, time.Now().UTC(), "ok"); err != nil {
		t.Fatal(err)
	}
	seedFreshCursor(t, s, "t1")
	if ready, reason, err := s.ChainReady(ctx, "t1", 10*time.Minute, 10*time.Minute); err != nil || !ready {
		t.Fatalf("after clamp: ready=%v reason=%q err=%v, want ready on the database clock", ready, reason, err)
	}
	// Upsert with another future timestamp clamps again and keeps one row.
	if err := s.RecordChainHeartbeat(ctx, "t1", HeartbeatScan, time.Now().UTC().Add(time.Hour), "again"); err != nil {
		t.Fatal(err)
	}
	var ahead bool
	if err := s.pool.QueryRow(ctx, `
		SELECT last_success_at > now() FROM chain_service_heartbeats
		WHERE tenant_id='t1' AND service=$1`, HeartbeatScan).Scan(&ahead); err != nil {
		t.Fatal(err)
	}
	if ahead {
		t.Fatal("upsert with a future timestamp must also clamp to the database clock")
	}
}

// P1 防御历史行：钳制上线前写入的未来时间戳行（直接 SQL 造数）必须判 not ready，
// reason 注明 clock skew，而不是把负 age 当成永远新鲜。
func TestChainReadyRejectsFutureHeartbeatRows(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	seedFreshCursor(t, s, "t1")
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO chain_service_heartbeats (tenant_id, service, last_success_at)
		VALUES ('t1', $1, now() + interval '2 hours'), ('t1', $2, now())`,
		HeartbeatScan, HeartbeatSweep); err != nil {
		t.Fatal(err)
	}
	ready, reason, err := s.ChainReady(ctx, "t1", time.Hour, time.Hour)
	if err != nil {
		t.Fatalf("ChainReady: %v", err)
	}
	if ready || !strings.Contains(reason, "clock skew") {
		t.Fatalf("future scan row: ready=%v reason=%q, want not ready with a clock skew reason", ready, reason)
	}
	// The same defense covers the sweep gate.
	if _, err := s.pool.Exec(ctx, `
		DELETE FROM chain_service_heartbeats WHERE service = $1`, HeartbeatScan); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordChainHeartbeat(ctx, "t1", HeartbeatScan, time.Now().UTC(), "fresh"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE chain_service_heartbeats SET last_success_at = now() + interval '2 hours'
		WHERE tenant_id='t1' AND service=$1`, HeartbeatSweep); err != nil {
		t.Fatal(err)
	}
	if ready, reason, err = s.ChainReady(ctx, "t1", time.Hour, time.Hour); err != nil || ready || !strings.Contains(reason, "clock skew") {
		t.Fatalf("future sweep row: ready=%v reason=%q err=%v, want not ready with a clock skew reason", ready, reason, err)
	}
}

func TestChainReadyIsTenantScopedAndValidatesArguments(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	seedFreshCursor(t, s, "t1")
	now := time.Now().UTC()
	for _, service := range []string{HeartbeatScan, HeartbeatSweep} {
		if err := s.RecordChainHeartbeat(ctx, "t1", service, now, ""); err != nil {
			t.Fatal(err)
		}
	}
	if ready, _, err := s.ChainReady(ctx, "t2", 10*time.Minute, 10*time.Minute); err != nil || ready {
		t.Fatalf("other tenant: ready=%v err=%v, want not ready", ready, err)
	}
	if _, _, err := s.ChainReady(ctx, "", time.Minute, time.Minute); err == nil {
		t.Fatal("empty tenant must be an error")
	}
	if _, _, err := s.ChainReady(ctx, "t1", 0, time.Minute); err == nil {
		t.Fatal("non-positive scan window must be an error")
	}
	if _, _, err := s.ChainReady(ctx, "t1", time.Minute, -time.Second); err == nil {
		t.Fatal("non-positive sweep window must be an error")
	}
}

func TestChainReadyFailsClosedOnDatabaseErrors(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	seedFreshCursor(t, s, "t1")
	if _, err := s.pool.Exec(ctx, "DROP TABLE chain_service_heartbeats"); err != nil {
		t.Fatal(err)
	}
	ready, reason, err := s.ChainReady(ctx, "t1", 10*time.Minute, 10*time.Minute)
	if err == nil {
		t.Fatalf("ready=%v reason=%q, want a fail-closed error", ready, reason)
	}
	if ready {
		t.Fatal("ready must be false when the database fails")
	}
	if err := s.RecordChainHeartbeat(ctx, "t1", HeartbeatScan, time.Now(), "x"); err == nil {
		t.Fatal("heartbeat write against a missing table must error")
	}
}

func TestSweepWritesChainHeartbeatForHealthyChainTenants(t *testing.T) {
	s, lg := setupChainCredit(t)
	ctx := context.Background()
	adapters := map[string]Adapter{"usdt_trc20": NewTRC20Adapter(s.pool, ChainTRC20)}

	// A quiet round (no chain candidates) still proves the settlement loop runs.
	stats, err := s.SweepOpenDeposits(ctx, lg, adapters, 10)
	if err != nil || stats.Errors != 0 {
		t.Fatalf("quiet sweep = %+v, %v; want no errors", stats, err)
	}
	if _, found := heartbeatAge(t, s, "t1", HeartbeatSweep); !found {
		t.Fatal("healthy chain round must write the sweep heartbeat")
	}

	// A failing chain order suppresses the heartbeat for that tenant.
	if _, err := s.pool.Exec(ctx, `DELETE FROM chain_service_heartbeats`); err != nil {
		t.Fatal(err)
	}
	seedConfirmedTransfer(t, s, 1000000, "hb-fail")
	if _, err := s.pool.Exec(ctx, `ALTER TABLE deposit_orders ADD CONSTRAINT hb_fail_check CHECK (status <> 4)`); err != nil {
		t.Fatal(err)
	}
	if stats, err = s.SweepOpenDeposits(ctx, lg, adapters, 10); err == nil || stats.Errors == 0 {
		t.Fatalf("failing sweep = %+v, %v; want a surfaced error", stats, err)
	}
	if _, found := heartbeatAge(t, s, "t1", HeartbeatSweep); found {
		t.Fatal("a round with tenant errors must not refresh the sweep heartbeat")
	}
	if _, err := s.pool.Exec(ctx, `ALTER TABLE deposit_orders DROP CONSTRAINT hb_fail_check`); err != nil {
		t.Fatal(err)
	}
	if stats, err = s.SweepOpenDeposits(ctx, lg, adapters, 10); err != nil {
		t.Fatalf("recovered sweep: %v (stats %+v)", err, stats)
	}
	if _, found := heartbeatAge(t, s, "t1", HeartbeatSweep); !found {
		t.Fatal("recovered round must write the sweep heartbeat")
	}
}

func TestSweepNonChainOnlyWritesNoHeartbeat(t *testing.T) {
	s, lg := setupChainCredit(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('stub_ch', 't1', 'stub_ch', 'bank', 'CNY', 1, 1000000)`); err != nil {
		t.Fatal(err)
	}
	orderID, err := s.CreateDepositOrder(ctx, "t1", "u1", "stub_ch", "CNY", 1000, "hb-stub-1")
	if err != nil {
		t.Fatal(err)
	}
	adapters := map[string]Adapter{
		"stub_ch": &stubAdapter{results: map[string]QueryResult{
			orderID: {State: ChannelOrderPaid, ChannelOrderID: "stub-1", PaidMinor: 1000},
		}},
	}
	stats, err := s.SweepOpenDeposits(ctx, lg, adapters, 10)
	if err != nil || stats.Paid != 1 || stats.Errors != 0 {
		t.Fatalf("stub sweep = %+v, %v; want paid=1 errors=0", stats, err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM chain_service_heartbeats`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("heartbeat rows = %d err = %v; non-chain sweeps must stay untouched", count, err)
	}
}

func TestSweepHeartbeatWriteFailureCountsAsErrorWithoutBlockingCredit(t *testing.T) {
	s, lg := setupChainCredit(t)
	ctx := context.Background()
	orderID, _ := seedConfirmedTransfer(t, s, 1000000, "hb-broken")
	if _, err := s.pool.Exec(ctx, `DROP TABLE chain_service_heartbeats`); err != nil {
		t.Fatal(err)
	}
	adapters := map[string]Adapter{"usdt_trc20": NewTRC20Adapter(s.pool, ChainTRC20)}
	stats, err := s.SweepOpenDeposits(ctx, lg, adapters, 10)
	if err != nil {
		t.Fatalf("heartbeat outage must not change the last per-order error: %v (stats %+v)", err, stats)
	}
	if stats.Paid != 1 || stats.Errors != 1 {
		t.Fatalf("stats = %+v, want paid=1 errors=1 (the failed heartbeat is counted)", stats)
	}
	var status int16
	var credited int64
	if err := s.pool.QueryRow(ctx, `SELECT status, credited_minor FROM deposit_orders WHERE id=$1`, orderID).
		Scan(&status, &credited); err != nil || status != 4 || credited != 1000000 {
		t.Fatalf("order = %d/%d err=%v; credit must not depend on the heartbeat", status, credited, err)
	}
}
