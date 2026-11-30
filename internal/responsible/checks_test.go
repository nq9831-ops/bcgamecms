package responsible

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// enforcementNow is the fixed service time used by the enforcement and
// statistics tests: Wednesday 2026-12-16 10:00 UTC. The ISO week starts on
// Monday 2026-12-14 and the calendar month on 2026-12-01.
var enforcementNow = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

// newEnforcedService builds a service over a fresh responsible/game/deposit
// environment with a controllable clock.
func newEnforcedService(t *testing.T, now time.Time, cfg Config) (*Service, *testEnv, *testClock) {
	t.Helper()
	env := newTestEnvNamed(t)
	clock := &testClock{now: now}
	if cfg.LimitIncreaseDelay == 0 {
		cfg.LimitIncreaseDelay = 24 * time.Hour
	}
	svc, err := NewService(env.pool, env.gamePool, env.depositPool, cfg, WithClock(clock))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc, env, clock
}

// requireViolation asserts that err is a Violation with the given code and
// HTTP status.
func requireViolation(t *testing.T, err error, code string, status int) {
	t.Helper()
	var v *Violation
	if !errors.As(err, &v) {
		t.Fatalf("expected %s violation, got %v", code, err)
	}
	if v.Code != code || v.HTTPStatus != status {
		t.Fatalf("violation = %s/%d, want %s/%d", v.Code, v.HTTPStatus, code, status)
	}
}

// insertDepositOrder writes a deposit_orders row used by the limit and
// statistics queries.
func insertDepositOrder(t *testing.T, pool *pgxpool.Pool, id, tenantID, userID, currency string, amountMinor int64, status int16, createdAt time.Time) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO deposit_orders
		(id, tenant_id, user_id, channel_id, amount_minor, currency, status,
		 idempotency_key, expires_at, created_at)
		VALUES ($1, $2, $3, 'ch1', $4, $5, $6, $7, $8, $9)`,
		id, tenantID, userID, amountMinor, currency, status, id+"-idem",
		createdAt.Add(time.Hour), createdAt)
	if err != nil {
		t.Fatalf("insert deposit %s: %v", id, err)
	}
}

// insertBetsRow writes a bets row (the shared table of slot, tablegame and
// canada28) used by rg_wager_facts.
func insertBetsRow(t *testing.T, pool *pgxpool.Pool, id, tenantID, userID, currency string, stake, payout int64, status int16, placedAt time.Time, settledAt *time.Time) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO bets
		(id, tenant_id, user_id, round_id, game_id, table_id, currency,
		 total_stake_minor, total_payout_minor, odds_snapshot, status, placed_at, settled_at)
		VALUES ($1, $2, $3, 'r1', 'g1', 'tb1', $4, $5, $6, '{}'::jsonb, $7, $8, $9)`,
		id, tenantID, userID, currency, stake, payout, status, placedAt, settledAt)
	if err != nil {
		t.Fatalf("insert bets row %s: %v", id, err)
	}
}

// insertAviatorBet writes an aviator_bets row used by rg_wager_facts.
func insertAviatorBet(t *testing.T, pool *pgxpool.Pool, id, tenantID, userID, currency string, stake, payout int64, status string, createdAt time.Time, settledAt *time.Time) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO aviator_bets
		(id, tenant_id, user_id, round_id, currency, stake_minor, idempotency_key,
		 status, payout_minor, created_at, settled_at)
		VALUES ($1, $2, $3, 'r1', $4, $5, $6, $7, $8, $9, $10)`,
		id, tenantID, userID, currency, stake, id+"-idem", status, payout, createdAt, settledAt)
	if err != nil {
		t.Fatalf("insert aviator bet %s: %v", id, err)
	}
}

// insertRacingBet writes a racing_bets row used by rg_wager_facts.
func insertRacingBet(t *testing.T, pool *pgxpool.Pool, id, tenantID, userID, currency string, stake, payout int64, status string, createdAt time.Time, settledAt *time.Time) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO racing_bets
		(id, tenant_id, user_id, round_id, currency, stake_minor, idempotency_key,
		 market, selection, odds_bps, status, payout_minor, created_at, settled_at)
		VALUES ($1, $2, $3, 'r1', $4, $5, $6, 'win', 'horse-1', 20000, $7, $8, $9, $10)`,
		id, tenantID, userID, currency, stake, id+"-idem", status, payout, createdAt, settledAt)
	if err != nil {
		t.Fatalf("insert racing bet %s: %v", id, err)
	}
}

