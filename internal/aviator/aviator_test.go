package aviator

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"sync"
	"testing"
	"time"

	"bcgame/internal/draw"
	"bcgame/internal/gamecatalog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const aviatorTestDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test_game?sslmode=disable"

type testWallet struct {
	mu             sync.Mutex
	freezes        map[string]int
	settles        map[string]int
	refunds        map[string]int
	posted         map[string]bool
	freezeErr      error
	journalErr     error
	onFreeze       func(string) error
	onFreezePosted func(string) (bool, error)
	onSettle       func(string) error
	onRefund       func(string)
}

func newTestWallet() *testWallet {
	return &testWallet{freezes: map[string]int{}, settles: map[string]int{}, refunds: map[string]int{}, posted: map[string]bool{}}
}

func (w *testWallet) Freeze(_ context.Context, _, _, _ string, _ int64, reference string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.freezes[reference]++
	if w.onFreeze != nil {
		if err := w.onFreeze(reference); err != nil {
			return err
		}
	}
	if w.freezeErr != nil {
		return w.freezeErr
	}
	w.posted[reference] = true
	return nil
}

func (w *testWallet) FreezePosted(_ context.Context, reference string) (bool, error) {
	if w.onFreezePosted != nil {
		posted, err := w.onFreezePosted(reference)
		if err != nil || posted {
			return posted, err
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.journalErr != nil {
		return false, w.journalErr
	}
	return w.posted[reference], nil
}

func (w *testWallet) Settle(_ context.Context, _, _, _ string, _, _ int64, reference string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.settles[reference]++
	if w.onSettle != nil {
		return w.onSettle(reference)
	}
	return nil
}

func (w *testWallet) Refund(_ context.Context, _, _, _ string, _ int64, reference string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refunds[reference]++
	if w.onRefund != nil {
		w.onRefund(reference)
	}
	return nil
}

func (w *testWallet) RefundPosted(_ context.Context, reference string) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.refunds[reference] > 0, nil
}

func (w *testWallet) count(values map[string]int, reference string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return values[reference]
}

type aviatorTestEnv struct {
	pool    *pgxpool.Pool
	draws   *draw.Store
	wallet  *testWallet
	catalog *gamecatalog.Store
	schema  string
}

func setupAviator(t *testing.T, _ *bytes.Reader) *aviatorTestEnv {
	t.Helper()
	ctx := context.Background()
	schema := fmt.Sprintf("w47_aviator_%d", os.Getpid())
	base, err := pgxpool.New(ctx, aviatorTestDSN)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	if err := base.Ping(ctx); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}
	if _, err := base.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = base.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE`, schema))
		base.Close()
	})
	cfg, err := pgxpool.ParseConfig(aviatorTestDSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for _, name := range []string{"007_game_catalog.sql", "010_draws.sql", "014_aviator_racing.sql"} {
		raw, err := os.ReadFile("../../db/game/migrations/" + name)
		if err != nil {
			t.Fatalf("read migration %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, string(raw)); err != nil {
			t.Fatalf("apply migration %s: %v", name, err)
		}
	}
	draws, err := draw.NewStore(pool, schema)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := gamecatalog.NewStore(pool, gamecatalog.Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	wallet := newTestWallet()
	return &aviatorTestEnv{pool: pool, draws: draws, wallet: wallet, catalog: catalog, schema: schema}
}

func TestAviatorBetCashoutSettlementAndRevealAreIdempotent(t *testing.T) {
	var raw [8]byte
	// 1.98x is the midpoint sample for u = 0.5 under the inverse CDF.
	binary.BigEndian.PutUint64(raw[:], (uint64(1)<<52)<<11)
	env := setupAviator(t, bytes.NewReader(raw[:]))
	ctx := context.Background()
	service, err := NewServiceWithRandom(env.pool, env.draws, env.wallet, bytes.NewReader(raw[:]), WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "aviator-1", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1,
		BettingOpensAt: now.Add(-2 * time.Second), BettingClosesAt: now.Add(250 * time.Millisecond), DrawAt: now.Add(500 * time.Millisecond),
	}
	round, err := service.CreateRound(ctx, input)
	if err != nil {
		t.Fatalf("CreateRound: %v", err)
	}
	if round.CrashPointBps != nil {
		t.Fatalf("unrevealed round leaked crash point: %+v", round)
	}

	req := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 10_000, IdempotencyKey: "bet-1"}
	const workers = 8
	ids := make(chan string, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bet, err := service.PlaceBet(ctx, req)
			if err != nil {
				errs <- err
				return
			}
			ids <- bet.ID
		}()
	}
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent PlaceBet: %v", err)
	}
	var betID string
	for id := range ids {
		if betID == "" {
			betID = id
		}
		if id != betID {
			t.Fatalf("concurrent idempotent bets returned ids %q and %q", betID, id)
		}
	}
	if got := env.wallet.count(env.wallet.freezes, "aviator:freeze:"+betID); got != 1 {
		t.Fatalf("freeze calls = %d, want 1", got)
	}
	cashed, err := service.Cashout(ctx, "t1", "u1", betID)
	if err != nil {
		t.Fatalf("Cashout: %v", err)
	}
	if cashed.Status != BetStatusCashedOut || cashed.PayoutMinor <= cashed.StakeMinor {
		t.Fatalf("cashout = %+v", cashed)
	}
	cashedAgain, err := service.Cashout(ctx, "t1", "u1", betID)
	if err != nil || cashedAgain.ID != cashed.ID || cashedAgain.PayoutMinor != cashed.PayoutMinor {
		t.Fatalf("idempotent Cashout = %+v, %v", cashedAgain, err)
	}

	waitUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.CloseBetting(ctx, "t1", input.ID); err != nil {
		t.Fatalf("CloseBetting: %v", err)
	}
	if _, err := service.PlaceBet(ctx, BetRequest{TenantID: "t1", UserID: "u2", RoundID: input.ID, Currency: "CNY", StakeMinor: 1_000, IdempotencyKey: "late"}); !errors.Is(err, ErrBettingClosed) {
		t.Fatalf("late bet error = %v, want ErrBettingClosed", err)
	}
	if _, err := service.PlaceBet(ctx, req); err != nil {
		t.Fatalf("same-key replay after close: %v", err)
	}
	if _, err := service.Cashout(ctx, "t1", "u1", betID); err != nil {
		t.Fatalf("same-bet cashout replay after close: %v", err)
	}
	waitUntil(t, input.DrawAt.Add(20*time.Millisecond))
	revealed, err := service.Reveal(ctx, "t1", input.ID)
	if err != nil {
		t.Fatalf("Reveal: %v", err)
	}
	if revealed.CrashPointBps == nil || *revealed.CrashPointBps != 19_800 {
		t.Fatalf("revealed crash point = %v", revealed.CrashPointBps)
	}
	stats, err := service.SettleRound(ctx, "t1", input.ID)
	if err != nil || stats.Settled != 1 {
		t.Fatalf("SettleRound = %+v, %v", stats, err)
	}
	if _, err := service.SettleRound(ctx, "t1", input.ID); err != nil {
		t.Fatalf("idempotent SettleRound: %v", err)
	}
	if got := env.wallet.count(env.wallet.settles, "aviator:settle:"+betID); got != 1 {
		t.Fatalf("settle calls = %d, want 1", got)
	}
	settled, err := service.GetBet(ctx, "t1", "u1", betID)
	if err != nil || settled.Status != BetStatusSettled || settled.PayoutMinor != cashed.PayoutMinor {
		t.Fatalf("settled bet = %+v, %v", settled, err)
	}

	trusted, err := env.draws.Reveal(ctx, "t1", input.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !draw.VerifyCommitment(draw.CreateDrawInput{
		ID: input.ID, TenantID: input.TenantID, GameID: GameID, TableID: input.TableID,
		PeriodNo: input.PeriodNo, RoundNo: input.RoundNo, Result: trusted.Result,
		BettingOpensAt: input.BettingOpensAt, BettingClosesAt: input.BettingClosesAt, DrawAt: input.DrawAt,
	}, trusted.ServerSeed, trusted.Nonce, trusted.Commitment) {
		t.Fatal("published aviator reveal does not match commitment")
	}
}

func TestAviatorCloseRejectsNewOperationsAndVoidRefundsOnce(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "aviator-void", TenantID: "t1", TableID: "table-1", PeriodNo: 2, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(100 * time.Millisecond), DrawAt: now.Add(time.Hour),
	}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	bet, err := service.PlaceBet(ctx, BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000, IdempotencyKey: "void-bet"})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.CloseBetting(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Cashout(ctx, "t1", "u1", bet.ID); !errors.Is(err, ErrBettingClosed) {
		t.Fatalf("cashout after close error = %v", err)
	}
	if _, err := service.Void(ctx, "t1", input.ID, "operator cancellation"); err != nil {
		t.Fatalf("Void: %v", err)
	}
	if _, err := service.Void(ctx, "t1", input.ID, "operator cancellation"); err != nil {
		t.Fatalf("idempotent Void: %v", err)
	}
	if _, err := service.RecoverRefunds(ctx, 10); err != nil {
		t.Fatalf("RecoverRefunds: %v", err)
	}
	if got := env.wallet.count(env.wallet.refunds, "aviator:refund:"+bet.ID); got != 1 {
		t.Fatalf("refund calls = %d, want 1", got)
	}
	voided, err := service.GetBet(ctx, "t1", "u1", bet.ID)
	if err != nil || voided.Status != BetStatusVoided {
		t.Fatalf("voided bet = %+v, %v", voided, err)
	}
}

func TestAviatorResultIsImmutableAndSafeBeforeReveal(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "aviator-safe", TenantID: "t1", TableID: "table-1", PeriodNo: 3, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
	}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	round, err := service.GetRound(ctx, "t1", input.ID)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(round)
	if bytes.Contains(encoded, []byte("crash_point_bps")) || bytes.Contains(encoded, []byte("server_seed")) {
		t.Fatalf("safe round leaked sealed data: %s", encoded)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE draw_results SET result='9.99' WHERE draw_id=$1`, input.ID); err == nil {
		t.Fatal("draw_results update succeeded")
	}
	if _, err := env.pool.Exec(ctx, `DELETE FROM draw_results WHERE draw_id=$1`, input.ID); err == nil {
		t.Fatal("draw_results delete succeeded")
	}
	if _, err := env.draws.GetDraw(ctx, "t2", input.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-tenant draw error = %v", err)
	}
}

