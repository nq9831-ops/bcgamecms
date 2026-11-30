package canada28

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"bcgame/internal/draw"
	"bcgame/internal/game"
	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Service struct {
	pool      *pgxpool.Pool
	lockPool  *pgxpool.Pool
	lockErr   error
	games     *game.Store
	ledger    *ledger.Store
	draws     *draw.Store
	random    io.Reader
	betPolicy BetPolicy
}

// BetPolicy gates new bets. The responsible-gambling service satisfies it; it
// runs after idempotent replay resolution and before any odds or ledger work,
// so a same-key retry returns the original bet even if a limit was added since.
type BetPolicy interface {
	CheckBet(ctx context.Context, tenantID, userID, currency string, stakeMinor int64) error
}

type Option func(*Service)

type queryRower interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func trustedActor(actors []string) (string, error) {
	if len(actors) == 0 {
		return "system", nil
	}
	actor := strings.TrimSpace(actors[0])
	if actor == "" {
		return "", errors.New("canada28: audit actor is required")
	}
	return actor, nil
}

func (s *Service) appendAudit(ctx context.Context, q queryRower, actor, tenantID, action, ref string, before, after any) error {
	beforeJSON, err := json.Marshal(before)
	if err != nil {
		return fmt.Errorf("canada28: encode audit before: %w", err)
	}
	afterJSON, err := json.Marshal(after)
	if err != nil {
		return fmt.Errorf("canada28: encode audit after: %w", err)
	}
	if _, err := q.Exec(ctx, `INSERT INTO canada28_admin_audits (actor,tenant_id,action,ref,before_json,after_json) VALUES ($1,$2,$3,$4,$5::jsonb,$6::jsonb)`, actor, tenantID, action, ref, string(beforeJSON), string(afterJSON)); err != nil {
		return fmt.Errorf("canada28: append %s audit: %w", action, err)
	}
	return nil
}

func WithRandom(random io.Reader) Option {
	return func(s *Service) {
		if random != nil {
			s.random = random
		}
	}
}

// WithBetPolicy installs the responsible-gambling gate used by PlaceBet.
func WithBetPolicy(policy BetPolicy) Option {
	return func(s *Service) { s.betPolicy = policy }
}

func NewService(pool *pgxpool.Pool, games *game.Store, lg *ledger.Store, options ...Option) *Service {
	if pool == nil {
		panic("canada28: nil pool")
	}
	lockPool, lockErr := pgxpool.NewWithConfig(context.Background(), pool.Config().Copy())
	s := &Service{pool: pool, lockPool: lockPool, lockErr: lockErr, games: games, ledger: lg, random: rand.Reader}
	s.draws, _ = draw.NewStore(pool)
	s.draws = s.draws.WithRefunder(s)
	for _, option := range options {
		option(s)
	}
	return s
}

func (s *Service) Close() {
	if s.lockPool != nil {
		s.lockPool.Close()
	}
}

// Period is the safe admin/player projection. Result fields are emitted only
// after the shared vault reveal; seeds and nonce are never emitted.
type Period struct {
	draw.Draw
	Digits Digits `json:"-"`
	Result int    `json:"-"`
}

func (p Period) MarshalJSON() ([]byte, error) {
	type alias Period
	base, err := json.Marshal(alias(p))
	if err != nil {
		return nil, err
	}
	if p.Status != draw.StatusResultPublished && p.Status != draw.StatusSettling && p.Status != draw.StatusSettled {
		return base, nil
	}
	var object map[string]any
	if err := json.Unmarshal(base, &object); err != nil {
		return nil, err
	}
	object["digits"] = p.Digits
	object["result"] = p.Result
	return json.Marshal(object)
}

type RevealedPeriod struct {
	Period
	Digits     Digits `json:"digits"`
	Result     int    `json:"result"`
	ServerSeed string `json:"server_seed"`
	Nonce      string `json:"nonce"`
}

func (p RevealedPeriod) MarshalJSON() ([]byte, error) {
	base, err := json.Marshal(p.Period)
	if err != nil {
		return nil, err
	}
	var object map[string]any
	if err := json.Unmarshal(base, &object); err != nil {
		return nil, err
	}
	object["digits"] = p.Digits
	object["result"] = p.Result
	object["server_seed"] = p.ServerSeed
	object["nonce"] = p.Nonce
	return json.Marshal(object)
}

type CreatePeriodInput struct {
	TenantID        string    `json:"tenant_id"`
	RoundID         string    `json:"round_id"`
	TableID         string    `json:"table_id"`
	PeriodNo        int64     `json:"period_no"`
	BettingOpensAt  time.Time `json:"betting_opens_at"`
	BettingClosesAt time.Time `json:"betting_closes_at"`
	DrawAt          time.Time `json:"draw_at"`
}

type PlaceBetInput struct {
	TenantID       string `json:"tenant_id"`
	UserID         string `json:"user_id"`
	PeriodID       string `json:"period_id"`
	Currency       string `json:"currency"`
	Selection      string `json:"selection"`
	StakeMinor     int64  `json:"stake_minor"`
	IdempotencyKey string `json:"idempotency_key"`
}

type Bet struct {
	BetID          string    `json:"bet_id"`
	TenantID       string    `json:"tenant_id"`
	UserID         string    `json:"user_id"`
	PeriodID       string    `json:"period_id"`
	Selection      string    `json:"selection"`
	StakeMinor     int64     `json:"stake_minor"`
	Currency       string    `json:"currency"`
	OddsVersion    int64     `json:"odds_version"`
	MultiplierBps  int64     `json:"multiplier_bps"`
	Status         int16     `json:"status"`
	PayoutMinor    int64     `json:"payout_minor"`
	IdempotencyKey string    `json:"idempotency_key"`
	PlacedAt       time.Time `json:"placed_at"`
}

type SettleStats struct {
	Scanned     int   `json:"scanned"`
	Settled     int   `json:"settled"`
	PayoutMinor int64 `json:"payout_minor"`
}

