package promo

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"bcgame/internal/ledger"
)

func TestAccrueTurnoverAcrossBetsReleasesOnce(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-1")

	for i, stake := range []int64{10, 15, 15} {
		released, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", fmt.Sprintf("bet-%d", i), stake)
		if err != nil {
			t.Fatal(err)
		}
		wantReleased := 0
		if i == 2 {
			wantReleased = 1
		}
		if len(released) != wantReleased {
			t.Fatalf("stake=%d released=%+v want %d grants", stake, released, wantReleased)
		}
		if wantReleased == 1 && released[0].ID != grant.ID {
			t.Fatalf("released=%+v want grant %s", released, grant.ID)
		}
		assertWagering(t, env, grant.ID, 40, []int64{10, 25, 40}[i], []int16{WageringStatusActive, WageringStatusActive, WageringStatusCompleted}[i])
		assertReleaseJournalCount(t, env, wantReleased)
	}

	available, bonus := walletBalances(t, env, "t1", "u1", "CNY")
	if available != 20 || bonus != 0 {
		t.Fatalf("available/bonus=%d/%d want 20/0", available, bonus)
	}
	assertReleasePosting(t, env, grant.ID, 20)

	released, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-4", 15)
	if err != nil || len(released) != 0 {
		t.Fatalf("completed grant released again: grants=%+v err=%v", released, err)
	}
	assertReleaseJournalCount(t, env, 1)
}

func TestAccrueTurnoverRedeliveryIsNoOp(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-redelivery")

	released, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 10)
	if err != nil || len(released) != 0 {
		t.Fatalf("first delivery=%+v err=%v", released, err)
	}
	released, err = env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 10)
	if err != nil || len(released) != 0 {
		t.Fatalf("redelivery=%+v err=%v want no-op", released, err)
	}
	assertWagering(t, env, grant.ID, 40, 10, WageringStatusActive)
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_turnover_events WHERE tenant_id='t1'`); got != 1 {
		t.Fatalf("turnover events=%d want 1", got)
	}
}

func TestAccrueTurnoverRedeliveryConflict(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-redelivery-conflict")

	if _, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 10); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 11); !errors.Is(err, ErrTurnoverEventConflict) {
		t.Fatalf("redelivery with different stake err=%v want ErrTurnoverEventConflict", err)
	}
	assertWagering(t, env, grant.ID, 40, 10, WageringStatusActive)
}

func TestAccrueTurnoverRedeliveryRetriesFailedRelease(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-redelivery-release")
	drop := installReleaseFailure(t, env)

	if _, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 40); !errors.Is(err, ErrLedgerUnavailable) {
		t.Fatalf("outage err=%v want ErrLedgerUnavailable", err)
	}
	if _, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 40); !errors.Is(err, ErrLedgerUnavailable) {
		t.Fatalf("redelivery during outage err=%v want ErrLedgerUnavailable", err)
	}
	assertWagering(t, env, grant.ID, 40, 40, WageringStatusActive)

	drop()
	released, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 40)
	if err != nil || len(released) != 1 || released[0].ID != grant.ID {
		t.Fatalf("healthy redelivery=%+v err=%v want grant %s released", released, err, grant.ID)
	}
	assertWagering(t, env, grant.ID, 40, 40, WageringStatusCompleted)
	assertReleaseJournalCount(t, env, 1)

	released, err = env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 40)
	if err != nil || len(released) != 0 {
		t.Fatalf("post-completion redelivery=%+v err=%v", released, err)
	}
	assertReleaseJournalCount(t, env, 1)
}

func TestAccrueTurnoverRecordsEventWithoutEligibleGrant(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()

	released, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 10)
	if err != nil || len(released) != 0 {
		t.Fatalf("no-grant accrual=%+v err=%v", released, err)
	}
	if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_turnover_events`); got != 1 {
		t.Fatalf("turnover events=%d want 1", got)
	}

	// A grant created after the bet must not receive that earlier bet on redelivery.
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-late")
	released, err = env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 10)
	if err != nil || len(released) != 0 {
		t.Fatalf("late-grant redelivery=%+v err=%v", released, err)
	}
	assertWagering(t, env, grant.ID, 40, 0, WageringStatusActive)
}

