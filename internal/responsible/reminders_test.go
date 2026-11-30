package responsible

import (
	"context"
	"testing"
	"time"
)

// scanTestNow is the fixed service-clock instant the loss-scan tests run at:
// noon UTC on 2026-12-01, safely inside one UTC day.
var scanTestNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// newLossScanEnv builds the three-schema fixture and a service with the given
// loss-reminder thresholds and a controllable clock.
func newLossScanEnv(t *testing.T, thresholds map[string]int64) (*Service, *testEnv, *testClock) {
	t.Helper()
	env := newTestEnvNamed(t)
	clock := &testClock{now: scanTestNow}
	svc, err := NewService(env.pool, env.gamePool, env.depositPool,
		Config{LossReminderMinor: thresholds}, WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	return svc, env, clock
}

// settledBet writes one settled bets row with the given stake and payout.
func settledBet(t *testing.T, env *testEnv, id, tenantID, userID, currency string, stake, payout int64, settledAt time.Time) {
	t.Helper()
	insertBetsRow(t, env.gamePool, id, tenantID, userID, currency, stake, payout, 4, settledAt.Add(-time.Minute), &settledAt)
}

// lossReminderRow is one rg_reminders row the scan wrote.
type lossReminderRow struct {
	tenantID, userID, kind, periodKey string
}

// readLossReminders lists every reminder row ordered by tenant, user and key.
func readLossReminders(t *testing.T, env *testEnv) []lossReminderRow {
	t.Helper()
	rows, err := env.pool.Query(context.Background(), `SELECT tenant_id, user_id, kind, period_key
		FROM rg_reminders ORDER BY tenant_id, user_id, period_key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []lossReminderRow
	for rows.Next() {
		var r lossReminderRow
		if err := rows.Scan(&r.tenantID, &r.userID, &r.kind, &r.periodKey); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestScanRemindersThresholdAndNetting(t *testing.T) {
	svc, env, _ := newLossScanEnv(t, map[string]int64{"CNY": 1000})
	ctx := context.Background()

	// Exactly at the threshold: reminded.
	settledBet(t, env, "b-at", "t1", "u-at", "CNY", 1000, 0, scanTestNow)
	// Below the threshold: not reminded.
	settledBet(t, env, "b-below", "t1", "u-below", "CNY", 999, 0, scanTestNow)
	// Net winner: not reminded.
	settledBet(t, env, "b-win", "t1", "u-win", "CNY", 1000, 3000, scanTestNow)
	// Wins offset losses: -2000 + 1000 = -1000 net, exactly at the threshold.
	settledBet(t, env, "b-net-a", "t1", "u-netted", "CNY", 2000, 0, scanTestNow)
	settledBet(t, env, "b-net-b", "t1", "u-netted", "CNY", 500, 1500, scanTestNow)
	// Over the threshold: reminded.
	settledBet(t, env, "b-over", "t1", "u-over", "CNY", 5000, 0, scanTestNow)

	n, err := svc.ScanReminders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("inserted = %d, want 3", n)
	}
	want := []lossReminderRow{
		{"t1", "u-at", "loss", "loss:2026-12-01:CNY"},
		{"t1", "u-netted", "loss", "loss:2026-12-01:CNY"},
		{"t1", "u-over", "loss", "loss:2026-12-01:CNY"},
	}
	got := readLossReminders(t, env)
	if len(got) != len(want) {
		t.Fatalf("reminders = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("reminder %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestScanRemindersCurrencyIsolation(t *testing.T) {
	svc, env, _ := newLossScanEnv(t, map[string]int64{"CNY": 1000, "USDT": 500})
	ctx := context.Background()

	// u1 reaches the CNY threshold but stays below the USDT one.
	settledBet(t, env, "b-cny", "t1", "u1", "CNY", 1000, 0, scanTestNow)
	settledBet(t, env, "b-usdt-low", "t1", "u1", "USDT", 499, 0, scanTestNow)
	// u2 reaches the USDT threshold.
	settledBet(t, env, "b-usdt", "t1", "u2", "USDT", 500, 0, scanTestNow)
	// u3 loses heavily in a currency without a configured threshold.
	settledBet(t, env, "b-eur", "t1", "u3", "EUR", 100000, 0, scanTestNow)

	n, err := svc.ScanReminders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("inserted = %d, want 2", n)
	}
	want := []lossReminderRow{
		{"t1", "u1", "loss", "loss:2026-12-01:CNY"},
		{"t1", "u2", "loss", "loss:2026-12-01:USDT"},
	}
	got := readLossReminders(t, env)
	if len(got) != len(want) {
		t.Fatalf("reminders = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("reminder %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestScanRemindersDedupeAndDailyRollover(t *testing.T) {
	svc, env, clock := newLossScanEnv(t, map[string]int64{"CNY": 100})
	ctx := context.Background()
	settledBet(t, env, "b1", "t1", "u1", "CNY", 1000, 0, scanTestNow)

	n, err := svc.ScanReminders(ctx)
	if err != nil || n != 1 {
		t.Fatalf("first scan = %d, %v; want 1, nil", n, err)
	}
	n, err = svc.ScanReminders(ctx)
	if err != nil || n != 0 {
		t.Fatalf("second scan = %d, %v; want 0, nil", n, err)
	}
	if got := readLossReminders(t, env); len(got) != 1 {
		t.Fatalf("reminders after two scans = %+v, want one", got)
	}

	// The next UTC day gets its own period key; yesterday's settled bet no
	// longer counts, so a fresh loss is required to remind again.
	clock.now = scanTestNow.Add(24 * time.Hour)
	n, err = svc.ScanReminders(ctx)
	if err != nil || n != 0 {
		t.Fatalf("rollover scan without new loss = %d, %v; want 0, nil", n, err)
	}
	settledBet(t, env, "b2", "t1", "u1", "CNY", 1000, 0, clock.now)
	n, err = svc.ScanReminders(ctx)
	if err != nil || n != 1 {
		t.Fatalf("rollover scan = %d, %v; want 1, nil", n, err)
	}
	want := []lossReminderRow{
		{"t1", "u1", "loss", "loss:2026-12-01:CNY"},
		{"t1", "u1", "loss", "loss:2026-12-02:CNY"},
	}
	got := readLossReminders(t, env)
	if len(got) != len(want) {
		t.Fatalf("reminders = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("reminder %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestScanRemindersZeroConfigDisables(t *testing.T) {
	for name, thresholds := range map[string]map[string]int64{
		"nil map":        nil,
		"empty map":      {},
		"zero threshold": {"CNY": 0},
	} {
		t.Run(name, func(t *testing.T) {
			svc, env, _ := newLossScanEnv(t, thresholds)
			settledBet(t, env, "b1", "t1", "u1", "CNY", 100000, 0, scanTestNow)
			n, err := svc.ScanReminders(context.Background())
			if err != nil || n != 0 {
				t.Fatalf("scan = %d, %v; want 0, nil", n, err)
			}
			if got := readLossReminders(t, env); len(got) != 0 {
				t.Fatalf("reminders = %+v, want none", got)
			}
		})
	}

	t.Run("nil game pool without thresholds", func(t *testing.T) {
		env := newTestEnvNamed(t)
		svc, err := NewService(env.pool, nil, nil, Config{})
		if err != nil {
			t.Fatal(err)
		}
		n, err := svc.ScanReminders(context.Background())
		if err != nil || n != 0 {
			t.Fatalf("scan = %d, %v; want 0, nil", n, err)
		}
	})

	t.Run("nil game pool with threshold fails closed", func(t *testing.T) {
		env := newTestEnvNamed(t)
		svc, err := NewService(env.pool, nil, nil, Config{LossReminderMinor: map[string]int64{"CNY": 100}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.ScanReminders(context.Background()); err == nil {
			t.Fatal("expected an error when the game pool is missing")
		}
	})
}

func TestScanRemindersSettledTodayOnly(t *testing.T) {
	svc, env, _ := newLossScanEnv(t, map[string]int64{"CNY": 100})
	ctx := context.Background()
	yesterday := scanTestNow.Add(-24 * time.Hour)

	// Unsettled (pending) bets never count, whatever the stake.
	insertBetsRow(t, env.gamePool, "b-pending", "t1", "u-pending", "CNY", 100000, 0, 1, scanTestNow, nil)
	// Settled yesterday: outside today's window.
	settledBet(t, env, "b-old", "t1", "u-old", "CNY", 100000, 0, yesterday)
	// Placed yesterday but settled today: the settlement time governs.
	insertBetsRow(t, env.gamePool, "b-late", "t1", "u-late", "CNY", 1000, 0, 4, yesterday, &scanTestNow)

	n, err := svc.ScanReminders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("inserted = %d, want 1", n)
	}
	want := []lossReminderRow{{"t1", "u-late", "loss", "loss:2026-12-01:CNY"}}
	got := readLossReminders(t, env)
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("reminders = %+v, want %+v", got, want)
	}
}

func TestScanRemindersTenantIsolation(t *testing.T) {
	svc, env, _ := newLossScanEnv(t, map[string]int64{"CNY": 100})
	ctx := context.Background()
	settledBet(t, env, "b-t1", "t1", "u1", "CNY", 1000, 0, scanTestNow)
	settledBet(t, env, "b-t2", "t2", "u1", "CNY", 1000, 0, scanTestNow)

	n, err := svc.ScanReminders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("inserted = %d, want 2", n)
	}
	want := []lossReminderRow{
		{"t1", "u1", "loss", "loss:2026-12-01:CNY"},
		{"t2", "u1", "loss", "loss:2026-12-01:CNY"},
	}
	got := readLossReminders(t, env)
	if len(got) != len(want) {
		t.Fatalf("reminders = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("reminder %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestScanRemindersAcrossGameSources(t *testing.T) {
	svc, env, _ := newLossScanEnv(t, map[string]int64{"CNY": 1000})
	ctx := context.Background()

	// Losses spread over the three fact sources sum per user and currency:
	// 600 + 300 + 200 = 1100 >= 1000.
	settledBet(t, env, "b-table", "t1", "u1", "CNY", 600, 0, scanTestNow)
	insertAviatorBet(t, env.gamePool, "b-aviator", "t1", "u1", "CNY", 300, 0, "settled", scanTestNow.Add(-time.Minute), &scanTestNow)
	insertRacingBet(t, env.gamePool, "b-racing", "t1", "u1", "CNY", 200, 0, "settled", scanTestNow.Add(-time.Minute), &scanTestNow)
	// Voided and unsettled rows never count.
	insertAviatorBet(t, env.gamePool, "b-voided", "t1", "u1", "CNY", 100000, 0, "voided", scanTestNow.Add(-time.Minute), &scanTestNow)
	insertRacingBet(t, env.gamePool, "b-placed", "t1", "u1", "CNY", 100000, 0, "placed", scanTestNow, nil)

	n, err := svc.ScanReminders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("inserted = %d, want 1", n)
	}
	want := []lossReminderRow{{"t1", "u1", "loss", "loss:2026-12-01:CNY"}}
	got := readLossReminders(t, env)
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("reminders = %+v, want %+v", got, want)
	}
}

func TestScanRemindersFailClosedOnDatabaseErrors(t *testing.T) {
	t.Run("read failure", func(t *testing.T) {
		svc, env, _ := newLossScanEnv(t, map[string]int64{"CNY": 100})
		settledBet(t, env, "b1", "t1", "u1", "CNY", 1000, 0, scanTestNow)
		if _, err := env.gamePool.Exec(context.Background(), `DROP VIEW rg_wager_facts`); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.ScanReminders(context.Background()); err == nil {
			t.Fatal("expected an error when the wager facts view is missing")
		}
		if got := readLossReminders(t, env); len(got) != 0 {
			t.Fatalf("reminders = %+v, want none after a failed scan", got)
		}
	})

	t.Run("write failure", func(t *testing.T) {
		svc, env, _ := newLossScanEnv(t, map[string]int64{"CNY": 100})
		settledBet(t, env, "b1", "t1", "u1", "CNY", 1000, 0, scanTestNow)
		if _, err := env.pool.Exec(context.Background(), `DROP TABLE rg_reminders`); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.ScanReminders(context.Background()); err == nil {
			t.Fatal("expected an error when the reminders table is missing")
		}
	})
}
