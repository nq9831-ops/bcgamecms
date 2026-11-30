// Package aviator implements the server-sealed crash game lifecycle.
package aviator

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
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
	GameID = "aviator"

	BetStatusPending   = "pending"
	BetStatusPlaced    = "placed"
	BetStatusCashedOut = "cashed_out"
	BetStatusSettled   = "settled"
	BetStatusVoided    = "voided"
)

var (
	ErrInvalidInput        = errors.New("aviator: invalid input")
	ErrRoundNotFound       = errors.New("aviator: round not found")
	ErrBetNotFound         = errors.New("aviator: bet not found")
	ErrBettingClosed       = errors.New("aviator: betting is closed")
	ErrRoundCrashed        = errors.New("aviator: round has already crashed")
	ErrRoundVoided         = errors.New("aviator: round is voided")
	ErrInvalidTransition   = errors.New("aviator: invalid state transition")
	ErrIdempotencyConflict = errors.New("aviator: idempotency key reused with a different bet")
	ErrIncompleteBet       = errors.New("aviator: round has an incomplete bet")
	ErrWalletNotConfigured = errors.New("aviator: wallet is not configured")
	// ErrGameCatalogNotConfigured keeps the betting switch fail closed: without
	// a catalog the backend cannot prove a game is still turned on.
	ErrGameCatalogNotConfigured = errors.New("aviator: game catalog is not configured")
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
	BettingOpensAt  time.Time `json:"betting_opens_at"`
	BettingClosesAt time.Time `json:"betting_closes_at"`
	DrawAt          time.Time `json:"draw_at"`
}

type Round struct {
	draw.Draw
	CrashPointBps *int64 `json:"crash_point_bps,omitempty"`
}

type BetRequest struct {
	TenantID       string `json:"tenant_id"`
	UserID         string `json:"user_id"`
	RoundID        string `json:"round_id"`
	Currency       string `json:"currency"`
	StakeMinor     int64  `json:"stake_minor"`
	IdempotencyKey string `json:"idempotency_key"`
}

type Bet struct {
	ID                   string     `json:"id"`
	TenantID             string     `json:"tenant_id"`
	UserID               string     `json:"user_id"`
	RoundID              string     `json:"round_id"`
	Currency             string     `json:"currency"`
	StakeMinor           int64      `json:"stake_minor"`
	Status               string     `json:"status"`
	CashoutMultiplierBps int64      `json:"cashout_multiplier_bps,omitempty"`
	PayoutMinor          int64      `json:"payout_minor"`
	CreatedAt            time.Time  `json:"created_at"`
	CashedOutAt          *time.Time `json:"cashed_out_at,omitempty"`
	SettledAt            *time.Time `json:"settled_at,omitempty"`
	RefundedAt           *time.Time `json:"refunded_at,omitempty"`
}

type SettleStats struct {
	Settled int `json:"settled"`
}

type crashResult struct {
	CrashPointBps int64 `json:"crash_point_bps"`
}

func NewService(pool *pgxpool.Pool, draws *draw.Store, wallet Wallet, opts ...Option) (*Service, error) {
	return NewServiceWithRandom(pool, draws, wallet, rand.Reader, opts...)
}

// NewServiceWithRandom is the deterministic test seam. Production callers use
// NewService, which always uses crypto/rand.Reader.
func NewServiceWithRandom(pool *pgxpool.Pool, draws *draw.Store, wallet Wallet, random io.Reader, opts ...Option) (*Service, error) {
	if pool == nil || draws == nil {
		return nil, errors.New("aviator: pool and draw store are required")
	}
	if random == nil {
		return nil, errors.New("aviator: random source is required")
	}
	service := &Service{pool: pool, draws: draws, wallet: wallet, random: random}
	for _, opt := range opts {
		opt(service)
	}
	return service, nil
}

// GenerateCrashPoint samples the sealed crash multiplier in basis points. One
// percent of the sample space is the instant 1.00x atom; above it the point is
// the two-decimal inverse CDF of P(M >= m) = 99/(m-1), capped at 99.00x. A 53-bit
// window keeps every step exact in uint64, so no modulo bias or float rounding
// can move a boundary.
func GenerateCrashPoint(random io.Reader) (int64, error) {
	if random == nil {
		return 0, ErrInvalidInput
	}
	var raw [8]byte
	if _, err := io.ReadFull(random, raw[:]); err != nil {
		return 0, fmt.Errorf("aviator: sample crash point: %w", err)
	}
	value := binary.BigEndian.Uint64(raw[:]) >> 11
	if value < (uint64(1)<<53)/100 {
		return 10_000, nil
	}
	// 99 * 2^54 / (2*value + 1) is the inverse CDF evaluated at the midpoint of
	// the sampled bucket, so no boundary depends on float rounding.
	const numerator = uint64(99) << 54
	denominator := value*2 + 1
	cents := numerator / denominator
	if numerator%denominator != 0 {
		cents++
	}
	if cents > 9_900 {
		cents = 9_900
	}
	if cents < 100 {
		cents = 100
	}
	return int64(cents) * 100, nil
}

