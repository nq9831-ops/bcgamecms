package betops

import (
	"context"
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
