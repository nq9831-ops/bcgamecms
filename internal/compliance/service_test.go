package compliance

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"bcgame/internal/risk"

	"github.com/jackc/pgx/v5/pgxpool"
)

// testNow is the frozen wall-clock instant every test evaluates against.
var testNow = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

func validRequest() Request {
	return Request{TenantID: "t1", UserID: "u1", Currency: "CNY", AmountMinor: 1000, IP: "10.0.0.1", DeviceID: "dev-1"}
}

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

type fakeKYC struct {
	level int16
	err   error
	calls int
}

func (f *fakeKYC) GetKYCStatus(context.Context, string) (int16, error) {
	f.calls++
	return f.level, f.err
}

type fakeTwoFA struct {
	enabled bool
	err     error
	calls   int
}

func (f *fakeTwoFA) Get2FAStatus(context.Context, string, string) (bool, error) {
	f.calls++
	return f.enabled, f.err
}

type fakeWagering struct {
	outstanding int64
	err         error
	calls       int
}

func (f *fakeWagering) OutstandingWagering(context.Context, string, string, string) (int64, error) {
	f.calls++
	return f.outstanding, f.err
}

type fakeRisk struct {
	action  risk.Action
	err     error
	calls   int
	lastReq risk.Request
}

func (f *fakeRisk) Evaluate(_ context.Context, req risk.Request) (risk.Decision, error) {
	f.calls++
	f.lastReq = req
	return risk.Decision{Action: f.action}, f.err
}

type fakes struct {
	kyc      *fakeKYC
	twofa    *fakeTwoFA
	wagering *fakeWagering
	risk     *fakeRisk
}

// newFakes returns passing fakes so a test only has to break the rule it targets.
func newFakes() (*fakes, Sources) {
	f := &fakes{
		kyc:      &fakeKYC{level: 3},
		twofa:    &fakeTwoFA{enabled: true},
		wagering: &fakeWagering{},
		risk:     &fakeRisk{action: risk.Allow},
	}
	return f, Sources{KYC: f.kyc, TwoFA: f.twofa, Wagering: f.wagering, Risk: f.risk}
}

func newTestService(cfg Config, sources Sources) *Service {
	return NewService(nil, cfg, sources, WithClock(&fakeClock{now: testNow}))
}

func requireViolation(t *testing.T, err error, code string, status int) {
	t.Helper()
	if err == nil {
		t.Fatalf("Check() = nil, want violation %s", code)
	}
	var v *Violation
	if !errors.As(err, &v) {
		t.Fatalf("Check() = %v, want recoverable *Violation %s", err, code)
	}
	if v.Code != code || v.HTTPStatus != status {
		t.Fatalf("Check() violation = %+v, want code=%s status=%d", v, code, status)
	}
}

func requireNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("Check() = %v, want nil", err)
	}
}

func TestCheckRejectsInvalidRequest(t *testing.T) {
	tests := []struct {
		name string
		req  Request
	}{
		{"missing tenant", Request{UserID: "u1", Currency: "CNY", AmountMinor: 100}},
		{"blank tenant", Request{TenantID: "   ", UserID: "u1", Currency: "CNY", AmountMinor: 100}},
		{"missing user", Request{TenantID: "t1", Currency: "CNY", AmountMinor: 100}},
		{"missing currency", Request{TenantID: "t1", UserID: "u1", AmountMinor: 100}},
		{"zero amount", Request{TenantID: "t1", UserID: "u1", Currency: "CNY"}},
		{"negative amount", Request{TenantID: "t1", UserID: "u1", Currency: "CNY", AmountMinor: -1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, sources := newFakes()
			err := newTestService(Config{MinKYCLevel: 2}, sources).Check(context.Background(), tc.req)
			if err == nil {
				t.Fatal("Check() = nil for invalid request")
			}
			var v *Violation
			if errors.As(err, &v) {
				t.Fatalf("invalid request must not become a Violation: %v", err)
			}
			if f.kyc.calls != 0 {
				t.Fatalf("KYC consulted %d times for an invalid request", f.kyc.calls)
			}
		})
	}
}

