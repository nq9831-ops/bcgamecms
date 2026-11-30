package racing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"bcgame/internal/draw"
	"bcgame/internal/gamecatalog"

	"github.com/jackc/pgx/v5/pgxpool"
)

const racingTestDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test_game?sslmode=disable"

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

type racingTestEnv struct {
	pool    *pgxpool.Pool
	draws   *draw.Store
	wallet  *testWallet
	catalog *gamecatalog.Store
	schema  string
}

func setupRacing(t *testing.T) *racingTestEnv {
	t.Helper()
	ctx := context.Background()
	schema := fmt.Sprintf("w47_racing_%d", os.Getpid())
	base, err := pgxpool.New(ctx, racingTestDSN)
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
	cfg, err := pgxpool.ParseConfig(racingTestDSN)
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
	return &racingTestEnv{pool: pool, draws: draws, wallet: newTestWallet(), catalog: catalog, schema: schema}
}

func TestGenerateRaceResultHasSixToEightWeightedRacersAndUniquePositions(t *testing.T) {
	for _, count := range []int{6, 7, 8} {
		result, err := GenerateRaceResult(nil, count)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Racers) != count {
			t.Fatalf("racer count = %d, want %d", len(result.Racers), count)
		}
		positions := map[int]bool{}
		for _, racer := range result.Racers {
			if racer.Weight <= 0 || racer.Speed <= 0 || racer.WinOddsBps <= 0 || racer.PlaceOddsBps <= 0 {
				t.Fatalf("invalid racer: %+v", racer)
			}
			if positions[racer.Position] {
				t.Fatalf("duplicate position %d", racer.Position)
			}
			positions[racer.Position] = true
		}
		for position := 1; position <= count; position++ {
			if !positions[position] {
				t.Fatalf("missing position %d", position)
			}
		}
	}
	if _, err := GenerateRaceResult(nil, 5); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("five racers error = %v", err)
	}
	if _, err := GenerateRaceResult(nil, 9); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("nine racers error = %v", err)
	}
}

