package tablegame

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// CurrentRound returns the newest round for a tenant-scoped table.
func (s *Store) CurrentRound(ctx context.Context, tenantID, tableID string) (Round, error) {
	return s.getRound(ctx, tenantID, tableID, false)
}

// GetActiveRound returns the newest round that still occupies a table's active slot.
func (s *Store) GetActiveRound(ctx context.Context, tenantID, tableID string) (Round, error) {
	return s.getRound(ctx, tenantID, tableID, true)
}

func (s *Store) getRound(ctx context.Context, tenantID, tableID string, activeOnly bool) (Round, error) {
	where := "tenant_id = $1 AND table_id = $2"
	if activeOnly {
		where += " AND status IN ('scheduled','open','locked','drawing')"
	}
	round, err := scanRound(s.pool.QueryRow(ctx, `
		SELECT id, tenant_id, table_id, game_id, round_no, status, opened_at, lock_at,
		       draw_at, sealed_at, settled_at, voided_at, result, result_hash, shoe_id, shoe_position
		FROM table_rounds
		WHERE `+where+`
		ORDER BY round_no DESC, id DESC LIMIT 1`, tenantID, tableID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Round{}, ErrRoundNotFound
	}
	if err != nil {
		return Round{}, fmt.Errorf("tablegame: get round: %w", err)
	}
	return round, nil
}

// ListResults returns newest-first sealed result DTOs for a table.
func (s *Store) ListResults(ctx context.Context, tenantID, tableID string, limit int) (ResultPage, error) {
	var page ResultPage
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, tenant_id, table_id, game_id, round_no, status, opened_at, lock_at,
		       draw_at, sealed_at, settled_at, voided_at, result, result_hash, shoe_id, shoe_position
		FROM table_rounds
		WHERE tenant_id = $1 AND table_id = $2 AND result IS NOT NULL
		ORDER BY round_no DESC, id DESC LIMIT $3`, tenantID, tableID, limit)
	if err != nil {
		return page, fmt.Errorf("tablegame: list results: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		round, err := scanRound(rows)
		if err != nil {
			return page, fmt.Errorf("tablegame: scan result: %w", err)
		}
		page.Results = append(page.Results, round)
	}
	if err := rows.Err(); err != nil {
		return page, fmt.Errorf("tablegame: iterate results: %w", err)
	}
	return page, nil
}

// GetRoad returns the settled bead-road points for a table.
func (s *Store) GetRoad(ctx context.Context, tenantID, tableID string, limit int) (RoadDTO, error) {
	road := RoadDTO{Points: make([]RoadPoint, 0)}
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	var gameID string
	if err := s.pool.QueryRow(ctx, `SELECT game_id FROM game_tables WHERE id = $1 AND tenant_id = $2`, tableID, tenantID).Scan(&gameID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return road, fmt.Errorf("tablegame: table not found")
		}
		return road, fmt.Errorf("tablegame: load road game: %w", err)
	}
	game, err := ResolveGame(gameID)
	if err != nil {
		return road, err
	}
	road.Game = game
	engine, err := NewEngine(game)
	if err != nil {
		return road, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, tenant_id, table_id, game_id, round_no, status, opened_at, lock_at,
		       draw_at, sealed_at, settled_at, voided_at, result, result_hash, shoe_id, shoe_position
		FROM table_rounds
		WHERE tenant_id = $1 AND table_id = $2 AND status = 'settled' AND result IS NOT NULL
		ORDER BY round_no ASC, id ASC LIMIT $3`, tenantID, tableID, limit)
	if err != nil {
		return road, fmt.Errorf("tablegame: get road: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		round, err := scanRound(rows)
		if err != nil {
			return road, fmt.Errorf("tablegame: scan road round: %w", err)
		}
		point, err := engine.RoadPoint(round.Result.Draw, round.ID)
		if err != nil {
			return road, err
		}
		road.Points = append(road.Points, point)
	}
	if err := rows.Err(); err != nil {
		return road, fmt.Errorf("tablegame: iterate road: %w", err)
	}
	return road, nil
}
