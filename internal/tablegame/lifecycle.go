package tablegame

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/jackc/pgx/v5"
)

// DrawRound generates and seals a result with server-side randomness. Card
// shoes and their positions are persisted and advanced in the same transaction
// as the sealed result, so retries and additional instances cannot reshuffle or
// skip cards. W43 calls this only after LockRound; no caller-supplied result is
// accepted.
func (s *Store) DrawRound(ctx context.Context, tenantID, roundID string) (Round, error) {
	round, err := s.GetRound(ctx, tenantID, roundID)
	if err != nil {
		return Round{}, err
	}
	if round.Result != nil || round.Status == StatusDrawing || round.Status == StatusSettled || round.Status == StatusVoided {
		return Round{}, ErrResultImmutable
	}
	if round.Status != StatusLocked {
		return Round{}, invalidTransition(round.Status, StatusDrawing)
	}
	if s.drawProvider != nil {
		if err := s.drawProvider.BeforeDraw(ctx, round); err != nil {
			return Round{}, fmt.Errorf("tablegame: before draw: %w", err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Round{}, fmt.Errorf("tablegame: begin draw: %w", err)
	}
	defer tx.Rollback(ctx)

	var status RoundStatus
	var tableID, gameID string
	if err := tx.QueryRow(ctx, `
		SELECT status, table_id, game_id FROM table_rounds
		WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, roundID, tenantID).Scan(&status, &tableID, &gameID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Round{}, ErrRoundNotFound
		}
		return Round{}, fmt.Errorf("tablegame: lock draw round: %w", err)
	}
	if status != StatusLocked {
		if latest, getErr := getRound(ctx, tx, tenantID, roundID); getErr == nil && latest.Result != nil {
			return Round{}, ErrResultImmutable
		}
		return Round{}, invalidTransition(status, StatusDrawing)
	}
	game, err := ResolveGame(gameID)
	if err != nil {
		return Round{}, err
	}
	var draw Draw
	var shoeID string
	var shoePosition int
	switch game {
	case GameBaccarat, GameDragonTiger:
		shoe, err := s.loadOrCreateShoe(ctx, tx, tenantID, tableID)
		if err != nil {
			return Round{}, err
		}
		if game == GameBaccarat {
			draw, err = dealBaccarat(shoe)
		} else {
			draw, err = dealDragonTiger(shoe)
		}
		if err != nil {
			return Round{}, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE table_shoes SET position = $3, updated_at = clock_timestamp()
			WHERE id = $1 AND tenant_id = $2`, shoe.ID, tenantID, shoe.Position); err != nil {
			return Round{}, fmt.Errorf("tablegame: advance shoe: %w", err)
		}
		shoeID = shoe.ID
		shoePosition = shoe.Position
	case GameSicBo:
		for i := 0; i < 3; i++ {
			die, rollErr := rollDie(s.random)
			if rollErr != nil {
				return Round{}, rollErr
			}
			draw.Dice[i] = die
		}
	}
	if err := s.sealDrawTx(ctx, tx, tenantID, roundID, draw, shoeID, shoePosition); err != nil {
		return Round{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Round{}, fmt.Errorf("tablegame: commit draw: %w", err)
	}
	return s.GetRound(ctx, tenantID, roundID)
}

// SealPreparedRound persists the exact result committed in the W43 draw vault.
// Replays of the same result are successful; a different result is rejected.
// The caller must only supply a verified W43 Reveal result, never client input.
func (s *Store) SealPreparedRound(ctx context.Context, tenantID, roundID, result string) (Round, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Round{}, fmt.Errorf("tablegame: begin prepared seal: %w", err)
	}
	defer tx.Rollback(ctx)

	var status RoundStatus
	var stored []byte
	if err := tx.QueryRow(ctx, `
		SELECT status, result FROM table_rounds WHERE id=$1 AND tenant_id=$2 FOR UPDATE`,
		roundID, tenantID).Scan(&status, &stored); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Round{}, ErrRoundNotFound
		}
		return Round{}, fmt.Errorf("tablegame: lock prepared round: %w", err)
	}
	if status == StatusDrawing || status == StatusSettled {
		if samePreparedResult(stored, result) {
			if err := tx.Commit(ctx); err != nil {
				return Round{}, err
			}
			return s.GetRound(ctx, tenantID, roundID)
		}
		return Round{}, ErrResultImmutable
	}
	if status != StatusLocked {
		return Round{}, invalidTransition(status, StatusDrawing)
	}
	var prepared Draw
	if err := json.Unmarshal([]byte(result), &prepared); err != nil {
		return Round{}, invalidDraw("decode prepared result: %v", err)
	}
	round, err := s.GetRound(ctx, tenantID, roundID)
	if err != nil {
		return Round{}, err
	}
	game, err := ResolveGame(round.GameID)
	if err != nil {
		return Round{}, err
	}
	engine, err := NewEngine(game)
	if err != nil {
		return Round{}, err
	}
	if _, err := engine.Outcome(prepared); err != nil {
		return Round{}, err
	}
	if err := s.sealDrawTx(ctx, tx, tenantID, roundID, prepared, "", 0); err != nil {
		return Round{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Round{}, fmt.Errorf("tablegame: commit prepared seal: %w", err)
	}
	return s.GetRound(ctx, tenantID, roundID)
}

