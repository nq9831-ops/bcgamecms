package responsible

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// requireRestrictionConflict asserts that err is the 409 RG_RESTRICTION_ACTIVE
// violation returned for conflicting restriction changes.
func requireRestrictionConflict(t *testing.T, err error) {
	t.Helper()
	var v *Violation
	if !errors.As(err, &v) {
		t.Fatalf("expected RG_RESTRICTION_ACTIVE violation, got %v", err)
	}
	if v.Code != "RG_RESTRICTION_ACTIVE" || v.HTTPStatus != 409 {
		t.Fatalf("violation = %s/%d, want RG_RESTRICTION_ACTIVE/409", v.Code, v.HTTPStatus)
	}
}

// storedRestriction is a rg_restrictions row as written to the database.
type storedRestriction struct {
	kind      int16
	startsAt  time.Time
	endsAt    *time.Time
	source    int16
	reason    string
	createdBy string
}

// loadRestriction reads one restriction row by id.
func loadRestriction(t *testing.T, pool *pgxpool.Pool, id string) storedRestriction {
	t.Helper()
	var r storedRestriction
	err := pool.QueryRow(context.Background(), `SELECT kind, starts_at, ends_at, source, reason, created_by
		FROM rg_restrictions WHERE id=$1`, id).
		Scan(&r.kind, &r.startsAt, &r.endsAt, &r.source, &r.reason, &r.createdBy)
	if err != nil {
		t.Fatalf("read restriction %s: %v", id, err)
	}
	return r
}

