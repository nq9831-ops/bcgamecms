package responsible

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// limitTestNow is the fixed service time used by the limit tests.
var limitTestNow = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// adminTestIP is the client address the admin tests record in rg_events.
const adminTestIP = "203.0.113.7"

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

// adminAuditCount counts the operator-written rg_events rows, so rejected
// AdminSetLimit calls can be pinned to leave no audit trail behind.
func adminAuditCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM rg_events
		WHERE tenant_id='t1' AND user_id='u1' AND actor='admin-1'`).Scan(&count); err != nil {
		t.Fatalf("count admin audits: %v", err)
	}
	return count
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

	// A decrease tightens protection: it applies at once and supersedes the
	// pending increase.
	if err := svc.AdminSetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(800), "admin-1", adminTestIP); err != nil {
		t.Fatalf("admin decrease: %v", err)
	}
	if got, _ := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); got != 800 {
		t.Fatalf("settings = %d, want 800", got)
	}
	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM rg_limit_changes WHERE id=$1`, change.ID).Scan(&status); err != nil {
		t.Fatalf("read pending status: %v", err)
	}
	if status != 3 {
		t.Fatalf("pending status = %d, want 3 (canceled)", status)
	}

	// A key with no active limit accepts a first operator value: adding
	// protection is always allowed.
	if err := svc.AdminSetLimit(ctx, "t1", "u1", "USDT", KindWager, PeriodWeek, int64Ptr(7000), "admin-1", adminTestIP); err != nil {
		t.Fatalf("admin first set: %v", err)
	}
	if got, found := limitValue(t, pool, "t1", "u1", "USDT", KindWager, PeriodWeek); !found || got != 7000 {
		t.Fatalf("wager limit = %d found=%v, want 7000", got, found)
	}

	var role, action, ip string
	if err := pool.QueryRow(ctx, `SELECT actor_role, action, ip FROM rg_events
		WHERE tenant_id='t1' AND user_id='u1' AND actor='admin-1' ORDER BY id DESC LIMIT 1`).Scan(&role, &action, &ip); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	if role != "admin" {
		t.Fatalf("actor_role = %q, want admin", role)
	}
	if action != actionLimitAdminSet {
		t.Fatalf("action = %q, want %q", action, actionLimitAdminSet)
	}
	if ip != adminTestIP {
		t.Fatalf("audit ip = %q, want %q", ip, adminTestIP)
	}
}

// TestAdminSetLimitEqualValueAllowed pins that re-applying the current value is
// not a relaxation: it succeeds immediately like a decrease.
func TestAdminSetLimitEqualValueAllowed(t *testing.T) {
	svc, pool, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	if err := svc.AdminSetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "admin-1", adminTestIP); err != nil {
		t.Fatalf("admin equal set: %v", err)
	}
	if got, _ := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); got != 1000 {
		t.Fatalf("settings = %d, want 1000", got)
	}
	if adminAuditCount(t, pool) == 0 {
		t.Fatal("equal-value admin set wrote no audit event")
	}
}

