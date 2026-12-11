package tablegame

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store implements table-round persistence and the DrawLifecycle seam.
type Store struct {
	pool         *pgxpool.Pool
	random       io.Reader
	drawProvider DrawProvider
	catalog      AcceptanceCatalog
	betPolicy    BetPolicy
	mu           sync.Mutex
}

// NewStore creates a tablegame store. The caller owns pool lifetime.
func NewStore(pool *pgxpool.Pool, options ...Option) *Store {
	s := &Store{
		pool: pool, random: rand.Reader,
	}
	for _, option := range options {
		option(s)
	}
	return s
}

var _ DrawLifecycle = (*Store)(nil)

// CreateRound inserts a scheduled round after validating the shared table.
func (s *Store) CreateRound(ctx context.Context, spec RoundSpec) (Round, error) {
	if spec.ID == "" || spec.TenantID == "" || spec.TableID == "" || spec.GameID == "" {
		return Round{}, errors.New("tablegame: id, tenant_id, table_id and game_id are required")
	}
	if spec.RoundNo <= 0 {
		return Round{}, errors.New("tablegame: round_no must be positive")
	}
	if spec.OpenedAt.IsZero() || spec.LockAt.IsZero() || spec.LockAt.Before(spec.OpenedAt) {
		return Round{}, errors.New("tablegame: lock_at must not precede opened_at")
	}
	if !spec.DrawAt.IsZero() && spec.DrawAt.Before(spec.LockAt) {
		return Round{}, errors.New("tablegame: draw_at must not precede lock_at")
	}
	roundGame, err := ResolveGame(spec.GameID)
	if err != nil {
		return Round{}, err
	}
	var tableGame string
	var tableStatus int16
	if err := s.pool.QueryRow(ctx, `
		SELECT game_id, status FROM game_tables WHERE id = $1 AND tenant_id = $2`,
		spec.TableID, spec.TenantID).Scan(&tableGame, &tableStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Round{}, fmt.Errorf("tablegame: table not found")
		}
		return Round{}, fmt.Errorf("tablegame: load table: %w", err)
	}
	if tableStatus != 1 {
		return Round{}, errors.New("tablegame: table is not open")
	}
	tableGameType, err := ResolveGame(tableGame)
	if err != nil {
		return Round{}, fmt.Errorf("tablegame: resolve table game: %w", err)
	}
	if tableGameType != roundGame {
		return Round{}, errors.New("tablegame: round game does not match table")
	}
	var drawAt any
	if !spec.DrawAt.IsZero() {
		drawAt = spec.DrawAt
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO table_rounds
			(id, tenant_id, table_id, game_id, round_no, status, opened_at, lock_at, draw_at)
		VALUES ($1,$2,$3,$4,$5,'scheduled',$6,$7,$8)`,
		spec.ID, spec.TenantID, spec.TableID, spec.GameID, spec.RoundNo, spec.OpenedAt, spec.LockAt, drawAt); err != nil {
		return Round{}, fmt.Errorf("tablegame: create round: %w", err)
	}
	return s.GetRound(ctx, spec.TenantID, spec.ID)
}

// WithTableLock serializes cross-instance round creation and lifecycle work for
// one table. The callback may use the store's normal pool-backed methods.
func (s *Store) WithTableLock(ctx context.Context, tenantID, tableID string, fn func() error) error {
	if fn == nil {
		return errors.New("tablegame: table lock callback is required")
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("tablegame: acquire table lock: %w", err)
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("tablegame: begin table lock: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, tenantID+":"+tableID); err != nil {
		return fmt.Errorf("tablegame: lock table: %w", err)
	}
	if err := fn(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// GetRound returns one tenant-scoped round with its sealed result, if any.
func (s *Store) GetRound(ctx context.Context, tenantID, roundID string) (Round, error) {
	return getRound(ctx, s.pool, tenantID, roundID)
}

// roundQuerier is satisfied by both *pgxpool.Pool and pgx.Tx. Callers holding
// a transaction must read through it: taking a second pool connection while
// the transaction (and possibly a row lock) is open deadlocks small pools.
type roundQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func getRound(ctx context.Context, q roundQuerier, tenantID, roundID string) (Round, error) {
	row := q.QueryRow(ctx, `
		SELECT id, tenant_id, table_id, game_id, round_no, status, opened_at, lock_at,
		       draw_at, sealed_at, settled_at, voided_at, result, result_hash, shoe_id, shoe_position
		FROM table_rounds WHERE id = $1 AND tenant_id = $2`, roundID, tenantID)
	round, err := scanRound(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Round{}, ErrRoundNotFound
	}
	if err != nil {
		return Round{}, fmt.Errorf("tablegame: get round: %w", err)
	}
	return round, nil
}

// OpenRound moves scheduled -> open. Replays in open are successful no-ops.
func (s *Store) OpenRound(ctx context.Context, tenantID, roundID string) (Round, error) {
	return s.transition(ctx, tenantID, roundID, StatusScheduled, StatusOpen)
}

// LockRound moves open -> locked and is the betting-closure boundary.
func (s *Store) LockRound(ctx context.Context, tenantID, roundID string) (Round, error) {
	return s.transition(ctx, tenantID, roundID, StatusOpen, StatusLocked)
}

func (s *Store) transition(ctx context.Context, tenantID, roundID string, from, to RoundStatus) (Round, error) {
	current, err := s.GetRound(ctx, tenantID, roundID)
	if err != nil {
		return Round{}, err
	}
	if current.Status == to {
		return current, nil
	}
	if !current.Status.CanTransitionTo(to) {
		return Round{}, invalidTransition(current.Status, to)
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE table_rounds SET status = $3
		WHERE id = $1 AND tenant_id = $2 AND status = $4`, roundID, tenantID, to, from)
	if err != nil {
		return Round{}, fmt.Errorf("tablegame: transition %s -> %s: %w", from, to, err)
	}
	if tag.RowsAffected() == 0 {
		latest, getErr := s.GetRound(ctx, tenantID, roundID)
		if getErr == nil && latest.Status == to {
			return latest, nil
		}
		return Round{}, invalidTransition(current.Status, to)
	}
	return s.GetRound(ctx, tenantID, roundID)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRound(row rowScanner) (Round, error) {
	var round Round
	var drawAt, sealedAt, settledAt, voidedAt sql.NullTime
	var resultJSON []byte
	var resultHash, shoeID sql.NullString
	if err := row.Scan(
		&round.ID, &round.TenantID, &round.TableID, &round.GameID, &round.RoundNo, &round.Status,
		&round.OpenedAt, &round.LockAt, &drawAt, &sealedAt, &settledAt, &voidedAt,
		&resultJSON, &resultHash, &shoeID, &round.ShoePosition,
	); err != nil {
		return Round{}, err
	}
	round.DrawAt = nullableTime(drawAt)
	round.SealedAt = nullableTime(sealedAt)
	round.SettledAt = nullableTime(settledAt)
	round.VoidedAt = nullableTime(voidedAt)
	round.ShoeID = shoeID.String
	if resultJSON == nil {
		return round, nil
	}
	var draw Draw
	if err := json.Unmarshal(resultJSON, &draw); err != nil {
		return Round{}, fmt.Errorf("tablegame: decode result: %w", err)
	}
	game, err := ResolveGame(round.GameID)
	if err != nil {
		return Round{}, err
	}
	engine, err := NewEngine(game)
	if err != nil {
		return Round{}, err
	}
	outcome, err := engine.Outcome(draw)
	if err != nil {
		return Round{}, err
	}
	sealed := time.Time{}
	if sealedAt.Valid {
		sealed = sealedAt.Time
	}
	round.Result = &SealedResult{
		Draw: draw, Outcome: outcome, Hash: resultHash.String,
		SealedAt: sealed, ShoeID: shoeID.String, ShoePosition: round.ShoePosition,
	}
	return round, nil
}

func nullableTime(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	t := value.Time
	return &t
}

func newShoeID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}
