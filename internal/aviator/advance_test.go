package aviator

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"bcgame/internal/draw"
	"bcgame/internal/gamecatalog"
)

// otherGameID is racing.GameID, spelled out so the aviator test package never
// depends on the racing kernel.
const otherGameID = "lucky-racing"

// crashPointReader yields a sealed 1.98x crash point on every sample (the midpoint
// sample for u = 0.5 under the inverse CDF), so cashout payouts stay predictable
// across as many rounds as a test creates.
type crashPointReader struct{ pos int }

var crashSample = func() [8]byte {
	var raw [8]byte
	binary.BigEndian.PutUint64(raw[:], (uint64(1)<<52)<<11)
	return raw
}()

func (r *crashPointReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = crashSample[r.pos%len(crashSample)]
		r.pos++
	}
	return len(p), nil
}

// resetSettles and resetRefunds clear only the recorded call counters so a later
// pass can be asserted as "moved no money" without disturbing journal state.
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

// refundRefs counts the distinct refund references recorded for one bet. A stable
// idempotency key is what turns a repeated recovery pass into a single ledger post.
func (w *testWallet) refundRefs(betID string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	prefix := "aviator:refund:" + betID
	var distinct int
	for reference := range w.refunds {
		if strings.HasPrefix(reference, prefix) {
			distinct++
		}
	}
	return distinct
}

func (e *aviatorTestEnv) service(t *testing.T) *Service {
	t.Helper()
	service, err := NewServiceWithRandom(e.pool, e.draws, e.wallet, &crashPointReader{}, WithGameCatalog(e.catalog))
	if err != nil {
		t.Fatal(err)
	}
	return service
}