func TestCheckSkipsEverythingWhenUnconfigured(t *testing.T) {
	if err := NewService(nil, Config{}, Sources{}).Check(context.Background(), validRequest()); err != nil {
		t.Fatalf("Check() with empty config = %v, want nil", err)
	}
}

func TestCheckPassesAllFakeRules(t *testing.T) {
	f, sources := newFakes()
	cfg := Config{MinKYCLevel: 2, Require2FA: true, MaxPerTxMinor: 1000}
	req := validRequest()

	if err := newTestService(cfg, sources).Check(context.Background(), req); err != nil {
		t.Fatalf("Check() = %v, want nil", err)
	}
	if f.kyc.calls != 1 || f.twofa.calls != 1 || f.wagering.calls != 1 || f.risk.calls != 1 {
		t.Fatalf("source calls kyc=%d twofa=%d wagering=%d risk=%d, want 1 each",
			f.kyc.calls, f.twofa.calls, f.wagering.calls, f.risk.calls)
	}
	want := risk.Request{
		TenantID: "t1", UserID: "u1", IP: "10.0.0.1", DeviceID: "dev-1",
		Scene: "withdraw", AmountMinor: 1000, Currency: "CNY",
	}
	if f.risk.lastReq != want {
		t.Fatalf("risk request = %+v, want %+v", f.risk.lastReq, want)
	}
}

func TestCheckKYC(t *testing.T) {
	tests := []struct {
		name       string
		cfg        Config
		level      int16
		omitSource bool
		wantCode   string
		wantStatus int
		wantCalls  int
	}{
		{"below minimum", Config{MinKYCLevel: 2}, 1, false, CodeKYCRequired, http.StatusUnprocessableEntity, 1},
		{"unverified user", Config{MinKYCLevel: 1}, 0, false, CodeKYCRequired, http.StatusUnprocessableEntity, 1},
		{"exactly at minimum", Config{MinKYCLevel: 2}, 2, false, "", 0, 1},
		{"above minimum", Config{MinKYCLevel: 2}, 3, false, "", 0, 1},
		{"disabled when threshold zero", Config{}, 0, false, "", 0, 0},
		{"nil source skips", Config{MinKYCLevel: 2}, 0, true, "", 0, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, sources := newFakes()
			f.kyc.level = tc.level
			if tc.omitSource {
				sources.KYC = nil
			}
			err := newTestService(tc.cfg, sources).Check(context.Background(), validRequest())
			if tc.wantCode == "" {
				requireNoError(t, err)
			} else {
				requireViolation(t, err, tc.wantCode, tc.wantStatus)
				if f.twofa.calls != 0 || f.wagering.calls != 0 || f.risk.calls != 0 {
					t.Fatalf("later rules ran after KYC rejection: twofa=%d wagering=%d risk=%d",
						f.twofa.calls, f.wagering.calls, f.risk.calls)
				}
			}
			if f.kyc.calls != tc.wantCalls {
				t.Fatalf("KYC calls = %d, want %d", f.kyc.calls, tc.wantCalls)
			}
		})
	}
}