func TestAviatorVoidReconcilesCommittedFreezeBeforeRefund(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "aviator-freeze-crash", TenantID: "t1", TableID: "table-1", PeriodNo: 4, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour)}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	env.wallet.onFreeze = func(reference string) error {
		var intent *time.Time
		if err := env.pool.QueryRow(ctx, `SELECT freeze_intent_at FROM aviator_bets WHERE id=substr($1, 16)`, reference).Scan(&intent); err != nil {
			return err
		}
		if intent == nil {
			return errors.New("freeze intent was not durable before wallet call")
		}
		return nil
	}
	if _, err := env.pool.Exec(ctx, `
		CREATE FUNCTION fail_freeze_confirmation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'simulated crash before freeze confirmation'; END $$;
		CREATE TRIGGER fail_freeze_confirmation BEFORE UPDATE OF status ON aviator_bets
		FOR EACH ROW WHEN (NEW.status='placed') EXECUTE FUNCTION fail_freeze_confirmation();`); err != nil {
		t.Fatal(err)
	}
	req := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000, IdempotencyKey: "freeze-crash"}
	if _, err := service.PlaceBet(ctx, req); err == nil {
		t.Fatal("simulated lost freeze response must fail")
	} else {
		t.Logf("expected PlaceBet failure: %v", err)
	}
	var betID string
	if err := env.pool.QueryRow(ctx, `SELECT id FROM aviator_bets WHERE idempotency_key=$1`, req.IdempotencyKey).Scan(&betID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `DROP TRIGGER fail_freeze_confirmation ON aviator_bets`); err != nil {
		t.Fatal(err)
	}
	env.wallet.journalErr = errors.New("journal temporarily unavailable")
	before, _ := service.GetBet(ctx, "t1", "u1", betID)
	_, voidErr := service.Void(ctx, "t1", input.ID, "operator cancellation")
	if voidErr == nil {
		t.Fatalf("Void must not finalize an unresolved freeze without journal reconciliation: before=%+v", before)
	}
	env.wallet.journalErr = nil
	bet, err := service.GetBet(ctx, "t1", "u1", betID)
	if err != nil {
		t.Fatal(err)
	}
	if bet.Status == BetStatusVoided && bet.RefundedAt != nil {
		t.Fatalf("committed freeze was marked refunded before reconciliation: %+v", bet)
	}
	if got := env.wallet.count(env.wallet.refunds, "aviator:refund:"+betID); got != 0 {
		t.Fatalf("refund posted before reconciliation: %d", got)
	}
	if _, err := service.RecoverRefunds(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if got := env.wallet.count(env.wallet.refunds, "aviator:refund:"+betID); got != 1 {
		t.Fatalf("reconciled refund calls = %d, want 1", got)
	}
	bet, _ = service.GetBet(ctx, "t1", "u1", betID)
	if bet.Status != BetStatusVoided || bet.RefundedAt == nil {
		t.Fatalf("reconciled bet = %+v", bet)
	}
}

