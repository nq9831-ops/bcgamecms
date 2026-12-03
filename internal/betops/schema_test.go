package betops

import (
	"context"
	"encoding/json"
	"testing"
)

func TestAdjustSeqIsAtomicUnderConcurrency(t *testing.T) {
	pool, _ := newTestEnv(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO bets
		(id,tenant_id,user_id,round_id,game_id,table_id,currency,total_stake_minor,odds_snapshot,status,source)
		VALUES ('b1','t1','u1','r1','dice.sicbo','tb1','CNY',100,'{}',4,1)`); err != nil {
		t.Fatal(err)
	}
	const workers = 8
	results := make(chan int, workers)
	for i := 0; i < workers; i++ {
		go func() {
			var seq int
			err := pool.QueryRow(ctx, `UPDATE bets SET adjust_seq = adjust_seq + 1 WHERE id='b1' RETURNING adjust_seq`).Scan(&seq)
			if err != nil {
				results <- -1
				return
			}
			results <- seq
		}()
	}
	seen := map[int]bool{}
	for i := 0; i < workers; i++ {
		seq := <-results
		if seq < 1 || seen[seq] {
			t.Fatalf("duplicate or invalid adjust_seq=%d", seq)
		}
		seen[seq] = true
	}
	if len(seen) != workers {
		t.Fatalf("distinct seqs=%d want %d", len(seen), workers)
	}
}

func TestAdjustmentUniquePerBetAndSeq(t *testing.T) {
	pool, _ := newTestEnv(t)
	ctx := context.Background()
	insert := `INSERT INTO bet_adjustments (id,tenant_id,bet_id,adjust_seq,type,reason_code,status,requested_by)
		VALUES ($1,'t1','b1',1,'recalc','BOB_ODDS_WRONG',1,'ops1')`
	if _, err := pool.Exec(ctx, insert, "a1"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert, "a2"); err == nil {
		t.Fatal("expected UNIQUE(bet_id, adjust_seq) to reject duplicate")
	}
}

func TestBetsHasBackendColumns(t *testing.T) {
	pool, _ := newTestEnv(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE bets SET rule_version='v2', device_id='d1', client_ip='203.0.113.7', last_adjust_id='a1'`); err != nil {
		t.Fatalf("backend columns missing: %v", err)
	}
}

// TestExceptionPayloadRoundTrip binds the frozen Exception type to its schema:
// bet_exceptions.payload is jsonb NOT NULL (db/game/migrations/017_bob_schema.sql),
// so the type must carry the column and survive a real read/write.
func TestExceptionPayloadRoundTrip(t *testing.T) {
	pool, _ := newTestEnv(t)
	ctx := context.Background()
	e := Exception{
		ID: "x1", TenantID: "t1", Type: ExceptionSettleFailed, Severity: 2,
		Status: ExceptionOpen, Payload: json.RawMessage(`{"provider":"pg","err":"timeout"}`),
	}
	if _, err := pool.Exec(ctx, `INSERT INTO bet_exceptions
		(id,tenant_id,type,severity,payload,status) VALUES ($1,$2,$3,$4,$5::jsonb,$6)`,
		e.ID, e.TenantID, e.Type, e.Severity, string(e.Payload), e.Status); err != nil {
		t.Fatalf("insert exception: %v", err)
	}
	var got Exception
	if err := pool.QueryRow(ctx, `SELECT id, tenant_id, type, severity, payload::text, status
		FROM bet_exceptions WHERE id=$1`, e.ID).
		Scan(&got.ID, &got.TenantID, &got.Type, &got.Severity, &got.Payload, &got.Status); err != nil {
		t.Fatal(err)
	}
	// jsonb normalises key order, so compare decoded values rather than bytes.
	var stored, echoed map[string]any
	if err := json.Unmarshal([]byte(`{"provider":"pg","err":"timeout"}`), &stored); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got.Payload, &echoed); err != nil {
		t.Fatalf("payload=%s is not valid jsonb: %v", got.Payload, err)
	}
	if len(echoed) != len(stored) {
		t.Fatalf("payload=%s want %d keys", got.Payload, len(stored))
	}
	for key, want := range stored {
		if echoed[key] != want {
			t.Fatalf("payload[%q]=%v want %v (payload=%s)", key, echoed[key], want, got.Payload)
		}
	}
	// payload is NOT NULL: an exception without one must be rejected
	orphan := Exception{ID: "x2", TenantID: "t1", Type: ExceptionOther, Severity: 1, Status: ExceptionOpen}
	if _, err := pool.Exec(ctx, `INSERT INTO bet_exceptions
		(id,tenant_id,type,severity,payload,status) VALUES ($1,$2,$3,$4,$5::jsonb,$6)`,
		orphan.ID, orphan.TenantID, orphan.Type, orphan.Severity, string(orphan.Payload), orphan.Status); err == nil {
		t.Fatal("empty payload must not satisfy the NOT NULL column")
	}
}
