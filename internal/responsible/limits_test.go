package responsible

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// limitTestNow is the fixed service time used by the limit tests.
var limitTestNow = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// newLimitService builds a Service over an isolated schema with a fake clock.
func newLimitService(t *testing.T, now time.Time) (*Service, *pgxpool.Pool, *testClock) {
	t.Helper()
	pool, gamePool, depositPool := newTestEnv(t)
	clock := &testClock{now: now}
	svc, err := NewService(pool, gamePool, depositPool, Config{LimitIncreaseDelay: 24 * time.Hour}, WithClock(clock))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc, pool, clock
}

func int64Ptr(v int64) *int64 { return &v }

// limitValue reads the stored limit value, reporting whether a row exists.
func limitValue(t *testing.T, pool *pgxpool.Pool, tenantID, userID, currency string, kind Kind, period Period) (int64, bool) {
	t.Helper()
	var value int64
	err := pool.QueryRow(context.Background(), `SELECT value FROM rg_limit_settings
		WHERE tenant_id=$1 AND user_id=$2 AND currency=$3 AND kind=$4 AND period=$5`,
		tenantID, userID, currency, int16(kind), int16(period)).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read limit: %v", err)
	}
	return value, true
}

func TestSetLimitDecreaseImmediateIncreasePending(t *testing.T) {
	pool, gamePool, depositPool := newTestEnv(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	svc, err := NewService(pool, gamePool, depositPool, Config{LimitIncreaseDelay: 24 * time.Hour}, WithClock(&testClock{now: now}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	v := int64(1000)
	if _, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, &v, "u1"); err != nil || pending {
		t.Fatalf("first set pending=%v err=%v", pending, err)
	}
	higher := int64(5000)
	change, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, &higher, "u1")
	if err != nil || !pending || change.ID == "" {
		t.Fatalf("increase pending=%v change=%+v err=%v", pending, change, err)
	}
	lower := int64(500)
	if _, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, &lower, "u1"); err != nil || pending {
		t.Fatalf("decrease pending=%v err=%v", pending, err)
	}
	var value int64
	if err := pool.QueryRow(ctx, `SELECT value FROM rg_limit_settings WHERE tenant_id='t1' AND user_id='u1'`).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != 500 {
		t.Fatalf("value=%d", value)
	}
	if n, err := svc.ApplyDueLimitChanges(ctx); err != nil || n != 0 {
		t.Fatalf("apply n=%d err=%v", n, err)
	}
	if change.EffectiveAt != now.Add(24*time.Hour) {
		t.Fatalf("effective_at = %v, want %v", change.EffectiveAt, now.Add(24*time.Hour))
	}
	if change.Kind != KindDeposit || change.Period != PeriodDay || change.Value == nil || *change.Value != 5000 {
		t.Fatalf("change = %+v", change)
	}
	if _, found := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); !found {
		t.Fatal("settings row missing")
	}
}

func TestApplyDueAfter24h(t *testing.T) {
	svc, pool, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	change, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(5000), "u1")
	if err != nil || !pending {
		t.Fatalf("increase pending=%v err=%v", pending, err)
	}

	clock.now = limitTestNow.Add(23*time.Hour + 59*time.Minute)
	if n, err := svc.ApplyDueLimitChanges(ctx); err != nil || n != 0 {
		t.Fatalf("apply before due n=%d err=%v", n, err)
	}

	clock.now = limitTestNow.Add(24 * time.Hour)
	n, err := svc.ApplyDueLimitChanges(ctx)
	if err != nil || n != 1 {
		t.Fatalf("apply at due n=%d err=%v", n, err)
	}
	if got, found := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); !found || got != 5000 {
		t.Fatalf("settings = %d found=%v, want 5000", got, found)
	}
	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM rg_limit_changes WHERE id=$1`, change.ID).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if status != 2 {
		t.Fatalf("status = %d, want 2 (applied)", status)
	}
	if n, err := svc.ApplyDueLimitChanges(ctx); err != nil || n != 0 {
		t.Fatalf("second apply n=%d err=%v", n, err)
	}
}

func TestCancelPending(t *testing.T) {
	svc, pool, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindWager, PeriodWeek, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	change, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindWager, PeriodWeek, int64Ptr(9000), "u1")
	if err != nil || !pending {
		t.Fatalf("increase pending=%v err=%v", pending, err)
	}
	if err := svc.CancelLimitChange(ctx, "t1", "u1", change.ID, "u1"); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM rg_limit_changes WHERE id=$1`, change.ID).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if status != 3 {
		t.Fatalf("status = %d, want 3 (canceled)", status)
	}
	if n, err := svc.ApplyDueLimitChanges(ctx); err != nil || n != 0 {
		t.Fatalf("apply after cancel n=%d err=%v", n, err)
	}
	if got, _ := limitValue(t, pool, "t1", "u1", "USDT", KindWager, PeriodWeek); got != 1000 {
		t.Fatalf("settings = %d, want 1000", got)
	}
	if err := svc.CancelLimitChange(ctx, "t1", "u1", change.ID, "u1"); !errors.Is(err, ErrInvalidLimit) {
		t.Fatalf("second cancel err = %v, want ErrInvalidLimit", err)
	}
	if err := svc.CancelLimitChange(ctx, "t1", "u1", "missing", "u1"); !errors.Is(err, ErrLimitChangeNotFound) {
		t.Fatalf("missing cancel err = %v, want ErrLimitChangeNotFound", err)
	}
}