func TestCheckTwoFA(t *testing.T) {
	tests := []struct {
		name       string
		cfg        Config
		enabled    bool
		omitSource bool
		wantCode   string
		wantStatus int
		wantCalls  int
	}{
		{"enabled user passes", Config{Require2FA: true}, true, false, "", 0, 1},
		{"disabled user blocked", Config{Require2FA: true}, false, false, CodeTOTPRequired, http.StatusUnprocessableEntity, 1},
		{"rule off skips disabled user", Config{}, false, false, "", 0, 0},
		{"nil source skips", Config{Require2FA: true}, false, true, "", 0, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, sources := newFakes()
			f.twofa.enabled = tc.enabled
			if tc.omitSource {
				sources.TwoFA = nil
			}
			err := newTestService(tc.cfg, sources).Check(context.Background(), validRequest())
			if tc.wantCode == "" {
				requireNoError(t, err)
			} else {
				requireViolation(t, err, tc.wantCode, tc.wantStatus)
				if f.wagering.calls != 0 || f.risk.calls != 0 {
					t.Fatalf("later rules ran after 2FA rejection: wagering=%d risk=%d",
						f.wagering.calls, f.risk.calls)
				}
			}
			if f.twofa.calls != tc.wantCalls {
				t.Fatalf("2FA calls = %d, want %d", f.twofa.calls, tc.wantCalls)
			}
		})
	}
}

func TestCheckWagering(t *testing.T) {
	tests := []struct {
		name        string
		outstanding int64
		omitSource  bool
		wantCode    string
	}{
		{"fulfilled passes", 0, false, ""},
		{"over-wagered passes", -500, false, ""},
		{"outstanding blocks", 1, false, CodeWageringUnfulfilled},
		{"nil source skips", 1000, true, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, sources := newFakes()
			f.wagering.outstanding = tc.outstanding
			if tc.omitSource {
				sources.Wagering = nil
			}
			err := newTestService(Config{}, sources).Check(context.Background(), validRequest())
			if tc.wantCode == "" {
				requireNoError(t, err)
			} else {
				requireViolation(t, err, tc.wantCode, http.StatusUnprocessableEntity)
				if f.risk.calls != 0 {
					t.Fatalf("risk ran after wagering rejection: %d calls", f.risk.calls)
				}
			}
		})
	}
}

func TestCheckMaxPerTx(t *testing.T) {
	tests := []struct {
		name     string
		cfg      Config
		amount   int64
		wantCode string
	}{
		{"under cap", Config{MaxPerTxMinor: 1_000_000}, 999_999, ""},
		{"exactly at cap", Config{MaxPerTxMinor: 1_000_000}, 1_000_000, ""},
		{"one minor over cap", Config{MaxPerTxMinor: 1_000_000}, 1_000_001, CodeLimitExceeded},
		{"disabled when cap zero", Config{}, 5_000_000, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, sources := newFakes()
			req := validRequest()
			req.AmountMinor = tc.amount
			err := newTestService(tc.cfg, sources).Check(context.Background(), req)
			if tc.wantCode == "" {
				requireNoError(t, err)
			} else {
				requireViolation(t, err, tc.wantCode, http.StatusUnprocessableEntity)
				if f.risk.calls != 0 {
					t.Fatalf("risk ran after per-transaction rejection: %d calls", f.risk.calls)
				}
			}
		})
	}
}

func TestCheckRiskStates(t *testing.T) {
	tests := []struct {
		name       string
		action     risk.Action
		omitSource bool
		wantCode   string
		wantStatus int
	}{
		{"allow passes", risk.Allow, false, "", 0},
		{"review blocks", risk.Review, false, CodeRiskReview, http.StatusForbidden},
		{"deny blocks", risk.Deny, false, CodeRiskDenied, http.StatusForbidden},
		{"nil source skips", risk.Deny, true, "", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, sources := newFakes()
			f.risk.action = tc.action
			if tc.omitSource {
				sources.Risk = nil
			}
			err := newTestService(Config{}, sources).Check(context.Background(), validRequest())
			if tc.wantCode == "" {
				requireNoError(t, err)
			} else {
				requireViolation(t, err, tc.wantCode, tc.wantStatus)
			}
		})
	}
}

