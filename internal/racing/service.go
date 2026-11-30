// Package racing implements a server-sealed weighted horse-racing game.
package racing

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"time"

	"bcgame/internal/draw"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/gamewallet"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

const (
	// GameID is the game_catalog key, not a short label: the operational
	// switch, the lobby, and the asset manifest all resolve this exact id.
	GameID = "lucky-racing"

	MarketWin   = "win"
	MarketPlace = "place"
	PlaceCount  = 2

	BetStatusPending = "pending"
	BetStatusPlaced  = "placed"
	BetStatusSettled = "settled"
	BetStatusVoided  = "voided"
)

var (
	ErrInvalidInput        = errors.New("racing: invalid input")
	ErrRoundNotFound       = errors.New("racing: round not found")
	ErrBetNotFound         = errors.New("racing: bet not found")
	ErrBettingClosed       = errors.New("racing: betting is closed")
	ErrRoundVoided         = errors.New("racing: round is voided")
	ErrInvalidTransition   = errors.New("racing: invalid state transition")
	ErrIdempotencyConflict = errors.New("racing: idempotency key reused with a different bet")
	ErrIncompleteBet       = errors.New("racing: round has an incomplete bet")
	ErrWalletNotConfigured = errors.New("racing: wallet is not configured")
	// ErrGameCatalogNotConfigured keeps the betting switch fail closed: without
	// a catalog the backend cannot prove a game is still turned on.
	ErrGameCatalogNotConfigured = errors.New("racing: game catalog is not configured")
)

// AcceptanceCatalog is the transactional betting-switch gate. Implementations
// must lock the catalog row through the caller's transaction.
type AcceptanceCatalog interface {
	CheckAccepting(context.Context, gamecatalog.Querier, string, string) error
}

type Wallet = gamewallet.Wallet

// Option configures optional Service dependencies.
type Option func(*Service)

// WithGameCatalog installs the operational betting switch used by PlaceBet.
func WithGameCatalog(catalog AcceptanceCatalog) Option {
	return func(s *Service) { s.catalog = catalog }
}

// BetPolicy gates new bets. The responsible-gambling service satisfies it; it
// runs after idempotent replay resolution and the round checks, and before the
// new bet is inserted or its stake frozen.
type BetPolicy interface {
	CheckBet(ctx context.Context, tenantID, userID, currency string, stakeMinor int64) error
}

// WithBetPolicy installs the responsible-gambling gate used by PlaceBet.
func WithBetPolicy(policy BetPolicy) Option {
	return func(s *Service) { s.betPolicy = policy }
}

type Service struct {
	pool      *pgxpool.Pool
	draws     *draw.Store
	wallet    Wallet
	random    io.Reader
	catalog   AcceptanceCatalog
	betPolicy BetPolicy
}

type CreateRoundInput struct {
	ID              string    `json:"id"`
	TenantID        string    `json:"tenant_id"`
	TableID         string    `json:"table_id"`
	PeriodNo        int64     `json:"period_no"`
	RoundNo         int64     `json:"round_no"`
	RacerCount      int       `json:"racer_count"`
	BettingOpensAt  time.Time `json:"betting_opens_at"`
	BettingClosesAt time.Time `json:"betting_closes_at"`
	DrawAt          time.Time `json:"draw_at"`
}

type Round struct {
	draw.Draw
	Result *RaceResult `json:"result,omitempty"`
}

type Racer struct {
	ID                    string `json:"id"`
	Name                  string `json:"name"`
	Weight                int64  `json:"weight"`
	Speed                 int64  `json:"speed"`
	Position              int    `json:"position"`
	WinOddsBps            int64  `json:"win_odds_bps"`
	PlaceOddsBps          int64  `json:"place_odds_bps"`
	WinProbabilityUnits   int64  `json:"win_probability_units"`
	PlaceProbabilityUnits int64  `json:"place_probability_units"`
}

type RaceResult struct {
	Racers []Racer `json:"racers"`
}

type BetRequest struct {
	TenantID       string `json:"tenant_id"`
	UserID         string `json:"user_id"`
	RoundID        string `json:"round_id"`
	Currency       string `json:"currency"`
	StakeMinor     int64  `json:"stake_minor"`
	Market         string `json:"market"`
	Selection      string `json:"selection"`
	IdempotencyKey string `json:"idempotency_key"`
}

type Bet struct {
	ID          string     `json:"id"`
	TenantID    string     `json:"tenant_id"`
	UserID      string     `json:"user_id"`
	RoundID     string     `json:"round_id"`
	Currency    string     `json:"currency"`
	StakeMinor  int64      `json:"stake_minor"`
	Market      string     `json:"market"`
	Selection   string     `json:"selection"`
	OddsBps     int64      `json:"odds_bps"`
	Status      string     `json:"status"`
	PayoutMinor int64      `json:"payout_minor"`
	CreatedAt   time.Time  `json:"created_at"`
	SettledAt   *time.Time `json:"settled_at,omitempty"`
	RefundedAt  *time.Time `json:"refunded_at,omitempty"`
}

type SettleStats struct {
	Settled int `json:"settled"`
}

func NewService(pool *pgxpool.Pool, wallet Wallet, opts ...Option) (*Service, error) {
	return NewServiceWithRandom(pool, wallet, rand.Reader, opts...)
}

// NewServiceWithRandom is the deterministic test seam. Production callers use
// NewService, which always uses crypto/rand.Reader.
func NewServiceWithRandom(pool *pgxpool.Pool, wallet Wallet, random io.Reader, opts ...Option) (*Service, error) {
	if pool == nil {
		return nil, errors.New("racing: pool is required")
	}
	if random == nil {
		return nil, errors.New("racing: random source is required")
	}
	draws, err := draw.NewStore(pool)
	if err != nil {
		return nil, err
	}
	service := &Service{pool: pool, draws: draws, wallet: wallet, random: random}
	for _, opt := range opts {
		opt(service)
	}
	return service, nil
}

const probabilityUnitTotal int64 = 100_000_000

