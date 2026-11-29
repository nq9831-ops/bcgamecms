package canada28

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"bcgame/internal/draw"
)

func seedScheduler(t *testing.T, env *testEnv, closesAt, drawsAt time.Time) {
	t.Helper()
	env.seed(t, closesAt, drawsAt)
	if _, err := env.pool.Exec(context.Background(), `DELETE FROM rounds WHERE id='round-ca'`); err != nil {
		t.Fatal(err)
	}
}

func createScheduledPeriod(t *testing.T, env *testEnv, tenantID, tableID, id string, periodNo int64, opensAt, closesAt, drawsAt time.Time) Period {
	t.Helper()
	ctx := context.Background()
	periodTable := tableID + "-" + id
	if _, err := env.pool.Exec(ctx, `INSERT INTO game_tables (id,tenant_id,game_id,currency,min_bet_minor,max_bet_minor,status) VALUES ($1,$2,'canada28','CNY',1,1000000,1)`, periodTable, tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO rounds (id,tenant_id,table_id,round_no,status,opened_at,lock_at,draw_at) VALUES ($1,$2,$3,$4,1,$5,$6,$7)`, id, tenantID, periodTable, periodNo, opensAt, closesAt, drawsAt); err != nil {
		t.Fatal(err)
	}
	period, err := env.service.CreatePeriod(ctx, CreatePeriodInput{TenantID: tenantID, RoundID: id, TableID: periodTable, PeriodNo: periodNo, BettingOpensAt: opensAt, BettingClosesAt: closesAt, DrawAt: drawsAt})
	if err != nil {
		t.Fatal(err)
	}
	return period
}

func systemLifecycleAudits(t *testing.T, env *testEnv, periodID string) int {
	t.Helper()
	var count int
	if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM canada28_admin_audits WHERE actor='system' AND ref=$1 AND action IN ('period.close','period.reveal','period.settle')`, periodID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestAdvanceDuePeriodsSettlesDuePeriodWithBetAndSystemAudits(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	seedScheduler(t, env, now.Add(-2*time.Hour), now.Add(-time.Hour))
	ctx := context.Background()
	period := createScheduledPeriod(t, env, "t1", "table-ca", "due-1", 1, now.Add(-3*time.Hour), now.Add(-2*time.Hour), now.Add(-time.Hour))
	snapshot := fmt.Sprintf(`{"game_id":"canada28","selection":"number:0","multiplier_bps":270000,"odds_version":1,"config_hash":%q}`, DefaultOdds().ConfigHash())
	if _, err := env.games.PlaceBet(ctx, env.ledger, "t1", "u1", period.ID, GameID, period.TableID, "CNY", 1000, snapshot, "canada28.selection", "number:0", "due-win"); err != nil {
		t.Fatal(err)
	}

	stats, err := env.service.AdvanceDuePeriods(ctx, "t1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Scanned != 1 || stats.Closed != 1 || stats.Revealed != 1 || stats.Settled != 1 || stats.Failed != 0 || stats.PayoutMinor != 27000 {
		t.Fatalf("AdvanceDuePeriods = %+v", stats)
	}
	got, err := env.service.GetPeriod(ctx, "t1", period.ID)
	if err != nil || got.Status != draw.StatusSettled || got.Digits != [3]int{0, 0, 0} {
		t.Fatalf("period after advance = %+v, %v", got, err)
	}
	var roundStatus int16
	if err := env.pool.QueryRow(ctx, `SELECT status FROM rounds WHERE id=$1`, period.ID).Scan(&roundStatus); err != nil || roundStatus != 6 {
		t.Fatalf("round status = %d, %v", roundStatus, err)
	}
	rows, err := env.pool.Query(ctx, `SELECT actor,action FROM canada28_admin_audits WHERE ref=$1 AND action IN ('period.close','period.reveal','period.settle') ORDER BY id`, period.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var actions []string
	for rows.Next() {
		var actor, action string
		if err := rows.Scan(&actor, &action); err != nil {
			t.Fatal(err)
		}
		if actor != "system" {
			t.Fatalf("scheduler audit actor = %q", actor)
		}
		actions = append(actions, action)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(actions) != "[period.close period.reveal period.settle]" {
		t.Fatalf("scheduler audit actions = %v", actions)
	}
	rows.Close()
	audits := systemLifecycleAudits(t, env, period.ID)
	stats, err = env.service.AdvanceDuePeriods(ctx, "t1", 10)
	if err != nil || stats.Scanned != 0 {
		t.Fatalf("repeated AdvanceDuePeriods = %+v, %v", stats, err)
	}
	if systemLifecycleAudits(t, env, period.ID) != audits {
		t.Fatal("repeated advance duplicated lifecycle audits")
	}
}

func TestAdvanceDuePeriodsAdvancesUpcomingPeriodAfterDeadline(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	seedScheduler(t, env, now.Add(-2*time.Hour), now.Add(-time.Hour))
	ctx := context.Background()
	period := createScheduledPeriod(t, env, "t1", "table-ca", "upcoming-due", 1, now.Add(-3*time.Hour), now.Add(-2*time.Hour), now.Add(-time.Hour))
	// Model a committed draw whose betting-open transition was never run before
	// the scheduler discovered it. Its schedule is already in the past.
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE draws SET status='upcoming' WHERE id=$1`, period.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE rounds SET status=1 WHERE id=$1`, period.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	stats, err := env.service.AdvanceDuePeriods(ctx, "t1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Scanned != 1 || stats.Closed != 1 || stats.Revealed != 1 || stats.Settled != 1 {
		t.Fatalf("AdvanceDuePeriods = %+v", stats)
	}
	got, err := env.service.GetPeriod(ctx, "t1", period.ID)
	if err != nil || got.Status != draw.StatusSettled {
		t.Fatalf("upcoming period after advance = %+v, %v", got, err)
	}
}

func TestAdvanceDuePeriodsDoesNotRevealBeforeDeadline(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	seedScheduler(t, env, now.Add(time.Hour), now.Add(2*time.Hour))
	ctx := context.Background()
	period := createScheduledPeriod(t, env, "t1", "table-ca", "future", 1, now.Add(-time.Hour), now.Add(time.Hour), now.Add(2*time.Hour))

	stats, err := env.service.AdvanceDuePeriods(ctx, "t1", 10)
	if err != nil || stats.Scanned != 0 {
		t.Fatalf("AdvanceDuePeriods = %+v, %v", stats, err)
	}
	got, err := env.service.GetPeriod(ctx, "t1", period.ID)
	if err != nil || got.Status != draw.StatusBettingOpen || got.RevealedAt != nil {
		t.Fatalf("future period after advance = %+v, %v", got, err)
	}
	if audits := systemLifecycleAudits(t, env, period.ID); audits != 0 {
		t.Fatalf("future period received %d lifecycle audits", audits)
	}
}

func TestAdvanceDuePeriodsSkipsSettledAndVoidedPeriods(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	seedScheduler(t, env, now.Add(-2*time.Hour), now.Add(-time.Hour))
	ctx := context.Background()
	settled := createScheduledPeriod(t, env, "t1", "table-ca", "settled", 1, now.Add(-3*time.Hour), now.Add(-2*time.Hour), now.Add(-time.Hour))
	voided := createScheduledPeriod(t, env, "t1", "table-ca", "voided", 2, now.Add(-3*time.Hour), now.Add(-2*time.Hour), now.Add(-time.Hour))
	for _, period := range []Period{settled, voided} {
		if _, err := env.service.CloseBetting(ctx, "t1", period.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := env.service.Reveal(ctx, "t1", period.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.service.Settle(ctx, "t1", settled.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Void(ctx, "t1", voided.ID, "operator cancellation"); err != nil {
		t.Fatal(err)
	}
	settledAudits := systemLifecycleAudits(t, env, settled.ID)
	voidedAudits := systemLifecycleAudits(t, env, voided.ID)

	stats, err := env.service.AdvanceDuePeriods(ctx, "t1", 10)
	if err != nil || stats.Scanned != 0 {
		t.Fatalf("AdvanceDuePeriods = %+v, %v", stats, err)
	}
	if got, _ := env.service.GetPeriod(ctx, "t1", settled.ID); got.Status != draw.StatusSettled {
		t.Fatalf("settled period changed to %s", got.Status)
	}
	if got, _ := env.service.GetPeriod(ctx, "t1", voided.ID); got.Status != draw.StatusVoided {
		t.Fatalf("voided period changed to %s", got.Status)
	}
	if systemLifecycleAudits(t, env, settled.ID) != settledAudits || systemLifecycleAudits(t, env, voided.ID) != voidedAudits {
		t.Fatal("terminal period received additional lifecycle audits")
	}
}

func TestAdvanceDuePeriodsContinuesAfterPeriodFailure(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	seedScheduler(t, env, now.Add(-2*time.Hour), now.Add(-time.Hour))
	ctx := context.Background()
	failed := createScheduledPeriod(t, env, "t1", "table-ca", "failed", 1, now.Add(-4*time.Hour), now.Add(-3*time.Hour), now.Add(-2*time.Hour))
	later := createScheduledPeriod(t, env, "t1", "table-ca", "later", 2, now.Add(-3*time.Hour), now.Add(-2*time.Hour), now.Add(-time.Hour))
	if _, err := env.service.CloseBetting(ctx, "t1", failed.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE rounds SET status=2 WHERE id=$1`, failed.ID); err != nil {
		t.Fatal(err)
	}

	stats, err := env.service.AdvanceDuePeriods(ctx, "t1", 10)
	if err == nil || !strings.Contains(err.Error(), failed.ID) || !strings.Contains(err.Error(), "period.reveal") || !errors.Is(err, draw.ErrInvalidTransition) {
		t.Fatalf("AdvanceDuePeriods error = %v", err)
	}
	if stats.Scanned != 2 || stats.Failed != 1 || stats.Settled != 1 || stats.Revealed != 1 {
		t.Fatalf("AdvanceDuePeriods = %+v", stats)
	}
	if got, _ := env.service.GetPeriod(ctx, "t1", failed.ID); got.Status != draw.StatusBettingClosed {
		t.Fatalf("failed period status = %s", got.Status)
	}
	if got, _ := env.service.GetPeriod(ctx, "t1", later.ID); got.Status != draw.StatusSettled {
		t.Fatalf("later period status = %s", got.Status)
	}
}

func TestAdvanceDuePeriodsLimitAndTenantIsolation(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	now := time.Now()
	seedScheduler(t, env, now.Add(-2*time.Hour), now.Add(-time.Hour))
	ctx := context.Background()
	if _, err := env.pool.Exec(ctx, `INSERT INTO game_tables (id,tenant_id,game_id,currency,min_bet_minor,max_bet_minor,status) VALUES ('table-other','t2','canada28','CNY',1,1000000,1)`); err != nil {
		t.Fatal(err)
	}
	first := createScheduledPeriod(t, env, "t1", "table-ca", "first", 1, now.Add(-4*time.Hour), now.Add(-3*time.Hour), now.Add(-2*time.Hour))
	second := createScheduledPeriod(t, env, "t1", "table-ca", "second", 2, now.Add(-3*time.Hour), now.Add(-2*time.Hour), now.Add(-time.Hour))
	third := createScheduledPeriod(t, env, "t1", "table-ca", "third", 3, now.Add(-time.Hour), now.Add(-30*time.Minute), now.Add(time.Hour))
	other := createScheduledPeriod(t, env, "t2", "table-other", "other-tenant", 1, now.Add(-4*time.Hour), now.Add(-3*time.Hour), now.Add(-2*time.Hour))

	stats, err := env.service.AdvanceDuePeriods(ctx, "t1", 2)
	if err != nil || stats.Scanned != 2 || stats.Settled != 2 {
		t.Fatalf("AdvanceDuePeriods = %+v, %v", stats, err)
	}
	for _, period := range []Period{first, second} {
		if got, _ := env.service.GetPeriod(ctx, "t1", period.ID); got.Status != draw.StatusSettled {
			t.Errorf("period %s status = %s, want settled", period.ID, got.Status)
		}
	}
	if got, _ := env.service.GetPeriod(ctx, "t1", third.ID); got.Status != draw.StatusBettingOpen {
		t.Errorf("period beyond limit status = %s, want betting_open", got.Status)
	}
	if got, _ := env.service.GetPeriod(ctx, "t2", other.ID); got.Status != draw.StatusBettingOpen {
		t.Errorf("other tenant period status = %s, want betting_open", got.Status)
	}
	if audits := systemLifecycleAudits(t, env, other.ID); audits != 0 {
		t.Errorf("other tenant period received %d lifecycle audits", audits)
	}
}