func TestRacingWinAndPlaceBetsSettleIdempotently(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	// Equal rates keep every sealed price far above par, so the payout
	// assertions below do not depend on which random favorite was drawn.
	rates := bytes.Repeat([]byte{1}, 8*2*8)
	service, err := NewServiceWithRandom(env.pool, env.wallet,
		bytes.NewReader(append(rates, bytes.Repeat([]byte{2}, 8*8)...)), WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "racing-1", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(150 * time.Millisecond), DrawAt: now.Add(300 * time.Millisecond),
	}
	round, err := service.CreateRound(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if round.Result != nil {
		t.Fatalf("unrevealed racing round leaked result: %+v", round)
	}
	winner := sealedWinner(t, env.pool, input.ID)
	winReq := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 10_000, Market: MarketWin, Selection: winner, IdempotencyKey: "win-1"}
	winBet, err := service.PlaceBet(ctx, winReq)
	if err != nil {
		t.Fatalf("PlaceBet win: %v", err)
	}
	winAgain, err := service.PlaceBet(ctx, winReq)
	if err != nil || winAgain.ID != winBet.ID {
		t.Fatalf("idempotent win bet = %+v, %v", winAgain, err)
	}
	placeReq := winReq
	placeReq.Market = MarketPlace
	placeReq.IdempotencyKey = "place-1"
	placeBet, err := service.PlaceBet(ctx, placeReq)
	if err != nil {
		t.Fatalf("PlaceBet place: %v", err)
	}
	if winBet.OddsBps <= 10_000 || placeBet.OddsBps <= 10_000 || placeBet.OddsBps >= winBet.OddsBps {
		t.Fatalf("odds win/place = %d/%d", winBet.OddsBps, placeBet.OddsBps)
	}

	waitRacingUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.CloseBetting(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.PlaceBet(ctx, BetRequest{TenantID: "t1", UserID: "u2", RoundID: input.ID, Currency: "CNY", StakeMinor: 1_000, Market: MarketWin, Selection: winner, IdempotencyKey: "late"}); !errors.Is(err, ErrBettingClosed) {
		t.Fatalf("late bet error = %v", err)
	}
	if _, err := service.PlaceBet(ctx, winReq); err != nil {
		t.Fatalf("same-key replay after close: %v", err)
	}
	waitRacingUntil(t, input.DrawAt.Add(20*time.Millisecond))
	revealed, err := service.Reveal(ctx, "t1", input.ID)
	if err != nil {
		t.Fatal(err)
	}
	if revealed.Result == nil || len(revealed.Result.Racers) != 8 {
		t.Fatalf("revealed result = %+v", revealed.Result)
	}
	stats, err := service.SettleRound(ctx, "t1", input.ID)
	if err != nil || stats.Settled != 2 {
		t.Fatalf("SettleRound = %+v, %v", stats, err)
	}
	if _, err := service.SettleRound(ctx, "t1", input.ID); err != nil {
		t.Fatalf("idempotent SettleRound: %v", err)
	}
	for _, betID := range []string{winBet.ID, placeBet.ID} {
		if got := env.wallet.count(env.wallet.settles, "racing:settle:"+betID); got != 1 {
			t.Fatalf("settle calls for %s = %d, want 1", betID, got)
		}
		bet, err := service.GetBet(ctx, "t1", "u1", betID)
		if err != nil || bet.Status != BetStatusSettled || bet.PayoutMinor <= bet.StakeMinor {
			t.Fatalf("settled bet = %+v, %v", bet, err)
		}
	}
}

func TestRacingOddsSnapshotIsImmutable(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service, err := NewService(env.pool, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "racing-immutable-odds", TenantID: "t1", TableID: "table-1", PeriodNo: 6, RoundNo: 1, RacerCount: 6,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour)}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE racing_odds SET win_odds_bps=1 WHERE draw_id=$1`, input.ID); err == nil {
		t.Fatal("sealed odds snapshot was mutable")
	}
	if _, err := env.pool.Exec(ctx, `DELETE FROM racing_odds WHERE draw_id=$1`, input.ID); err == nil {
		t.Fatal("sealed odds snapshot was deletable")
	}
}

func TestRacingVoidRefundsAllBetsOnce(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service, err := NewService(env.pool, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "racing-void", TenantID: "t1", TableID: "table-1", PeriodNo: 2, RoundNo: 1, RacerCount: 6,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(100 * time.Millisecond), DrawAt: now.Add(time.Hour),
	}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	selection := sealedWinner(t, env.pool, input.ID)
	bet, err := service.PlaceBet(ctx, BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000, Market: MarketWin, Selection: selection, IdempotencyKey: "void-bet"})
	if err != nil {
		t.Fatal(err)
	}
	waitRacingUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.Void(ctx, "t1", input.ID, "racer scratched"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Void(ctx, "t1", input.ID, "racer scratched"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RecoverRefunds(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if got := env.wallet.count(env.wallet.refunds, "racing:refund:"+bet.ID); got != 1 {
		t.Fatalf("refund calls = %d, want 1", got)
	}
	voided, err := service.GetBet(ctx, "t1", "u1", bet.ID)
	if err != nil || voided.Status != BetStatusVoided {
		t.Fatalf("voided bet = %+v, %v", voided, err)
	}
}

func TestRacingOddsSnapshotUsesExactProbabilitiesAndPrecedesSampledPositions(t *testing.T) {
	rates := make([]Racer, 6)
	for i := range rates {
		rates[i] = Racer{ID: fmt.Sprintf("racer-%d", i+1), Name: fmt.Sprintf("Racer %d", i+1), Weight: 1, Speed: 100_000}
	}
	first, err := GenerateRaceResultFromRates(bytes.NewReader(bytes.Repeat([]byte{1}, 6*8)), rates)
	if err != nil {
		t.Fatal(err)
	}
	secondRates := append([]Racer(nil), rates...)
	uniforms := make([]byte, 6*8)
	for i := 0; i < 6; i++ {
		uniforms[i*8] = byte(6 - i)
	}
	second, err := GenerateRaceResultFromRates(bytes.NewReader(uniforms), secondRates)
	if err != nil {
		t.Fatal(err)
	}
	if first.Racers[0].ID == second.Racers[0].ID {
		t.Fatal("fixture must produce different winners")
	}
	for i := range first.Racers {
		left, right := first.Racers[i], second.Racers[i]
		if left.WinOddsBps != 57_000 || left.PlaceOddsBps != 28_500 {
			t.Fatalf("equal-rate exact odds = %d/%d, want 57000/28500", left.WinOddsBps, left.PlaceOddsBps)
		}
		if left.WinOddsBps != right.WinOddsBps || left.PlaceOddsBps != right.PlaceOddsBps {
			t.Fatalf("odds changed with sampled outcome: %+v vs %+v", left, right)
		}
	}
	if _, err := GenerateRaceResultFromRates(bytes.NewReader(nil), rates); err == nil {
		t.Fatal("outcome sampling must still consume independent randomness")
	}
}

func TestRacingPlaceOddsUseExactTopTwoProbability(t *testing.T) {
	rates := make([]Racer, 6)
	for i := range rates {
		rates[i] = Racer{ID: fmt.Sprintf("racer-%d", i+1), Weight: 1, Speed: 1}
	}
	rates[0].Speed = 2
	result, err := GenerateRaceResultFromRates(bytes.NewReader(bytes.Repeat([]byte{1}, 6*8)), rates)
	if err != nil {
		t.Fatal(err)
	}
	// Rates 2:1:1:1:1:1 give P(favorite top two)=11/21 and each other
	// racer P(top two)=31/105; these probabilities sum to exactly two.
	for _, racer := range result.Racers {
		if racer.ID == "racer-1" {
			if racer.WinOddsBps != 33_250 || racer.PlaceOddsBps != 18_136 {
				t.Fatalf("favorite odds = %d/%d, want 33250/18136", racer.WinOddsBps, racer.PlaceOddsBps)
			}
		} else if racer.WinOddsBps != 66_500 || racer.PlaceOddsBps != 32_177 {
			t.Fatalf("other racer odds = %d/%d, want 66500/32177", racer.WinOddsBps, racer.PlaceOddsBps)
		}
	}
}

func TestRacingOddsDoNotApplyArtificialMinimum(t *testing.T) {
	rates := make([]Racer, 6)
	for i := range rates {
		rates[i] = Racer{ID: fmt.Sprintf("racer-%d", i+1), Weight: 1, Speed: 1}
	}
	rates[0].Speed = 1_000_000
	result, err := GenerateRaceResultFromRates(bytes.NewReader(bytes.Repeat([]byte{1}, 6*8)), rates)
	if err != nil {
		t.Fatal(err)
	}
	for _, racer := range result.Racers {
		if racer.ID == "racer-1" && (racer.WinOddsBps != 9_500 || racer.PlaceOddsBps != 9_500) {
			t.Fatalf("heavy favorite odds = %d/%d, want exact 9500/9500 without artificial floor", racer.WinOddsBps, racer.PlaceOddsBps)
		}
	}
}

func TestRacingVoidReconcilesCommittedFreezeBeforeRefund(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service, err := NewService(env.pool, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "racing-freeze-crash", TenantID: "t1", TableID: "table-1", PeriodNo: 3, RoundNo: 1, RacerCount: 6,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour)}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	var betID string
	env.wallet.onFreeze = func(reference string) error {
		var intent *time.Time
		if err := env.pool.QueryRow(ctx, `SELECT freeze_intent_at FROM racing_bets WHERE id=substr($1, 15)`, reference).Scan(&intent); err != nil {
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
		CREATE TRIGGER fail_freeze_confirmation BEFORE UPDATE OF status ON racing_bets
		FOR EACH ROW WHEN (NEW.status='placed') EXECUTE FUNCTION fail_freeze_confirmation();`); err != nil {
		t.Fatal(err)
	}
	req := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000, Market: MarketWin, Selection: "racer-1", IdempotencyKey: "freeze-crash"}
	_, err = service.PlaceBet(ctx, req)
	if err == nil {
		t.Fatal("simulated lost freeze response must fail")
	}
	if e := env.pool.QueryRow(ctx, `SELECT id FROM racing_bets WHERE tenant_id='t1' AND idempotency_key=$1`, req.IdempotencyKey).Scan(&betID); e != nil {
		t.Fatal(e)
	}
	if _, err := env.pool.Exec(ctx, `DROP TRIGGER fail_freeze_confirmation ON racing_bets`); err != nil {
		t.Fatal(err)
	}
	env.wallet.journalErr = errors.New("journal temporarily unavailable")
	if _, err := service.Void(ctx, "t1", input.ID, "operator cancellation"); err == nil {
		t.Fatal("Void must not finalize an unresolved freeze without journal reconciliation")
	}
	env.wallet.journalErr = nil
	bet, err := service.GetBet(ctx, "t1", "u1", betID)
	if err != nil {
		t.Fatal(err)
	}
	if bet.Status == BetStatusVoided && bet.RefundedAt != nil {
		t.Fatalf("committed freeze was marked refunded before journal reconciliation: %+v", bet)
	}
	if got := env.wallet.count(env.wallet.refunds, "racing:refund:"+betID); got != 0 {
		t.Fatalf("refund posted before reconciliation: %d", got)
	}
	if _, err := service.RecoverRefunds(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if got := env.wallet.count(env.wallet.refunds, "racing:refund:"+betID); got != 1 {
		t.Fatalf("reconciled refund calls = %d, want 1", got)
	}
	bet, _ = service.GetBet(ctx, "t1", "u1", betID)
	if bet.Status != BetStatusVoided || bet.RefundedAt == nil {
		t.Fatalf("reconciled bet = %+v", bet)
	}
}