// GenerateRacerRates creates rates and a fixed odds snapshot without sampling
// any finish position. Independent exponential clocks use speed/weight as rate.
func GenerateRacerRates(random io.Reader, count int) ([]Racer, error) {
	if count < 6 || count > 8 {
		return nil, ErrInvalidInput
	}
	if random == nil {
		random = rand.Reader
	}
	rates := make([]Racer, count)
	for i := range rates {
		weight, err := randomInt(random, 1, 1_000_000)
		if err != nil {
			return nil, err
		}
		speed, err := randomInt(random, 1, 1_000_000)
		if err != nil {
			return nil, err
		}
		rates[i] = Racer{ID: fmt.Sprintf("racer-%d", i+1), Name: fmt.Sprintf("Racer %d", i+1), Weight: weight, Speed: speed}
	}
	return withFixedOdds(rates)
}

// GenerateRaceResult samples positions only after generating the odds snapshot.
func GenerateRaceResult(random io.Reader, count int) (RaceResult, error) {
	if random == nil {
		random = rand.Reader
	}
	rates, err := GenerateRacerRates(random, count)
	if err != nil {
		return RaceResult{}, err
	}
	return GenerateRaceResultFromRates(random, rates)
}

// GenerateRaceResultFromRates samples an outcome from a previously fixed rate
// snapshot. Supplied odds/positions are ignored and recomputed from the rates.
func GenerateRaceResultFromRates(random io.Reader, rates []Racer) (RaceResult, error) {
	if random == nil {
		return RaceResult{}, ErrInvalidInput
	}
	fixed, err := withFixedOdds(rates)
	if err != nil {
		return RaceResult{}, err
	}
	result := RaceResult{Racers: fixed}
	finishTimes := make(map[string]float64, len(fixed))
	for i := range result.Racers {
		uniform, err := randomInt(random, 1, 1_000_000)
		if err != nil {
			return RaceResult{}, err
		}
		finishTimes[result.Racers[i].ID] = -math.Log(float64(uniform)/1_000_000) * float64(result.Racers[i].Weight) / float64(result.Racers[i].Speed)
	}
	sort.Slice(result.Racers, func(i, j int) bool {
		left, right := finishTimes[result.Racers[i].ID], finishTimes[result.Racers[j].ID]
		if left == right {
			return result.Racers[i].ID < result.Racers[j].ID
		}
		return left < right
	})
	for i := range result.Racers {
		result.Racers[i].Position = i + 1
	}
	if err := validateRaceResult(result); err != nil {
		return RaceResult{}, err
	}
	return result, nil
}

func withFixedOdds(rates []Racer) ([]Racer, error) {
	if len(rates) < 6 || len(rates) > 8 {
		return nil, ErrInvalidInput
	}
	fixed := append([]Racer(nil), rates...)
	totalRate := 0.0
	for _, racer := range fixed {
		if racer.ID == "" || racer.Weight <= 0 || racer.Speed <= 0 {
			return nil, ErrInvalidInput
		}
		totalRate += float64(racer.Speed) / float64(racer.Weight)
	}
	winProbabilities := make([]float64, len(fixed))
	placeProbabilities := make([]float64, len(fixed))
	for i := range fixed {
		winProbabilities[i] = (float64(fixed[i].Speed) / float64(fixed[i].Weight)) / totalRate
	}
	for i := range fixed {
		placeProbabilities[i] = probabilityInTopTwo(winProbabilities, i)
		fixed[i].WinOddsBps = oddsWithHouseEdge(winProbabilities[i])
		fixed[i].PlaceOddsBps = oddsWithHouseEdge(placeProbabilities[i])
	}
	allocateProbabilityUnits(winProbabilities, fixed, true)
	allocateProbabilityUnits(placeProbabilities, fixed, false)
	return fixed, nil
}

// probabilityInTopTwo is exact for independent exponential clocks: after j
// wins, the memoryless remaining race makes i next with probability p_i/(1-p_j).
// This avoids the incorrect min(2*p,1) approximation.
func probabilityInTopTwo(probabilities []float64, index int) float64 {
	probability := probabilities[index]
	for j := range probabilities {
		if j != index {
			probability += probabilities[j] * probabilities[index] / (1 - probabilities[j])
		}
	}
	return math.Min(1, probability)
}

func allocateProbabilityUnits(probabilities []float64, racers []Racer, win bool) {
	units := make([]int64, len(probabilities))
	remainders := make([]float64, len(probabilities))
	used := int64(0)
	for i, probability := range probabilities {
		raw := probability * float64(probabilityUnitTotal)
		units[i] = int64(raw)
		remainders[i] = raw - float64(units[i])
		used += units[i]
	}
	order := make([]int, len(probabilities))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool {
		left, right := order[i], order[j]
		if remainders[left] == remainders[right] {
			return left < right
		}
		return remainders[left] > remainders[right]
	})
	target := probabilityUnitTotal
	if !win {
		target *= PlaceCount
	}
	for i := int64(0); i < target-used; i++ {
		units[order[int(i)%len(order)]]++
	}
	for i := range racers {
		if win {
			racers[i].WinProbabilityUnits = units[i]
		} else {
			racers[i].PlaceProbabilityUnits = units[i]
		}
	}
}

func oddsWithHouseEdge(probability float64) int64 {
	if probability <= 0 {
		return 0
	}
	// 95% target RTP: fair odds are 1/p, house odds are 0.95/p.
	// Truncate payout odds down so the 95% target is a ceiling, never inflated
	// by a minimum-odds rule. A heavy favorite may legitimately pay below 1x.
	return int64(9_500 / probability)
}

func randomInt(random io.Reader, min, max int64) (int64, error) {
	var raw [8]byte
	if _, err := io.ReadFull(random, raw[:]); err != nil {
		return 0, fmt.Errorf("racing: random source: %w", err)
	}
	var value uint64
	for _, b := range raw {
		value = value<<8 | uint64(b)
	}
	return min + int64(value%uint64(max-min+1)), nil
}