func TestAviatorSettlementActivatesFreezeCommittedBeforeConfirmationCrash(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "aviator-activate-crash", TenantID: "t1", TableID: "table-1", PeriodNo: 6, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(50 * time.Millisecond), DrawAt: now.Add(100 * time.Millisecond)}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		CREATE FUNCTION fail_freeze_confirmation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'simulated crash before freeze confirmation'; END $$;
		CREATE TRIGGER fail_freeze_confirmation BEFORE UPDATE OF status ON aviator_bets
		FOR EACH ROW WHEN (NEW.status='placed') EXECUTE FUNCTION fail_freeze_confirmation();`); err != nil {
		t.Fatal(err)
	}
	req := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000, IdempotencyKey: "activate-crash"}
	if _, err := service.PlaceBet(ctx, req); err == nil {
		t.Fatal("simulated confirmation crash must fail PlaceBet")
	}
	if _, err := env.pool.Exec(ctx, `DROP TRIGGER fail_freeze_confirmation ON aviator_bets`); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.CloseBetting(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, input.DrawAt.Add(20*time.Millisecond))
	if _, err := service.Reveal(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	stats, err := service.SettleRound(ctx, "t1", input.ID)
	if err != nil || stats.Settled != 1 {
		t.Fatalf("SettleRound after confirmation crash = %+v, %v", stats, err)
	}
	var status string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM aviator_bets WHERE idempotency_key=$1`, req.IdempotencyKey).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != BetStatusSettled {
		t.Fatalf("recovered bet status = %s, want settled", status)
	}
}

func TestAviatorInsufficientFundsDoNotBlockSettlement(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "aviator-dos", TenantID: "t1", TableID: "table-1", PeriodNo: 5, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Second), DrawAt: now.Add(2 * time.Second)}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	env.wallet.freezeErr = errors.New("insufficient available balance")
	req := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000, IdempotencyKey: "failed-1"}
	if _, err := service.PlaceBet(ctx, req); err == nil {
		t.Fatal("insufficient funds must reject the bet")
	}
	var failedID string
	if err := env.pool.QueryRow(ctx, `SELECT id FROM aviator_bets WHERE idempotency_key='failed-1'`).Scan(&failedID); err != nil {
		t.Fatal(err)
	}
	req.IdempotencyKey = "failed-2"
	if _, err := service.PlaceBet(ctx, req); err == nil {
		t.Fatal("second insufficient-funds bet must be rejected")
	}
	env.wallet.freezeErr = nil
	req.IdempotencyKey = "good"
	good, err := service.PlaceBet(ctx, req)
	if err != nil {
		var status string
		var closesAt, dbNow time.Time
		_ = env.pool.QueryRow(ctx, `SELECT status, betting_closes_at, clock_timestamp() FROM draws WHERE id=$1`, input.ID).Scan(&status, &closesAt, &dbNow)
		t.Fatalf("PlaceBet good after %v: %v (draw=%s closes=%s dbNow=%s)", time.Since(now), err, status, closesAt, dbNow)
	}
	failed, _ := service.GetBet(ctx, "t1", "u1", failedID)
	if failed.Status != BetStatusVoided || failed.RefundedAt == nil {
		t.Fatalf("definitively failed freeze left a blocking bet: %+v", failed)
	}
	waitUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.CloseBetting(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, input.DrawAt.Add(20*time.Millisecond))
	if _, err := service.Reveal(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	stats, err := service.SettleRound(ctx, "t1", input.ID)
	if err != nil || stats.Settled != 1 {
		t.Fatalf("SettleRound with rejected bets = %+v, %v", stats, err)
	}
	if got := env.wallet.count(env.wallet.settles, "aviator:settle:"+good.ID); got != 1 {
		t.Fatalf("valid bet settle calls = %d, want 1", got)
	}
}

