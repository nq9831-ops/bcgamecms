package responsible

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"
)

func TestStatsBuckets(t *testing.T) {
	svc, env, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	// Deposits: 300 today, 200 earlier this week, 100 earlier this month.
	insertDepositOrder(t, env.depositPool, "d-day", "t1", "u1", "USDT", 300, 2,
		time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
	insertDepositOrder(t, env.depositPool, "d-week", "t1", "u1", "USDT", 200, 2,
		time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	insertDepositOrder(t, env.depositPool, "d-month", "t1", "u1", "USDT", 100, 4,
		time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC))
	// Outside every window, ignored status and another currency.
	insertDepositOrder(t, env.depositPool, "d-old", "t1", "u1", "USDT", 50, 1,
		time.Date(2026, 11, 30, 23, 0, 0, 0, time.UTC))
	insertDepositOrder(t, env.depositPool, "d-status", "t1", "u1", "USDT", 500, 5,
		time.Date(2026, 12, 16, 9, 30, 0, 0, time.UTC))
	insertDepositOrder(t, env.depositPool, "d-btc", "t1", "u1", "BTC", 900, 2,
		time.Date(2026, 12, 16, 9, 45, 0, 0, time.UTC))

	// Wagers: one settled loss today, one settled loss earlier this week, one
	// settled loss earlier this month, one open wager today, one voided wager.
	daySettled := time.Date(2026, 12, 16, 9, 10, 0, 0, time.UTC)
	insertBetsRow(t, env.gamePool, "b1", "t1", "u1", "USDT", 700, 200, 4,
		time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC), &daySettled)
	weekSettled := time.Date(2026, 12, 15, 12, 5, 0, 0, time.UTC)
	insertAviatorBet(t, env.gamePool, "a1", "t1", "u1", "USDT", 400, 100, "settled",
		time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), &weekSettled)
	monthSettled := time.Date(2026, 12, 2, 8, 5, 0, 0, time.UTC)
	insertRacingBet(t, env.gamePool, "r1", "t1", "u1", "USDT", 200, 0, "settled",
		time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC), &monthSettled)
	insertRacingBet(t, env.gamePool, "r2", "t1", "u1", "USDT", 50, 0, "placed",
		time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC), nil)
	insertBetsRow(t, env.gamePool, "b2", "t1", "u1", "USDT", 900, 0, 3,
		time.Date(2026, 12, 16, 9, 30, 0, 0, time.UTC), nil)
	insertBetsRow(t, env.gamePool, "b-btc", "t1", "u1", "BTC", 900, 0, 2,
		time.Date(2026, 12, 16, 9, 45, 0, 0, time.UTC), nil)

	stats, err := svc.Stats(ctx, "t1", "u1", "USDT")
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	want := Stats{
		Day:   PeriodStats{Deposits: 300, Wagers: 750, NetMinor: -500, LossMinor: 500},
		Week:  PeriodStats{Deposits: 500, Wagers: 1150, NetMinor: -800, LossMinor: 800},
		Month: PeriodStats{Deposits: 600, Wagers: 1350, NetMinor: -1000, LossMinor: 1000},
	}
	if !reflect.DeepEqual(stats, want) {
		t.Fatalf("stats = %+v, want %+v", stats, want)
	}

	// Another user sees nothing and the other currency is independent.
	empty, err := svc.Stats(ctx, "t1", "nobody", "USDT")
	if err != nil {
		t.Fatalf("empty stats: %v", err)
	}
	if empty != (Stats{}) {
		t.Fatalf("empty stats = %+v, want zero", empty)
	}
	btc, err := svc.Stats(ctx, "t1", "u1", "BTC")
	if err != nil {
		t.Fatalf("btc stats: %v", err)
	}
	wantBTC := PeriodStats{Deposits: 900, Wagers: 900}
	if btc != (Stats{Day: wantBTC, Week: wantBTC, Month: wantBTC}) {
		t.Fatalf("btc stats = %+v, want %+v in every window", btc, wantBTC)
	}
}

