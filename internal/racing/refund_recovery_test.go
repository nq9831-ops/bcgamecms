package racing

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type failingRefundWallet struct {
	*testWallet
	failReference string
	err           error
}

func (w *failingRefundWallet) Refund(ctx context.Context, tenantID, userID, currency string, amountMinor int64, reference string) error {
	if reference == w.failReference {
		return w.err
	}
	return w.testWallet.Refund(ctx, tenantID, userID, currency, amountMinor, reference)
}

type blockingRefundWallet struct {
	*testWallet
	entered chan struct{}
	release chan struct{}
}

func (w *blockingRefundWallet) Refund(ctx context.Context, tenantID, userID, currency string, amountMinor int64, reference string) error {
	w.entered <- struct{}{}
	<-w.release
	return w.testWallet.Refund(ctx, tenantID, userID, currency, amountMinor, reference)
}

func TestRecoverRefundsCountsOnlyConcurrentTransitions(t *testing.T) {
	for _, status := range []string{BetStatusPending, BetStatusVoided} {
		t.Run(status, func(t *testing.T) {
			env := setupRacing(t)
			ctx := context.Background()
			release := make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			wallet := &blockingRefundWallet{testWallet: env.wallet, entered: make(chan struct{}, 2), release: release}
			service, err := NewServiceWithRandom(env.pool, wallet, &evenRandom{}, WithGameCatalog(env.catalog))
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			round, err := service.CreateRound(ctx, CreateRoundInput{
				ID: "refund-race", TenantID: "t1", TableID: "table-refund-race", PeriodNo: 9061, RoundNo: 1, RacerCount: 8,
				BettingOpensAt: now, BettingClosesAt: now.Add(time.Minute), DrawAt: now.Add(time.Hour),
			})
			if err != nil {
				t.Fatal(err)
			}
			bet := placeRacingBet(t, service, round.ID, MarketWin, "racer-1", "u1", "refund-race-bet")
			if _, err := env.pool.Exec(ctx, `
				UPDATE racing_bets
				SET status=$2, refunded_at=NULL, void_requested_at=now(),
				    freeze_confirmed_at=CASE WHEN $2='voided' THEN now() ELSE freeze_confirmed_at END
				WHERE id=$1`, bet.ID, status); err != nil {
				t.Fatal(err)
			}

			type result struct {
				recovered int
				err       error
			}
			results := make(chan result, 2)
			start := make(chan struct{})
			for range 2 {
				go func() {
					<-start
					recovered, err := service.RecoverRefunds(ctx, 50)
					results <- result{recovered: recovered, err: err}
				}()
			}
			close(start)
			for range 2 {
				select {
				case <-wallet.entered:
				case <-time.After(5 * time.Second):
					t.Fatal("both recovery passes did not reach the refund before release")
				}
			}
			unblock()

			total := 0
			var errs []error
			for range 2 {
				select {
				case got := <-results:
					total += got.recovered
					if got.err != nil {
						errs = append(errs, got.err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("recovery passes did not finish")
				}
			}
			if err := errors.Join(errs...); err != nil {
				t.Fatalf("RecoverRefunds errors: %v", err)
			}
			if total != 1 {
				t.Fatalf("concurrent recovered total = %d, want only 1 actual transition", total)
			}
			if gotStatus, refunded := env.betRow(t, bet.ID); gotStatus != BetStatusVoided || !refunded {
				t.Fatalf("bet status/refunded = %s/%v, want voided/true", gotStatus, refunded)
			}
		})
	}
}

func TestRecoverRefundsContinuesAfterSingleBetFailure(t *testing.T) {
	env := setupRacing(t)
	ctx := context.Background()
	refundErr := errors.New("refund unavailable")
	wallet := &failingRefundWallet{testWallet: env.wallet, err: refundErr}
	service, err := NewServiceWithRandom(env.pool, wallet, &evenRandom{}, WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	round, err := service.CreateRound(ctx, CreateRoundInput{
		ID: "refund-isolation", TenantID: "t1", TableID: "table-refund", PeriodNo: 9060, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: now, BettingClosesAt: now.Add(time.Minute), DrawAt: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	first := placeRacingBet(t, service, round.ID, MarketWin, "racer-1", "u1", "refund-first")
	second := placeRacingBet(t, service, round.ID, MarketWin, "racer-1", "u2", "refund-second")
	failedID, successfulID := first.ID, second.ID
	if failedID > successfulID {
		failedID, successfulID = successfulID, failedID
	}
	wallet.failReference = "racing:refund:" + failedID
	if _, err := env.pool.Exec(ctx, `
		UPDATE racing_bets SET status='voided', refunded_at=NULL, void_requested_at=now()
		WHERE id IN ($1,$2)`, failedID, successfulID); err != nil {
		t.Fatal(err)
	}

	recovered, err := service.RecoverRefunds(ctx, 50)
	if recovered != 1 {
		t.Fatalf("recovered = %d, want the one successful refund", recovered)
	}
	if !errors.Is(err, refundErr) {
		t.Fatalf("RecoverRefunds error = %v, want wrapped refund failure", err)
	}
	if status, refunded := env.betRow(t, failedID); status != BetStatusVoided || refunded {
		t.Fatalf("failed bet status/refunded = %s/%v, want voided/unrefunded", status, refunded)
	}
	if status, refunded := env.betRow(t, successfulID); status != BetStatusVoided || !refunded {
		t.Fatalf("later bet status/refunded = %s/%v, want voided/refunded", status, refunded)
	}

	wallet.failReference = ""
	recovered, err = service.RecoverRefunds(ctx, 50)
	if err != nil || recovered != 1 {
		t.Fatalf("retry recovered=%d err=%v, want 1/nil", recovered, err)
	}
	for _, betID := range []string{failedID, successfulID} {
		if got := racingRefundCalls(env.wallet, betID); got != 1 {
			t.Fatalf("refund calls for %s = %d, want exactly 1", betID, got)
		}
		if status, refunded := env.betRow(t, betID); status != BetStatusVoided || !refunded {
			t.Fatalf("retried bet %s status/refunded = %s/%v", betID, status, refunded)
		}
	}
}