// TestAdminSetLimitRejectsIncrease pins the tightened operator policy: raising
// an active limit is forbidden outright, cancels nothing and writes no audit.
func TestAdminSetLimitRejectsIncrease(t *testing.T) {
	svc, pool, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	change, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(5000), "u1")
	if err != nil || !pending {
		t.Fatalf("increase pending=%v err=%v", pending, err)
	}
	before := adminAuditCount(t, pool)

	err = svc.AdminSetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1001), "admin-1", adminTestIP)
	var violation *Violation
	if !errors.As(err, &violation) {
		t.Fatalf("err = %v, want *Violation", err)
	}
	if violation.Code != "RG_ADMIN_RELAX_FORBIDDEN" || violation.HTTPStatus != 409 {
		t.Fatalf("violation = %+v, want RG_ADMIN_RELAX_FORBIDDEN/409", violation)
	}
	if got, _ := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); got != 1000 {
		t.Fatalf("settings = %d, want the untouched 1000", got)
	}
	// The rejected call must not consume the pending change either: it rolled
	// back entirely.
	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM rg_limit_changes WHERE id=$1`, change.ID).Scan(&status); err != nil {
		t.Fatalf("read pending status: %v", err)
	}
	if status != 1 {
		t.Fatalf("pending status = %d, want 1 (still pending)", status)
	}
	if got := adminAuditCount(t, pool); got != before {
		t.Fatalf("admin audit count = %d, want the untouched %d", got, before)
	}
}

// TestAdminSetLimitRejectsRemovalOfActiveLimit pins that a nil value means
// removal - a relaxation - and is forbidden while a limit is active. This also
// closes the "remove first, then raise" detour.
func TestAdminSetLimitRejectsRemovalOfActiveLimit(t *testing.T) {
	svc, pool, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	before := adminAuditCount(t, pool)

	err := svc.AdminSetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, nil, "admin-1", adminTestIP)
	var violation *Violation
	if !errors.As(err, &violation) {
		t.Fatalf("err = %v, want *Violation", err)
	}
	if violation.Code != "RG_ADMIN_RELAX_FORBIDDEN" || violation.HTTPStatus != 409 {
		t.Fatalf("violation = %+v, want RG_ADMIN_RELAX_FORBIDDEN/409", violation)
	}
	if got, _ := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); got != 1000 {
		t.Fatalf("settings = %d, want the untouched 1000", got)
	}
	if got := adminAuditCount(t, pool); got != before {
		t.Fatalf("admin audit count = %d, want the untouched %d", got, before)
	}
}

// TestAdminSetLimitRemovalWithoutActiveLimitIsInvalid pins the empty-key
// removal semantics: with nothing to remove the request is structurally
// invalid (mirrors the player-side removal of a missing limit), not a silent
// no-op success, so no misleading audit or change row is written.
func TestAdminSetLimitRemovalWithoutActiveLimitIsInvalid(t *testing.T) {
	svc, pool, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()

	err := svc.AdminSetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, nil, "admin-1", adminTestIP)
	if !errors.Is(err, ErrInvalidLimit) {
		t.Fatalf("err = %v, want ErrInvalidLimit", err)
	}
	if _, found := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); found {
		t.Fatal("settings row written by rejected removal")
	}
	if got := adminAuditCount(t, pool); got != 0 {
		t.Fatalf("admin audit count = %d, want 0", got)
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

	err := svc.AdminSetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "admin-1", adminTestIP)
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
	if err := svc.AdminSetLimit(ctx, "t1", "u2", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "admin-1", adminTestIP); err != nil {
		t.Fatalf("admin set during cooling-off: %v", err)
	}

	// An expired self-exclusion no longer blocks.
	clock.now = limitTestNow.Add(2 * time.Hour)
	if err := svc.AdminSetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "admin-1", adminTestIP); err != nil {
		t.Fatalf("admin set after exclusion expiry: %v", err)
	}
}

// TestSetLimitAndCancelRejectActiveSelfExclusion pins spec §5: while a
// self-exclusion is active every new limit change, including cancelling a
// pending one, is rejected with RG_RESTRICTION_ACTIVE. A cooling-off restricts
// play but must not freeze the player's limits.
func TestSetLimitAndCancelRejectActiveSelfExclusion(t *testing.T) {
	svc, pool, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	change, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(5000), "u1")
	if err != nil || !pending {
		t.Fatalf("increase pending=%v err=%v", pending, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO rg_restrictions
		(id,tenant_id,user_id,kind,starts_at,ends_at,source,created_by)
		VALUES ('r1','t1','u1',$1,$2,$3,1,'u1')`,
		restrictionSelfExclude, limitTestNow.Add(-time.Hour), limitTestNow.Add(time.Hour)); err != nil {
		t.Fatalf("insert self-exclusion: %v", err)
	}

	var violation *Violation
	// A decrease would normally apply immediately; during self-exclusion it is
	// still a new limit change and must be refused.
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(500), "u1"); !errors.As(err, &violation) {
		t.Fatalf("set during self-exclusion err = %v, want *Violation", err)
	}
	if violation.Code != "RG_RESTRICTION_ACTIVE" || violation.HTTPStatus != 409 {
		t.Fatalf("set violation = %+v", violation)
	}
	if got, found := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); !found || got != 1000 {
		t.Fatalf("settings = %d found=%v, want unchanged 1000", got, found)
	}

	violation = nil
	if err := svc.CancelLimitChange(ctx, "t1", "u1", change.ID, "u1"); !errors.As(err, &violation) {
		t.Fatalf("cancel during self-exclusion err = %v, want *Violation", err)
	}
	if violation.Code != "RG_RESTRICTION_ACTIVE" || violation.HTTPStatus != 409 {
		t.Fatalf("cancel violation = %+v", violation)
	}
	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM rg_limit_changes WHERE id=$1`, change.ID).Scan(&status); err != nil {
		t.Fatalf("read pending status: %v", err)
	}
	if status != limitChangePending {
		t.Fatalf("pending status = %d, want %d (still pending)", status, limitChangePending)
	}

	// Cooling-off is not a self-exclusion: limits stay editable.
	if _, err := pool.Exec(ctx, `INSERT INTO rg_restrictions
		(id,tenant_id,user_id,kind,starts_at,ends_at,source,created_by)
		VALUES ('r2','t1','u2',$1,$2,$3,1,'u2')`,
		restrictionCoolingOff, limitTestNow.Add(-time.Hour), limitTestNow.Add(time.Hour)); err != nil {
		t.Fatalf("insert cooling-off: %v", err)
	}
	if _, pending, err := svc.SetLimit(ctx, "t1", "u2", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u2"); err != nil || pending {
		t.Fatalf("set during cooling-off pending=%v err=%v", pending, err)
	}
	coolingChange, pending, err := svc.SetLimit(ctx, "t1", "u2", "USDT", KindDeposit, PeriodDay, int64Ptr(5000), "u2")
	if err != nil || !pending {
		t.Fatalf("increase during cooling-off pending=%v err=%v", pending, err)
	}
	if err := svc.CancelLimitChange(ctx, "t1", "u2", coolingChange.ID, "u2"); err != nil {
		t.Fatalf("cancel during cooling-off: %v", err)
	}

	// Once the self-exclusion expires the pending change can be cancelled again.
	clock.now = limitTestNow.Add(2 * time.Hour)
	if err := svc.CancelLimitChange(ctx, "t1", "u1", change.ID, "u1"); err != nil {
		t.Fatalf("cancel after exclusion expiry: %v", err)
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

// countAudits counts rg_events rows for an action and change id.
func countAudits(t *testing.T, pool *pgxpool.Pool, action, changeID string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM rg_events
		WHERE action=$1 AND detail->>'change_id'=$2`, action, changeID).Scan(&n); err != nil {
		t.Fatalf("count %s audits: %v", action, err)
	}
	return n
}