func TestStatsLossFloorAtZero(t *testing.T) {
	svc, env, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	settled := enforcementNow.Add(-time.Hour)
	insertBetsRow(t, env.gamePool, "win", "t1", "u1", "USDT", 100, 300, 4, enforcementNow.Add(-2*time.Hour), &settled)
	stats, err := svc.Stats(ctx, "t1", "u1", "USDT")
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.Day.NetMinor != 200 || stats.Day.LossMinor != 0 {
		t.Fatalf("day = %+v, want net 200 loss 0", stats.Day)
	}
}

func TestStatusSnapshot(t *testing.T) {
	cfg := Config{
		LimitIncreaseDelay:  24 * time.Hour,
		SessionActiveWindow: 5 * time.Minute,
		HeartbeatMaxGap:     2 * time.Minute,
		HelpResources: map[string][]HelpResource{
			"default": {{Label: "Help", URL: "https://example.org/help"}},
			"DE":      {{Label: "Hilfe", Phone: "+490000"}},
		},
	}
	svc, env, _ := newEnforcedService(t, enforcementNow, cfg)
	ctx := context.Background()

	setTestLimit(t, svc, "t1", "u1", "USDT", KindDeposit, PeriodDay, 1000)
	setTestLimit(t, svc, "t1", "u1", "USDT", KindWager, PeriodWeek, 5000)
	// An increase becomes pending for 24h.
	if _, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindWager, PeriodWeek, int64Ptr(6000), "u1"); err != nil || !pending {
		t.Fatalf("pending increase = %v err=%v", pending, err)
	}
	if _, err := svc.StartCoolingOff(ctx, "t1", "u1", 24*time.Hour, "u1"); err != nil {
		t.Fatalf("cooling off: %v", err)
	}

	insertDepositOrder(t, env.depositPool, "d1", "t1", "u1", "USDT", 600, 2, enforcementNow.Add(-time.Hour))
	settled := enforcementNow.Add(-time.Hour)
	insertBetsRow(t, env.gamePool, "b1", "t1", "u1", "USDT", 700, 200, 4, enforcementNow.Add(-2*time.Hour), &settled)
	seedUsageSession(t, env.pool, "t1", "u1", "s1", 120, enforcementNow.Add(-30*time.Second))
	seedDailyUsage(t, env.pool, "t1", "u1", enforcementNow, 300)
	if _, err := env.pool.Exec(ctx, `INSERT INTO rg_reminders
		(id, tenant_id, user_id, kind, period_key, created_at)
		VALUES ('rem-1', 't1', 'u1', 'online_time', 'online:s1', $1)`, enforcementNow); err != nil {
		t.Fatal(err)
	}

	status, err := svc.Status(ctx, "t1", "u1", "USDT", "US")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if status.Currency != "USDT" {
		t.Fatalf("currency = %q", status.Currency)
	}
	if len(status.Restrictions) != 1 || status.Restrictions[0].Kind != RestrictionCooling {
		t.Fatalf("restrictions = %+v, want one cooling-off", status.Restrictions)
	}
	wantLimits := []Limit{
		{Kind: KindDeposit, Period: PeriodDay, Value: 1000, Remaining: int64Ptr(400)},
		{Kind: KindWager, Period: PeriodWeek, Value: 5000, Remaining: int64Ptr(4300)},
	}
	if !reflect.DeepEqual(status.Limits, wantLimits) {
		t.Fatalf("limits = %+v, want %+v", status.Limits, wantLimits)
	}
	if len(status.Pending) != 1 {
		t.Fatalf("pending = %+v, want one", status.Pending)
	}
	p := status.Pending[0]
	if p.Kind != KindWager || p.Period != PeriodWeek || p.Value == nil || *p.Value != 6000 ||
		!p.EffectiveAt.Equal(enforcementNow.Add(24*time.Hour)) {
		t.Fatalf("pending = %+v, want wager/week 6000 effective in 24h", p)
	}
	wantUsage := Usage{Deposits: 600, Wagers: 700, NetMinor: -500, LossMinor: 500, SessionSeconds: 120, DailySeconds: 300}
	if status.Usage != wantUsage {
		t.Fatalf("usage = %+v, want %+v", status.Usage, wantUsage)
	}
	if len(status.Reminders) != 1 || status.Reminders[0].ID != "rem-1" {
		t.Fatalf("reminders = %+v, want rem-1", status.Reminders)
	}
	if status.MarketingBlocked {
		t.Fatal("cooling-off must not block marketing")
	}
	if len(status.Help) != 1 || status.Help[0].Label != "Help" {
		t.Fatalf("help = %+v, want the default resources", status.Help)
	}

	// A matched country uses its own resources.
	status, err = svc.Status(ctx, "t1", "u1", "USDT", "DE")
	if err != nil {
		t.Fatalf("status DE: %v", err)
	}
	if len(status.Help) != 1 || status.Help[0].Label != "Hilfe" {
		t.Fatalf("help = %+v, want the DE resources", status.Help)
	}

	// Acknowledged reminders leave the snapshot.
	if err := svc.AckReminder(ctx, "t1", "u1", "rem-1"); err != nil {
		t.Fatalf("ack: %v", err)
	}
	status, err = svc.Status(ctx, "t1", "u1", "USDT", "US")
	if err != nil {
		t.Fatalf("status after ack: %v", err)
	}
	if len(status.Reminders) != 0 {
		t.Fatalf("reminders after ack = %+v", status.Reminders)
	}
}