// restrictionRowCount counts restriction rows for a tenant and user.
func restrictionRowCount(t *testing.T, pool *pgxpool.Pool, tenantID, userID string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM rg_restrictions
		WHERE tenant_id=$1 AND user_id=$2`, tenantID, userID).Scan(&n); err != nil {
		t.Fatalf("count restrictions: %v", err)
	}
	return n
}

// lastRestrictionAudit reads the newest restriction.create event.
func lastRestrictionAudit(t *testing.T, pool *pgxpool.Pool, tenantID, userID string) (detail map[string]any, actor, role, ip string) {
	t.Helper()
	var raw []byte
	err := pool.QueryRow(context.Background(), `SELECT detail, actor, actor_role, ip
		FROM rg_events
		WHERE tenant_id=$1 AND user_id=$2 AND action=$3
		ORDER BY id DESC LIMIT 1`, tenantID, userID, actionRestrictionCreate).
		Scan(&raw, &actor, &role, &ip)
	if err != nil {
		t.Fatalf("read restriction audit: %v", err)
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatalf("decode audit detail: %v", err)
	}
	return detail, actor, role, ip
}

func TestCoolingOffUpgradeAndPermanentExclusion(t *testing.T) {
	svc, pool, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()

	cooling, err := svc.StartCoolingOff(ctx, "t1", "u1", 24*time.Hour, "u1")
	if err != nil {
		t.Fatalf("start cooling: %v", err)
	}
	if cooling.Kind != RestrictionCooling || cooling.EndsAt == nil ||
		!cooling.EndsAt.Equal(limitTestNow.Add(24*time.Hour)) {
		t.Fatalf("cooling = %+v, want cooling until %s", cooling, limitTestNow.Add(24*time.Hour))
	}
	if _, err := svc.StartCoolingOff(ctx, "t1", "u1", 7*24*time.Hour, "u1"); err == nil {
		t.Fatal("expected active cooling conflict")
	} else {
		requireRestrictionConflict(t, err)
	}

	excl, err := svc.StartSelfExclusion(ctx, "t1", "u1", 0, "u1")
	if err != nil || excl.EndsAt != nil {
		t.Fatalf("permanent = %+v err=%v", excl, err)
	}
	if _, err := svc.StartSelfExclusion(ctx, "t1", "u1", 6*30*24*time.Hour, "u1"); err == nil {
		t.Fatal("expected permanent exclusion conflict")
	} else {
		requireRestrictionConflict(t, err)
	}
	if _, err := svc.StartCoolingOff(ctx, "t1", "u1", 24*time.Hour, "u1"); err == nil {
		t.Fatal("expected self-exclusion to block a new cooling-off")
	} else {
		requireRestrictionConflict(t, err)
	}

	active, err := svc.ActiveRestriction(ctx, "t1", "u1")
	if err != nil || active == nil || active.Kind != RestrictionSelfExclusion {
		t.Fatalf("active=%+v err=%v", active, err)
	}
	if n := restrictionRowCount(t, pool, "t1", "u1"); n != 2 {
		t.Fatalf("restriction rows = %d, want 2 (append-only history)", n)
	}
}

func TestRestrictionDurationWhitelist(t *testing.T) {
	svc, pool, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()

	cases := []struct {
		user     string
		duration time.Duration
		wantEnd  time.Time
	}{
		{"cool24h", 24 * time.Hour, limitTestNow.Add(24 * time.Hour)},
		{"cool7d", 7 * 24 * time.Hour, limitTestNow.Add(7 * 24 * time.Hour)},
		{"cool30d", 30 * 24 * time.Hour, limitTestNow.Add(30 * 24 * time.Hour)},
	}
	for _, tc := range cases {
		r, err := svc.StartCoolingOff(ctx, "t1", tc.user, tc.duration, tc.user)
		if err != nil {
			t.Fatalf("cooling %s: %v", tc.user, err)
		}
		if r.EndsAt == nil || !r.EndsAt.Equal(tc.wantEnd) {
			t.Fatalf("cooling %s ends_at = %v, want %s", tc.user, r.EndsAt, tc.wantEnd)
		}
	}

	for _, duration := range []time.Duration{0, time.Hour, 25 * time.Hour, 6 * 30 * 24 * time.Hour} {
		if _, err := svc.StartCoolingOff(ctx, "t1", "badcool", duration, "badcool"); !errors.Is(err, ErrInvalidRestriction) {
			t.Fatalf("cooling %s: err=%v, want ErrInvalidRestriction", duration, err)
		}
	}

	// Calendar arithmetic: 6 months and 1 year are added with AddDate.
	sixMonths, err := svc.StartSelfExclusion(ctx, "t1", "excl6m", 6*30*24*time.Hour, "excl6m")
	if err != nil {
		t.Fatalf("6 month exclusion: %v", err)
	}
	if sixMonths.EndsAt == nil || !sixMonths.EndsAt.Equal(limitTestNow.AddDate(0, 6, 0)) {
		t.Fatalf("6 month ends_at = %v, want %s", sixMonths.EndsAt, limitTestNow.AddDate(0, 6, 0))
	}
	oneYear, err := svc.StartSelfExclusion(ctx, "t1", "excl1y", 365*24*time.Hour, "excl1y")
	if err != nil {
		t.Fatalf("1 year exclusion: %v", err)
	}
	if oneYear.EndsAt == nil || !oneYear.EndsAt.Equal(limitTestNow.AddDate(1, 0, 0)) {
		t.Fatalf("1 year ends_at = %v, want %s", oneYear.EndsAt, limitTestNow.AddDate(1, 0, 0))
	}

	for _, duration := range []time.Duration{24 * time.Hour, 7 * 24 * time.Hour, 7 * 30 * 24 * time.Hour, 90 * 24 * time.Hour} {
		if _, err := svc.StartSelfExclusion(ctx, "t1", "badexcl", duration, "badexcl"); !errors.Is(err, ErrInvalidRestriction) {
			t.Fatalf("exclusion %s: err=%v, want ErrInvalidRestriction", duration, err)
		}
	}
	if n := restrictionRowCount(t, pool, "t1", "badexcl"); n != 0 {
		t.Fatalf("rejected durations wrote %d rows, want 0", n)
	}
}

func TestStartRestrictionUsesServiceClock(t *testing.T) {
	svc, pool, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()

	r, err := svc.StartCoolingOff(ctx, "t1", "u1", 24*time.Hour, "u1")
	if err != nil {
		t.Fatalf("start cooling: %v", err)
	}
	if !r.StartsAt.Equal(limitTestNow) {
		t.Fatalf("starts_at = %s, want service clock %s", r.StartsAt, limitTestNow)
	}
	stored := loadRestriction(t, pool, r.ID)
	if !stored.startsAt.Equal(limitTestNow) {
		t.Fatalf("stored starts_at = %s, want %s (no DB now())", stored.startsAt, limitTestNow)
	}

	clock.now = limitTestNow.Add(48 * time.Hour)
	if active, err := svc.ActiveRestriction(ctx, "t1", "u1"); err != nil || active != nil {
		t.Fatalf("expired restriction active=%+v err=%v", active, err)
	}
	if err := svc.checkRestriction(ctx, "t1", "u1"); err != nil {
		t.Fatalf("expired restriction blocks play: %v", err)
	}
}

func TestAdminForceCoolingRequiresReason(t *testing.T) {
	svc, pool, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()

	for _, reason := range []string{"", "   "} {
		if _, err := svc.AdminForceCoolingOff(ctx, "t1", "u1", 24*time.Hour, reason, "admin-1", adminTestIP); !errors.Is(err, ErrInvalidRestriction) {
			t.Fatalf("reason %q: err=%v, want ErrInvalidRestriction", reason, err)
		}
	}
	if n := restrictionRowCount(t, pool, "t1", "u1"); n != 0 {
		t.Fatalf("rows after rejected force = %d, want 0", n)
	}

	r, err := svc.AdminForceCoolingOff(ctx, "t1", "u1", 7*24*time.Hour, "chargeback risk", "admin-1", adminTestIP)
	if err != nil {
		t.Fatalf("admin force: %v", err)
	}
	stored := loadRestriction(t, pool, r.ID)
	if stored.source != restrictionSourceAdmin || stored.reason != "chargeback risk" || stored.createdBy != "admin-1" {
		t.Fatalf("stored = %+v, want admin source and reason", stored)
	}
	if stored.endsAt == nil || !stored.endsAt.Equal(limitTestNow.Add(7*24*time.Hour)) {
		t.Fatalf("ends_at = %v, want %s", stored.endsAt, limitTestNow.Add(7*24*time.Hour))
	}

	detail, actor, role, ip := lastRestrictionAudit(t, pool, "t1", "u1")
	if actor != "admin-1" || role != "admin" || ip != adminTestIP {
		t.Fatalf("audit actor/role/ip = %s/%s/%s", actor, role, ip)
	}
	if detail["source"] != float64(restrictionSourceAdmin) || detail["reason"] != "chargeback risk" {
		t.Fatalf("audit detail = %+v", detail)
	}
}

func TestAdminForceCoolingCannotShorten(t *testing.T) {
	svc, _, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()

	if _, err := svc.StartCoolingOff(ctx, "t1", "u1", 7*24*time.Hour, "u1"); err != nil {
		t.Fatalf("player cooling: %v", err)
	}
	if _, err := svc.AdminForceCoolingOff(ctx, "t1", "u1", 24*time.Hour, "shorter", "admin-1", adminTestIP); err == nil {
		t.Fatal("expected admin force to refuse shortening an active restriction")
	} else {
		requireRestrictionConflict(t, err)
	}
	if _, err := svc.AdminForceCoolingOff(ctx, "t1", "u1", 7*24*time.Hour, "same length", "admin-1", adminTestIP); err == nil {
		t.Fatal("expected admin force to refuse a no-op extension")
	} else {
		requireRestrictionConflict(t, err)
	}

	if _, err := svc.AdminForceCoolingOff(ctx, "t1", "u1", 30*24*time.Hour, "longer", "admin-1", adminTestIP); err != nil {
		t.Fatalf("admin force extension: %v", err)
	}
	active, err := svc.ActiveRestriction(ctx, "t1", "u1")
	if err != nil || active == nil || active.EndsAt == nil {
		t.Fatalf("active=%+v err=%v", active, err)
	}
	if !active.EndsAt.Equal(limitTestNow.Add(30 * 24 * time.Hour)) {
		t.Fatalf("active ends_at = %s, want %s", active.EndsAt, limitTestNow.Add(30*24*time.Hour))
	}
}

func TestAdminForceCoolingBlockedBySelfExclusion(t *testing.T) {
	svc, _, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()

	if _, err := svc.StartSelfExclusion(ctx, "t1", "u1", 365*24*time.Hour, "u1"); err != nil {
		t.Fatalf("self exclusion: %v", err)
	}
	if _, err := svc.AdminForceCoolingOff(ctx, "t1", "u1", 30*24*time.Hour, "overlap", "admin-1", adminTestIP); err == nil {
		t.Fatal("expected admin force to be rejected by self-exclusion")
	} else {
		requireRestrictionConflict(t, err)
	}
	if _, err := svc.StartCoolingOff(ctx, "t1", "u1", 24*time.Hour, "u1"); err == nil {
		t.Fatal("expected cooling start to be rejected by self-exclusion")
	} else {
		requireRestrictionConflict(t, err)
	}
}

func TestRestrictionTenantIsolation(t *testing.T) {
	svc, _, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()

	if _, err := svc.StartCoolingOff(ctx, "t1", "u1", 24*time.Hour, "u1"); err != nil {
		t.Fatalf("start cooling: %v", err)
	}
	for _, ids := range [][2]string{{"t2", "u1"}, {"t1", "u2"}, {"t2", "u2"}} {
		active, err := svc.ActiveRestriction(ctx, ids[0], ids[1])
		if err != nil || active != nil {
			t.Fatalf("tenant %s user %s active=%+v err=%v", ids[0], ids[1], active, err)
		}
		if err := svc.checkRestriction(ctx, ids[0], ids[1]); err != nil {
			t.Fatalf("tenant %s user %s blocked: %v", ids[0], ids[1], err)
		}
	}
	// A restriction in another tenant must not conflict with a new start.
	if _, err := svc.StartCoolingOff(ctx, "t2", "u1", 24*time.Hour, "u1"); err != nil {
		t.Fatalf("start cooling other tenant: %v", err)
	}
}

func TestActiveRestrictionBoundaries(t *testing.T) {
	svc, _, clock := newLimitService(t, limitTestNow)
	ctx := context.Background()

	if _, err := svc.StartCoolingOff(ctx, "t1", "u1", 24*time.Hour, "u1"); err != nil {
		t.Fatalf("start cooling: %v", err)
	}
	clock.now = limitTestNow.Add(24*time.Hour - time.Nanosecond)
	if active, err := svc.ActiveRestriction(ctx, "t1", "u1"); err != nil || active == nil {
		t.Fatalf("just before end active=%+v err=%v", active, err)
	}
	clock.now = limitTestNow.Add(24 * time.Hour)
	if active, err := svc.ActiveRestriction(ctx, "t1", "u1"); err != nil || active != nil {
		t.Fatalf("at end active=%+v err=%v", active, err)
	}
}

func TestCheckRestrictionViolations(t *testing.T) {
	svc, _, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()

	if err := svc.checkRestriction(ctx, "t1", "nobody"); err != nil {
		t.Fatalf("unrestricted user blocked: %v", err)
	}
	if _, err := svc.StartCoolingOff(ctx, "t1", "cool", 24*time.Hour, "cool"); err != nil {
		t.Fatalf("start cooling: %v", err)
	}
	var v *Violation
	err := svc.checkRestriction(ctx, "t1", "cool")
	if !errors.As(err, &v) || v.Code != "RG_COOLING_OFF" || v.HTTPStatus != 403 {
		t.Fatalf("cooling check = %v, want RG_COOLING_OFF/403", err)
	}

	if _, err := svc.StartSelfExclusion(ctx, "t1", "excl", 0, "excl"); err != nil {
		t.Fatalf("start exclusion: %v", err)
	}
	v = nil
	err = svc.checkRestriction(ctx, "t1", "excl")
	if !errors.As(err, &v) || v.Code != "RG_SELF_EXCLUDED" || v.HTTPStatus != 403 {
		t.Fatalf("exclusion check = %v, want RG_SELF_EXCLUDED/403", err)
	}
}

func TestRestrictionStartsSerialize(t *testing.T) {
	svc, pool, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()

	const workers = 8
	start := make(chan struct{})
	results := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			<-start
			_, err := svc.StartCoolingOff(ctx, "t1", "u1", 24*time.Hour, "u1")
			results <- err
		}()
	}
	close(start)

	succeeded := 0
	for i := 0; i < workers; i++ {
		err := <-results
		switch {
		case err == nil:
			succeeded++
		default:
			requireRestrictionConflict(t, err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("successful starts = %d, want exactly 1", succeeded)
	}
	if n := restrictionRowCount(t, pool, "t1", "u1"); n != 1 {
		t.Fatalf("restriction rows = %d, want 1", n)
	}
}

// advancingClock is a Clock whose Now() moves forward on every call. It models
// callers that sample the clock before the per-user advisory lock: the later
// caller reads a strictly later instant, so a timestamp captured pre-lock can
// miss a row committed by a caller that sampled the same clock earlier.
type advancingClock struct {
	mu   sync.Mutex
	next time.Time
	step time.Duration
}

func (c *advancingClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.next
	c.next = c.next.Add(c.step)
	return now
}

// overlappingRestrictions counts pairs of restriction rows for a tenant and
// user whose active intervals intersect.
func overlappingRestrictions(t *testing.T, pool *pgxpool.Pool, tenantID, userID string) int {
	t.Helper()
	var n int
	err := pool.QueryRow(context.Background(), `SELECT count(*)
		FROM rg_restrictions a
		JOIN rg_restrictions b ON a.id < b.id
		  AND a.starts_at < COALESCE(b.ends_at, 'infinity'::timestamptz)
		  AND b.starts_at < COALESCE(a.ends_at, 'infinity'::timestamptz)
		WHERE a.tenant_id=$1 AND a.user_id=$2`, tenantID, userID).Scan(&n)
	if err != nil {
		t.Fatalf("count overlapping restrictions: %v", err)
	}
	return n
}

// TestRestrictionStartsSerializeWithAdvancingClock proves the conflict check,
// starts_at, ends_at and audit created_at are read from the clock taken inside
// the per-user lock. A clock sampled before the lock (as the pre-fix code did)
// lets the two racing callers both see "no active restriction" and inserts two
// overlapping rows.
func TestRestrictionStartsSerializeWithAdvancingClock(t *testing.T) {
	pool, gamePool, depositPool := newTestEnv(t)
	// Each Now() is one second later than the previous one, so the two racers
	// always hold different timestamps.
	clock := &advancingClock{next: limitTestNow, step: time.Second}
	svc, err := NewService(pool, gamePool, depositPool, Config{LimitIncreaseDelay: 24 * time.Hour}, WithClock(clock))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	ctx := context.Background()

	cases := []struct {
		name   string
		starts [2]func(context.Context, string) (Restriction, error)
	}{
		{"two cooling starts", [2]func(context.Context, string) (Restriction, error){
			func(ctx context.Context, user string) (Restriction, error) {
				return svc.StartCoolingOff(ctx, "t1", user, 24*time.Hour, user)
			},
			func(ctx context.Context, user string) (Restriction, error) {
				return svc.StartCoolingOff(ctx, "t1", user, 24*time.Hour, user)
			},
		}},
		{"two permanent exclusions", [2]func(context.Context, string) (Restriction, error){
			func(ctx context.Context, user string) (Restriction, error) {
				return svc.StartSelfExclusion(ctx, "t1", user, 0, user)
			},
			func(ctx context.Context, user string) (Restriction, error) {
				return svc.StartSelfExclusion(ctx, "t1", user, 0, user)
			},
		}},
	}

	const rounds = 20
	for ci, tc := range cases {
		for i := 0; i < rounds; i++ {
			userID := fmt.Sprintf("adv-%d-%d", ci, i)
			start := make(chan struct{})
			results := make(chan error, 2)
			for j := 0; j < 2; j++ {
				go func(startFn func(context.Context, string) (Restriction, error)) {
					<-start
					_, err := startFn(ctx, userID)
					results <- err
				}(tc.starts[j])
			}
			close(start)

			succeeded, conflicts := 0, 0
			for j := 0; j < 2; j++ {
				if err := <-results; err == nil {
					succeeded++
				} else {
					requireRestrictionConflict(t, err)
					conflicts++
				}
			}
			if succeeded != 1 || conflicts != 1 {
				t.Fatalf("%s round %d: successes=%d conflicts=%d, want exactly 1/1", tc.name, i, succeeded, conflicts)
			}
			if n := restrictionRowCount(t, pool, "t1", userID); n != 1 {
				t.Fatalf("%s round %d: restriction rows = %d, want 1", tc.name, i, n)
			}
			if n := overlappingRestrictions(t, pool, "t1", userID); n != 0 {
				t.Fatalf("%s round %d: overlapping row pairs = %d, want 0", tc.name, i, n)
			}
		}
	}
}

func TestRestrictionAuditTrail(t *testing.T) {
	svc, pool, _ := newLimitService(t, limitTestNow)
	ctx := context.Background()

	r, err := svc.StartCoolingOff(ctx, "t1", "u1", 24*time.Hour, "u1")
	if err != nil {
		t.Fatalf("start cooling: %v", err)
	}
	detail, actor, role, ip := lastRestrictionAudit(t, pool, "t1", "u1")
	if actor != "u1" || role != "player" || ip != "" {
		t.Fatalf("player audit actor/role/ip = %s/%s/%s", actor, role, ip)
	}
	if detail["kind"] != float64(RestrictionCooling) || detail["source"] != float64(restrictionSourcePlayer) {
		t.Fatalf("player audit detail = %+v", detail)
	}
	end, ok := detail["ends_at"].(string)
	if !ok {
		t.Fatalf("audit ends_at = %v, want RFC3339 string", detail["ends_at"])
	}
	parsed, err := time.Parse(time.RFC3339Nano, end)
	if err != nil || !parsed.Equal(limitTestNow.Add(24*time.Hour)) {
		t.Fatalf("audit ends_at = %s err=%v, want %s", end, err, limitTestNow.Add(24*time.Hour))
	}

	if _, err := svc.StartSelfExclusion(ctx, "t1", "u2", 0, "u2"); err != nil {
		t.Fatalf("start permanent exclusion: %v", err)
	}
	detail, _, _, _ = lastRestrictionAudit(t, pool, "t1", "u2")
	if detail["ends_at"] != nil {
		t.Fatalf("permanent audit ends_at = %v, want null", detail["ends_at"])
	}

	// The audit trail keeps exactly one event per restriction and the
	// restriction row stays frozen.
	var events int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM rg_events
		WHERE tenant_id=$1 AND user_id=$2 AND action=$3`, "t1", "u1", actionRestrictionCreate).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("audit events = %d, want 1", events)
	}
	if _, err := pool.Exec(ctx, `UPDATE rg_restrictions SET reason='x' WHERE id=$1`, r.ID); err == nil {
		t.Fatal("expected append-only trigger to reject restriction update")
	}
}