func TestAccrueTurnoverFIFO(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 2, 20, 2)
	first := evaluateOneGrant(t, env, "dep-1")
	second := evaluateOneGrant(t, env, "dep-2")

	released, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(released) != 1 || released[0].ID != first.ID {
		t.Fatalf("released=%+v want only first grant %s", released, first.ID)
	}
	assertWagering(t, env, first.ID, 40, 40, WageringStatusCompleted)
	assertWagering(t, env, second.ID, 40, 0, WageringStatusActive)
	assertReleaseJournalCount(t, env, 1)

	released, err = env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-2", 40)
	if err != nil {
		t.Fatal(err)
	}
	if len(released) != 1 || released[0].ID != second.ID {
		t.Fatalf("released=%+v want only second grant %s", released, second.ID)
	}
	assertWagering(t, env, second.ID, 40, 40, WageringStatusCompleted)
	assertReleaseJournalCount(t, env, 2)
	available, bonus := walletBalances(t, env, "t1", "u1", "CNY")
	if available != 40 || bonus != 0 {
		t.Fatalf("available/bonus=%d/%d want 40/0", available, bonus)
	}
}

func TestAccrueTurnoverFIFOUsesExpiryBeforeCreation(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 2, 20, 2)
	older := evaluateOneGrant(t, env, "dep-1")
	newer := evaluateOneGrant(t, env, "dep-2")
	if _, err := env.promoPool.Exec(ctx, `UPDATE promo_grants SET created_at=clock_timestamp()-interval '2 hours',expire_at=clock_timestamp()+interval '2 hours' WHERE id=$1`, older.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.promoPool.Exec(ctx, `UPDATE promo_grants SET created_at=clock_timestamp()-interval '1 hour',expire_at=clock_timestamp()+interval '1 hour' WHERE id=$1`, newer.ID); err != nil {
		t.Fatal(err)
	}

	released, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(released) != 1 || released[0].ID != newer.ID {
		t.Fatalf("released=%+v want earlier-expiring newer grant %s", released, newer.ID)
	}
	assertWagering(t, env, older.ID, 40, 0, WageringStatusActive)
	assertWagering(t, env, newer.ID, 40, 40, WageringStatusCompleted)

	released, err = env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-2", 40)
	if err != nil || len(released) != 1 || released[0].ID != older.ID {
		t.Fatalf("second release=%+v err=%v want older grant %s", released, err, older.ID)
	}
	assertReleaseJournalCount(t, env, 2)
}

func TestAccrueTurnoverMaxInt64DoesNotOverflowOrSpill(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 2, 20, 2)
	first := evaluateOneGrant(t, env, "dep-1")
	second := evaluateOneGrant(t, env, "dep-2")

	released, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 1)
	if err != nil || len(released) != 0 {
		t.Fatalf("first accrual=%+v err=%v", released, err)
	}
	released, err = env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-2", math.MaxInt64)
	if err != nil || len(released) != 1 || released[0].ID != first.ID {
		t.Fatalf("max accrual=%+v err=%v want first grant", released, err)
	}
	assertWagering(t, env, first.ID, 40, 40, WageringStatusCompleted)
	assertWagering(t, env, second.ID, 40, 0, WageringStatusActive)
	assertReleaseJournalCount(t, env, 1)
}

func TestAccrueTurnoverZeroStakeRetriesReachedRequirement(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-zero-retry")

	released, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 0)
	if err != nil || len(released) != 0 {
		t.Fatalf("unreached zero accrual=%+v err=%v", released, err)
	}
	assertWagering(t, env, grant.ID, 40, 0, WageringStatusActive)
	released, err = env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-2", 40)
	if err != nil || len(released) != 1 {
		t.Fatalf("reached accrual=%+v err=%v", released, err)
	}
	released, err = env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "flush-1", 0)
	if err != nil || len(released) != 0 {
		t.Fatalf("completed zero accrual=%+v err=%v", released, err)
	}
	assertReleaseJournalCount(t, env, 1)
}

