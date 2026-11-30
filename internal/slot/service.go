package slot

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"bcgame/internal/game"
	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

const (
	SpinStatusPending = 1
	SpinStatusSealed  = 2
	SpinStatusSettled = 3
)

var (
	ErrResultNotReady = errors.New("slot: result not ready")
	ErrSpinNotFound   = errors.New("slot: spin not found")
	ErrConfigNotFound = errors.New("slot: config not found")
	ErrConfigDisabled = errors.New("slot: game disabled")
	ErrInvalidRequest = errors.New("slot: invalid request")
)

// Service owns the slot saga. game.Store remains the single bet/settlement
// path and ledger.Store remains the only money-movement path.
type Service struct {
	pool     *pgxpool.Pool
	lockPool *pgxpool.Pool
	lockErr  error
	games    *game.Store
	ledger   *ledger.Store
	random   io.Reader
}

type Option func(*Service)

// WithRandom is reserved for deterministic tests. Production uses crypto/rand.Reader.
func WithRandom(random io.Reader) Option {
	return func(s *Service) {
		if random != nil {
			s.random = random
		}
	}
}

func NewService(pool *pgxpool.Pool, games *game.Store, ledgerStore *ledger.Store, options ...Option) *Service {
	// Advisory locks need dedicated connections: holding one from the query
	// pool while calling game/ledger methods can otherwise exhaust the pool and
	// deadlock every worker that is waiting for the same lock.
	lockPool, lockErr := pgxpool.NewWithConfig(context.Background(), pool.Config().Copy())
	s := &Service{pool: pool, lockPool: lockPool, lockErr: lockErr, games: games, ledger: ledgerStore, random: rand.Reader}
	for _, option := range options {
		option(s)
	}
	return s
}

// Close releases the dedicated advisory-lock pool. The caller retains ownership
// of the game and ledger pools.
func (s *Service) Close() {
	if s.lockPool != nil {
		s.lockPool.Close()
	}
}

func (s *Service) acquireLock(ctx context.Context) (*pgxpool.Conn, error) {
	if s.lockErr != nil {
		return nil, fmt.Errorf("slot: create advisory lock pool: %w", s.lockErr)
	}
	conn, err := s.lockPool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("slot: acquire advisory connection: %w", err)
	}
	return conn, nil
}

// SpinRequest intentionally contains no outcome, reel, RTP or forced-win field.
type SpinRequest struct {
	TenantID       string `json:"tenant_id"`
	UserID         string `json:"user_id"`
	RoundID        string `json:"round_id"`
	GameID         string `json:"game_id"`
	TableID        string `json:"table_id"`
	Currency       string `json:"currency"`
	Stake          int64  `json:"stake"`
	IdempotencyKey string `json:"idempotency_key"`
}

// Spin is a player-visible spin. Pending spins return ErrResultNotReady and
// never expose a future result through GetSpin.
type Spin struct {
	ID          string        `json:"id"`
	TenantID    string        `json:"tenant_id"`
	UserID      string        `json:"user_id"`
	BetID       string        `json:"bet_id"`
	GameID      string        `json:"game_id"`
	ConfigID    string        `json:"config_id"`
	RuleVersion int64         `json:"rule_version"`
	Currency    string        `json:"currency"`
	StakeMinor  int64         `json:"stake_minor"`
	Status      int           `json:"status"`
	Grid        [][]string    `json:"grid,omitempty"`
	Lines       []WinningLine `json:"lines,omitempty"`
	PayoutMinor int64         `json:"payout_minor"`
	ResultHash  string        `json:"result_hash,omitempty"`
	CreatedAt   time.Time     `json:"created_at"`
	SealedAt    *time.Time    `json:"sealed_at,omitempty"`
	SettledAt   *time.Time    `json:"settled_at,omitempty"`
}

// Stats contains aggregate-only operational statistics. It never exposes an
// individual result to an ordinary backend caller.
type Stats struct {
	GameID        string  `json:"game_id"`
	Spins         int64   `json:"spins"`
	Pending       int64   `json:"pending"`
	Settled       int64   `json:"settled"`
	Hits          int64   `json:"hits"`
	StakeMinor    int64   `json:"stake_minor"`
	PayoutMinor   int64   `json:"payout_minor"`
	ActualRTP     float64 `json:"actual_rtp"`
	ActualHitRate float64 `json:"actual_hit_rate"`
}