func TestCancelPendingRejectsOtherTenantAndUser(t *testing.T) {
	svc, _, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	change, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(2000), "u1")
	if err != nil {
		t.Fatalf("increase: %v", err)
	}
	if err := svc.CancelLimitChange(ctx, "t2", "u1", change.ID, "u1"); !errors.Is(err, ErrLimitChangeNotFound) {
		t.Fatalf("cross-tenant cancel err = %v, want ErrLimitChangeNotFound", err)
	}
	if err := svc.CancelLimitChange(ctx, "t1", "u2", change.ID, "u1"); !errors.Is(err, ErrLimitChangeNotFound) {
		t.Fatalf("cross-user cancel err = %v, want ErrLimitChangeNotFound", err)
	}
}

func TestSetLimitRemovalIsPendingThenDeletesSetting(t *testing.T) {
	svc, pool, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindLoss, PeriodMonth, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	change, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindLoss, PeriodMonth, nil, "u1")
	if err != nil || !pending {
		t.Fatalf("removal pending=%v err=%v", pending, err)
	}
	if change.Value != nil {
		t.Fatalf("pending removal value = %v, want nil", *change.Value)
	}
	if got, found := limitValue(t, pool, "t1", "u1", "USDT", KindLoss, PeriodMonth); !found || got != 1000 {
		t.Fatalf("settings before apply = %d found=%v", got, found)
	}
	clock.now = limitTestNow.Add(24 * time.Hour)
	if n, err := svc.ApplyDueLimitChanges(ctx); err != nil || n != 1 {
		t.Fatalf("apply n=%d err=%v", n, err)
	}
	if _, found := limitValue(t, pool, "t1", "u1", "USDT", KindLoss, PeriodMonth); found {
		t.Fatal("settings row still present after removal applied")
	}
}

