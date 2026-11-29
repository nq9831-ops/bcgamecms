// Package draw implements the shared lifecycle and immutable result vault for
// self-operated draw games. It deliberately contains no game-specific rules.
package draw

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrInvalidInput          = errors.New("draw: invalid input")
	ErrInvalidTransition     = errors.New("draw: invalid state transition")
	ErrCommitmentMismatch    = errors.New("draw: reveal does not match commitment")
	ErrRefunderNotConfigured = errors.New("draw: void refunder is not configured")
	identifierPattern        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	commitmentHexPattern     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	serverSeedHexPattern     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	nonceHexPattern          = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

type Status string

const (
	StatusUpcoming        Status = "upcoming"
	StatusBettingOpen     Status = "betting_open"
	StatusBettingClosed   Status = "betting_closed"
	StatusDrawPending     Status = "draw_pending"
	StatusResultPublished Status = "result_published"
	StatusSettling        Status = "settling"
	StatusSettled         Status = "settled"
	StatusVoided          Status = "voided"
)

type CreateDrawInput struct {
	ID              string
	TenantID        string
	GameID          string
	TableID         string
	PeriodNo        int64
	RoundNo         int64
	Result          string
	BettingOpensAt  time.Time
	BettingClosesAt time.Time
	DrawAt          time.Time
	// BeforeCommit optionally writes game-specific sealed metadata in the same
	// transaction as the draw and its result. It must not commit the transaction.
	BeforeCommit func(tx pgx.Tx) error
}

// Draw is the safe metadata projection used by ordinary admin list/detail
// endpoints. It intentionally has no result, reveal, server seed, or nonce.
type Draw struct {
	ID              string     `json:"id"`
	TenantID        string     `json:"tenant_id"`
	GameID          string     `json:"game_id"`
	TableID         string     `json:"table_id"`
	PeriodNo        int64      `json:"period_no"`
	RoundNo         int64      `json:"round_no"`
	Status          Status     `json:"status"`
	Commitment      string     `json:"commitment"`
	BettingOpensAt  time.Time  `json:"betting_opens_at"`
	BettingClosesAt time.Time  `json:"betting_closes_at"`
	DrawAt          time.Time  `json:"draw_at"`
	RevealedAt      *time.Time `json:"revealed_at,omitempty"`
	VoidedAt        *time.Time `json:"voided_at,omitempty"`
	VoidReason      *string    `json:"void_reason,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

type RevealedDraw struct {
	Draw
	Result     string `json:"result"`
	ServerSeed string `json:"server_seed"`
	Nonce      string `json:"nonce"`
}

// Refunder writes a durable refund intent using the supplied transaction.
// Implementations must not commit or roll back the transaction. Any error
// aborts the void, so game-specific refund settlement can be integrated later
// without leaving a draw voided while its refund intent is missing.
type Refunder interface {
	RefundDraw(ctx context.Context, tx pgx.Tx, draw Draw, reason string) error
}

// ActorRefunder optionally receives the trusted administrative actor so the
// refund and its audit can be committed atomically with the void.
type ActorRefunder interface {
	RefundDrawWithActor(ctx context.Context, tx pgx.Tx, draw Draw, reason, actor string) error
}

type Store struct {
	pool     *pgxpool.Pool
	schema   string
	refunder Refunder
}

// NewStore accepts an optional schema. With no schema it preserves the
// connection's search_path, matching the other domain stores.
func NewStore(pool *pgxpool.Pool, schema ...string) (*Store, error) {
	if pool == nil {
		return nil, errors.New("draw: nil pool")
	}
	if len(schema) > 1 {
		return nil, errors.New("draw: at most one schema is allowed")
	}
	if len(schema) == 1 && !identifierPattern.MatchString(schema[0]) {
		return nil, errors.New("draw: invalid schema")
	}
	s := &Store{pool: pool}
	if len(schema) == 1 {
		s.schema = schema[0]
	}
	return s, nil
}

// WithRefunder returns a shallow copy that voids draws through refunder.
// The original store remains fail-closed.
func (s *Store) WithRefunder(refunder Refunder) *Store {
	clone := *s
	clone.refunder = refunder
	return &clone
}

func (s *Store) table(name string) string {
	if s.schema == "" {
		return pgx.Identifier{name}.Sanitize()
	}
	return pgx.Identifier{s.schema, name}.Sanitize()
}

func (s *Store) CreateDraw(ctx context.Context, input CreateDrawInput) (Draw, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Draw{}, err
	}
	defer tx.Rollback(ctx)
	draw, err := s.CreateDrawTx(ctx, tx, input)
	if err != nil {
		return Draw{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Draw{}, err
	}
	return draw, nil
}

// CreateDrawTx creates the draw and vault result inside the caller's transaction.
func (s *Store) CreateDrawTx(ctx context.Context, tx pgx.Tx, input CreateDrawInput) (Draw, error) {
	if err := validateCreateInput(input); err != nil {
		return Draw{}, err
	}
	serverSeed, err := randomHex(32)
	if err != nil {
		return Draw{}, fmt.Errorf("draw: generate server seed: %w", err)
	}
	nonce, err := randomHex(16)
	if err != nil {
		return Draw{}, fmt.Errorf("draw: generate nonce: %w", err)
	}
	commitment := computeCommitment(input, serverSeed, nonce)

	draw, err := scanDraw(tx.QueryRow(ctx, `
		INSERT INTO `+s.table("draws")+`
			(id, tenant_id, game_id, table_id, period_no, round_no, status, commitment,
			 betting_opens_at, betting_closes_at, draw_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		RETURNING `+drawColumns("")+``,
		input.ID, input.TenantID, input.GameID, input.TableID, input.PeriodNo, input.RoundNo,
		StatusUpcoming, commitment, input.BettingOpensAt, input.BettingClosesAt, input.DrawAt))
	if err != nil {
		return Draw{}, err
	}
	if _, err := tx.Exec(ctx, `SET LOCAL draw.vault_access = 'on'`); err != nil {
		return Draw{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO `+s.table("draw_results")+` (draw_id, result, server_seed, nonce, commitment)
		VALUES ($1,$2,$3,$4,$5)`, input.ID, input.Result, serverSeed, nonce, commitment); err != nil {
		return Draw{}, err
	}
	if input.BeforeCommit != nil {
		if err := input.BeforeCommit(tx); err != nil {
			return Draw{}, err
		}
	}
	return draw, nil
}

