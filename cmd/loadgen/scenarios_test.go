package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newScenarioGenerator(t *testing.T, baseURL, scenario string) *loadGenerator {
	t.Helper()
	cfg, err := parseConfig([]string{
		"-base-url", baseURL,
		"-scenario", scenario,
		"-duration", "1s",
		"-timeout", "1s",
		"-poll-interval", "1ms",
		"-tenant", "tenant-test",
		"-table-id", "table-test",
		"-game-id", "dice.test",
		"-currency", "USD",
		"-odds", "1.75",
		"-bet-type", "main.player",
		"-selection", "player",
		"-amount-minor", "250",
		"-username-prefix", "load",
		"-password", "secret-password",
	})
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if scenario == "read" || scenario == "bet" {
		cfg.TokensFile = filepath.Join(t.TempDir(), "tokens.txt")
		if err := os.WriteFile(cfg.TokensFile, []byte("worker-token\n"), 0o600); err != nil {
			t.Fatalf("write tokens: %v", err)
		}
	}
	g, err := newLoadGenerator(cfg)
	if err != nil {
		t.Fatalf("newLoadGenerator: %v", err)
	}
	return g
}

func decodeRequestJSON(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Errorf("decode %s %s body: %v", r.Method, r.URL.RequestURI(), err)
	}
	return body
}