func (s *Service) CreateRound(ctx context.Context, input CreateRoundInput) (Round, error) {
	if input.RacerCount == 0 {
		input.RacerCount = 8
	}
	if err := validateRoundInput(input); err != nil {
		return Round{}, err
	}
	if existing, err := s.existingRound(ctx, input); err != nil {
		return Round{}, err
	} else if existing.Status != "" {
		return s.openRound(ctx, existing)
	}
	rates, err := GenerateRacerRates(s.random, input.RacerCount)
	if err != nil {
		return Round{}, err
	}
	result, err := GenerateRaceResultFromRates(s.random, rates)
	if err != nil {
		return Round{}, err
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return Round{}, fmt.Errorf("racing: encode result: %w", err)
	}
	created, err := s.draws.CreateDraw(ctx, draw.CreateDrawInput{
		ID: input.ID, TenantID: input.TenantID, GameID: GameID, TableID: input.TableID,
		PeriodNo: input.PeriodNo, RoundNo: input.RoundNo, Result: string(payload),
		BettingOpensAt: input.BettingOpensAt, BettingClosesAt: input.BettingClosesAt, DrawAt: input.DrawAt,
		BeforeCommit: func(tx pgx.Tx) error {
			for _, racer := range rates {
				if _, err := tx.Exec(ctx, `
					INSERT INTO racing_odds
						(draw_id, racer_id, win_probability_units, place_probability_units, win_odds_bps, place_odds_bps)
					VALUES ($1,$2,$3,$4,$5,$6)`, input.ID, racer.ID, racer.WinProbabilityUnits,
					racer.PlaceProbabilityUnits, racer.WinOddsBps, racer.PlaceOddsBps); err != nil {
					return err
				}
			}
			_, err := s.draws.OpenTx(ctx, tx, input.TenantID, input.ID)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		},
	})
	if err != nil {
		existing, lookupErr := s.existingRound(ctx, input)
		if lookupErr != nil || existing.Status == "" {
			return Round{}, err
		}
		return s.openRound(ctx, existing)
	}
	return s.openRound(ctx, created)
}

// existingRound returns the draw already stored under the round id, or a zero
// draw when there is none. An id owned by another game is reported as missing
// so round identifiers never disclose which game holds them.
func (s *Service) existingRound(ctx context.Context, input CreateRoundInput) (draw.Draw, error) {
	item, err := s.draws.GetDraw(ctx, input.TenantID, input.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return draw.Draw{}, nil
	}
	if err != nil {
		return draw.Draw{}, err
	}
	if item.GameID != GameID {
		return draw.Draw{}, ErrRoundNotFound
	}
	if item.TableID != input.TableID || item.PeriodNo != input.PeriodNo || item.RoundNo != input.RoundNo {
		return draw.Draw{}, ErrIdempotencyConflict
	}
	return item, nil
}

// openRound activates a round whose window already started and returns its view.
// Rounds created ahead of betting_opens_at stay upcoming for the scheduler.
func (s *Service) openRound(ctx context.Context, item draw.Draw) (Round, error) {
	if item.Status == draw.StatusUpcoming {
		if _, err := s.draws.Commit(ctx, item.TenantID, item.ID); err != nil && !errors.Is(err, draw.ErrInvalidTransition) {
			return Round{}, err
		}
		fresh, err := s.draws.GetDraw(ctx, item.TenantID, item.ID)
		if err != nil {
			return Round{}, err
		}
		item = fresh
	}
	return s.projectRound(ctx, item)
}

// ownedRound resolves a draw only when it belongs to this game, so an aviator or
// table-game draw id can never be bet on, settled or voided as a racing round.
func (s *Service) ownedRound(ctx context.Context, tenantID, roundID string) (draw.Draw, error) {
	item, err := s.draws.GetDraw(ctx, tenantID, roundID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return draw.Draw{}, ErrRoundNotFound
		}
		return draw.Draw{}, err
	}
	if item.GameID != GameID {
		return draw.Draw{}, ErrRoundNotFound
	}
	return item, nil
}

func (s *Service) GetRound(ctx context.Context, tenantID, roundID string) (Round, error) {
	item, err := s.ownedRound(ctx, tenantID, roundID)
	if err != nil {
		return Round{}, err
	}
	return s.projectRound(ctx, item)
}

func (s *Service) projectRound(ctx context.Context, item draw.Draw) (Round, error) {
	round := Round{Draw: item}
	if item.Status != draw.StatusResultPublished && item.Status != draw.StatusSettling && item.Status != draw.StatusSettled {
		return round, nil
	}
	revealed, err := s.draws.Reveal(ctx, item.TenantID, item.ID)
	if err != nil {
		return Round{}, err
	}
	result, err := parseRaceResult(revealed.Result)
	if err != nil {
		return Round{}, err
	}
	round.Draw = revealed.Draw
	round.Result = &result
	return round, nil
}

func (s *Service) CloseBetting(ctx context.Context, tenantID, roundID string) (Round, error) {
	if _, err := s.ownedRound(ctx, tenantID, roundID); err != nil {
		return Round{}, err
	}
	item, err := s.draws.CloseBetting(ctx, tenantID, roundID)
	if err != nil {
		return Round{}, err
	}
	return s.projectRound(ctx, item)
}

func (s *Service) Reveal(ctx context.Context, tenantID, roundID string) (Round, error) {
	if _, err := s.ownedRound(ctx, tenantID, roundID); err != nil {
		return Round{}, err
	}
	revealed, err := s.draws.Reveal(ctx, tenantID, roundID)
	if err != nil {
		return Round{}, err
	}
	result, err := parseRaceResult(revealed.Result)
	if err != nil {
		return Round{}, err
	}
	return Round{Draw: revealed.Draw, Result: &result}, nil
}

