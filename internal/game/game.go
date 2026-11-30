// Package game implements the M2 minimal slice: place a bet on an instant
// round and settle it (win/lose) with ledger freeze/payout.
package game

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"bcgame/internal/gamecatalog"
	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
)

var ErrCatalogRequired = errors.New("game: catalog is required")

// ErrRoundNotOpen indicates that betting is closed for the round.
var ErrRoundNotOpen = errors.New("game: round not open for betting")

// ErrBetIdempotencyConflict indicates that an idempotency key was reused for a different bet.
var ErrBetIdempotencyConflict = errors.New("game: idempotency key reused with a different bet request")

// Hooks carries cross-domain side effects that accompany settlement.
// BetSettled runs before the local status flip, so its failure leaves the bet
// accepted and the settlement sweep re-drives both the flip and the hook.
// Implementations must be idempotent: replays redeliver the same bet.
type Hooks struct {
	BetSettled func(ctx context.Context, tenantID, userID, betID, currency string, stakeMinor int64) error
}

// BetPolicy gates new bets. The responsible-gambling service satisfies it; it
// runs after idempotent replay resolution and before the claim/freeze, so a
// same-key retry returns the original bet even if a limit was added since.
type BetPolicy interface {
	CheckBet(ctx context.Context, tenantID, userID, currency string, stakeMinor int64) error
}

type Store struct {
	pool          *pgxpool.Pool
	hooks         Hooks
	betValidators map[string]BetValidator
	catalog       *gamecatalog.Store
	betPolicy     BetPolicy
}

// BetValidator validates a game-specific selection before funds are frozen.
type BetValidator func(selection string) error

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type betRequest struct {
	UserID    string `json:"user_id"`
	RoundID   string `json:"round_id"`
	GameID    string `json:"game_id"`
	TableID   string `json:"table_id"`
	Currency  string `json:"currency"`
	Stake     int64  `json:"stake"`
	Odds      string `json:"odds"`
	BetType   string `json:"bet_type"`
	Selection string `json:"selection"`
}

func encodeBetRequest(userID, roundID, gameID, tableID, currency string, stake int64, odds, betType, selection string) ([]byte, string, error) {
	raw, err := json.Marshal(betRequest{
		UserID: userID, RoundID: roundID, GameID: gameID, TableID: tableID,
		Currency: currency, Stake: stake, Odds: odds, BetType: betType, Selection: selection,
	})
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:]), nil
}

func NewStore(pool *pgxpool.Pool, catalog *gamecatalog.Store) *Store {
	return &Store{pool: pool, catalog: catalog, betValidators: map[string]BetValidator{
		"dice.sicbo": validateDiceSelection,
		"dice":       validateDiceSelection,
	}}
}

// WithBetValidators returns a store copy with additional or replaced game validators.
func (s *Store) WithBetValidators(validators map[string]BetValidator) *Store {
	configured := *s
	configured.betValidators = make(map[string]BetValidator, len(s.betValidators)+len(validators))
	for id, validator := range s.betValidators {
		configured.betValidators[id] = validator
	}
	for id, validator := range validators {
		configured.betValidators[id] = validator
	}
	return &configured
}

// WithBetPolicy returns a store copy that gates new bets through p. Replays of
// an existing idempotency key bypass it.
func (s *Store) WithBetPolicy(p BetPolicy) *Store {
	configured := *s
	configured.betPolicy = p
	return &configured
}

// NewStoreWithHooks returns a Store that also runs the given cross-domain
// settlement hooks. nil funcs are ignored.
func NewStoreWithHooks(pool *pgxpool.Pool, catalog *gamecatalog.Store, hooks Hooks) *Store {
	store := NewStore(pool, catalog)
	store.hooks = hooks
	return store
}

func (s *Store) notifyBetSettled(ctx context.Context, tenantID, userID, betID, currency string, stakeMinor int64) error {
	if s.hooks.BetSettled == nil {
		return nil
	}
	if err := s.hooks.BetSettled(ctx, tenantID, userID, betID, currency, stakeMinor); err != nil {
		return fmt.Errorf("game: settle hook for bet %s: %w", betID, err)
	}
	return nil
}