// AdvanceStats reports the work performed by one bounded scheduler pass.
type AdvanceStats struct {
	Scanned     int   `json:"scanned"`
	Closed      int   `json:"closed"`
	Revealed    int   `json:"revealed"`
	Settled     int   `json:"settled"`
	Skipped     int   `json:"skipped"`
	Failed      int   `json:"failed"`
	PayoutMinor int64 `json:"payout_minor"`
}

func (s *Service) SaveOdds(ctx context.Context, tenantID string, odds Odds, actors ...string) (VersionedOdds, error) {
	if strings.TrimSpace(tenantID) == "" {
		return VersionedOdds{}, ErrInvalidOdds
	}
	if err := odds.Validate(); err != nil {
		return VersionedOdds{}, err
	}
	actor, err := trustedActor(actors)
	if err != nil {
		return VersionedOdds{}, err
	}
	conn, err := s.acquireLock(ctx)
	if err != nil {
		return VersionedOdds{}, err
	}
	defer conn.Release()
	key := "canada28:odds:" + tenantID
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1,0))`, key); err != nil {
		return VersionedOdds{}, err
	}
	defer func() {
		unlockCtx, cancel := advisoryUnlockContext(ctx)
		_, _ = conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1,0))`, key)
		cancel()
	}()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return VersionedOdds{}, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(version),0)+1 FROM canada28_odds WHERE tenant_id=$1`, tenantID).Scan(&version); err != nil {
		return VersionedOdds{}, err
	}
	var before any
	if err := tx.QueryRow(ctx, `SELECT jsonb_build_object('version',version,'odds',config_json,'config_hash',config_hash) FROM canada28_odds WHERE tenant_id=$1 ORDER BY version DESC LIMIT 1`, tenantID).Scan(&before); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return VersionedOdds{}, err
	}
	raw, _ := json.Marshal(odds)
	saved := VersionedOdds{TenantID: tenantID, Version: version, ConfigHash: odds.ConfigHash(), Odds: odds}
	if _, err := tx.Exec(ctx, `INSERT INTO canada28_odds (tenant_id,version,config_json,config_hash) VALUES ($1,$2,$3::jsonb,$4)`, tenantID, version, string(raw), saved.ConfigHash); err != nil {
		return VersionedOdds{}, err
	}
	if err := s.appendAudit(ctx, tx, actor, tenantID, "odds.update", tenantID, before, saved); err != nil {
		return VersionedOdds{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return VersionedOdds{}, err
	}
	return saved, nil
}

func (s *Service) ActiveOdds(ctx context.Context, tenantID string) (VersionedOdds, error) {
	var saved VersionedOdds
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT version,config_hash,config_json FROM canada28_odds WHERE tenant_id=$1 ORDER BY version DESC LIMIT 1`, tenantID).Scan(&saved.Version, &saved.ConfigHash, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return VersionedOdds{}, ErrOddsNotFound
	}
	if err != nil {
		return VersionedOdds{}, err
	}
	saved.TenantID = tenantID
	if err := json.Unmarshal(raw, &saved.Odds); err != nil {
		return VersionedOdds{}, err
	}
	if err := saved.Odds.Validate(); err != nil || !verifyOddsHash(saved.Odds, saved.ConfigHash) {
		return VersionedOdds{}, ErrInvalidOdds
	}
	return saved, nil
}

