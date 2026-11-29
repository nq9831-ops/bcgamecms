package racing

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"bcgame/internal/draw"
	"bcgame/internal/gamecatalog"
)

// otherGameID is aviator.GameID, spelled out so the racing test package never
// depends on the aviator kernel.
const otherGameID = "aviator"

// evenRandom keeps every racer's speed and weight identical, so the sealed odds
// are the same for the whole field and the payout assertions do not depend on
// which random favourite was drawn. It never runs out of bytes.
type evenRandom struct{ pos int }

func (r *evenRandom) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 1
		r.pos++
	}
	return len(p), nil
}

func (e *racingTestEnv) service(t *testing.T) *Service {
	t.Helper()
	service, err := NewServiceWithRandom(e.pool, e.wallet, &evenRandom{}, WithGameCatalog(e.catalog))
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func (e *racingTestEnv) serviceWithoutCatalog(t *testing.T) *Service {
	t.Helper()
	service, err := NewServiceWithRandom(e.pool, e.wallet, &evenRandom{})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func placeRacingBet(t *testing.T, service *Service, roundID, market, selection, userID, key string) Bet {
	t.Helper()
	bet, err := service.PlaceBet(context.Background(), BetRequest{
		TenantID: "t1", UserID: userID, RoundID: roundID, Currency: "CNY",
		StakeMinor: 10_000, Market: market, Selection: selection, IdempotencyKey: key,
	})
	if err != nil {
		t.Fatalf("PlaceBet %s: %v", key, err)
	}
	return bet
}

// sealedPlacing returns the winner and a racer that finished outside the placings.
func (e *racingTestEnv) sealedPlacing(t *testing.T, drawID string) (string, string) {
	t.Helper()
	ctx := context.Background()
	tx, err := e.pool.Begin(ctx)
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
	winner, outsider := "", ""
	for _, racer := range result.Racers {
		if racer.Position == 1 {
			winner = racer.ID
		}
		if racer.Position > PlaceCount {
			outsider = racer.ID
		}
	}
	if winner == "" || outsider == "" {
		t.Fatalf("race result has no winner or outsider: %+v", result.Racers)
	}
	return winner, outsider
}

func racingSettleCalls(wallet *testWallet, betID string) int {
	return wallet.count(wallet.settles, "racing:settle:"+betID)
}

func racingRefundCalls(wallet *testWallet, betID string) int {
	return wallet.count(wallet.refunds, "racing:refund:"+betID)
}

func (w *testWallet) resetSettles() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.settles = map[string]int{}
}

func (w *testWallet) resetRefunds() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refunds = map[string]int{}
}

