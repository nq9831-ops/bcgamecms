package tablegame

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"bcgame/internal/draw"
	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

type interruptedRoundRecoverer interface {
	RecoverInterruptedRounds(context.Context, *ledger.Store, int) (int, error)
}

func recoverInterruptedRounds(t *testing.T, store *Store, lg *ledger.Store, limit int) int {
	t.Helper()
	recoverer, ok := any(store).(interruptedRoundRecoverer)
	if !ok {
		t.Fatal("Store must expose idempotent interrupted-round recovery")
	}
	recovered, err := recoverer.RecoverInterruptedRounds(context.Background(), lg, limit)
	if err != nil {
		t.Fatalf("recover interrupted rounds: %v", err)
	}
	return recovered
}

func TestRecoverInterruptedRoundsAfterProcessCrashContinuesOriginalCommittedDraw(t *testing.T) {
	if os.Getenv("TABLEGAME_CRASH_HELPER") == "1" {
		runInterruptedRoundCrashHelper(t)
		return
	}
	f := setupTableGame(t)
	ctx := context.Background()
	schema := f.pool.Config().ConnConfig.RuntimeParams["search_path"]
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestRecoverInterruptedRoundsAfterProcessCrashContinuesOriginalCommittedDraw$")
	cmd.Env = append(os.Environ(),
		"TABLEGAME_CRASH_HELPER=1",
		"TABLEGAME_CRASH_SCHEMA="+schema,
		"TABLEGAME_CRASH_READY="+ready,
		"TABLEGAME_CRASH_DSN="+tableGameTestDatabaseURL(t),
	)
	var helperOutput bytes.Buffer
	cmd.Stdout = &helperOutput
	cmd.Stderr = &helperOutput
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("crash helper did not reach the interrupted OpenRound window: %s", helperOutput.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill crash helper: %v", err)
	}
	_ = cmd.Wait()

	var roundStatus, drawStatus, commitment string
	if err := f.pool.QueryRow(ctx, `SELECT status FROM table_rounds WHERE id='crash-round'`).Scan(&roundStatus); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT status, commitment FROM draws WHERE id='crash-round'`).Scan(&drawStatus, &commitment); err != nil {
		t.Fatal(err)
	}
	if roundStatus != "scheduled" || drawStatus != "betting_open" {
		t.Fatalf("crash state = %s/%s, want scheduled/betting_open", roundStatus, drawStatus)
	}

	restarted := NewStore(f.pool)
	if got := recoverInterruptedRounds(t, restarted, f.lg, 100); got != 1 {
		t.Fatalf("recovered = %d, want 1", got)
	}
	round, err := restarted.GetRound(ctx, "t1", "crash-round")
	if err != nil || round.Status != StatusOpen || round.Result != nil {
		t.Fatalf("recovered round = %+v, %v, want open without a result", round, err)
	}
	var gotCommitment string
	if err := f.pool.QueryRow(ctx, `SELECT commitment FROM draws WHERE id='crash-round'`).Scan(&gotCommitment); err != nil {
		t.Fatal(err)
	}
	if gotCommitment != commitment {
		t.Fatal("recovery changed the committed draw")
	}
	if got := recoverInterruptedRounds(t, restarted, f.lg, 100); got != 0 {
		t.Fatalf("recovery replay = %d, want 0", got)
	}

	walletID := f.wallet(t, "crash-player", 10000)
	f.bet(t, "crash-round", "crash-player", "player", "crash-bet", 1000)
	if _, err := restarted.LockRound(ctx, "t1", "crash-round"); err != nil {
		t.Fatalf("lock recovered round: %v", err)
	}
	sealed, err := restarted.DrawRound(ctx, "t1", "crash-round")
	if err != nil || sealed.Result == nil {
		t.Fatalf("draw recovered round = %+v, %v", sealed, err)
	}
	f.balance(t, walletID, 9000, 1000)
}

func runInterruptedRoundCrashHelper(t *testing.T) {
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(os.Getenv("TABLEGAME_CRASH_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = os.Getenv("TABLEGAME_CRASH_SCHEMA")
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `
		INSERT INTO game_catalog (tenant_id, game_id, name, category, rule_version, asset_key, sort_order)
		VALUES ('t1', 'speed-baccarat', 'Baccarat', 'table', '1.0.0', 'baccarat', 1)
		ON CONFLICT (tenant_id, game_id) DO NOTHING;
		INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status)
		VALUES ('crash-table', 't1', 'speed-baccarat', 'CNY', 100, 1000000, 1)`); err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool)
	now := time.Now().UTC()
	if _, err := store.CreateRound(ctx, RoundSpec{
		ID: "crash-round", TenantID: "t1", TableID: "crash-table", GameID: "speed-baccarat",
		RoundNo: 1, OpenedAt: now, LockAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	drawStore, err := draw.NewStore(pool, os.Getenv("TABLEGAME_CRASH_SCHEMA"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := drawStore.CreateDraw(ctx, draw.CreateDrawInput{
		ID: "crash-round", TenantID: "t1", TableID: "crash-table", GameID: "speed-baccarat",
		PeriodNo: 1, RoundNo: 1, Result: `{"cards":[{"rank":"A","suit":"S"},{"rank":"2","suit":"H"}]}`,
		BettingOpensAt: now, BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(time.Hour + time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := drawStore.Commit(ctx, "t1", "crash-round"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("TABLEGAME_CRASH_READY"), []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	select {}
}

func TestRecoverInterruptedRoundsVoidsExpiredRoundAndRefundsAcceptedBetOnce(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "expired-recovery", "table-expired-recovery", "speed-baccarat")
	walletID := f.wallet(t, "u1", 10000)
	f.bet(t, "expired-recovery", "u1", "player", "expired-bet", 1000)
	if _, err := f.pool.Exec(ctx, `
		UPDATE table_rounds SET status='scheduled', opened_at=clock_timestamp() - interval '2 hours',
		       lock_at=clock_timestamp() - interval '1 second', voided_at=clock_timestamp()
		WHERE id='expired-recovery'`); err != nil {
		t.Fatal(err)
	}

	if got := recoverInterruptedRounds(t, f.store, f.lg, 100); got != 1 {
		t.Fatalf("recovered = %d, want 1", got)
	}
	round, err := f.store.GetRound(ctx, "t1", "expired-recovery")
	if err != nil || round.Status != StatusVoided || round.VoidedAt == nil || round.Result != nil {
		t.Fatalf("expired round = %+v, %v, want voided without a result", round, err)
	}
	f.balance(t, walletID, 10000, 0)
	var drawStatus string
	if err := f.pool.QueryRow(ctx, `SELECT status FROM draws WHERE id='expired-recovery'`).Scan(&drawStatus); err != nil {
		t.Fatal(err)
	}
	if drawStatus != "voided" {
		t.Fatalf("draw status = %q, want voided", drawStatus)
	}
	var refunds int
	if err := f.ledgerPool.QueryRow(ctx, `SELECT count(*) FROM ledger_idempotency WHERE journal_no LIKE 'tablegame:refund:%'`).Scan(&refunds); err != nil {
		t.Fatal(err)
	}
	if refunds != 1 {
		t.Fatalf("refund journals = %d, want 1", refunds)
	}
	if got := recoverInterruptedRounds(t, f.store, f.lg, 100); got != 0 {
		t.Fatalf("recovery replay = %d, want 0", got)
	}
	f.balance(t, walletID, 10000, 0)
}

func TestRecoverInterruptedRoundsDoesNotOpenMismatchedDraw(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.seedTable(t, "table-mismatch-recovery", "dragon-tiger")
	now := time.Now().UTC()
	if _, err := f.store.CreateRound(ctx, RoundSpec{
		ID: "mismatch-recovery", TenantID: "t1", TableID: "table-mismatch-recovery", GameID: "dragon-tiger",
		RoundNo: 1, OpenedAt: now, LockAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO draws (id, tenant_id, game_id, table_id, period_no, round_no, status, commitment,
		                   betting_opens_at, betting_closes_at, draw_at)
		VALUES ('mismatch-recovery','t1','speed-baccarat','table-mismatch-recovery',1,1,'betting_open',
		        repeat('a',64),$1,$2,$2)`, now.Add(-time.Second), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := recoverInterruptedRounds(t, f.store, f.lg, 100); got != 1 {
		t.Fatalf("recovered = %d, want 1", got)
	}
	round, err := f.store.GetRound(ctx, "t1", "mismatch-recovery")
	if err != nil || round.Status != StatusVoided || round.Result != nil {
		t.Fatalf("mismatched round = %+v, %v, want voided", round, err)
	}
}