func (s *Service) PlaceBet(ctx context.Context, req BetRequest) (Bet, error) {
	if err := validateBetRequest(req); err != nil {
		return Bet{}, err
	}
	if s.wallet == nil {
		return Bet{}, ErrWalletNotConfigured
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Bet{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL draw.vault_access='on'`); err != nil {
		return Bet{}, err
	}
	var drawStatus draw.Status
	var gameID string
	var closesAt, now time.Time
	if err := tx.QueryRow(ctx, `
		SELECT status, game_id, betting_closes_at FROM draws
		WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, req.TenantID, req.RoundID).Scan(&drawStatus, &gameID, &closesAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Bet{}, ErrRoundNotFound
		}
		return Bet{}, err
	}
	// The clock must be read after the lock is held: PostgreSQL evaluates the
	// target list of a locking SELECT before LockRows waits, so clock_timestamp()
	// in that statement still reports the pre-wait instant.
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return Bet{}, err
	}
	if gameID != GameID {
		return Bet{}, ErrRoundNotFound
	}
	existing, found, err := scanBet(tx.QueryRow(ctx, `
		SELECT `+betColumns+` FROM racing_bets
		WHERE tenant_id=$1 AND idempotency_key=$2 FOR UPDATE`, req.TenantID, req.IdempotencyKey))
	if err != nil {
		return Bet{}, err
	}
	if found {
		if !existing.matches(req) {
			return Bet{}, ErrIdempotencyConflict
		}
		if existing.Status != BetStatusPending {
			if err := tx.Commit(ctx); err != nil {
				return Bet{}, err
			}
			return existing, nil
		}
		if drawStatus == draw.StatusVoided {
			if _, err := tx.Exec(ctx, `UPDATE racing_bets SET void_requested_at=now() WHERE id=$1 AND status='pending'`, existing.ID); err != nil {
				return Bet{}, err
			}
			if err := tx.Commit(ctx); err != nil {
				return Bet{}, err
			}
			if _, err := s.RecoverRefunds(ctx, 100); err != nil {
				return Bet{}, err
			}
			return Bet{}, ErrRoundVoided
		}
		if err := tx.Commit(ctx); err != nil {
			return Bet{}, err
		}
		return s.freezeAndActivate(ctx, existing)
	}
	if drawStatus == draw.StatusVoided {
		return Bet{}, ErrRoundVoided
	}
	if drawStatus != draw.StatusBettingOpen || !now.Before(closesAt) {
		return Bet{}, ErrBettingClosed
	}
	// Only new stakes consult the switch: SettleRound and Void stay available so a
	// game closed mid-race never strands a placed payout. The catalog row lock
	// taken inside this transaction serializes the decision with an operator
	// toggle, so a bet is never accepted against a stale switch.
	if s.catalog == nil {
		return Bet{}, ErrGameCatalogNotConfigured
	}
	if err := s.catalog.CheckAccepting(ctx, tx, req.TenantID, GameID); err != nil {
		return Bet{}, err
	}
	// Only a bet that has no claim yet is gated: the same-key replay above must
	// return the original result even if a limit was added in between.
	if s.betPolicy != nil {
		if err := s.betPolicy.CheckBet(ctx, req.TenantID, req.UserID, req.Currency, req.StakeMinor); err != nil {
			return Bet{}, err
		}
	}
	var odds int64
	if err := tx.QueryRow(ctx, `
		SELECT CASE WHEN $3='win' THEN win_odds_bps ELSE place_odds_bps END
		FROM racing_odds WHERE draw_id=$1 AND racer_id=$2`, req.RoundID, req.Selection, req.Market).Scan(&odds); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Bet{}, ErrInvalidInput
		}
		return Bet{}, err
	}
	bet := Bet{
		ID: ulid.Make().String(), TenantID: req.TenantID, UserID: req.UserID, RoundID: req.RoundID,
		Currency: req.Currency, StakeMinor: req.StakeMinor, Market: req.Market, Selection: req.Selection,
		OddsBps: odds, Status: BetStatusPending, CreatedAt: now,
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO racing_bets
			(id, tenant_id, user_id, round_id, currency, stake_minor, idempotency_key, market, selection, odds_bps, status, freeze_intent_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,now())`,
		bet.ID, bet.TenantID, bet.UserID, bet.RoundID, bet.Currency, bet.StakeMinor, req.IdempotencyKey,
		bet.Market, bet.Selection, bet.OddsBps, bet.Status); err != nil {
		return Bet{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Bet{}, err
	}
	return s.freezeAndActivate(ctx, bet)
}

func (s *Service) freezeAndActivate(ctx context.Context, bet Bet) (Bet, error) {
	if s.wallet == nil {
		return Bet{}, ErrWalletNotConfigured
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Bet{}, err
	}
	defer tx.Rollback(ctx)
	// Always take the draw lock before the bet lock, matching Void and Settle.
	var drawStatus draw.Status
	if err := tx.QueryRow(ctx, `SELECT status FROM draws WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, bet.TenantID, bet.RoundID).Scan(&drawStatus); err != nil {
		return Bet{}, err
	}
	if drawStatus == draw.StatusVoided {
		return Bet{}, ErrRoundVoided
	}
	if err := s.freezeAndActivateTx(ctx, tx, bet, true); err != nil {
		// A definitive freeze failure is compensated while still holding both
		// locks. Commit that terminal state; unresolved failures roll back.
		var status string
		if statusErr := tx.QueryRow(ctx, `SELECT status FROM racing_bets WHERE id=$1`, bet.ID).Scan(&status); statusErr != nil {
			return Bet{}, errors.Join(err, statusErr)
		}
		if status != BetStatusVoided {
			return Bet{}, err
		}
		if commitErr := tx.Commit(ctx); commitErr != nil {
			return Bet{}, errors.Join(err, commitErr)
		}
		return Bet{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Bet{}, err
	}
	return s.GetBet(ctx, bet.TenantID, bet.UserID, bet.ID)
}