func TestReleaseLedgerDownThenRetry(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-release-down")

	released, err := env.store.AccrueTurnover(ctx, brokenLedger(t), "t1", "u1", "bet-1", 40)
	if !errors.Is(err, ErrLedgerUnavailable) || len(released) != 0 {
		t.Fatalf("outage release=%+v err=%v want ErrLedgerUnavailable and no released grant", released, err)
	}
	assertWagering(t, env, grant.ID, 40, 40, WageringStatusActive)
	assertReleaseJournalCount(t, env, 0)
	available, bonus := walletBalances(t, env, "t1", "u1", "CNY")
	if available != 0 || bonus != 20 {
		t.Fatalf("after outage available/bonus=%d/%d want 0/20", available, bonus)
	}

	released, err = env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "flush-1", 0)
	if err != nil || len(released) != 1 || released[0].ID != grant.ID {
		t.Fatalf("healthy retry=%+v err=%v want grant %s", released, err, grant.ID)
	}
	assertWagering(t, env, grant.ID, 40, 40, WageringStatusCompleted)
	assertReleaseJournalCount(t, env, 1)
	assertReleasePosting(t, env, grant.ID, 20)
	available, bonus = walletBalances(t, env, "t1", "u1", "CNY")
	if available != 20 || bonus != 0 {
		t.Fatalf("after retry available/bonus=%d/%d want 20/0", available, bonus)
	}
}

func TestReleaseBeforeRequirement(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-incomplete")
	if err := env.store.Release(ctx, env.ledger, "t1", "u1", grant.ID); !errors.Is(err, ErrWageringIncomplete) {
		t.Fatalf("release err=%v want ErrWageringIncomplete", err)
	}
	assertWagering(t, env, grant.ID, 40, 0, WageringStatusActive)
	assertReleaseJournalCount(t, env, 0)
	available, bonus := walletBalances(t, env, "t1", "u1", "CNY")
	if available != 0 || bonus != 20 {
		t.Fatalf("available/bonus=%d/%d want 0/20", available, bonus)
	}
}

func TestAccrueTurnoverRejectsNegative(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-negative")
	if _, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 10); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-2", -1); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("negative stake err=%v want ErrInvalidArgument", err)
	}
	assertWagering(t, env, grant.ID, 40, 10, WageringStatusActive)
	assertReleaseJournalCount(t, env, 0)
}

func TestAccrueTurnoverAndReleaseValidateArguments(t *testing.T) {
	ctx := context.Background()
	store := NewStore(nil)
	for _, tt := range []struct {
		name, tenant, user, bet string
		stake                   int64
	}{
		{"empty tenant", "", "u1", "bet", 1},
		{"empty user", "t1", "", "bet", 1},
		{"empty bet", "t1", "u1", "", 1},
	} {
		t.Run("accrue/"+tt.name, func(t *testing.T) {
			if _, err := store.AccrueTurnover(ctx, nil, tt.tenant, tt.user, tt.bet, tt.stake); !errors.Is(err, ErrInvalidArgument) {
				t.Fatalf("err=%v want ErrInvalidArgument", err)
			}
		})
	}
	if _, err := store.AccrueTurnover(ctx, nil, "t1", "u1", "bet", 1); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("nil ledger err=%v want ErrInvalidArgument", err)
	}
	for _, tt := range []struct {
		name, tenant, user, grant string
	}{
		{"empty tenant", "", "u1", "grant"},
		{"empty user", "t1", "", "grant"},
		{"empty grant", "t1", "u1", ""},
	} {
		t.Run("release/"+tt.name, func(t *testing.T) {
			if err := store.Release(ctx, nil, tt.tenant, tt.user, tt.grant); !errors.Is(err, ErrInvalidArgument) {
				t.Fatalf("err=%v want ErrInvalidArgument", err)
			}
		})
	}
	if err := store.Release(ctx, nil, "t1", "u1", "grant"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("nil ledger err=%v want ErrInvalidArgument", err)
	}
}