func TestStatusIsolatesCurrencies(t *testing.T) {
	svc, env, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	setTestLimit(t, svc, "t1", "u1", "USDT", KindDeposit, PeriodDay, 1000)
	insertDepositOrder(t, env.depositPool, "d-btc", "t1", "u1", "BTC", 400, 2, enforcementNow.Add(-time.Hour))

	status, err := svc.Status(ctx, "t1", "u1", "BTC", "")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if len(status.Limits) != 0 || len(status.Pending) != 0 {
		t.Fatalf("limits/pending = %+v/%+v, want none for BTC", status.Limits, status.Pending)
	}
	if status.Usage.Deposits != 400 {
		t.Fatalf("usage deposits = %d, want 400", status.Usage.Deposits)
	}
	if len(status.Help) != 0 {
		t.Fatalf("help = %+v, want none without configured resources", status.Help)
	}
}

func TestMarketingBlockedOnlyForSelfExclusion(t *testing.T) {
	svc, _, clock := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	blocked, err := svc.MarketingBlocked(ctx, "t1", "nobody")
	if err != nil || blocked {
		t.Fatalf("unrestricted marketing blocked = %v err=%v", blocked, err)
	}
	if _, err := svc.StartCoolingOff(ctx, "t1", "cool", 24*time.Hour, "cool"); err != nil {
		t.Fatalf("cooling off: %v", err)
	}
	if blocked, err = svc.MarketingBlocked(ctx, "t1", "cool"); err != nil || blocked {
		t.Fatalf("cooling-off marketing blocked = %v err=%v, want false", blocked, err)
	}
	if _, err := svc.StartSelfExclusion(ctx, "t1", "excl", 0, "excl"); err != nil {
		t.Fatalf("self exclusion: %v", err)
	}
	if blocked, err = svc.MarketingBlocked(ctx, "t1", "excl"); err != nil || !blocked {
		t.Fatalf("self-exclusion marketing blocked = %v err=%v, want true", blocked, err)
	}
	if _, err := svc.StartSelfExclusion(ctx, "t1", "excl-6m", 6*30*24*time.Hour, "excl-6m"); err != nil {
		t.Fatalf("temporary exclusion: %v", err)
	}
	// The 6 month exclusion is over after 7 months.
	clock.now = enforcementNow.AddDate(0, 7, 0)
	if blocked, err = svc.MarketingBlocked(ctx, "t1", "excl-6m"); err != nil || blocked {
		t.Fatalf("expired exclusion marketing blocked = %v err=%v, want false", blocked, err)
	}
	if blocked, err = svc.MarketingBlocked(ctx, "t1", "excl"); err != nil || !blocked {
		t.Fatalf("permanent exclusion marketing blocked = %v err=%v, want true", blocked, err)
	}
	// The tenant is part of the key.
	if blocked, err = svc.MarketingBlocked(ctx, "t2", "excl"); err != nil || blocked {
		t.Fatalf("other tenant marketing blocked = %v err=%v, want false", blocked, err)
	}
}

