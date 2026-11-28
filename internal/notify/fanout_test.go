package notify_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"bcgame/internal/notify"
	"github.com/jackc/pgx/v5/pgxpool"
)

type fanoutFixture struct {
	fanout     *notify.Fanout
	deposit    *pgxpool.Pool
	withdraw   *pgxpool.Pool
	game       *pgxpool.Pool
	notifyPool *pgxpool.Pool
}

func setupFanout(t *testing.T) *fanoutFixture {
	t.Helper()
	notifyPool := setupNotify(t)
	lockSharedDomainSchemas(t, notifyPool)
	pools := make(map[string]*pgxpool.Pool)
	for _, schema := range []string{"deposit", "withdraw", "game"} {
		pool, err := pgxpool.New(context.Background(), notifyDSN+"&search_path="+schema)
		if err != nil {
			t.Fatalf("connect %s postgres: %v", schema, err)
		}
		t.Cleanup(pool.Close)
		if _, err := pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
			t.Fatalf("reset %s schema: %v", schema, err)
		}
		migrations := []string{"001_init.sql"}
		if schema == "deposit" {
			migrations = []string{"001_init.sql", "002_diffs.sql"}
		}
		if schema == "withdraw" {
			migrations = []string{"001_init.sql", "002_payout.sql"}
		}
		if schema == "game" {
			migrations = []string{"001_init.sql", "002_settlements.sql", "003_tables.sql"}
		}
		for _, filename := range migrations {
			sql, err := os.ReadFile("../../db/" + schema + "/migrations/" + filename)
			if err != nil {
				t.Fatalf("read %s migration %s: %v", schema, filename, err)
			}
			if _, err := pool.Exec(context.Background(), string(sql)); err != nil {
				t.Fatalf("apply %s migration %s: %v", schema, filename, err)
			}
		}
		pools[schema] = pool
	}
	return &fanoutFixture{
		fanout: notify.NewFanout(notify.FanoutPools{
			Deposit: pools["deposit"], Withdraw: pools["withdraw"], Game: pools["game"], Notify: notifyPool,
		}, time.Now),
		deposit: pools["deposit"], withdraw: pools["withdraw"], game: pools["game"], notifyPool: notifyPool,
	}
}

// Recon and notify integration tests own the same domain schemas. Go runs
// packages concurrently, so their DDL must be serialized just like deposit's.
func lockSharedDomainSchemas(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(1410065407)); err != nil {
		tx.Rollback(ctx)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Errorf("release shared domain schema lock: %v", err)
		}
	})
}

func seedDeposit(t *testing.T, f *fanoutFixture, id, tenant string, amount int64, at time.Time) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.deposit.Exec(ctx, `INSERT INTO payment_channels
		(id, tenant_id, code, type, currency, min_minor, max_minor) VALUES ($1,$2,'card','bank','CNY',1,1000000)
		ON CONFLICT DO NOTHING`, "channel-"+tenant, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := f.deposit.Exec(ctx, `INSERT INTO deposit_orders
		(id, tenant_id, user_id, channel_id, amount_minor, currency, status, idempotency_key, expires_at, credited_at, created_at)
		VALUES ($1,$2,$3,$4,$5,'CNY',4,$6,$7,$7,$7)`,
		id, tenant, "user-"+tenant, "channel-"+tenant, amount, "idem-"+id, at); err != nil {
		t.Fatal(err)
	}
}

func seedWithdraw(t *testing.T, f *fanoutFixture, id, tenant string, amount int64, status int16, at time.Time) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.withdraw.Exec(ctx, `INSERT INTO payee_accounts
		(id, tenant_id, user_id, name_hash, account_no_hash, verified) VALUES ($1,$2,$3,'','',true)
		ON CONFLICT DO NOTHING`, "payee-"+tenant, tenant, "user-"+tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := f.withdraw.Exec(ctx, `INSERT INTO withdrawal_orders
		(id, tenant_id, user_id, payee_id, amount_minor, currency, status, idempotency_key, paid_at, created_at)
		VALUES ($1,$2,$3,$4,$5,'CNY',$6,$7,$8,$8)`,
		id, tenant, "user-"+tenant, "payee-"+tenant, amount, status, "idem-"+id, at); err != nil {
		t.Fatal(err)
	}
}

func seedBet(t *testing.T, f *fanoutFixture, id, tenant string, amount int64, at time.Time) {
	t.Helper()
	if _, err := f.game.Exec(context.Background(), `INSERT INTO bets
		(id, tenant_id, user_id, round_id, game_id, table_id, currency, total_stake_minor, odds_snapshot, status, settled_at, placed_at)
		VALUES ($1,$2,$3,'round-1','dice','table-1','CNY',$4,'{}',4,$5,$5)`,
		id, tenant, "user-"+tenant, amount, at); err != nil {
		t.Fatal(err)
	}
}

