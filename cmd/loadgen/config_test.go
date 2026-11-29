package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseConfigDefaults(t *testing.T) {
	cfg, err := parseConfig([]string{"-base-url", "http://127.0.0.1:8080/"})
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	want := Config{
		BaseURL:        "http://127.0.0.1:8080",
		Concurrency:    10,
		Duration:       30 * time.Second,
		Scenario:       "read",
		Timeout:        10 * time.Second,
		Tenant:         "t1",
		TableID:        "table-load",
		GameID:         "dice.sicbo",
		Currency:       "CNY",
		Odds:           "2.00",
		BetType:        "main.selection",
		Selection:      "big",
		AmountMinor:    100,
		PollMax:        10,
		PollInterval:   time.Second,
		UsernamePrefix: "load",
		Password:       "Str0ng!Passw0rd",
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("config = %+v, want %+v", cfg, want)
	}
}

func TestParseConfigOverrides(t *testing.T) {
	cfg, err := parseConfig([]string{
		"-base-url", "https://localhost:8443/api/",
		"-tokens-file", "tokens.txt",
		"-concurrency", "25",
		"-duration", "45s",
		"-scenario", "bet",
		"-timeout", "3s",
		"-allow-non-loopback",
		"-tenant", "tenant-a",
		"-table-id", "table-a",
		"-game-id", "dice.sicbo",
		"-currency", "USD",
		"-odds", "1.50",
		"-bet-type", "main.selection",
		"-selection", "small",
		"-wallet-id", "wallet-a",
		"-amount-minor", "250",
		"-poll-max", "7",
		"-poll-interval", "250ms",
		"-username-prefix", "bench",
		"-password", "secret",
	})
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	want := Config{
		BaseURL:          "https://localhost:8443/api",
		TokensFile:       "tokens.txt",
		Concurrency:      25,
		Duration:         45 * time.Second,
		Scenario:         "bet",
		Timeout:          3 * time.Second,
		AllowNonLoopback: true,
		Tenant:           "tenant-a",
		TableID:          "table-a",
		GameID:           "dice.sicbo",
		Currency:         "USD",
		Odds:             "1.50",
		BetType:          "main.selection",
		Selection:        "small",
		WalletID:         "wallet-a",
		AmountMinor:      250,
		PollMax:          7,
		PollInterval:     250 * time.Millisecond,
		UsernamePrefix:   "bench",
		Password:         "secret",
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("config = %+v, want %+v", cfg, want)
	}
}

func TestParseConfigRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "unknown flag", args: []string{"-base-url", "http://localhost", "-unknown"}},
		{name: "missing base URL", args: nil},
		{name: "public URL", args: []string{"-base-url", "https://example.com"}},
		{name: "zero concurrency", args: []string{"-base-url", "http://localhost", "-concurrency", "0"}},
		{name: "negative concurrency", args: []string{"-base-url", "http://localhost", "-concurrency", "-1"}},
		{name: "zero duration", args: []string{"-base-url", "http://localhost", "-duration", "0s"}},
		{name: "negative duration", args: []string{"-base-url", "http://localhost", "-duration", "-1s"}},
		{name: "invalid duration", args: []string{"-base-url", "http://localhost", "-duration", "soon"}},
		{name: "zero timeout", args: []string{"-base-url", "http://localhost", "-timeout", "0s"}},
		{name: "negative timeout", args: []string{"-base-url", "http://localhost", "-timeout", "-1s"}},
		{name: "invalid scenario", args: []string{"-base-url", "http://localhost", "-scenario", "unknown"}},
		{name: "empty scenario", args: []string{"-base-url", "http://localhost", "-scenario", ""}},
		{name: "negative poll max", args: []string{"-base-url", "http://localhost", "-poll-max", "-1"}},
		{name: "zero poll interval", args: []string{"-base-url", "http://localhost", "-poll-interval", "0s"}},
		{name: "negative poll interval", args: []string{"-base-url", "http://localhost", "-poll-interval", "-1s"}},
		{name: "zero amount", args: []string{"-base-url", "http://localhost", "-amount-minor", "0"}},
		{name: "negative amount", args: []string{"-base-url", "http://localhost", "-amount-minor", "-1"}},
		{name: "invalid amount", args: []string{"-base-url", "http://localhost", "-amount-minor", "1.5"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseConfig(tt.args); err == nil {
				t.Fatal("parseConfig succeeded, want error")
			}
		})
	}
}

func TestParseConfigRejectsPositionalArgumentFollowedByFlags(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{
			name: "unknown flag",
			args: []string{"-base-url", "http://localhost", "unexpected", "-unknown"},
		},
		{
			name: "invalid flag value",
			args: []string{"-base-url", "http://localhost", "unexpected", "-duration", "soon"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseConfig(tt.args); err == nil {
				t.Fatal("parseConfig succeeded, want error")
			}
		})
	}
}