// seedUsageSession writes the online time of one client session.
func seedUsageSession(t *testing.T, pool *pgxpool.Pool, tenantID, userID, sessionID string, onlineSeconds int64, lastHeartbeat time.Time) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO rg_usage_sessions
		(tenant_id, user_id, client_session_id, online_seconds, last_heartbeat_at, last_counted_at)
		VALUES ($1, $2, $3, $4, $5, $5)`,
		tenantID, userID, sessionID, onlineSeconds, lastHeartbeat)
	if err != nil {
		t.Fatalf("seed usage session %s: %v", sessionID, err)
	}
}

// seedDailyUsage writes the accumulated online time of one UTC day.
func seedDailyUsage(t *testing.T, pool *pgxpool.Pool, tenantID, userID string, usageDate time.Time, onlineSeconds int64) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO rg_usage_daily
		(tenant_id, user_id, usage_date, online_seconds, last_heartbeat_at)
		VALUES ($1, $2, $3::date, $4, $5)`,
		tenantID, userID, usageDate.Format("2006-01-02"), onlineSeconds, usageDate)
	if err != nil {
		t.Fatalf("seed daily usage %s: %v", usageDate.Format("2006-01-02"), err)
	}
}

// setTestLimit is SetLimit with an int64 value.
func setTestLimit(t *testing.T, svc *Service, tenantID, userID, currency string, kind Kind, period Period, value int64) {
	t.Helper()
	if _, _, err := svc.SetLimit(context.Background(), tenantID, userID, currency, kind, period, int64Ptr(value), userID); err != nil {
		t.Fatalf("set limit %d/%d: %v", kind, period, err)
	}
}

func TestCheckDepositWindowLimits(t *testing.T) {
	svc, env, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	cases := []struct {
		user        string
		period      Period
		existingAt  time.Time
		passAmount  int64
		blockAmount int64
	}{
		// 600 already deposited inside the period, limit 1000.
		{"dep-day", PeriodDay, enforcementNow.Add(-time.Hour), 400, 401},
		{"dep-week", PeriodWeek, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), 400, 401},
		{"dep-month", PeriodMonth, time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC), 400, 401},
	}
	for _, tc := range cases {
		t.Run(tc.user, func(t *testing.T) {
			setTestLimit(t, svc, "t1", tc.user, "USDT", KindDeposit, tc.period, 1000)
			insertDepositOrder(t, env.depositPool, tc.user+"-d1", "t1", tc.user, "USDT", 600, 2, tc.existingAt)
			if err := svc.CheckDeposit(ctx, "t1", tc.user, "USDT", tc.passAmount); err != nil {
				t.Fatalf("deposit %d with 600 used against 1000: %v", tc.passAmount, err)
			}
			requireViolation(t, svc.CheckDeposit(ctx, "t1", tc.user, "USDT", tc.blockAmount), "RG_LIMIT_EXCEEDED", 422)
		})
	}

	// Records outside the window do not count: the same 600 from Tuesday is
	// outside the day window but inside the week and month windows.
	if err := svc.CheckDeposit(ctx, "t1", "dep-week", "USDT", 400); err != nil {
		t.Fatalf("week window deposit rejected: %v", err)
	}
	// A day limit ignores deposits made on earlier days.
	setTestLimit(t, svc, "t1", "dep-day-old", "USDT", KindDeposit, PeriodDay, 1000)
	insertDepositOrder(t, env.depositPool, "dep-day-old-d1", "t1", "dep-day-old", "USDT", 600, 2,
		time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	if err := svc.CheckDeposit(ctx, "t1", "dep-day-old", "USDT", 1000); err != nil {
		t.Fatalf("yesterday deposit counted against today: %v", err)
	}

	// Only statuses 1,2,3,4,7 count.
	setTestLimit(t, svc, "t1", "dep-status", "USDT", KindDeposit, PeriodDay, 1000)
	insertDepositOrder(t, env.depositPool, "dep-status-d1", "t1", "dep-status", "USDT", 600, 5, enforcementNow.Add(-time.Hour))
	if err := svc.CheckDeposit(ctx, "t1", "dep-status", "USDT", 1000); err != nil {
		t.Fatalf("status 5 deposit counted: %v", err)
	}
	insertDepositOrder(t, env.depositPool, "dep-status-d2", "t1", "dep-status", "USDT", 600, 7, enforcementNow.Add(-time.Hour))
	requireViolation(t, svc.CheckDeposit(ctx, "t1", "dep-status", "USDT", 401), "RG_LIMIT_EXCEEDED", 422)

	// Currency isolation: another currency does not count.
	setTestLimit(t, svc, "t1", "dep-currency", "USDT", KindDeposit, PeriodDay, 1000)
	insertDepositOrder(t, env.depositPool, "dep-currency-btc", "t1", "dep-currency", "BTC", 900, 1, enforcementNow.Add(-time.Hour))
	if err := svc.CheckDeposit(ctx, "t1", "dep-currency", "USDT", 1000); err != nil {
		t.Fatalf("other currency counted: %v", err)
	}

	// No configured limit at all: unlimited.
	if err := svc.CheckDeposit(ctx, "t1", "dep-none", "USDT", 1<<40); err != nil {
		t.Fatalf("unlimited user rejected: %v", err)
	}
}