func TestCheckSourceErrors(t *testing.T) {
	sentinel := errors.New("upstream unavailable")
	tests := []struct {
		name   string
		cfg    Config
		mutate func(*fakes)
	}{
		{"kyc", Config{MinKYCLevel: 2}, func(f *fakes) { f.kyc.err = sentinel }},
		{"twofa", Config{Require2FA: true}, func(f *fakes) { f.twofa.err = sentinel }},
		{"wagering", Config{}, func(f *fakes) { f.wagering.err = sentinel }},
		{"risk", Config{}, func(f *fakes) { f.risk.err = sentinel }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, sources := newFakes()
			tc.mutate(f)
			err := newTestService(tc.cfg, sources).Check(context.Background(), validRequest())
			if !errors.Is(err, sentinel) {
				t.Fatalf("Check() = %v, want wrapped %v", err, sentinel)
			}
			var v *Violation
			if errors.As(err, &v) {
				t.Fatalf("source failure must not be reported as a Violation: %v", err)
			}
		})
	}
}

// TestCheckOrderShortCircuit proves each rule stops the chain before the next
// one runs, using a nil pool so any accidental DB access would fail loudly.
func TestCheckOrderShortCircuit(t *testing.T) {
	cfg := Config{MinKYCLevel: 2, Require2FA: true, MaxPerTxMinor: 100, MaxDailyMinor: 1_000, MaxPerWindow: 2}
	tests := []struct {
		name        string
		kycLevel    int16
		twoFA       bool
		outstanding int64
		amount      int64
		riskAction  risk.Action
		wantCode    string
		wantStatus  int
		wantCalls   [4]int // kyc, twofa, wagering, risk
	}{
		{
			name: "kyc first", kycLevel: 1, twoFA: false, outstanding: 50, amount: 500, riskAction: risk.Deny,
			wantCode: CodeKYCRequired, wantStatus: http.StatusUnprocessableEntity, wantCalls: [4]int{1, 0, 0, 0},
		},
		{
			name: "2fa second", kycLevel: 2, twoFA: false, outstanding: 50, amount: 500, riskAction: risk.Deny,
			wantCode: CodeTOTPRequired, wantStatus: http.StatusUnprocessableEntity, wantCalls: [4]int{1, 1, 0, 0},
		},
		{
			name: "wagering third", kycLevel: 2, twoFA: true, outstanding: 50, amount: 500, riskAction: risk.Deny,
			wantCode: CodeWageringUnfulfilled, wantStatus: http.StatusUnprocessableEntity, wantCalls: [4]int{1, 1, 1, 0},
		},
		{
			name: "per-tx before db", kycLevel: 2, twoFA: true, outstanding: 0, amount: 101, riskAction: risk.Deny,
			wantCode: CodeLimitExceeded, wantStatus: http.StatusUnprocessableEntity, wantCalls: [4]int{1, 1, 1, 0},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, sources := newFakes()
			f.kyc.level = tc.kycLevel
			f.twofa.enabled = tc.twoFA
			f.wagering.outstanding = tc.outstanding
			f.risk.action = tc.riskAction
			req := validRequest()
			req.AmountMinor = tc.amount

			err := newTestService(cfg, sources).Check(context.Background(), req)
			requireViolation(t, err, tc.wantCode, tc.wantStatus)
			got := [4]int{f.kyc.calls, f.twofa.calls, f.wagering.calls, f.risk.calls}
			if got != tc.wantCalls {
				t.Fatalf("source calls = %v, want %v", got, tc.wantCalls)
			}
		})
	}
}

// TestCheckDBRulesDoNotRunBeforeFakeRules uses a nil pool with DB rules enabled:
// a violation reached earlier must win instead of a "no pool" failure.
func TestCheckDBRulesDoNotRunBeforeFakeRules(t *testing.T) {
	_, sources := newFakes()
	sources.KYC = &fakeKYC{level: 0}
	cfg := Config{MinKYCLevel: 2, MaxDailyMinor: 1_000, MaxPerWindow: 2}

	requireViolation(t,
		newTestService(cfg, sources).Check(context.Background(), validRequest()),
		CodeKYCRequired, http.StatusUnprocessableEntity)
}