// freezeAndActivateTx requires the caller to hold the draw and bet row locks.
func (s *Service) freezeAndActivateTx(ctx context.Context, tx pgx.Tx, bet Bet, compensate bool) error {
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM racing_bets WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, bet.ID, bet.TenantID).Scan(&status); err != nil {
		return err
	}
	if status == BetStatusPlaced || status == BetStatusSettled {
		return nil
	}
	if status == BetStatusVoided {
		return ErrRoundVoided
	}
	if status != BetStatusPending {
		return ErrInvalidTransition
	}
	freezeRef := "racing:freeze:" + bet.ID
	if err := s.wallet.Freeze(ctx, bet.TenantID, bet.UserID, bet.Currency, bet.StakeMinor, freezeRef); err != nil {
		if !compensate {
			// Settle must roll back before any external refund journal is posted.
			// It retries activation in a separate, atomically claimed transaction.
			return err
		}
		if recoveryErr := s.compensateFailedFreeze(ctx, tx, bet, freezeRef); recoveryErr != nil {
			return errors.Join(err, recoveryErr)
		}
		return err
	}
	reader, ok := s.wallet.(gamewallet.RefundReader)
	if !ok {
		return errors.New("racing: wallet cannot reconcile refund journals")
	}
	refunded, err := reader.RefundPosted(ctx, "racing:refund:"+bet.ID)
	if err != nil {
		return err
	}
	if refunded {
		// The refund committed but the compensation claim did not. Never
		// activate a freeze whose money has already been returned.
		tag, err := tx.Exec(ctx, `
			UPDATE racing_bets SET status='voided', refunded_at=now(), freeze_confirmed_at=now()
			WHERE id=$1 AND status='pending'`, bet.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrInvalidTransition
		}
		return ErrRoundVoided
	}
	tag, err := tx.Exec(ctx, `UPDATE racing_bets SET status='placed', freeze_confirmed_at=now() WHERE id=$1 AND status='pending'`, bet.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrInvalidTransition
	}
	return nil
}

func (s *Service) freezePosted(ctx context.Context, reference string) (bool, error) {
	reader, ok := s.wallet.(gamewallet.FreezeReader)
	if !ok {
		return false, errors.New("racing: wallet cannot reconcile freeze journals")
	}
	return reader.FreezePosted(ctx, reference)
}