// Removing the draw lock around wallet settlement lets Void mark this placed
// bet voided while Settle still pays it.
func TestConcurrentSettleAndVoidNeverPaysVoidedBet(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "aviator-concurrent-void", TenantID: "t1", TableID: "table-1", PeriodNo: 7, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(50 * time.Millisecond), DrawAt: now.Add(100 * time.Millisecond)}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	bet, err := service.PlaceBet(ctx, BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000, IdempotencyKey: "concurrent"})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.CloseBetting(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, input.DrawAt.Add(20*time.Millisecond))
	if _, err := service.Reveal(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}

	settleEntered := make(chan struct{})
	releaseSettle := make(chan struct{})
	env.wallet.onSettle = func(string) error {
		close(settleEntered)
		<-releaseSettle
		return nil
	}
	settleDone := make(chan error, 1)
	go func() {
		_, err := service.SettleRound(ctx, "t1", input.ID)
		settleDone <- err
	}()
	select {
	case <-settleEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("settlement did not reach wallet")
	}
	voidDone := make(chan error, 1)
	go func() {
		_, err := service.Void(ctx, "t1", input.ID, "concurrent cancellation")
		voidDone <- err
	}()
	select {
	case err := <-voidDone:
		t.Fatalf("Void returned while settlement was in flight: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseSettle)
	if err := <-settleDone; err != nil {
		t.Fatalf("SettleRound: %v", err)
	}
	if err := <-voidDone; err == nil {
		t.Fatal("Void must reject an in-flight or settled round")
	}
	got, err := service.GetBet(ctx, "t1", "u1", bet.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != BetStatusSettled {
		t.Fatalf("concurrent Void/Settle bet = %+v, want settled", got)
	}
	if count := env.wallet.count(env.wallet.refunds, "aviator:refund:"+bet.ID); count != 0 {
		t.Fatalf("settled bet was refunded %d times", count)
	}
}

// Freeze compensation and an idempotent activation retry must claim the same
// pending row atomically; a placed bet must never carry refunded_at.
func TestConcurrentFreezeCompensationAndActivationAreMutuallyExclusive(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "aviator-concurrent-compensation", TenantID: "t1", TableID: "table-1", PeriodNo: 8, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour)}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	postedBlocked := make(chan struct{})
	releasePosted := make(chan struct{})
	retryDone := make(chan error, 1)
	retryFinished := make(chan struct{})
	freezeCalls := 0
	env.wallet.onFreeze = func(string) error {
		freezeCalls++
		if freezeCalls > 1 {
			return nil
		}
		env.wallet.posted["aviator:freeze:pending"] = true
		return errors.New("freeze response lost after commit")
	}
	env.wallet.onFreezePosted = func(string) (bool, error) {
		close(postedBlocked)
		<-releasePosted
		// Without an atomic claim the retry can activate before this refund.
		// With a claim it waits for us, so do not wait for it indefinitely.
		select {
		case <-retryFinished:
		case <-time.After(100 * time.Millisecond):
		}
		return true, nil
	}
	req := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000, IdempotencyKey: "compensation"}
	firstDone := make(chan error, 1)
	go func() {
		_, err := service.PlaceBet(ctx, req)
		firstDone <- err
	}()
	select {
	case <-postedBlocked:
	case <-time.After(3 * time.Second):
		t.Fatal("compensation did not reconcile the committed freeze")
	}
	var betID string
	if err := env.pool.QueryRow(ctx, `SELECT id FROM aviator_bets WHERE idempotency_key=$1`, req.IdempotencyKey).Scan(&betID); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, err := service.PlaceBet(ctx, req)
		retryDone <- err
		close(retryFinished)
	}()
	close(releasePosted)
	if err := <-firstDone; err == nil {
		t.Fatal("lost freeze response must fail the first activation")
	}
	if err := <-retryDone; err != nil {
		t.Fatalf("idempotent retry: %v", err)
	}
	got, err := service.GetBet(ctx, "t1", "u1", betID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status == BetStatusPlaced && got.RefundedAt != nil {
		t.Fatalf("placed bet has a refunded freeze: %+v", got)
	}
	if got.Status != BetStatusVoided && got.Status != BetStatusPlaced {
		t.Fatalf("unexpected claimed bet state: %+v", got)
	}
	refunds := env.wallet.count(env.wallet.refunds, "aviator:refund:"+betID)
	if got.Status == BetStatusPlaced && refunds != 0 {
		t.Fatalf("placed bet has %d refunds", refunds)
	}
	if got.Status == BetStatusVoided && (got.RefundedAt == nil || refunds != 1) {
		t.Fatalf("voided bet was not refunded exactly once: bet=%+v refunds=%d", got, refunds)
	}
}

