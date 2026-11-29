// Package gamecatalog owns the tenant-scoped game directory, rule and asset
// mappings, display switches, betting switches, and their audit trail.
package gamecatalog

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound      = errors.New("gamecatalog: game not found")
	ErrHidden        = errors.New("gamecatalog: game is hidden")
	ErrNotAccepting  = errors.New("gamecatalog: game is not accepting bets")
	ErrInvalidTenant = errors.New("gamecatalog: tenant_id is required")
	ErrInvalidActor  = errors.New("gamecatalog: actor is required")
	ErrInvalidCursor = errors.New("gamecatalog: invalid cursor")
)

const (
	StatusActive      = "ACTIVE"
	StatusMaintenance = "MAINTENANCE"
	StatusDisabled    = "DISABLED"
)

// Config selects the schema containing the catalog migration.
type Config struct {
	Schema string
}

// Store provides tenant-safe catalog operations.
type Store struct {
	pool   *pgxpool.Pool
	schema string
	table  string
	audit  string
}

// Game is the unified directory and operational state of one tenant game.
type Game struct {
	TenantID       string    `json:"tenant_id"`
	GameID         string    `json:"game_id"`
	Name           string    `json:"name"`
	Category       string    `json:"category"`
	Status         string    `json:"status"`
	DisplayEnabled bool      `json:"display_enabled"`
	AcceptingBets  bool      `json:"accepting_bets"`
	RuleVersion    string    `json:"rule_version"`
	AssetKey       string    `json:"asset_key"`
	CoverURL       string    `json:"cover_url"`
	IconURL        string    `json:"icon_url"`
	HeroURL        string    `json:"hero_url"`
	Description    string    `json:"description"`
	Provider       string    `json:"provider"`
	CategoryID     string    `json:"category_id"`
	Popularity     int64     `json:"popularity"`
	IsNew          bool      `json:"is_new"`
	SortOrder      int       `json:"sort_order"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// Filter narrows the visible directory. Cursor is opaque to API clients.
type Filter struct {
	CategoryID string
	Search     string
	Cursor     string
	Limit      int
}

// GamePage is a keyset-paginated visible directory.
type GamePage struct {
	Items      []Game `json:"items"`
	NextCursor string `json:"next_cursor"`
	HasMore    bool   `json:"has_more"`
}

var identifierPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// NewStore validates the schema and returns a catalog store.
func NewStore(pool *pgxpool.Pool, cfg Config) (*Store, error) {
	if pool == nil {
		return nil, errors.New("gamecatalog: nil pool")
	}
	if !identifierPattern.MatchString(cfg.Schema) {
		return nil, errors.New("gamecatalog: invalid schema")
	}
	prefix := pgx.Identifier{cfg.Schema}.Sanitize()
	return &Store{
		pool: pool, schema: cfg.Schema, table: prefix + ".game_catalog", audit: prefix + ".game_catalog_audit",
	}, nil
}

const columns = `tenant_id, game_id, name, category, status, display_enabled,
	accepting_bets, rule_version, asset_key, cover_url, icon_url, hero_url,
	description, provider, category_id, popularity, is_new, sort_order, created_at, updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanGame(row rowScanner) (Game, error) {
	var item Game
	err := row.Scan(&item.TenantID, &item.GameID, &item.Name, &item.Category, &item.Status,
		&item.DisplayEnabled, &item.AcceptingBets, &item.RuleVersion, &item.AssetKey,
		&item.CoverURL, &item.IconURL, &item.HeroURL, &item.Description, &item.Provider,
		&item.CategoryID, &item.Popularity, &item.IsNew, &item.SortOrder, &item.CreatedAt, &item.UpdatedAt)
	return item, err
}

// Get returns a game whether or not it is visible, scoped to tenantID.
func (s *Store) Get(ctx context.Context, tenantID, gameID string) (Game, error) {
	if err := validateTenant(tenantID); err != nil {
		return Game{}, err
	}
	item, err := scanGame(s.pool.QueryRow(ctx, `SELECT `+columns+` FROM `+s.table+`
		WHERE tenant_id=$1 AND game_id=$2`, tenantID, gameID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Game{}, ErrNotFound
	}
	if err != nil {
		return Game{}, fmt.Errorf("gamecatalog: get game: %w", err)
	}
	return item, nil
}

// GetVisible returns only an active, displayed game.
func (s *Store) GetVisible(ctx context.Context, tenantID, gameID string) (Game, error) {
	item, err := s.Get(ctx, tenantID, gameID)
	if err != nil {
		return Game{}, err
	}
	if !item.DisplayEnabled || item.Status != StatusActive {
		return Game{}, ErrNotFound
	}
	return item, nil
}

// List returns every game in the tenant, including hidden and closed games.
func (s *Store) List(ctx context.Context, tenantID string) ([]Game, error) {
	if err := validateTenant(tenantID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+columns+` FROM `+s.table+`
		WHERE tenant_id=$1 ORDER BY sort_order, game_id`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("gamecatalog: list: %w", err)
	}
	defer rows.Close()
	items := make([]Game, 0)
	for rows.Next() {
		item, err := scanGame(rows)
		if err != nil {
			return nil, fmt.Errorf("gamecatalog: scan: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("gamecatalog: iterate: %w", err)
	}
	return items, nil
}

// ListVisible returns the active, displayed directory ordered by sort_order.
func (s *Store) ListVisible(ctx context.Context, tenantID string, filter Filter) (GamePage, error) {
	if err := validateTenant(tenantID); err != nil {
		return GamePage{}, err
	}
	args := []any{tenantID}
	where := `tenant_id=$1 AND display_enabled AND status='ACTIVE'`
	if filter.CategoryID != "" {
		args = append(args, filter.CategoryID)
		where += fmt.Sprintf(` AND category_id=$%d`, len(args))
	}
	if filter.Search != "" {
		args = append(args, "%"+escapeLike(filter.Search)+"%")
		where += fmt.Sprintf(` AND name ILIKE $%d ESCAPE '\'`, len(args))
	}
	if filter.Cursor != "" {
		sortOrder, gameID, err := decodeCursor(filter.Cursor)
		if err != nil {
			return GamePage{}, err
		}
		args = append(args, sortOrder, gameID)
		where += fmt.Sprintf(` AND (sort_order, game_id) > ($%d, $%d)`, len(args)-1, len(args))
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, `SELECT `+columns+` FROM `+s.table+` WHERE `+where+
		` ORDER BY sort_order, game_id LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return GamePage{}, fmt.Errorf("gamecatalog: list visible: %w", err)
	}
	defer rows.Close()
	page := GamePage{Items: make([]Game, 0)}
	for rows.Next() {
		item, err := scanGame(rows)
		if err != nil {
			return GamePage{}, fmt.Errorf("gamecatalog: scan visible: %w", err)
		}
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return GamePage{}, fmt.Errorf("gamecatalog: iterate visible: %w", err)
	}
	if len(page.Items) > limit {
		page.HasMore = true
		page.Items = page.Items[:limit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = base64.StdEncoding.EncodeToString([]byte(strconv.Itoa(last.SortOrder) + "|" + last.GameID))
	}
	return page, nil
}

// SetDisplay changes visibility and atomically disables betting when hidden.
func (s *Store) SetDisplay(ctx context.Context, tenantID, gameID string, enabled bool, actor string) (Game, error) {
	return s.switchValue(ctx, tenantID, gameID, actor, "display_enabled", enabled)
}

// SetAccepting changes the operational betting switch. A hidden or inactive
// game cannot be enabled.
func (s *Store) SetAccepting(ctx context.Context, tenantID, gameID string, enabled bool, actor string) (Game, error) {
	return s.switchValue(ctx, tenantID, gameID, actor, "accepting_bets", enabled)
}

func (s *Store) switchValue(ctx context.Context, tenantID, gameID, actor, column string, enabled bool) (Game, error) {
	if err := validateTenant(tenantID); err != nil {
		return Game{}, err
	}
	if strings.TrimSpace(actor) == "" {
		return Game{}, ErrInvalidActor
	}
	if column != "display_enabled" && column != "accepting_bets" {
		return Game{}, errors.New("gamecatalog: invalid switch")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Game{}, fmt.Errorf("gamecatalog: begin switch: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('search_path', $1, true)`, s.schema); err != nil {
		return Game{}, fmt.Errorf("gamecatalog: set schema: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('bcgame.catalog_actor', $1, true)`, actor); err != nil {
		return Game{}, fmt.Errorf("gamecatalog: set audit actor: %w", err)
	}
	query := `UPDATE ` + s.table + ` SET ` + column + `=$3, updated_at=now() WHERE tenant_id=$1 AND game_id=$2`
	if column == "accepting_bets" && enabled {
		query += ` AND display_enabled AND status='ACTIVE'`
	}
	tag, err := tx.Exec(ctx, query, tenantID, gameID, enabled)
	if err != nil {
		return Game{}, fmt.Errorf("gamecatalog: update switch: %w", err)
	}
	if tag.RowsAffected() == 0 {
		item, getErr := s.Get(ctx, tenantID, gameID)
		if getErr != nil {
			return Game{}, getErr
		}
		if enabled {
			if !item.DisplayEnabled {
				return Game{}, ErrHidden
			}
			return Game{}, ErrNotAccepting
		}
		return Game{}, ErrNotFound
	}
	item, err := scanGame(tx.QueryRow(ctx, `SELECT `+columns+` FROM `+s.table+`
		WHERE tenant_id=$1 AND game_id=$2`, tenantID, gameID))
	if err != nil {
		return Game{}, fmt.Errorf("gamecatalog: read switch: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Game{}, fmt.Errorf("gamecatalog: commit switch: %w", err)
	}
	return item, nil
}

// Querier is implemented by pgx pools and transactions.
type Querier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// QueryRow allows the store to be used directly as an acceptance querier.
func (s *Store) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return s.pool.QueryRow(ctx, sql, args...)
}

// CheckAccepting is the server-side authorization gate for every new bet.
// Passing a transaction holds a row lock through bet insertion, serializing the
// decision with operational switch changes. The configured catalog schema is
// always explicit; connection search_path is not part of this decision.
func (s *Store) CheckAccepting(ctx context.Context, q Querier, tenantID, gameID string) error {
	if err := validateTenant(tenantID); err != nil {
		return err
	}
	var status string
	var display, accepting bool
	err := q.QueryRow(ctx, `SELECT status, display_enabled, accepting_bets FROM `+s.table+`
		WHERE tenant_id=$1 AND game_id=$2 FOR SHARE`, tenantID, gameID).Scan(&status, &display, &accepting)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("gamecatalog: check accepting: %w", err)
	}
	if !display || status != StatusActive {
		return ErrHidden
	}
	if !accepting {
		return ErrNotAccepting
	}
	return nil
}

func validateTenant(tenantID string) error {
	if strings.TrimSpace(tenantID) == "" {
		return ErrInvalidTenant
	}
	return nil
}

func escapeLike(value string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(value)
}

func decodeCursor(cursor string) (int, string, error) {
	raw, err := base64.StdEncoding.DecodeString(cursor)
	if err != nil {
		return 0, "", ErrInvalidCursor
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 || parts[1] == "" {
		return 0, "", ErrInvalidCursor
	}
	sortOrder, err := strconv.Atoi(parts[0])
	if err != nil || sortOrder < 0 {
		return 0, "", ErrInvalidCursor
	}
	return sortOrder, parts[1], nil
}