func TestRacingSettlementActivatesFreezeCommittedBeforeConfirmationCrash(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service, err := NewService(env.pool, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "racing-activate-crash", TenantID: "t1", TableID: "table-1", PeriodNo: 5, RoundNo: 1, RacerCount: 6,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(50 * time.Millisecond), DrawAt: now.Add(100 * time.Millisecond)}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		CREATE FUNCTION fail_freeze_confirmation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'simulated crash before freeze confirmation'; END $$;
		CREATE TRIGGER fail_freeze_confirmation BEFORE UPDATE OF status ON racing_bets
		FOR EACH ROW WHEN (NEW.status='placed') EXECUTE FUNCTION fail_freeze_confirmation();`); err != nil {
		t.Fatal(err)
	}
	req := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000, Market: MarketWin, Selection: "racer-1", IdempotencyKey: "activate-crash"}
	if _, err := service.PlaceBet(ctx, req); err == nil {
		t.Fatal("simulated confirmation crash must fail PlaceBet")
	}
	if _, err := env.pool.Exec(ctx, `DROP TRIGGER fail_freeze_confirmation ON racing_bets`); err != nil {
		t.Fatal(err)
	}
	waitRacingUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.CloseBetting(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	waitRacingUntil(t, input.DrawAt.Add(20*time.Millisecond))
	if _, err := service.Reveal(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	stats, err := service.SettleRound(ctx, "t1", input.ID)
	if err != nil || stats.Settled != 1 {
		t.Fatalf("SettleRound after confirmation crash = %+v, %v", stats, err)
	}
	var status string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM racing_bets WHERE idempotency_key=$1`, req.IdempotencyKey).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != BetStatusSettled {
		t.Fatalf("recovered bet status = %s, want settled", status)
	}
}