func TestStatusMarketingBlockedForSelfExclusion(t *testing.T) {
	svc, _, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	if _, err := svc.StartSelfExclusion(ctx, "t1", "u1", 365*24*time.Hour, "u1"); err != nil {
		t.Fatalf("self exclusion: %v", err)
	}
	status, err := svc.Status(ctx, "t1", "u1", "USDT", "")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if !status.MarketingBlocked {
		t.Fatal("self-exclusion must block marketing")
	}
	if len(status.Restrictions) != 1 || status.Restrictions[0].Kind != RestrictionSelfExclusion ||
		status.Restrictions[0].EndsAt == nil {
		t.Fatalf("restrictions = %+v, want one dated self-exclusion", status.Restrictions)
	}
}

func TestPeriodStartUTC(t *testing.T) {
	cases := []struct {
		name string
		now  time.Time
		p    Period
		want time.Time
	}{
		{"day", time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC), PeriodDay,
			time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)},
		{"day at midnight", time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC), PeriodDay,
			time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)},
		{"week wednesday", time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC), PeriodWeek,
			time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)},
		{"week sunday", time.Date(2026, 12, 20, 23, 59, 59, 0, time.UTC), PeriodWeek,
			time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)},
		{"week monday", time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), PeriodWeek,
			time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)},
		{"week across month", time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC), PeriodWeek,
			time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)},
		{"month", time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC), PeriodMonth,
			time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
		{"month first day", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), PeriodMonth,
			time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"month end", time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC), PeriodMonth,
			time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)},
		{"leap year february", time.Date(2028, 2, 29, 12, 0, 0, 0, time.UTC), PeriodMonth,
			time.Date(2028, 2, 1, 0, 0, 0, 0, time.UTC)},
	}
	for _, tc := range cases {
		got, err := periodStart(tc.now, tc.p)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !got.Equal(tc.want) {
			t.Fatalf("%s: start = %s, want %s", tc.name, got, tc.want)
		}
		if got.Location() != time.UTC {
			t.Fatalf("%s: start %s is not UTC", tc.name, got)
		}
	}
	if _, err := periodStart(enforcementNow, PeriodSession); err == nil {
		t.Fatal("periodStart accepted the session period")
	}
}

func TestStatusValidatesIdentity(t *testing.T) {
	svc, _, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	if _, err := svc.Status(ctx, "", "u1", "USDT", ""); err == nil {
		t.Fatal("blank tenant accepted")
	}
	if _, err := svc.Status(ctx, "t1", "u1", "", ""); err == nil {
		t.Fatal("blank currency accepted")
	}
	if _, err := svc.Stats(ctx, "t1", "", "USDT"); err == nil {
		t.Fatal("blank user accepted")
	}
	if _, err := svc.MarketingBlocked(ctx, "", "u1"); err == nil {
		t.Fatal("blank tenant accepted")
	}
}