// PlaceBet freezes the stake (available -> frozen) and records a bet with its
// single bet_item. Idempotent on (tenant_id, idempotency_key).
//
// The bet row and the ledger freeze live in different schemas (ADR-002), so
// placement runs as a two-step saga: the idempotency claim commits first as the
// local credential, then the freeze posts under journal number "bet:<bet_id>".
// A same-key retry resumes whatever step a crashed attempt left unfinished:
// a missing bet row is inserted, an already committed freeze is not repeated.
func (s *Store) PlaceBet(ctx context.Context, lg *ledger.Store, tenantID, userID, roundID, gameID, tableID, currency string, stake int64, odds, betType, selection, idempotencyKey string) (string, error) {
	if s.catalog == nil {
		return "", ErrCatalogRequired
	}
	if stake <= 0 {
		return "", errors.New("game: stake must be positive")
	}

	requestJSON, requestHash, err := encodeBetRequest(userID, roundID, gameID, tableID, currency, stake, odds, betType, selection)
	if err != nil {
		return "", fmt.Errorf("game: encode bet request: %w", err)
	}

	// Fast path: the key already owns a bet id; complete or confirm it.
	var existingID string
	err = s.pool.QueryRow(ctx, `
		SELECT bet_id FROM bet_idempotency WHERE tenant_id = $1 AND idempotency_key = $2`,
		tenantID, idempotencyKey).Scan(&existingID)
	switch {
	case err == nil:
		return s.completeClaim(ctx, lg, tenantID, userID, roundID, gameID, tableID, currency, idempotencyKey, stake, odds, betType, selection, existingID, requestHash)
	case !errors.Is(err, pgx.ErrNoRows):
		return "", fmt.Errorf("game: find existing bet: %w", err)
	}

	// Only a bet that has no claim yet is gated: a same-key retry above (and a
	// crash resume through completeClaim) must return the original result even
	// if a limit was added in between.
	if s.betPolicy != nil {
		if err := s.betPolicy.CheckBet(ctx, tenantID, userID, currency, stake); err != nil {
			return "", err
		}
	}

	betID, err := s.claimBet(ctx, tenantID, idempotencyKey, requestJSON, requestHash)
	if err != nil {
		return "", err
	}
	return s.completeClaim(ctx, lg, tenantID, userID, roundID, gameID, tableID, currency, idempotencyKey, stake, odds, betType, selection, betID, requestHash)
}

func (s *Store) validateTable(ctx context.Context, q queryRower, tenantID, tableID, gameID, currency string, stake int64) error {
	var (
		tableGameID   string
		tableCurrency string
		minStake      int64
		maxStake      int64
		status        int16
	)
	if err := q.QueryRow(ctx, `
		SELECT game_id, currency, min_bet_minor, max_bet_minor, status
		FROM game_tables WHERE id = $1 AND tenant_id = $2`,
		tableID, tenantID).Scan(&tableGameID, &tableCurrency, &minStake, &maxStake, &status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("game: table not found")
		}
		return fmt.Errorf("game: table: %w", err)
	}
	if status != TableStatusOpen {
		return errors.New("game: table not open")
	}
	if tableGameID != gameID {
		return errors.New("game: table game mismatch")
	}
	if tableCurrency != currency {
		return errors.New("game: table currency mismatch")
	}
	if stake < minStake || stake > maxStake {
		return fmt.Errorf("game: stake %d outside table limits [%d, %d]", stake, minStake, maxStake)
	}
	return nil
}