func TestApplyDueAuditRecordsEffectiveAt(t *testing.T) {
	svc, pool, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	change, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(5000), "u1")
	if err != nil || !pending {
		t.Fatalf("increase pending=%v err=%v", pending, err)
	}
	var storedEffective time.Time
	if err := pool.QueryRow(ctx, `SELECT effective_at FROM rg_limit_changes WHERE id=$1`, change.ID).Scan(&storedEffective); err != nil {
		t.Fatalf("read stored effective_at: %v", err)
	}

	clock.now = limitTestNow.Add(24 * time.Hour)
	if n, err := svc.ApplyDueLimitChanges(ctx); err != nil || n != 1 {
		t.Fatalf("apply n=%d err=%v", n, err)
	}

	var auditedEffective time.Time
	if err := pool.QueryRow(ctx, `SELECT (detail->>'effective_at')::timestamptz FROM rg_events
		WHERE action=$1 AND detail->>'change_id'=$2`, actionLimitChangeApplied, change.ID).Scan(&auditedEffective); err != nil {
		t.Fatalf("read applied audit effective_at: %v", err)
	}
	if auditedEffective.IsZero() {
		t.Fatalf("applied audit effective_at is the zero time, want %v", storedEffective)
	}
	if !auditedEffective.Equal(storedEffective) {
		t.Fatalf("applied audit effective_at = %v, want stored %v", auditedEffective, storedEffective)
	}
}