// TestStatusShowsDurationLimitsAcrossCurrencies verifies that the status of one
// currency surfaces the per-user duration limits stored under any currency,
// with the strictest value winning, while money limits stay currency-scoped.
func TestStatusShowsDurationLimitsAcrossCurrencies(t *testing.T) {
	svc, _, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	setTestLimit(t, svc, "t1", "u1", "USDT", KindDeposit, PeriodDay, 1000)
	setTestLimit(t, svc, "t1", "u1", "USDT", KindSessionDuration, PeriodSession, 3600)
	setTestLimit(t, svc, "t1", "u1", "USDT", KindDailyDuration, PeriodDay, 1800)

	status, err := svc.Status(ctx, "t1", "u1", "BTC", "")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	want := []Limit{
		{Kind: KindSessionDuration, Period: PeriodSession, Value: 3600, Remaining: int64Ptr(3600)},
		{Kind: KindDailyDuration, Period: PeriodDay, Value: 1800, Remaining: int64Ptr(1800)},
	}
	if !reflect.DeepEqual(status.Limits, want) {
		t.Fatalf("limits = %+v, want the USDT duration limits %+v", status.Limits, want)
	}

	// Two currencies with different durations: the stricter value is reported.
	setTestLimit(t, svc, "t1", "u2", "USDT", KindSessionDuration, PeriodSession, 3600)
	setTestLimit(t, svc, "t1", "u2", "BTC", KindSessionDuration, PeriodSession, 1800)
	for _, currency := range []string{"USDT", "BTC"} {
		status, err := svc.Status(ctx, "t1", "u2", currency, "")
		if err != nil {
			t.Fatalf("status %s: %v", currency, err)
		}
		want := []Limit{{Kind: KindSessionDuration, Period: PeriodSession, Value: 1800, Remaining: int64Ptr(1800)}}
		if !reflect.DeepEqual(status.Limits, want) {
			t.Fatalf("limits(%s) = %+v, want the strictest %+v", currency, status.Limits, want)
		}
	}
}

// TestStatusShowsPendingDurationChangesAcrossCurrencies verifies the pending
// list uses the same currency predicate as the effective limits: a duration
// increase stored under BTC is a per-user semantic, so it must surface in the
// USDT view where it already blocks play. Money changes stay currency-scoped.
func TestStatusShowsPendingDurationChangesAcrossCurrencies(t *testing.T) {
	svc, _, clock := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	setTestLimit(t, svc, "t1", "u1", "BTC", KindSessionDuration, PeriodSession, 1800)
	session, pending, err := svc.SetLimit(ctx, "t1", "u1", "BTC", KindSessionDuration, PeriodSession, int64Ptr(3600), "u1")
	if err != nil || !pending {
		t.Fatalf("session increase pending=%v err=%v", pending, err)
	}
	// Advance the clock so effective_at orders the rows deterministically.
	clock.now = enforcementNow.Add(time.Minute)
	setTestLimit(t, svc, "t1", "u1", "BTC", KindDailyDuration, PeriodDay, 900)
	daily, pending, err := svc.SetLimit(ctx, "t1", "u1", "BTC", KindDailyDuration, PeriodDay, int64Ptr(1800), "u1")
	if err != nil || !pending {
		t.Fatalf("daily increase pending=%v err=%v", pending, err)
	}
	clock.now = enforcementNow.Add(2 * time.Minute)
	setTestLimit(t, svc, "t1", "u1", "BTC", KindDeposit, PeriodDay, 1000)
	if _, pending, err := svc.SetLimit(ctx, "t1", "u1", "BTC", KindDeposit, PeriodDay, int64Ptr(5000), "u1"); err != nil || !pending {
		t.Fatalf("deposit increase pending=%v err=%v", pending, err)
	}

	status, err := svc.Status(ctx, "t1", "u1", "USDT", "")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	want := []PendingLimit{
		{ID: session.ID, Kind: KindSessionDuration, Period: PeriodSession, Value: int64Ptr(3600), EffectiveAt: session.EffectiveAt},
		{ID: daily.ID, Kind: KindDailyDuration, Period: PeriodDay, Value: int64Ptr(1800), EffectiveAt: daily.EffectiveAt},
	}
	if len(status.Pending) != len(want) {
		t.Fatalf("pending(USDT) = %+v, want only the two BTC duration increases %+v", status.Pending, want)
	}
	for i, w := range want {
		got := status.Pending[i]
		// pgx scans timestamptz in the session zone, so compare the instant.
		if got.ID != w.ID || got.Kind != w.Kind || got.Period != w.Period ||
			got.Value == nil || *got.Value != *w.Value || !got.EffectiveAt.Equal(w.EffectiveAt) {
			t.Fatalf("pending(USDT)[%d] = %+v, want %+v", i, got, w)
		}
	}

	// The BTC view still lists its own money change alongside the duration ones.
	status, err = svc.Status(ctx, "t1", "u1", "BTC", "")
	if err != nil {
		t.Fatalf("status BTC: %v", err)
	}
	if len(status.Pending) != 3 {
		t.Fatalf("pending(BTC) = %+v, want all three changes", status.Pending)
	}
}