func (s *Service) CreateRound(ctx context.Context, input CreateRoundInput) (Round, error) {
	if err := validateRoundInput(input); err != nil {
		return Round{}, err
	}
	if existing, err := s.existingRound(ctx, input); err != nil {
		return Round{}, err
	} else if existing.Status != "" {
		return s.openRound(ctx, existing)
	}
	point, err := GenerateCrashPoint(s.random)
	if err != nil {
		return Round{}, err
	}
	payload, err := json.Marshal(crashResult{CrashPointBps: point})
	if err != nil {
		return Round{}, fmt.Errorf("aviator: encode result: %w", err)
	}
	created, err := s.draws.CreateDraw(ctx, draw.CreateDrawInput{
		ID: input.ID, TenantID: input.TenantID, GameID: GameID, TableID: input.TableID,
		PeriodNo: input.PeriodNo, RoundNo: input.RoundNo, Result: string(payload),
		BettingOpensAt: input.BettingOpensAt, BettingClosesAt: input.BettingClosesAt, DrawAt: input.DrawAt,
		BeforeCommit: func(tx pgx.Tx) error {
			_, err := s.draws.OpenTx(ctx, tx, input.TenantID, input.ID)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		},
	})
	if err != nil {
		// A concurrent creator wins by identity, not by error: re-read and reuse
		// its row so a retried round never becomes a permanent failure.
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

// ownedRound resolves a draw only when it belongs to this game, so a racing or
// baccarat draw id can never be settled, voided or bet on as an aviator round.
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
	point, err := parseCrashResult(revealed.Result)
	if err != nil {
		return Round{}, err
	}
	round.Draw = revealed.Draw
	round.CrashPointBps = &point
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
	point, err := parseCrashResult(revealed.Result)
	if err != nil {
		return Round{}, err
	}
	return Round{Draw: revealed.Draw, CrashPointBps: &point}, nil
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
		SELECT `+betColumns+` FROM aviator_bets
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
			if _, err := tx.Exec(ctx, `UPDATE aviator_bets SET void_requested_at=now() WHERE id=$1 AND status='pending'`, existing.ID); err != nil {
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
	// Only new stakes consult the switch: Cashout, SettleRound, and Void stay
	// available so a game closed mid-flight never strands a placed payout. The
	// catalog row lock taken inside this transaction serializes the decision with
	// an operator toggle, so a bet is never accepted against a stale switch.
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
	bet := Bet{
		ID: ulid.Make().String(), TenantID: req.TenantID, UserID: req.UserID, RoundID: req.RoundID,
		Currency: req.Currency, StakeMinor: req.StakeMinor, Status: BetStatusPending, CreatedAt: now,
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO aviator_bets (id, tenant_id, user_id, round_id, currency, stake_minor, idempotency_key, status, freeze_intent_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,now())`,
		bet.ID, bet.TenantID, bet.UserID, bet.RoundID, bet.Currency, bet.StakeMinor, req.IdempotencyKey, bet.Status); err != nil {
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
		if statusErr := tx.QueryRow(ctx, `SELECT status FROM aviator_bets WHERE id=$1`, bet.ID).Scan(&status); statusErr != nil {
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
	if err := tx.QueryRow(ctx, `SELECT status FROM aviator_bets WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, bet.ID, bet.TenantID).Scan(&status); err != nil {
		return err
	}
	if status == BetStatusPlaced || status == BetStatusCashedOut || status == BetStatusSettled {
		return nil
	}
	if status == BetStatusVoided {
		return ErrRoundVoided
	}
	if status != BetStatusPending {
		return ErrInvalidTransition
	}
	freezeRef := "aviator:freeze:" + bet.ID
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
		return errors.New("aviator: wallet cannot reconcile refund journals")
	}
	refunded, err := reader.RefundPosted(ctx, "aviator:refund:"+bet.ID)
	if err != nil {
		return err
	}
	if refunded {
		// The refund committed but the compensation claim did not. Never
		// activate a freeze whose money has already been returned.
		tag, err := tx.Exec(ctx, `
			UPDATE aviator_bets SET status='voided', refunded_at=now(), freeze_confirmed_at=now()
			WHERE id=$1 AND status='pending'`, bet.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrInvalidTransition
		}
		return ErrRoundVoided
	}
	tag, err := tx.Exec(ctx, `UPDATE aviator_bets SET status='placed', freeze_confirmed_at=now() WHERE id=$1 AND status='pending'`, bet.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrInvalidTransition
	}
	return nil
}

func (s *Service) Cashout(ctx context.Context, tenantID, userID, betID string) (Bet, error) {
	if tenantID == "" || userID == "" || betID == "" {
		return Bet{}, ErrInvalidInput
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Bet{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL draw.vault_access='on'`); err != nil {
		return Bet{}, err
	}
	var roundID string
	if err := tx.QueryRow(ctx, `
		SELECT round_id FROM aviator_bets
		WHERE tenant_id=$1 AND user_id=$2 AND id=$3`, tenantID, userID, betID).Scan(&roundID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Bet{}, ErrBetNotFound
		}
		return Bet{}, err
	}
	var status draw.Status
	var gameID string
	var opensAt, closesAt, now time.Time
	var rawResult string
	if err := tx.QueryRow(ctx, `
		SELECT d.status, d.game_id, d.betting_opens_at, d.betting_closes_at, r.result
		FROM draws d JOIN draw_results r ON r.draw_id=d.id
		WHERE d.tenant_id=$1 AND d.id=$2 FOR UPDATE OF d`, tenantID, roundID).
		Scan(&status, &gameID, &opensAt, &closesAt, &rawResult); err != nil {
		return Bet{}, err
	}
	// Read the clock after the draw lock is held so a cashout queued behind a
	// long lock wait is scored at the instant it actually gets through.
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return Bet{}, err
	}
	if gameID != GameID {
		return Bet{}, ErrBetNotFound
	}
	bet, found, err := scanBet(tx.QueryRow(ctx, `
		SELECT `+betColumns+` FROM aviator_bets
		WHERE tenant_id=$1 AND user_id=$2 AND id=$3 FOR UPDATE`, tenantID, userID, betID))
	if err != nil {
		return Bet{}, err
	}
	if !found {
		return Bet{}, ErrBetNotFound
	}
	if bet.Status == BetStatusCashedOut || bet.Status == BetStatusSettled {
		return bet, tx.Commit(ctx)
	}
	if bet.Status == BetStatusVoided {
		return Bet{}, ErrRoundVoided
	}
	if bet.Status != BetStatusPlaced {
		return Bet{}, ErrInvalidTransition
	}
	if status == draw.StatusVoided {
		return Bet{}, ErrRoundVoided
	}
	if status != draw.StatusBettingOpen || !now.Before(closesAt) {
		return Bet{}, ErrBettingClosed
	}
	crashPoint, err := parseCrashResult(rawResult)
	if err != nil {
		return Bet{}, err
	}
	multiplier := 10_000 + now.Sub(opensAt).Milliseconds()
	if multiplier < 10_000 {
		multiplier = 10_000
	}
	if multiplier >= crashPoint {
		return Bet{}, ErrRoundCrashed
	}
	if bet.StakeMinor > math.MaxInt64/multiplier {
		return Bet{}, errors.New("aviator: cashout payout overflow")
	}
	payout := bet.StakeMinor * multiplier / 10_000
	if _, err := tx.Exec(ctx, `
		UPDATE aviator_bets SET status='cashed_out', cashout_multiplier_bps=$2, payout_minor=$3, cashed_out_at=now()
		WHERE id=$1 AND status='placed'`, bet.ID, multiplier, payout); err != nil {
		return Bet{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Bet{}, err
	}
	return s.GetBet(ctx, tenantID, userID, betID)
}

func (s *Service) freezePosted(ctx context.Context, reference string) (bool, error) {
	reader, ok := s.wallet.(gamewallet.FreezeReader)
	if !ok {
		return false, errors.New("aviator: wallet cannot reconcile freeze journals")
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
		UPDATE aviator_bets SET status='voided', refunded_at=now()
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
		if err := s.wallet.Refund(ctx, bet.TenantID, bet.UserID, bet.Currency, bet.StakeMinor, "aviator:refund:"+bet.ID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) GetBet(ctx context.Context, tenantID, userID, betID string) (Bet, error) {
	bet, found, err := scanBet(s.pool.QueryRow(ctx, `
		SELECT `+betColumns+` FROM aviator_bets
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
			if _, err := parseCrashResult(revealed.Result); err != nil {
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
			bets, err := s.betsTx(ctx, tx, tenantID, roundID, "status IN ('placed','cashed_out')")
			if err != nil {
				return err
			}
			for _, bet := range bets {
				if err := s.wallet.Settle(ctx, bet.TenantID, bet.UserID, bet.Currency, bet.StakeMinor, bet.PayoutMinor, "aviator:settle:"+bet.ID); err != nil {
					return err
				}
				tag, err := tx.Exec(ctx, `
				UPDATE aviator_bets SET status='settled', settled_at=now()
				WHERE id=$1 AND tenant_id=$2 AND status IN ('placed','cashed_out')`, bet.ID, bet.TenantID)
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
	rows, err := tx.Query(ctx, `SELECT `+betColumns+` FROM aviator_bets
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
	store := s.draws.WithRefunder(aviatorRefunder{pool: s.pool})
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
// games. BetsSettled counts the individual bets whose payout or loss was committed
// by this pass, because one aviator round settles a whole bet book; it is the exact
// money counter when two scheduler instances overlap. Settled counts rounds this pass
// moved to settled itself. A round a concurrent writer finished first is credited to
// Skipped, not Settled, so overlapping passes never double-report the same money.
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

// AdvanceDueRounds drives a bounded set of existing, already-due aviator rounds
// for one tenant toward their terminal state: rounds past betting_closes_at are
// closed, rounds past draw_at are revealed and then settled. It never creates a
// round and never opens betting, so the pass cannot accept a new stake. Rounds
// still in upcoming hold no bets (PlaceBet only accepts bets while betting is
// open) and stay with the round-creation owner.
//
// Every mutation goes through the regular lifecycle methods, so lock order,
// transaction boundaries, idempotency keys and system attribution stay exactly as
// in the request path, and a repeated pass settles each round's whole bet book at
// most once. A failing round is counted and joined into the returned error while
// the remaining rounds still progress; stats report the work that completed.
//
// The operational switch is intentionally not consulted: an admin game close
// refuses new stakes, but settlement and the refund backlog (RecoverRefunds) must
// keep running so a closed game can never strand player money.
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
	// The predicate keeps the shape of the Canada28 sweep so the lifecycle index
	// on (status, betting_closes_at, id) stays usable, and every row is scoped by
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
		// The round may have been settled or voided between the scan and this
		// step, so the current status is re-read before anything moves.
		current, err := s.ownedRound(ctx, tenantID, roundID)
		if err != nil {
			stats.Failed++
			errs = append(errs, fmt.Errorf("aviator: advance round %s load: %w", roundID, err))
			continue
		}
		if current.Status == draw.StatusSettled || current.Status == draw.StatusVoided || current.Status == draw.StatusUpcoming {
			stats.Skipped++
			continue
		}
		if err := s.advanceDueRound(ctx, tenantID, roundID, current.Status, &stats); err != nil {
			stats.Failed++
			errs = append(errs, fmt.Errorf("aviator: advance round %s: %w", roundID, err))
		}
	}
	return stats, errors.Join(errs...)
}

// advanceDueRound walks one round along the lifecycle ladder, reusing the same
// lifecycle methods the request path uses. A transition refused with
// draw.ErrInvalidTransition normally means another scheduler pass (or a player
// request) moved the round first, so the status is re-read and the ladder resumes
// from the state actually in the table; when nothing moved, the refusal is real and
// reported instead of being swallowed.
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

// roundPayoutMinor totals the payouts committed by one settled round. Settling is
// atomic per round, so reading the settled bet book reports exactly what this pass
// moved and never double-counts a replay.
func (s *Service) roundPayoutMinor(ctx context.Context, tenantID, roundID string) (int64, error) {
	var payout int64
	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(sum(payout_minor), 0) FROM aviator_bets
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
		SELECT `+betColumns+` FROM aviator_bets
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
			errs = append(errs, fmt.Errorf("aviator: recover refund for bet %s: %w", bet.ID, err))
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
		posted, err := s.freezePosted(ctx, "aviator:freeze:"+bet.ID)
		if err != nil {
			return false, err
		}
		if posted {
			if err := s.wallet.Refund(ctx, bet.TenantID, bet.UserID, bet.Currency, bet.StakeMinor, "aviator:refund:"+bet.ID); err != nil {
				return false, err
			}
		}
		tag, err := s.pool.Exec(ctx, `
			UPDATE aviator_bets SET status='voided', refunded_at=now()
			WHERE id=$1 AND status='pending' AND void_requested_at IS NOT NULL`, bet.ID)
		if err != nil {
			return false, err
		}
		return tag.RowsAffected() > 0, nil
	}
	if err := s.wallet.Refund(ctx, bet.TenantID, bet.UserID, bet.Currency, bet.StakeMinor, "aviator:refund:"+bet.ID); err != nil {
		return false, err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE aviator_bets SET refunded_at=now() WHERE id=$1 AND refunded_at IS NULL`, bet.ID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

type aviatorRefunder struct {
	pool *pgxpool.Pool
}

func (r aviatorRefunder) RefundDraw(ctx context.Context, tx pgx.Tx, item draw.Draw, reason string) error {
	var settled int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM aviator_bets WHERE tenant_id=$1 AND round_id=$2 AND status='settled'`, item.TenantID, item.ID).Scan(&settled); err != nil {
		return err
	}
	if settled > 0 {
		return ErrInvalidTransition
	}
	_, err := tx.Exec(ctx, `
		UPDATE aviator_bets
		SET status='voided', refunded_at=NULL,
		    void_requested_at=CASE WHEN status='pending' THEN now() ELSE void_requested_at END
		WHERE tenant_id=$1 AND round_id=$2 AND status IN ('placed','cashed_out')`, item.TenantID, item.ID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE aviator_bets
		SET status='voided', refunded_at=now()
		WHERE tenant_id=$1 AND round_id=$2 AND status='pending' AND freeze_intent_at IS NULL`, item.TenantID, item.ID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE aviator_bets SET void_requested_at=now()
		WHERE tenant_id=$1 AND round_id=$2 AND status='pending' AND freeze_intent_at IS NOT NULL`, item.TenantID, item.ID)
	return err
}

const betColumns = `id, tenant_id, user_id, round_id, currency, stake_minor, status,
	COALESCE(cashout_multiplier_bps, 0), payout_minor, created_at, cashed_out_at, settled_at, refunded_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanBet(row rowScanner) (Bet, bool, error) {
	var bet Bet
	var cashedOut, settled, refunded *time.Time
	err := row.Scan(&bet.ID, &bet.TenantID, &bet.UserID, &bet.RoundID, &bet.Currency, &bet.StakeMinor,
		&bet.Status, &bet.CashoutMultiplierBps, &bet.PayoutMinor, &bet.CreatedAt, &cashedOut, &settled, &refunded)
	if errors.Is(err, pgx.ErrNoRows) {
		return Bet{}, false, nil
	}
	if err != nil {
		return Bet{}, false, err
	}
	bet.CashedOutAt = cashedOut
	bet.SettledAt = settled
	bet.RefundedAt = refunded
	return bet, true, nil
}

func (b Bet) matches(req BetRequest) bool {
	return b.UserID == req.UserID && b.RoundID == req.RoundID && b.Currency == req.Currency && b.StakeMinor == req.StakeMinor
}

func validateRoundInput(input CreateRoundInput) error {
	if strings.TrimSpace(input.ID) == "" || strings.TrimSpace(input.TenantID) == "" || strings.TrimSpace(input.TableID) == "" ||
		input.PeriodNo <= 0 || input.RoundNo <= 0 || input.BettingOpensAt.IsZero() || input.BettingClosesAt.IsZero() || input.DrawAt.IsZero() ||
		input.BettingClosesAt.Before(input.BettingOpensAt) || input.DrawAt.Before(input.BettingClosesAt) {
		return ErrInvalidInput
	}
	return nil
}

func validateBetRequest(req BetRequest) error {
	if strings.TrimSpace(req.TenantID) == "" || strings.TrimSpace(req.UserID) == "" || strings.TrimSpace(req.RoundID) == "" ||
		strings.TrimSpace(req.Currency) == "" || strings.TrimSpace(req.IdempotencyKey) == "" || req.StakeMinor <= 0 {
		return ErrInvalidInput
	}
	return nil
}

func parseCrashResult(raw string) (int64, error) {
	var result crashResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil || result.CrashPointBps < 10_000 {
		return 0, ErrInvalidTransition
	}
	return result.CrashPointBps, nil
}