// compensateFailedFreeze resolves a definitive wallet failure by its committed
// journal. An absent journal needs no money movement; a committed journal must
// be refunded before the rejected bet can stop blocking settlement.
func (s *Service) compensateFailedFreeze(ctx context.Context, tx pgx.Tx, bet Bet, freezeRef string) error {
	// Claim the pending bet before inspecting/refunding its freeze journal. An
	// activation retry takes these same locks and therefore cannot place a bet
	// whose freeze has already been refunded (or refund one just activated).
	tag, err := tx.Exec(ctx, `
		UPDATE racing_bets SET status='voided', refunded_at=now()
		WHERE id=$1 AND status='pending'`, bet.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrInvalidTransition
	}
	posted, err := s.freezePosted(ctx, freezeRef)
	if err != nil {
		return err
	}
	if posted {
		if err := s.wallet.Refund(ctx, bet.TenantID, bet.UserID, bet.Currency, bet.StakeMinor, "racing:refund:"+bet.ID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) GetBet(ctx context.Context, tenantID, userID, betID string) (Bet, error) {
	bet, found, err := scanBet(s.pool.QueryRow(ctx, `
		SELECT `+betColumns+` FROM racing_bets
		WHERE tenant_id=$1 AND user_id=$2 AND id=$3`, tenantID, userID, betID))
	if err != nil {
		return Bet{}, err
	}
	if !found {
		return Bet{}, ErrBetNotFound
	}
	return bet, nil
}

func (s *Service) SettleRound(ctx context.Context, tenantID, roundID string) (SettleStats, error) {
	if s.wallet == nil {
		return SettleStats{}, ErrWalletNotConfigured
	}
	if _, err := s.ownedRound(ctx, tenantID, roundID); err != nil {
		return SettleStats{}, err
	}
	for {
		var stats SettleStats
		var failed *Bet
		err := s.draws.SettleDraw(ctx, tenantID, roundID, func(ctx context.Context, tx pgx.Tx, revealed draw.RevealedDraw) error {
			result, err := parseRaceResult(revealed.Result)
			if err != nil {
				return err
			}
			pending, err := s.betsTx(ctx, tx, tenantID, roundID, "status='pending'")
			if err != nil {
				return err
			}
			for _, bet := range pending {
				// A durable intent is activated after a crash. Definitive wallet
				// failures are compensated and voided instead of blocking the round.
				if err := s.freezeAndActivateTx(ctx, tx, bet, false); err != nil {
					failed = &bet
					return err
				}
			}
			bets, err := s.betsTx(ctx, tx, tenantID, roundID, "status='placed'")
			if err != nil {
				return err
			}
			for _, bet := range bets {
				won, err := result.won(bet.Market, bet.Selection)
				if err != nil {
					return err
				}
				payout := int64(0)
				if won {
					if bet.StakeMinor > math.MaxInt64/bet.OddsBps {
						return errors.New("racing: payout overflow")
					}
					payout = bet.StakeMinor * bet.OddsBps / 10_000
				}
				if err := s.wallet.Settle(ctx, bet.TenantID, bet.UserID, bet.Currency, bet.StakeMinor, payout, "racing:settle:"+bet.ID); err != nil {
					return err
				}
				tag, err := tx.Exec(ctx, `
				UPDATE racing_bets SET status='settled', payout_minor=$3, settled_at=now()
				WHERE id=$1 AND tenant_id=$2 AND status='placed'`, bet.ID, bet.TenantID, payout)
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return ErrInvalidTransition
				}
				stats.Settled++
			}
			return nil
		})
		if failed != nil {
			// The failed settlement has rolled back. Resolve this freeze in its
			// own transaction so a committed refund can never be undone while the
			// bet returns to pending, then replay settlement.
			_, activationErr := s.freezeAndActivate(ctx, *failed)
			current, getErr := s.GetBet(ctx, failed.TenantID, failed.UserID, failed.ID)
			if getErr != nil {
				return SettleStats{}, errors.Join(err, getErr)
			}
			if current.Status == BetStatusPending {
				return SettleStats{}, errors.Join(err, activationErr)
			}
			continue
		}
		if errors.Is(err, draw.ErrInvalidTransition) {
			current, getErr := s.draws.GetDraw(ctx, tenantID, roundID)
			if getErr == nil && current.Status == draw.StatusVoided {
				return SettleStats{}, ErrRoundVoided
			}
		}
		if err != nil {
			return SettleStats{}, err
		}
		return stats, nil
	}
}

func (s *Service) betsTx(ctx context.Context, tx pgx.Tx, tenantID, roundID, statusFilter string) ([]Bet, error) {
	rows, err := tx.Query(ctx, `SELECT `+betColumns+` FROM racing_bets
		WHERE tenant_id=$1 AND round_id=$2 AND `+statusFilter+` ORDER BY id`, tenantID, roundID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bets []Bet
	for rows.Next() {
		bet, found, err := scanBet(rows)
		if err != nil {
			return nil, err
		}
		if found {
			bets = append(bets, bet)
		}
	}
	return bets, rows.Err()
}

func (s *Service) Void(ctx context.Context, tenantID, roundID, reason string) (Round, error) {
	if s.wallet == nil {
		return Round{}, ErrWalletNotConfigured
	}
	current, err := s.ownedRound(ctx, tenantID, roundID)
	if err != nil {
		return Round{}, err
	}
	// Payouts are already committed once the round settled, so voiding it would
	// refund the same stakes a second time.
	if current.Status == draw.StatusSettled {
		return Round{}, ErrInvalidTransition
	}
	store := s.draws.WithRefunder(racingRefunder{pool: s.pool})
	item, err := store.Void(ctx, tenantID, roundID, reason)
	if err != nil {
		return Round{}, err
	}
	if _, err := s.RecoverRefunds(ctx, 100); err != nil {
		return Round{}, err
	}
	return Round{Draw: item}, nil
}

// Bounded work for one scheduler pass. The limits match the Canada28 round
// advance so a single pass can never occupy the scheduler with an unbounded scan.
const (
	advanceLimitDefault = 50
	advanceLimitMax     = 200
	// advanceLadderSteps bounds how many lifecycle moves one round may take in a
	// single pass (close, reveal, settle) plus the reloads a concurrent pass forces.
	advanceLadderSteps = 6
)

// AdvanceStats reports the work performed by one bounded scheduler pass. Field
// names mirror canada28.AdvanceStats so scheduler logs stay comparable across
// games. BetsSettled counts the individual bets settled by this pass across every
// racer and market, and it is the exact money counter when two scheduler instances
// overlap. Settled counts rounds this pass moved to settled itself. A round a
// concurrent writer finished first is credited to Skipped, not Settled, so
// overlapping passes never double-report the same money.
type AdvanceStats struct {
	Scanned     int   `json:"scanned"`
	Closed      int   `json:"closed"`
	Revealed    int   `json:"revealed"`
	Settled     int   `json:"settled"`
	BetsSettled int   `json:"bets_settled"`
	Skipped     int   `json:"skipped"`
	Failed      int   `json:"failed"`
	PayoutMinor int64 `json:"payout_minor"`
}

// AdvanceDueRounds drives a bounded set of existing, already-due racing rounds for
// one tenant toward their terminal state: rounds past betting_closes_at are closed,
// rounds past draw_at are revealed and then settled. It never creates a round and
// never opens betting, so the pass cannot accept a new stake. Rounds still in
// upcoming hold no bets (PlaceBet only accepts bets while betting is open) and stay
// with the round-creation owner.
//
// Settlement stays atomic per round because SettleRound holds the draw row lock
// across the whole bet book: win and place markets for every racer commit together,
// and a second pass finds the round settled and moves nothing, so no racer is ever
// paid twice. Every mutation reuses the lifecycle methods, keeping lock order,
// transaction boundaries, idempotency keys and system attribution identical to the
// request path. A failing round is counted and joined into the returned error while
// the rest of the batch progresses.
//
// The operational switch is intentionally not consulted: an admin game close refuses
// new stakes, but settlement and the refund backlog (RecoverRefunds) must keep
// running so a closed game can never strand player money.
func (s *Service) AdvanceDueRounds(ctx context.Context, tenantID string, limit int) (AdvanceStats, error) {
	var stats AdvanceStats
	if strings.TrimSpace(tenantID) == "" {
		return stats, ErrInvalidInput
	}
	if limit <= 0 {
		limit = advanceLimitDefault
	}
	if limit > advanceLimitMax {
		limit = advanceLimitMax
	}
	// The predicate keeps the shape of the Canada28 sweep so the lifecycle index on
	// (status, betting_closes_at, id) stays usable, and every row is scoped by
	// tenant_id and this game only.
	rows, err := s.pool.Query(ctx, `
		SELECT id FROM draws
		WHERE tenant_id=$1 AND game_id=$2
		  AND ((status = 'betting_open' AND betting_closes_at < now())
		       OR (status IN ('betting_closed','draw_pending','result_published','settling') AND draw_at < now()))
		ORDER BY CASE WHEN status = 'betting_open' THEN betting_closes_at ELSE draw_at END, id
		LIMIT $3`, tenantID, GameID, limit)
	if err != nil {
		return stats, err
	}
	var candidates []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return stats, err
		}
		candidates = append(candidates, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, err
	}
	rows.Close()

	var errs []error
	for _, roundID := range candidates {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			continue
		}
		stats.Scanned++
		// The round may have been settled or voided between the scan and this step,
		// so the current status is re-read before anything moves.
		current, err := s.ownedRound(ctx, tenantID, roundID)
		if err != nil {
			stats.Failed++
			errs = append(errs, fmt.Errorf("racing: advance round %s load: %w", roundID, err))
			continue
		}
		if current.Status == draw.StatusSettled || current.Status == draw.StatusVoided || current.Status == draw.StatusUpcoming {
			stats.Skipped++
			continue
		}
		if err := s.advanceDueRound(ctx, tenantID, roundID, current.Status, &stats); err != nil {
			stats.Failed++
			errs = append(errs, fmt.Errorf("racing: advance round %s: %w", roundID, err))
		}
	}
	return stats, errors.Join(errs...)
}