func TestRunLoginOnceUsesValidUniqueCredentialsAndAccessToken(t *testing.T) {
	usernamePattern := regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{3,19}$`)
	var mu sync.Mutex
	var usernames []string
	credentialsByUsername := make(map[string]map[string]any)
	var requestNumber atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestNumber.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/auth/register":
			if r.Method != http.MethodPost {
				t.Errorf("register method = %s, want POST", r.Method)
			}
			if got := r.Header.Get("Authorization"); got != "" {
				t.Errorf("register authorization = %q, want empty", got)
			}
			body := decodeRequestJSON(t, r)
			username, _ := body["username"].(string)
			if !usernamePattern.MatchString(username) {
				t.Errorf("username %q violates auth contract", username)
			}
			mu.Lock()
			usernames = append(usernames, username)
			credentialsByUsername[username] = body
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"data":{"user_id":"user-1"}}`)
		case "/v1/auth/login":
			if r.Method != http.MethodPost {
				t.Errorf("login method = %s, want POST", r.Method)
			}
			if got := r.Header.Get("Authorization"); got != "" {
				t.Errorf("login authorization = %q, want empty", got)
			}
			body := decodeRequestJSON(t, r)
			username, _ := body["username"].(string)
			mu.Lock()
			registered := credentialsByUsername[username]
			mu.Unlock()
			if !reflect.DeepEqual(body, registered) {
				t.Errorf("login body = %#v, want register body %#v", body, registered)
			}
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"data":{"access_token":"login-token"}}`)
		case "/v1/me":
			if r.Method != http.MethodGet {
				t.Errorf("me method = %s, want GET", r.Method)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer login-token" {
				t.Errorf("me authorization = %q, want Bearer login-token", got)
			}
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"data":{"id":"user-1"}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	g := newScenarioGenerator(t, server.URL, "login")
	for _, call := range []struct{ worker, iteration int }{{worker: 2, iteration: 3}, {worker: 2, iteration: 4}} {
		if err := g.runLoginOnce(context.Background(), call.worker, call.iteration); err != nil {
			t.Fatalf("runLoginOnce: %v", err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(usernames) != 2 {
		t.Fatalf("registered usernames = %#v, want two", usernames)
	}
	if usernames[0] == usernames[1] {
		t.Fatalf("usernames are not unique: %#v", usernames)
	}
	for _, username := range usernames {
		if len(username) > 20 {
			t.Errorf("username length = %d, want <= 20", len(username))
		}
	}
	if got := requestNumber.Load(); got != 6 {
		t.Errorf("requests = %d, want 6", got)
	}
	report := g.stats.snapshot("login", time.Second)
	if report.Requests != 6 || report.Iterations != 0 {
		t.Errorf("stats requests/iterations = %d/%d, want 6/0", report.Requests, report.Iterations)
	}
	wantCodes := map[string]int{"200": 4, "201": 2}
	if !reflect.DeepEqual(report.StatusCodes, wantCodes) {
		t.Errorf("status codes = %#v, want %#v", report.StatusCodes, wantCodes)
	}
}

func TestRunReadOnceRequestsExpectedResources(t *testing.T) {
	tests := []struct {
		name     string
		walletID string
		wantPath []string
	}{
		{
			name:     "without wallet",
			wantPath: []string{"/v1/me", "/v1/wallets", "/v1/deposits?limit=20", "/v1/withdrawals?limit=20", "/v1/bets?limit=20"},
		},
		{
			name:     "with wallet",
			walletID: "wallet-9",
			wantPath: []string{"/v1/me", "/v1/wallets", "/v1/deposits?limit=20", "/v1/withdrawals?limit=20", "/v1/bets?limit=20", "/v1/wallets/wallet-9/transactions?limit=20"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			var gotPaths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("%s method = %s, want GET", r.URL.RequestURI(), r.Method)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer worker-token" {
					t.Errorf("%s authorization = %q, want Bearer worker-token", r.URL.RequestURI(), got)
				}
				mu.Lock()
				gotPaths = append(gotPaths, r.URL.RequestURI())
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, `{"data":[]}`)
			}))
			defer server.Close()

			g := newScenarioGenerator(t, server.URL, "read")
			g.cfg.WalletID = tt.walletID
			if err := g.runReadOnce(context.Background(), 0); err != nil {
				t.Fatalf("runReadOnce: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(gotPaths, tt.wantPath) {
				t.Errorf("paths = %#v, want %#v", gotPaths, tt.wantPath)
			}
			report := g.stats.snapshot("read", time.Second)
			if report.Requests != int64(len(tt.wantPath)) {
				t.Errorf("requests = %d, want %d", report.Requests, len(tt.wantPath))
			}
			if !reflect.DeepEqual(report.StatusCodes, map[string]int{"200": len(tt.wantPath)}) {
				t.Errorf("status codes = %#v", report.StatusCodes)
			}
		})
	}
}

func TestRunBetOncePlacesBetAndPollsToTerminalState(t *testing.T) {
	var mu sync.Mutex
	var idempotencyKeys []string
	var requestNumber atomic.Int32
	var pollNumber atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestNumber.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if got := r.Header.Get("Authorization"); got != "Bearer worker-token" {
			t.Errorf("%s authorization = %q, want Bearer worker-token", r.URL.RequestURI(), got)
		}
		switch r.URL.Path {
		case "/v1/tables/table-test/rounds/current":
			if r.Method != http.MethodGet {
				t.Errorf("current round method = %s, want GET", r.Method)
			}
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"data":{"id":"round-42","status_text":"OPEN"}}`)
		case "/v1/bets":
			if r.Method != http.MethodPost {
				t.Errorf("place bet method = %s, want POST", r.Method)
			}
			key := r.Header.Get("Idempotency-Key")
			if key == "" {
				t.Error("Idempotency-Key is empty")
			}
			mu.Lock()
			idempotencyKeys = append(idempotencyKeys, key)
			mu.Unlock()
			body := decodeRequestJSON(t, r)
			want := map[string]any{
				"round_id": "round-42", "game_id": "dice.test", "table_id": "table-test",
				"bet_type": "main.player", "selection": "player", "amount_minor": float64(250),
				"currency": "USD", "odds": "1.75",
			}
			if !reflect.DeepEqual(body, want) {
				t.Errorf("bet body = %#v, want %#v", body, want)
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"data":{"bet_id":"bet-7"}}`)
		case "/v1/bets/bet-7":
			if r.Method != http.MethodGet {
				t.Errorf("poll method = %s, want GET", r.Method)
			}
			w.WriteHeader(http.StatusOK)
			if pollNumber.Add(1)%2 == 1 {
				fmt.Fprint(w, `{"data":{"status_text":"PENDING"}}`)
				return
			}
			fmt.Fprint(w, `{"data":{"status_text":"SETTLED"}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	g := newScenarioGenerator(t, server.URL, "bet")
	g.cfg.PollMax = 3
	for _, iteration := range []int{3, 4} {
		if err := g.runBetOnce(context.Background(), 2, iteration); err != nil {
			t.Fatalf("runBetOnce: %v", err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(idempotencyKeys) != 2 || idempotencyKeys[0] == idempotencyKeys[1] {
		t.Errorf("idempotency keys = %#v, want two unique keys", idempotencyKeys)
	}
	if got := requestNumber.Load(); got != 8 {
		t.Errorf("requests = %d, want 8", got)
	}
	report := g.stats.snapshot("bet", time.Second)
	if report.Requests != 8 || report.Iterations != 0 {
		t.Errorf("stats requests/iterations = %d/%d, want 8/0", report.Requests, report.Iterations)
	}
	wantCodes := map[string]int{"200": 6, "201": 2}
	if !reflect.DeepEqual(report.StatusCodes, wantCodes) {
		t.Errorf("status codes = %#v, want %#v", report.StatusCodes, wantCodes)
	}
}

func TestRunBetOncePollingDisabledStopsAfterPlacement(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/tables/table-test/rounds/current":
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"data":{"id":"round-1","status_text":"OPEN"}}`)
		case "/v1/bets":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"data":{"bet_id":"bet-1"}}`)
		default:
			t.Errorf("unexpected request after disabled polling: %s", r.URL.RequestURI())
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()

	g := newScenarioGenerator(t, server.URL, "bet")
	g.cfg.PollMax = 0
	if err := g.runBetOnce(context.Background(), 0, 0); err != nil {
		t.Fatalf("runBetOnce: %v", err)
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
}

func TestRunBetOnceRejectsInvalidFlow(t *testing.T) {
	tests := []struct {
		name         string
		roundStatus  string
		roundID      string
		placeStatus  int
		betID        string
		pollStatus   int
		pollText     string
		pollMax      int
		wantRequests int32
	}{
		{name: "round not open", roundStatus: "LOCKED", roundID: "round-1", wantRequests: 1},
		{name: "round id missing", roundStatus: "OPEN", wantRequests: 1},
		{name: "placement status", roundStatus: "OPEN", roundID: "round-1", placeStatus: http.StatusOK, betID: "bet-1", wantRequests: 2},
		{name: "bet id missing", roundStatus: "OPEN", roundID: "round-1", placeStatus: http.StatusCreated, wantRequests: 2},
		{name: "poll status", roundStatus: "OPEN", roundID: "round-1", placeStatus: http.StatusCreated, betID: "bet-1", pollStatus: http.StatusInternalServerError, pollMax: 2, wantRequests: 3},
		{name: "poll budget exhausted", roundStatus: "OPEN", roundID: "round-1", placeStatus: http.StatusCreated, betID: "bet-1", pollStatus: http.StatusOK, pollText: "PENDING", pollMax: 2, wantRequests: 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1/tables/table-test/rounds/current":
					w.WriteHeader(http.StatusOK)
					fmt.Fprintf(w, `{"data":{"id":%q,"status_text":%q}}`, tt.roundID, tt.roundStatus)
				case "/v1/bets":
					status := tt.placeStatus
					if status == 0 {
						status = http.StatusCreated
					}
					w.WriteHeader(status)
					fmt.Fprintf(w, `{"data":{"bet_id":%q}}`, tt.betID)
				case "/v1/bets/bet-1":
					status := tt.pollStatus
					if status == 0 {
						status = http.StatusOK
					}
					w.WriteHeader(status)
					fmt.Fprintf(w, `{"data":{"status_text":%q}}`, tt.pollText)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			g := newScenarioGenerator(t, server.URL, "bet")
			g.cfg.PollMax = tt.pollMax
			if err := g.runBetOnce(context.Background(), 0, 0); err == nil {
				t.Fatal("runBetOnce succeeded, want error")
			}
			if got := requests.Load(); got != tt.wantRequests {
				t.Errorf("requests = %d, want %d", got, tt.wantRequests)
			}
		})
	}
}