// A refund journal cannot roll back with the settlement transaction. If a later
// bet fails, the pending bet must not be restored after its freeze was refunded.
func TestConcurrentSettlementFailureDoesNotRestoreRefundedPendingBet(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "aviator-partial-settlement", TenantID: "t1", TableID: "table-1", PeriodNo: 9, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Second), DrawAt: now.Add(2 * time.Second)}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		CREATE FUNCTION fail_freeze_confirmation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'simulated crash before freeze confirmation'; END $$;
		CREATE TRIGGER fail_freeze_confirmation BEFORE UPDATE OF status ON aviator_bets
		FOR EACH ROW WHEN (NEW.status='placed') EXECUTE FUNCTION fail_freeze_confirmation();`); err != nil {
		t.Fatal(err)
	}
	req := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000, IdempotencyKey: "pending"}
	if _, err := service.PlaceBet(ctx, req); err == nil {
		t.Fatal("simulated confirmation crash must fail PlaceBet")
	}
	if _, err := env.pool.Exec(ctx, `DROP TRIGGER fail_freeze_confirmation ON aviator_bets`); err != nil {
		t.Fatal(err)
	}
	var pendingID string
	if err := env.pool.QueryRow(ctx, `SELECT id FROM aviator_bets WHERE idempotency_key='pending'`).Scan(&pendingID); err != nil {
		t.Fatal(err)
	}
	req.IdempotencyKey = "placed"
	if _, err := service.PlaceBet(ctx, req); err != nil {
		var status string
		var closesAt, dbNow time.Time
		_ = env.pool.QueryRow(ctx, `SELECT status, betting_closes_at, clock_timestamp() FROM draws WHERE id=$1`, input.ID).Scan(&status, &closesAt, &dbNow)
		t.Fatalf("PlaceBet placed after %v: %v (draw=%s closes=%s dbNow=%s)", time.Since(now), err, status, closesAt, dbNow)
	}
	waitUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.CloseBetting(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, input.DrawAt.Add(20*time.Millisecond))
	if _, err := service.Reveal(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	env.wallet.freezeErr = errors.New("freeze temporarily failed")
	env.wallet.onSettle = func(string) error { return errors.New("settlement temporarily failed") }
	if stats, err := service.SettleRound(ctx, "t1", input.ID); err == nil || stats.Settled != 0 {
		t.Fatalf("failed settlement = %+v, %v", stats, err)
	}
	pending, err := service.GetBet(ctx, "t1", "u1", pendingID)
	if err != nil {
		t.Fatal(err)
	}
	refunds := env.wallet.count(env.wallet.refunds, "aviator:refund:"+pendingID)
	switch pending.Status {
	case BetStatusPending:
		if pending.RefundedAt != nil || refunds != 0 {
			t.Fatalf("pending bet was refunded: bet=%+v refunds=%d", pending, refunds)
		}
	case BetStatusVoided:
		if pending.RefundedAt == nil || refunds != 1 {
			t.Fatalf("voided bet was not refunded exactly once: bet=%+v refunds=%d", pending, refunds)
		}
	default:
		t.Fatalf("failed settlement left partial bet state: %+v", pending)
	}
	env.wallet.freezeErr = nil
	env.wallet.onSettle = nil
	wantSettled := 2
	if pending.Status == BetStatusVoided {
		wantSettled = 1
	}
	if stats, err := service.SettleRound(ctx, "t1", input.ID); err != nil || stats.Settled != wantSettled {
		t.Fatalf("settlement retry = %+v, %v", stats, err)
	}
	pending, err = service.GetBet(ctx, "t1", "u1", pendingID)
	if err != nil {
		t.Fatal(err)
	}
	if pending.Status == BetStatusVoided {
		if refunds != 1 {
			t.Fatalf("voided bet refund count changed to %d", refunds)
		}
	} else if pending.Status != BetStatusSettled || refunds != 0 {
		t.Fatalf("retried bet = %+v, refunds=%d", pending, refunds)
	}
}

// A crash after the refund journal commits but before the claim commits leaves
// a pending row. Activation must reconcile that journal instead of placing it.
func TestConcurrentFreezeRetryReconcilesRefundAfterClaimCommitFailure(t *testing.T) {
	env := setupAviator(t, nil)
	service, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "aviator-refund-claim-crash", TenantID: "t1", TableID: "table-1", PeriodNo: 10, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour)}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		CREATE FUNCTION fail_freeze_confirmation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'simulated crash before freeze confirmation'; END $$;
		CREATE TRIGGER fail_freeze_confirmation BEFORE UPDATE OF status ON aviator_bets
		FOR EACH ROW WHEN (NEW.status='placed') EXECUTE FUNCTION fail_freeze_confirmation();`); err != nil {
		t.Fatal(err)
	}
	req := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000, IdempotencyKey: "claim-crash"}
	if _, err := service.PlaceBet(ctx, req); err == nil {
		t.Fatal("simulated confirmation crash must fail PlaceBet")
	}
	if _, err := env.pool.Exec(ctx, `DROP TRIGGER fail_freeze_confirmation ON aviator_bets`); err != nil {
		t.Fatal(err)
	}
	var betID string
	if err := env.pool.QueryRow(ctx, `SELECT id FROM aviator_bets WHERE idempotency_key=$1`, req.IdempotencyKey).Scan(&betID); err != nil {
		t.Fatal(err)
	}
	env.wallet.freezeErr = errors.New("freeze response lost")
	refundCtx, cancel := context.WithCancel(ctx)
	env.wallet.onRefund = func(string) { cancel() }
	if _, err := service.PlaceBet(refundCtx, req); err == nil {
		t.Fatal("canceled claim commit must fail activation")
	}
	env.wallet.freezeErr = nil
	env.wallet.onRefund = nil
	pending, err := service.GetBet(ctx, "t1", "u1", betID)
	if err != nil || pending.Status != BetStatusPending {
		t.Fatalf("bet after claim commit failure = %+v, %v", pending, err)
	}
	if got := env.wallet.count(env.wallet.refunds, "aviator:refund:"+betID); got != 1 {
		t.Fatalf("refund journals = %d, want 1", got)
	}
	if _, err := service.PlaceBet(ctx, req); err == nil {
		t.Fatal("activation must reject an already refunded freeze")
	}
	got, err := service.GetBet(ctx, "t1", "u1", betID)
	if err != nil || got.Status != BetStatusVoided || got.RefundedAt == nil {
		t.Fatalf("reconciled refunded freeze = %+v, %v", got, err)
	}
}