func (s *Store) GetDraw(ctx context.Context, tenantID, drawID string) (Draw, error) {
	return scanDraw(s.pool.QueryRow(ctx, `SELECT `+drawColumns("d")+` FROM `+s.table("draws")+` d WHERE d.tenant_id=$1 AND d.id=$2`, tenantID, drawID))
}

func (s *Store) ListDraws(ctx context.Context, tenantID string, limit int) ([]Draw, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrInvalidInput
	}
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 200 {
		return nil, ErrInvalidInput
	}
	rows, err := s.pool.Query(ctx, `SELECT `+drawColumns("d")+` FROM `+s.table("draws")+` d WHERE d.tenant_id=$1 ORDER BY d.created_at DESC, d.id DESC LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Draw, 0, limit)
	for rows.Next() {
		item, err := scanDraw(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// OpenTx activates an upcoming draw inside the caller's transaction. Games use
// it from CreateDrawInput.BeforeCommit so a sealed result and its betting window
// become visible together; a crash then rolls back the draw row instead of
// leaving an unopened round that no retry can reclaim.
// It returns pgx.ErrNoRows when the draw is not activatable yet.
func (s *Store) OpenTx(ctx context.Context, tx pgx.Tx, tenantID, drawID string) (Draw, error) {
	return scanDraw(tx.QueryRow(ctx, `
		UPDATE `+s.table("draws")+` d SET status=$3, updated_at=now()
		WHERE d.tenant_id=$1 AND d.id=$2 AND d.status='upcoming'
			  AND now() > d.betting_opens_at
		RETURNING `+drawColumns(""), tenantID, drawID, StatusBettingOpen))
}

// GetCurrentDraw returns the newest active draw for a table, falling back to
// its newest terminal draw. The table predicate is applied by the database so
// activity on other tables cannot hide this table's current period.
func (s *Store) GetCurrentDraw(ctx context.Context, tenantID, tableID string) (Draw, error) {
	return scanDraw(s.pool.QueryRow(ctx, `
		SELECT `+drawColumns("d")+` FROM `+s.table("draws")+` d
		WHERE d.tenant_id=$1 AND d.table_id=$2
		ORDER BY (d.status IN ('upcoming','betting_open','betting_closed','draw_pending','result_published','settling')) DESC,
		         d.created_at DESC, d.id DESC
		LIMIT 1`, tenantID, tableID))
}

// GetActiveDraw returns the newest draw for a table that can still advance.
func (s *Store) GetActiveDraw(ctx context.Context, tenantID, tableID string) (Draw, error) {
	return scanDraw(s.pool.QueryRow(ctx, `
		SELECT `+drawColumns("d")+` FROM `+s.table("draws")+` d
		WHERE d.tenant_id=$1 AND d.table_id=$2
		  AND d.status IN ('upcoming','betting_open','betting_closed','draw_pending','result_published','settling')
		ORDER BY d.created_at DESC, d.id DESC
		LIMIT 1`, tenantID, tableID))
}

// ListTableDraws returns a bounded newest-first page for one table. Callers must
// not substitute a tenant-wide list followed by client-side table filtering.
func (s *Store) ListTableDraws(ctx context.Context, tenantID, tableID string, limit int) ([]Draw, error) {
	if strings.TrimSpace(tenantID) == "" || strings.TrimSpace(tableID) == "" {
		return nil, ErrInvalidInput
	}
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 500 {
		return nil, ErrInvalidInput
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+drawColumns("d")+` FROM `+s.table("draws")+` d
		WHERE d.tenant_id=$1 AND d.table_id=$2
		ORDER BY d.round_no DESC, d.id DESC LIMIT $3`, tenantID, tableID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Draw, 0, limit)
	for rows.Next() {
		item, err := scanDraw(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) Commit(ctx context.Context, tenantID, drawID string) (Draw, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Draw{}, err
	}
	defer tx.Rollback(ctx)
	draw, err := s.CommitTx(ctx, tx, tenantID, drawID)
	if err != nil {
		return Draw{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Draw{}, err
	}
	return draw, nil
}

// CommitTx opens betting inside the caller's transaction. Unlike OpenTx it
// reports ErrInvalidTransition when the window has not opened yet.
func (s *Store) CommitTx(ctx context.Context, tx pgx.Tx, tenantID, drawID string) (Draw, error) {
	draw, err := s.OpenTx(ctx, tx, tenantID, drawID)
	if err == nil {
		return draw, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Draw{}, err
	}
	current, err := s.GetDrawForUpdateTx(ctx, tx, tenantID, drawID)
	if err != nil {
		return Draw{}, err
	}
	ready, err := s.drawTimePassedTx(ctx, tx, tenantID, drawID, "betting_opens_at")
	if err != nil {
		return Draw{}, err
	}
	if !ready || current.Status != StatusBettingOpen {
		return Draw{}, ErrInvalidTransition
	}
	return current, nil
}

func (s *Store) CloseBetting(ctx context.Context, tenantID, drawID string) (Draw, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Draw{}, err
	}
	defer tx.Rollback(ctx)
	draw, err := s.CloseBettingTx(ctx, tx, tenantID, drawID)
	if err != nil {
		return Draw{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Draw{}, err
	}
	return draw, nil
}

// CloseBettingTx closes betting inside the caller's transaction.
func (s *Store) CloseBettingTx(ctx context.Context, tx pgx.Tx, tenantID, drawID string) (Draw, error) {
	draw, err := scanDraw(tx.QueryRow(ctx, `
		UPDATE `+s.table("draws")+` d SET status=$3, updated_at=now()
		WHERE d.tenant_id=$1 AND d.id=$2 AND d.status='betting_open'
			  AND now() > d.betting_closes_at
		RETURNING `+drawColumns(""), tenantID, drawID, StatusBettingClosed))
	if err == nil {
		return draw, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Draw{}, err
	}
	current, err := s.GetDrawForUpdateTx(ctx, tx, tenantID, drawID)
	if err != nil {
		return Draw{}, err
	}
	ready, err := s.drawTimePassedTx(ctx, tx, tenantID, drawID, "betting_closes_at")
	if err != nil {
		return Draw{}, err
	}
	if !ready || current.Status != StatusBettingClosed {
		return Draw{}, ErrInvalidTransition
	}
	return current, nil
}

func (s *Store) Reveal(ctx context.Context, tenantID, drawID string) (RevealedDraw, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RevealedDraw{}, err
	}
	defer tx.Rollback(ctx)
	revealed, err := s.RevealTx(ctx, tx, tenantID, drawID)
	if err != nil {
		return RevealedDraw{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RevealedDraw{}, err
	}
	return revealed, nil
}

// RevealTx publishes and reveals a draw inside the caller's transaction.
func (s *Store) RevealTx(ctx context.Context, tx pgx.Tx, tenantID, drawID string) (RevealedDraw, error) {
	return s.revealTx(ctx, tx, tenantID, drawID, true)
}

// MarkSettled advances a revealed draw after tablegame settlement commits. It is
// idempotent and refuses to settle a draw whose result has not been published.
func (s *Store) MarkSettled(ctx context.Context, tenantID, drawID string) (Draw, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Draw{}, err
	}
	defer tx.Rollback(ctx)
	current, err := s.getDrawTx(ctx, tx, tenantID, drawID)
	if err != nil {
		return Draw{}, err
	}
	if current.Status == StatusSettled {
		if err := tx.Commit(ctx); err != nil {
			return Draw{}, err
		}
		return current, nil
	}
	if current.Status != StatusResultPublished && current.Status != StatusSettling {
		return Draw{}, ErrInvalidTransition
	}
	ready, err := s.drawTimePassedTx(ctx, tx, tenantID, drawID, "draw_at")
	if err != nil {
		return Draw{}, err
	}
	if !ready || current.RevealedAt == nil {
		return Draw{}, ErrInvalidTransition
	}
	settled, err := scanDraw(tx.QueryRow(ctx, `
		UPDATE `+s.table("draws")+` SET status='settled', updated_at=now()
		WHERE id=$1 AND tenant_id=$2 AND status IN ('result_published','settling')
		RETURNING `+drawColumns(""), drawID, tenantID))
	if err != nil {
		return Draw{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Draw{}, err
	}
	return settled, nil
}

// SettleDraw serializes the complete settlement with Void and other settlers.
// Unlike MarkSettled it keeps the draw row lock across the caller's payout
// callback, so crash games can settle bets and wallet movements in the same
// transaction. Wallet implementations use their own idempotent journals; a
// callback error rolls back all draw/bet state changes for replay.
func (s *Store) SettleDraw(ctx context.Context, tenantID, drawID string, settle func(context.Context, pgx.Tx, RevealedDraw) error) error {
	if settle == nil {
		return ErrInvalidInput
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	current, err := s.getDrawTx(ctx, tx, tenantID, drawID)
	if err != nil {
		return err
	}
	if current.Status == StatusSettled {
		return tx.Commit(ctx)
	}
	if current.Status != StatusResultPublished && current.Status != StatusSettling {
		return ErrInvalidTransition
	}
	revealed, err := s.revealTx(ctx, tx, tenantID, drawID, current.Status == StatusResultPublished)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE `+s.table("draws")+` SET status='settling', updated_at=now()
		WHERE tenant_id=$1 AND id=$2 AND status='result_published'`, tenantID, drawID); err != nil {
		return err
	}
	if err := settle(ctx, tx, revealed); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE `+s.table("draws")+` SET status='settled', updated_at=now()
		WHERE tenant_id=$1 AND id=$2 AND status='settling'`, tenantID, drawID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) Void(ctx context.Context, tenantID, drawID, reason string) (Draw, error) {
	return s.VoidWithActor(ctx, tenantID, drawID, reason, "")
}

// VoidWithActor is Void with a trusted actor for transactional domain auditing.
func (s *Store) VoidWithActor(ctx context.Context, tenantID, drawID, reason, actor string) (Draw, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 500 {
		return Draw{}, ErrInvalidInput
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Draw{}, err
	}
	defer tx.Rollback(ctx)
	current, err := s.getDrawTx(ctx, tx, tenantID, drawID)
	if err != nil {
		return Draw{}, err
	}
	if current.Status == StatusVoided {
		if err := tx.Commit(ctx); err != nil {
			return Draw{}, err
		}
		return current, nil
	}
	switch current.Status {
	case StatusUpcoming, StatusBettingOpen, StatusBettingClosed, StatusDrawPending, StatusResultPublished, StatusSettling, StatusSettled:
	default:
		return Draw{}, ErrInvalidTransition
	}
	if s.refunder == nil {
		return Draw{}, ErrRefunderNotConfigured
	}
	if actorRefunder, ok := s.refunder.(ActorRefunder); ok && actor != "" {
		if err := actorRefunder.RefundDrawWithActor(ctx, tx, current, reason, actor); err != nil {
			return Draw{}, fmt.Errorf("draw: write refund intent: %w", err)
		}
	} else {
		if err := s.refunder.RefundDraw(ctx, tx, current, reason); err != nil {
			return Draw{}, fmt.Errorf("draw: write refund intent: %w", err)
		}
	}
	draw, err := scanDraw(tx.QueryRow(ctx, `
		UPDATE `+s.table("draws")+` d
		SET status='voided', voided_at=now(), void_reason=$3, updated_at=now()
		WHERE d.tenant_id=$1 AND d.id=$2 AND d.status=$4
		RETURNING `+drawColumns(""), tenantID, drawID, reason, current.Status))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Draw{}, ErrInvalidTransition
		}
		return Draw{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Draw{}, err
	}
	return draw, nil
}

// GetDrawForUpdateTx locks and returns a draw inside the caller's transaction.
func (s *Store) GetDrawForUpdateTx(ctx context.Context, tx pgx.Tx, tenantID, drawID string) (Draw, error) {
	return scanDraw(tx.QueryRow(ctx, `SELECT `+drawColumns("d")+` FROM `+s.table("draws")+` d WHERE d.tenant_id=$1 AND d.id=$2 FOR UPDATE`, tenantID, drawID))
}

func (s *Store) getDrawTx(ctx context.Context, tx pgx.Tx, tenantID, drawID string) (Draw, error) {
	return s.GetDrawForUpdateTx(ctx, tx, tenantID, drawID)
}

func (s *Store) drawTimePassedTx(ctx context.Context, tx pgx.Tx, tenantID, drawID, column string) (bool, error) {
	var ready bool
	err := tx.QueryRow(ctx, `SELECT now() > d.`+column+` FROM `+s.table("draws")+` d WHERE d.tenant_id=$1 AND d.id=$2`, tenantID, drawID).Scan(&ready)
	return ready, err
}

func (s *Store) revealTx(ctx context.Context, tx pgx.Tx, tenantID, drawID string, publish bool) (RevealedDraw, error) {
	if _, err := tx.Exec(ctx, `SET LOCAL draw.vault_access = 'on'`); err != nil {
		return RevealedDraw{}, err
	}
	if publish {
		_, err := tx.Exec(ctx, `
			UPDATE `+s.table("draws")+` d SET status='result_published', revealed_at=now(), updated_at=now()
			WHERE d.tenant_id=$1 AND d.id=$2 AND d.status='betting_closed'
			  AND now() > d.draw_at`, tenantID, drawID)
		if err != nil {
			return RevealedDraw{}, err
		}
	}
	var draw Draw
	if err := tx.QueryRow(ctx, `SELECT `+drawColumns("d")+` FROM `+s.table("draws")+` d WHERE d.tenant_id=$1 AND d.id=$2 FOR UPDATE`, tenantID, drawID).Scan(
		&draw.ID, &draw.TenantID, &draw.GameID, &draw.TableID, &draw.PeriodNo, &draw.RoundNo,
		&draw.Status, &draw.Commitment, &draw.BettingOpensAt, &draw.BettingClosesAt, &draw.DrawAt,
		&draw.RevealedAt, &draw.VoidedAt, &draw.VoidReason, &draw.CreatedAt,
	); err != nil {
		return RevealedDraw{}, err
	}
	if draw.Status != StatusResultPublished && draw.Status != StatusSettling && draw.Status != StatusSettled {
		return RevealedDraw{}, ErrInvalidTransition
	}
	ready, err := s.drawTimePassedTx(ctx, tx, tenantID, drawID, "draw_at")
	if err != nil {
		return RevealedDraw{}, err
	}
	if !ready {
		return RevealedDraw{}, ErrInvalidTransition
	}
	var result, serverSeed, nonce string
	if err := tx.QueryRow(ctx, `SELECT result, server_seed, nonce FROM `+s.table("draw_results")+` WHERE draw_id=$1`, drawID).Scan(&result, &serverSeed, &nonce); err != nil {
		return RevealedDraw{}, err
	}
	identity := CreateDrawInput{
		ID: draw.ID, TenantID: draw.TenantID, GameID: draw.GameID, TableID: draw.TableID,
		PeriodNo: draw.PeriodNo, RoundNo: draw.RoundNo, Result: result,
		BettingOpensAt: draw.BettingOpensAt, BettingClosesAt: draw.BettingClosesAt, DrawAt: draw.DrawAt,
	}
	if !VerifyCommitment(identity, serverSeed, nonce, draw.Commitment) {
		return RevealedDraw{}, ErrCommitmentMismatch
	}
	return RevealedDraw{Draw: draw, Result: result, ServerSeed: serverSeed, Nonce: nonce}, nil
}

func validateCreateInput(input CreateDrawInput) error {
	if strings.TrimSpace(input.ID) == "" || strings.TrimSpace(input.TenantID) == "" ||
		strings.TrimSpace(input.GameID) == "" || strings.TrimSpace(input.TableID) == "" ||
		strings.TrimSpace(input.Result) == "" || input.PeriodNo <= 0 || input.RoundNo <= 0 ||
		input.BettingOpensAt.IsZero() || input.BettingClosesAt.IsZero() || input.DrawAt.IsZero() ||
		input.BettingClosesAt.Before(input.BettingOpensAt) || input.DrawAt.Before(input.BettingClosesAt) {
		return ErrInvalidInput
	}
	return nil
}

func drawColumns(alias string) string {
	prefix := ""
	if alias != "" {
		prefix = alias + "."
	}
	return strings.Join([]string{
		prefix + "id", prefix + "tenant_id", prefix + "game_id", prefix + "table_id",
		prefix + "period_no", prefix + "round_no", prefix + "status", prefix + "commitment",
		prefix + "betting_opens_at", prefix + "betting_closes_at", prefix + "draw_at",
		prefix + "revealed_at", prefix + "voided_at", prefix + "void_reason", prefix + "created_at",
	}, ", ")
}

func scanDraw(row pgx.Row) (Draw, error) {
	var draw Draw
	err := row.Scan(
		&draw.ID, &draw.TenantID, &draw.GameID, &draw.TableID, &draw.PeriodNo, &draw.RoundNo,
		&draw.Status, &draw.Commitment, &draw.BettingOpensAt, &draw.BettingClosesAt, &draw.DrawAt,
		&draw.RevealedAt, &draw.VoidedAt, &draw.VoidReason, &draw.CreatedAt,
	)
	return draw, err
}

func randomHex(size int) (string, error) {
	value := make([]byte, size)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func computeCommitment(input CreateDrawInput, serverSeed, nonce string) string {
	seed, _ := hex.DecodeString(serverSeed)
	message := commitmentMessage(input, nonce)
	mac := hmac.New(sha256.New, seed)
	_, _ = mac.Write([]byte(message))
	return hex.EncodeToString(mac.Sum(nil))
}

func commitmentMessage(input CreateDrawInput, nonce string) string {
	return fmt.Sprintf("bcgame-draw-v1\n%s\n%s\n%s\n%d\n%d\n%s\n%s",
		input.TenantID, input.GameID, input.TableID, input.PeriodNo, input.RoundNo, nonce, input.Result)
}

// VerifyCommitment independently verifies a published HMAC-SHA256 reveal.
func VerifyCommitment(input CreateDrawInput, serverSeed, nonce, commitment string) bool {
	if !serverSeedHexPattern.MatchString(serverSeed) || !nonceHexPattern.MatchString(nonce) || !commitmentHexPattern.MatchString(commitment) {
		return false
	}
	expected := computeCommitment(input, serverSeed, nonce)
	return hmac.Equal([]byte(expected), []byte(commitment))
}