func TestApplyDueAppliesMultipleRows(t *testing.T) {
	svc, pool, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()
	for _, userID := range []string{"u1", "u2"} {
		if _, _, err := svc.SetLimit(ctx, "t1", userID, "USDT", KindDeposit, PeriodDay, int64Ptr(1000), userID); err != nil {
			t.Fatalf("set base %s: %v", userID, err)
		}
		if _, pending, err := svc.SetLimit(ctx, "t1", userID, "USDT", KindDeposit, PeriodDay, int64Ptr(5000), userID); err != nil || !pending {
			t.Fatalf("increase %s pending=%v err=%v", userID, pending, err)
		}
	}
	if _, _, err := svc.SetLimit(ctx, "t1", "u3", "USDT", KindLoss, PeriodWeek, int64Ptr(2000), "u3"); err != nil {
		t.Fatalf("set u3 base: %v", err)
	}
	if _, pending, err := svc.SetLimit(ctx, "t1", "u3", "USDT", KindLoss, PeriodWeek, nil, "u3"); err != nil || !pending {
		t.Fatalf("u3 removal pending=%v err=%v", pending, err)
	}

	clock.now = limitTestNow.Add(24 * time.Hour)
	if n, err := svc.ApplyDueLimitChanges(ctx); err != nil || n != 3 {
		t.Fatalf("apply n=%d err=%v, want 3", n, err)
	}
	for _, userID := range []string{"u1", "u2"} {
		if got, found := limitValue(t, pool, "t1", userID, "USDT", KindDeposit, PeriodDay); !found || got != 5000 {
			t.Fatalf("%s settings = %d found=%v, want 5000", userID, got, found)
		}
	}
	if _, found := limitValue(t, pool, "t1", "u3", "USDT", KindLoss, PeriodWeek); found {
		t.Fatal("u3 loss setting still present after removal applied")
	}
	if n, err := svc.ApplyDueLimitChanges(ctx); err != nil || n != 0 {
		t.Fatalf("second apply n=%d err=%v", n, err)
	}
}

func TestApplyDueWaitsForUserLock(t *testing.T) {
	svc, pool, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	if _, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(5000), "u1"); err != nil || !pending {
		t.Fatalf("increase pending=%v err=%v", pending, err)
	}
	clock.now = limitTestNow.Add(24 * time.Hour)

	// Hold the per-user advisory lock the way SetLimit/CancelLimitChange do.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire holder connection: %v", err)
	}
	defer conn.Release()
	holder, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "t1:u1"); err != nil {
		t.Fatalf("hold user lock: %v", err)
	}

	type applyResult struct {
		n   int
		err error
	}
	done := make(chan applyResult, 1)
	go func() {
		n, err := svc.ApplyDueLimitChanges(ctx)
		done <- applyResult{n: n, err: err}
	}()
	select {
	case r := <-done:
		t.Fatalf("ApplyDueLimitChanges returned while the user lock was held: n=%d err=%v", r.n, r.err)
	case <-time.After(300 * time.Millisecond):
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release user lock: %v", err)
	}
	select {
	case r := <-done:
		if r.err != nil || r.n != 1 {
			t.Fatalf("apply after lock release n=%d err=%v, want 1", r.n, r.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ApplyDueLimitChanges did not finish after the user lock was released")
	}
	if got, _ := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); got != 5000 {
		t.Fatalf("settings = %d, want 5000", got)
	}
}