func TestCheckWithoutPoolFailsClosedForDBRules(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
	}{
		{"daily limit", Config{MaxDailyMinor: 1_000}},
		{"frequency", Config{MaxPerWindow: 2}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, sources := newFakes()
			err := newTestService(tc.cfg, sources).Check(context.Background(), validRequest())
			if err == nil {
				t.Fatal("Check() = nil without a pool while DB rules are enabled")
			}
			var v *Violation
			if errors.As(err, &v) {
				t.Fatalf("missing pool must be a plain error, got violation %+v", v)
			}
		})
	}
}

const complianceDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=w15_compliance"

type withdrawalFixture struct {
	tenantID    string
	userID      string
	currency    string
	amountMinor int64
	status      int16
	createdAt   time.Time
}

func setupComplianceDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_COMPLIANCE_DATABASE_URL")
	if dsn == "" {
		dsn = complianceDSN
	}
	pool, err := pgxpool.New(context.Background(), complianceTestDSN(t, dsn))
	if err != nil {
		t.Fatalf("connect to compliance test database: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("ping compliance test database: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS w15_compliance CASCADE"); err != nil {
			t.Errorf("drop compliance test schema: %v", err)
		}
		pool.Close()
	})

	ctx := context.Background()
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS w15_compliance CASCADE; CREATE SCHEMA w15_compliance"); err != nil {
		t.Fatalf("reset compliance schema: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		CREATE TABLE withdrawal_orders (
			id text PRIMARY KEY,
			tenant_id text NOT NULL,
			user_id text NOT NULL,
			currency text NOT NULL,
			amount_minor bigint NOT NULL,
			status smallint NOT NULL,
			created_at timestamptz NOT NULL
		)`); err != nil {
		t.Fatalf("create withdrawal_orders: %v", err)
	}
	return pool
}

func complianceTestDSN(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse compliance test DSN: %v", err)
	}
	query := parsed.Query()
	query.Set("search_path", "w15_compliance")
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func seedWithdrawals(t *testing.T, pool *pgxpool.Pool, rows ...withdrawalFixture) {
	t.Helper()
	for i, row := range rows {
		if _, err := pool.Exec(context.Background(), `
			INSERT INTO withdrawal_orders (id, tenant_id, user_id, currency, amount_minor, status, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			fmt.Sprintf("w-%d", i+1), row.tenantID, row.userID, row.currency,
			row.amountMinor, row.status, row.createdAt); err != nil {
			t.Fatalf("seed withdrawal %d: %v", i+1, err)
		}
	}
}

func TestCheckDailyLimit(t *testing.T) {
	pool := setupComplianceDB(t)
	tests := []struct {
		name     string
		rows     []withdrawalFixture
		amount   int64
		wantCode string
	}{
		{
			name:   "below limit passes",
			rows:   []withdrawalFixture{{"t1", "u1", "CNY", 999, 1, testNow.Add(-time.Hour)}},
			amount: 1000,
		},
		{
			name:   "exact limit passes",
			rows:   []withdrawalFixture{{"t1", "u1", "CNY", 1000, 1, testNow.Add(-time.Hour)}},
			amount: 1000,
		},
		{
			name:     "one minor over limit is rejected",
			rows:     []withdrawalFixture{{"t1", "u1", "CNY", 1001, 1, testNow.Add(-time.Hour)}},
			amount:   1000,
			wantCode: CodeLimitExceeded,
		},
		{
			name:   "order before 24 hours is excluded",
			rows:   []withdrawalFixture{{"t1", "u1", "CNY", 100_000, 1, testNow.Add(-24*time.Hour - time.Nanosecond)}},
			amount: 1000,
		},
		{
			name:     "order exactly 24 hours old is included",
			rows:     []withdrawalFixture{{"t1", "u1", "CNY", 1001, 1, testNow.Add(-24 * time.Hour)}},
			amount:   1000,
			wantCode: CodeLimitExceeded,
		},
		{
			name:     "adding current amount does not overflow",
			rows:     []withdrawalFixture{{"t1", "u1", "CNY", 1, 1, testNow.Add(-time.Hour)}},
			amount:   9_223_372_036_854_775_807,
			wantCode: CodeLimitExceeded,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(context.Background(), "TRUNCATE withdrawal_orders"); err != nil {
				t.Fatalf("truncate withdrawal_orders: %v", err)
			}
			seedWithdrawals(t, pool, tc.rows...)
			_, sources := newFakes()
			svc := NewService(pool, Config{MaxDailyMinor: 2000}, sources, WithClock(&fakeClock{now: testNow}))
			req := validRequest()
			req.AmountMinor = tc.amount
			err := svc.Check(context.Background(), req)
			if tc.wantCode == "" {
				requireNoError(t, err)
				return
			}
			requireViolation(t, err, tc.wantCode, http.StatusUnprocessableEntity)
		})
	}
}