func TestReleaseRejectsInvalidGrantStatesWithoutLedgerMovement(t *testing.T) {
	for _, state := range []string{"pending", "reclaimed", "missing grant", "missing wagering", "wrong tenant", "wrong user"} {
		t.Run(state, func(t *testing.T) {
			env := setupPromo(t)
			ctx := context.Background()
			seedFirstCampaign(t, env, 100, 20, 2)
			var grant Grant
			if state == "pending" {
				pending, err := env.store.EvaluateDeposit(ctx, brokenLedger(t), "t1", "u1", "CNY", 100, "dep-invalid-state")
				if !errors.Is(err, ErrLedgerUnavailable) || len(pending) != 0 {
					t.Fatalf("pending setup=%+v err=%v", pending, err)
				}
				grant = loadGrant(t, env, "promo:dep-invalid-state:first-campaign")
			} else {
				grant = evaluateOneGrant(t, env, "dep-invalid-state")
			}
			if _, err := env.promoPool.Exec(ctx, `UPDATE promo_wagering SET accrued_minor=required_minor WHERE grant_id=$1`, grant.ID); err != nil {
				t.Fatal(err)
			}
			tenant, user := "t1", "u1"
			switch state {
			case "reclaimed":
				if _, err := env.promoPool.Exec(ctx, `UPDATE promo_grants SET status=3 WHERE id=$1`, grant.ID); err != nil {
					t.Fatal(err)
				}
			case "missing grant":
				if _, err := env.promoPool.Exec(ctx, `DELETE FROM promo_wagering WHERE grant_id=$1`, grant.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := env.promoPool.Exec(ctx, `DELETE FROM promo_grants WHERE id=$1`, grant.ID); err != nil {
					t.Fatal(err)
				}
			case "missing wagering":
				if _, err := env.promoPool.Exec(ctx, `DELETE FROM promo_wagering WHERE grant_id=$1`, grant.ID); err != nil {
					t.Fatal(err)
				}
			case "wrong tenant":
				tenant = "t2"
			case "wrong user":
				user = "u2"
			}
			err := env.store.Release(ctx, brokenLedger(t), tenant, user, grant.ID)
			if err == nil || errors.Is(err, ErrLedgerUnavailable) || errors.Is(err, ErrWageringIncomplete) {
				t.Fatalf("state=%s err=%v want local rejection before ledger access", state, err)
			}
			assertReleaseJournalCount(t, env, 0)
		})
	}
}

func TestReleaseDirectIdempotency(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-idempotent")
	if _, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 40); err != nil {
		t.Fatal(err)
	}
	before := loadReleaseMetadata(t, env, grant.ID)
	for i := 0; i < 3; i++ {
		if err := env.store.Release(ctx, env.ledger, "t1", "u1", grant.ID); err != nil {
			t.Fatalf("repeat %d: %v", i, err)
		}
	}
	after := loadReleaseMetadata(t, env, grant.ID)
	if before.JournalNo != after.JournalNo || before.ReleasedAt == nil || after.ReleasedAt == nil || !before.ReleasedAt.Equal(*after.ReleasedAt) {
		t.Fatalf("idempotent release changed metadata: before=%+v after=%+v", before, after)
	}
	assertReleaseJournalCount(t, env, 1)
	available, bonus := walletBalances(t, env, "t1", "u1", "CNY")
	if available != 20 || bonus != 0 {
		t.Fatalf("available/bonus=%d/%d want 20/0", available, bonus)
	}
}

func TestReleaseReconcilesCommittedJournal(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-release-reconcile")
	if _, err := env.promoPool.Exec(ctx, `UPDATE promo_wagering SET accrued_minor=required_minor WHERE grant_id=$1`, grant.ID); err != nil {
		t.Fatal(err)
	}
	walletID, err := env.ledger.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.ledger.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: releaseJournalNo(grant.ID), BizType: "bonus", BizRef: grant.ID,
		Currency: "CNY", OperatorType: 1, OperatorID: "promo",
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 4, Direction: "D", Amount: 20},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: 20},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.store.Release(ctx, env.ledger, "t1", "u1", grant.ID); err != nil {
		t.Fatal(err)
	}
	assertWagering(t, env, grant.ID, 40, 40, WageringStatusCompleted)
	assertReleaseJournalCount(t, env, 1)
	assertReleasePosting(t, env, grant.ID, 20)
}

func TestZeroWageringReleasesOnGrant(t *testing.T) {
	env := setupPromo(t)
	seedFirstCampaign(t, env, 1, 20, 0)
	grant := evaluateOneGrant(t, env, "dep-zero-turnover")
	assertImmediatelyReleased(t, env, grant)
}