func TestCheckDepositZeroLimit(t *testing.T) {
	svc, _, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	setTestLimit(t, svc, "t1", "u1", "USDT", KindDeposit, PeriodDay, 0)
	if err := svc.CheckDeposit(ctx, "t1", "u1", "USDT", 0); err != nil {
		t.Fatalf("zero amount against zero limit rejected: %v", err)
	}
	requireViolation(t, svc.CheckDeposit(ctx, "t1", "u1", "USDT", 1), "RG_LIMIT_EXCEEDED", 422)
	if err := svc.CheckDeposit(ctx, "t1", "u1", "USDT", -1); err == nil {
		t.Fatal("negative deposit accepted")
	}
}

func TestCheckDepositRestriction(t *testing.T) {
	svc, _, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	if _, err := svc.StartSelfExclusion(ctx, "t1", "excl", 0, "excl"); err != nil {
		t.Fatalf("self exclusion: %v", err)
	}
	requireViolation(t, svc.CheckDeposit(ctx, "t1", "excl", "USDT", 100), "RG_SELF_EXCLUDED", 403)

	if _, err := svc.StartCoolingOff(ctx, "t1", "cool", 24*time.Hour, "cool"); err != nil {
		t.Fatalf("cooling off: %v", err)
	}
	requireViolation(t, svc.CheckDeposit(ctx, "t1", "cool", "USDT", 100), "RG_COOLING_OFF", 403)
}

func TestCheckBetCountsAllWagerSources(t *testing.T) {
	svc, env, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	setTestLimit(t, svc, "t1", "u1", "USDT", KindWager, PeriodDay, 1000)
	settled := enforcementNow.Add(-time.Hour)
	insertBetsRow(t, env.gamePool, "b1", "t1", "u1", "USDT", 600, 0, 4, enforcementNow.Add(-2*time.Hour), &settled)
	insertAviatorBet(t, env.gamePool, "a1", "t1", "u1", "USDT", 300, 0, "settled", enforcementNow.Add(-3*time.Hour), &settled)
	insertRacingBet(t, env.gamePool, "r1", "t1", "u1", "USDT", 200, 0, "placed", enforcementNow.Add(-30*time.Minute), nil)
	requireViolation(t, svc.CheckBet(ctx, "t1", "u1", "USDT", 1), "RG_LIMIT_EXCEEDED", 422)

	// Exactly touching the limit is allowed; one more minor unit is not.
	setTestLimit(t, svc, "t1", "u2", "USDT", KindWager, PeriodDay, 1000)
	insertBetsRow(t, env.gamePool, "b2", "t1", "u2", "USDT", 600, 0, 2, enforcementNow.Add(-2*time.Hour), nil)
	if err := svc.CheckBet(ctx, "t1", "u2", "USDT", 400); err != nil {
		t.Fatalf("bet up to the limit rejected: %v", err)
	}
	requireViolation(t, svc.CheckBet(ctx, "t1", "u2", "USDT", 401), "RG_LIMIT_EXCEEDED", 422)

	// Voided wagers, settled wagers outside the window and other currencies
	// are not counted.
	setTestLimit(t, svc, "t1", "u3", "USDT", KindWager, PeriodDay, 1000)
	insertRacingBet(t, env.gamePool, "r3", "t1", "u3", "USDT", 900, 0, "voided", enforcementNow.Add(-time.Hour), nil)
	insertBetPlacedYesterday(t, env.gamePool, "b3", "t1", "u3")
	insertBetsRow(t, env.gamePool, "b3btc", "t1", "u3", "BTC", 900, 0, 2, enforcementNow.Add(-time.Hour), nil)
	if err := svc.CheckBet(ctx, "t1", "u3", "USDT", 1000); err != nil {
		t.Fatalf("excluded wagers counted: %v", err)
	}
}

