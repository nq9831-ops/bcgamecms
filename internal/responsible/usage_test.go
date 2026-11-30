package responsible

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// activityConfig is the heartbeat configuration shared by the usage tests: a
// 5 minute idle window, a 2 minute maximum counted gap and a 3 minute online
// reminder threshold.
func activityConfig() Config {
	return Config{
		LimitIncreaseDelay:  24 * time.Hour,
		SessionActiveWindow: 5 * time.Minute,
		HeartbeatMaxGap:     2 * time.Minute,
		OnlineReminder:      3 * time.Minute,
	}
}

// sessionSeconds reads rg_usage_sessions.online_seconds for one session.
func sessionSeconds(t *testing.T, env *testEnv, tenantID, userID, sessionID string) int64 {
	t.Helper()
	var seconds int64
	if err := env.pool.QueryRow(context.Background(), `SELECT online_seconds FROM rg_usage_sessions
		WHERE tenant_id=$1 AND user_id=$2 AND client_session_id=$3`,
		tenantID, userID, sessionID).Scan(&seconds); err != nil {
		t.Fatalf("read session seconds: %v", err)
	}
	return seconds
}

// dailySeconds reads rg_usage_daily.online_seconds for one UTC date.
func dailySeconds(t *testing.T, env *testEnv, tenantID, userID string, day time.Time) int64 {
	t.Helper()
	var seconds int64
	if err := env.pool.QueryRow(context.Background(), `SELECT online_seconds FROM rg_usage_daily
		WHERE tenant_id=$1 AND user_id=$2 AND usage_date=$3::date`,
		tenantID, userID, day.Format("2006-01-02")).Scan(&seconds); err != nil {
		t.Fatalf("read daily seconds: %v", err)
	}
	return seconds
}