func TestRacingInsufficientFundsDoNotBlockSettlement(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service, err := NewService(env.pool, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "racing-dos", TenantID: "t1", TableID: "table-1", PeriodNo: 4, RoundNo: 1, RacerCount: 6,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Second), DrawAt: now.Add(2 * time.Second)}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	env.wallet.freezeErr = errors.New("insufficient available balance")
	failedReq := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000, Market: MarketWin, Selection: "racer-1", IdempotencyKey: "failed-1"}
	if _, err := service.PlaceBet(ctx, failedReq); err == nil {
		t.Fatal("insufficient funds must reject the bet")
	}
	var failedID string
	if err := env.pool.QueryRow(ctx, `SELECT id FROM racing_bets WHERE idempotency_key='failed-1'`).Scan(&failedID); err != nil {
		t.Fatal(err)
	}
	// A different key must not leave another blocking pending row.
	failedReq.IdempotencyKey = "failed-2"
	if _, err := service.PlaceBet(ctx, failedReq); err == nil {
		t.Fatal("second insufficient-funds bet must be rejected")
	}
	env.wallet.freezeErr = nil
	goodReq := failedReq
	goodReq.IdempotencyKey = "good"
	good, err := service.PlaceBet(ctx, goodReq)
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
	waitRacingUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.CloseBetting(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	waitRacingUntil(t, input.DrawAt.Add(20*time.Millisecond))
	if _, err := service.Reveal(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	stats, err := service.SettleRound(ctx, "t1", input.ID)
	if err != nil || stats.Settled != 1 {
		t.Fatalf("SettleRound with rejected bets = %+v, %v", stats, err)
	}
	if got := env.wallet.count(env.wallet.settles, "racing:settle:"+good.ID); got != 1 {
		t.Fatalf("valid bet settle calls = %d, want 1", got)
	}
}

// Removing the draw lock around wallet settlement lets Void mark this placed
// bet voided while Settle still pays it.
func TestConcurrentSettleAndVoidNeverPaysVoidedBet(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service, err := NewService(env.pool, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "racing-concurrent-void", TenantID: "t1", TableID: "table-1", PeriodNo: 7, RoundNo: 1, RacerCount: 6,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(50 * time.Millisecond), DrawAt: now.Add(100 * time.Millisecond)}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	bet, err := service.PlaceBet(ctx, BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000,
		Market: MarketWin, Selection: sealedWinner(t, env.pool, input.ID), IdempotencyKey: "concurrent"})
	if err != nil {
		t.Fatal(err)
	}
	waitRacingUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.CloseBetting(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	waitRacingUntil(t, input.DrawAt.Add(20*time.Millisecond))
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
	if count := env.wallet.count(env.wallet.refunds, "racing:refund:"+bet.ID); count != 0 {
		t.Fatalf("settled bet was refunded %d times", count)
	}
}

// Freeze compensation and an idempotent activation retry must claim the same
// pending row atomically; a placed bet must never carry refunded_at.
func TestConcurrentFreezeCompensationAndActivationAreMutuallyExclusive(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service, err := NewService(env.pool, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "racing-concurrent-compensation", TenantID: "t1", TableID: "table-1", PeriodNo: 8, RoundNo: 1, RacerCount: 6,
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
		env.wallet.posted["racing:freeze:pending"] = true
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
	req := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000,
		Market: MarketWin, Selection: "racer-1", IdempotencyKey: "compensation"}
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
	if err := env.pool.QueryRow(ctx, `SELECT id FROM racing_bets WHERE idempotency_key=$1`, req.IdempotencyKey).Scan(&betID); err != nil {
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
	refunds := env.wallet.count(env.wallet.refunds, "racing:refund:"+betID)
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
	env := setupRacing(t)
	ctx := context.Background()
	service, err := NewService(env.pool, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "racing-partial-settlement", TenantID: "t1", TableID: "table-1", PeriodNo: 9, RoundNo: 1, RacerCount: 6,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Second), DrawAt: now.Add(2 * time.Second)}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		CREATE FUNCTION fail_freeze_confirmation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'simulated crash before freeze confirmation'; END $$;
		CREATE TRIGGER fail_freeze_confirmation BEFORE UPDATE OF status ON racing_bets
		FOR EACH ROW WHEN (NEW.status='placed') EXECUTE FUNCTION fail_freeze_confirmation();`); err != nil {
		t.Fatal(err)
	}
	req := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000,
		Market: MarketWin, Selection: "racer-1", IdempotencyKey: "pending"}
	if _, err := service.PlaceBet(ctx, req); err == nil {
		t.Fatal("simulated confirmation crash must fail PlaceBet")
	}
	if _, err := env.pool.Exec(ctx, `DROP TRIGGER fail_freeze_confirmation ON racing_bets`); err != nil {
		t.Fatal(err)
	}
	var pendingID string
	if err := env.pool.QueryRow(ctx, `SELECT id FROM racing_bets WHERE idempotency_key='pending'`).Scan(&pendingID); err != nil {
		t.Fatal(err)
	}
	req.IdempotencyKey = "placed"
	if _, err := service.PlaceBet(ctx, req); err != nil {
		var status string
		var closesAt, dbNow time.Time
		_ = env.pool.QueryRow(ctx, `SELECT status, betting_closes_at, clock_timestamp() FROM draws WHERE id=$1`, input.ID).Scan(&status, &closesAt, &dbNow)
		t.Fatalf("PlaceBet placed after %v: %v (draw=%s closes=%s dbNow=%s)", time.Since(now), err, status, closesAt, dbNow)
	}
	waitRacingUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.CloseBetting(ctx, "t1", input.ID); err != nil {
		t.Fatal(err)
	}
	waitRacingUntil(t, input.DrawAt.Add(20*time.Millisecond))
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
	refunds := env.wallet.count(env.wallet.refunds, "racing:refund:"+pendingID)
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
	env := setupRacing(t)
	service, err := NewService(env.pool, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	input := CreateRoundInput{ID: "racing-refund-claim-crash", TenantID: "t1", TableID: "table-1", PeriodNo: 10, RoundNo: 1, RacerCount: 6,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour)}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		CREATE FUNCTION fail_freeze_confirmation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'simulated crash before freeze confirmation'; END $$;
		CREATE TRIGGER fail_freeze_confirmation BEFORE UPDATE OF status ON racing_bets
		FOR EACH ROW WHEN (NEW.status='placed') EXECUTE FUNCTION fail_freeze_confirmation();`); err != nil {
		t.Fatal(err)
	}
	req := BetRequest{TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000,
		Market: MarketWin, Selection: "racer-1", IdempotencyKey: "claim-crash"}
	if _, err := service.PlaceBet(ctx, req); err == nil {
		t.Fatal("simulated confirmation crash must fail PlaceBet")
	}
	if _, err := env.pool.Exec(ctx, `DROP TRIGGER fail_freeze_confirmation ON racing_bets`); err != nil {
		t.Fatal(err)
	}
	var betID string
	if err := env.pool.QueryRow(ctx, `SELECT id FROM racing_bets WHERE idempotency_key=$1`, req.IdempotencyKey).Scan(&betID); err != nil {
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
	if got := env.wallet.count(env.wallet.refunds, "racing:refund:"+betID); got != 1 {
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

func TestRacingRejectsAviatorDrawsWithoutMovingMoney(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service, err := NewService(env.pool, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	result, err := GenerateRaceResult(bytes.NewReader(bytes.Repeat([]byte{1}, 6*2*8+6*8)), 6)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	createAviatorDraw := func(id string, period int64, opens, closes, drawsAt time.Time) {
		t.Helper()
		if _, err := env.draws.CreateDraw(ctx, draw.CreateDrawInput{
			ID: id, TenantID: "t1", GameID: "aviator", TableID: "table-1", PeriodNo: period, RoundNo: 1,
			Result: string(payload), BettingOpensAt: opens, BettingClosesAt: closes, DrawAt: drawsAt,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := env.draws.Commit(ctx, "t1", id); err != nil {
			t.Fatal(err)
		}
	}
	createAviatorDraw("aviator-open", 1, now.Add(-time.Second), now.Add(time.Hour), now.Add(2*time.Hour))
	createAviatorDraw("aviator-reveal", 2, now.Add(-2*time.Second), now.Add(-time.Second), now.Add(-500*time.Millisecond))

	assertNotFound := func(t *testing.T, err error) {
		t.Helper()
		if !errors.Is(err, ErrRoundNotFound) {
			t.Fatalf("cross-game error = %v, want ErrRoundNotFound", err)
		}
	}
	t.Run("get and create", func(t *testing.T) {
		_, err := service.GetRound(ctx, "t1", "aviator-open")
		assertNotFound(t, err)
		_, err = service.CreateRound(ctx, CreateRoundInput{
			ID: "aviator-open", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1, RacerCount: 6,
			BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
		})
		if err == nil {
			t.Fatal("CreateRound accepted an aviator draw")
		}
	})
	t.Run("bet", func(t *testing.T) {
		_, err := service.PlaceBet(ctx, BetRequest{
			TenantID: "t1", UserID: "u1", RoundID: "aviator-open", Currency: "CNY", StakeMinor: 5_000,
			Market: MarketWin, Selection: "racer-1", IdempotencyKey: "cross-game",
		})
		assertNotFound(t, err)
	})
	t.Run("close", func(t *testing.T) {
		_, err := service.CloseBetting(ctx, "t1", "aviator-open")
		assertNotFound(t, err)
	})
	t.Run("void", func(t *testing.T) {
		_, err := service.Void(ctx, "t1", "aviator-open", "cross-game cancellation")
		assertNotFound(t, err)
	})
	if _, err := env.draws.CloseBetting(ctx, "t1", "aviator-reveal"); err != nil {
		t.Fatal(err)
	}
	t.Run("reveal", func(t *testing.T) {
		_, err := service.Reveal(ctx, "t1", "aviator-reveal")
		assertNotFound(t, err)
	})
	if _, err := env.draws.Reveal(ctx, "t1", "aviator-reveal"); err != nil {
		t.Fatal(err)
	}
	t.Run("settle", func(t *testing.T) {
		_, err := service.SettleRound(ctx, "t1", "aviator-reveal")
		assertNotFound(t, err)
	})

	for id, want := range map[string]draw.Status{"aviator-open": draw.StatusBettingOpen, "aviator-reveal": draw.StatusResultPublished} {
		item, err := env.draws.GetDraw(ctx, "t1", id)
		if err != nil || item.Status != want {
			t.Fatalf("cross-game draw %s = %+v, %v; want status %s", id, item, err, want)
		}
	}
	var bets int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM racing_bets`).Scan(&bets); err != nil || bets != 0 {
		t.Fatalf("cross-game bets = %d, %v", bets, err)
	}
	if len(env.wallet.freezes) != 0 || len(env.wallet.settles) != 0 || len(env.wallet.refunds) != 0 {
		t.Fatalf("wallet moved money: freezes=%v settles=%v refunds=%v", env.wallet.freezes, env.wallet.settles, env.wallet.refunds)
	}
}

func TestRacingPlaceBetUsesPostLockTimeAfterDeadline(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service, err := NewService(env.pool, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "racing-lock-deadline", TenantID: "t1", TableID: "table-1", PeriodNo: 20, RoundNo: 1, RacerCount: 6,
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
			TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 5_000,
			Market: MarketWin, Selection: "racer-1", IdempotencyKey: "late-lock",
		})
		done <- err
	}()
	awaitRacingDrawLockWait(t, env.pool)
	waitRacingUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrBettingClosed) {
		t.Fatalf("PlaceBet after lock wait = %v, want ErrBettingClosed", err)
	}
	var bets int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM racing_bets`).Scan(&bets); err != nil || bets != 0 {
		t.Fatalf("late locked bet rows = %d, %v", bets, err)
	}
	if len(env.wallet.freezes) != 0 || len(env.wallet.settles) != 0 || len(env.wallet.refunds) != 0 {
		t.Fatal("late locked bet moved money")
	}
}

func TestRacingCreateRoundCommitCrashRollsBackAndRetryContinues(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service, err := NewService(env.pool, env.wallet, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "racing-create-crash", TenantID: "t1", TableID: "table-1", PeriodNo: 21, RoundNo: 1, RacerCount: 6,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
	}
	if _, err := env.pool.Exec(ctx, `
		CREATE FUNCTION fail_racing_draw_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'simulated crash before draw commit'; END $$;
		CREATE TRIGGER fail_racing_draw_commit BEFORE UPDATE OF status ON draws
		FOR EACH ROW WHEN (NEW.status='betting_open') EXECUTE FUNCTION fail_racing_draw_commit();`); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateRound(ctx, input); err == nil {
		t.Fatal("simulated commit crash must fail CreateRound")
	}
	if _, err := env.pool.Exec(ctx, `DROP TRIGGER fail_racing_draw_commit ON draws`); err != nil {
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
	var draws, odds int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM draws WHERE id=$1`, input.ID).Scan(&draws); err != nil || draws != 1 {
		t.Fatalf("draw rows after retry = %d, %v", draws, err)
	}
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM racing_odds WHERE draw_id=$1`, input.ID).Scan(&odds); err != nil || odds != 6 {
		t.Fatalf("odds rows after retry = %d, %v", odds, err)
	}
}

func awaitRacingDrawLockWait(t *testing.T, pool *pgxpool.Pool) {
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

func sealedWinner(t *testing.T, pool *pgxpool.Pool, drawID string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL draw.vault_access='on'`); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := tx.QueryRow(ctx, `SELECT result FROM draw_results WHERE draw_id=$1`, drawID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var result RaceResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	for _, racer := range result.Racers {
		if racer.Position == 1 {
			return racer.ID
		}
	}
	t.Fatal("race result has no winner")
	return ""
}

func TestRacingPlaceBetEnforcesOperationalSwitch(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	rates := bytes.Repeat([]byte{1}, 8*2*8)
	service, err := NewServiceWithRandom(env.pool, env.wallet,
		bytes.NewReader(append(rates, bytes.Repeat([]byte{2}, 8*8)...)), WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "racing-switch", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(400 * time.Millisecond), DrawAt: now.Add(800 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	place := func(key string) (Bet, error) {
		return service.PlaceBet(ctx, BetRequest{
			TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 10_000,
			Market: MarketWin, Selection: "racer-1", IdempotencyKey: key,
		})
	}
	if _, err := place("switch-on"); err != nil {
		t.Fatalf("bet while the switch is on: %v", err)
	}
	unconfigured, err := NewService(env.pool, env.wallet)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unconfigured.PlaceBet(ctx, BetRequest{
		TenantID: "t1", UserID: "u2", RoundID: input.ID, Currency: "CNY", StakeMinor: 1_000,
		Market: MarketWin, Selection: "racer-2", IdempotencyKey: "switch-no-catalog",
	}); !errors.Is(err, ErrGameCatalogNotConfigured) {
		t.Fatalf("bet without a catalog = %v, want ErrGameCatalogNotConfigured", err)
	}

	if _, err := env.catalog.SetAccepting(ctx, "t1", GameID, false, "ops-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := place("switch-off"); !errors.Is(err, gamecatalog.ErrNotAccepting) {
		t.Fatalf("bet after accepting_bets=false = %v, want ErrNotAccepting", err)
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

	// Only new stakes are gated: close, reveal, and settle must still run while
	// the game is switched off, or the switch would strand placed payouts.
	if _, err := env.catalog.SetAccepting(ctx, "t1", GameID, false, "ops-1"); err != nil {
		t.Fatal(err)
	}
	waitRacingUntil(t, input.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.CloseBetting(ctx, "t1", input.ID); err != nil {
		t.Fatalf("CloseBetting after switch off: %v", err)
	}
	waitRacingUntil(t, input.DrawAt.Add(20*time.Millisecond))
	if _, err := service.Reveal(ctx, "t1", input.ID); err != nil {
		t.Fatalf("Reveal after switch off: %v", err)
	}
	stats, err := service.SettleRound(ctx, "t1", input.ID)
	if err != nil || stats.Settled != 2 {
		t.Fatalf("SettleRound after switch off = %+v, %v", stats, err)
	}
}

// TestRacingPlaceBetWaitsForAnInFlightSwitchChange pins the serialization: an
// operator transaction holding the catalog row makes the bet wait, and the bet
// then honors the committed switch, so closing the game can never leak one more
// stake that was racing the toggle.
func TestRacingPlaceBetWaitsForAnInFlightSwitchChange(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	rates := bytes.Repeat([]byte{1}, 8*2*8)
	service, err := NewServiceWithRandom(env.pool, env.wallet,
		bytes.NewReader(append(rates, bytes.Repeat([]byte{2}, 8*8)...)), WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "racing-switch-lock", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1, RacerCount: 8,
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
			TenantID: "t1", UserID: "u1", RoundID: input.ID, Currency: "CNY", StakeMinor: 10_000,
			Market: MarketWin, Selection: "racer-1", IdempotencyKey: "locked-switch",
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
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM racing_bets WHERE round_id=$1`, input.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("bets persisted across a concurrent switch close = %d, want 0", count)
	}
}

func waitRacingUntil(t *testing.T, at time.Time) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(at) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", at)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