// advanceDueRound walks one race along the lifecycle ladder, reusing the same
// lifecycle methods the request path uses. A transition refused with
// draw.ErrInvalidTransition normally means another scheduler pass (or a player
// request) moved the round first, so the status is re-read and the ladder resumes
// from the state actually in the table; when nothing moved, the refusal is real and
// reported instead of being swallowed. The whole bet book of a race still moves inside
// the single SettleRound call, so win and place payouts stay atomic per round.
func (s *Service) advanceDueRound(ctx context.Context, tenantID, roundID string, status draw.Status, stats *AdvanceStats) error {
	for step := 0; step < advanceLadderSteps; step++ {
		next, err := s.advanceOneStep(ctx, tenantID, roundID, status, stats)
		if err == nil {
			if next == draw.StatusSettled || next == draw.StatusVoided || next == status {
				return nil
			}
			status = next
			continue
		}
		if !errors.Is(err, draw.ErrInvalidTransition) {
			return err
		}
		current, reloadErr := s.ownedRound(ctx, tenantID, roundID)
		if reloadErr != nil {
			return fmt.Errorf("round.reload: %w", reloadErr)
		}
		if current.Status == draw.StatusSettled || current.Status == draw.StatusVoided {
			// Another writer completed the round while this pass was running; the
			// money is already where it belongs, so this pass claims no credit.
			stats.Skipped++
			return nil
		}
		if current.Status == status {
			return err
		}
		status = current.Status
	}
	return fmt.Errorf("round.advance: %w", draw.ErrInvalidTransition)
}

// advanceOneStep performs the single lifecycle move implied by status and returns the
// status observed afterwards. Terminal states return the status unchanged with no
// error, which ends the ladder.
func (s *Service) advanceOneStep(ctx context.Context, tenantID, roundID string, status draw.Status, stats *AdvanceStats) (draw.Status, error) {
	switch status {
	case draw.StatusBettingOpen:
		round, err := s.CloseBetting(ctx, tenantID, roundID)
		if err != nil {
			return status, fmt.Errorf("round.close: %w", err)
		}
		stats.Closed++
		return round.Status, nil
	case draw.StatusBettingClosed, draw.StatusDrawPending:
		round, err := s.Reveal(ctx, tenantID, roundID)
		if err != nil {
			return status, fmt.Errorf("round.reveal: %w", err)
		}
		stats.Revealed++
		return round.Status, nil
	case draw.StatusResultPublished, draw.StatusSettling:
		settled, err := s.SettleRound(ctx, tenantID, roundID)
		if err != nil {
			return status, fmt.Errorf("round.settle: %w", err)
		}
		stats.Settled++
		stats.BetsSettled += settled.Settled
		payout, err := s.roundPayoutMinor(ctx, tenantID, roundID)
		if err != nil {
			return status, fmt.Errorf("round.payout: %w", err)
		}
		stats.PayoutMinor += payout
		return draw.StatusSettled, nil
	}
	return status, fmt.Errorf("round.advance: %w", draw.ErrInvalidTransition)
}

