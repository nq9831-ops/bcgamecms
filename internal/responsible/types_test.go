package responsible

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// testClock is the shared fake clock for responsible-gambling tests. Later
// tasks reuse it, so keep the shape stable.
type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time { return c.now }

func TestConfigFromEnvDefaultsAndOverrides(t *testing.T) {
	env := map[string]string{
		"RG_REMINDER_ONLINE_HOURS": "4",
		"RG_REMINDER_LOSS":         `{"USDT":100000000}`,
		"RG_HELP_RESOURCES":        `{"default":[{"label":"Help","url":"https://example.org/help"}]}`,
	}
	cfg, err := ConfigFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OnlineReminder != 4*time.Hour {
		t.Fatalf("online = %v", cfg.OnlineReminder)
	}
	if cfg.LossReminderMinor["USDT"] != 100000000 {
		t.Fatalf("loss = %v", cfg.LossReminderMinor)
	}
	if len(cfg.HelpResources["default"]) != 1 {
		t.Fatalf("help = %v", cfg.HelpResources)
	}
	if cfg.SessionActiveWindow != 5*time.Minute || cfg.HeartbeatMaxGap != 2*time.Minute {
		t.Fatalf("windows = %v/%v", cfg.SessionActiveWindow, cfg.HeartbeatMaxGap)
	}
}

func TestConfigRejectsInsecureHelpURL(t *testing.T) {
	_, err := ConfigFromEnv(func(string) string {
		return `{"default":[{"label":"x","url":"http://example.org"}]}`
	})
	if err == nil {
		t.Fatal("expected http URL rejection")
	}
}

func TestConfigDefaults(t *testing.T) {
	cfg, err := ConfigFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatalf("empty environment: %v", err)
	}
	if cfg.LimitIncreaseDelay != 24*time.Hour {
		t.Errorf("LimitIncreaseDelay = %v, want 24h", cfg.LimitIncreaseDelay)
	}
	if cfg.SessionActiveWindow != 5*time.Minute {
		t.Errorf("SessionActiveWindow = %v, want 5m", cfg.SessionActiveWindow)
	}
	if cfg.HeartbeatMaxGap != 2*time.Minute {
		t.Errorf("HeartbeatMaxGap = %v, want 2m", cfg.HeartbeatMaxGap)
	}
	if cfg.OnlineReminder != 4*time.Hour {
		t.Errorf("OnlineReminder = %v, want 4h", cfg.OnlineReminder)
	}
	if cfg.LossReminderMinor == nil || len(cfg.LossReminderMinor) != 0 {
		t.Errorf("LossReminderMinor = %v, want empty non-nil map", cfg.LossReminderMinor)
	}
	if cfg.HelpResources == nil || len(cfg.HelpResources) != 0 {
		t.Errorf("HelpResources = %v, want empty non-nil map", cfg.HelpResources)
	}
}

func TestConfigOnlineReminderZeroDisables(t *testing.T) {
	cfg, err := ConfigFromEnv(configEnv(map[string]string{"RG_REMINDER_ONLINE_HOURS": "0"}))
	if err != nil {
		t.Fatalf("zero hours: %v", err)
	}
	if cfg.OnlineReminder != 0 {
		t.Fatalf("OnlineReminder = %v, want 0 (disabled)", cfg.OnlineReminder)
	}
}

func TestConfigRejectsBadReminderHours(t *testing.T) {
	for _, raw := range []string{"-1", "4.5", "forever", "999999999999999999"} {
		t.Run(raw, func(t *testing.T) {
			_, err := ConfigFromEnv(configEnv(map[string]string{"RG_REMINDER_ONLINE_HOURS": raw}))
			if err == nil {
				t.Fatalf("expected error for %q", raw)
			}
			if !strings.Contains(err.Error(), "RG_REMINDER_ONLINE_HOURS") {
				t.Fatalf("error %q does not name the variable", err)
			}
		})
	}
}

func TestConfigRejectsMalformedLossJSON(t *testing.T) {
	for _, raw := range []string{`{"USDT":`, `["USDT"]`, `{"USDT":"100"}`, `{"USDT":-5}`} {
		t.Run(raw, func(t *testing.T) {
			_, err := ConfigFromEnv(configEnv(map[string]string{"RG_REMINDER_LOSS": raw}))
			if err == nil {
				t.Fatalf("expected error for %q", raw)
			}
		})
	}
}

func TestConfigRejectsMalformedHelpJSON(t *testing.T) {
	for _, raw := range []string{`{"default":`, `{"default":"help"}`, `[{"label":"x"}]`} {
		t.Run(raw, func(t *testing.T) {
			_, err := ConfigFromEnv(configEnv(map[string]string{"RG_HELP_RESOURCES": raw}))
			if err == nil {
				t.Fatalf("expected error for %q", raw)
			}
		})
	}
}

