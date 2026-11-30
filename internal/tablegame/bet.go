package tablegame

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

type tableBetRequest struct {
	RoundID   string `json:"round_id"`
	UserID    string `json:"user_id"`
	Selection string `json:"selection"`
	Stake     int64  `json:"stake_minor"`
	Currency  string `json:"currency,omitempty"`
}

type betClaimStatus string

const (
	betClaimPending   betClaimStatus = "pending"
	betClaimPlaced    betClaimStatus = "placed"
	betClaimRefunding betClaimStatus = "refunding"
	betClaimRefunded  betClaimStatus = "refunded"
)

// ErrBetIdempotencyConflict indicates that an idempotency key was reused for a different bet.
var ErrBetIdempotencyConflict = errors.New("tablegame: idempotency key reused with a different bet request")

var errBetRecoveryRequired = errors.New("tablegame: bet claim requires refund recovery")

// PlaceBet freezes a stake and records one accepted bet. The round, draw, and
// catalog row locks are held through the freeze and insert, so neither LockRound,
// CloseBetting, nor an operational switch change can overtake a placement.
func (s *Store) PlaceBet(ctx context.Context, lg *ledger.Store, tenantID, roundID string, request BetRequest) (string, error) {
	if lg == nil {
		return "", errors.New("tablegame: ledger is required")
	}
	if request.UserID == "" || request.IdempotencyKey == "" {
		return "", errors.New("tablegame: user_id and idempotency_key are required")
	}
	if request.StakeMinor <= 0 {
		return "", errors.New("tablegame: stake must be positive")
	}
	round, err := s.GetRound(ctx, tenantID, roundID)
	if err != nil {
		return "", err
	}
	game, err := ResolveGame(round.GameID)
	if err != nil {
		return "", err
	}
	engine, err := NewEngine(game)
	if err != nil {
		return "", err
	}
	if err := engine.ValidateSelection(request.Selection); err != nil {
		return "", err
	}
	var currency string
	if err := s.pool.QueryRow(ctx, `
		SELECT currency FROM game_tables WHERE id = $1 AND tenant_id = $2`,
		round.TableID, tenantID).Scan(&currency); err != nil {
		return "", fmt.Errorf("tablegame: load bet currency: %w", err)
	}
	raw, err := json.Marshal(tableBetRequest{
		RoundID: roundID, UserID: request.UserID, Selection: request.Selection, Stake: request.StakeMinor, Currency: currency,
	})
	if err != nil {
		return "", fmt.Errorf("tablegame: encode bet request: %w", err)
	}
	sum := sha256.Sum256(raw)
	requestHash := hex.EncodeToString(sum[:])

	var existingID string
	var claimStatus betClaimStatus
	err = s.pool.QueryRow(ctx, `
		SELECT bet_id, status FROM bet_idempotency WHERE tenant_id = $1 AND idempotency_key = $2`,
		tenantID, request.IdempotencyKey).Scan(&existingID, &claimStatus)
	if err == nil {
		return s.resumeTableBet(ctx, lg, tenantID, roundID, request, existingID, claimStatus, requestHash)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("tablegame: find bet claim: %w", err)
	}

	// Only a bet that has no claim yet is gated: a same-key retry above (and a
	// crash resume through resumeTableBet) must return the original result even
	// if a limit was added in between.
	if s.betPolicy != nil {
		if err := s.betPolicy.CheckBet(ctx, tenantID, request.UserID, currency, request.StakeMinor); err != nil {
			return "", err
		}
	}

	betID := ulid.Make().String()
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO bet_idempotency (tenant_id, idempotency_key, bet_id, request_json, request_hash, status)
		VALUES ($1,$2,$3,$4::jsonb,$5,'pending') ON CONFLICT (tenant_id, idempotency_key) DO NOTHING`,
		tenantID, request.IdempotencyKey, betID, string(raw), requestHash)
	if err != nil {
		return "", fmt.Errorf("tablegame: claim bet: %w", err)
	}
	if tag.RowsAffected() == 0 {
		if err := s.pool.QueryRow(ctx, `
			SELECT bet_id, status FROM bet_idempotency WHERE tenant_id = $1 AND idempotency_key = $2`,
			tenantID, request.IdempotencyKey).Scan(&betID, &claimStatus); err != nil {
			return "", fmt.Errorf("tablegame: adopt bet claim: %w", err)
		}
	} else {
		claimStatus = betClaimPending
	}
	return s.resumeTableBet(ctx, lg, tenantID, roundID, request, betID, claimStatus, requestHash)
}

func (s *Store) resumeTableBet(ctx context.Context, lg *ledger.Store, tenantID, roundID string, request BetRequest, betID string, status betClaimStatus, requestHash string) (string, error) {
	switch status {
	case betClaimRefunded:
		return "", ErrBetRefunded
	case betClaimRefunding:
		if _, err := s.RecoverOrphanedBet(ctx, lg, tenantID, request.IdempotencyKey); err != nil {
			return "", err
		}
		return "", ErrBetRefunded
	default:
		id, err := s.completeTableBet(ctx, lg, tenantID, roundID, request, betID, requestHash)
		if errors.Is(err, errBetRecoveryRequired) {
			if _, recoverErr := s.RecoverOrphanedBet(ctx, lg, tenantID, request.IdempotencyKey); recoverErr != nil {
				return "", recoverErr
			}
			return "", ErrBetRefunded
		}
		return id, err
	}
}

func (s *Store) completeTableBet(ctx context.Context, lg *ledger.Store, tenantID, roundID string, request BetRequest, betID, requestHash string) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("tablegame: begin bet: %w", err)
	}
	defer tx.Rollback(ctx)

	var storedHash string
	var claimStatus betClaimStatus
	if err := tx.QueryRow(ctx, `
		SELECT request_hash, status FROM bet_idempotency
		WHERE tenant_id = $1 AND idempotency_key = $2 FOR UPDATE`,
		tenantID, request.IdempotencyKey).Scan(&storedHash, &claimStatus); err != nil {
		return "", fmt.Errorf("tablegame: lock bet claim: %w", err)
	}
	if storedHash != requestHash {
		return "", ErrBetIdempotencyConflict
	}
	if claimStatus == betClaimRefunded {
		return "", ErrBetRefunded
	}
	if claimStatus == betClaimRefunding {
		return "", errBetRecoveryRequired
	}
	var placed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bets WHERE id = $1 AND tenant_id = $2)`, betID, tenantID).Scan(&placed); err != nil {
		return "", fmt.Errorf("tablegame: check existing bet: %w", err)
	}
	if placed {
		if claimStatus != betClaimPlaced {
			if _, err := tx.Exec(ctx, `UPDATE bet_idempotency SET status = 'placed' WHERE tenant_id = $1 AND idempotency_key = $2`, tenantID, request.IdempotencyKey); err != nil {
				return "", fmt.Errorf("tablegame: mark bet claim placed: %w", err)
			}
		}
		return betID, tx.Commit(ctx)
	}
	if claimStatus == betClaimPlaced {
		return "", errors.New("tablegame: placed bet claim has no bet")
	}

	var status RoundStatus
	var tableID string
	var timeClosed bool
	if err := tx.QueryRow(ctx, `
		SELECT status, table_id, clock_timestamp() >= lock_at
		FROM table_rounds WHERE id = $1 AND tenant_id = $2 FOR UPDATE`,
		roundID, tenantID).Scan(&status, &tableID, &timeClosed); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			_ = tx.Rollback(ctx)
			return "", ErrRoundNotFound
		}
		return "", fmt.Errorf("tablegame: lock round: %w", err)
	}

	abandon := func(cause error) (string, error) {
		if _, err := tx.Exec(ctx, `DELETE FROM bet_idempotency WHERE tenant_id = $1 AND idempotency_key = $2`, tenantID, request.IdempotencyKey); err != nil {
			return "", errors.Join(cause, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return "", cause
	}

	if status != StatusOpen || timeClosed {
		frozen, err := lg.JournalExists(ctx, "tablegame:bet:"+betID)
		if err != nil {
			return "", err
		}
		if frozen {
			_ = tx.Rollback(ctx)
			if _, err := s.RecoverOrphanedBet(ctx, lg, tenantID, request.IdempotencyKey); err != nil {
				return "", errors.Join(ErrBetClosed, err)
			}
			return "", ErrBetClosed
		}
		return abandon(ErrBetClosed)
	}

	gameID, currency, minStake, maxStake, tableStatus, err := loadTableBetLimits(ctx, tx, tenantID, tableID)
	if err != nil {
		return abandon(err)
	}
	if tableStatus != 1 {
		return abandon(errors.New("tablegame: table is not open"))
	}
	if request.StakeMinor < minStake || request.StakeMinor > maxStake {
		return abandon(fmt.Errorf("tablegame: stake %d outside table limits [%d,%d]", request.StakeMinor, minStake, maxStake))
	}

	var drawStatus string
	if err := tx.QueryRow(ctx, `
		SELECT status FROM draws
		WHERE tenant_id = $1 AND id = $2 AND game_id = $3 AND table_id = $4 FOR SHARE`,
		tenantID, roundID, gameID, tableID).Scan(&drawStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return abandon(ErrBetClosed)
		}
		return abandon(fmt.Errorf("tablegame: lock draw: %w", err))
	}
	if drawStatus != "betting_open" {
		return abandon(ErrBetClosed)
	}
	if s.catalog == nil {
		return abandon(ErrGameCatalogNotConfigured)
	}
	catalogGameID := gameID
	if resolved, err := ResolveGame(gameID); err == nil && resolved == GameSicBo {
		catalogGameID = "dice.sicbo"
	}
	if err := s.catalog.CheckAccepting(ctx, tx, tenantID, catalogGameID); err != nil {
		return abandon(err)
	}

	game, _ := ResolveGame(gameID)
	engine, _ := NewEngine(game)
	if err := engine.ValidateSelection(request.Selection); err != nil {
		return abandon(err)
	}

	journalNo := "tablegame:bet:" + betID
	frozen, err := lg.JournalExists(ctx, journalNo)
	if err != nil {
		return "", err
	}
	if !frozen {
		walletID, err := lg.CreateAccount(ctx, tenantID, request.UserID, currency)
		if err != nil {
			return abandon(fmt.Errorf("tablegame: wallet: %w", err))
		}
		available, _, _, _, err := lg.GetBalance(ctx, walletID)
		if err != nil {
			return abandon(fmt.Errorf("tablegame: balance: %w", err))
		}
		if available < request.StakeMinor {
			return abandon(errors.New("tablegame: insufficient balance"))
		}
		_, err = lg.Post(ctx, ledger.PostParams{
			TenantID: tenantID, JournalNo: journalNo, BizType: "bet", BizRef: betID, Currency: currency,
			OperatorType: 2, OperatorID: request.UserID,
			Entries: []ledger.Entry{
				{AccountID: walletID, Bucket: 1, Direction: "D", Amount: request.StakeMinor},
				{AccountID: walletID, Bucket: 2, Direction: "C", Amount: request.StakeMinor},
			},
		})
		if err != nil {
			committed, checkErr := lg.JournalExists(ctx, journalNo)
			if checkErr != nil || !committed {
				return abandon(fmt.Errorf("tablegame: freeze stake: %w", err))
			}
		}
	}

	odds := fmt.Sprintf(`{"selection":%q,"source":"server"}`, request.Selection)
	if _, err := tx.Exec(ctx, `
		INSERT INTO bets
			(id, tenant_id, user_id, round_id, game_id, table_id, currency, total_stake_minor, odds_snapshot, status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,2)`,
		betID, tenantID, request.UserID, roundID, gameID, tableID, currency, request.StakeMinor, odds); err != nil {
		_ = tx.Rollback(ctx)
		return s.recoverFailedTableBet(ctx, lg, tenantID, request.IdempotencyKey, fmt.Errorf("tablegame: insert bet: %w", err))
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO bet_items (bet_id, item_no, placed_at, bet_type, selection, stake_minor, odds_snapshot)
		VALUES ($1,1,now(),$2,$3,$4,$5)`,
		betID, "table."+string(game), request.Selection, request.StakeMinor, "server"); err != nil {
		_ = tx.Rollback(ctx)
		return s.recoverFailedTableBet(ctx, lg, tenantID, request.IdempotencyKey, fmt.Errorf("tablegame: insert bet item: %w", err))
	}
	if _, err := tx.Exec(ctx, `
		UPDATE bet_idempotency SET status = 'placed'
		WHERE tenant_id = $1 AND idempotency_key = $2 AND status = 'pending'`,
		tenantID, request.IdempotencyKey); err != nil {
		_ = tx.Rollback(ctx)
		return s.recoverFailedTableBet(ctx, lg, tenantID, request.IdempotencyKey, fmt.Errorf("tablegame: mark bet claim placed: %w", err))
	}
	if err := tx.Commit(ctx); err != nil {
		_ = tx.Rollback(ctx)
		return s.recoverFailedTableBet(ctx, lg, tenantID, request.IdempotencyKey, fmt.Errorf("tablegame: commit bet: %w", err))
	}
	return betID, nil
}

// RecoveryStats reports one bounded recovery scan. A bad claim is counted and
// returned as an error without preventing later claims in the batch from running.
type RecoveryStats struct {
	Scanned   int
	Recovered int
	Errors    int
}

// RecoverOrphanedBets scans the pending/refunding recovery index and resolves
// each claim through RecoverOrphanedBet, the same path used by client retries.
// The scan is deliberately bounded; terminal claims leave the index so repeated
// scheduler runs converge without requiring the original client to retry.
func (s *Store) RecoverOrphanedBets(ctx context.Context, lg *ledger.Store, limit int) (RecoveryStats, error) {
	var stats RecoveryStats
	if lg == nil {
		return stats, errors.New("tablegame: ledger is required")
	}
	if limit <= 0 {
		return stats, errors.New("tablegame: recovery limit must be positive")
	}
	rows, err := s.pool.Query(ctx, `
		SELECT tenant_id, idempotency_key
		FROM bet_idempotency
		WHERE status IN ('pending', 'refunding')
		ORDER BY created_at, tenant_id, idempotency_key
		LIMIT $1`, limit)
	if err != nil {
		return stats, fmt.Errorf("tablegame: scan orphaned bets: %w", err)
	}
	type claim struct{ tenantID, key string }
	var claims []claim
	for rows.Next() {
		var item claim
		if err := rows.Scan(&item.tenantID, &item.key); err != nil {
			rows.Close()
			return stats, fmt.Errorf("tablegame: scan orphaned bet claim: %w", err)
		}
		claims = append(claims, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, fmt.Errorf("tablegame: iterate orphaned bets: %w", err)
	}
	rows.Close()

	var errs []error
	for _, item := range claims {
		if err := ctx.Err(); err != nil {
			return stats, errors.Join(append(errs, err)...)
		}
		stats.Scanned++
		if _, err := s.RecoverOrphanedBet(ctx, lg, item.tenantID, item.key); err != nil {
			stats.Errors++
			errs = append(errs, fmt.Errorf("tablegame: recover bet %s/%s: %w", item.tenantID, item.key, err))
			continue
		}
		stats.Recovered++
	}
	return stats, errors.Join(errs...)
}

// RecoverOrphanedBet resolves a pending/refunding idempotency claim. If the bet
// committed it is marked placed; otherwise any committed freeze is refunded and
// the claim becomes a permanent refunded tombstone. Ledger journal numbers make
// every recovery step safe to repeat after a crash.
func (s *Store) RecoverOrphanedBet(ctx context.Context, lg *ledger.Store, tenantID, idempotencyKey string) (string, error) {
	if lg == nil {
		return "", errors.New("tablegame: ledger is required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("tablegame: begin bet recovery: %w", err)
	}
	defer tx.Rollback(ctx)

	var betID, requestJSON string
	var status betClaimStatus
	if err := tx.QueryRow(ctx, `
		SELECT bet_id, COALESCE(request_json::text, ''), status
		FROM bet_idempotency WHERE tenant_id = $1 AND idempotency_key = $2 FOR UPDATE`,
		tenantID, idempotencyKey).Scan(&betID, &requestJSON, &status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errors.New("tablegame: bet claim not found")
		}
		return "", fmt.Errorf("tablegame: lock bet recovery: %w", err)
	}
	var placed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bets WHERE id = $1 AND tenant_id = $2)`, betID, tenantID).Scan(&placed); err != nil {
		return "", fmt.Errorf("tablegame: check recovered bet: %w", err)
	}
	if placed {
		if status == betClaimRefunded || status == betClaimRefunding {
			return "", errors.New("tablegame: refunded claim unexpectedly has a bet")
		}
		if _, err := tx.Exec(ctx, `UPDATE bet_idempotency SET status = 'placed' WHERE tenant_id = $1 AND idempotency_key = $2`, tenantID, idempotencyKey); err != nil {
			return "", fmt.Errorf("tablegame: mark recovered bet placed: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return "", fmt.Errorf("tablegame: commit recovered bet: %w", err)
		}
		return betID, nil
	}
	if status == betClaimRefunded {
		return betID, tx.Commit(ctx)
	}
	if status == betClaimPlaced {
		return "", errors.New("tablegame: placed bet claim has no bet")
	}

	frozen, err := lg.JournalExists(ctx, "tablegame:bet:"+betID)
	if err != nil {
		return "", err
	}
	if !frozen {
		if _, err := tx.Exec(ctx, `UPDATE bet_idempotency SET status = 'refunded' WHERE tenant_id = $1 AND idempotency_key = $2`, tenantID, idempotencyKey); err != nil {
			return "", fmt.Errorf("tablegame: tombstone empty bet claim: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return "", fmt.Errorf("tablegame: commit empty bet recovery: %w", err)
		}
		return betID, nil
	}
	if requestJSON == "" {
		return "", errors.New("tablegame: frozen bet claim has no request payload")
	}
	var request tableBetRequest
	if err := json.Unmarshal([]byte(requestJSON), &request); err != nil {
		return "", fmt.Errorf("tablegame: decode recovered bet request: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE bet_idempotency SET status = 'refunding'
		WHERE tenant_id = $1 AND idempotency_key = $2`, tenantID, idempotencyKey); err != nil {
		return "", fmt.Errorf("tablegame: mark bet claim refunding: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("tablegame: commit refunding bet claim: %w", err)
	}

	// The freeze journal stores the currency but not the wallet owner. Recover
	// both from the immutable request payload captured at claim. The fallback
	// keeps pre-011 claims recoverable when their round still exists.
	currency := request.Currency
	if currency == "" {
		if err := s.pool.QueryRow(ctx, `
			SELECT currency FROM game_tables WHERE id = (
				SELECT table_id FROM table_rounds WHERE id = $1 AND tenant_id = $2
			) AND tenant_id = $2`, request.RoundID, tenantID).Scan(&currency); err != nil {
			return "", fmt.Errorf("tablegame: load recovered refund currency: %w", err)
		}
	}
	if err := refundTableFreeze(ctx, lg, tenantID, request.UserID, currency, betID, request.Stake); err != nil {
		return "", fmt.Errorf("tablegame: refund orphan freeze: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE bet_idempotency SET status = 'refunded'
		WHERE tenant_id = $1 AND idempotency_key = $2 AND status = 'refunding'`,
		tenantID, idempotencyKey); err != nil {
		return "", fmt.Errorf("tablegame: mark bet claim refunded: %w", err)
	}
	return betID, nil
}

func (s *Store) recoverFailedTableBet(ctx context.Context, lg *ledger.Store, tenantID, idempotencyKey string, cause error) (string, error) {
	betID, err := s.RecoverOrphanedBet(ctx, lg, tenantID, idempotencyKey)
	if err != nil {
		return "", errors.Join(cause, err)
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bets WHERE id = $1 AND tenant_id = $2)`, betID, tenantID).Scan(&exists); err != nil {
		return "", errors.Join(cause, err)
	}
	if exists {
		return betID, nil
	}
	return "", errors.Join(cause, ErrBetRefunded)
}

type tableQueryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func loadTableBetLimits(ctx context.Context, q tableQueryRower, tenantID, tableID string) (gameID, currency string, minStake, maxStake int64, status int16, err error) {
	err = q.QueryRow(ctx, `
		SELECT game_id, currency, min_bet_minor, max_bet_minor, status
		FROM game_tables WHERE id = $1 AND tenant_id = $2`, tableID, tenantID).
		Scan(&gameID, &currency, &minStake, &maxStake, &status)
	return
}

func refundTableFreeze(ctx context.Context, lg *ledger.Store, tenantID, userID, currency, betID string, stake int64) error {
	journalNo := "tablegame:refund:" + betID
	posted, err := lg.JournalExists(ctx, journalNo)
	if err != nil || posted {
		return err
	}
	walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return err
	}
	_, err = lg.Post(ctx, ledger.PostParams{
		TenantID: tenantID, JournalNo: journalNo, BizType: "refund", BizRef: betID, Currency: currency,
		OperatorType: 1, OperatorID: "system",
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 2, Direction: "D", Amount: stake},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: stake},
		},
	})
	return err
}