func TestRecoverInterruptedRoundsConcurrentStoresOpenOnlyOnce(t *testing.T) {
	f := setupTableGame(t)
	f.createOpenRound(t, "concurrent-round-recovery", "table-concurrent-round-recovery", "speed-baccarat")
	if _, err := f.pool.Exec(context.Background(), `UPDATE table_rounds SET status='scheduled' WHERE id='concurrent-round-recovery'`); err != nil {
		t.Fatal(err)
	}
	stores := []*Store{f.store, NewStore(f.pool), NewStore(f.pool), NewStore(f.pool)}
	errs := make(chan error, len(stores))
	var recovered int
	var mu sync.Mutex
	for _, store := range stores {
		go func(store *Store) {
			recoverer, ok := any(store).(interruptedRoundRecoverer)
			if !ok {
				errs <- errors.New("Store must expose idempotent interrupted-round recovery")
				return
			}
			n, err := recoverer.RecoverInterruptedRounds(context.Background(), f.lg, 100)
			if err != nil {
				errs <- err
				return
			}
			mu.Lock()
			recovered += n
			mu.Unlock()
			errs <- nil
		}(store)
	}
	for range stores {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if recovered != 1 {
		t.Fatalf("total recovered = %d, want 1", recovered)
	}
	round, err := f.store.GetRound(context.Background(), "t1", "concurrent-round-recovery")
	if err != nil || round.Status != StatusOpen || round.Result != nil {
		t.Fatalf("round = %+v, %v, want open without a result", round, err)
	}
	if _, err := f.store.DrawRound(context.Background(), "t1", round.ID); err == nil {
		t.Fatal("drawing an unlocked recovered round must fail")
	}
}