func (e *racingTestEnv) drawStatus(t *testing.T, tenantID, roundID string) string {
	t.Helper()
	var status string
	if err := e.pool.QueryRow(context.Background(),
		`SELECT status FROM draws WHERE tenant_id=$1 AND id=$2`, tenantID, roundID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func (e *racingTestEnv) betRow(t *testing.T, betID string) (status string, refunded bool) {
	t.Helper()
	if err := e.pool.QueryRow(context.Background(),
		`SELECT status, refunded_at IS NOT NULL FROM racing_bets WHERE id=$1`, betID).Scan(&status, &refunded); err != nil {
		t.Fatal(err)
	}
	return status, refunded
}

func (e *racingTestEnv) drawCount(t *testing.T, gameID string) int {
	t.Helper()
	var count int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM draws WHERE game_id=$1`, gameID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// TestAdvanceDueRoundsSettlesDueRoundsAndLeavesFutureRounds is the core contract
// for a multi-racer, multi-market game: every due round is closed, published and
// settled for its whole bet book in one pass, undue rounds stay untouched and no
// round is ever created.
func TestAdvanceDueRoundsSettlesDueRoundsAndLeavesFutureRounds(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service := env.service(t)
	now := time.Now().UTC()

	due := CreateRoundInput{
		ID: "race-adv-due", TenantID: "t1", TableID: "table-adv", PeriodNo: 9001, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: now, BettingClosesAt: now.Add(250 * time.Millisecond), DrawAt: now.Add(700 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, due); err != nil {
		t.Fatal(err)
	}
	winner, outsider := env.sealedPlacing(t, due.ID)
	winBet := placeRacingBet(t, service, due.ID, MarketWin, winner, "u-win", "race-due-win")
	loseBet := placeRacingBet(t, service, due.ID, MarketWin, outsider, "u-lose", "race-due-lose")
	placeBet := placeRacingBet(t, service, due.ID, MarketPlace, winner, "u-place", "race-due-place")

	partial := CreateRoundInput{
		ID: "race-adv-closed", TenantID: "t1", TableID: "table-adv", PeriodNo: 9002, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: now, BettingClosesAt: now.Add(200 * time.Millisecond), DrawAt: now.Add(700 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, partial); err != nil {
		t.Fatal(err)
	}
	partialWinner, _ := env.sealedPlacing(t, partial.ID)
	closedBet := placeRacingBet(t, service, partial.ID, MarketWin, partialWinner, "u-partial", "race-closed-bet")

	future := CreateRoundInput{
		ID: "race-adv-future", TenantID: "t1", TableID: "table-adv", PeriodNo: 9003, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: now, BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
	}
	if _, err := service.CreateRound(ctx, future); err != nil {
		t.Fatal(err)
	}
	futureBet := placeRacingBet(t, service, future.ID, MarketWin, winner, "u-future", "race-future-bet")

	voided := CreateRoundInput{
		ID: "race-adv-void", TenantID: "t1", TableID: "table-adv", PeriodNo: 9004, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: now, BettingClosesAt: now.Add(200 * time.Millisecond), DrawAt: now.Add(700 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, voided); err != nil {
		t.Fatal(err)
	}
	placeRacingBet(t, service, voided.ID, MarketWin, winner, "u-void", "race-void-bet")
	if _, err := service.Void(ctx, "t1", voided.ID, "operator cancellation"); err != nil {
		t.Fatal(err)
	}

	if _, err := env.pool.Exec(ctx, `
		INSERT INTO draws (id, tenant_id, game_id, table_id, period_no, round_no, status, commitment,
		                   betting_opens_at, betting_closes_at, draw_at)
		VALUES ('race-adv-other', 't1', $1, 'table-other', 1, 1, 'betting_open', $2,
		        now() - interval '1 hour', now() - interval '30 minutes', now() - interval '10 minutes')`,
		otherGameID, hex64()); err != nil {
		t.Fatal(err)
	}

	waitRacingUntil(t, partial.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.CloseBetting(ctx, "t1", partial.ID); err != nil {
		t.Fatalf("CloseBetting: %v", err)
	}
	waitRacingUntil(t, due.DrawAt.Add(30*time.Millisecond))
	drawsBefore := env.drawCount(t, GameID)

	stats, err := service.AdvanceDueRounds(ctx, "t1", 50)
	if err != nil {
		t.Fatalf("AdvanceDueRounds: %v", err)
	}
	if stats.Scanned != 2 || stats.Closed != 1 || stats.Revealed != 2 || stats.Settled != 2 || stats.Failed != 0 || stats.Skipped != 0 {
		t.Fatalf("advance stats = %+v, want scanned 2 closed 1 revealed 2 settled 2 failed 0 skipped 0", stats)
	}
	if stats.BetsSettled != 4 {
		t.Fatalf("bets settled = %d, want 4 across both markets", stats.BetsSettled)
	}
	if stats.PayoutMinor <= 0 {
		t.Fatalf("payout minor = %d, want the winning payouts", stats.PayoutMinor)
	}
	for _, roundID := range []string{due.ID, partial.ID} {
		if got := env.drawStatus(t, "t1", roundID); got != string(draw.StatusSettled) {
			t.Fatalf("round %s status = %s, want %s", roundID, got, draw.StatusSettled)
		}
	}
	if got := env.drawStatus(t, "t1", future.ID); got != string(draw.StatusBettingOpen) {
		t.Fatalf("undue round status = %s, want %s", got, draw.StatusBettingOpen)
	}
	if got := env.drawStatus(t, "t1", "race-adv-other"); got != string(draw.StatusBettingOpen) {
		t.Fatalf("other game draw status = %s, want %s", got, draw.StatusBettingOpen)
	}
	if got := env.drawStatus(t, "t1", voided.ID); got != string(draw.StatusVoided) {
		t.Fatalf("voided round status = %s, want %s", got, draw.StatusVoided)
	}
	if got := env.drawCount(t, GameID); got != drawsBefore {
		t.Fatalf("draw rows = %d, want the unchanged %d: batch advance must never create rounds", got, drawsBefore)
	}
	// Every bet of the round book settled exactly once, win and losing alike.
	for _, betID := range []string{winBet.ID, loseBet.ID, placeBet.ID, closedBet.ID} {
		if got := racingSettleCalls(env.wallet, betID); got != 1 {
			t.Fatalf("settle calls for %s = %d, want 1", betID, got)
		}
		if status, _ := env.betRow(t, betID); status != BetStatusSettled {
			t.Fatalf("bet %s status = %s, want %s", betID, status, BetStatusSettled)
		}
	}
	if got := racingSettleCalls(env.wallet, futureBet.ID); got != 0 {
		t.Fatalf("undue bet %s settled %d times, want 0", futureBet.ID, got)
	}

	env.wallet.resetSettles()
	replay, err := service.AdvanceDueRounds(ctx, "t1", 50)
	if err != nil {
		t.Fatalf("AdvanceDueRounds replay: %v", err)
	}
	if replay.Scanned != 0 || replay.Settled != 0 || replay.PayoutMinor != 0 {
		t.Fatalf("replay stats = %+v, want an empty pass", replay)
	}
	for _, betID := range []string{winBet.ID, loseBet.ID, placeBet.ID, closedBet.ID} {
		if got := racingSettleCalls(env.wallet, betID); got != 0 {
			t.Fatalf("replay re-settled %s %d times, want 0", betID, got)
		}
	}
}

// TestAdvanceDueRoundsPaysOutWhenTheSwitchIsClosed pins the designed asymmetry:
// a closed game refuses new stakes but still settles what players already won.
func TestAdvanceDueRoundsPaysOutWhenTheSwitchIsClosed(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service := env.service(t)
	now := time.Now().UTC()

	closedGame := CreateRoundInput{
		ID: "race-adv-off", TenantID: "t1", TableID: "table-off", PeriodNo: 9010, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: now, BettingClosesAt: now.Add(250 * time.Millisecond), DrawAt: now.Add(700 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, closedGame); err != nil {
		t.Fatal(err)
	}
	winner, _ := env.sealedPlacing(t, closedGame.ID)
	bet := placeRacingBet(t, service, closedGame.ID, MarketWin, winner, "u1", "race-off-bet")

	if _, err := env.catalog.SetAccepting(ctx, "t1", GameID, false, "ops-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.PlaceBet(ctx, BetRequest{
		TenantID: "t1", UserID: "u2", RoundID: closedGame.ID, Currency: "CNY", StakeMinor: 1_000,
		Market: MarketWin, Selection: winner, IdempotencyKey: "race-off-late",
	}); !errors.Is(err, gamecatalog.ErrNotAccepting) {
		t.Fatalf("bet with the switch off = %v, want ErrNotAccepting", err)
	}

	waitRacingUntil(t, closedGame.DrawAt.Add(30*time.Millisecond))
	stats, err := service.AdvanceDueRounds(ctx, "t1", 50)
	if err != nil {
		t.Fatalf("AdvanceDueRounds with the switch off: %v", err)
	}
	if stats.Settled != 1 || racingSettleCalls(env.wallet, bet.ID) != 1 || stats.PayoutMinor <= 0 {
		t.Fatalf("switched-off settle = %+v with %d settle calls, want one settled round and a payout",
			stats, racingSettleCalls(env.wallet, bet.ID))
	}
	if got := env.drawStatus(t, "t1", closedGame.ID); got != string(draw.StatusSettled) {
		t.Fatalf("switched-off round status = %s, want %s", got, draw.StatusSettled)
	}
	if _, err := env.catalog.SetAccepting(ctx, "t1", GameID, true, "ops-1"); err != nil {
		t.Fatal(err)
	}

	bare := env.serviceWithoutCatalog(t)
	bareNow := time.Now().UTC()
	open := CreateRoundInput{
		ID: "race-adv-nocat", TenantID: "t1", TableID: "table-nocat", PeriodNo: 9011, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: bareNow, BettingClosesAt: bareNow.Add(250 * time.Millisecond), DrawAt: bareNow.Add(700 * time.Millisecond),
	}
	if _, err := bare.CreateRound(ctx, open); err != nil {
		t.Fatal(err)
	}
	if _, err := bare.PlaceBet(ctx, BetRequest{
		TenantID: "t1", UserID: "u3", RoundID: open.ID, Currency: "CNY", StakeMinor: 1_000,
		Market: MarketWin, Selection: "racer-1", IdempotencyKey: "race-nocat-bet",
	}); !errors.Is(err, ErrGameCatalogNotConfigured) {
		t.Fatalf("bet without a catalog = %v, want ErrGameCatalogNotConfigured", err)
	}
	waitRacingUntil(t, open.DrawAt.Add(30*time.Millisecond))
	stats, err = bare.AdvanceDueRounds(ctx, "t1", 50)
	if err != nil {
		t.Fatalf("AdvanceDueRounds without a catalog: %v", err)
	}
	if stats.Scanned != 1 || stats.Settled != 1 {
		t.Fatalf("catalog-less advance stats = %+v, want the round advanced", stats)
	}
}

// TestAdvanceDueRoundsContinuesAfterAFailingRound proves one broken round never
// aborts the batch.
func TestAdvanceDueRoundsContinuesAfterAFailingRound(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service := env.service(t)
	now := time.Now().UTC()

	broken := CreateRoundInput{
		ID: "race-adv-broken", TenantID: "t1", TableID: "table-broken", PeriodNo: 9020, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: now, BettingClosesAt: now.Add(200 * time.Millisecond), DrawAt: now.Add(400 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, broken); err != nil {
		t.Fatal(err)
	}
	healthy := CreateRoundInput{
		ID: "race-adv-healthy", TenantID: "t1", TableID: "table-broken", PeriodNo: 9021, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: now, BettingClosesAt: now.Add(250 * time.Millisecond), DrawAt: now.Add(400 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, healthy); err != nil {
		t.Fatal(err)
	}
	healthyWinner, _ := env.sealedPlacing(t, healthy.ID)
	bet := placeRacingBet(t, service, healthy.ID, MarketWin, healthyWinner, "u1", "race-healthy-bet")

	waitRacingUntil(t, healthy.DrawAt.Add(30*time.Millisecond))
	if _, err := env.pool.Exec(ctx, `UPDATE draws SET status='draw_pending' WHERE tenant_id=$1 AND id=$2`, "t1", broken.ID); err != nil {
		t.Fatal(err)
	}

	stats, err := service.AdvanceDueRounds(ctx, "t1", 50)
	if err == nil || !errors.Is(err, draw.ErrInvalidTransition) {
		t.Fatalf("advance error = %v, want draw.ErrInvalidTransition", err)
	}
	if stats.Scanned != 2 || stats.Closed != 1 || stats.Failed != 1 || stats.Settled != 1 {
		t.Fatalf("advance stats = %+v, want scanned 2 closed 1 failed 1 settled 1", stats)
	}
	if got := env.drawStatus(t, "t1", healthy.ID); got != string(draw.StatusSettled) {
		t.Fatalf("healthy round status = %s, want %s", got, draw.StatusSettled)
	}
	if got := env.drawStatus(t, "t1", broken.ID); got != string(draw.StatusDrawPending) {
		t.Fatalf("broken round status = %s, want %s", got, draw.StatusDrawPending)
	}
	if got := racingSettleCalls(env.wallet, bet.ID); got != 1 {
		t.Fatalf("healthy bet settle calls = %d, want 1", got)
	}
}

// TestAdvanceDueRoundsRejectsBlankTenantAndClampsLimit keeps the tenant scope and
// the bounded-work guard explicit.
func TestAdvanceDueRoundsRejectsBlankTenantAndClampsLimit(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service := env.service(t)
	if stats, err := service.AdvanceDueRounds(ctx, "  ", 10); !errors.Is(err, ErrInvalidInput) || stats.Scanned != 0 {
		t.Fatalf("blank tenant stats %+v error %v, want ErrInvalidInput and an empty pass", stats, err)
	}

	if _, err := env.pool.Exec(ctx, `
		INSERT INTO draws (id, tenant_id, game_id, table_id, period_no, round_no, status, commitment,
		                   betting_opens_at, betting_closes_at, draw_at)
		SELECT 'race-adv-clamp-'||g, 't1', $1, 'table-clamp', 9030, g, 'betting_open', $2,
		       now() - interval '1 hour', now() - interval '30 minutes', now() - interval '10 minutes'
		FROM generate_series(1, $3) AS g`, GameID, hex64(), advanceLimitMax+1); err != nil {
		t.Fatal(err)
	}
	stats, err := service.AdvanceDueRounds(ctx, "t1", advanceLimitMax*50)
	if err == nil {
		t.Fatal("clamped pass reported no failures")
	}
	if stats.Scanned != advanceLimitMax {
		t.Fatalf("scanned = %d, want the %d round clamp", stats.Scanned, advanceLimitMax)
	}
	var stillOpen int
	if err := env.pool.QueryRow(ctx, `
		SELECT count(*) FROM draws WHERE tenant_id='t1' AND game_id=$1 AND status='betting_open'`, GameID).Scan(&stillOpen); err != nil {
		t.Fatal(err)
	}
	if stillOpen != 1 {
		t.Fatalf("rounds left open = %d, want exactly one beyond the limit", stillOpen)
	}
	defaults, err := service.AdvanceDueRounds(ctx, "t1", 0)
	if err == nil {
		t.Fatal("default-limit pass reported no failures")
	}
	if defaults.Scanned != advanceLimitDefault {
		t.Fatalf("default limit scanned %d, want the %d round default", defaults.Scanned, advanceLimitDefault)
	}
}

// TestConcurrentAdvanceDueRoundsSettlesEachBetOnce runs two scheduler instances
// over one multi-market race: the settle step is atomic per round, so no racer's
// book is ever paid twice even under real PostgreSQL contention.
func TestConcurrentAdvanceDueRoundsSettlesEachBetOnce(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service := env.service(t)
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "race-adv-race", TenantID: "t1", TableID: "table-race", PeriodNo: 9040, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: now, BettingClosesAt: now.Add(250 * time.Millisecond), DrawAt: now.Add(700 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	winner, outsider := env.sealedPlacing(t, input.ID)
	winBet := placeRacingBet(t, service, input.ID, MarketWin, winner, "u-win", "race-race-win")
	loseBet := placeRacingBet(t, service, input.ID, MarketWin, outsider, "u-lose", "race-race-lose")
	placeBet := placeRacingBet(t, service, input.ID, MarketPlace, winner, "u-place", "race-race-place")

	waitRacingUntil(t, input.DrawAt.Add(30*time.Millisecond))
	var wg sync.WaitGroup
	stats := make([]AdvanceStats, 2)
	errs := make([]error, 2)
	for i := range stats {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			stats[i], errs[i] = service.AdvanceDueRounds(ctx, "t1", 50)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent advance %d: %v", i, err)
		}
	}
	if got := stats[0].BetsSettled + stats[1].BetsSettled; got != 3 {
		t.Fatalf("bets settled across instances = %d, want the whole book of 3 once: %+v %+v", got, stats[0], stats[1])
	}
	// Exactly one pass performed the settlement work for the round book; the other
	// found the round not yet due or already terminal.
	if (stats[0].BetsSettled > 0) == (stats[1].BetsSettled > 0) {
		t.Fatalf("both instances claimed the race book: %+v %+v", stats[0], stats[1])
	}
	for _, betID := range []string{winBet.ID, loseBet.ID, placeBet.ID} {
		if got := racingSettleCalls(env.wallet, betID); got != 1 {
			t.Fatalf("settle calls for %s = %d, want exactly 1 across concurrent passes", betID, got)
		}
	}
}

// TestRecoverRefundsDrainsCrashLeftoverRefundsOnce proves the recovery port the
// void path relies on for a whole race book.
func TestRecoverRefundsDrainsCrashLeftoverRefundsOnce(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	service := env.service(t)
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "race-adv-refund", TenantID: "t1", TableID: "table-refund", PeriodNo: 9050, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: now, BettingClosesAt: now.Add(time.Minute), DrawAt: now.Add(time.Hour),
	}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	winner, outsider := env.sealedPlacing(t, input.ID)
	winBet := placeRacingBet(t, service, input.ID, MarketWin, winner, "u1", "race-refund-win")
	placeBet := placeRacingBet(t, service, input.ID, MarketPlace, outsider, "u2", "race-refund-place")

	// Crash window: the void state committed, then the process died before the
	// refunds were journalled.
	if _, err := env.pool.Exec(ctx, `
		UPDATE draws SET status='voided', voided_at=now(), void_reason='simulated crash' WHERE tenant_id=$1 AND id=$2`,
		"t1", input.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		UPDATE racing_bets SET status='voided', refunded_at=NULL, void_requested_at=now()
		WHERE round_id=$1`, input.ID); err != nil {
		t.Fatal(err)
	}
	env.wallet.resetRefunds()

	recovered, err := service.RecoverRefunds(ctx, 50)
	if err != nil {
		t.Fatalf("RecoverRefunds: %v", err)
	}
	if recovered < 2 {
		t.Fatalf("recovered = %d, want both stranded bets", recovered)
	}
	for _, betID := range []string{winBet.ID, placeBet.ID} {
		if got := racingRefundCalls(env.wallet, betID); got != 1 {
			t.Fatalf("refund calls for %s = %d, want 1", betID, got)
		}
		if status, refunded := env.betRow(t, betID); status != BetStatusVoided || !refunded {
			t.Fatalf("recovered bet %s status = %s refunded %v, want voided and refunded", betID, status, refunded)
		}
	}
	env.wallet.resetRefunds()
	recovered, err = service.RecoverRefunds(ctx, 50)
	if err != nil {
		t.Fatalf("RecoverRefunds replay: %v", err)
	}
	if recovered != 0 {
		t.Fatalf("replay recovered = %d, want 0", recovered)
	}
	for _, betID := range []string{winBet.ID, placeBet.ID} {
		if got := racingRefundCalls(env.wallet, betID); got != 0 {
			t.Fatalf("replay refunded %s %d times, want 0", betID, got)
		}
	}
	if _, err := service.AdvanceDueRounds(ctx, "t-absent", 10); err != nil {
		t.Fatalf("absent tenant advance: %v", err)
	}
}

func hex64() string {
	const digits = "0123456789abcdef"
	out := make([]byte, 64)
	for i := range out {
		out[i] = digits[i%16]
	}
	return string(out)
}