func assertMessage(t *testing.T, pool *pgxpool.Pool, tenant, eventID, topic, subject string) {
	t.Helper()
	var gotTenant, gotEventID, gotTopic, gotSubject, gotBody, gotUserID string
	var payload []byte
	if err := pool.QueryRow(context.Background(), `SELECT tenant_id, event_id, topic, subject, body, user_id, payload
		FROM inapp_messages WHERE tenant_id=$1 AND event_id=$2`, tenant, eventID).
		Scan(&gotTenant, &gotEventID, &gotTopic, &gotSubject, &gotBody, &gotUserID, &payload); err != nil {
		t.Fatal(err)
	}
	if gotTopic != topic || gotSubject != subject || gotBody != subject {
		t.Fatalf("message topic=%q subject=%q body=%q", gotTopic, gotSubject, gotBody)
	}
	if gotUserID != "user-"+tenant {
		t.Fatalf("recipient=%q", gotUserID)
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var got map[string]any
	if err := decoder.Decode(&got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"order_id", "amount_minor", "currency", "status"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("payload missing %s: %s", key, payload)
		}
	}
	if len(got) != 4 || got["order_id"] == nil || got["currency"] != "CNY" || got["status"] == nil {
		t.Fatalf("unexpected payload: %s", payload)
	}
}

func TestFanoutIdempotentAndAppendsNewTerminalEvents(t *testing.T) {
	f := setupFanout(t)
	since := time.Now().UTC().Add(-time.Hour)
	seedDeposit(t, f, "d1", "t1", 100, time.Now().UTC())
	seedWithdraw(t, f, "w7", "t1", 200, 7, time.Now().UTC())
	seedBet(t, f, "b1", "t1", 300, time.Now().UTC())
	first, err := f.fanout.Run(context.Background(), since)
	if err != nil || first != 3 {
		t.Fatalf("first=%d err=%v", first, err)
	}
	second, err := f.fanout.Run(context.Background(), since)
	if err != nil || second != 0 {
		t.Fatalf("second=%d err=%v", second, err)
	}
	seedDeposit(t, f, "d2", "t2", 400, time.Now().UTC())
	added, err := f.fanout.Run(context.Background(), since)
	if err != nil || added != 1 {
		t.Fatalf("added=%d err=%v", added, err)
	}
	assertMessage(t, f.notifyPool, "t2", "deposit:d2:credited", "deposit", "Deposit credited")
	assertMessage(t, f.notifyPool, "t1", "withdraw:w7:7", "withdraw", "Withdrawal refunded")
	assertMessage(t, f.notifyPool, "t1", "bet:b1:settled", "bet", "Bet settled")
}