func TestConfigRejectsInsecureHelpURLPrecisely(t *testing.T) {
	cases := map[string]string{
		"http":            `{"eu":[{"label":"Help","url":"http://example.org"}]}`,
		"scheme-relative": `{"eu":[{"label":"Help","url":"//example.org"}]}`,
		"javascript":      `{"eu":[{"label":"Help","url":"javascript:alert(1)"}]}`,
		"second-region":   `{"eu":[{"label":"Help","url":"https://ok.example.org"}],"us":[{"label":"Help","url":"http://example.org"}]}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ConfigFromEnv(configEnv(map[string]string{"RG_HELP_RESOURCES": raw}))
			if err == nil {
				t.Fatal("expected rejection")
			}
			if !strings.Contains(err.Error(), "RG_HELP_RESOURCES") {
				t.Fatalf("error %q does not name the variable", err)
			}
		})
	}
}

func TestConfigAcceptsEmptyAndHTTPSHelpURLs(t *testing.T) {
	raw := `{"default":[{"label":"Local help","phone":"+100"},{"label":"Web","url":"https://example.org/help"}]}`
	cfg, err := ConfigFromEnv(configEnv(map[string]string{"RG_HELP_RESOURCES": raw}))
	if err != nil {
		t.Fatalf("valid help resources: %v", err)
	}
	got := cfg.HelpResources["default"]
	if len(got) != 2 {
		t.Fatalf("help = %+v", got)
	}
	if got[0].Phone != "+100" || got[1].URL != "https://example.org/help" {
		t.Fatalf("help decoded wrong: %+v", got)
	}
}

func TestConfigWindowOverrides(t *testing.T) {
	cfg, err := ConfigFromEnv(configEnv(map[string]string{
		"RG_SESSION_ACTIVE_WINDOW": "90s",
		"RG_HEARTBEAT_MAX_GAP":     "45s",
	}))
	if err != nil {
		t.Fatalf("valid windows: %v", err)
	}
	if cfg.SessionActiveWindow != 90*time.Second {
		t.Errorf("SessionActiveWindow = %v, want 90s", cfg.SessionActiveWindow)
	}
	if cfg.HeartbeatMaxGap != 45*time.Second {
		t.Errorf("HeartbeatMaxGap = %v, want 45s", cfg.HeartbeatMaxGap)
	}
}

func TestConfigRejectsBadWindows(t *testing.T) {
	for _, tc := range []struct{ key, raw string }{
		{"RG_SESSION_ACTIVE_WINDOW", "five minutes"},
		{"RG_SESSION_ACTIVE_WINDOW", "-5m"},
		{"RG_SESSION_ACTIVE_WINDOW", "0s"},
		{"RG_HEARTBEAT_MAX_GAP", "2 minutes"},
		{"RG_HEARTBEAT_MAX_GAP", "-1s"},
	} {
		t.Run(tc.key+"="+tc.raw, func(t *testing.T) {
			_, err := ConfigFromEnv(configEnv(map[string]string{tc.key: tc.raw}))
			if err == nil {
				t.Fatalf("expected error for %s=%q", tc.key, tc.raw)
			}
			if !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("error %q does not name %s", err, tc.key)
			}
		})
	}
}

func TestViolationErrorAndMessage(t *testing.T) {
	v := &Violation{Code: "rg_limit_exceeded", HTTPStatus: 403, Detail: "deposit limit reached"}
	if got := v.Error(); got != "rg_limit_exceeded" {
		t.Errorf("Error() = %q", got)
	}
	if got := v.Message(); got != "deposit limit reached" {
		t.Errorf("Message() = %q", got)
	}

	bare := &Violation{Code: "rg_limit_exceeded", HTTPStatus: 403}
	if got := bare.Message(); got != "rg_limit_exceeded" {
		t.Errorf("Message() without detail = %q", got)
	}

	var err error = v
	var target *Violation
	if !errors.As(err, &target) || target.Code != v.Code {
		t.Errorf("Violation is not matchable with errors.As")
	}
}

func TestKindAndPeriodValues(t *testing.T) {
	kinds := []Kind{KindDeposit, KindLoss, KindWager, KindSessionDuration, KindDailyDuration}
	seen := map[Kind]bool{}
	for _, k := range kinds {
		if k == 0 {
			t.Errorf("Kind must not use zero value")
		}
		if seen[k] {
			t.Errorf("duplicate Kind value %d", k)
		}
		seen[k] = true
	}
	periods := []Period{PeriodDay, PeriodWeek, PeriodMonth, PeriodSession}
	seenPeriod := map[Period]bool{}
	for _, p := range periods {
		if p == 0 {
			t.Errorf("Period must not use zero value")
		}
		if seenPeriod[p] {
			t.Errorf("duplicate Period value %d", p)
		}
		seenPeriod[p] = true
	}
}

// configEnv returns a getenv that serves env and "" for everything else.
func configEnv(env map[string]string) func(string) string {
	return func(k string) string { return env[k] }
}