func (s *Service) OddsVersion(ctx context.Context, tenantID string, version int64) (VersionedOdds, error) {
	var saved VersionedOdds
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT version,config_hash,config_json FROM canada28_odds WHERE tenant_id=$1 AND version=$2`, tenantID, version).Scan(&saved.Version, &saved.ConfigHash, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return VersionedOdds{}, ErrOddsNotFound
	}
	if err != nil {
		return VersionedOdds{}, err
	}
	saved.TenantID = tenantID
	if err := json.Unmarshal(raw, &saved.Odds); err != nil {
		return VersionedOdds{}, err
	}
	if err := saved.Odds.Validate(); err != nil || !verifyOddsHash(saved.Odds, saved.ConfigHash) {
		return VersionedOdds{}, ErrInvalidOdds
	}
	return saved, nil
}

func (s *Service) loadPinnedOddsTx(ctx context.Context, tx pgx.Tx, tenantID string, versions []int64) (map[int64]VersionedOdds, error) {
	seen := make(map[int64]struct{}, len(versions))
	unique := make([]int64, 0, len(versions))
	for _, version := range versions {
		if _, ok := seen[version]; ok {
			continue
		}
		seen[version] = struct{}{}
		unique = append(unique, version)
	}
	loaded := make(map[int64]VersionedOdds, len(unique))
	if len(unique) == 0 {
		return loaded, nil
	}
	rows, err := tx.Query(ctx, `SELECT version,config_hash,config_json FROM canada28_odds WHERE tenant_id=$1 AND version=ANY($2::bigint[]) ORDER BY version`, tenantID, unique)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var saved VersionedOdds
		var raw []byte
		if err := rows.Scan(&saved.Version, &saved.ConfigHash, &raw); err != nil {
			return nil, err
		}
		saved.TenantID = tenantID
		if err := json.Unmarshal(raw, &saved.Odds); err != nil {
			return nil, err
		}
		if err := saved.Odds.Validate(); err != nil || !verifyOddsHash(saved.Odds, saved.ConfigHash) {
			return nil, ErrInvalidOdds
		}
		loaded[saved.Version] = saved
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return loaded, nil
}

func (s *Service) CreatePeriod(ctx context.Context, input CreatePeriodInput, actors ...string) (Period, error) {
	if input.TenantID == "" || input.RoundID == "" || input.TableID == "" || input.PeriodNo <= 0 {
		return Period{}, draw.ErrInvalidInput
	}
	if input.BettingClosesAt.Before(input.BettingOpensAt) || input.DrawAt.Before(input.BettingClosesAt) {
		return Period{}, draw.ErrInvalidInput
	}
	actor, err := trustedActor(actors)
	if err != nil {
		return Period{}, err
	}
	conn, err := s.acquireLock(ctx)
	if err != nil {
		return Period{}, err
	}
	defer conn.Release()
	key := periodLockKey(input.TenantID, input.RoundID)
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1,0))`, key); err != nil {
		return Period{}, err
	}
	defer func() {
		unlockCtx, cancel := advisoryUnlockContext(ctx)
		_, _ = conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1,0))`, key)
		cancel()
	}()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return Period{}, err
	}
	defer tx.Rollback(ctx)
	existing, err := s.draws.GetDrawForUpdateTx(ctx, tx, input.TenantID, input.RoundID)
	if err == nil {
		if existing.GameID != GameID || existing.TableID != input.TableID || existing.PeriodNo != input.PeriodNo ||
			!existing.BettingOpensAt.Equal(input.BettingOpensAt) || !existing.BettingClosesAt.Equal(input.BettingClosesAt) || !existing.DrawAt.Equal(input.DrawAt) {
			return Period{}, errors.New("canada28: period id reused with a different schedule")
		}
		if existing.Status == draw.StatusUpcoming || existing.Status == draw.StatusBettingOpen {
			tag, err := tx.Exec(ctx, `UPDATE rounds SET status=2,lock_at=$3,draw_at=$4 WHERE id=$1 AND tenant_id=$2 AND status=1`, input.RoundID, input.TenantID, input.BettingClosesAt, input.DrawAt)
			if err != nil {
				return Period{}, err
			}
			if tag.RowsAffected() == 0 {
				var status int16
				if err := tx.QueryRow(ctx, `SELECT status FROM rounds WHERE id=$1 AND tenant_id=$2`, input.RoundID, input.TenantID).Scan(&status); err != nil {
					return Period{}, err
				}
				if status != 2 {
					return Period{}, fmt.Errorf("canada28: open round: %w", draw.ErrInvalidTransition)
				}
			}
			if _, err := s.draws.CommitTx(ctx, tx, input.TenantID, input.RoundID); err != nil && !errors.Is(err, draw.ErrInvalidTransition) {
				return Period{}, err
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return Period{}, err
		}
		return s.GetPeriod(ctx, input.TenantID, input.RoundID)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Period{}, err
	}
	var roundTable string
	if err := tx.QueryRow(ctx, `SELECT r.table_id FROM rounds r JOIN game_tables t ON t.id=r.table_id AND t.tenant_id=r.tenant_id WHERE r.id=$1 AND r.tenant_id=$2 AND t.game_id=$3 AND r.status IN (1,2)`, input.RoundID, input.TenantID, GameID).Scan(&roundTable); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Period{}, draw.ErrInvalidInput
		}
		return Period{}, err
	}
	if roundTable != input.TableID {
		return Period{}, draw.ErrInvalidInput
	}
	digits, err := GenerateDigits(s.random)
	if err != nil {
		return Period{}, err
	}
	created, err := s.draws.CreateDrawTx(ctx, tx, draw.CreateDrawInput{
		ID: input.RoundID, TenantID: input.TenantID, GameID: GameID, TableID: input.TableID,
		PeriodNo: input.PeriodNo, RoundNo: input.PeriodNo, Result: digits.String(),
		BettingOpensAt: input.BettingOpensAt, BettingClosesAt: input.BettingClosesAt, DrawAt: input.DrawAt,
	})
	if err != nil {
		return Period{}, err
	}
	tag, err := tx.Exec(ctx, `UPDATE rounds SET status=2,lock_at=$3,draw_at=$4 WHERE id=$1 AND tenant_id=$2 AND status=1`, input.RoundID, input.TenantID, input.BettingClosesAt, input.DrawAt)
	if err != nil {
		return Period{}, fmt.Errorf("canada28: open round: %w", err)
	}
	if tag.RowsAffected() == 0 {
		var status int16
		if err := tx.QueryRow(ctx, `SELECT status FROM rounds WHERE id=$1 AND tenant_id=$2`, input.RoundID, input.TenantID).Scan(&status); err != nil {
			return Period{}, err
		}
		if status != 2 {
			return Period{}, fmt.Errorf("canada28: open round: %w", draw.ErrInvalidTransition)
		}
	}
	after := created
	if _, err := s.draws.CommitTx(ctx, tx, input.TenantID, input.RoundID); err == nil {
		after.Status = draw.StatusBettingOpen
	} else if !errors.Is(err, draw.ErrInvalidTransition) {
		return Period{}, err
	}
	if err := s.appendAudit(ctx, tx, actor, input.TenantID, "period.create", input.RoundID, nil, after); err != nil {
		return Period{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Period{}, err
	}
	return s.GetPeriod(ctx, input.TenantID, input.RoundID)
}

// ListPeriods returns safe newest-first projections without vault access.
func (s *Service) ListPeriods(ctx context.Context, tenantID string, limit int) ([]Period, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	items, err := s.draws.ListDraws(ctx, tenantID, limit)
	if err != nil {
		return nil, err
	}
	periods := make([]Period, 0, len(items))
	for _, item := range items {
		if item.GameID != GameID {
			continue
		}
		period, err := s.GetPeriod(ctx, tenantID, item.ID)
		if err != nil {
			return nil, err
		}
		periods = append(periods, period)
	}
	return periods, nil
}

// AdvanceDuePeriods advances a bounded set of existing, due periods for one
// tenant. It never creates periods: administrators own table and schedule
// configuration. All mutations use the regular lifecycle methods so locks,
// transactions, idempotency and system audit attribution remain unchanged.
func (s *Service) AdvanceDuePeriods(ctx context.Context, tenantID string, limit int) (AdvanceStats, error) {
	var stats AdvanceStats
	if strings.TrimSpace(tenantID) == "" {
		return stats, draw.ErrInvalidInput
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id FROM draws
		WHERE tenant_id=$1 AND game_id=$2
		  AND status IN ('upcoming','betting_open','betting_closed','draw_pending','result_published','settling')
		  AND ((status IN ('upcoming','betting_open') AND betting_closes_at < now())
		       OR (status IN ('betting_closed','draw_pending','result_published','settling') AND draw_at < now()))
		ORDER BY CASE WHEN status IN ('upcoming','betting_open') THEN betting_closes_at ELSE draw_at END, id
		LIMIT $3`, tenantID, GameID, limit)
	if err != nil {
		return stats, err
	}
	type candidate struct {
		id string
	}
	var candidates []candidate
	for rows.Next() {
		var item candidate
		if err := rows.Scan(&item.id); err != nil {
			rows.Close()
			return stats, err
		}
		candidates = append(candidates, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, err
	}
	rows.Close()

	var errs []error
	for _, item := range candidates {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			continue
		}
		stats.Scanned++
		// The candidate may have been completed or voided after the scan.
		current, err := s.draws.GetDraw(ctx, tenantID, item.id)
		if err != nil {
			stats.Failed++
			errs = append(errs, fmt.Errorf("canada28: advance period %s load: %w", item.id, err))
			continue
		}
		if current.Status == draw.StatusSettled || current.Status == draw.StatusVoided {
			stats.Skipped++
			continue
		}
		if err := s.advanceDuePeriod(ctx, tenantID, item.id, current.Status, &stats); err != nil {
			stats.Failed++
			errs = append(errs, fmt.Errorf("canada28: advance period %s: %w", item.id, err))
		}
	}
	return stats, errors.Join(errs...)
}

