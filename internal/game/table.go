package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

var (
	// ErrTableNotFound indicates that the table does not exist in the tenant.
	ErrTableNotFound = errors.New("game: table not found")
	// ErrInvalidTableTransition indicates that a table status change is not allowed.
	ErrInvalidTableTransition = errors.New("game: invalid table transition")
)

// Table is a tenant-scoped game table and its betting limits.
type Table struct {
	ID          string
	Name        string
	GameID      string
	Currency    string
	MinBetMinor int64
	MaxBetMinor int64
	Status      int16
	OddsConfig  json.RawMessage
}

// GetTable returns one table visible to tenantID.
func (s *Store) GetTable(ctx context.Context, tenantID, tableID string) (Table, error) {
	var table Table
	var odds []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, COALESCE(to_jsonb(game_tables)->>'name', id), game_id, currency, min_bet_minor, max_bet_minor, status, odds_config
		FROM game_tables WHERE id = $1 AND tenant_id = $2`,
		tableID, tenantID).Scan(
		&table.ID, &table.Name, &table.GameID, &table.Currency, &table.MinBetMinor, &table.MaxBetMinor, &table.Status, &odds,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Table{}, ErrTableNotFound
	}
	if err != nil {
		return Table{}, fmt.Errorf("game: get table: %w", err)
	}
	table.OddsConfig = json.RawMessage(odds)
	return table, nil
}

// ListTables returns the tenant's tables ordered by id.
func (s *Store) ListTables(ctx context.Context, tenantID string) ([]Table, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, COALESCE(to_jsonb(game_tables)->>'name', id), game_id, currency, min_bet_minor, max_bet_minor, status, odds_config
		FROM game_tables WHERE tenant_id = $1 ORDER BY id`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("game: list tables: %w", err)
	}
	defer rows.Close()

	var tables []Table
	for rows.Next() {
		var table Table
		var odds []byte
		if err := rows.Scan(&table.ID, &table.Name, &table.GameID, &table.Currency, &table.MinBetMinor, &table.MaxBetMinor, &table.Status, &odds); err != nil {
			return nil, fmt.Errorf("game: scan table: %w", err)
		}
		table.OddsConfig = json.RawMessage(odds)
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("game: iterate tables: %w", err)
	}
	return tables, nil
}

// SetTableStatus atomically changes a table only when its current status matches from.
func (s *Store) SetTableStatus(ctx context.Context, tenantID, tableID string, from, to int16) error {
	if !validTableTransition(from, to) {
		return fmt.Errorf("%w: %d -> %d", ErrInvalidTableTransition, from, to)
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE game_tables AS gt SET status = $3
		WHERE gt.id = $1 AND gt.tenant_id = $2 AND gt.status = $4
		  AND ($3::smallint <> $5::smallint OR NOT EXISTS (
			SELECT 1 FROM rounds r
			WHERE r.tenant_id = gt.tenant_id AND r.table_id = gt.id
			  AND r.status BETWEEN $6::smallint AND $7::smallint
		  ))`,
		tableID, tenantID, to, from, TableStatusClosed, RoundStatusScheduled, RoundStatusSettling)
	if err != nil {
		return fmt.Errorf("game: set table status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		if _, err := s.GetTable(ctx, tenantID, tableID); err != nil {
			return err
		}
		return fmt.Errorf("%w: %d -> %d", ErrInvalidTableTransition, from, to)
	}
	return nil
}

func validTableTransition(from, to int16) bool {
	switch from {
	case TableStatusOpen:
		return to == TableStatusLocked || to == TableStatusMaint || to == TableStatusClosed
	case TableStatusLocked:
		return to == TableStatusOpen || to == TableStatusMaint || to == TableStatusClosed
	case TableStatusMaint:
		return to == TableStatusMaint || to == TableStatusOpen || to == TableStatusClosed
	default:
		return false
	}
}