// insertBetPlacedYesterday writes a counted bet from the previous UTC day.
func insertBetPlacedYesterday(t *testing.T, pool *pgxpool.Pool, id, tenantID, userID string) {
	t.Helper()
	insertBetsRow(t, pool, id, tenantID, userID, "USDT", 900, 0, 2,
		time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), nil)
}

func TestCheckBetLossLimit(t *testing.T) {
	svc, env, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	// Net loss is max(-(payout-stake), 0) over wagers settled inside the window.
	setTestLimit(t, svc, "t1", "u1", "USDT", KindLoss, PeriodDay, 1000)
	settled := enforcementNow.Add(-time.Hour)
	insertBetsRow(t, env.gamePool, "l1", "t1", "u1", "USDT", 800, 0, 4, enforcementNow.Add(-2*time.Hour), &settled)
	if err := svc.CheckBet(ctx, "t1", "u1", "USDT", 5000); err != nil {
		t.Fatalf("loss below the limit rejected: %v", err)
	}
	insertBetsRow(t, env.gamePool, "l2", "t1", "u1", "USDT", 300, 0, 4, enforcementNow.Add(-2*time.Hour), &settled)
	requireViolation(t, svc.CheckBet(ctx, "t1", "u1", "USDT", 1), "RG_LIMIT_EXCEEDED", 422)

	// Wins offset losses: +300 and -1000 settle to -700.
	setTestLimit(t, svc, "t1", "u2", "USDT", KindLoss, PeriodDay, 1000)
	insertBetsRow(t, env.gamePool, "w1", "t1", "u2", "USDT", 500, 800, 4, enforcementNow.Add(-2*time.Hour), &settled)
	insertBetsRow(t, env.gamePool, "w2", "t1", "u2", "USDT", 1000, 0, 4, enforcementNow.Add(-2*time.Hour), &settled)
	if err := svc.CheckBet(ctx, "t1", "u2", "USDT", 1); err != nil {
		t.Fatalf("net win counted as loss: %v", err)
	}

	// Settled outside the window and unsettled wagers are ignored.
	setTestLimit(t, svc, "t1", "u3", "USDT", KindLoss, PeriodDay, 1000)
	yesterday := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	insertBetsRow(t, env.gamePool, "o1", "t1", "u3", "USDT", 5000, 0, 4, yesterday, &yesterday)
	insertBetsRow(t, env.gamePool, "o2", "t1", "u3", "USDT", 5000, 0, 2, enforcementNow.Add(-time.Hour), nil)
	if err := svc.CheckBet(ctx, "t1", "u3", "USDT", 1); err != nil {
		t.Fatalf("stale loss counted: %v", err)
	}

	// Sitting exactly at the cap blocks the next bet. Only settled wagers count
	// towards the loss, so accepting a bet at spent == limit would let a player
	// place unlimited unsettled bets that can all lose. Duration limits already
	// block at their threshold; the loss limit must do the same.
	setTestLimit(t, svc, "t1", "u-loss-eq", "USDT", KindLoss, PeriodDay, 1000)
	insertBetsRow(t, env.gamePool, "eq1", "t1", "u-loss-eq", "USDT", 1000, 0, 4, enforcementNow.Add(-2*time.Hour), &settled)
	requireViolation(t, svc.CheckBet(ctx, "t1", "u-loss-eq", "USDT", 1), "RG_LIMIT_EXCEEDED", 422)
	// Even a zero stake is refused once the cap is reached.
	requireViolation(t, svc.CheckBet(ctx, "t1", "u-loss-eq", "USDT", 0), "RG_LIMIT_EXCEEDED", 422)

	// One minor unit below the cap still allows play.
	setTestLimit(t, svc, "t1", "u-loss-below", "USDT", KindLoss, PeriodDay, 1000)
	insertBetsRow(t, env.gamePool, "below1", "t1", "u-loss-below", "USDT", 999, 0, 4, enforcementNow.Add(-2*time.Hour), &settled)
	if err := svc.CheckBet(ctx, "t1", "u-loss-below", "USDT", 1); err != nil {
		t.Fatalf("loss one unit below the limit rejected: %v", err)
	}

	// A zero loss limit blocks immediately, matching the zero deposit limit.
	setTestLimit(t, svc, "t1", "u-loss-zero", "USDT", KindLoss, PeriodDay, 0)
	requireViolation(t, svc.CheckBet(ctx, "t1", "u-loss-zero", "USDT", 1), "RG_LIMIT_EXCEEDED", 422)
}