// TestStatusJSONContract pins the JSON shape of Status before the package
// freezes: snake_case keys on every nested struct and empty arrays instead of
// null for absent lists.
func TestStatusJSONContract(t *testing.T) {
	svc, _, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	empty, err := svc.Status(ctx, "t1", "fresh", "USDT", "")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatalf("marshal empty status: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal empty status: %v", err)
	}
	for _, key := range []string{
		"currency", "restrictions", "limits", "pending", "usage",
		"reminders", "marketing_blocked", "help",
	} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("status %s is missing the %q key", raw, key)
		}
	}
	for _, key := range []string{"restrictions", "limits", "pending", "reminders", "help"} {
		if got := string(fields[key]); got != "[]" {
			t.Fatalf("%s = %s, want an empty array", key, got)
		}
	}
	var usage map[string]json.RawMessage
	if err := json.Unmarshal(fields["usage"], &usage); err != nil {
		t.Fatalf("unmarshal usage: %v", err)
	}
	for _, key := range []string{
		"deposits", "wagers", "net_minor", "loss_minor", "session_seconds", "daily_seconds",
	} {
		if _, ok := usage[key]; !ok {
			t.Fatalf("usage %s is missing the %q key", fields["usage"], key)
		}
	}

	// Nested restriction and pending limit records are snake_case as well.
	if _, err := svc.StartCoolingOff(ctx, "t1", "busy", 24*time.Hour, "busy"); err != nil {
		t.Fatalf("cooling off: %v", err)
	}
	setTestLimit(t, svc, "t1", "busy", "USDT", KindDeposit, PeriodDay, 1000)
	if _, pending, err := svc.SetLimit(ctx, "t1", "busy", "USDT", KindDeposit, PeriodDay, int64Ptr(2000), "busy"); err != nil || !pending {
		t.Fatalf("pending increase = %v err=%v", pending, err)
	}
	busy, err := svc.Status(ctx, "t1", "busy", "USDT", "")
	if err != nil {
		t.Fatalf("status busy: %v", err)
	}
	raw, err = json.Marshal(busy)
	if err != nil {
		t.Fatalf("marshal busy status: %v", err)
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal busy status: %v", err)
	}
	requireJSONKeys(t, fields["restrictions"], "id", "kind", "starts_at", "ends_at", "reason")
	requireJSONKeys(t, fields["pending"], "id", "kind", "period", "value", "effective_at")
	requireJSONKeys(t, fields["limits"], "kind", "period", "value", "remaining")
}

