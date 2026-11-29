package gateway

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"bcgame/internal/api"
	"bcgame/internal/aviator"
	"bcgame/internal/draw"
	"bcgame/internal/racing"
)

type gameHandlerWallet struct {
	mu sync.Mutex
}

func (w *gameHandlerWallet) Freeze(context.Context, string, string, string, int64, string) error {
	return nil
}
func (w *gameHandlerWallet) Settle(context.Context, string, string, string, int64, int64, string) error {
	return nil
}
func (w *gameHandlerWallet) Refund(context.Context, string, string, string, int64, string) error {
	return nil
}
func (w *gameHandlerWallet) RefundPosted(context.Context, string) (bool, error) {
	return false, nil
}

func TestRegisteredAviatorAndRacingHandlersUseIdentityAndAPIEnvelope(t *testing.T) {
	env := newTestEnv(t, DefaultConfig())
	ctx := context.Background()
	applyMigrations(t, ctx, env.gamePool, "../../db/game/migrations/014_aviator_racing.sql")
	draws, err := draw.NewStore(env.gamePool)
	if err != nil {
		t.Fatal(err)
	}
	wallet := &gameHandlerWallet{}
	var crashRandom [8]byte
	// u = 0.5 under the inverse CDF gives a 1.98x crash, so the cashout below
	// happens while the round is still flying.
	binary.BigEndian.PutUint64(crashRandom[:], (uint64(1)<<52)<<11)
	aviatorService, err := aviator.NewServiceWithRandom(env.gamePool, draws, wallet, bytes.NewReader(crashRandom[:]), aviator.WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	racingService, err := racing.NewService(env.gamePool, wallet, racing.WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := aviatorService.CreateRound(ctx, aviator.CreateRoundInput{
		ID: "aviator-http", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := racingService.CreateRound(ctx, racing.CreateRoundInput{
		ID: "racing-http", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	authenticate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := api.WithIdentity(r.Context(), api.Identity{TenantID: "t1", UserID: "u1"})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
	RegisterAviator(mux, aviatorService, authenticate, nil)
	RegisterRacing(mux, racingService, authenticate, nil)

	aviatorBet := serveGameRequest(t, mux, http.MethodPost, "/v1/aviator/rounds/aviator-http/bets",
		map[string]any{"amount_minor": 10_000, "currency": "CNY"}, "aviator-bet-http")
	if aviatorBet.Code != http.StatusCreated {
		t.Fatalf("aviator bet status = %d: %s", aviatorBet.Code, aviatorBet.Body.String())
	}
	var aviatorEnvelope struct {
		Data aviator.Bet `json:"data"`
	}
	if err := json.Unmarshal(aviatorBet.Body.Bytes(), &aviatorEnvelope); err != nil {
		t.Fatal(err)
	}
	if aviatorEnvelope.Data.ID == "" || aviatorEnvelope.Data.StakeMinor != 10_000 {
		t.Fatalf("aviator response = %+v", aviatorEnvelope.Data)
	}
	cashout := serveGameRequest(t, mux, http.MethodPost, "/v1/aviator/bets/"+aviatorEnvelope.Data.ID+"/cashout", nil, "")
	if cashout.Code != http.StatusOK {
		t.Fatalf("cashout status = %d: %s", cashout.Code, cashout.Body.String())
	}

	racingBet := serveGameRequest(t, mux, http.MethodPost, "/v1/racing/rounds/racing-http/bets",
		map[string]any{"amount_minor": 5_000, "currency": "CNY", "market": "win", "selection": "racer-1"}, "racing-bet-http")
	if racingBet.Code != http.StatusCreated {
		t.Fatalf("racing bet status = %d: %s", racingBet.Code, racingBet.Body.String())
	}
	gotAviator := serveGameRequest(t, mux, http.MethodGet, "/v1/aviator/bets/"+aviatorEnvelope.Data.ID, nil, "")
	if gotAviator.Code != http.StatusOK || !bytes.Contains(gotAviator.Body.Bytes(), []byte(`"meta"`)) {
		t.Fatalf("get aviator bet = %d %s", gotAviator.Code, gotAviator.Body.String())
	}
	gotRacing := serveGameRequest(t, mux, http.MethodGet, "/v1/racing/rounds/racing-http", nil, "")
	if gotRacing.Code != http.StatusOK || !bytes.Contains(gotRacing.Body.Bytes(), []byte(`"betting_open"`)) {
		t.Fatalf("get racing round = %d %s", gotRacing.Code, gotRacing.Body.String())
	}

	unauthenticated := http.NewServeMux()
	RegisterAviator(unauthenticated, aviatorService, nil, nil)
	recorder := httptest.NewRecorder()
	unauthenticated.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/aviator/rounds/aviator-http", nil))
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d: %s", recorder.Code, recorder.Body.String())
	}
}

func TestRacingBetResponsesUseSealedOddsNotSampledFinishOrder(t *testing.T) {
	env := newTestEnv(t, DefaultConfig())
	ctx := context.Background()
	applyMigrations(t, ctx, env.gamePool, "../../db/game/migrations/014_aviator_racing.sql")
	wallet := &gameHandlerWallet{}
	ratesRandom := bytes.Repeat([]byte{1}, 6*2*8)
	secondUniforms := make([]byte, 6*8)
	for i := 0; i < 6; i++ {
		secondUniforms[i*8] = byte(7 - i)
	}
	firstRandom := append(append([]byte(nil), ratesRandom...), bytes.Repeat([]byte{2}, 6*8)...)
	secondRandom := append(append([]byte(nil), ratesRandom...), secondUniforms...)
	firstService, err := racing.NewServiceWithRandom(env.gamePool, wallet, bytes.NewReader(firstRandom), racing.WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	secondService, err := racing.NewServiceWithRandom(env.gamePool, wallet, bytes.NewReader(secondRandom), racing.WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for i, service := range []*racing.Service{firstService, secondService} {
		if _, err := service.CreateRound(ctx, racing.CreateRoundInput{ID: fmt.Sprintf("odds-%d", i), TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: int64(i + 1), RacerCount: 6,
			BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	authenticate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := api.WithIdentity(r.Context(), api.Identity{TenantID: "t1", UserID: "u1"})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
	for _, market := range []string{racing.MarketWin, racing.MarketPlace} {
		var odds []int64
		for i, service := range []*racing.Service{firstService, secondService} {
			mux := http.NewServeMux()
			RegisterRacing(mux, service, authenticate, nil)
			recorder := serveGameRequest(t, mux, http.MethodPost, fmt.Sprintf("/v1/racing/rounds/odds-%d/bets", i),
				map[string]any{"amount_minor": 1_000, "currency": "CNY", "market": market, "selection": "racer-1"}, fmt.Sprintf("%s-%d", market, i))
			if recorder.Code != http.StatusCreated {
				t.Fatalf("%s bet status = %d: %s", market, recorder.Code, recorder.Body.String())
			}
			body := recorder.Body.Bytes()
			for _, leaked := range []string{`"result"`, `"position"`, `"racers"`, `"server_seed"`} {
				if bytes.Contains(body, []byte(leaked)) {
					t.Fatalf("bet response leaked outcome data %s: %s", leaked, body)
				}
			}
			var envelope struct {
				Data racing.Bet `json:"data"`
			}
			if err := json.Unmarshal(body, &envelope); err != nil {
				t.Fatal(err)
			}
			odds = append(odds, envelope.Data.OddsBps)
		}
		if odds[0] != odds[1] {
			t.Fatalf("%s bet response odds depend on sampled finish order: %v", market, odds)
		}
		if market == racing.MarketWin && odds[0] != 57_000 {
			t.Fatalf("win odds = %d, want exact 57000", odds[0])
		}
		if market == racing.MarketPlace && odds[0] != 28_500 {
			t.Fatalf("place odds = %d, want exact 28501", odds[0])
		}
	}
}

// TestAdminSwitchBlocksAviatorAndRacingBetsWith409 is the product requirement
// evidence: turning a game off in the admin backend must make its bet endpoint
// return 409 GAME_NOT_ACCEPTING, and turning it back off->on must accept again.
func TestAdminSwitchBlocksAviatorAndRacingBetsWith409(t *testing.T) {
	env := newTestEnv(t, DefaultConfig())
	ctx := context.Background()
	applyMigrations(t, ctx, env.gamePool, "../../db/game/migrations/014_aviator_racing.sql")
	draws, err := draw.NewStore(env.gamePool)
	if err != nil {
		t.Fatal(err)
	}
	wallet := &gameHandlerWallet{}
	var crashRandom [8]byte
	binary.BigEndian.PutUint64(crashRandom[:], (uint64(1)<<52)<<11)
	aviatorService, err := aviator.NewServiceWithRandom(env.gamePool, draws, wallet, bytes.NewReader(crashRandom[:]), aviator.WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	racingService, err := racing.NewService(env.gamePool, wallet, racing.WithGameCatalog(env.catalog))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	window := struct{ opens, closes, drawsAt time.Time }{now.Add(-time.Second), now.Add(time.Hour), now.Add(2 * time.Hour)}
	if _, err := aviatorService.CreateRound(ctx, aviator.CreateRoundInput{
		ID: "aviator-switch-http", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1,
		BettingOpensAt: window.opens, BettingClosesAt: window.closes, DrawAt: window.drawsAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := racingService.CreateRound(ctx, racing.CreateRoundInput{
		ID: "racing-switch-http", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1, RacerCount: 8,
		BettingOpensAt: window.opens, BettingClosesAt: window.closes, DrawAt: window.drawsAt,
	}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	authenticate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := api.WithIdentity(r.Context(), api.Identity{TenantID: "t1", UserID: "u1"})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
	RegisterAviator(mux, aviatorService, authenticate, nil)
	RegisterRacing(mux, racingService, authenticate, nil)

	cases := []struct {
		name          string
		betTable      string
		catalogGameID string
		roundID       string
		path          string
		body          map[string]any
	}{
		{"aviator", "aviator_bets", aviator.GameID, "aviator-switch-http", "/v1/aviator/rounds/aviator-switch-http/bets",
			map[string]any{"amount_minor": 10_000, "currency": "CNY"}},
		{"racing", "racing_bets", racing.GameID, "racing-switch-http", "/v1/racing/rounds/racing-switch-http/bets",
			map[string]any{"amount_minor": 5_000, "currency": "CNY", "market": "win", "selection": "racer-1"}},
	}
	steps := []struct {
		key    string
		status int
	}{
		{"on", http.StatusCreated},
		{"bets-off", http.StatusConflict},
		{"hidden", http.StatusConflict},
		{"restored", http.StatusCreated},
	}
	for _, tc := range cases {
		persisted := 0
		for step, want := range steps {
			switch step {
			case 1:
				if _, err := env.catalog.SetAccepting(ctx, "t1", tc.catalogGameID, false, "ops-1"); err != nil {
					t.Fatalf("%s close bets: %v", tc.name, err)
				}
			case 2:
				if _, err := env.catalog.SetDisplay(ctx, "t1", tc.catalogGameID, false, "ops-1"); err != nil {
					t.Fatalf("%s hide: %v", tc.name, err)
				}
			case 3:
				if _, err := env.catalog.SetDisplay(ctx, "t1", tc.catalogGameID, true, "ops-1"); err != nil {
					t.Fatalf("%s show: %v", tc.name, err)
				}
				if _, err := env.catalog.SetAccepting(ctx, "t1", tc.catalogGameID, true, "ops-1"); err != nil {
					t.Fatalf("%s reopen: %v", tc.name, err)
				}
			}
			recorder := serveGameRequest(t, mux, http.MethodPost, tc.path, tc.body, tc.name+"-switch-"+want.key)
			if recorder.Code != want.status {
				t.Fatalf("%s step %s status = %d, want %d: %s", tc.name, want.key, recorder.Code, want.status, recorder.Body.String())
			}
			var envelope struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if want.status == http.StatusCreated {
				persisted++
			}
			var count int
			if err := env.gamePool.QueryRow(ctx, `SELECT count(*) FROM `+tc.betTable+` WHERE round_id=$1`, tc.roundID).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != persisted {
				t.Fatalf("%s step %s persisted bets = %d, want %d", tc.name, want.key, count, persisted)
			}
			if want.status == http.StatusConflict {
				if envelope.Code != "GAME_NOT_ACCEPTING" {
					t.Fatalf("%s step %s code = %q, want GAME_NOT_ACCEPTING: %s", tc.name, want.key, envelope.Code, recorder.Body.String())
				}
				if bytes.Contains(recorder.Body.Bytes(), []byte(`"stake_minor"`)) {
					t.Fatalf("%s step %s accepted a bet while switched off: %s", tc.name, want.key, recorder.Body.String())
				}
			}
		}
	}
}

// TestAviatorBetWithoutCatalogIs503 pins the fail-closed mapping: an unwired
// switch dependency must surface as 503 UNAVAILABLE, never as a placed bet.
func TestAviatorBetWithoutCatalogIs503(t *testing.T) {
	env := newTestEnv(t, DefaultConfig())
	ctx := context.Background()
	applyMigrations(t, ctx, env.gamePool, "../../db/game/migrations/014_aviator_racing.sql")
	draws, err := draw.NewStore(env.gamePool)
	if err != nil {
		t.Fatal(err)
	}
	service, err := aviator.NewService(env.gamePool, draws, &gameHandlerWallet{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := service.CreateRound(ctx, aviator.CreateRoundInput{
		ID: "aviator-no-catalog", TenantID: "t1", TableID: "table-1", PeriodNo: 1, RoundNo: 1,
		BettingOpensAt: now.Add(-time.Second), BettingClosesAt: now.Add(time.Hour), DrawAt: now.Add(2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	authenticate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := api.WithIdentity(r.Context(), api.Identity{TenantID: "t1", UserID: "u1"})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
	RegisterAviator(mux, service, authenticate, nil)
	recorder := serveGameRequest(t, mux, http.MethodPost, "/v1/aviator/rounds/aviator-no-catalog/bets",
		map[string]any{"amount_minor": 10_000, "currency": "CNY"}, "no-catalog")
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", recorder.Code, recorder.Body.String())
	}
	if !bytes.Contains(recorder.Body.Bytes(), []byte(`"code":"`+api.CodeUnavailable+`"`)) {
		t.Fatalf("body = %s", recorder.Body.String())
	}
	var count int
	if err := env.gamePool.QueryRow(ctx, `SELECT count(*) FROM aviator_bets WHERE round_id=$1`, "aviator-no-catalog").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("bets persisted without a catalog switch = %d, want 0", count)
	}
}

func serveGameRequest(t *testing.T, handler http.Handler, method, path string, body any, idempotencyKey string) *httptest.ResponseRecorder {
	t.Helper()
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}