// TestMoneyLimitsAllowLandingExactlyOnLimit pins the deposit and wager semantics
// that the loss-limit threshold fix must not over-tighten: reaching a deposit or
// wager limit exactly with the final transaction is legitimate, only overshooting
// it is refused.
func TestMoneyLimitsAllowLandingExactlyOnLimit(t *testing.T) {
	svc, env, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	// Deposit: 600 already deposited, a 400 deposit lands exactly on 1000.
	setTestLimit(t, svc, "t1", "dep-exact", "USDT", KindDeposit, PeriodDay, 1000)
	insertDepositOrder(t, env.depositPool, "dep-exact-d1", "t1", "dep-exact", "USDT", 600, 2, enforcementNow.Add(-time.Hour))
	if err := svc.CheckDeposit(ctx, "t1", "dep-exact", "USDT", 400); err != nil {
		t.Fatalf("deposit landing exactly on the limit rejected: %v", err)
	}
	requireViolation(t, svc.CheckDeposit(ctx, "t1", "dep-exact", "USDT", 401), "RG_LIMIT_EXCEEDED", 422)

	// Wager: 600 already wagered, a 400 stake lands exactly on 1000.
	setTestLimit(t, svc, "t1", "wager-exact", "USDT", KindWager, PeriodDay, 1000)
	insertBetsRow(t, env.gamePool, "wager-exact-b1", "t1", "wager-exact", "USDT", 600, 0, 2, enforcementNow.Add(-time.Hour), nil)
	if err := svc.CheckBet(ctx, "t1", "wager-exact", "USDT", 400); err != nil {
		t.Fatalf("bet landing exactly on the wager limit rejected: %v", err)
	}
	requireViolation(t, svc.CheckBet(ctx, "t1", "wager-exact", "USDT", 401), "RG_LIMIT_EXCEEDED", 422)
}