func TestAviatorRejectsRacingDrawsWithoutMovingMoney(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	createRacingDraw := func(id string, period int64, opens, closes, drawsAt time.Time) {
		t.Helper()
		if _, err := env.draws.CreateDraw(ctx, draw.CreateDrawInput{
			ID: id, TenantID: "t1", GameID: "lucky-racing", TableID: "table-1", PeriodNo: period, RoundNo: 1,
			Result: `{"crash_point_bps":19800}`, BettingOpensAt: opens, BettingClosesAt: closes, DrawAt: drawsAt,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := env.draws.Commit(ctx, "t1", id); err != nil {
			t.Fatal(err)
		}
	}
	createRacingDraw("racing-open", 1, now.Add(-time.Second), now.Add(time.Hour), now.Add(2*time.Hour))
	createRacingDraw("racing-reveal", 2, now.Add(-2*time.Second), now.Add(-time.Second), now.Add(-500*time.Millisecond))

	assertNotFound := func(t *testing.T, err error) {
		t.Helper()
		if !errors.Is(err, ErrRoundNotFound) {
			t.Fatalf("cross-game error = %v, want ErrRoundNotFound", err)
		}
	}
	t.Run("get and create", func(t *testing.T) {
		_, err := service.GetRound(ctx, "t1", "racing-open")
		assertNotFound(t, err)
		_, err = service.CreateRound(ctx, CreateRoundInput{
			ID: "racing-open", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1,
			BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
		})
		if err == nil {
			t.Fatal("CreateRound accepted a racing draw")
		}
	})
	t.Run("bet", func(t *testing.T) {
		_, err := service.PlaceBet(ctx, BetRequest{
			TenantID: "t1", UserID: "u1", RoundID: "racing-open", Currency: "CNY", StakeMinor: 5_000, IdempotencyKey: "cross-game",
		})
		assertNotFound(t, err)
	})
	t.Run("close", func(t *testing.T) {
		_, err := service.CloseBetting(ctx, "t1", "racing-open")
		assertNotFound(t, err)
	})
	t.Run("void", func(t *testing.T) {
		_, err := service.Void(ctx, "t1", "racing-open", "cross-game cancellation")
		assertNotFound(t, err)
	})
	if _, err := env.draws.CloseBetting(ctx, "t1", "racing-reveal"); err != nil {
		t.Fatal(err)
	}
	t.Run("reveal", func(t *testing.T) {
		_, err := service.Reveal(ctx, "t1", "racing-reveal")
		assertNotFound(t, err)
	})
	if _, err := env.draws.Reveal(ctx, "t1", "racing-reveal"); err != nil {
		t.Fatal(err)
	}
	t.Run("settle", func(t *testing.T) {
		_, err := service.SettleRound(ctx, "t1", "racing-reveal")
		assertNotFound(t, err)
	})

	for id, want := range map[string]draw.Status{"racing-open": draw.StatusBettingOpen, "racing-reveal": draw.StatusResultPublished} {
		item, err := env.draws.GetDraw(ctx, "t1", id)
		if err != nil || item.Status != want {
			t.Fatalf("cross-game draw %s = %+v, %v; want status %s", id, item, err, want)
		}
	}
	var bets int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM aviator_bets`).Scan(&bets); err != nil || bets != 0 {
		t.Fatalf("cross-game bets = %d, %v", bets, err)
	}
	assertAviatorWalletUnmoved(t, env.wallet)
}

func TestAviatorPlaceBetUsesPostLockTimeAfterDeadline(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "aviator-lock-deadline", TenantID: "t1", TableID: "table-1", PeriodNo: 20, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(250 * time.Millisecond), DrawAt: now.Add(time.Hour),
	}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	blocker, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if err := blocker.QueryRow(ctx, `SELECT status FROM draws WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, input.TenantID, input.ID).Scan(new(string)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := service.PlaceBet(ctx, BetRequest{
			TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000, IdempotencyKey: "late-lock",
		})
		done <- err
	}()
	awaitAviatorDrawLockWait(t, env.pool)
	waitUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrBettingClosed) {
		t.Fatalf("PlaceBet after lock wait = %v, want ErrBettingClosed", err)
	}
	var bets int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM aviator_bets`).Scan(&bets); err != nil || bets != 0 {
		t.Fatalf("late locked bet rows = %d, %v", bets, err)
	}
	assertAviatorWalletUnmoved(t, env.wallet)
}

func TestAviatorCashoutUsesPostLockTimeAfterCrash(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	var raw [8]byte
	// Seeds the inverse CDF into a 1.21x crash point.
	binary.BigEndian.PutUint64(raw[:], ((uint64(99)<<53)/120)<<11)
	service, err := NewServiceWithRandom(env.pool, env.draws, env.wallet, bytes.NewReader(raw[:]), WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "aviator-lock-crash", TenantID: "t1", TableID: "table-1", PeriodNo: 21, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(5 * time.Second), DrawAt: now.Add(time.Hour),
	}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	bet, err := service.PlaceBet(ctx, BetRequest{
		TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000, IdempotencyKey: "cashout-lock",
	})
	if err != nil {
		t.Fatal(err)
	}
	blocker, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if err := blocker.QueryRow(ctx, `SELECT status FROM draws WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, input.TenantID, input.ID).Scan(new(string)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := service.Cashout(ctx, "t1", "u1", bet.ID)
		done <- err
	}()
	awaitAviatorDrawLockWait(t, env.pool)
	// 2.5s after the round opened, the post-lock multiplier is 1.25x (above the
	// seeded 1.21x crash) while the transaction-start multiplier is ~1.11x below.
	waitUntil(t, input.BettingOpensAt.Add(2500*time.Millisecond))
	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrRoundCrashed) {
		t.Fatalf("Cashout after lock wait = %v, want ErrRoundCrashed", err)
	}
	got, err := service.GetBet(ctx, "t1", "u1", bet.ID)
	if err != nil || got.Status != BetStatusPlaced || got.PayoutMinor != 0 || got.CashoutMultiplierBps != 0 {
		t.Fatalf("late cashout changed bet = %+v, %v", got, err)
	}
	if settles := len(env.wallet.settles); settles != 0 {
		t.Fatalf("late cashout settled %d wallet entries", settles)
	}
}