// claimBet records the local credential for a new bet. The bet_id is generated
// before any money moves so a committed freeze always has a claim that
// references it. A concurrent duplicate adopts the winner's bet id.
func (s *Store) claimBet(ctx context.Context, tenantID, idempotencyKey string, requestJSON []byte, requestHash string) (string, error) {
	betID := ulid.Make().String()
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO bet_idempotency (tenant_id, idempotency_key, bet_id, request_json, request_hash)
		VALUES ($1, $2, $3, $4::jsonb, $5)
		ON CONFLICT (tenant_id, idempotency_key) DO NOTHING`,
		tenantID, idempotencyKey, betID, string(requestJSON), requestHash)
	if err != nil {
		return "", fmt.Errorf("game: claim bet: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// A concurrent duplicate won the claim; adopt its bet id.
		if err := s.pool.QueryRow(ctx, `
			SELECT bet_id FROM bet_idempotency WHERE tenant_id = $1 AND idempotency_key = $2`,
			tenantID, idempotencyKey).Scan(&betID); err != nil {
			return "", fmt.Errorf("game: find claimed bet: %w", err)
		}
	}
	return betID, nil
}

// completeClaim serializes same-key retries behind a row lock on the claim,
// then finishes the saga: freeze the stake under journal "bet:<bet_id>" at most
// once and insert the bets/bet_items rows in the same local transaction.
func (s *Store) completeClaim(ctx context.Context, lg *ledger.Store, tenantID, userID, roundID, gameID, tableID, currency, idempotencyKey string, stake int64, odds, betType, selection, betID, requestHash string) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("game: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	// Lock the claim so concurrent retries resolve the freeze exactly once.
	var storedRequestJSON []byte
	var storedRequestHash string
	if err := tx.QueryRow(ctx, `
		SELECT bet_id, request_json, request_hash FROM bet_idempotency
		WHERE tenant_id = $1 AND idempotency_key = $2 FOR UPDATE`,
		tenantID, idempotencyKey).Scan(&betID, &storedRequestJSON, &storedRequestHash); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errors.New("game: claim removed by a concurrent attempt, retry")
		}
		return "", fmt.Errorf("game: lock claim: %w", err)
	}

	// Already fully placed: nothing left to do.
	var placed bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM bets WHERE id = $1 AND tenant_id = $2)`,
		betID, tenantID).Scan(&placed); err != nil {
		return "", fmt.Errorf("game: check bet: %w", err)
	}
	if storedRequestHash == "" {
		if placed {
			if err := tx.Commit(ctx); err != nil {
				return "", fmt.Errorf("game: commit: %w", err)
			}
			return betID, nil
		}
		return "", errors.New("game: idempotency claim has no request metadata; manual reconciliation required")
	}
	if storedRequestHash != requestHash {
		return "", ErrBetIdempotencyConflict
	}
	var request betRequest
	if err := json.Unmarshal(storedRequestJSON, &request); err != nil {
		return "", fmt.Errorf("game: decode stored bet request: %w", err)
	}
	if placed {
		if err := tx.Commit(ctx); err != nil {
			return "", fmt.Errorf("game: commit: %w", err)
		}
		return betID, nil
	}
	userID = request.UserID
	roundID = request.RoundID
	gameID = request.GameID
	tableID = request.TableID
	currency = request.Currency
	stake = request.Stake
	odds = request.Odds
	betType = request.BetType
	selection = request.Selection

	journalNo := "bet:" + betID
	frozen, err := lg.JournalExists(ctx, journalNo)
	if err != nil {
		// Cannot prove the freeze is absent, so keep the claim; a later retry
		// with the same key resolves it. Deleting here could orphan a freeze.
		return "", fmt.Errorf("game: check freeze state: %w", err)
	}

	// abandon drops the claim when the freeze provably never committed. If the
	// journal turns out to exist (an ambiguous Post), the claim is kept and the
	// caller retries to insert the bet rows.
	abandon := func(cause error) (string, error) {
		f, ferr := lg.JournalExists(ctx, journalNo)
		switch {
		case ferr != nil:
			return "", fmt.Errorf("game: %v (and freeze state unknown: %v)", cause, ferr)
		case f:
			if cerr := tx.Commit(ctx); cerr != nil {
				return "", fmt.Errorf("game: %v (and commit failed: %v)", cause, cerr)
			}
			return "", cause
		}
		if _, derr := tx.Exec(ctx, `
			DELETE FROM bet_idempotency WHERE tenant_id = $1 AND idempotency_key = $2`,
			tenantID, idempotencyKey); derr != nil {
			return "", fmt.Errorf("game: %v (and cleanup failed: %v)", cause, derr)
		}
		if cerr := tx.Commit(ctx); cerr != nil {
			return "", fmt.Errorf("game: %v (and cleanup commit failed: %v)", cause, cerr)
		}
		return "", cause
	}

	if err := s.catalog.CheckAccepting(ctx, tx, tenantID, gameID); err != nil {
		return abandon(err)
	}

	// Hold the round row lock through the freeze and bet insert. LockRound,
	// DrawRound, CancelRound, and SettleRound update this same row and therefore
	// cannot pass a placement that has not committed yet.
	var roundStatus int16
	var roundTableID string
	if err := tx.QueryRow(ctx, `
		SELECT status, table_id FROM rounds
		WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, roundID, tenantID).Scan(&roundStatus, &roundTableID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return abandon(ErrRoundNotFound)
		}
		return "", fmt.Errorf("game: lock round: %w", err)
	}
	if tableID == "" {
		tableID = roundTableID
	}
	if tableID != roundTableID {
		return abandon(errors.New("game: table does not match round"))
	}
	refundIncomplete := func(cause error) (string, error) {
		if err := refundOrphanedFreeze(ctx, lg, tenantID, userID, currency, betID, stake); err != nil {
			return "", fmt.Errorf("game: refund incomplete bet: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			DELETE FROM bet_idempotency WHERE tenant_id = $1 AND idempotency_key = $2`,
			tenantID, idempotencyKey); err != nil {
			return "", fmt.Errorf("game: remove refunded claim: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return "", fmt.Errorf("game: commit refunded claim: %w", err)
		}
		return "", cause
	}
	if frozen && roundStatus != RoundStatusOpen {
		return refundIncomplete(ErrRoundNotOpen)
	}
	if !frozen && roundStatus != RoundStatusOpen {
		return abandon(ErrRoundNotOpen)
	}
	if validator := s.betValidators[gameID]; validator != nil {
		if err := validator(selection); err != nil {
			if frozen {
				return refundIncomplete(err)
			}
			return abandon(err)
		}
	}
	if err := s.validateTable(ctx, tx, tenantID, tableID, gameID, currency, stake); err != nil {
		if frozen {
			return refundIncomplete(err)
		}
		return abandon(err)
	}

	if !frozen {
		walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
		if err != nil {
			return abandon(fmt.Errorf("game: wallet: %w", err))
		}
		// Advisory precheck; the ledger's non-negative balance trigger is the
		// authoritative guard against concurrent placements.
		available, _, _, _, err := lg.GetBalance(ctx, walletID)
		if err != nil {
			return abandon(fmt.Errorf("game: balance: %w", err))
		}
		if available < stake {
			return abandon(errors.New("game: insufficient balance"))
		}
		if _, err := lg.Post(ctx, ledger.PostParams{
			TenantID:     tenantID,
			JournalNo:    journalNo,
			BizType:      "bet",
			BizRef:       betID,
			Currency:     currency,
			OperatorType: 2,
			OperatorID:   userID,
			Entries: []ledger.Entry{
				{AccountID: walletID, Bucket: 1, Direction: "D", Amount: stake}, // available down
				{AccountID: walletID, Bucket: 2, Direction: "C", Amount: stake}, // frozen up
			},
		}); err != nil {
			committed, cerr := lg.JournalExists(ctx, journalNo)
			if cerr != nil || !committed {
				return abandon(fmt.Errorf("game: freeze stake: %w", err))
			}
			// The journal committed despite the error; fall through so the bet
			// rows are inserted instead of leaving a freeze without a bet.
		}
	}

	oddsSnapshot, err := json.Marshal(map[string]string{"bet_type": betType, "odds": odds})
	if err != nil {
		return "", fmt.Errorf("game: encode odds snapshot: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO bets (id, tenant_id, user_id, round_id, game_id, table_id, currency, total_stake_minor, odds_snapshot, status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		betID, tenantID, userID, roundID, gameID, tableID, currency, stake, string(oddsSnapshot), BetStatusAccepted); err != nil {
		return "", fmt.Errorf("game: insert bet: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO bet_items (bet_id, item_no, placed_at, bet_type, selection, stake_minor, odds_snapshot)
		VALUES ($1, 1, now(), $2, $3, $4, $5)`,
		betID, betType, selection, stake, odds); err != nil {
		return "", fmt.Errorf("game: insert bet_item: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("game: commit: %w", err)
	}
	return betID, nil
}

func refundOrphanedFreeze(ctx context.Context, lg *ledger.Store, tenantID, userID, currency, betID string, stake int64) error {
	journalNo := "refund:" + betID
	posted, err := lg.JournalExists(ctx, journalNo)
	if err != nil {
		return err
	}
	if posted {
		return nil
	}
	walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return err
	}
	_, err = lg.Post(ctx, ledger.PostParams{
		TenantID:     tenantID,
		JournalNo:    journalNo,
		BizType:      "refund",
		BizRef:       betID,
		Currency:     currency,
		OperatorType: 1,
		OperatorID:   "system",
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 2, Direction: "D", Amount: stake},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: stake},
		},
	})
	return err
}

// SettleBet settles an accepted bet. win=true credits payout to available;
// win=false forfeits the frozen stake to platform revenue.
//
// The payout journal and the bet status live in different schemas (ADR-002),
// so settlement is reentrant: a bet_settlements intent row pins win/payout
// (conflicting replays are rejected), "settle:<bet_id>" is posted at most once
// (JournalExists is the ground truth, a Post error leaves the bet accepted and
// retryable), and the status flips with a conditional update. Settling an
// already settled bet returns nil. The intent is written before the journal so
// a crash between the two can be replayed by the settlement sweep.
func (s *Store) SettleBet(ctx context.Context, lg *ledger.Store, tenantID, betID string, win bool, payout int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("game: begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := s.SettleBetTx(ctx, tx, lg, tenantID, betID, win, payout); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("game: commit: %w", err)
	}
	return nil
}

// SettleBetTx validates and transitions the bet inside the caller's transaction.
// The ledger remains a replay-safe saga, while bet/item status, the enclosing
// draw transition, and audit commit or roll back together.
func (s *Store) SettleBetTx(ctx context.Context, tx pgx.Tx, lg *ledger.Store, tenantID, betID string, win bool, payout int64) error {
	var (
		userID   string
		currency string
		stake    int64
		status   int16
	)
	err := tx.QueryRow(ctx, `
		SELECT user_id, currency, total_stake_minor, status FROM bets WHERE id = $1 AND tenant_id = $2 FOR UPDATE`,
		betID, tenantID).Scan(&userID, &currency, &stake, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("game: bet not found")
	}
	if err != nil {
		return fmt.Errorf("game: load bet: %w", err)
	}
	if !win && payout != 0 {
		return fmt.Errorf("game: loss payout must be 0, got %d", payout)
	}
	if status == BetStatusSettled {
		// The settled row is not permission to reinterpret the outcome. Replays
		// must match the immutable intent written before the payout journal.
		if err := s.checkSettlementIntent(ctx, tx, tenantID, betID, win, payout); err != nil {
			return err
		}
		// The hook still runs because a replay may be the first delivery a
		// composition ever saw.
		return s.notifyBetSettled(ctx, tenantID, userID, betID, currency, stake)
	}
	if status != BetStatusAccepted {
		return errors.New("game: bet not in accepted status")
	}
	if win && payout < stake {
		return fmt.Errorf("game: payout %d below stake %d", payout, stake)
	}

	// Record the settlement intent (Saga local credential) before any money
	// moves. It pins win/payout: a replay with different parameters is refused,
	// and a crash before the journal below can be swept by replaying SettleBet.
	if err := s.recordSettlementIntent(ctx, s.pool, tenantID, betID, win, payout); err != nil {
		return err
	}

	walletID, err := lg.CreateAccount(ctx, tenantID, userID, currency)
	if err != nil {
		return fmt.Errorf("game: wallet: %w", err)
	}
	revenueID, err := lg.EnsurePlatformAccount(ctx, tenantID, "PLATFORM_REVENUE", currency)
	if err != nil {
		return fmt.Errorf("game: revenue account: %w", err)
	}

	var entries []ledger.Entry
	itemStatus := int16(3) // lose
	if win {
		itemStatus = 2
		profit := payout - stake
		// unfreeze stake + credit payout to available; debit revenue for profit
		entries = []ledger.Entry{
			{AccountID: walletID, Bucket: 2, Direction: "D", Amount: stake},  // frozen down
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: payout}, // available up
		}
		if profit > 0 {
			entries = append(entries, ledger.Entry{AccountID: revenueID, Bucket: 1, Direction: "D", Amount: profit}) // revenue down
		}
	} else {
		// forfeit stake to revenue
		entries = []ledger.Entry{
			{AccountID: walletID, Bucket: 2, Direction: "D", Amount: stake},  // frozen down
			{AccountID: revenueID, Bucket: 1, Direction: "C", Amount: stake}, // revenue up
		}
	}

	// The journal is the ground truth for whether the payout committed; if it
	// is already there (crash window), the status update below still runs but
	// the ledger is not touched twice.
	settled, err := lg.JournalExists(ctx, "settle:"+betID)
	if err != nil {
		return fmt.Errorf("game: check settle state: %w", err)
	}
	if !settled {
		if _, err := lg.Post(ctx, ledger.PostParams{
			TenantID:     tenantID,
			JournalNo:    "settle:" + betID,
			BizType:      "payout",
			BizRef:       betID,
			Currency:     currency,
			OperatorType: 1,
			OperatorID:   "system",
			Entries:      entries,
		}); err != nil {
			// Status stays 2; the same call is safe to retry.
			return fmt.Errorf("game: settle ledger: %w", err)
		}
	}

	// The hook runs before the status flip: if it fails, the bet stays
	// accepted and the sweep retries this whole path (journal replay is a
	// no-op, the hook is deduplicated by its implementation).
	if err := s.notifyBetSettled(ctx, tenantID, userID, betID, currency, stake); err != nil {
		return err
	}

	tag, err := tx.Exec(ctx, `
		UPDATE bets SET status = $3, total_payout_minor = $4, net_win_minor = $4 - total_stake_minor, settled_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status = $5`, betID, tenantID, BetStatusSettled, payout, BetStatusAccepted)
	if err != nil {
		return fmt.Errorf("game: mark settled: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errors.New("game: bet not in accepted status")
	}
	tag, err = tx.Exec(ctx, `
		UPDATE bet_items SET status = $2, payout_minor = $3
		WHERE bet_id = $1 AND item_no = 1`,
		betID, itemStatus, payout)
	if err != nil {
		return fmt.Errorf("game: update bet_item: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("game: bet item not found")
	}
	return nil
}

// checkSettlementIntent reads the bet's existing settlement intent and rejects
// a replay whose outcome or payout differs. It never creates an intent.
func (s *Store) checkSettlementIntent(ctx context.Context, q queryRower, tenantID, betID string, win bool, payout int64) error {
	var storedWin bool
	var storedPayout int64
	if err := q.QueryRow(ctx, `
		SELECT win, payout_minor FROM bet_settlements WHERE bet_id = $1 AND tenant_id = $2`,
		betID, tenantID).Scan(&storedWin, &storedPayout); err != nil {
		return fmt.Errorf("game: read settlement intent: %w", err)
	}
	if storedWin != win || storedPayout != payout {
		return fmt.Errorf("game: settlement intent mismatch for bet %s: stored win=%v payout=%d, requested win=%v payout=%d",
			betID, storedWin, storedPayout, win, payout)
	}
	return nil
}

// recordSettlementIntent writes the bet's settlement intent if absent, then
// reads it back. The write is insert-once (bet_id is the primary key); the
// read-back comparison turns a conflicting reuse of the same bet into an error
// instead of silently paying a different amount.
func (s *Store) recordSettlementIntent(ctx context.Context, q queryRower, tenantID, betID string, win bool, payout int64) error {
	if _, err := q.Exec(ctx, `
		INSERT INTO bet_settlements (bet_id, tenant_id, win, payout_minor)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (bet_id) DO NOTHING`,
		betID, tenantID, win, payout); err != nil {
		return fmt.Errorf("game: record settlement intent: %w", err)
	}
	return s.checkSettlementIntent(ctx, q, tenantID, betID, win, payout)
}

// SettlementSweepStats summarizes one sweep run.
type SettlementSweepStats struct {
	Scanned   int
	Finalized int
	Errors    int
}

// SweepUnfinishedSettlements replays settlement for accepted bets that have a
// recorded intent (the settlement saga's local credential). It only re-drives
// SettleBet, which stays the single payout path and is reentrant; an intent
// whose parameters no longer pass validation fails that bet alone and the rest
// of the batch continues. The last error is returned alongside the stats.
func (s *Store) SweepUnfinishedSettlements(ctx context.Context, lg *ledger.Store, limit int) (SettlementSweepStats, error) {
	var stats SettlementSweepStats
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT b.id, b.tenant_id, st.win, st.payout_minor
		FROM bets b
		JOIN bet_settlements st ON st.bet_id = b.id
		WHERE b.status = $1
		ORDER BY b.id
		LIMIT $2`, BetStatusAccepted, limit)
	if err != nil {
		return stats, fmt.Errorf("game: scan unfinished settlements: %w", err)
	}
	defer rows.Close()

	type pendingSettlement struct {
		betID    string
		tenantID string
		win      bool
		payout   int64
	}
	var pending []pendingSettlement
	for rows.Next() {
		var p pendingSettlement
		if err := rows.Scan(&p.betID, &p.tenantID, &p.win, &p.payout); err != nil {
			return stats, fmt.Errorf("game: scan unfinished settlement: %w", err)
		}
		pending = append(pending, p)
	}
	if err := rows.Err(); err != nil {
		return stats, fmt.Errorf("game: iterate unfinished settlements: %w", err)
	}
	rows.Close()

	stats.Scanned = len(pending)
	var lastErr error
	for _, p := range pending {
		if err := s.SettleBet(ctx, lg, p.tenantID, p.betID, p.win, p.payout); err != nil {
			stats.Errors++
			lastErr = err
			continue
		}
		stats.Finalized++
	}
	return stats, lastErr
}