func TestZeroWageringCouponReleasesImmediately(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedCouponCampaign(t, env, "c-zero", 20)
	if _, err := env.promoPool.Exec(ctx, `UPDATE promo_campaigns SET rules=jsonb_set(rules,'{constraint,turnover_multiple}','0') WHERE id='c-zero'`); err != nil {
		t.Fatal(err)
	}
	grant, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME")
	if err != nil {
		t.Fatal(err)
	}
	assertImmediatelyReleased(t, env, grant)
	current, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME")
	if !errors.Is(err, ErrCouponAlreadyRedeemed) || current.ID != grant.ID || current.Status != GrantStatusIssued {
		t.Fatalf("issued duplicate=%+v err=%v want ErrCouponAlreadyRedeemed", current, err)
	}
	assertReleaseJournalCount(t, env, 1)
}

func TestZeroReleaseOutageThenEvaluateDepositReplayAndDirectReleaseRecovery(t *testing.T) {
	for _, recovery := range []string{"replay", "direct"} {
		t.Run(recovery, func(t *testing.T) {
			env := setupPromo(t)
			ctx := context.Background()
			seedFirstCampaign(t, env, 1, 20, 0)
			drop := installReleaseFailure(t, env)

			grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 1, "dep-zero-outage")
			if !errors.Is(err, ErrLedgerUnavailable) || len(grants) != 1 || grants[0].Status != GrantStatusIssued {
				t.Fatalf("outage grants=%+v err=%v want issued retry id and ErrLedgerUnavailable", grants, err)
			}
			grant := grants[0]
			assertWagering(t, env, grant.ID, 0, 0, WageringStatusActive)
			assertReleaseJournalCount(t, env, 0)
			available, bonus := walletBalances(t, env, "t1", "u1", "CNY")
			if available != 0 || bonus != 20 {
				t.Fatalf("outage available/bonus=%d/%d want 0/20", available, bonus)
			}

			drop()
			if recovery == "replay" {
				grants, err = env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 1, "dep-zero-outage")
				if err != nil || len(grants) != 1 || grants[0].ID != grant.ID || grants[0].Status != GrantStatusIssued {
					t.Fatalf("replay grants=%+v err=%v", grants, err)
				}
			} else if err := env.store.Release(ctx, env.ledger, "t1", "u1", grant.ID); err != nil {
				t.Fatal(err)
			}
			assertImmediatelyReleased(t, env, grant)
			if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
				t.Fatalf("grants=%d want 1", got)
			}
		})
	}
}

func TestZeroReleaseCouponOutageDirectReleaseRecovery(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedCouponCampaign(t, env, "c-zero-outage", 20)
	if _, err := env.promoPool.Exec(ctx, `UPDATE promo_campaigns SET rules=jsonb_set(rules,'{constraint,turnover_multiple}','0') WHERE id='c-zero-outage'`); err != nil {
		t.Fatal(err)
	}
	drop := installReleaseFailure(t, env)
	grant, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME")
	if !errors.Is(err, ErrLedgerUnavailable) || grant.ID == "" || grant.Status != GrantStatusIssued {
		t.Fatalf("outage grant=%+v err=%v want issued retry id and ErrLedgerUnavailable", grant, err)
	}
	assertWagering(t, env, grant.ID, 0, 0, WageringStatusActive)
	assertReleaseJournalCount(t, env, 0)
	drop()
	if err := env.store.Release(ctx, env.ledger, "t1", "u1", grant.ID); err != nil {
		t.Fatal(err)
	}
	assertImmediatelyReleased(t, env, grant)
}

func TestAccrueTurnoverExcludesExpiredGrant(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedReloadCampaign(t, env, 2, 20, 2)
	expired := evaluateOneGrant(t, env, "dep-expired")
	active := evaluateOneGrant(t, env, "dep-active")
	if _, err := env.promoPool.Exec(ctx, `UPDATE promo_grants SET expire_at=clock_timestamp()-interval '1 second' WHERE id=$1`, expired.ID); err != nil {
		t.Fatal(err)
	}
	released, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 50)
	if err != nil || len(released) != 1 || released[0].ID != active.ID {
		t.Fatalf("released=%+v err=%v want only active grant %s", released, err, active.ID)
	}
	assertWagering(t, env, expired.ID, 40, 0, WageringStatusActive)
	assertWagering(t, env, active.ID, 40, 40, WageringStatusCompleted)
	if err := env.store.Release(ctx, env.ledger, "t1", "u1", expired.ID); !errors.Is(err, ErrWageringIncomplete) {
		t.Fatalf("expired incomplete release err=%v want ErrWageringIncomplete", err)
	}
	assertReleaseJournalCount(t, env, 1)
}