func TestAviatorCreateRoundCommitCrashRollsBackAndRetryContinues(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "aviator-create-crash", TenantID: "t1", TableID: "table-1", PeriodNo: 22, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
	}
	if _, err := env.pool.Exec(ctx, `
		CREATE FUNCTION fail_aviator_draw_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'simulated crash before draw commit'; END $$;
		CREATE TRIGGER fail_aviator_draw_commit BEFORE UPDATE OF status ON draws
		FOR EACH ROW WHEN (NEW.status='betting_open') EXECUTE FUNCTION fail_aviator_draw_commit();`); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateRound(ctx, input); err == nil {
		t.Fatal("simulated commit crash must fail CreateRound")
	}
	if _, err := env.pool.Exec(ctx, `DROP TRIGGER fail_aviator_draw_commit ON draws`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		round, err := service.CreateRound(ctx, input)
		if err != nil {
			t.Fatalf("CreateRound retry %d: %v", i, err)
		}
		if round.Status != draw.StatusBettingOpen || round.GameID != GameID {
			t.Fatalf("CreateRound retry %d = %+v", i, round)
		}
	}
	var draws int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM draws WHERE id=$1`, input.ID).Scan(&draws); err != nil || draws != 1 {
		t.Fatalf("draw rows after retry = %d, %v", draws, err)
	}
}

func TestGenerateCrashPointUsesInverseCDFWithoutModuloBias(t *testing.T) {
	if got, err := GenerateCrashPoint(nil); got != 0 || !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("nil random source = %d, %v", got, err)
	}
	if got, err := GenerateCrashPoint(bytes.NewReader(nil)); got != 0 || err == nil {
		t.Fatalf("empty random source = %d, %v", got, err)
	}
	rawFor := func(value uint64) [8]byte {
		var raw [8]byte
		binary.BigEndian.PutUint64(raw[:], value<<11)
		return raw
	}
	cases := []struct {
		name  string
		value uint64
		want  int64
	}{
		{"minimum uniform", 0, 10_000},
		{"maximum uniform", (1 << 53) - 1, 10_000},
		{"below one percent", ((uint64(1) << 54) / 100 / 2) - 1, 10_000},
		{"at one percent", (uint64(1) << 54) / 100 / 2, 990_000},
		{"below half", (uint64(1) << 52) - 1, 19_900},
		{"above half", uint64(1) << 52, 19_800},
		{"below three quarters", uint64(3)<<51 - 1, 13_300},
		{"above three quarters", uint64(3) << 51, 13_200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := rawFor(tc.value)
			got, err := GenerateCrashPoint(bytes.NewReader(raw[:]))
			if err != nil || got != tc.want {
				t.Fatalf("GenerateCrashPoint = %d, %v; want %d", got, err, tc.want)
			}
		})
	}

	// For two-decimal multipliers P(X >= k/100) = 99/(k-1). Check both
	// sides of the exact inverse-CDF boundary instead of relying on a noisy
	// statistical sample.
	scale := new(big.Int).Lsh(big.NewInt(1), 54)
	for _, cents := range []int64{200, 500, 1_000, 9_900} {
		numerator := new(big.Int).Mul(big.NewInt(99), scale)
		denominator := new(big.Int).Quo(numerator, big.NewInt(cents-1))
		center := new(big.Int).Quo(denominator, big.NewInt(2)).Uint64()
		for _, value := range []uint64{center - 1, center, center + 1} {
			raw := rawFor(value)
			got, err := GenerateCrashPoint(bytes.NewReader(raw[:]))
			if err != nil {
				t.Fatal(err)
			}
			d := new(big.Int).SetUint64(value*2 + 1)
			wantTail := new(big.Int).Mul(d, big.NewInt(cents-1)).Cmp(numerator) < 0
			if gotTail := got >= cents*100; gotTail != wantTail {
				t.Fatalf("threshold %d uniform %d: crash=%d tail=%v, want %v", cents, value, got, gotTail, wantTail)
			}
		}
	}
}

func assertAviatorWalletUnmoved(t *testing.T, wallet *testWallet) {
	t.Helper()
	if len(wallet.freezes) != 0 || len(wallet.settles) != 0 || len(wallet.refunds) != 0 {
		t.Fatalf("wallet moved money: freezes=%v settles=%v refunds=%v", wallet.freezes, wallet.settles, wallet.refunds)
	}
}

func awaitAviatorDrawLockWait(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int
		if err := pool.QueryRow(ctx, `
			SELECT count(*) FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event_type='Lock'
			  AND query LIKE '%FROM draws%' AND query LIKE '%FOR UPDATE%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("service did not wait for the draw row lock")
}