func TestParseConfigAcceptsScenariosAndDisabledPolling(t *testing.T) {
	for _, scenario := range []string{"login", "read", "bet"} {
		t.Run(scenario, func(t *testing.T) {
			cfg, err := parseConfig([]string{"-base-url", "http://localhost", "-scenario", scenario, "-poll-max", "0"})
			if err != nil {
				t.Fatalf("parseConfig: %v", err)
			}
			if cfg.Scenario != scenario || cfg.PollMax != 0 {
				t.Fatalf("scenario = %q, poll max = %d", cfg.Scenario, cfg.PollMax)
			}
		})
	}
}

func TestValidateBaseURL(t *testing.T) {
	tests := []struct {
		name             string
		raw              string
		allowNonLoopback bool
		want             string
		wantErr          bool
	}{
		{name: "localhost", raw: "http://localhost:8080/", want: "http://localhost:8080"},
		{name: "IPv4 loopback", raw: "http://127.0.0.1:8080/api/", want: "http://127.0.0.1:8080/api"},
		{name: "IPv6 loopback", raw: "http://[::1]:8080/", want: "http://[::1]:8080"},
		{name: "HTTPS localhost", raw: "https://localhost/", want: "https://localhost"},
		{name: "uppercase localhost", raw: "http://LOCALHOST/", want: "http://LOCALHOST"},
		{name: "only one trailing slash trimmed", raw: "http://localhost//", want: "http://localhost/"},
		{name: "public rejected", raw: "https://example.com", wantErr: true},
		{name: "public override", raw: "https://example.com/api/", allowNonLoopback: true, want: "https://example.com/api"},
		{name: "other loopback address rejected", raw: "http://127.0.0.2", wantErr: true},
		{name: "relative URL", raw: "/api", wantErr: true},
		{name: "empty URL", raw: "", wantErr: true},
		{name: "missing host", raw: "http:///api", wantErr: true},
		{name: "opaque URL", raw: "http:localhost", wantErr: true},
		{name: "unsupported scheme", raw: "ftp://localhost", wantErr: true},
		{name: "userinfo", raw: "http://user:pass@localhost", wantErr: true},
		{name: "empty userinfo", raw: "http://@localhost", wantErr: true},
		{name: "query", raw: "http://localhost/?token=secret", wantErr: true},
		{name: "empty query", raw: "http://localhost/?", wantErr: true},
		{name: "fragment", raw: "http://localhost/#fragment", wantErr: true},
		{name: "empty fragment", raw: "http://localhost/#", wantErr: true},
		{name: "malformed escape", raw: "http://localhost/%zz", wantErr: true},
		{name: "invalid port", raw: "http://localhost:bad", wantErr: true},
		{name: "missing hostname with port", raw: "http://:8080", wantErr: true},
		{name: "malformed IPv6", raw: "http://[::1", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := validateBaseURL(tt.raw, tt.allowNonLoopback)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateBaseURL(%q) error = %v, want error %v", tt.raw, err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Fatalf("validateBaseURL(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestValidateBaseURLSanitizesParseErrors(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{
			name: "invalid escape with userinfo and query",
			raw:  "http://loadgen-user:loadgen-password@localhost/%zz?token=loadgen-token",
		},
		{
			name: "invalid IPv6 with userinfo and query",
			raw:  "http://loadgen-user:loadgen-password@[::1?token=loadgen-token",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := validateBaseURL(tt.raw, false)
			if err == nil {
				t.Fatal("validateBaseURL succeeded, want error")
			}
			for _, secret := range []string{tt.raw, "loadgen-user", "loadgen-password", "loadgen-token"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("validateBaseURL error %q contains secret input %q", err, secret)
				}
			}
			if got, want := err.Error(), "invalid base URL"; got != want {
				t.Fatalf("validateBaseURL error = %q, want %q", got, want)
			}
		})
	}
}

func TestLoadTokens(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    []string
		wantErr bool
	}{
		{
			name:    "trims blanks and comments",
			content: "\n  # comment\n  token-one  \n\ttoken-two\t\n# another comment\n token three # literal \n",
			want:    []string{"token-one", "token-two", "token three # literal"},
		},
		{name: "CRLF and no final newline", content: "first\r\nsecond", want: []string{"first", "second"}},
		{name: "duplicate tokens preserved", content: "same\nsame\n", want: []string{"same", "same"}},
		{name: "empty", content: "", wantErr: true},
		{name: "only whitespace", content: " \n\t\r\n", wantErr: true},
		{name: "only comments", content: "# one\n  # two\n", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "tokens.txt")
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatalf("write tokens: %v", err)
			}
			got, err := loadTokens(path)
			if (err != nil) != tt.wantErr {
				t.Fatalf("loadTokens error = %v, want error %v", err, tt.wantErr)
			}
			if !tt.wantErr && !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("tokens = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestLoadTokensMissingFile(t *testing.T) {
	_, err := loadTokens(filepath.Join(t.TempDir(), "missing.txt"))
	if err == nil || !strings.Contains(err.Error(), "missing.txt") {
		t.Fatalf("loadTokens missing file error = %v, want path error", err)
	}
}