func (s *Service) advanceDuePeriod(ctx context.Context, tenantID, periodID string, status draw.Status, stats *AdvanceStats) error {
	if status == draw.StatusUpcoming || status == draw.StatusBettingOpen {
		period, err := s.CloseBetting(ctx, tenantID, periodID, "system")
		if err != nil {
			return fmt.Errorf("period.close: %w", err)
		}
		stats.Closed++
		status = period.Status
	}
	if status == draw.StatusBettingClosed {
		revealed, err := s.Reveal(ctx, tenantID, periodID, "system")
		if err != nil {
			return fmt.Errorf("period.reveal: %w", err)
		}
		stats.Revealed++
		status = revealed.Status
	}
	if status == draw.StatusResultPublished || status == draw.StatusSettling {
		settled, err := s.Settle(ctx, tenantID, periodID, "system")
		if err != nil {
			return fmt.Errorf("period.settle: %w", err)
		}
		stats.Settled++
		stats.PayoutMinor += settled.PayoutMinor
		return nil
	}
	return fmt.Errorf("period.advance: %w", draw.ErrInvalidTransition)
}

func (s *Service) GetPeriod(ctx context.Context, tenantID, periodID string) (Period, error) {
	item, err := s.draws.GetDraw(ctx, tenantID, periodID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Period{}, ErrPeriodNotFound
		}
		return Period{}, err
	}
	period := Period{Draw: item}
	if item.GameID != GameID {
		return Period{}, ErrPeriodNotFound
	}
	if item.Status == draw.StatusResultPublished || item.Status == draw.StatusSettling || item.Status == draw.StatusSettled {
		revealed, err := s.draws.Reveal(ctx, tenantID, periodID)
		if err != nil {
			return Period{}, err
		}
		period.Digits, err = ParseResult(revealed.Result)
		if err != nil {
			return Period{}, err
		}
		period.Result = period.Digits.Sum()
	}
	return period, nil
}

func (s *Service) PlaceBet(ctx context.Context, input PlaceBetInput) (Bet, error) {
	if input.TenantID == "" || input.UserID == "" || input.PeriodID == "" || input.Currency == "" || input.IdempotencyKey == "" || input.StakeMinor <= 0 {
		return Bet{}, draw.ErrInvalidInput
	}
	if err := validateSelection(input.Selection); err != nil {
		return Bet{}, err
	}
	conn, err := s.acquireLock(ctx)
	if err != nil {
		return Bet{}, err
	}
	defer conn.Release()
	key := periodLockKey(input.TenantID, input.PeriodID)
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1,0))`, key); err != nil {
		return Bet{}, err
	}
	defer func() {
		unlockCtx, cancel := advisoryUnlockContext(ctx)
		_, _ = conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1,0))`, key)
		cancel()
	}()
	if existing, found, err := s.findBet(ctx, input.TenantID, input.IdempotencyKey); err != nil {
		return Bet{}, err
	} else if found {
		if existing.UserID != input.UserID || existing.PeriodID != input.PeriodID || existing.Currency != input.Currency || existing.Selection != input.Selection || existing.StakeMinor != input.StakeMinor {
			return Bet{}, errors.New("canada28: idempotency key reused with a different bet")
		}
		return existing, nil
	}
	period, err := s.draws.GetDraw(ctx, input.TenantID, input.PeriodID)
	if err != nil {
		return Bet{}, ErrPeriodNotFound
	}
	if period.GameID != GameID {
		return Bet{}, ErrPeriodNotFound
	}
	var open bool
	if err := s.pool.QueryRow(ctx, `SELECT status='betting_open' AND clock_timestamp() <= betting_closes_at FROM draws WHERE id=$1 AND tenant_id=$2`, input.PeriodID, input.TenantID).Scan(&open); err != nil {
		return Bet{}, err
	}
	if !open {
		return Bet{}, ErrBettingClosed
	}
	// Only a bet that has no claim yet is gated: the same-key replay above must
	// return the original result even if a limit was added in between.
	if s.betPolicy != nil {
		if err := s.betPolicy.CheckBet(ctx, input.TenantID, input.UserID, input.Currency, input.StakeMinor); err != nil {
			return Bet{}, err
		}
	}
	versioned, err := s.ActiveOdds(ctx, input.TenantID)
	if err != nil {
		return Bet{}, err
	}
	multiplier, err := versioned.Odds.multiplier(input.Selection)
	if err != nil {
		return Bet{}, err
	}
	snapshot, _ := json.Marshal(map[string]any{"game_id": GameID, "selection": input.Selection, "multiplier_bps": multiplier, "odds_version": versioned.Version, "config_hash": versioned.ConfigHash})
	betID, err := s.games.PlaceBet(ctx, s.ledger, input.TenantID, input.UserID, input.PeriodID, GameID, period.TableID, input.Currency, input.StakeMinor, string(snapshot), "canada28.selection", input.Selection, input.IdempotencyKey)
	if err != nil {
		return Bet{}, err
	}
	return s.loadBet(ctx, input.TenantID, betID)
}