func TestApplyDueRacesDecreaseWithoutFalseCancelAudit(t *testing.T) {
	svc, pool, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()
	const users = 8
	changeIDs := make([]string, users)
	for i := 0; i < users; i++ {
		userID := fmt.Sprintf("u-race-%d", i)
		if _, _, err := svc.SetLimit(ctx, "t1", userID, "USDT", KindDeposit, PeriodDay, int64Ptr(1000), userID); err != nil {
			t.Fatalf("set base %d: %v", i, err)
		}
		change, pending, err := svc.SetLimit(ctx, "t1", userID, "USDT", KindDeposit, PeriodDay, int64Ptr(5000), userID)
		if err != nil || !pending {
			t.Fatalf("increase %d pending=%v err=%v", i, pending, err)
		}
		changeIDs[i] = change.ID
	}
	clock.now = limitTestNow.Add(24 * time.Hour)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if _, err := svc.ApplyDueLimitChanges(ctx); err != nil {
			t.Errorf("apply: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < users; i++ {
			if _, _, err := svc.SetLimit(ctx, "t1", fmt.Sprintf("u-race-%d", i), "USDT", KindDeposit, PeriodDay, int64Ptr(500), "u1"); err != nil {
				t.Errorf("decrease %d: %v", i, err)
			}
		}
	}()
	wg.Wait()

	for i := 0; i < users; i++ {
		var status int16
		if err := pool.QueryRow(ctx, `SELECT status FROM rg_limit_changes WHERE id=$1`, changeIDs[i]).Scan(&status); err != nil {
			t.Fatalf("read status %d: %v", i, err)
		}
		canceled := countAudits(t, pool, actionLimitChangeCanceled, changeIDs[i])
		applied := countAudits(t, pool, actionLimitChangeApplied, changeIDs[i])
		switch status {
		case limitChangeApplied:
			if applied != 1 {
				t.Fatalf("change %d applied but applied audits = %d", i, applied)
			}
			if canceled != 0 {
				t.Fatalf("change %d applied but %d cancellation audits written", i, canceled)
			}
		case limitChangeCanceled:
			if canceled != 1 {
				t.Fatalf("change %d canceled but cancellation audits = %d", i, canceled)
			}
		default:
			t.Fatalf("change %d status = %d, want applied or canceled", i, status)
		}
		if got, _ := limitValue(t, pool, "t1", fmt.Sprintf("u-race-%d", i), "USDT", KindDeposit, PeriodDay); got != 500 {
			t.Fatalf("user %d settings = %d, want the decrease 500", i, got)
		}
	}
}

func TestSetLimitEqualValueWithPending(t *testing.T) {
	svc, pool, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	change, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(5000), "u1")
	if err != nil || !pending {
		t.Fatalf("increase pending=%v err=%v", pending, err)
	}

	// Re-submitting the current value is not an increase: it applies at once and
	// drops the pending raise.
	equal := int64(1000)
	if _, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, &equal, "u1"); err != nil || pending {
		t.Fatalf("equal value pending=%v err=%v", pending, err)
	}
	if got, _ := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); got != 1000 {
		t.Fatalf("settings = %d, want 1000", got)
	}
	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM rg_limit_changes WHERE id=$1`, change.ID).Scan(&status); err != nil {
		t.Fatalf("read pending status: %v", err)
	}
	if status != limitChangeCanceled {
		t.Fatalf("pending status = %d, want %d (canceled)", status, limitChangeCanceled)
	}
	if n := countAudits(t, pool, actionLimitChangeCanceled, change.ID); n != 1 {
		t.Fatalf("cancellation audits = %d, want 1", n)
	}

	clock.now = limitTestNow.Add(24 * time.Hour)
	if n, err := svc.ApplyDueLimitChanges(ctx); err != nil || n != 0 {
		t.Fatalf("apply n=%d err=%v, want 0", n, err)
	}
	if got, _ := limitValue(t, pool, "t1", "u1", "USDT", KindDeposit, PeriodDay); got != 1000 {
		t.Fatalf("settings after apply = %d, want 1000", got)
	}
}

func TestCancelPendingChangeIsScopedAndRefusesAppliedRow(t *testing.T) {
	svc, pool, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()
	if _, _, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(1000), "u1"); err != nil {
		t.Fatalf("set base: %v", err)
	}
	change, pending, err := svc.SetLimit(ctx, "t1", "u1", "USDT", KindDeposit, PeriodDay, int64Ptr(5000), "u1")
	if err != nil || !pending {
		t.Fatalf("increase pending=%v err=%v", pending, err)
	}

	tx, err := svc.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Wrong owner must not touch the row.
	if canceled, err := cancelPendingLimitChange(ctx, tx, "t1", "u2", change.ID); err != nil || canceled {
		t.Fatalf("cross-user cancel canceled=%v err=%v", canceled, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	clock.now = limitTestNow.Add(24 * time.Hour)
	if n, err := svc.ApplyDueLimitChanges(ctx); err != nil || n != 1 {
		t.Fatalf("apply n=%d err=%v", n, err)
	}

	tx2, err := svc.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin second: %v", err)
	}
	defer func() { _ = tx2.Rollback(ctx) }()
	if canceled, err := cancelPendingLimitChange(ctx, tx2, "t1", "u1", change.ID); err != nil || canceled {
		t.Fatalf("applied row canceled=%v err=%v, want false", canceled, err)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatalf("commit second: %v", err)
	}
	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM rg_limit_changes WHERE id=$1`, change.ID).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if status != limitChangeApplied {
		t.Fatalf("status = %d, want %d (applied)", status, limitChangeApplied)
	}
	if n := countAudits(t, pool, actionLimitChangeCanceled, change.ID); n != 0 {
		t.Fatalf("cancellation audits = %d, want 0", n)
	}
}