func TestSetLimitPendingConflictBlocksIncreaseAndRemoval(t *testing.T) {
	svc, pool, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	change, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(5000), "u1")
	if err != nil || !pending {
		t.Fatalf("increase pending=%v err=%v", pending, err)
	}

	var violation *Violation
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(6000), "u1"); !errors.As(err, &violation) {
		t.Fatalf("second increase err = %v, want *Violation", err)
	}
	if violation.Code != "RG_RESTRICTION_ACTIVE" || violation.HTTPStatus != 409 {
		t.Fatalf("violation = %+v", violation)
	}
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, nil, "u1"); !errors.As(err, &violation) || violation.Code != "RG_RESTRICTION_ACTIVE" {
		t.Fatalf("removal with pending err = %v, want RG_RESTRICTION_ACTIVE", err)
	}

	// An equal-or-lower value is a decrease: it applies at once and drops the pending change.
	applied, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(800), "u1")
	if err != nil || pending || applied.ID != "" {
		t.Fatalf("decrease with pending: pending=%v change=%+v err=%v", pending, applied, err)
	}
	if got, _ := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); got != 800 {
		t.Fatalf("settings = %d, want 800", got)
	}
	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM rg_limit_changes WHERE id=$1`, change.ID).Scan(&status); err != nil {
		t.Fatalf("read pending status: %v", err)
	}
	if status != 3 {
		t.Fatalf("superseded pending status = %d, want 3", status)
	}
	// With the pending change gone a new increase is accepted again.
	if _, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(9000), "u1"); err != nil || !pending {
		t.Fatalf("increase after clearing pending: pending=%v err=%v", pending, err)
	}
}

func TestSetLimitValidation(t *testing.T) {
	svc, _, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()
	value := int64(1000)
	cases := []struct {
		name     string
		tenantID string
		userID   string
		currency string
		kind     Kind
		period   Period
		value    *int64
		actor    string
	}{
		{"unknown kind", "t1", "u1", "USDT", Kind(9), PeriodDay, &value, "u1"},
		{"unknown period", "t1", "u1", "USDT", KindDeposit, Period(9), &value, "u1"},
		{"money kind with session period", "t1", "u1", "USDT", KindDeposit, PeriodSession, &value, "u1"},
		{"session duration with day period", "t1", "u1", "USDT", KindSessionDuration, PeriodDay, &value, "u1"},
		{"daily duration with week period", "t1", "u1", "USDT", KindDailyDuration, PeriodWeek, &value, "u1"},
		{"negative money", "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(-1), "u1"},
		{"duration below 300", "t1", "u1", "USDT", KindSessionDuration, PeriodSession, int64Ptr(299), "u1"},
		{"duration above 86400", "t1", "u1", "USDT", KindDailyDuration, PeriodDay, int64Ptr(86401), "u1"},
		{"removal without setting", "t1", "u1", "USDT", KindDeposit, PeriodDay, nil, "u1"},
		{"blank tenant", " ", "u1", "USDT", KindDeposit, PeriodDay, &value, "u1"},
		{"blank user", "t1", "", "USDT", KindDeposit, PeriodDay, &value, "u1"},
		{"blank currency", "t1", "u1", "", KindDeposit, PeriodDay, &value, "u1"},
		{"blank actor", "t1", "u1", "USDT", KindDeposit, PeriodDay, &value, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := svc.SetLimit(ctx, tc.tenantID, tc.userID, tc.currency, tc.kind, tc.period, tc.value, tc.actor); !errors.Is(err, ErrInvalidLimit) {
				t.Fatalf("err = %v, want ErrInvalidLimit", err)
			}
		})
	}

	if _, pending, err := svc.SetLimit(ctx, "t1", "u-valid", "USDT", KindDeposit, PeriodDay, int64Ptr(0), "u-valid"); err != nil || pending {
		t.Fatalf("zero money limit: pending=%v err=%v", pending, err)
	}
	if _, pending, err := svc.SetLimit(ctx, "t1", "u-valid", "USDT", KindSessionDuration, PeriodSession, int64Ptr(300), "u-valid"); err != nil || pending {
		t.Fatalf("min duration limit: pending=%v err=%v", pending, err)
	}
	if _, pending, err := svc.SetLimit(ctx, "t1", "u-valid", "USDT", KindDailyDuration, PeriodDay, int64Ptr(86400), "u-valid"); err != nil || pending {
		t.Fatalf("max duration limit: pending=%v err=%v", pending, err)
	}
}

func TestSetLimitTenantAndCurrencyIsolation(t *testing.T) {
	svc, pool, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(500), "u1"); err != nil {
		t.Fatalf("t1 set: %v", err)
	}
	if _, _, err := svc.SetLimit(ctx, "t2", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("t2 set: %v", err)
	}
	if _, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(5000), "u1"); err != nil || !pending {
		t.Fatalf("t1 increase pending=%v err=%v", pending, err)
	}
	if _, pending, err := svc.SetLimit(ctx, "t1", "u1", "BTC", KindDeposit, PeriodDay, int64Ptr(3000), "u1"); err != nil || pending {
		t.Fatalf("currency-specific first set pending=%v err=%v", pending, err)
	}

	clock.now = limitTestNow.Add(24 * time.Hour)
	if n, err := svc.ApplyDueLimitChanges(ctx); err != nil || n != 1 {
		t.Fatalf("apply n=%d err=%v", n, err)
	}
	if got, _ := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); got != 5000 {
		t.Fatalf("t1 USDT = %d, want 5000", got)
	}
	if got, _ := limitValue(t, pool, "t2", "u1", "USDT", KindDeposit, PeriodDay); got != 1000 {
		t.Fatalf("t2 USDT = %d, want 1000", got)
	}
	if got, found := limitValue(t, pool, "t1", "u1", "BTC", KindDeposit, PeriodDay); !found || got != 3000 {
		t.Fatalf("t1 BTC = %d found=%v, want 3000", got, found)
	}
}

func TestAdminSetLimitImmediateAndCancelsPending(t *testing.T) {
	svc, pool, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	change, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(5000), "u1")
	if err != nil || !pending {
		t.Fatalf("increase pending=%v err=%v", pending, err)
	}

	if err := svc.AdminSetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(8000), "admin-1"); err != nil {
		t.Fatalf("admin set: %v", err)
	}
	if got, _ := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); got != 8000 {
		t.Fatalf("settings = %d, want 8000", got)
	}
	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM rg_limit_changes WHERE id=$1`, change.ID).Scan(&status); err != nil {
		t.Fatalf("read pending status: %v", err)
	}
	if status != 3 {
		t.Fatalf("pending status = %d, want 3 (canceled)", status)
	}

	if err := svc.AdminSetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, nil, "admin-1"); err != nil {
		t.Fatalf("admin remove: %v", err)
	}
	if _, found := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); found {
		t.Fatal("settings row still present after admin removal")
	}

	var role, action string
	if err := pool.QueryRow(ctx, `SELECT actor_role, action FROM rg_events
		WHERE tenant_id='t1' AND user_id='u1' AND actor='admin-1' ORDER BY id DESC LIMIT 1`).Scan(&role, &action); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	if role != "admin" {
		t.Fatalf("actor_role = %q, want admin", role)
	}
	if action == "" {
		t.Fatal("audit action is empty")
	}
}