func (s *Service) GetBet(ctx context.Context, tenantID, betID, userID string) (Bet, error) {
	bet, err := s.loadBet(ctx, tenantID, betID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Bet{}, ErrBetNotFound
	}
	if err != nil {
		return Bet{}, err
	}
	if bet.UserID != userID {
		return Bet{}, ErrBetNotFound
	}
	return bet, nil
}

func (s *Service) CloseBetting(ctx context.Context, tenantID, periodID string, actors ...string) (Period, error) {
	actor, err := trustedActor(actors)
	if err != nil {
		return Period{}, err
	}
	conn, err := s.acquireLock(ctx)
	if err != nil {
		return Period{}, err
	}
	defer conn.Release()
	key := periodLockKey(tenantID, periodID)
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1,0))`, key); err != nil {
		return Period{}, err
	}
	defer func() {
		unlockCtx, cancel := advisoryUnlockContext(ctx)
		_, _ = conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1,0))`, key)
		cancel()
	}()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return Period{}, err
	}
	defer tx.Rollback(ctx)
	before, err := s.draws.GetDrawForUpdateTx(ctx, tx, tenantID, periodID)
	if err != nil {
		return Period{}, err
	}
	after := before
	if before.Status == draw.StatusUpcoming {
		if _, err := s.draws.CommitTx(ctx, tx, tenantID, periodID); err != nil {
			return Period{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE rounds SET status=2 WHERE id=$1 AND tenant_id=$2 AND status=1`, periodID, tenantID); err != nil {
			return Period{}, err
		}
	}
	if before.Status != draw.StatusBettingClosed && before.Status != draw.StatusResultPublished && before.Status != draw.StatusSettling && before.Status != draw.StatusSettled {
		after, err = s.draws.CloseBettingTx(ctx, tx, tenantID, periodID)
		if err != nil {
			return Period{}, err
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE rounds SET status=3 WHERE id=$1 AND tenant_id=$2 AND status=2`, periodID, tenantID)
	if err != nil {
		return Period{}, err
	}
	if tag.RowsAffected() == 0 {
		var status int16
		if err := tx.QueryRow(ctx, `SELECT status FROM rounds WHERE id=$1 AND tenant_id=$2`, periodID, tenantID).Scan(&status); err != nil {
			return Period{}, err
		}
		if status < 3 || status > 8 {
			return Period{}, fmt.Errorf("canada28: close round: %w", draw.ErrInvalidTransition)
		}
	}
	if err := s.appendAudit(ctx, tx, actor, tenantID, "period.close", periodID, before, after); err != nil {
		return Period{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Period{}, err
	}
	return s.GetPeriod(ctx, tenantID, periodID)
}

func (s *Service) Reveal(ctx context.Context, tenantID, periodID string, actors ...string) (RevealedPeriod, error) {
	actor, err := trustedActor(actors)
	if err != nil {
		return RevealedPeriod{}, err
	}
	conn, err := s.acquireLock(ctx)
	if err != nil {
		return RevealedPeriod{}, err
	}
	defer conn.Release()
	key := periodLockKey(tenantID, periodID)
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1,0))`, key); err != nil {
		return RevealedPeriod{}, err
	}
	defer func() {
		unlockCtx, cancel := advisoryUnlockContext(ctx)
		_, _ = conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1,0))`, key)
		cancel()
	}()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return RevealedPeriod{}, err
	}
	defer tx.Rollback(ctx)
	before, err := s.draws.GetDrawForUpdateTx(ctx, tx, tenantID, periodID)
	if err != nil {
		return RevealedPeriod{}, err
	}
	revealed, err := s.draws.RevealTx(ctx, tx, tenantID, periodID)
	if err != nil {
		return RevealedPeriod{}, err
	}
	tag, err := tx.Exec(ctx, `UPDATE rounds SET status=4 WHERE id=$1 AND tenant_id=$2 AND status=3`, periodID, tenantID)
	if err != nil {
		return RevealedPeriod{}, err
	}
	if tag.RowsAffected() == 0 {
		var status int16
		if err := tx.QueryRow(ctx, `SELECT status FROM rounds WHERE id=$1 AND tenant_id=$2`, periodID, tenantID).Scan(&status); err != nil {
			return RevealedPeriod{}, err
		}
		if status < 4 || status > 8 {
			return RevealedPeriod{}, fmt.Errorf("canada28: reveal round: %w", draw.ErrInvalidTransition)
		}
	}
	if err := s.appendAudit(ctx, tx, actor, tenantID, "period.reveal", periodID, before, revealed.Draw); err != nil {
		return RevealedPeriod{}, err
	}
	digits, err := ParseResult(revealed.Result)
	if err != nil {
		return RevealedPeriod{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RevealedPeriod{}, err
	}
	return RevealedPeriod{Period: Period{Draw: revealed.Draw, Digits: digits, Result: digits.Sum()}, Digits: digits, Result: digits.Sum(), ServerSeed: revealed.ServerSeed, Nonce: revealed.Nonce}, nil
}