// serviceWithoutCatalog is the fail-closed construction: betting is refused,
// recovery still has to work.
func (e *aviatorTestEnv) serviceWithoutCatalog(t *testing.T) *Service {
	t.Helper()
	service, err := NewServiceWithRandom(e.pool, e.draws, e.wallet, &crashPointReader{})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func placeAviatorBet(t *testing.T, service *Service, roundID, userID, key string) Bet {
	t.Helper()
	bet, err := service.PlaceBet(context.Background(), BetRequest{
		TenantID: "t1", UserID: userID, RoundID: roundID, Currency: "CNY", StakeMinor: 10_000, IdempotencyKey: key,
	})
	if err != nil {
		t.Fatalf("PlaceBet %s: %v", key, err)
	}
	return bet
}

func aviatorSettleCalls(wallet *testWallet, betID string) int {
	return wallet.count(wallet.settles, "aviator:settle:"+betID)
}

func aviatorRefundCalls(wallet *testWallet, betID string) int {
	return wallet.count(wallet.refunds, "aviator:refund:"+betID)
}

func (e *aviatorTestEnv) drawStatus(t *testing.T, tenantID, roundID string) string {
	t.Helper()
	var status string
	if err := e.pool.QueryRow(context.Background(),
		`SELECT status FROM draws WHERE tenant_id=$1 AND id=$2`, tenantID, roundID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func (e *aviatorTestEnv) betRow(t *testing.T, betID string) (status string, refunded bool) {
	t.Helper()
	if err := e.pool.QueryRow(context.Background(),
		`SELECT status, refunded_at IS NOT NULL FROM aviator_bets WHERE id=$1`, betID).Scan(&status, &refunded); err != nil {
		t.Fatal(err)
	}
	return status, refunded
}

func (e *aviatorTestEnv) drawCount(t *testing.T, gameID string) int {
	t.Helper()
	var count int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM draws WHERE game_id=$1`, gameID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// TestAdvanceDueRoundsSettlesDueRoundsAndLeavesFutureRounds is the core contract:
// every round whose window already elapsed is driven to settled in one bounded
// pass, rounds that are not due stay untouched, and no round is ever created.
func TestAdvanceDueRoundsSettlesDueRoundsAndLeavesFutureRounds(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service := env.service(t)
	now := time.Now().UTC()

	// A round still open for betting whose close and draw instants both land in
	// the near future, so the whole lifecycle runs inside the batch pass.
	due := CreateRoundInput{
		ID: "adv-due", TenantID: "t1", TableID: "table-adv", PeriodNo: 9001, RoundNo: 1,
		BettingOpensAt: now, BettingClosesAt: now.Add(250 * time.Millisecond), DrawAt: now.Add(700 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, due); err != nil {
		t.Fatal(err)
	}
	cashed := placeAviatorBet(t, service, due.ID, "u-cash", "adv-due-cash")
	if _, err := service.Cashout(ctx, "t1", "u-cash", cashed.ID); err != nil {
		t.Fatalf("Cashout: %v", err)
	}
	// A second bet that never cashes out loses its stake.
	lost := placeAviatorBet(t, service, due.ID, "u-lose", "adv-due-lose")

	// A round the gateway already closed: the pass must resume at reveal instead
	// of re-closing it.
	partial := CreateRoundInput{
		ID: "adv-closed", TenantID: "t1", TableID: "table-adv", PeriodNo: 9002, RoundNo: 1,
		BettingOpensAt: now, BettingClosesAt: now.Add(200 * time.Millisecond), DrawAt: now.Add(700 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, partial); err != nil {
		t.Fatal(err)
	}
	closedBet := placeAviatorBet(t, service, partial.ID, "u-partial", "adv-closed-bet")

	// Not due yet: the betting window is still open in wall-clock terms.
	future := CreateRoundInput{
		ID: "adv-future", TenantID: "t1", TableID: "table-adv", PeriodNo: 9003, RoundNo: 1,
		BettingOpensAt: now, BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
	}
	if _, err := service.CreateRound(ctx, future); err != nil {
		t.Fatal(err)
	}
	futureBet := placeAviatorBet(t, service, future.ID, "u-future", "adv-future-bet")

	// A voided round is terminal and must never be picked up.
	voided := CreateRoundInput{
		ID: "adv-void", TenantID: "t1", TableID: "table-adv", PeriodNo: 9004, RoundNo: 1,
		BettingOpensAt: now, BettingClosesAt: now.Add(200 * time.Millisecond), DrawAt: now.Add(700 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, voided); err != nil {
		t.Fatal(err)
	}
	placeAviatorBet(t, service, voided.ID, "u-void", "adv-void-bet")
	if _, err := service.Void(ctx, "t1", voided.ID, "operator cancellation"); err != nil {
		t.Fatal(err)
	}

	// Another game's due draw in the same schema must stay out of scope.
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO draws (id, tenant_id, game_id, table_id, period_no, round_no, status, commitment,
		                   betting_opens_at, betting_closes_at, draw_at)
		VALUES ('adv-other-game', 't1', $1, 'table-other', 1, 1, 'betting_open', $2,
		        now() - interval '1 hour', now() - interval '30 minutes', now() - interval '10 minutes')`,
		otherGameID, hex64()); err != nil {
		t.Fatal(err)
	}

	waitUntil(t, partial.BettingClosesAt.Add(20*time.Millisecond))
	if _, err := service.CloseBetting(ctx, "t1", partial.ID); err != nil {
		t.Fatalf("CloseBetting: %v", err)
	}
	waitUntil(t, due.DrawAt.Add(30*time.Millisecond))
	drawsBefore := env.drawCount(t, GameID)

	stats, err := service.AdvanceDueRounds(ctx, "t1", 50)
	if err != nil {
		t.Fatalf("AdvanceDueRounds: %v", err)
	}
	if stats.Scanned != 2 || stats.Closed != 1 || stats.Revealed != 2 || stats.Settled != 2 || stats.Failed != 0 || stats.Skipped != 0 {
		t.Fatalf("advance stats = %+v, want scanned 2 closed 1 revealed 2 settled 2 failed 0 skipped 0", stats)
	}
	if stats.BetsSettled != 3 {
		t.Fatalf("bets settled = %d, want 3", stats.BetsSettled)
	}
	if stats.PayoutMinor <= 0 {
		t.Fatalf("payout minor = %d, want the cashed-out payout", stats.PayoutMinor)
	}
	for _, roundID := range []string{due.ID, partial.ID} {
		if got := env.drawStatus(t, "t1", roundID); got != string(draw.StatusSettled) {
			t.Fatalf("round %s status = %s, want %s", roundID, got, draw.StatusSettled)
		}
	}
	if got := env.drawStatus(t, "t1", future.ID); got != string(draw.StatusBettingOpen) {
		t.Fatalf("undue round status = %s, want %s", got, draw.StatusBettingOpen)
	}
	if got := env.drawStatus(t, "t1", "adv-other-game"); got != string(draw.StatusBettingOpen) {
		t.Fatalf("other game draw status = %s, want %s", got, draw.StatusBettingOpen)
	}
	if got := env.drawStatus(t, "t1", voided.ID); got != string(draw.StatusVoided) {
		t.Fatalf("voided round status = %s, want %s", got, draw.StatusVoided)
	}
	if got := env.drawCount(t, GameID); got != drawsBefore {
		t.Fatalf("draw rows = %d, want the unchanged %d: batch advance must never create rounds", got, drawsBefore)
	}
	for _, betID := range []string{cashed.ID, lost.ID, closedBet.ID} {
		if got := aviatorSettleCalls(env.wallet, betID); got != 1 {
			t.Fatalf("settle calls for %s = %d, want 1", betID, got)
		}
	}
	if got := aviatorSettleCalls(env.wallet, futureBet.ID); got != 0 {
		t.Fatalf("undue bet %s settled %d times, want 0", futureBet.ID, got)
	}

	// Replaying the pass must be a no-op: nothing scanned, nothing paid twice.
	env.wallet.resetSettles()
	replay, err := service.AdvanceDueRounds(ctx, "t1", 50)
	if err != nil {
		t.Fatalf("AdvanceDueRounds replay: %v", err)
	}
	if replay.Scanned != 0 || replay.Settled != 0 || replay.PayoutMinor != 0 {
		t.Fatalf("replay stats = %+v, want an empty pass", replay)
	}
	for _, betID := range []string{cashed.ID, lost.ID, closedBet.ID} {
		if got := aviatorSettleCalls(env.wallet, betID); got != 0 {
			t.Fatalf("replay re-settled %s %d times, want 0", betID, got)
		}
	}
}

// TestAdvanceDueRoundsPaysOutWhenTheSwitchIsClosed pins the designed asymmetry:
// closing the game stops new stakes, but settlement keeps working so a closed
// game can never strand a placed payout.
func TestAdvanceDueRoundsPaysOutWhenTheSwitchIsClosed(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service := env.service(t)
	now := time.Now().UTC()

	closedGame := CreateRoundInput{
		ID: "adv-off", TenantID: "t1", TableID: "table-off", PeriodNo: 9010, RoundNo: 1,
		BettingOpensAt: now, BettingClosesAt: now.Add(250 * time.Millisecond), DrawAt: now.Add(700 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, closedGame); err != nil {
		t.Fatal(err)
	}
	bet := placeAviatorBet(t, service, closedGame.ID, "u1", "adv-off-bet")

	if _, err := env.catalog.SetAccepting(ctx, "t1", GameID, false, "ops-1"); err != nil {
		t.Fatal(err)
	}
	// New stakes are still refused while the switch is off.
	if _, err := service.PlaceBet(ctx, BetRequest{
		TenantID: "t1", UserID: "u2", RoundID: closedGame.ID, Currency: "CNY", StakeMinor: 1_000, IdempotencyKey: "adv-off-late",
	}); !errors.Is(err, gamecatalog.ErrNotAccepting) {
		t.Fatalf("bet with the switch off = %v, want ErrNotAccepting", err)
	}

	waitUntil(t, closedGame.DrawAt.Add(30*time.Millisecond))
	stats, err := service.AdvanceDueRounds(ctx, "t1", 50)
	if err != nil {
		t.Fatalf("AdvanceDueRounds with the switch off: %v", err)
	}
	if stats.Settled != 1 || aviatorSettleCalls(env.wallet, bet.ID) != 1 {
		t.Fatalf("switched-off settle = %+v with %d settle calls, want one settled round and one payout",
			stats, aviatorSettleCalls(env.wallet, bet.ID))
	}
	if got := env.drawStatus(t, "t1", closedGame.ID); got != string(draw.StatusSettled) {
		t.Fatalf("switched-off round status = %s, want %s", got, draw.StatusSettled)
	}
	if _, err := env.catalog.SetAccepting(ctx, "t1", GameID, true, "ops-1"); err != nil {
		t.Fatal(err)
	}

	// Without a catalog the betting gate stays fail closed, yet the recovery path
	// must still settle money.
	bare := env.serviceWithoutCatalog(t)
	bareNow := time.Now().UTC()
	open := CreateRoundInput{
		ID: "adv-nocat", TenantID: "t1", TableID: "table-nocat", PeriodNo: 9011, RoundNo: 1,
		BettingOpensAt: bareNow, BettingClosesAt: bareNow.Add(250 * time.Millisecond), DrawAt: bareNow.Add(700 * time.Millisecond),
	}
	if _, err := bare.CreateRound(ctx, open); err != nil {
		t.Fatal(err)
	}
	if _, err := bare.PlaceBet(ctx, BetRequest{
		TenantID: "t1", UserID: "u3", RoundID: open.ID, Currency: "CNY", StakeMinor: 1_000, IdempotencyKey: "adv-nocat-bet",
	}); !errors.Is(err, ErrGameCatalogNotConfigured) {
		t.Fatalf("bet without a catalog = %v, want ErrGameCatalogNotConfigured", err)
	}
	waitUntil(t, open.DrawAt.Add(30*time.Millisecond))
	stats, err = bare.AdvanceDueRounds(ctx, "t1", 50)
	if err != nil {
		t.Fatalf("AdvanceDueRounds without a catalog: %v", err)
	}
	if stats.Scanned != 1 || stats.Settled != 1 {
		t.Fatalf("catalog-less advance stats = %+v, want the round advanced", stats)
	}
}

// TestAdvanceDueRoundsContinuesAfterAFailingRound proves one broken round never
// aborts the batch: the failure is counted, returned, and the healthy round in
// the same pass still settles.
func TestAdvanceDueRoundsContinuesAfterAFailingRound(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service := env.service(t)
	now := time.Now().UTC()

	broken := CreateRoundInput{
		ID: "adv-broken", TenantID: "t1", TableID: "table-broken", PeriodNo: 9020, RoundNo: 1,
		BettingOpensAt: now, BettingClosesAt: now.Add(200 * time.Millisecond), DrawAt: now.Add(400 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, broken); err != nil {
		t.Fatal(err)
	}
	healthy := CreateRoundInput{
		ID: "adv-healthy", TenantID: "t1", TableID: "table-broken", PeriodNo: 9021, RoundNo: 1,
		BettingOpensAt: now, BettingClosesAt: now.Add(250 * time.Millisecond), DrawAt: now.Add(400 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, healthy); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, healthy.DrawAt.Add(30*time.Millisecond))
	// A round parked in an intermediate publish state makes the reveal step fail
	// while the rest of the batch must still progress.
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
}

// TestAdvanceDueRoundsRejectsBlankTenantAndClampsLimit keeps the tenant scope and
// the bounded-work guard explicit.
func TestAdvanceDueRoundsRejectsBlankTenantAndClampsLimit(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service := env.service(t)
	if stats, err := service.AdvanceDueRounds(ctx, "  ", 10); !errors.Is(err, ErrInvalidInput) || stats.Scanned != 0 {
		t.Fatalf("blank tenant stats %+v error %v, want ErrInvalidInput and an empty pass", stats, err)
	}

	if _, err := env.pool.Exec(ctx, `
		INSERT INTO draws (id, tenant_id, game_id, table_id, period_no, round_no, status, commitment,
		                   betting_opens_at, betting_closes_at, draw_at)
		SELECT 'adv-clamp-'||g, 't1', $1, 'table-clamp', 9030, g, 'betting_open', $2,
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
	// A non-positive limit still means bounded default work, not "everything".
	defaults, err := service.AdvanceDueRounds(ctx, "t1", 0)
	if err == nil {
		t.Fatal("default-limit pass reported no failures")
	}
	if defaults.Scanned != advanceLimitDefault {
		t.Fatalf("default limit scanned %d, want the %d round default", defaults.Scanned, advanceLimitDefault)
	}
}

// TestConcurrentAdvanceDueRoundsSettlesEachBetOnce runs two scheduler instances
// against the same rows: real PostgreSQL row locks must keep every payout single.
func TestConcurrentAdvanceDueRoundsSettlesEachBetOnce(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service := env.service(t)
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "adv-race", TenantID: "t1", TableID: "table-race", PeriodNo: 9040, RoundNo: 1,
		BettingOpensAt: now, BettingClosesAt: now.Add(250 * time.Millisecond), DrawAt: now.Add(700 * time.Millisecond),
	}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	cashed := placeAviatorBet(t, service, input.ID, "u-cash", "adv-race-cash")
	if _, err := service.Cashout(ctx, "t1", "u-cash", cashed.ID); err != nil {
		t.Fatal(err)
	}
	lost := placeAviatorBet(t, service, input.ID, "u-lose", "adv-race-lose")

	waitUntil(t, input.DrawAt.Add(30*time.Millisecond))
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
	if got := stats[0].BetsSettled + stats[1].BetsSettled; got != 2 {
		t.Fatalf("bets settled across instances = %d, want the whole book of 2 once: %+v %+v", got, stats[0], stats[1])
	}
	// Exactly one pass performed the settlement work; the other either found the
	// round not yet due or already terminal.
	if (stats[0].BetsSettled > 0) == (stats[1].BetsSettled > 0) {
		t.Fatalf("both instances claimed the bet book: %+v %+v", stats[0], stats[1])
	}
	for _, betID := range []string{cashed.ID, lost.ID} {
		if got := aviatorSettleCalls(env.wallet, betID); got != 1 {
			t.Fatalf("settle calls for %s = %d, want exactly 1 across concurrent passes", betID, got)
		}
		if status, _ := env.betRow(t, betID); status != BetStatusSettled {
			t.Fatalf("bet %s status = %s, want %s", betID, status, BetStatusSettled)
		}
	}
}

// TestRecoverRefundsDrainsCrashLeftoverRefundsOnce proves the recovery port that
// voiding relies on: a bet whose refund was never journalled is refunded exactly
// once, however many passes run.
func TestRecoverRefundsDrainsCrashLeftoverRefundsOnce(t *testing.T) {
	env := setupAviator(t, nil)
	ctx := context.Background()
	service := env.service(t)
	now := time.Now().UTC()
	input := CreateRoundInput{
		ID: "adv-refund", TenantID: "t1", TableID: "table-refund", PeriodNo: 9050, RoundNo: 1,
		BettingOpensAt: now, BettingClosesAt: now.Add(time.Minute), DrawAt: now.Add(time.Hour),
	}
	if _, err := service.CreateRound(ctx, input); err != nil {
		t.Fatal(err)
	}
	bet := placeAviatorBet(t, service, input.ID, "u1", "adv-refund-bet")

	// Crash window: the void state committed, then the process died before
	// RecoverRefunds journalled the refund.
	if _, err := env.pool.Exec(ctx, `
		UPDATE draws SET status='voided', voided_at=now(), void_reason='simulated crash' WHERE tenant_id=$1 AND id=$2`,
		"t1", input.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		UPDATE aviator_bets SET status='voided', refunded_at=NULL, void_requested_at=now() WHERE id=$1`, bet.ID); err != nil {
		t.Fatal(err)
	}
	env.wallet.resetRefunds()

	recovered, err := service.RecoverRefunds(ctx, 50)
	if err != nil {
		t.Fatalf("RecoverRefunds: %v", err)
	}
	if recovered < 1 {
		t.Fatalf("recovered = %d, want at least the stranded bet", recovered)
	}
	if got := aviatorRefundCalls(env.wallet, bet.ID); got != 1 {
		t.Fatalf("refund calls = %d, want 1", got)
	}
	if status, refunded := env.betRow(t, bet.ID); status != BetStatusVoided || !refunded {
		t.Fatalf("recovered bet status = %s refunded %v, want voided and refunded", status, refunded)
	}
	env.wallet.resetRefunds()
	recovered, err = service.RecoverRefunds(ctx, 50)
	if err != nil {
		t.Fatalf("RecoverRefunds replay: %v", err)
	}
	if recovered != 0 {
		t.Fatalf("replay recovered = %d, want 0", recovered)
	}
	if got := aviatorRefundCalls(env.wallet, bet.ID); got != 0 {
		t.Fatalf("replay refunded %d times, want 0", got)
	}
	// Second crash window: the refund journal was written, but the process died
	// before refunded_at committed. The next pass sees the same stranded bet, so it
	// must reuse the same idempotency reference — that is what makes the ledger post
	// the stake exactly once instead of paying the player twice.
	if _, err := env.pool.Exec(ctx, `UPDATE aviator_bets SET refunded_at=NULL WHERE id=$1`, bet.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RecoverRefunds(ctx, 50); err != nil {
		t.Fatalf("RecoverRefunds after the lost refund flag: %v", err)
	}
	if got := aviatorRefundCalls(env.wallet, bet.ID); got != 1 {
		t.Fatalf("refund calls after the lost flag = %d, want the canonical reference reused", got)
	}
	if got := env.wallet.refundRefs(bet.ID); got != 1 {
		t.Fatalf("distinct refund references for %s = %d, want 1 so the ledger deduplicates", bet.ID, got)
	}
	// A tenant that owns nothing is an empty pass, not an error.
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