// requireJSONKeys asserts that the first element of a JSON array carries
// exactly the given keys.
func requireJSONKeys(t *testing.T, raw json.RawMessage, keys ...string) {
	t.Helper()
	var list []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	if len(list) != 1 {
		t.Fatalf("%s has %d elements, want 1", raw, len(list))
	}
	if len(list[0]) != len(keys) {
		t.Fatalf("%s keys = %v, want %v", raw, list[0], keys)
	}
	for _, key := range keys {
		if _, ok := list[0][key]; !ok {
			t.Fatalf("%s is missing the %q key", raw, key)
		}
	}
}

// assertRemaining checks every returned limit carries the expected remaining
// quota, keyed by "kind|period".
func assertRemaining(t *testing.T, limits []Limit, want map[string]int64) {
	t.Helper()
	if len(limits) != len(want) {
		t.Fatalf("limits = %+v, want %d entries", limits, len(want))
	}
	for _, l := range limits {
		key := fmt.Sprintf("%d|%d", l.Kind, l.Period)
		w, ok := want[key]
		if !ok {
			t.Fatalf("unexpected limit %s in %+v", key, limits)
		}
		if l.Remaining == nil {
			t.Fatalf("limit %s has nil remaining, want %d", key, w)
		}
		if *l.Remaining != w {
			t.Fatalf("limit %s remaining = %d, want %d", key, *l.Remaining, w)
		}
	}
}

// TestStatusRemainingQuota verifies Status reports value - used for every
// configured limit using the same usage queries as enforcement: money limits
// read their own day/week/month window, duration limits read the session/daily
// seconds, and the usage stays tenant/user/currency scoped.
func TestStatusRemainingQuota(t *testing.T) {
	svc, env, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	setTestLimit(t, svc, "t1", "u1", "USDT", KindDeposit, PeriodDay, 1000)
	setTestLimit(t, svc, "t1", "u1", "USDT", KindDeposit, PeriodWeek, 5000)
	setTestLimit(t, svc, "t1", "u1", "USDT", KindDeposit, PeriodMonth, 20000)
	setTestLimit(t, svc, "t1", "u1", "USDT", KindLoss, PeriodDay, 800)
	setTestLimit(t, svc, "t1", "u1", "USDT", KindWager, PeriodWeek, 3000)
	setTestLimit(t, svc, "t1", "u1", "USDT", KindSessionDuration, PeriodSession, 3600)
	setTestLimit(t, svc, "t1", "u1", "USDT", KindDailyDuration, PeriodDay, 1800)

	// Deposits: 300 today, 200 earlier this week, 100 earlier this month.
	insertDepositOrder(t, env.depositPool, "d-day", "t1", "u1", "USDT", 300, 2,
		time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
	insertDepositOrder(t, env.depositPool, "d-week", "t1", "u1", "USDT", 200, 2,
		time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	insertDepositOrder(t, env.depositPool, "d-month", "t1", "u1", "USDT", 100, 4,
		time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC))
	// Another currency must not leak into the USDT remaining.
	insertDepositOrder(t, env.depositPool, "d-btc", "t1", "u1", "BTC", 900, 2,
		time.Date(2026, 12, 16, 9, 45, 0, 0, time.UTC))

	// Settled losses today/week/month plus one open (counted) wager today.
	daySettled := time.Date(2026, 12, 16, 9, 10, 0, 0, time.UTC)
	insertBetsRow(t, env.gamePool, "b1", "t1", "u1", "USDT", 700, 200, 4,
		time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC), &daySettled)
	weekSettled := time.Date(2026, 12, 15, 12, 5, 0, 0, time.UTC)
	insertAviatorBet(t, env.gamePool, "a1", "t1", "u1", "USDT", 400, 100, "settled",
		time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), &weekSettled)
	monthSettled := time.Date(2026, 12, 2, 8, 5, 0, 0, time.UTC)
	insertRacingBet(t, env.gamePool, "r1", "t1", "u1", "USDT", 200, 0, "settled",
		time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC), &monthSettled)
	insertRacingBet(t, env.gamePool, "r2", "t1", "u1", "USDT", 50, 0, "placed",
		time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC), nil)

	seedUsageSession(t, env.pool, "t1", "u1", "s1", 120, enforcementNow.Add(-30*time.Second))
	seedDailyUsage(t, env.pool, "t1", "u1", enforcementNow, 300)

	status, err := svc.Status(ctx, "t1", "u1", "USDT", "")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	assertRemaining(t, status.Limits, map[string]int64{
		"1|1": 700,   // deposit day 1000 - 300
		"1|2": 4500,  // deposit week 5000 - 500
		"1|3": 19400, // deposit month 20000 - 600
		"2|1": 300,   // loss day 800 - 500
		"3|2": 1850,  // wager week 3000 - 1150
		"4|4": 3480,  // session 3600 - 120
		"5|1": 1500,  // daily 1800 - 300
	})

	// The BTC view sees its own deposit usage, not the USDT limits.
	btc, err := svc.Status(ctx, "t1", "u1", "BTC", "")
	if err != nil {
		t.Fatalf("status BTC: %v", err)
	}
	assertRemaining(t, btc.Limits, map[string]int64{
		"4|4": 3480, // duration limits are per-user, surfaced under BTC too
		"5|1": 1500,
	})
}