func TestCheckBetDurationLimits(t *testing.T) {
	svc, env, _ := newEnforcedService(t, enforcementNow, Config{
		SessionActiveWindow: 5 * time.Minute,
		HeartbeatMaxGap:     2 * time.Minute,
	})
	ctx := context.Background()

	// Session duration limit (kind 4 / period 4).
	setTestLimit(t, svc, "t1", "u-session", "USDT", KindSessionDuration, PeriodSession, 3600)
	seedUsageSession(t, env.pool, "t1", "u-session", "s1", 3600, enforcementNow.Add(-30*time.Second))
	requireViolation(t, svc.CheckBet(ctx, "t1", "u-session", "USDT", 1), "RG_SESSION_LIMIT", 403)
	seedUsageSession(t, env.pool, "t1", "u-session-ok", "s1", 3599, enforcementNow.Add(-30*time.Second))
	setTestLimit(t, svc, "t1", "u-session-ok", "USDT", KindSessionDuration, PeriodSession, 3600)
	if err := svc.CheckBet(ctx, "t1", "u-session-ok", "USDT", 1); err != nil {
		t.Fatalf("session below the limit rejected: %v", err)
	}
	// A session that went quiet longer than the active window no longer counts.
	seedUsageSession(t, env.pool, "t1", "u-session-stale", "s1", 7200, enforcementNow.Add(-10*time.Minute))
	setTestLimit(t, svc, "t1", "u-session-stale", "USDT", KindSessionDuration, PeriodSession, 3600)
	if err := svc.CheckBet(ctx, "t1", "u-session-stale", "USDT", 1); err != nil {
		t.Fatalf("stale session rejected: %v", err)
	}

	// Daily duration limit (kind 5 / period 1).
	setTestLimit(t, svc, "t1", "u-daily", "USDT", KindDailyDuration, PeriodDay, 1800)
	seedDailyUsage(t, env.pool, "t1", "u-daily", enforcementNow, 1800)
	requireViolation(t, svc.CheckBet(ctx, "t1", "u-daily", "USDT", 1), "RG_DAILY_DURATION_LIMIT", 403)
	setTestLimit(t, svc, "t1", "u-daily-ok", "USDT", KindDailyDuration, PeriodDay, 1800)
	seedDailyUsage(t, env.pool, "t1", "u-daily-ok", enforcementNow, 1799)
	if err := svc.CheckBet(ctx, "t1", "u-daily-ok", "USDT", 1); err != nil {
		t.Fatalf("daily usage below the limit rejected: %v", err)
	}
	// Yesterday's usage does not count against today's limit.
	setTestLimit(t, svc, "t1", "u-daily-old", "USDT", KindDailyDuration, PeriodDay, 1800)
	seedDailyUsage(t, env.pool, "t1", "u-daily-old", time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC), 86400)
	if err := svc.CheckBet(ctx, "t1", "u-daily-old", "USDT", 1); err != nil {
		t.Fatalf("yesterday usage counted: %v", err)
	}
}

func TestCheckBetRestrictionPrecedesLimits(t *testing.T) {
	svc, _, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	if _, err := svc.StartCoolingOff(ctx, "t1", "u1", 24*time.Hour, "u1"); err != nil {
		t.Fatalf("cooling off: %v", err)
	}
	setTestLimit(t, svc, "t1", "u1", "USDT", KindWager, PeriodDay, 1000)
	requireViolation(t, svc.CheckBet(ctx, "t1", "u1", "USDT", 1), "RG_COOLING_OFF", 403)
}

func TestCheckPromotionClaimBlocked(t *testing.T) {
	svc, _, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	if err := svc.CheckPromotionClaim(ctx, "t1", "nobody"); err != nil {
		t.Fatalf("unrestricted claim rejected: %v", err)
	}
	if _, err := svc.StartCoolingOff(ctx, "t1", "cool", 24*time.Hour, "cool"); err != nil {
		t.Fatalf("cooling off: %v", err)
	}
	requireViolation(t, svc.CheckPromotionClaim(ctx, "t1", "cool"), "RG_COOLING_OFF", 403)
	if _, err := svc.StartSelfExclusion(ctx, "t1", "excl", 0, "excl"); err != nil {
		t.Fatalf("self exclusion: %v", err)
	}
	requireViolation(t, svc.CheckPromotionClaim(ctx, "t1", "excl"), "RG_SELF_EXCLUDED", 403)
}

func TestChecksFailClosedWithoutPools(t *testing.T) {
	env := newTestEnvNamed(t)
	clock := &testClock{now: enforcementNow}
	svc, err := NewService(env.pool, nil, nil, Config{LimitIncreaseDelay: 24 * time.Hour}, WithClock(clock))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	ctx := context.Background()

	setTestLimit(t, svc, "t1", "u1", "USDT", KindWager, PeriodDay, 1000)
	var violation *Violation
	if err := svc.CheckBet(ctx, "t1", "u1", "USDT", 1); err == nil {
		t.Fatal("bet check passed without a game pool")
	} else if errors.As(err, &violation) {
		t.Fatalf("pool failure reported as a player violation: %v", err)
	}

	setTestLimit(t, svc, "t1", "u1", "USDT", KindDeposit, PeriodDay, 1000)
	violation = nil
	if err := svc.CheckDeposit(ctx, "t1", "u1", "USDT", 1); err == nil {
		t.Fatal("deposit check passed without a deposit pool")
	} else if errors.As(err, &violation) {
		t.Fatalf("pool failure reported as a player violation: %v", err)
	}

	// Without configured limits neither check needs the extra pools.
	if err := svc.CheckBet(ctx, "t1", "unlimited", "USDT", 1); err != nil {
		t.Fatalf("unlimited bet rejected: %v", err)
	}
	if err := svc.CheckDeposit(ctx, "t1", "unlimited", "USDT", 1); err != nil {
		t.Fatalf("unlimited deposit rejected: %v", err)
	}
}