func TestAccrueTurnoverUsesCurrentDatabaseTimeAfterLockWait(t *testing.T) {
	env := setupPromo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-expire-wait")

	lockTx, err := env.promoPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lockTx.Rollback(ctx)
	var lockKey int64
	if err := lockTx.QueryRow(ctx, `SELECT hashtextextended($1 || chr(31) || $2, 17)`, "t1", "u1").Scan(&lockKey); err != nil {
		t.Fatal(err)
	}
	if _, err := lockTx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, lockKey); err != nil {
		t.Fatal(err)
	}
	type result struct {
		grants []Grant
		err    error
	}
	results := make(chan result, 1)
	go func() {
		grants, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", "bet-1", 40)
		results <- result{grants, err}
	}()
	waitForAccrualLock(t, ctx, env, lockKey)
	if _, err := env.promoPool.Exec(ctx, `UPDATE promo_grants SET expire_at=clock_timestamp()-interval '1 second' WHERE id=$1`, grant.ID); err != nil {
		t.Fatal(err)
	}
	if err := lockTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-results:
		if got.err != nil || len(got.grants) != 0 {
			t.Fatalf("after expiry grants=%+v err=%v want no eligible grant", got.grants, got.err)
		}
	case <-ctx.Done():
		t.Fatal("accrual did not finish after advisory lock release")
	}
	assertWagering(t, env, grant.ID, 40, 0, WageringStatusActive)
	assertReleaseJournalCount(t, env, 0)
}

func TestConcurrentAccrueTurnoverReleasesOnce(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-accrual-race")
	const callers = 8
	start := make(chan struct{})
	type result struct {
		released []Grant
		err      error
	}
	results := make(chan result, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			released, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", fmt.Sprintf("bet-%d", i), 5)
			results <- result{released, err}
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	releasedCount := 0
	for res := range results {
		if res.err != nil {
			t.Fatal(res.err)
		}
		for _, released := range res.released {
			releasedCount++
			if released.ID != grant.ID {
				t.Fatalf("released=%+v want %s", released, grant.ID)
			}
		}
	}
	if releasedCount != 1 {
		t.Fatalf("released grants=%d want exactly one caller to complete release", releasedCount)
	}
	assertWagering(t, env, grant.ID, 40, 40, WageringStatusCompleted)
	assertReleaseJournalCount(t, env, 1)
	available, bonus := walletBalances(t, env, "t1", "u1", "CNY")
	if available != 20 || bonus != 0 {
		t.Fatalf("available/bonus=%d/%d want 20/0", available, bonus)
	}
}

func TestConcurrentZeroStakeAccrualReleasesOnce(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-zero-race")
	if _, err := env.store.AccrueTurnover(ctx, brokenLedger(t), "t1", "u1", "bet-outage", 40); !errors.Is(err, ErrLedgerUnavailable) {
		t.Fatalf("outage err=%v", err)
	}
	const callers = 8
	start := make(chan struct{})
	results := make(chan []Grant, callers)
	errs := make(chan error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			released, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", fmt.Sprintf("flush-%d", i), 0)
			results <- released
			errs <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	releasedCount := 0
	for released := range results {
		releasedCount += len(released)
	}
	if releasedCount != 1 {
		t.Fatalf("released grants=%d want 1", releasedCount)
	}
	assertWagering(t, env, grant.ID, 40, 40, WageringStatusCompleted)
	assertReleaseJournalCount(t, env, 1)
}

func TestConcurrentAccrualAndDirectReleaseConverge(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 100, 20, 2)
	grant := evaluateOneGrant(t, env, "dep-mixed-race")
	if _, err := env.store.AccrueTurnover(ctx, brokenLedger(t), "t1", "u1", "bet-outage", 40); !errors.Is(err, ErrLedgerUnavailable) {
		t.Fatalf("outage err=%v", err)
	}
	const callers = 8
	start := make(chan struct{})
	results := make(chan error, callers)
	released := make(chan []Grant, callers/2)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int, accrue bool) {
			defer wg.Done()
			<-start
			if accrue {
				grants, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", fmt.Sprintf("flush-%d", i), 0)
				released <- grants
				results <- err
				return
			}
			results <- env.store.Release(ctx, env.ledger, "t1", "u1", grant.ID)
		}(i, i%2 == 0)
	}
	close(start)
	wg.Wait()
	close(results)
	close(released)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	releasedCount := 0
	for grants := range released {
		releasedCount += len(grants)
	}
	if releasedCount > 1 {
		t.Fatalf("accrual callers reported %d releases want at most one", releasedCount)
	}
	assertWagering(t, env, grant.ID, 40, 40, WageringStatusCompleted)
	assertReleaseJournalCount(t, env, 1)
	assertReleasePosting(t, env, grant.ID, 20)
}