func TestAdminSetLimitRejectsActiveSelfExclusion(t *testing.T) {
	svc, pool, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO rg_restrictions
		(id,tenant_id,user_id,kind,starts_at,ends_at,source,created_by)
		VALUES ('r1','t1','u1',$1,$2,$3,1,'u1')`,
		restrictionSelfExclude, limitTestNow.Add(-time.Hour), limitTestNow.Add(time.Hour)); err != nil {
		t.Fatalf("insert self-exclusion: %v", err)
	}

	err := svc.AdminSetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "admin-1")
	var violation *Violation
	if !errors.As(err, &violation) {
		t.Fatalf("err = %v, want *Violation", err)
	}
	if violation.Code != "RG_RESTRICTION_ACTIVE" || violation.HTTPStatus != 409 {
		t.Fatalf("violation = %+v", violation)
	}
	if _, found := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); found {
		t.Fatal("settings row written despite active self-exclusion")
	}

	// Cooling-off (kind 1) is not a self-exclusion and must not block admin limits.
	if _, err := pool.Exec(ctx, `INSERT INTO rg_restrictions
		(id,tenant_id,user_id,kind,starts_at,ends_at,source,created_by)
		VALUES ('r2','t1','u2',$1,$2,$3,1,'u1')`,
		restrictionCoolingOff, limitTestNow.Add(-time.Hour), limitTestNow.Add(time.Hour)); err != nil {
		t.Fatalf("insert cooling-off: %v", err)
	}
	if err := svc.AdminSetLimit(ctx, "t1", "u2", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "admin-1"); err != nil {
		t.Fatalf("admin set during cooling-off: %v", err)
	}

	// An expired self-exclusion no longer blocks.
	clock.now = limitTestNow.Add(2 * time.Hour)
	if err := svc.AdminSetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "admin-1"); err != nil {
		t.Fatalf("admin set after exclusion expiry: %v", err)
	}
}

func TestLimitAuditTrailUsesServiceClock(t *testing.T) {
	svc, pool, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	change, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(5000), "u1")
	if err != nil {
		t.Fatalf("increase: %v", err)
	}
	clock.now = limitTestNow.Add(-time.Hour) // audit timestamps follow the clock, not the database
	if err := svc.CancelLimitChange(ctx, "t1", "u1", change.ID, "u1"); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	rows, err := pool.Query(ctx, `SELECT action, actor, actor_role, detail::text, created_at
		FROM rg_events WHERE tenant_id='t1' AND user_id='u1' ORDER BY id`)
	if err != nil {
		t.Fatalf("query audit: %v", err)
	}
	defer rows.Close()
	type event struct {
		action, actor, role, detail string
		createdAt                   time.Time
	}
	var events []event
	for rows.Next() {
		var e event
		if err := rows.Scan(&e.action, &e.actor, &e.role, &e.detail, &e.createdAt); err != nil {
			t.Fatalf("scan audit: %v", err)
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("audit rows: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("audit events = %d (%+v), want 3", len(events), events)
	}
	wantActions := []string{"limit_set", "limit_change_requested", "limit_change_canceled"}
	for i, want := range wantActions {
		if events[i].action != want {
			t.Fatalf("event %d action = %q, want %q", i, events[i].action, want)
		}
		if events[i].actor != "u1" || events[i].role != "player" {
			t.Fatalf("event %d actor = %q/%q, want u1/player", i, events[i].actor, events[i].role)
		}
	}
	if !events[0].createdAt.Equal(limitTestNow) {
		t.Fatalf("first event at %v, want %v", events[0].createdAt, limitTestNow)
	}
	if !events[2].createdAt.Equal(limitTestNow.Add(-time.Hour)) {
		t.Fatalf("cancel event at %v, want clock time", events[2].createdAt)
	}
	if !containsAll(events[1].detail, `"change_id"`, `"effective_at"`, `5000`) {
		t.Fatalf("requested event detail = %s", events[1].detail)
	}
}

func containsAll(s string, substrs ...string) bool {
	for _, sub := range substrs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestNewServiceDefaultsDelayAndRejectsNilPool(t *testing.T) {
	if _, err := NewService(nil, nil, nil, Config{}); err == nil {
		t.Fatal("expected nil pool rejection")
	}
	pool, gamePool, depositPool := newTestEnv(t)
	clock := &testClock{now: limitTestNow}
	svc, err := NewService(pool, gamePool, depositPool, Config{}, WithClock(clock), nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if svc.cfg.LimitIncreaseDelay != 24*time.Hour {
		t.Fatalf("LimitIncreaseDelay = %v, want 24h", svc.cfg.LimitIncreaseDelay)
	}
	if svc.gamePool != gamePool || svc.depositPool != depositPool {
		t.Fatal("game/deposit pools not stored")
	}
	if _, _, err := svc.SetLimit(context.Background(), "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	change, pending, err := svc.SetLimit(context.Background(), "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(2000), "u1")
	if err != nil || !pending {
		t.Fatalf("increase pending=%v err=%v", pending, err)
	}
	if !change.EffectiveAt.Equal(limitTestNow.Add(24 * time.Hour)) {
		t.Fatalf("effective_at = %v, want default 24h delay", change.EffectiveAt)
	}
}

func TestSetLimitConcurrentIncreasesLeaveOnePending(t *testing.T) {
	svc, pool, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}

	var wg sync.WaitGroup
	results := make([]error, 2)
	for i, raise := range []int64{5000, 6000} {
		wg.Add(1)
		go func(i int, raise int64) {
			defer wg.Done()
			_, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(raise), "u1")
			results[i] = err
		}(i, raise)
	}
	wg.Wait()

	success, conflicts := 0, 0
	for _, err := range results {
		var violation *Violation
		switch {
		case err == nil:
			success++
		case errors.As(err, &violation) && violation.Code == "RG_RESTRICTION_ACTIVE":
			conflicts++
		default:
			t.Fatalf("unexpected concurrency error: %v", err)
		}
	}
	if success != 1 || conflicts != 1 {
		t.Fatalf("success=%d conflicts=%d, want 1/1", success, conflicts)
	}
	var pending int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM rg_limit_changes
		WHERE tenant_id='t1' AND user_id='u1' AND status=1`).Scan(&pending); err != nil {
		t.Fatalf("count pending: %v", err)
	}
	if pending != 1 {
		t.Fatalf("pending rows = %d, want 1", pending)
	}
}