// lockedClock is a Clock whose instant can be moved while a service call is in
// flight, so a test can advance time between a pre-lock and a post-lock sample.
type lockedClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *lockedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *lockedClock) set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

// TestLimitWritesSeeSelfExclusionCommittedWhileWaitingForLock proves SetLimit,
// CancelLimitChange and AdminSetLimit sample the clock inside the per-user
// advisory lock, exactly like createRestriction does.
//
// The exclusion is committed while the caller waits on the lock and starts one
// hour after the instant a pre-lock caller would have sampled. A caller holding
// that stale instant evaluates starts_at <= now against the past and misses the
// exclusion, so the limit write goes through instead of being rejected with
// RG_RESTRICTION_ACTIVE.
func TestLimitWritesSeeSelfExclusionCommittedWhileWaitingForLock(t *testing.T) {
	pool, gamePool, depositPool := newTestEnv(t)
	clock := &lockedClock{now: limitTestNow}
	svc, err := NewService(pool, gamePool, depositPool, Config{LimitIncreaseDelay: 24 * time.Hour}, WithClock(clock))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	ctx := context.Background()

	exclusionStarts := limitTestNow.Add(time.Hour)
	postLockNow := limitTestNow.Add(2 * time.Hour)

	cases := []struct {
		name    string
		user    string
		prepare func(t *testing.T, userID string) string
		call    func(ctx context.Context, userID, changeID string) error
	}{
		{
			name: "SetLimit",
			user: "u-lock-set",
			prepare: func(t *testing.T, userID string) string {
				setTestLimit(t, svc, "t1", userID, "USDT", KindDeposit, PeriodDay, 1000)
				return ""
			},
			call: func(ctx context.Context, userID, _ string) error {
				_, _, err := svc.SetLimit(ctx, "t1", userID, "USDT", KindDeposit, PeriodDay, int64Ptr(5000), userID)
				return err
			},
		},
		{
			name: "CancelLimitChange",
			user: "u-lock-cancel",
			prepare: func(t *testing.T, userID string) string {
				setTestLimit(t, svc, "t1", userID, "USDT", KindDeposit, PeriodDay, 1000)
				change, pending, err := svc.SetLimit(ctx, "t1", userID, "USDT", KindDeposit, PeriodDay, int64Ptr(5000), userID)
				if err != nil || !pending {
					t.Fatalf("seed pending change: pending=%v err=%v", pending, err)
				}
				return change.ID
			},
			call: func(ctx context.Context, userID, changeID string) error {
				return svc.CancelLimitChange(ctx, "t1", userID, changeID, userID)
			},
		},
		{
			name: "AdminSetLimit",
			user: "u-lock-admin",
			prepare: func(t *testing.T, userID string) string {
				setTestLimit(t, svc, "t1", userID, "USDT", KindDeposit, PeriodDay, 1000)
				return ""
			},
			call: func(ctx context.Context, userID, _ string) error {
				return svc.AdminSetLimit(ctx, "t1", userID, "USDT", KindDeposit, PeriodDay, int64Ptr(5000), "admin-1", adminTestIP)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			changeID := tc.prepare(t, tc.user)
			clock.set(limitTestNow)

			// Hold the per-user advisory lock the way every limit write does.
			conn, err := pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire holder connection: %v", err)
			}
			defer conn.Release()
			holder, err := conn.Begin(ctx)
			if err != nil {
				t.Fatalf("begin holder: %v", err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if _, err := holder.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "t1:"+tc.user); err != nil {
				t.Fatalf("hold user lock: %v", err)
			}

			done := make(chan error, 1)
			go func() { done <- tc.call(ctx, tc.user, changeID) }()
			select {
			case err := <-done:
				t.Fatalf("%s returned while the user lock was held: %v", tc.name, err)
			case <-time.After(300 * time.Millisecond):
			}

			// Commit a permanent self-exclusion starting after the pre-lock
			// instant, then move the clock past it and release the lock. The
			// waiter can only read the clock after this commit, so a post-lock
			// sample is guaranteed to see the exclusion.
			if _, err := holder.Exec(ctx, `INSERT INTO rg_restrictions
					(id, tenant_id, user_id, kind, starts_at, ends_at, source, reason, created_by, created_at)
				VALUES ($1, 't1', $2, $3, $4, NULL, $5, '', $2, $4)`,
				tc.user+"-excl", tc.user, restrictionSelfExclude, exclusionStarts, restrictionSourcePlayer); err != nil {
				t.Fatalf("insert self-exclusion: %v", err)
			}
			clock.set(postLockNow)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("commit self-exclusion and release user lock: %v", err)
			}

			select {
			case err := <-done:
				requireRestrictionConflict(t, err)
			case <-time.After(10 * time.Second):
				t.Fatalf("%s did not finish after the user lock was released", tc.name)
			}

			// The rejected write must not have touched the setting.
			if got, _ := limitValue(t, pool, "t1", tc.user, "USDT", KindDeposit, PeriodDay); got != 1000 {
				t.Fatalf("%s settings = %d, want the untouched 1000", tc.name, got)
			}
		})
	}
}