func (s *Service) Settle(ctx context.Context, tenantID, periodID string, actors ...string) (SettleStats, error) {
	var stats SettleStats
	actor, err := trustedActor(actors)
	if err != nil {
		return stats, err
	}
	conn, err := s.acquireLock(ctx)
	if err != nil {
		return stats, err
	}
	defer conn.Release()
	key := periodLockKey(tenantID, periodID)
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1,0))`, key); err != nil {
		return stats, err
	}
	defer func() {
		unlockCtx, cancel := advisoryUnlockContext(ctx)
		_, _ = conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1,0))`, key)
		cancel()
	}()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return stats, err
	}
	defer tx.Rollback(ctx)
	before, err := s.draws.GetDrawForUpdateTx(ctx, tx, tenantID, periodID)
	if err != nil {
		return stats, err
	}
	revealed, err := s.draws.RevealTx(ctx, tx, tenantID, periodID)
	if err != nil {
		return stats, err
	}
	digits, err := ParseResult(revealed.Result)
	if err != nil {
		return stats, err
	}
	resultMeta := fmt.Sprintf(`{"digits":[%d,%d,%d],"result":%d}`, digits[0], digits[1], digits[2], digits.Sum())
	if before.Status == draw.StatusSettled {
		tag, err := tx.Exec(ctx, `UPDATE rounds SET status=6,settled_at=COALESCE(settled_at,now()),result_code=$3,result_meta=$4::jsonb WHERE id=$1 AND tenant_id=$2 AND status IN (4,5)`, periodID, tenantID, digits.String(), resultMeta)
		if err != nil {
			return stats, err
		}
		if tag.RowsAffected() == 0 {
			var status int16
			if err := tx.QueryRow(ctx, `SELECT status FROM rounds WHERE id=$1 AND tenant_id=$2`, periodID, tenantID).Scan(&status); err != nil {
				return stats, err
			}
			if status != 6 {
				return stats, fmt.Errorf("canada28: recover settled round: %w", draw.ErrInvalidTransition)
			}
		}
		if err := s.appendAudit(ctx, tx, actor, tenantID, "period.settle", periodID, before, before); err != nil {
			return stats, err
		}
		if err := tx.Commit(ctx); err != nil {
			return stats, err
		}
		return stats, nil
	}
	if before.Status != draw.StatusResultPublished && before.Status != draw.StatusSettling {
		return stats, draw.ErrInvalidTransition
	}
	if before.Status == draw.StatusResultPublished {
		tag, err := tx.Exec(ctx, `UPDATE draws SET status='settling',updated_at=now() WHERE id=$1 AND tenant_id=$2 AND status='result_published'`, periodID, tenantID)
		if err != nil {
			return stats, err
		}
		if tag.RowsAffected() != 1 {
			return stats, fmt.Errorf("canada28: begin settlement: %w", draw.ErrInvalidTransition)
		}
	}
	rows, err := tx.Query(ctx, `SELECT b.id,b.user_id,b.currency,b.total_stake_minor,bi.selection,bi.odds_snapshot FROM bets b JOIN bet_items bi ON bi.bet_id=b.id AND bi.item_no=1 WHERE b.tenant_id=$1 AND b.round_id=$2 AND b.game_id=$3 AND b.status=2 ORDER BY b.id`, tenantID, periodID, GameID)
	if err != nil {
		return stats, err
	}
	type oddsSnapshot struct {
		GameID        string `json:"game_id"`
		MultiplierBps int64  `json:"multiplier_bps"`
		OddsVersion   int64  `json:"odds_version"`
		ConfigHash    string `json:"config_hash"`
	}
	type pending struct {
		id, userID, currency, selection, snapshot string
		stake                                     int64
		pinned                                    oddsSnapshot
		multiplier                                int64
		won                                       bool
		payout                                    int64
	}
	var bets []pending
	var versions []int64
	for rows.Next() {
		var b pending
		if err := rows.Scan(&b.id, &b.userID, &b.currency, &b.stake, &b.selection, &b.snapshot); err != nil {
			rows.Close()
			return stats, err
		}
		if err := json.Unmarshal([]byte(b.snapshot), &b.pinned); err != nil || b.pinned.GameID != GameID || b.pinned.OddsVersion <= 0 {
			rows.Close()
			return stats, fmt.Errorf("canada28: invalid pinned odds for bet %s", b.id)
		}
		versions = append(versions, b.pinned.OddsVersion)
		bets = append(bets, b)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, err
	}
	rows.Close()
	pinnedOdds, err := s.loadPinnedOddsTx(ctx, tx, tenantID, versions)
	if err != nil {
		return stats, err
	}
	stats.Scanned = len(bets)
	for i := range bets {
		b := &bets[i]
		versioned, ok := pinnedOdds[b.pinned.OddsVersion]
		if !ok || !verifyOddsHash(versioned.Odds, b.pinned.ConfigHash) {
			return stats, fmt.Errorf("canada28: odds integrity for bet %s", b.id)
		}
		b.multiplier, err = versioned.Odds.multiplier(b.selection)
		if err != nil || b.multiplier != b.pinned.MultiplierBps {
			return stats, fmt.Errorf("canada28: odds mismatch for bet %s", b.id)
		}
		b.won, err = versioned.Odds.Evaluate(b.selection, digits)
		if err != nil {
			return stats, err
		}
		b.payout, err = payoutMinor(b.stake, b.multiplier)
		if err != nil {
			return stats, err
		}
		if !b.won {
			b.payout = 0
		}
	}
	for _, b := range bets {
		if err := s.games.SettleBetTx(ctx, tx, s.ledger, tenantID, b.id, b.won, b.payout); err != nil {
			return stats, fmt.Errorf("canada28: settle bet %s: %w", b.id, err)
		}
		stats.Settled++
		stats.PayoutMinor += b.payout
	}
	tag, err := tx.Exec(ctx, `UPDATE draws SET status='settled',updated_at=now() WHERE id=$1 AND tenant_id=$2 AND status='settling'`, periodID, tenantID)
	if err != nil {
		return stats, err
	}
	if tag.RowsAffected() != 1 {
		return stats, fmt.Errorf("canada28: finish settlement: %w", draw.ErrInvalidTransition)
	}
	tag, err = tx.Exec(ctx, `UPDATE rounds SET status=6,settled_at=now(),result_code=$3,result_meta=$4::jsonb WHERE id=$1 AND tenant_id=$2 AND status IN (4,5)`, periodID, tenantID, digits.String(), resultMeta)
	if err != nil {
		return stats, err
	}
	if tag.RowsAffected() == 0 {
		var status int16
		if err := tx.QueryRow(ctx, `SELECT status FROM rounds WHERE id=$1 AND tenant_id=$2`, periodID, tenantID).Scan(&status); err != nil {
			return stats, err
		}
		if status != 6 {
			return stats, fmt.Errorf("canada28: finish round settlement: %w", draw.ErrInvalidTransition)
		}
	}
	after := before
	after.Status = draw.StatusSettled
	if err := s.appendAudit(ctx, tx, actor, tenantID, "period.settle", periodID, before, after); err != nil {
		return stats, err
	}
	if err := tx.Commit(ctx); err != nil {
		return stats, err
	}
	return stats, nil
}