func TestEvaluateDepositConcurrentZeroTurnoverReleasesOnce(t *testing.T) {
	env := setupPromo(t)
	ctx := context.Background()
	seedFirstCampaign(t, env, 1, 20, 0)
	const callers = 8
	start := make(chan struct{})
	results := make(chan error, callers)
	ids := make(chan string, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 1, "dep-zero-concurrent")
			if err == nil && len(grants) == 1 && grants[0].Status == GrantStatusIssued {
				ids <- grants[0].ID
			}
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	close(ids)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	var id string
	idCount := 0
	for got := range ids {
		idCount++
		if id == "" {
			id = got
		} else if id != got {
			t.Fatalf("grant ids=%s,%s", id, got)
		}
	}
	if idCount != callers || id == "" {
		t.Fatalf("successful issued results=%d want %d", idCount, callers)
	}
	assertWagering(t, env, id, 0, 0, WageringStatusCompleted)
	assertReleaseJournalCount(t, env, 1)
}

func evaluateOneGrant(t *testing.T, env *testEnv, order string) Grant {
	t.Helper()
	grants, err := env.store.EvaluateDeposit(context.Background(), env.ledger, "t1", "u1", "CNY", 100, order)
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 1 || grants[0].Status != GrantStatusIssued {
		t.Fatalf("EvaluateDeposit(%s)=%+v want one issued grant", order, grants)
	}
	return grants[0]
}

func assertWagering(t *testing.T, env *testEnv, grantID string, required, accrued int64, status int16) {
	t.Helper()
	var gotRequired, gotAccrued int64
	var gotStatus int16
	if err := env.promoPool.QueryRow(context.Background(), `SELECT required_minor,accrued_minor,status FROM promo_wagering WHERE grant_id=$1`, grantID).
		Scan(&gotRequired, &gotAccrued, &gotStatus); err != nil {
		t.Fatal(err)
	}
	if gotRequired != required || gotAccrued != accrued || gotStatus != status {
		t.Fatalf("wagering=%d/%d/%d want required/accrued/status=%d/%d/%d", gotRequired, gotAccrued, gotStatus, required, accrued, status)
	}
}