// TestApplyDueSkipsPoisonRowAndAppliesOtherUsers proves one permanently-failing
// row cannot stall every other user's due increases. rg_limit_changes has no
// CHECK on value, so a negative amount is representable there but violates the
// rg_limit_settings value >= 0 CHECK on apply. The poison row sorts first, which
// is exactly the head-of-line position that used to abort the whole pass and be
// re-selected unchanged on the next tick.
func TestApplyDueSkipsPoisonRowAndAppliesOtherUsers(t *testing.T) {
	svc, pool, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()

	setTestLimit(t, svc, "t1", "u-good", "USDT", KindDeposit, PeriodDay, 1000)
	good, pending, err := svc.SetLimit(ctx, "t1", "u-good", "USDT", KindDeposit, PeriodDay, int64Ptr(5000), "u-good")
	if err != nil || !pending {
		t.Fatalf("increase pending=%v err=%v", pending, err)
	}

	const poisonID = "poison-change"
	if _, err := pool.Exec(ctx, `INSERT INTO rg_limit_changes
			(id, tenant_id, user_id, currency, kind, period, value, requested_at, effective_at, status, requested_by)
		VALUES ($1, 't1', 'u-poison', 'USDT', $2, $3, $4, $5, $5, $6, 'u-poison')`,
		poisonID, int16(KindDeposit), int16(PeriodDay), int64(-500), limitTestNow, limitChangePending); err != nil {
		t.Fatalf("seed poison change: %v", err)
	}

	clock.now = limitTestNow.Add(24 * time.Hour)
	n, err := svc.ApplyDueLimitChanges(ctx)
	if err != nil {
		t.Fatalf("a poison row aborted the pass: %v", err)
	}
	if n != 1 {
		t.Fatalf("applied = %d, want 1 (the valid row behind the poison one)", n)
	}
	if got, found := limitValue(t, pool, "t1", "u-good", "USDT", KindDeposit, PeriodDay); !found || got != 5000 {
		t.Fatalf("u-good settings = %d found=%v, want 5000", got, found)
	}

	// The poison row stays pending: it must not be silently marked applied.
	var status int16
	if err := pool.QueryRow(ctx, `SELECT status FROM rg_limit_changes WHERE id=$1`, poisonID).Scan(&status); err != nil {
		t.Fatalf("read poison status: %v", err)
	}
	if status != limitChangePending {
		t.Fatalf("poison status = %d, want %d (still pending)", status, limitChangePending)
	}
	if _, found := limitValue(t, pool, "t1", "u-poison", "USDT", KindDeposit, PeriodDay); found {
		t.Fatal("poison row wrote a settings row")
	}
	if n := countAudits(t, pool, actionLimitChangeApplied, good.ID); n != 1 {
		t.Fatalf("applied audits for the valid change = %d, want 1", n)
	}

	// A second pass retries the poison row, applies nothing new and never
	// duplicates the change that already went through.
	n, err = svc.ApplyDueLimitChanges(ctx)
	if err != nil || n != 0 {
		t.Fatalf("second apply n=%d err=%v, want 0/nil", n, err)
	}
	if got, _ := limitValue(t, pool, "t1", "u-good", "USDT", KindDeposit, PeriodDay); got != 5000 {
		t.Fatalf("u-good settings after second pass = %d, want 5000", got)
	}
	if n := countAudits(t, pool, actionLimitChangeApplied, good.ID); n != 1 {
		t.Fatalf("applied audits after second pass = %d, want 1", n)
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM rg_limit_changes WHERE id=$1`, poisonID).Scan(&status); err != nil {
		t.Fatalf("re-read poison status: %v", err)
	}
	if status != limitChangePending {
		t.Fatalf("poison status after second pass = %d, want %d", status, limitChangePending)
	}
}

// TestConnectionLevelErrorClassification pins which failures abort an applier
// pass (the connection is gone, no further row can be read) and which are
// row-level and must be logged and skipped.
func TestConnectionLevelErrorClassification(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		connection bool
	}{
		{"settings check violation", &pgconn.PgError{Code: "23514"}, false},
		{"unique violation", &pgconn.PgError{Code: "23505"}, false},
		{"serialization failure", &pgconn.PgError{Code: "40001"}, false},
		{"wrapped check violation", fmt.Errorf("responsible: upsert limit setting: %w", &pgconn.PgError{Code: "23514"}), false},
		{"connection exception class 08", &pgconn.PgError{Code: "08006"}, true},
		{"admin shutdown", &pgconn.PgError{Code: "57P01"}, true},
		{"crash shutdown", &pgconn.PgError{Code: "57P02"}, true},
		{"cannot connect now", &pgconn.PgError{Code: "57P03"}, true},
		{"context canceled", context.Canceled, true},
		{"deadline exceeded", context.DeadlineExceeded, true},
		{"transaction closed", pgx.ErrTxClosed, true},
		{"eof", io.EOF, true},
		{"wrapped eof", fmt.Errorf("responsible: commit: %w", io.EOF), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := connectionLevelError(tc.err); got != tc.connection {
				t.Fatalf("connectionLevelError(%v) = %v, want %v", tc.err, got, tc.connection)
			}
		})
	}
	if connectionLevelError(nil) {
		t.Fatal("nil error classified as connection-level")
	}
}