func TestFanoutTerminalStatesEventIDsAndExactPayload(t *testing.T) {
	f := setupFanout(t)
	since := time.Now().UTC().Add(-time.Hour)
	at := time.Now().UTC()
	seedDeposit(t, f, "d1", "t1", 9007199254740993, at)
	seedWithdraw(t, f, "w5", "t1", 500, 5, at)
	seedWithdraw(t, f, "w7", "t1", 700, 7, at)
	seedBet(t, f, "b1", "t1", 800, at)
	if _, err := f.deposit.Exec(context.Background(), `UPDATE deposit_orders SET status=3 WHERE id='d1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.withdraw.Exec(context.Background(), `UPDATE withdrawal_orders SET status=6 WHERE id IN ('w5','w7')`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.game.Exec(context.Background(), `UPDATE bets SET status=5 WHERE id='b1'`); err != nil {
		t.Fatal(err)
	}
	added, err := f.fanout.Run(context.Background(), since)
	if err != nil || added != 0 {
		t.Fatalf("nonterminal events added=%d err=%v", added, err)
	}
	if _, err := f.deposit.Exec(context.Background(), `UPDATE deposit_orders SET status=4 WHERE id='d1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.withdraw.Exec(context.Background(), `UPDATE withdrawal_orders SET status=CASE id WHEN 'w5' THEN 5 ELSE 7 END WHERE id IN ('w5','w7')`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.game.Exec(context.Background(), `UPDATE bets SET status=4 WHERE id='b1'`); err != nil {
		t.Fatal(err)
	}
	added, err = f.fanout.Run(context.Background(), since)
	if err != nil || added != 4 {
		t.Fatalf("terminal events added=%d err=%v", added, err)
	}
	assertMessage(t, f.notifyPool, "t1", "deposit:d1:credited", "deposit", "Deposit credited")
	assertMessage(t, f.notifyPool, "t1", "withdraw:w5:5", "withdraw", "Withdrawal paid")
	assertMessage(t, f.notifyPool, "t1", "withdraw:w7:7", "withdraw", "Withdrawal refunded")
	assertMessage(t, f.notifyPool, "t1", "bet:b1:settled", "bet", "Bet settled")
	var payload []byte
	if err := f.notifyPool.QueryRow(context.Background(), `SELECT payload FROM inapp_messages WHERE tenant_id='t1' AND event_id='deposit:d1:credited'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	want := `{"amount_minor":9007199254740993,"currency":"CNY","order_id":"d1","status":4}`
	var gotValue, wantValue any
	gotDecoder := json.NewDecoder(bytes.NewReader(payload))
	gotDecoder.UseNumber()
	wantDecoder := json.NewDecoder(bytes.NewBufferString(want))
	wantDecoder.UseNumber()
	if err := gotDecoder.Decode(&gotValue); err != nil {
		t.Fatal(err)
	}
	if err := wantDecoder.Decode(&wantValue); err != nil {
		t.Fatal(err)
	}
	gotJSON, _ := json.Marshal(gotValue)
	wantJSON, _ := json.Marshal(wantValue)
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Fatalf("payload=%s want=%s", gotJSON, wantJSON)
	}
}

func TestFanoutSinceUsesTerminalTimeAndCreatedFallback(t *testing.T) {
	f := setupFanout(t)
	at := time.Now().UTC().Truncate(time.Second)
	seedDeposit(t, f, "old", "t1", 100, at.Add(-2*time.Hour))
	seedWithdraw(t, f, "fallback", "t1", 100, 5, at.Add(-2*time.Hour))
	seedBet(t, f, "b1", "t1", 100, at.Add(-2*time.Hour))
	if _, err := f.deposit.Exec(context.Background(), `UPDATE deposit_orders SET credited_at=NULL, created_at=$2 WHERE id=$1`, "old", at.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.withdraw.Exec(context.Background(), `UPDATE withdrawal_orders SET paid_at=NULL, created_at=$1 WHERE id='fallback'`, at); err != nil {
		t.Fatal(err)
	}
	if _, err := f.game.Exec(context.Background(), `UPDATE bets SET settled_at=NULL, placed_at=$1 WHERE id='b1'`, at.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	added, err := f.fanout.Run(context.Background(), at.Add(-30*time.Minute))
	if err != nil || added != 1 {
		t.Fatalf("added=%d err=%v", added, err)
	}
	assertMessage(t, f.notifyPool, "t1", "withdraw:fallback:5", "withdraw", "Withdrawal paid")
}

func TestFanoutIncludesOldRefundedWithdrawalsExactlyOnce(t *testing.T) {
	f := setupFanout(t)
	now := time.Now().UTC().Truncate(time.Second)
	seedWithdraw(t, f, "old-refund", "t1", 9007199254740993, 7, now)
	if _, err := f.withdraw.Exec(context.Background(), `
		UPDATE withdrawal_orders SET paid_at=NULL, created_at=$1 WHERE id='old-refund'`, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	for run := 1; run <= 2; run++ {
		added, err := f.fanout.Run(context.Background(), now.Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		wantAdded := 1
		if run > 1 {
			wantAdded = 0
		}
		if added != wantAdded {
			t.Fatalf("run %d added=%d, want %d", run, added, wantAdded)
		}
	}
	assertMessage(t, f.notifyPool, "t1", "withdraw:old-refund:7", "withdraw", "Withdrawal refunded")
	var count int
	if err := f.notifyPool.QueryRow(context.Background(), `
		SELECT count(*) FROM inapp_messages WHERE tenant_id='t1' AND event_id='withdraw:old-refund:7'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("refund message count=%d, want 1", count)
	}
}

func TestFanoutConcurrentRunsDoNotDuplicate(t *testing.T) {
	f := setupFanout(t)
	since := time.Now().UTC().Add(-time.Hour)
	seedDeposit(t, f, "d1", "t1", 100, time.Now().UTC())
	seedWithdraw(t, f, "w5", "t1", 100, 5, time.Now().UTC())
	seedBet(t, f, "b1", "t1", 100, time.Now().UTC())
	var wg sync.WaitGroup
	results := make(chan struct {
		n   int
		err error
	}, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := f.fanout.Run(context.Background(), since)
			results <- struct {
				n   int
				err error
			}{n, err}
		}()
	}
	wg.Wait()
	close(results)
	total := 0
	for result := range results {
		if result.err != nil {
			t.Fatal(result.err)
		}
		total += result.n
	}
	if total != 3 {
		t.Fatalf("concurrent total=%d", total)
	}
	var count int
	if err := f.notifyPool.QueryRow(context.Background(), `SELECT count(*) FROM inapp_messages`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("count=%d err=%v", count, err)
	}
}

func TestFanoutCrossTenantDelivery(t *testing.T) {
	f := setupFanout(t)
	since := time.Now().UTC().Add(-time.Hour)
	seedDeposit(t, f, "d1", "t1", 100, time.Now().UTC())
	seedDeposit(t, f, "d2", "t2", 200, time.Now().UTC())
	added, err := f.fanout.Run(context.Background(), since)
	if err != nil || added != 2 {
		t.Fatalf("added=%d err=%v", added, err)
	}
	assertMessage(t, f.notifyPool, "t1", "deposit:d1:credited", "deposit", "Deposit credited")
	assertMessage(t, f.notifyPool, "t2", "deposit:d2:credited", "deposit", "Deposit credited")
	for _, tenant := range []string{"t1", "t2"} {
		var count int
		if err := f.notifyPool.QueryRow(context.Background(), `SELECT count(*) FROM inapp_messages WHERE tenant_id=$1`, tenant).Scan(&count); err != nil || count != 1 {
			t.Fatalf("tenant=%s count=%d err=%v", tenant, count, err)
		}
	}
}