// roundPayoutMinor totals the payouts committed by one settled round across every
// racer and market. Settlement is atomic per round, so reading the settled bet book
// reports exactly what this pass moved and never double-counts a replay.
func (s *Service) roundPayoutMinor(ctx context.Context, tenantID, roundID string) (int64, error) {
	var payout int64
	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(sum(payout_minor), 0) FROM racing_bets
		WHERE tenant_id=$1 AND round_id=$2 AND status='settled'`, tenantID, roundID).Scan(&payout); err != nil {
		return 0, err
	}
	return payout, nil
}

func (s *Service) RecoverRefunds(ctx context.Context, limit int) (int, error) {
	if s.wallet == nil {
		return 0, ErrWalletNotConfigured
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 1_000 {
		limit = 1_000
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+betColumns+` FROM racing_bets
		WHERE (status='voided' AND refunded_at IS NULL AND freeze_confirmed_at IS NOT NULL)
		   OR (status='pending' AND void_requested_at IS NOT NULL AND freeze_intent_at IS NOT NULL)
		ORDER BY id LIMIT $1`, limit)
	if err != nil {
		return 0, err
	}
	var bets []Bet
	for rows.Next() {
		bet, found, err := scanBet(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		if found {
			bets = append(bets, bet)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	recovered := 0
	var errs []error
	for _, bet := range bets {
		converted, err := s.recoverRefund(ctx, bet)
		if err != nil {
			errs = append(errs, fmt.Errorf("racing: recover refund for bet %s: %w", bet.ID, err))
			continue
		}
		if converted {
			recovered++
		}
	}
	return recovered, errors.Join(errs...)
}

func (s *Service) recoverRefund(ctx context.Context, bet Bet) (bool, error) {
	if bet.Status == BetStatusPending {
		posted, err := s.freezePosted(ctx, "racing:freeze:"+bet.ID)
		if err != nil {
			return false, err
		}
		if posted {
			if err := s.wallet.Refund(ctx, bet.TenantID, bet.UserID, bet.Currency, bet.StakeMinor, "racing:refund:"+bet.ID); err != nil {
				return false, err
			}
		}
		tag, err := s.pool.Exec(ctx, `
			UPDATE racing_bets SET status='voided', refunded_at=now()
			WHERE id=$1 AND status='pending' AND void_requested_at IS NOT NULL`, bet.ID)
		if err != nil {
			return false, err
		}
		return tag.RowsAffected() > 0, nil
	}
	if err := s.wallet.Refund(ctx, bet.TenantID, bet.UserID, bet.Currency, bet.StakeMinor, "racing:refund:"+bet.ID); err != nil {
		return false, err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE racing_bets SET refunded_at=now() WHERE id=$1 AND refunded_at IS NULL`, bet.ID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

type racingRefunder struct {
	pool *pgxpool.Pool
}

func (r racingRefunder) RefundDraw(ctx context.Context, tx pgx.Tx, item draw.Draw, reason string) error {
	var settled int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM racing_bets WHERE tenant_id=$1 AND round_id=$2 AND status='settled'`, item.TenantID, item.ID).Scan(&settled); err != nil {
		return err
	}
	if settled > 0 {
		return ErrInvalidTransition
	}
	_, err := tx.Exec(ctx, `
		UPDATE racing_bets
		SET status='voided', refunded_at=NULL,
		    void_requested_at=CASE WHEN status='pending' THEN now() ELSE void_requested_at END
		WHERE tenant_id=$1 AND round_id=$2 AND status='placed'`, item.TenantID, item.ID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE racing_bets
		SET status='voided', refunded_at=now()
		WHERE tenant_id=$1 AND round_id=$2 AND status='pending' AND freeze_intent_at IS NULL`, item.TenantID, item.ID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE racing_bets SET void_requested_at=now()
		WHERE tenant_id=$1 AND round_id=$2 AND status='pending' AND freeze_intent_at IS NOT NULL`, item.TenantID, item.ID)
	return err
}

const betColumns = `id, tenant_id, user_id, round_id, currency, stake_minor, market, selection,
	odds_bps, status, payout_minor, created_at, settled_at, refunded_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanBet(row rowScanner) (Bet, bool, error) {
	var bet Bet
	var settled, refunded *time.Time
	err := row.Scan(&bet.ID, &bet.TenantID, &bet.UserID, &bet.RoundID, &bet.Currency, &bet.StakeMinor,
		&bet.Market, &bet.Selection, &bet.OddsBps, &bet.Status, &bet.PayoutMinor, &bet.CreatedAt, &settled, &refunded)
	if errors.Is(err, pgx.ErrNoRows) {
		return Bet{}, false, nil
	}
	if err != nil {
		return Bet{}, false, err
	}
	bet.SettledAt = settled
	bet.RefundedAt = refunded
	return bet, true, nil
}

func (b Bet) matches(req BetRequest) bool {
	return b.UserID == req.UserID && b.RoundID == req.RoundID && b.Currency == req.Currency &&
		b.StakeMinor == req.StakeMinor && b.Market == req.Market && b.Selection == req.Selection
}

func (r RaceResult) odds(market, selection string) (int64, error) {
	for _, racer := range r.Racers {
		if racer.ID != selection {
			continue
		}
		switch market {
		case MarketWin:
			return racer.WinOddsBps, nil
		case MarketPlace:
			return racer.PlaceOddsBps, nil
		default:
			return 0, ErrInvalidInput
		}
	}
	return 0, ErrInvalidInput
}

func (r RaceResult) won(market, selection string) (bool, error) {
	for _, racer := range r.Racers {
		if racer.ID != selection {
			continue
		}
		switch market {
		case MarketWin:
			return racer.Position == 1, nil
		case MarketPlace:
			return racer.Position <= PlaceCount, nil
		default:
			return false, ErrInvalidInput
		}
	}
	return false, ErrInvalidInput
}

func validateRoundInput(input CreateRoundInput) error {
	if strings.TrimSpace(input.ID) == "" || strings.TrimSpace(input.TenantID) == "" || strings.TrimSpace(input.TableID) == "" ||
		input.PeriodNo <= 0 || input.RoundNo <= 0 || input.RacerCount < 6 || input.RacerCount > 8 ||
		input.BettingOpensAt.IsZero() || input.BettingClosesAt.IsZero() || input.DrawAt.IsZero() ||
		input.BettingClosesAt.Before(input.BettingOpensAt) || input.DrawAt.Before(input.BettingClosesAt) {
		return ErrInvalidInput
	}
	return nil
}

func validateBetRequest(req BetRequest) error {
	if strings.TrimSpace(req.TenantID) == "" || strings.TrimSpace(req.UserID) == "" || strings.TrimSpace(req.RoundID) == "" ||
		strings.TrimSpace(req.Currency) == "" || strings.TrimSpace(req.IdempotencyKey) == "" || req.StakeMinor <= 0 ||
		(req.Market != MarketWin && req.Market != MarketPlace) || strings.TrimSpace(req.Selection) == "" {
		return ErrInvalidInput
	}
	return nil
}

func parseRaceResult(raw string) (RaceResult, error) {
	var result RaceResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		return RaceResult{}, ErrInvalidTransition
	}
	if err := validateRaceResult(result); err != nil {
		return RaceResult{}, ErrInvalidTransition
	}
	return result, nil
}

func validateRaceResult(result RaceResult) error {
	if len(result.Racers) < 6 || len(result.Racers) > 8 {
		return ErrInvalidInput
	}
	positions := make(map[int]bool, len(result.Racers))
	ids := make(map[string]bool, len(result.Racers))
	var winUnits, placeUnits int64
	for _, racer := range result.Racers {
		if racer.ID == "" || ids[racer.ID] || racer.Weight <= 0 || racer.Speed <= 0 || racer.Position < 1 || racer.Position > len(result.Racers) ||
			positions[racer.Position] || racer.WinOddsBps <= 0 || racer.PlaceOddsBps <= 0 ||
			racer.WinProbabilityUnits <= 0 || racer.PlaceProbabilityUnits < racer.WinProbabilityUnits || racer.PlaceProbabilityUnits > probabilityUnitTotal {
			return ErrInvalidInput
		}
		ids[racer.ID] = true
		positions[racer.Position] = true
		winUnits += racer.WinProbabilityUnits
		placeUnits += racer.PlaceProbabilityUnits
	}
	if winUnits != probabilityUnitTotal || placeUnits != PlaceCount*probabilityUnitTotal {
		return ErrInvalidInput
	}
	return nil
}