// reminderRowCount counts rg_reminders rows of one kind for a user.
func reminderRowCount(t *testing.T, env *testEnv, tenantID, userID, kind string) int {
	t.Helper()
	var n int
	if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM rg_reminders
		WHERE tenant_id=$1 AND user_id=$2 AND kind=$3`, tenantID, userID, kind).Scan(&n); err != nil {
		t.Fatalf("count reminders: %v", err)
	}
	return n
}

func TestRecordActivityAccumulatesAndReminds(t *testing.T) {
	svc, env, clock := newEnforcedService(t, enforcementNow, activityConfig())
	ctx := context.Background()

	// First heartbeat is recorded with zero seconds.
	reminders, err := svc.RecordActivity(ctx, "t1", "u1", "s1")
	if err != nil || len(reminders) != 0 {
		t.Fatalf("first heartbeat reminders=%+v err=%v", reminders, err)
	}
	if got := sessionSeconds(t, env, "t1", "u1", "s1"); got != 0 {
		t.Fatalf("first heartbeat seconds = %d, want 0", got)
	}

	// Each heartbeat adds the elapsed gap.
	clock.now = clock.now.Add(60 * time.Second)
	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s1"); err != nil {
		t.Fatalf("second heartbeat: %v", err)
	}
	if got := sessionSeconds(t, env, "t1", "u1", "s1"); got != 60 {
		t.Fatalf("session seconds = %d, want 60", got)
	}
	if got := dailySeconds(t, env, "t1", "u1", enforcementNow); got != 60 {
		t.Fatalf("daily seconds = %d, want 60", got)
	}

	clock.now = clock.now.Add(60 * time.Second)
	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s1"); err != nil {
		t.Fatalf("third heartbeat: %v", err)
	}
	if got := sessionSeconds(t, env, "t1", "u1", "s1"); got != 120 {
		t.Fatalf("session seconds = %d, want 120", got)
	}

	// Crossing the 3 minute threshold writes exactly one online reminder.
	clock.now = clock.now.Add(60 * time.Second)
	reminders, err = svc.RecordActivity(ctx, "t1", "u1", "s1")
	if err != nil || len(reminders) != 1 || reminders[0].Kind != "online_time" {
		t.Fatalf("reminders=%+v err=%v", reminders, err)
	}
	if got := sessionSeconds(t, env, "t1", "u1", "s1"); got != 180 {
		t.Fatalf("session seconds = %d, want 180", got)
	}
	if got := dailySeconds(t, env, "t1", "u1", enforcementNow); got != 180 {
		t.Fatalf("daily seconds = %d, want 180", got)
	}
	if n := reminderRowCount(t, env, "t1", "u1", "online_time"); n != 1 {
		t.Fatalf("online reminders = %d, want 1", n)
	}

	// A later heartbeat re-returns the unacknowledged reminder without writing
	// a second row for the same session.
	clock.now = clock.now.Add(60 * time.Second)
	again, err := svc.RecordActivity(ctx, "t1", "u1", "s1")
	if err != nil || len(again) != 1 || again[0].ID != reminders[0].ID {
		t.Fatalf("again=%+v err=%v, want the unacknowledged reminder", again, err)
	}
	if n := reminderRowCount(t, env, "t1", "u1", "online_time"); n != 1 {
		t.Fatalf("online reminders after dedupe = %d, want 1", n)
	}

	// A second session gets its own reminder once it also reaches the threshold.
	clock.now = clock.now.Add(10 * time.Minute)
	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s2"); err != nil {
		t.Fatalf("new session: %v", err)
	}
	clock.now = clock.now.Add(2 * time.Minute)
	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s2"); err != nil {
		t.Fatalf("new session second beat: %v", err)
	}
	clock.now = clock.now.Add(time.Minute)
	second, err := svc.RecordActivity(ctx, "t1", "u1", "s2")
	if err != nil || len(second) != 2 {
		t.Fatalf("second session reminders=%+v err=%v, want 2 unacknowledged", second, err)
	}
	if n := reminderRowCount(t, env, "t1", "u1", "online_time"); n != 2 {
		t.Fatalf("online reminders = %d, want 2", n)
	}
}

func TestRecordActivityResetsAfterIdleWindow(t *testing.T) {
	svc, env, clock := newEnforcedService(t, enforcementNow, activityConfig())
	ctx := context.Background()

	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s1"); err != nil {
		t.Fatalf("first heartbeat: %v", err)
	}
	clock.now = clock.now.Add(60 * time.Second)
	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s1"); err != nil {
		t.Fatalf("second heartbeat: %v", err)
	}

	// A gap beyond the active window restarts the session count but keeps the
	// day total.
	clock.now = clock.now.Add(10 * time.Minute)
	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s1"); err != nil {
		t.Fatalf("heartbeat after idle: %v", err)
	}
	if got := sessionSeconds(t, env, "t1", "u1", "s1"); got != 0 {
		t.Fatalf("session seconds after idle = %d, want 0", got)
	}
	if got := dailySeconds(t, env, "t1", "u1", enforcementNow); got != 60 {
		t.Fatalf("daily seconds after idle = %d, want 60", got)
	}

	// Counting resumes from the reset heartbeat.
	clock.now = clock.now.Add(60 * time.Second)
	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s1"); err != nil {
		t.Fatalf("heartbeat after reset: %v", err)
	}
	if got := sessionSeconds(t, env, "t1", "u1", "s1"); got != 60 {
		t.Fatalf("session seconds after reset = %d, want 60", got)
	}
	if got := dailySeconds(t, env, "t1", "u1", enforcementNow); got != 120 {
		t.Fatalf("daily seconds after reset = %d, want 120", got)
	}
}

func TestRecordActivitySkipsLongHeartbeatGap(t *testing.T) {
	svc, env, clock := newEnforcedService(t, enforcementNow, activityConfig())
	ctx := context.Background()

	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s1"); err != nil {
		t.Fatalf("first heartbeat: %v", err)
	}
	clock.now = clock.now.Add(60 * time.Second)
	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s1"); err != nil {
		t.Fatalf("second heartbeat: %v", err)
	}

	// 3 minutes is inside the active window but beyond the 2 minute maximum
	// counted gap: nothing is added, and counting resumes on the next beat.
	clock.now = clock.now.Add(3 * time.Minute)
	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s1"); err != nil {
		t.Fatalf("heartbeat after long gap: %v", err)
	}
	if got := sessionSeconds(t, env, "t1", "u1", "s1"); got != 60 {
		t.Fatalf("session seconds after long gap = %d, want 60", got)
	}
	clock.now = clock.now.Add(60 * time.Second)
	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s1"); err != nil {
		t.Fatalf("heartbeat after skipped gap: %v", err)
	}
	if got := sessionSeconds(t, env, "t1", "u1", "s1"); got != 120 {
		t.Fatalf("session seconds after skipped gap = %d, want 120", got)
	}
}

func TestRecordActivityDailyBucketsByUTCDate(t *testing.T) {
	start := time.Date(2026, 12, 16, 23, 59, 0, 0, time.UTC)
	svc, env, clock := newEnforcedService(t, start, activityConfig())
	ctx := context.Background()

	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s1"); err != nil {
		t.Fatalf("first heartbeat: %v", err)
	}
	clock.now = clock.now.Add(2 * time.Minute)
	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s1"); err != nil {
		t.Fatalf("second heartbeat: %v", err)
	}

	// The first heartbeat created the 12-16 bucket with zero seconds; the 120
	// counted seconds land on the service clock's UTC date, 12-17.
	if got := dailySeconds(t, env, "t1", "u1", time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)); got != 0 {
		t.Fatalf("seconds on 2026-12-16 = %d, want 0", got)
	}
	if got := dailySeconds(t, env, "t1", "u1", time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)); got != 120 {
		t.Fatalf("seconds on 2026-12-17 = %d, want 120", got)
	}
	if got := sessionSeconds(t, env, "t1", "u1", "s1"); got != 120 {
		t.Fatalf("session seconds = %d, want 120", got)
	}
	var rows int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM rg_usage_daily WHERE tenant_id=$1 AND user_id=$2`,
		"t1", "u1").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("usage_daily rows = %d, want 2 (one per UTC date)", rows)
	}
}