func TestAviatorPlaceBetEnforcesOperationalSwitch(t *testing.T) {
	var raw [8]byte
	binary.BigEndian.PutUint64(raw[:], (uint64(1)<<52)<<11) // 1.98x crash point
	env := setupAviator(t, nil)
	ctx := context.Background()
	service, err := NewServiceWithRandom(env.pool, env.draws, env.wallet, bytes.NewReader(raw[:]), WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "aviator-switch", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
	}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	place := func(key string) (Bet, error) {
		return service.PlaceBet(ctx, BetRequest{
			TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 10_000, IdempotencyKey: key,
		})
	}
	placed, err := place("switch-on")
	if err != nil {
		t.Fatalf("bet while the switch is on: %v", err)
	}

	if _, err := env.catalog.SetAccepting(ctx, "t1", GameID, false, "ops-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := place("switch-off"); !errors.Is(err, gamecatalog.ErrNotAccepting) {
		t.Fatalf("bet after accepting_bets=false = %v, want ErrNotAccepting", err)
	}
	// Only new stakes are gated: a switched-off game must still pay out bets
	// that were placed while it was open.
	cashed, err := service.Cashout(ctx, "t1", "u1", placed.ID)
	if err != nil || cashed.Status != BetStatusCashedOut {
		t.Fatalf("cashout after switch off = %+v, %v", cashed, err)
	}

	if _, err := env.catalog.SetDisplay(ctx, "t1", GameID, false, "ops-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := place("switch-hidden"); !errors.Is(err, gamecatalog.ErrHidden) {
		t.Fatalf("bet after display_enabled=false = %v, want ErrHidden", err)
	}

	if _, err := env.catalog.SetDisplay(ctx, "t1", GameID, true, "ops-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.catalog.SetAccepting(ctx, "t1", GameID, true, "ops-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := place("switch-restored"); err != nil {
		t.Fatalf("bet after the switch is restored: %v", err)
	}

	tenantless, err := NewService(env.pool, env.draws, env.wallet)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenantless.PlaceBet(ctx, BetRequest{
		TenantID: "t1", UserID: "u2", RoundID: input.ID, Currency: "CNY", StakeMinor: 1_000, IdempotencyKey: "switch-no-catalog",
	}); !errors.Is(err, ErrGameCatalogNotConfigured) {
		t.Fatalf("bet without a catalog = %v, want ErrGameCatalogNotConfigured", err)
	}
}

// TestAviatorPlaceBetWaitsForAnInFlightSwitchChange pins the serialization: an
// operator transaction holding the catalog row makes the bet wait, and the bet
// then honors the committed switch, so closing the game can never leak one more
// stake that was racing the toggle.
func TestAviatorPlaceBetWaitsForAnInFlightSwitchChange(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service, err := NewService(env.pool, env.draws, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "aviator-switch-lock", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
	}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	admin, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Rollback(ctx)
	if _, err := admin.Exec(ctx, fmt.Sprintf(`SELECT 1 FROM %q.game_catalog WHERE tenant_id=$1 AND game_id=$2 FOR UPDATE`, env.schema), "t1", GameID); err != nil {
		t.Fatal(err)
	}
	type betOutcome struct {
		bet Bet
		err error
	}
	done := make(chan betOutcome, 1)
	go func() {
		bet, err := service.PlaceBet(ctx, BetRequest{
			TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 10_000, IdempotencyKey: "locked-switch",
		})
		done <- betOutcome{bet, err}
	}()
	select {
	case got := <-done:
		t.Fatalf("PlaceBet bypassed the in-flight switch transaction: %+v, %v", got.bet, got.err)
	case <-time.After(150 * time.Millisecond):
	}
	if _, err := admin.Exec(ctx, fmt.Sprintf(`UPDATE %q.game_catalog SET accepting_bets=false WHERE tenant_id=$1 AND game_id=$2`, env.schema), "t1", GameID); err != nil {
		t.Fatal(err)
	}
	if err := admin.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if !errors.Is(got.err, gamecatalog.ErrNotAccepting) {
			t.Fatalf("PlaceBet after the switch committed = %v, want ErrNotAccepting", got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PlaceBet never resumed after the switch transaction committed")
	}
	var count int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM aviator_bets WHERE round_id=$1`, input.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("bets persisted across a concurrent switch close = %d, want 0", count)
	}
}

func waitUntil(t *testing.T, at time.Time) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(at) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", at)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