// TestCheckBetDurationLimitsIgnoreCurrency verifies that duration limits are a
// per-user semantic: a time limit stored under one currency blocks bets in
// every currency and the strictest configured value wins. Money limits stay
// currency-scoped.
func TestCheckBetDurationLimitsIgnoreCurrency(t *testing.T) {
	svc, env, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	// A session duration limit stored under USDT blocks a BTC bet.
	setTestLimit(t, svc, "t1", "u-session", "USDT", KindSessionDuration, PeriodSession, 3600)
	seedUsageSession(t, env.pool, "t1", "u-session", "s1", 3600, enforcementNow.Add(-30*time.Second))
	requireViolation(t, svc.CheckBet(ctx, "t1", "u-session", "BTC", 1), "RG_SESSION_LIMIT", 403)

	// The same holds for the daily duration limit.
	setTestLimit(t, svc, "t1", "u-daily", "USDT", KindDailyDuration, PeriodDay, 1800)
	seedDailyUsage(t, env.pool, "t1", "u-daily", enforcementNow, 1800)
	requireViolation(t, svc.CheckBet(ctx, "t1", "u-daily", "BTC", 1), "RG_DAILY_DURATION_LIMIT", 403)

	// Two currencies with different durations: the stricter one applies to both
	// even though the played seconds sit between the two values.
	setTestLimit(t, svc, "t1", "u-mixed", "USDT", KindSessionDuration, PeriodSession, 3600)
	setTestLimit(t, svc, "t1", "u-mixed", "BTC", KindSessionDuration, PeriodSession, 1800)
	seedUsageSession(t, env.pool, "t1", "u-mixed", "s1", 2000, enforcementNow.Add(-30*time.Second))
	requireViolation(t, svc.CheckBet(ctx, "t1", "u-mixed", "USDT", 1), "RG_SESSION_LIMIT", 403)
	requireViolation(t, svc.CheckBet(ctx, "t1", "u-mixed", "BTC", 1), "RG_SESSION_LIMIT", 403)

	// Money limits remain currency-scoped: a USDT wager limit does not apply to
	// a BTC bet.
	setTestLimit(t, svc, "t1", "u-money", "USDT", KindWager, PeriodDay, 1000)
	insertBetsRow(t, env.gamePool, "u-money-usdt", "t1", "u-money", "USDT", 900, 0, 2, enforcementNow.Add(-time.Hour), nil)
	requireViolation(t, svc.CheckBet(ctx, "t1", "u-money", "USDT", 200), "RG_LIMIT_EXCEEDED", 422)
	if err := svc.CheckBet(ctx, "t1", "u-money", "BTC", 200); err != nil {
		t.Fatalf("USDT wager limit applied to BTC: %v", err)
	}
}

// TestNewServiceDefaultsTimeWindows verifies a zero or negative Config cannot
// disable duration enforcement: the session and heartbeat windows fall back to
// their defaults.
func TestNewServiceDefaultsTimeWindows(t *testing.T) {
	pool, gamePool, depositPool := newTestEnv(t)
	for _, cfg := range []Config{{}, {SessionActiveWindow: -time.Minute, HeartbeatMaxGap: -time.Minute}} {
		svc, err := NewService(pool, gamePool, depositPool, cfg, WithClock(&testClock{now: enforcementNow}))
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		if svc.cfg.SessionActiveWindow != 5*time.Minute {
			t.Fatalf("SessionActiveWindow = %v, want 5m", svc.cfg.SessionActiveWindow)
		}
		if svc.cfg.HeartbeatMaxGap != 2*time.Minute {
			t.Fatalf("HeartbeatMaxGap = %v, want 2m", svc.cfg.HeartbeatMaxGap)
		}
	}
}