// SaveConfig appends and activates a new immutable rule version. The exclusive
// advisory lock serializes version allocation and makes activation linearizable
// with Spin's shared lock around bet acceptance.
func (s *Service) SaveConfig(ctx context.Context, tenantID string, cfg Config) (VersionedConfig, error) {
	if tenantID == "" {
		return VersionedConfig{}, errors.New("slot: tenant_id is required")
	}
	if _, err := ValidateConfig(cfg); err != nil {
		return VersionedConfig{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	conn, err := s.acquireLock(ctx)
	if err != nil {
		return VersionedConfig{}, fmt.Errorf("slot: acquire config lock: %w", err)
	}
	defer conn.Release()
	if err := lockAdvisory(ctx, conn, configLockKey(tenantID, cfg.GameID), false); err != nil {
		return VersionedConfig{}, err
	}
	defer func() {
		unlockCtx, cancel := advisoryUnlockContext(ctx)
		_ = unlockAdvisory(unlockCtx, conn, configLockKey(tenantID, cfg.GameID), false)
		cancel()
	}()

	var version int64
	if err := conn.QueryRow(ctx, `
		SELECT COALESCE(MAX(version), 0) + 1 FROM slot_configs WHERE tenant_id = $1 AND game_id = $2`,
		tenantID, cfg.GameID).Scan(&version); err != nil {
		return VersionedConfig{}, fmt.Errorf("slot: allocate rule version: %w", err)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return VersionedConfig{}, fmt.Errorf("slot: encode config: %w", err)
	}
	vc := VersionedConfig{
		ID: fmt.Sprintf("%s:%s:v%d", tenantID, cfg.GameID, version), TenantID: tenantID,
		Version: version, ConfigHash: ConfigHash(cfg), CreatedAt: time.Now().UTC(), Config: cfg,
	}
	_, err = conn.Exec(ctx, `
		INSERT INTO slot_configs
			(id, tenant_id, game_id, version, target_rtp_bps, target_hit_bps, volatility, enabled, displayed, prize_pool_minor, stake_unit_minor, config_json, config_hash)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13)`,
		vc.ID, tenantID, cfg.GameID, version, cfg.TargetRTPBps, cfg.TargetHitBps, cfg.Volatility,
		cfg.Enabled, cfg.Displayed, cfg.PrizePoolMinor, cfg.StakeUnitMinor, string(raw), vc.ConfigHash)
	if err != nil {
		return VersionedConfig{}, fmt.Errorf("slot: insert config: %w", err)
	}
	return vc, nil
}

// ActiveConfig returns the newest immutable rule version.
func (s *Service) ActiveConfig(ctx context.Context, tenantID, gameID string) (VersionedConfig, error) {
	var vc VersionedConfig
	var raw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, tenant_id, version, config_hash, created_at, config_json
		FROM slot_configs WHERE tenant_id = $1 AND game_id = $2 ORDER BY version DESC LIMIT 1`,
		tenantID, gameID).Scan(&vc.ID, &vc.TenantID, &vc.Version, &vc.ConfigHash, &vc.CreatedAt, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return VersionedConfig{}, ErrConfigNotFound
	}
	if err != nil {
		return VersionedConfig{}, fmt.Errorf("slot: active config: %w", err)
	}
	if err := json.Unmarshal(raw, &vc.Config); err != nil {
		return VersionedConfig{}, fmt.Errorf("slot: decode config: %w", err)
	}
	return vc, nil
}

// ConfigVersion loads the exact historical version pinned by a spin.
func (s *Service) ConfigVersion(ctx context.Context, tenantID, gameID string, version int64) (VersionedConfig, error) {
	var vc VersionedConfig
	var raw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, tenant_id, version, config_hash, created_at, config_json
		FROM slot_configs WHERE tenant_id = $1 AND game_id = $2 AND version = $3`,
		tenantID, gameID, version).Scan(&vc.ID, &vc.TenantID, &vc.Version, &vc.ConfigHash, &vc.CreatedAt, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return VersionedConfig{}, ErrConfigNotFound
	}
	if err != nil {
		return VersionedConfig{}, fmt.Errorf("slot: config version: %w", err)
	}
	if err := json.Unmarshal(raw, &vc.Config); err != nil {
		return VersionedConfig{}, fmt.Errorf("slot: decode config version: %w", err)
	}
	return vc, nil
}

// Spin freezes the stake through game.Store, pins a rule version in the bet's
// odds snapshot, and only then asks CSPRNG for a result. Retries resume the same
// sealed result and settlement journal; no retry can reroll an existing spin.
func (s *Service) Spin(ctx context.Context, req SpinRequest) (Spin, error) {
	if err := validateSpinRequest(req); err != nil {
		return Spin{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	if s.games == nil || s.ledger == nil {
		return Spin{}, errors.New("slot: game and ledger stores are required")
	}
	conn, spinKey, err := s.acquireSpinLock(ctx, req.TenantID, req.IdempotencyKey)
	if err != nil {
		return Spin{}, err
	}
	defer releaseSpinLock(ctx, conn, spinKey)

	if existing, found, err := s.lockSpinByKey(ctx, conn, req.TenantID, req.IdempotencyKey); err != nil {
		return Spin{}, err
	} else if found {
		if !existing.matches(req) {
			return Spin{}, errors.New("slot: idempotency key reused with a different spin request")
		}
		if _, _, _, err := s.findBetByKey(ctx, req); err != nil {
			return Spin{}, err
		}
		return s.completeSpin(ctx, existing)
	}

	// A crash may have committed the accepted bet before the slot row. The
	// odds snapshot, not the latest config, is authoritative for that retry.
	if betID, pinnedVersion, found, err := s.findBetByKey(ctx, req); err != nil {
		return Spin{}, err
	} else if found {
		spin, err := s.ensurePendingSpin(ctx, req, betID, pinnedVersion)
		if err != nil {
			return Spin{}, err
		}
		return s.completeSpin(ctx, spin)
	}

	configKey := configLockKey(req.TenantID, req.GameID)
	if err := lockAdvisory(ctx, conn, configKey, true); err != nil {
		return Spin{}, err
	}
	defer func() {
		unlockCtx, cancel := advisoryUnlockContext(ctx)
		_ = unlockAdvisory(unlockCtx, conn, configKey, true)
		cancel()
	}()
	vc, err := s.ActiveConfig(ctx, req.TenantID, req.GameID)
	if err != nil {
		return Spin{}, err
	}
	if !vc.Enabled {
		return Spin{}, ErrConfigDisabled
	}
	if err := validateStakeForPool(vc.Config, req.Stake); err != nil {
		return Spin{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	betID, err := s.games.PlaceBet(ctx, s.ledger, req.TenantID, req.UserID, req.RoundID, req.GameID, req.TableID,
		req.Currency, req.Stake, fmt.Sprintf("slot:%d", vc.Version), "slot.spin", req.GameID, req.IdempotencyKey)
	if err != nil {
		// Resolve an ambiguous/concurrent commit through the pinned bet rather
		// than rolling a second spin under a potentially newer rule version.
		if existingID, version, found, findErr := s.findBetByKey(ctx, req); findErr == nil && found {
			spin, spinErr := s.ensurePendingSpin(ctx, req, existingID, version)
			if spinErr != nil {
				return Spin{}, spinErr
			}
			return s.completeSpin(ctx, spin)
		}
		return Spin{}, err
	}
	spin, err := s.ensurePendingSpin(ctx, req, betID, vc.Version)
	if err != nil {
		return Spin{}, err
	}
	// The rule version is now pinned in both the bet and slot row. Configuration
	// updates need not wait for CSPRNG generation or ledger settlement.
	_ = unlockAdvisory(ctx, conn, configKey, true)
	return s.completeSpin(ctx, spin)
}

// RecoverPendingSpins resumes a bounded batch of incomplete slot sagas: pending
// spins, sealed spins awaiting settlement, and accepted bets whose slot row was
// never created. The historical method name is retained for existing callers.
// Each candidate uses the same advisory and row locks as a client retry, so only
// one worker can create, generate, seal or settle it. A bad candidate does not
// block the rest of the batch; the count includes only rows this call advanced.
func (s *Service) RecoverPendingSpins(ctx context.Context, limit int) (int, error) {
	if s.games == nil || s.ledger == nil {
		return 0, errors.New("slot: game and ledger stores are required")
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	type candidate struct {
		betID    string
		spinID   string
		tenantID string
		key      string
		userID   string
		gameID   string
		roundID  string
		tableID  string
		currency string
		stake    int64
		odds     string
	}
	rows, err := s.pool.Query(ctx, `
		SELECT b.id, COALESCE(s.id, ''), b.tenant_id, bi.idempotency_key,
		       b.user_id, b.game_id, b.round_id, b.table_id, b.currency,
		       b.total_stake_minor, b.odds_snapshot->>'odds'
		FROM bets b
		JOIN bet_idempotency bi ON bi.bet_id = b.id AND bi.tenant_id = b.tenant_id
		LEFT JOIN slot_spins s ON s.bet_id = b.id
		WHERE b.game_id IN ($1, $2)
		  AND b.odds_snapshot->>'bet_type' = 'slot.spin'
		  AND ((s.bet_id IS NOT NULL AND s.status IN ($3, $4))
		       OR (s.bet_id IS NULL AND b.status = $5))
		ORDER BY COALESCE(s.created_at, b.placed_at), b.id
		LIMIT $6`, FruitMachineGameID, MahjongGameID, SpinStatusPending, SpinStatusSealed, game.BetStatusAccepted, limit)
	if err != nil {
		return 0, fmt.Errorf("slot: scan incomplete spins: %w", err)
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.betID, &c.spinID, &c.tenantID, &c.key, &c.userID, &c.gameID,
			&c.roundID, &c.tableID, &c.currency, &c.stake, &c.odds); err != nil {
			rows.Close()
			return 0, fmt.Errorf("slot: scan incomplete spin: %w", err)
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("slot: iterate incomplete spins: %w", err)
	}
	rows.Close()

	recovered := 0
	var failures []error
	for _, c := range candidates {
		if err := ctx.Err(); err != nil {
			failures = append(failures, err)
			break
		}
		version, err := parsePinnedVersion(c.odds)
		if err != nil {
			failures = append(failures, fmt.Errorf("slot: recover spin %s: %w", c.spinID, err))
			continue
		}
		req := SpinRequest{
			TenantID: c.tenantID, UserID: c.userID, RoundID: c.roundID, GameID: c.gameID,
			TableID: c.tableID, Currency: c.currency, Stake: c.stake, IdempotencyKey: c.key,
		}
		advanced, err := s.recoverSpin(ctx, c.betID, req, version)
		if err != nil {
			failures = append(failures, fmt.Errorf("slot: recover spin %s: %w", c.spinID, err))
			continue
		}
		if advanced {
			recovered++
		}
	}
	return recovered, errors.Join(failures...)
}

func (s *Service) recoverSpin(ctx context.Context, betID string, req SpinRequest, version int64) (bool, error) {
	conn, spinKey, err := s.acquireSpinLock(ctx, req.TenantID, req.IdempotencyKey)
	if err != nil {
		return false, err
	}
	defer releaseSpinLock(ctx, conn, spinKey)
	spin, found, err := s.lockSpinByKey(ctx, conn, req.TenantID, req.IdempotencyKey)
	if err != nil {
		return false, err
	}
	if found {
		if spin.BetID != betID || !spin.matches(req) {
			return false, errors.New("slot: idempotency key recovered with a different spin request")
		}
	} else {
		spin, err = s.ensurePendingSpin(ctx, req, betID, version)
		if err != nil {
			return false, err
		}
	}
	before := spin.Status
	completed, err := s.completeSpin(ctx, spin)
	if err != nil {
		return false, err
	}
	return before != completed.Status, nil
}

func validateSpinRequest(req SpinRequest) error {
	if req.TenantID == "" || req.UserID == "" || req.RoundID == "" || req.TableID == "" || req.Currency == "" || req.IdempotencyKey == "" {
		return errors.New("slot: tenant, user, round, table, currency and idempotency_key are required")
	}
	if req.GameID != FruitMachineGameID && req.GameID != MahjongGameID {
		return fmt.Errorf("slot: unsupported game_id %q", req.GameID)
	}
	if req.Stake <= 0 {
		return errors.New("slot: stake must be positive")
	}
	return nil
}

func validateStakeForPool(cfg Config, stake int64) error {
	if err := validateStakeUnit(cfg, stake); err != nil {
		return err
	}
	maxMultiplier := int64(0)
	for _, symbol := range cfg.Symbols {
		if symbol.TripleMultiplierBps > maxMultiplier {
			maxMultiplier = symbol.TripleMultiplierBps
		}
	}
	if maxMultiplier <= 0 {
		return errors.New("slot: stake exceeds configured prize pool")
	}
	oneLine, err := multiplyStake(stake, maxMultiplier)
	if err != nil {
		return err
	}
	if oneLine > cfg.PrizePoolMinor/3 {
		return errors.New("slot: worst-case prize exceeds configured prize pool")
	}
	return nil
}

func (s *Service) ensurePendingSpin(ctx context.Context, req SpinRequest, betID string, version int64) (Spin, error) {
	vc, err := s.ConfigVersion(ctx, req.TenantID, req.GameID, version)
	if err != nil {
		return Spin{}, err
	}
	spin := Spin{
		ID: ulid.Make().String(), TenantID: req.TenantID, UserID: req.UserID, BetID: betID,
		GameID: req.GameID, ConfigID: vc.ID, RuleVersion: version, Currency: req.Currency,
		StakeMinor: req.Stake, Status: SpinStatusPending, CreatedAt: time.Now().UTC(), Lines: []WinningLine{},
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO slot_spins (id, tenant_id, user_id, bet_id, game_id, config_id, rule_version, currency, stake_minor, status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		ON CONFLICT (bet_id) DO NOTHING`,
		spin.ID, spin.TenantID, spin.UserID, spin.BetID, spin.GameID, spin.ConfigID, spin.RuleVersion,
		spin.Currency, spin.StakeMinor, spin.Status)
	if err != nil {
		return Spin{}, fmt.Errorf("slot: insert pending spin: %w", err)
	}
	return s.loadSpin(ctx, req.TenantID, spin.ID)
}

func (s *Service) completeSpin(ctx context.Context, spin Spin) (Spin, error) {
	if spin.Status == SpinStatusSettled {
		return spin, nil
	}
	if spin.Status == SpinStatusPending {
		vc, err := s.ConfigVersion(ctx, spin.TenantID, spin.GameID, spin.RuleVersion)
		if err != nil {
			return Spin{}, err
		}
		result, err := generateResult(vc.Config, spin.StakeMinor, s.random)
		if err != nil {
			return Spin{}, err
		}
		hash, err := hashResult(result)
		if err != nil {
			return Spin{}, err
		}
		gridJSON, _ := json.Marshal(result.Grid)
		linesJSON, _ := json.Marshal(result.Lines)
		tag, err := s.pool.Exec(ctx, `
			UPDATE slot_spins SET status = $2, grid = $3::jsonb, lines = $4::jsonb, payout_minor = $5, result_hash = $6, sealed_at = now()
			WHERE id = $1 AND tenant_id = $7 AND status = $8`,
			spin.ID, SpinStatusSealed, string(gridJSON), string(linesJSON), result.PayoutMinor, hash, spin.TenantID, SpinStatusPending)
		if err != nil {
			return Spin{}, fmt.Errorf("slot: seal result: %w", err)
		}
		if tag.RowsAffected() == 0 {
			// Another recovery worker sealed it first; adopt that result.
			sealed, err := s.loadSpin(ctx, spin.TenantID, spin.ID)
			if err != nil {
				return Spin{}, err
			}
			if sealed.Status == SpinStatusPending {
				return Spin{}, errors.New("slot: concurrent seal did not commit")
			}
			spin = sealed
		} else {
			spin.Status = SpinStatusSealed
			spin.Grid = result.Grid
			spin.Lines = result.Lines
			spin.PayoutMinor = result.PayoutMinor
			spin.ResultHash = hash
			now := time.Now().UTC()
			spin.SealedAt = &now
		}
	}
	if spin.Status != SpinStatusSealed {
		return Spin{}, fmt.Errorf("slot: invalid spin status %d", spin.Status)
	}
	if err := s.games.SettleBet(ctx, s.ledger, spin.TenantID, spin.BetID, spin.PayoutMinor > 0, spin.PayoutMinor); err != nil {
		return Spin{}, err
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE slot_spins SET status = $2, settled_at = now() WHERE id = $1 AND tenant_id = $3 AND status = $4`,
		spin.ID, SpinStatusSettled, spin.TenantID, SpinStatusSealed); err != nil {
		return Spin{}, fmt.Errorf("slot: mark settled: %w", err)
	}
	spin.Status = SpinStatusSettled
	now := time.Now().UTC()
	spin.SettledAt = &now
	return s.loadSpin(ctx, spin.TenantID, spin.ID)
}

// GetSpin returns only the requesting player's sealed result. There is no
// ordinary backend preview endpoint; pending results always fail closed.
func (s *Service) GetSpin(ctx context.Context, tenantID, spinID, userID string) (Spin, error) {
	if tenantID == "" || spinID == "" || userID == "" {
		return Spin{}, ErrSpinNotFound
	}
	spin, err := s.loadSpin(ctx, tenantID, spinID)
	if err != nil {
		return Spin{}, err
	}
	if spin.UserID != userID {
		return Spin{}, ErrSpinNotFound
	}
	if spin.Status == SpinStatusPending {
		return Spin{}, ErrResultNotReady
	}
	return spin, nil
}

// Stats returns aggregate settled/sealed statistics for operational math checks.
func (s *Service) Stats(ctx context.Context, tenantID, gameID string) (Stats, error) {
	stats := Stats{GameID: gameID}
	err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE status = 1),
		       COUNT(*) FILTER (WHERE status = 3),
		       COUNT(*) FILTER (WHERE status IN (2,3) AND jsonb_array_length(lines) > 0),
		       COALESCE(SUM(stake_minor) FILTER (WHERE status IN (2,3)), 0),
		       COALESCE(SUM(payout_minor) FILTER (WHERE status IN (2,3)), 0)
		FROM slot_spins WHERE tenant_id = $1 AND game_id = $2`, tenantID, gameID).Scan(
		&stats.Spins, &stats.Pending, &stats.Settled, &stats.Hits, &stats.StakeMinor, &stats.PayoutMinor)
	if err != nil {
		return Stats{}, fmt.Errorf("slot: stats: %w", err)
	}
	if stats.StakeMinor > 0 {
		stats.ActualRTP = float64(stats.PayoutMinor) / float64(stats.StakeMinor)
	}
	if stats.Spins-stats.Pending > 0 {
		stats.ActualHitRate = float64(stats.Hits) / float64(stats.Spins-stats.Pending)
	}
	return stats, nil
}

func (s *Service) lockSpinByKey(ctx context.Context, conn *pgxpool.Conn, tenantID, key string) (Spin, bool, error) {
	var spinID string
	err := conn.QueryRow(ctx, `
		SELECT s.id FROM slot_spins s
		JOIN bet_idempotency bi ON bi.bet_id = s.bet_id AND bi.tenant_id = s.tenant_id
		WHERE bi.tenant_id = $1 AND bi.idempotency_key = $2
		FOR UPDATE OF s`, tenantID, key).Scan(&spinID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Spin{}, false, nil
	}
	if err != nil {
		return Spin{}, false, fmt.Errorf("slot: lock spin by key: %w", err)
	}
	spin, err := s.loadSpin(ctx, tenantID, spinID)
	return spin, err == nil, err
}

func (s *Service) findBetByKey(ctx context.Context, req SpinRequest) (string, int64, bool, error) {
	var betID, odds string
	err := s.pool.QueryRow(ctx, `
		SELECT b.id, b.odds_snapshot->>'odds'
		FROM bets b JOIN bet_idempotency bi ON bi.bet_id = b.id AND bi.tenant_id = b.tenant_id
		WHERE bi.tenant_id = $1 AND bi.idempotency_key = $2`, req.TenantID, req.IdempotencyKey).Scan(&betID, &odds)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, fmt.Errorf("slot: find bet by key: %w", err)
	}
	version, err := parsePinnedVersion(odds)
	if err != nil {
		return "", 0, false, err
	}
	var userID, gameID, currency, roundID, tableID string
	var stake int64
	if err := s.pool.QueryRow(ctx, `
		SELECT user_id, game_id, currency, total_stake_minor, round_id, table_id FROM bets WHERE id = $1 AND tenant_id = $2`,
		betID, req.TenantID).Scan(&userID, &gameID, &currency, &stake, &roundID, &tableID); err != nil {
		return "", 0, false, fmt.Errorf("slot: load pinned bet: %w", err)
	}
	if userID != req.UserID || gameID != req.GameID || currency != req.Currency || stake != req.Stake || roundID != req.RoundID || tableID != req.TableID {
		return "", 0, false, errors.New("slot: idempotency key reused with a different spin request")
	}
	return betID, version, true, nil
}

func parsePinnedVersion(odds string) (int64, error) {
	if !strings.HasPrefix(odds, "slot:") {
		return 0, fmt.Errorf("slot: bet %q has no slot rule version", odds)
	}
	version, err := strconv.ParseInt(strings.TrimPrefix(odds, "slot:"), 10, 64)
	if err != nil || version <= 0 {
		return 0, fmt.Errorf("slot: invalid pinned rule version %q", odds)
	}
	return version, nil
}

func (s *Service) loadSpin(ctx context.Context, tenantID, spinID string) (Spin, error) {
	var spin Spin
	var gridJSON, linesJSON []byte
	var sealedAt, settledAt sql.NullTime
	err := s.pool.QueryRow(ctx, `
		SELECT id, tenant_id, user_id, bet_id, game_id, config_id, rule_version, currency, stake_minor,
		       status, COALESCE(grid, '[]'::jsonb), COALESCE(lines, '[]'::jsonb),
		       COALESCE(payout_minor, 0), COALESCE(result_hash, ''), created_at, sealed_at, settled_at
		FROM slot_spins WHERE id = $1 AND tenant_id = $2`, spinID, tenantID).Scan(
		&spin.ID, &spin.TenantID, &spin.UserID, &spin.BetID, &spin.GameID, &spin.ConfigID, &spin.RuleVersion,
		&spin.Currency, &spin.StakeMinor, &spin.Status, &gridJSON, &linesJSON, &spin.PayoutMinor, &spin.ResultHash,
		&spin.CreatedAt, &sealedAt, &settledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Spin{}, ErrSpinNotFound
	}
	if err != nil {
		return Spin{}, fmt.Errorf("slot: load spin: %w", err)
	}
	if err := json.Unmarshal(gridJSON, &spin.Grid); err != nil {
		return Spin{}, fmt.Errorf("slot: decode grid: %w", err)
	}
	if err := json.Unmarshal(linesJSON, &spin.Lines); err != nil {
		return Spin{}, fmt.Errorf("slot: decode lines: %w", err)
	}
	if sealedAt.Valid {
		value := sealedAt.Time.UTC()
		spin.SealedAt = &value
	}
	if settledAt.Valid {
		value := settledAt.Time.UTC()
		spin.SettledAt = &value
	}
	spin.CreatedAt = spin.CreatedAt.UTC()
	return spin, nil
}

func (spin Spin) matches(req SpinRequest) bool {
	return spin.UserID == req.UserID && spin.GameID == req.GameID && spin.Currency == req.Currency && spin.StakeMinor == req.Stake
}

func configLockKey(tenantID, gameID string) string {
	return fmt.Sprintf("slot:config:%d:%s:%d:%s", len(tenantID), tenantID, len(gameID), gameID)
}

func spinLockKey(tenantID, key string) string {
	return fmt.Sprintf("slot:spin:%d:%s:%d:%s", len(tenantID), tenantID, len(key), key)
}

func advisoryUnlockContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

func (s *Service) acquireSpinLock(ctx context.Context, tenantID, key string) (*pgxpool.Conn, string, error) {
	conn, err := s.acquireLock(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("slot: acquire spin lock: %w", err)
	}
	spinKey := spinLockKey(tenantID, key)
	if err := lockAdvisory(ctx, conn, spinKey, false); err != nil {
		conn.Release()
		return nil, "", err
	}
	return conn, spinKey, nil
}

func releaseSpinLock(ctx context.Context, conn *pgxpool.Conn, spinKey string) {
	unlockCtx, cancel := advisoryUnlockContext(ctx)
	_ = unlockAdvisory(unlockCtx, conn, spinKey, false)
	cancel()
	conn.Release()
}

func lockAdvisory(ctx context.Context, conn *pgxpool.Conn, key string, shared bool) error {
	function := "pg_advisory_lock"
	if shared {
		function = "pg_advisory_lock_shared"
	}
	if _, err := conn.Exec(ctx, "SELECT "+function+"(hashtextextended($1, 0))", key); err != nil {
		return fmt.Errorf("slot: advisory lock: %w", err)
	}
	return nil
}

func unlockAdvisory(ctx context.Context, conn *pgxpool.Conn, key string, shared bool) error {
	function := "pg_advisory_unlock"
	if shared {
		function = "pg_advisory_unlock_shared"
	}
	_, err := conn.Exec(ctx, "SELECT "+function+"(hashtextextended($1, 0))", key)
	return err
}