func assertReleaseJournalCount(t *testing.T, env *testEnv, want int) {
	t.Helper()
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals WHERE journal_no LIKE 'promo-release:%'`); got != want {
		t.Fatalf("release journals=%d want %d", got, want)
	}
}

func assertReleasePosting(t *testing.T, env *testEnv, grantID string, reward int64) {
	t.Helper()
	rows, err := env.ledgerPool.Query(context.Background(), `
		SELECT p.bucket,p.direction,p.amount_minor
		FROM ledger_postings p JOIN ledger_accounts a ON a.id=p.account_id
		WHERE p.journal_id=(SELECT id FROM ledger_journals WHERE journal_no=$1) AND a.owner_type=1
		ORDER BY p.bucket DESC`, releaseJournalNo(grantID))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type posting struct {
		bucket    int
		direction string
		amount    int64
	}
	var got []posting
	for rows.Next() {
		var p posting
		if err := rows.Scan(&p.bucket, &p.direction, &p.amount); err != nil {
			t.Fatal(err)
		}
		got = append(got, p)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != (posting{4, "D", reward}) || got[1] != (posting{1, "C", reward}) {
		t.Fatalf("release wallet postings=%+v want bucket 4 D / bucket 1 C for %d", got, reward)
	}
}

func walletBalances(t *testing.T, env *testEnv, tenant, user, currency string) (int64, int64) {
	t.Helper()
	walletID, err := env.ledger.CreateAccount(context.Background(), tenant, user, currency)
	if err != nil {
		t.Fatal(err)
	}
	available, _, _, bonus, err := env.ledger.GetBalance(context.Background(), walletID)
	if err != nil {
		t.Fatal(err)
	}
	return available, bonus
}

func assertImmediatelyReleased(t *testing.T, env *testEnv, grant Grant) {
	t.Helper()
	assertWagering(t, env, grant.ID, 0, 0, WageringStatusCompleted)
	metadata := loadReleaseMetadata(t, env, grant.ID)
	if metadata.JournalNo != releaseJournalNo(grant.ID) || metadata.ReleasedAt == nil {
		t.Fatalf("release metadata=%+v", metadata)
	}
	assertReleaseJournalCount(t, env, 1)
	assertReleasePosting(t, env, grant.ID, grant.RewardMinor)
	available, bonus := walletBalances(t, env, grant.TenantID, grant.UserID, grant.Currency)
	if available != grant.RewardMinor || bonus != 0 {
		t.Fatalf("available/bonus=%d/%d want %d/0", available, bonus, grant.RewardMinor)
	}
	if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 2 {
		t.Fatalf("journals=%d want one grant and one release journal", got)
	}
}

type releaseMetadata struct {
	JournalNo  string
	ReleasedAt *time.Time
}

func loadReleaseMetadata(t *testing.T, env *testEnv, grantID string) releaseMetadata {
	t.Helper()
	var metadata releaseMetadata
	if err := env.promoPool.QueryRow(context.Background(), `SELECT release_journal_no,released_at FROM promo_wagering WHERE grant_id=$1`, grantID).
		Scan(&metadata.JournalNo, &metadata.ReleasedAt); err != nil {
		t.Fatal(err)
	}
	return metadata
}

func installReleaseFailure(t *testing.T, env *testEnv) func() {
	t.Helper()
	_, err := env.ledgerPool.Exec(context.Background(), `
		CREATE OR REPLACE FUNCTION reject_test_promo_release() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.journal_no LIKE 'promo-release:%' THEN
				RAISE EXCEPTION 'test promo release ledger outage';
			END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER reject_test_promo_release BEFORE INSERT ON ledger_journals
		FOR EACH ROW EXECUTE FUNCTION reject_test_promo_release();`)
	if err != nil {
		t.Fatalf("install release failure trigger: %v", err)
	}
	var once sync.Once
	drop := func() {
		once.Do(func() {
			if _, err := env.ledgerPool.Exec(context.Background(), `
				DROP TRIGGER IF EXISTS reject_test_promo_release ON ledger_journals;
				DROP FUNCTION IF EXISTS reject_test_promo_release();`); err != nil {
				t.Errorf("drop release failure trigger: %v", err)
			}
		})
	}
	t.Cleanup(drop)
	return drop
}

func waitForAccrualLock(t *testing.T, ctx context.Context, env *testEnv, lockKey int64) {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int
		if err := env.promoPool.QueryRow(ctx, `
			SELECT count(*) FROM pg_locks waiter
			JOIN pg_stat_activity activity ON activity.pid=waiter.pid
			WHERE waiter.locktype='advisory'
				AND waiter.database=(SELECT oid FROM pg_database WHERE datname=current_database())
				AND waiter.classid=(($1::bigint >> 32) & 4294967295)::oid
				AND waiter.objid=($1::bigint & 4294967295)::oid
				AND NOT waiter.granted
				AND activity.wait_event_type='Lock'
				AND activity.wait_event='advisory'
				AND activity.query LIKE '%pg_advisory_xact_lock%'`, lockKey).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("accrual did not wait on advisory lock")
		case <-ticker.C:
		}
	}
}