func TestCheckFrequencyWindow(t *testing.T) {
	pool := setupComplianceDB(t)
	tests := []struct {
		name     string
		window   time.Duration
		max      int
		rows     []withdrawalFixture
		wantCode string
	}{
		{
			name: "no prior withdrawals passes",
			max:  2,
		},
		{
			name: "one prior withdrawal at limit passes",
			max:  2,
			rows: []withdrawalFixture{{"t1", "u1", "CNY", 100, 1, testNow.Add(-time.Hour)}},
		},
		{
			name:     "two prior withdrawals exceed limit",
			max:      2,
			rows:     []withdrawalFixture{{"t1", "u1", "CNY", 100, 1, testNow.Add(-time.Hour)}, {"t1", "u1", "CNY", 100, 2, testNow.Add(-2 * time.Hour)}},
			wantCode: CodeTooFrequent,
		},
		{
			name: "default window excludes order older than 24 hours",
			max:  1,
			rows: []withdrawalFixture{{"t1", "u1", "CNY", 100, 1, testNow.Add(-24*time.Hour - time.Nanosecond)}},
		},
		{
			name:     "default window includes order exactly 24 hours old",
			max:      1,
			rows:     []withdrawalFixture{{"t1", "u1", "CNY", 100, 1, testNow.Add(-24 * time.Hour)}},
			wantCode: CodeTooFrequent,
		},
		{
			name:   "custom window excludes older order",
			window: time.Hour,
			max:    1,
			rows:   []withdrawalFixture{{"t1", "u1", "CNY", 100, 1, testNow.Add(-2 * time.Hour)}},
		},
		{
			name:     "custom window includes recent order",
			window:   time.Hour,
			max:      1,
			rows:     []withdrawalFixture{{"t1", "u1", "CNY", 100, 1, testNow.Add(-30 * time.Minute)}},
			wantCode: CodeTooFrequent,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(context.Background(), "TRUNCATE withdrawal_orders"); err != nil {
				t.Fatalf("truncate withdrawal_orders: %v", err)
			}
			seedWithdrawals(t, pool, tc.rows...)
			_, sources := newFakes()
			svc := NewService(pool, Config{MaxPerWindow: tc.max, Window: tc.window}, sources, WithClock(&fakeClock{now: testNow}))
			err := svc.Check(context.Background(), validRequest())
			if tc.wantCode == "" {
				requireNoError(t, err)
				return
			}
			requireViolation(t, err, tc.wantCode, http.StatusTooManyRequests)
		})
	}
}