func (s *Service) Void(ctx context.Context, tenantID, periodID, reason string, actors ...string) (Period, error) {
	actor, err := trustedActor(actors)
	if err != nil {
		return Period{}, err
	}
	conn, err := s.acquireLock(ctx)
	if err != nil {
		return Period{}, err
	}
	defer conn.Release()
	key := periodLockKey(tenantID, periodID)
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1,0))`, key); err != nil {
		return Period{}, err
	}
	defer func() {
		unlockCtx, cancel := advisoryUnlockContext(ctx)
		_, _ = conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1,0))`, key)
		cancel()
	}()
	voided, err := s.draws.VoidWithActor(ctx, tenantID, periodID, reason, actor)
	if err != nil {
		return Period{}, err
	}
	return Period{Draw: voided}, nil
}

// RefundDraw is invoked by draw.Store while its draw row lock is held. Ledger
// journal numbers make refunds and payout reversals replay-safe across crashes.
func (s *Service) RefundDraw(ctx context.Context, tx pgx.Tx, period draw.Draw, reason string) error {
	return s.RefundDrawWithActor(ctx, tx, period, reason, "system")
}

// RefundDrawWithActor commits refunds, round projection, and audit atomically
// with the draw void transaction.
func (s *Service) RefundDrawWithActor(ctx context.Context, tx pgx.Tx, period draw.Draw, reason, actor string) error {
	if err := s.refundIncompleteClaims(ctx, tx, period); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT id,user_id,currency,total_stake_minor,COALESCE(total_payout_minor,0),status FROM bets WHERE tenant_id=$1 AND round_id=$2 AND game_id=$3 AND status IN (2,4) ORDER BY id`, period.TenantID, period.ID, GameID)
	if err != nil {
		return err
	}
	type bet struct {
		id, userID, currency string
		stake, payout        int64
		status               int16
	}
	var bets []bet
	for rows.Next() {
		var b bet
		if err := rows.Scan(&b.id, &b.userID, &b.currency, &b.stake, &b.payout, &b.status); err != nil {
			rows.Close()
			return err
		}
		bets = append(bets, b)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, b := range bets {
		journal := "canada28:refund:" + b.id
		if b.status == 4 {
			journal = "canada28:void:" + b.id
		}
		posted, err := s.ledger.JournalExists(ctx, journal)
		if err != nil {
			return err
		}
		if !posted {
			wallet, err := s.ledger.CreateAccount(ctx, period.TenantID, b.userID, b.currency)
			if err != nil {
				return err
			}
			var entries []ledger.Entry
			if b.status == 2 {
				entries = []ledger.Entry{{AccountID: wallet, Bucket: 2, Direction: "D", Amount: b.stake}, {AccountID: wallet, Bucket: 1, Direction: "C", Amount: b.stake}}
			} else if b.payout > b.stake || b.payout < b.stake {
				revenue, err := s.ledger.EnsurePlatformAccount(ctx, period.TenantID, "PLATFORM_REVENUE", b.currency)
				if err != nil {
					return err
				}
				if b.payout > b.stake {
					entries = []ledger.Entry{{AccountID: wallet, Bucket: 1, Direction: "D", Amount: b.payout - b.stake}, {AccountID: revenue, Bucket: 1, Direction: "C", Amount: b.payout - b.stake}}
				} else {
					entries = []ledger.Entry{{AccountID: wallet, Bucket: 1, Direction: "C", Amount: b.stake - b.payout}, {AccountID: revenue, Bucket: 1, Direction: "D", Amount: b.stake - b.payout}}
				}
			}
			if len(entries) > 0 {
				if _, err := s.ledger.Post(ctx, ledger.PostParams{TenantID: period.TenantID, JournalNo: journal, BizType: "void", BizRef: b.id, Currency: b.currency, OperatorType: 1, OperatorID: "system", Entries: entries}); err != nil {
					return err
				}
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE bets SET status=5,settled_at=now() WHERE id=$1 AND tenant_id=$2 AND status IN (2,4)`, b.id, period.TenantID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("canada28: void bet %s: %w", b.id, draw.ErrInvalidTransition)
		}
		tag, err = tx.Exec(ctx, `UPDATE bet_items SET status=5,payout_minor=0 WHERE bet_id=$1 AND status IN (1,2,3,4)`, b.id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("canada28: void bet item %s: %w", b.id, draw.ErrInvalidTransition)
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE rounds SET status=8,settled_at=now() WHERE id=$1 AND tenant_id=$2 AND status<>8`, period.ID, period.TenantID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var status int16
		if err := tx.QueryRow(ctx, `SELECT status FROM rounds WHERE id=$1 AND tenant_id=$2`, period.ID, period.TenantID).Scan(&status); err != nil {
			return err
		}
		if status != 8 {
			return fmt.Errorf("canada28: void round: %w", draw.ErrInvalidTransition)
		}
	}
	after := period
	after.Status = draw.StatusVoided
	after.VoidReason = &reason
	if err := s.appendAudit(ctx, tx, actor, period.TenantID, "period.void", period.ID, period, after); err != nil {
		return err
	}
	return nil
}

// refundIncompleteClaims closes the crash window between the ledger freeze and
// the bet insert. Claims are tombstoned even when no freeze exists so the same
// idempotency key can never be replayed as a new bet after the draw is voided.
func (s *Service) refundIncompleteClaims(ctx context.Context, tx pgx.Tx, period draw.Draw) error {
	rows, err := tx.Query(ctx, `
		SELECT bi.bet_id, bi.request_json
		FROM bet_idempotency bi
		WHERE bi.tenant_id=$1
		  AND bi.request_json->>'round_id'=$2
		  AND bi.request_json->>'game_id'=$3
		  AND bi.status IN ('pending','refunding','placed')
		  AND NOT EXISTS (SELECT 1 FROM bets b WHERE b.id=bi.bet_id AND b.tenant_id=bi.tenant_id)
		ORDER BY bi.bet_id
		FOR UPDATE OF bi`, period.TenantID, period.ID, GameID)
	if err != nil {
		return err
	}
	type claim struct {
		betID   string
		request []byte
	}
	var claims []claim
	for rows.Next() {
		var item claim
		if err := rows.Scan(&item.betID, &item.request); err != nil {
			rows.Close()
			return err
		}
		claims = append(claims, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, item := range claims {
		var request struct {
			UserID   string `json:"user_id"`
			RoundID  string `json:"round_id"`
			GameID   string `json:"game_id"`
			Currency string `json:"currency"`
			Stake    int64  `json:"stake"`
		}
		if err := json.Unmarshal(item.request, &request); err != nil {
			return fmt.Errorf("canada28: decode incomplete claim %s: %w", item.betID, err)
		}
		if request.UserID == "" || request.RoundID != period.ID || request.GameID != GameID || request.Currency == "" || request.Stake <= 0 {
			return fmt.Errorf("canada28: invalid incomplete claim %s", item.betID)
		}
		frozen, err := s.ledger.JournalExists(ctx, "bet:"+item.betID)
		if err != nil {
			return err
		}
		if frozen {
			if err := s.refundIncompleteFreeze(ctx, period.TenantID, request.UserID, request.Currency, item.betID, request.Stake); err != nil {
				return fmt.Errorf("canada28: refund incomplete claim %s: %w", item.betID, err)
			}
		}
		tag, err := tx.Exec(ctx, `
			UPDATE bet_idempotency SET status='refunded'
			WHERE tenant_id=$1 AND bet_id=$2 AND status IN ('pending','refunding','placed')
			  AND NOT EXISTS (SELECT 1 FROM bets b WHERE b.id=$2 AND b.tenant_id=$1)`,
			period.TenantID, item.betID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("canada28: tombstone incomplete claim %s: %w", item.betID, draw.ErrInvalidTransition)
		}
	}
	return nil
}

func (s *Service) refundIncompleteFreeze(ctx context.Context, tenantID, userID, currency, betID string, stake int64) error {
	journalNo := "refund:" + betID
	posted, err := s.ledger.JournalExists(ctx, journalNo)
	if err != nil || posted {
		return err
	}
	walletID, err := s.ledger.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return err
	}
	_, err = s.ledger.Post(ctx, ledger.PostParams{
		TenantID: tenantID, JournalNo: journalNo, BizType: "refund", BizRef: betID,
		Currency: currency, OperatorType: 1, OperatorID: "system",
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 2, Direction: "D", Amount: stake},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: stake},
		},
	})
	return err
}

func (s *Service) findBet(ctx context.Context, tenantID, key string) (Bet, bool, error) {
	var betID, status string
	err := s.pool.QueryRow(ctx, `SELECT bet_id,status FROM bet_idempotency WHERE tenant_id=$1 AND idempotency_key=$2`, tenantID, key).Scan(&betID, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return Bet{}, false, nil
	}
	if err != nil {
		return Bet{}, false, err
	}
	if status == "refunded" {
		return Bet{}, false, errors.New("canada28: idempotency key was refunded")
	}
	bet, err := s.loadBet(ctx, tenantID, betID)
	return bet, err == nil, err
}

func (s *Service) loadBet(ctx context.Context, tenantID, betID string) (Bet, error) {
	var bet Bet
	err := s.pool.QueryRow(ctx, `SELECT b.id,b.tenant_id,b.user_id,b.round_id,bi.selection,b.currency,b.total_stake_minor,(bi.odds_snapshot::jsonb->>'odds_version')::bigint,(bi.odds_snapshot::jsonb->>'multiplier_bps')::bigint,b.status,COALESCE(b.total_payout_minor,0),i.idempotency_key,b.placed_at FROM bets b JOIN bet_items bi ON bi.bet_id=b.id AND bi.item_no=1 JOIN bet_idempotency i ON i.bet_id=b.id AND i.tenant_id=b.tenant_id WHERE b.id=$1 AND b.tenant_id=$2`, betID, tenantID).Scan(&bet.BetID, &bet.TenantID, &bet.UserID, &bet.PeriodID, &bet.Selection, &bet.Currency, &bet.StakeMinor, &bet.OddsVersion, &bet.MultiplierBps, &bet.Status, &bet.PayoutMinor, &bet.IdempotencyKey, &bet.PlacedAt)
	return bet, err
}

func advisoryUnlockContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

func (s *Service) acquireLock(ctx context.Context) (*pgxpool.Conn, error) {
	if s.lockErr != nil {
		return nil, s.lockErr
	}
	return s.lockPool.Acquire(ctx)
}

func periodLockKey(tenantID, periodID string) string {
	return fmt.Sprintf("canada28:period:%d:%s:%d:%s", len(tenantID), tenantID, len(periodID), periodID)
}