func TestRecordActivityValidatesSessionID(t *testing.T) {
	svc, _, _ := newEnforcedService(t, enforcementNow, activityConfig())
	ctx := context.Background()

	valid := []string{"abc-DEF_123", strings.Repeat("a", 64)}
	for _, id := range valid {
		if _, err := svc.RecordActivity(ctx, "t1", "u1", id); err != nil {
			t.Fatalf("valid session %q rejected: %v", short(id), err)
		}
	}
	invalid := []string{"", strings.Repeat("a", 65), "with space", "slash/1", "dot.1", "colon:1"}
	for _, id := range invalid {
		if _, err := svc.RecordActivity(ctx, "t1", "u1", id); !errors.Is(err, ErrInvalidSession) {
			t.Fatalf("session %q: err=%v, want ErrInvalidSession", short(id), err)
		}
	}
	for _, ids := range [][2]string{{"", "u1"}, {"t1", ""}} {
		if _, err := svc.RecordActivity(ctx, ids[0], ids[1], "s1"); err == nil {
			t.Fatalf("blank tenant/user %q/%q accepted", ids[0], ids[1])
		}
	}
}

// short abbreviates a session id in test failure messages.
func short(id string) string {
	if len(id) > 12 {
		return id[:12] + "..."
	}
	return id
}

func TestRecordActivitySerializesConcurrentHeartbeats(t *testing.T) {
	svc, env, _ := newEnforcedService(t, enforcementNow, activityConfig())
	ctx := context.Background()

	// The first heartbeat stores zero seconds; concurrent duplicates at the same
	// instant must not add time or create duplicate rows.
	const workers = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := svc.RecordActivity(ctx, "t1", "u1", "s1")
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent heartbeat: %v", err)
		}
	}
	if got := sessionSeconds(t, env, "t1", "u1", "s1"); got != 0 {
		t.Fatalf("session seconds = %d, want 0", got)
	}
	var sessions, days int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM rg_usage_sessions WHERE tenant_id=$1 AND user_id=$2`,
		"t1", "u1").Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM rg_usage_daily WHERE tenant_id=$1 AND user_id=$2`,
		"t1", "u1").Scan(&days); err != nil {
		t.Fatal(err)
	}
	if sessions != 1 || days != 1 {
		t.Fatalf("usage rows = %d sessions / %d daily, want 1/1", sessions, days)
	}
}

