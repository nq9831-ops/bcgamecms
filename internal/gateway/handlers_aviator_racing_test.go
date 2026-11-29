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
	applyMigrations(t, ctx, env.gamePool, "../../db/game/migrations/010_draws.sql", "../../db/game/migrations/014_aviator_racing.sql")
	draws, err := draw.NewStore(env.gamePool)
	if err != nil {
		t.Fatal(err)
	}
	wallet := &gameHandlerWallet{}
	var crashRandom [8]byte
	// u = 0.5 under the inverse CDF gives a 1.98x crash, so the cashout below
	// happens while the round is still flying.
	binary.BigEndian.PutUint64(crashRandom[:], (uint64(1)<<52)<<11)
	aviatorService, err := aviator.NewServiceWithRandom(env.gamePool, draws, wallet, bytes.NewReader(crashRandom[:]))
	if err != nil {
		t.Fatal(err)
	}
	racingService, err := racing.NewService(env.gamePool, wallet)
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
	applyMigrations(t, ctx, env.gamePool, "../../db/game/migrations/010_draws.sql", "../../db/game/migrations/014_aviator_racing.sql")
	wallet := &gameHandlerWallet{}
	ratesRandom := bytes.Repeat([]byte{1}, 6*2*8)
	secondUniforms := make([]byte, 6*8)
	for i := 0; i < 6; i++ {
		secondUniforms[i*8] = byte(7 - i)
	}
	firstRandom := append(append([]byte(nil), ratesRandom...), bytes.Repeat([]byte{2}, 6*8)...)
	secondRandom := append(append([]byte(nil), ratesRandom...), secondUniforms...)
	firstService, err := racing.NewServiceWithRandom(env.gamePool, wallet, bytes.NewReader(firstRandom))
	if err != nil {
		t.Fatal(err)
	}
	secondService, err := racing.NewServiceWithRandom(env.gamePool, wallet, bytes.NewReader(secondRandom))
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