// TestStatusRemainingOverLimit verifies the remaining quota is the true
// value - used and is NOT clamped: an over-limit budget reports a negative
// remaining and an exactly-exhausted one reports zero, so the breach is visible.
func TestStatusRemainingOverLimit(t *testing.T) {
	svc, env, _ := newEnforcedService(t, enforcementNow, Config{})
	ctx := context.Background()

	setTestLimit(t, svc, "t1", "u1", "USDT", KindDeposit, PeriodDay, 100)
	setTestLimit(t, svc, "t1", "u1", "USDT", KindLoss, PeriodDay, 400)
	setTestLimit(t, svc, "t1", "u1", "USDT", KindSessionDuration, PeriodSession, 300)
	setTestLimit(t, svc, "t1", "u1", "USDT", KindDailyDuration, PeriodDay, 300)

	insertDepositOrder(t, env.depositPool, "d1", "t1", "u1", "USDT", 300, 2, enforcementNow.Add(-time.Hour))
	settled := enforcementNow.Add(-time.Hour)
	insertBetsRow(t, env.gamePool, "b1", "t1", "u1", "USDT", 700, 200, 4, enforcementNow.Add(-2*time.Hour), &settled)
	seedUsageSession(t, env.pool, "t1", "u1", "s1", 400, enforcementNow.Add(-30*time.Second))
	seedDailyUsage(t, env.pool, "t1", "u1", enforcementNow, 300)

	status, err := svc.Status(ctx, "t1", "u1", "USDT", "")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	assertRemaining(t, status.Limits, map[string]int64{
		"1|1": -200, // deposit 100 - 300 (over)
		"2|1": -100, // loss 400 - 500 (over)
		"4|4": -100, // session 300 - 400 (over)
		"5|1": 0,    // daily 300 - 300 (exactly exhausted)
	})
}

// TestLimitRemainingJSON pins the remaining JSON contract: nil marshals as null
// (unset) and a computed value marshals as a signed integer, negative included.
func TestLimitRemainingJSON(t *testing.T) {
	raw, err := json.Marshal(Limit{Kind: KindDeposit, Period: PeriodDay, Value: 100})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := string(fields["remaining"]); got != "null" {
		t.Fatalf("unset remaining = %s, want null", got)
	}

	over := int64(-5)
	raw, err = json.Marshal(Limit{Kind: KindDeposit, Period: PeriodDay, Value: 100, Remaining: &over})
	if err != nil {
		t.Fatalf("marshal over: %v", err)
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal over: %v", err)
	}
	if got := string(fields["remaining"]); got != "-5" {
		t.Fatalf("over remaining = %s, want -5", got)
	}
}