func TestRecordActivityReturnsUnackedInOrder(t *testing.T) {
	svc, env, clock := newEnforcedService(t, enforcementNow, activityConfig())
	ctx := context.Background()

	// Seed two reminders out of insertion order to prove the ordering clause.
	rows := []struct {
		id      string
		created time.Time
	}{
		{"rem-b", enforcementNow.Add(time.Minute)},
		{"rem-a", enforcementNow},
	}
	for _, r := range rows {
		if _, err := env.pool.Exec(ctx, `INSERT INTO rg_reminders
			(id, tenant_id, user_id, kind, period_key, created_at)
			VALUES ($1, 't1', 'u1', 'online_time', $2, $3)`, r.id, "online:"+r.id, r.created); err != nil {
			t.Fatal(err)
		}
	}
	// Another user's reminder must not leak.
	if _, err := env.pool.Exec(ctx, `INSERT INTO rg_reminders
		(id, tenant_id, user_id, kind, period_key, created_at)
		VALUES ('rem-other', 't1', 'u2', 'online_time', 'online:x', $1)`, enforcementNow); err != nil {
		t.Fatal(err)
	}

	reminders, err := svc.RecordActivity(ctx, "t1", "u1", "s1")
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if len(reminders) != 2 || reminders[0].ID != "rem-a" || reminders[1].ID != "rem-b" {
		t.Fatalf("reminders = %+v, want rem-a then rem-b", reminders)
	}

	// Acknowledging removes a reminder from the unacknowledged list.
	if err := svc.AckReminder(ctx, "t1", "u1", "rem-a"); err != nil {
		t.Fatalf("ack: %v", err)
	}
	clock.now = clock.now.Add(30 * time.Second)
	reminders, err = svc.RecordActivity(ctx, "t1", "u1", "s1")
	if err != nil || len(reminders) != 1 || reminders[0].ID != "rem-b" {
		t.Fatalf("after ack reminders=%+v err=%v", reminders, err)
	}
}

func TestAckReminderValidatesOwnership(t *testing.T) {
	svc, env, _ := newEnforcedService(t, enforcementNow, activityConfig())
	ctx := context.Background()

	if _, err := env.pool.Exec(ctx, `INSERT INTO rg_reminders
		(id, tenant_id, user_id, kind, period_key, created_at)
		VALUES ('rem-1', 't1', 'u1', 'online_time', 'online:s1', $1)`, enforcementNow); err != nil {
		t.Fatal(err)
	}
	if err := svc.AckReminder(ctx, "t2", "u1", "rem-1"); !errors.Is(err, ErrReminderNotFound) {
		t.Fatalf("cross-tenant ack err = %v, want ErrReminderNotFound", err)
	}
	if err := svc.AckReminder(ctx, "t1", "u1", "missing"); !errors.Is(err, ErrReminderNotFound) {
		t.Fatalf("missing ack err = %v, want ErrReminderNotFound", err)
	}
	if err := svc.AckReminder(ctx, "t1", "u1", "rem-1"); err != nil {
		t.Fatalf("first ack: %v", err)
	}
	// Ack is idempotent and records the service clock.
	var ackAt time.Time
	if err := env.pool.QueryRow(ctx, `SELECT ack_at FROM rg_reminders WHERE id='rem-1'`).Scan(&ackAt); err != nil {
		t.Fatal(err)
	}
	if !ackAt.Equal(enforcementNow) {
		t.Fatalf("ack_at = %s, want %s", ackAt, enforcementNow)
	}
	if err := svc.AckReminder(ctx, "t1", "u1", "rem-1"); err != nil {
		t.Fatalf("repeated ack: %v", err)
	}
}

func TestRecordActivityTenantIsolation(t *testing.T) {
	svc, env, _ := newEnforcedService(t, enforcementNow, activityConfig())
	ctx := context.Background()

	if _, err := svc.RecordActivity(ctx, "t1", "u1", "s1"); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if _, err := svc.RecordActivity(ctx, "t2", "u1", "s1"); err != nil {
		t.Fatalf("other tenant heartbeat: %v", err)
	}
	var rows int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM rg_usage_sessions WHERE user_id='u1'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("usage session rows = %d, want 2 (one per tenant)", rows)
	}
	if got := sessionSeconds(t, env, "t2", "u1", "s1"); got != 0 {
		t.Fatalf("other tenant seconds = %d, want 0", got)
	}
}