func samePreparedResult(stored []byte, prepared string) bool {
	var left, right any
	return json.Unmarshal(stored, &left) == nil && json.Unmarshal([]byte(prepared), &right) == nil && reflect.DeepEqual(left, right)
}

func (s *Store) loadOrCreateShoe(ctx context.Context, tx pgx.Tx, tenantID, tableID string) (*Shoe, error) {
	var shoe Shoe
	var cardsJSON []byte
	err := tx.QueryRow(ctx, `
		SELECT id, cards, position, decks FROM table_shoes
		WHERE tenant_id = $1 AND table_id = $2 FOR UPDATE`, tenantID, tableID).
		Scan(&shoe.ID, &cardsJSON, &shoe.Position, &shoe.Decks)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("tablegame: load shoe: %w", err)
	}
	if err == nil {
		if err := json.Unmarshal(cardsJSON, &shoe.Cards); err != nil {
			return nil, fmt.Errorf("tablegame: decode shoe: %w", err)
		}
		if len(shoe.Cards)-shoe.Position >= 6 {
			return &shoe, nil
		}
	}

	newShoe, err := NewShoe(8, s.random)
	if err != nil {
		return nil, err
	}
	shoeID, err := newShoeID()
	if err != nil {
		return nil, fmt.Errorf("tablegame: shoe id: %w", err)
	}
	newShoe.ID = shoeID
	cardsJSON, err = json.Marshal(newShoe.Cards)
	if err != nil {
		return nil, fmt.Errorf("tablegame: encode shoe: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO table_shoes (id, tenant_id, table_id, decks, cards, position)
		VALUES ($1,$2,$3,$4,$5::jsonb,0)
		ON CONFLICT (tenant_id, table_id) DO UPDATE
		SET id = EXCLUDED.id, decks = EXCLUDED.decks, cards = EXCLUDED.cards,
		    position = 0, updated_at = clock_timestamp()`,
		shoeID, tenantID, tableID, newShoe.Decks, string(cardsJSON)); err != nil {
		return nil, fmt.Errorf("tablegame: persist shoe: %w", err)
	}
	return &newShoe, nil
}

func dealDragonTiger(shoe *Shoe) (Draw, error) {
	if shoe == nil {
		return Draw{}, invalidDraw("shoe is required")
	}
	dragon, err := shoe.take()
	if err != nil {
		return Draw{}, err
	}
	tiger, err := shoe.take()
	if err != nil {
		return Draw{}, err
	}
	return Draw{Cards: []Card{dragon, tiger}}, nil
}

// SealPreparedDraw is the typed W43 integration seam.
func (s *Store) SealPreparedDraw(ctx context.Context, tenantID, roundID string, draw Draw) (Round, error) {
	encoded, err := json.Marshal(draw)
	if err != nil {
		return Round{}, fmt.Errorf("tablegame: encode prepared draw: %w", err)
	}
	return s.SealPreparedRound(ctx, tenantID, roundID, string(encoded))
}

// sealDraw is the deterministic test/internal seam. Production draws enter
// through DrawRound and therefore always use the server RNG above.
func (s *Store) sealDraw(ctx context.Context, tenantID, roundID string, draw Draw) (Round, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Round{}, fmt.Errorf("tablegame: begin seal: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := s.sealDrawTx(ctx, tx, tenantID, roundID, draw, "", 0); err != nil {
		return Round{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Round{}, fmt.Errorf("tablegame: commit seal: %w", err)
	}
	return s.GetRound(ctx, tenantID, roundID)
}

func (s *Store) sealDrawTx(ctx context.Context, tx pgx.Tx, tenantID, roundID string, draw Draw, shoeID string, shoePosition int) error {
	var status RoundStatus
	if err := tx.QueryRow(ctx, `
		SELECT status FROM table_rounds WHERE id = $1 AND tenant_id = $2 FOR UPDATE`,
		roundID, tenantID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRoundNotFound
		}
		return fmt.Errorf("tablegame: lock seal round: %w", err)
	}
	if status != StatusLocked {
		return invalidTransition(status, StatusDrawing)
	}
	round, err := getRound(ctx, tx, tenantID, roundID)
	if err != nil {
		return err
	}
	if round.Result != nil {
		return ErrResultImmutable
	}
	game, err := ResolveGame(round.GameID)
	if err != nil {
		return err
	}
	engine, err := NewEngine(game)
	if err != nil {
		return err
	}
	if _, err := engine.Outcome(draw); err != nil {
		return err
	}
	payload, err := json.Marshal(draw)
	if err != nil {
		return fmt.Errorf("tablegame: encode result: %w", err)
	}
	sum := sha256.Sum256(payload)
	hash := hex.EncodeToString(sum[:])
	tag, err := tx.Exec(ctx, `
		UPDATE table_rounds
		SET status = 'drawing', draw_at = COALESCE(draw_at, now()), sealed_at = now(),
		    result = $3::jsonb, result_hash = $4, shoe_id = $5, shoe_position = $6
		WHERE id = $1 AND tenant_id = $2 AND status = 'locked'`,
		roundID, tenantID, string(payload), hash, nullableString(shoeID), shoePosition)
	if err != nil {
		return fmt.Errorf("tablegame: seal result: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrResultImmutable
	}
	return nil
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}