func TestCheckDBRulesUseActiveStatuses(t *testing.T) {
	pool := setupComplianceDB(t)
	for _, status := range []int16{1, 2, 3, 4, 5, 6, 7, 8, 9} {
		t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
			for _, rule := range []string{"daily", "frequency"} {
				t.Run(rule, func(t *testing.T) {
					if _, err := pool.Exec(context.Background(), "TRUNCATE withdrawal_orders"); err != nil {
						t.Fatalf("truncate withdrawal_orders: %v", err)
					}
					seedWithdrawals(t, pool, withdrawalFixture{"t1", "u1", "CNY", 1001, status, testNow.Add(-time.Hour)})
					_, sources := newFakes()
					cfg := Config{MaxDailyMinor: 2000}
					wantCode := CodeLimitExceeded
					wantStatus := http.StatusUnprocessableEntity
					if rule == "frequency" {
						cfg = Config{MaxPerWindow: 1}
						wantCode = CodeTooFrequent
						wantStatus = http.StatusTooManyRequests
					}
					svc := NewService(pool, cfg, sources, WithClock(&fakeClock{now: testNow}))
					err := svc.Check(context.Background(), validRequest())
					if status >= 6 {
						requireNoError(t, err)
						return
					}
					requireViolation(t, err, wantCode, wantStatus)
				})
			}
		})
	}
}

func TestCheckDBRulesAreScopedToTenantUserAndCurrency(t *testing.T) {
	pool := setupComplianceDB(t)
	seedWithdrawals(t, pool,
		withdrawalFixture{"other-tenant", "u1", "CNY", 100_000, 1, testNow.Add(-time.Hour)},
		withdrawalFixture{"t1", "other-user", "CNY", 100_000, 1, testNow.Add(-time.Hour)},
		withdrawalFixture{"t1", "u1", "USD", 100_000, 1, testNow.Add(-time.Hour)},
	)
	_, sources := newFakes()
	svc := NewService(pool, Config{MaxDailyMinor: 2000, MaxPerWindow: 1}, sources, WithClock(&fakeClock{now: testNow}))
	requireNoError(t, svc.Check(context.Background(), validRequest()))
}

func TestCheckDBRulesShortCircuitBeforeRisk(t *testing.T) {
	pool := setupComplianceDB(t)
	tests := []struct {
		name       string
		cfg        Config
		rows       []withdrawalFixture
		riskAction risk.Action
		wantCode   string
		wantStatus int
		wantCalls  int
	}{
		{
			name:       "daily limit wins before frequency and risk",
			cfg:        Config{MaxDailyMinor: 1000, MaxPerWindow: 1},
			rows:       []withdrawalFixture{{"t1", "u1", "CNY", 1, 1, testNow.Add(-time.Hour)}},
			riskAction: risk.Deny,
			wantCode:   CodeLimitExceeded,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "frequency wins before risk",
			cfg:        Config{MaxPerWindow: 1},
			rows:       []withdrawalFixture{{"t1", "u1", "CNY", 100, 1, testNow.Add(-time.Hour)}},
			riskAction: risk.Deny,
			wantCode:   CodeTooFrequent,
			wantStatus: http.StatusTooManyRequests,
		},
		{
			name:       "passing DB rules reaches risk",
			cfg:        Config{MaxDailyMinor: 2000, MaxPerWindow: 1},
			riskAction: risk.Allow,
			wantCalls:  1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(context.Background(), "TRUNCATE withdrawal_orders"); err != nil {
				t.Fatalf("truncate withdrawal_orders: %v", err)
			}
			seedWithdrawals(t, pool, tc.rows...)
			f, sources := newFakes()
			f.risk.action = tc.riskAction
			svc := NewService(pool, tc.cfg, sources, WithClock(&fakeClock{now: testNow}))
			err := svc.Check(context.Background(), validRequest())
			if tc.wantCode == "" {
				requireNoError(t, err)
			} else {
				requireViolation(t, err, tc.wantCode, tc.wantStatus)
			}
			if f.risk.calls != tc.wantCalls {
				t.Fatalf("risk calls = %d, want %d", f.risk.calls, tc.wantCalls)
			}
		})
	}
}
