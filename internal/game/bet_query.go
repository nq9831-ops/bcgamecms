package game

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrBetNotFound indicates that the bet does not exist in the tenant.
var ErrBetNotFound = errors.New("game: bet not found")

// ErrInvalidBetCursor indicates that the bet cursor cannot be decoded.
var ErrInvalidBetCursor = errors.New("game: invalid bet cursor")

// BetFilter selects bets for an administrator query. A zero Status means any.
type BetFilter struct {
	RoundID string
	UserID  string
	GameID  string
	TableID string
	Status  int16
	From    time.Time
	To      time.Time
	Limit   int
	Cursor  string
}

// Bet is a bet snapshot returned by the read model.
type Bet struct {
	ID               string          `json:"id"`
	TenantID         string          `json:"tenant_id"`
	UserID           string          `json:"user_id"`
	RoundID          string          `json:"round_id"`
	RoundKind        int16           `json:"round_kind"`
	GameID           string          `json:"game_id"`
	TableID          string          `json:"table_id"`
	Currency         string          `json:"currency"`
	TotalStakeMinor  int64           `json:"total_stake_minor"`
	TotalPayoutMinor *int64          `json:"total_payout_minor,omitempty"`
	NetWinMinor      *int64          `json:"net_win_minor,omitempty"`
	OddsSnapshot     json.RawMessage `json:"odds_snapshot"`
	Status           int16           `json:"status"`
	Source           int16           `json:"source"`
	PluginVersion    string          `json:"plugin_version"`
	PlacedAt         time.Time       `json:"placed_at"`
	SettledAt        *time.Time      `json:"settled_at,omitempty"`
}

// BetItem is one selection within a bet.
type BetItem struct {
	BetID        string    `json:"bet_id"`
	ItemNo       int16     `json:"item_no"`
	PlacedAt     time.Time `json:"placed_at"`
	BetType      string    `json:"bet_type"`
	Selection    string    `json:"selection"`
	StakeMinor   int64     `json:"stake_minor"`
	OddsSnapshot string    `json:"odds_snapshot"`
	Status       int16     `json:"status"`
	PayoutMinor  *int64    `json:"payout_minor,omitempty"`
	PrizeTier    *int16    `json:"prize_tier,omitempty"`
}

// BetDetail returns a bet together with all of its items.
type BetDetail struct {
	Bet   Bet       `json:"bet"`
	Items []BetItem `json:"items"`
}

// BetPage is one cursor page ordered by placed_at descending, then id descending.
type BetPage struct {
	Bets       []Bet  `json:"bets"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// ListBets returns a tenant-scoped cursor page of bets.
func (s *Store) ListBets(ctx context.Context, tenantID string, filter BetFilter) (BetPage, error) {
	var page BetPage
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}

	args := []any{tenantID}
	where := []string{"tenant_id = $1"}
	add := func(condition string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf(condition, len(args)))
	}
	if filter.RoundID != "" {
		add("round_id = $%d", filter.RoundID)
	}
	if filter.UserID != "" {
		add("user_id = $%d", filter.UserID)
	}
	if filter.GameID != "" {
		add("game_id = $%d", filter.GameID)
	}
	if filter.TableID != "" {
		add("table_id = $%d", filter.TableID)
	}
	if filter.Status != 0 {
		add("status = $%d", filter.Status)
	}
	if !filter.From.IsZero() {
		add("placed_at >= $%d", filter.From)
	}
	if !filter.To.IsZero() {
		add("placed_at <= $%d", filter.To)
	}
	if filter.Cursor != "" {
		cursorTime, cursorID, err := decodeBetCursor(filter.Cursor)
		if err != nil {
			return page, err
		}
		args = append(args, cursorTime, cursorID)
		where = append(where, fmt.Sprintf("(placed_at, id) < ($%d::timestamptz, $%d::text)", len(args)-1, len(args)))
	}
	args = append(args, limit)
	query := `
		SELECT id, tenant_id, user_id, round_id, round_kind, game_id, table_id, currency,
		       total_stake_minor, total_payout_minor, net_win_minor, odds_snapshot,
		       status, source, plugin_version, placed_at, settled_at
		FROM bets
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY placed_at DESC, id DESC
		LIMIT $` + strconv.Itoa(len(args))

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return page, fmt.Errorf("game: list bets: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var bet Bet
		if err := rows.Scan(
			&bet.ID, &bet.TenantID, &bet.UserID, &bet.RoundID, &bet.RoundKind,
			&bet.GameID, &bet.TableID, &bet.Currency, &bet.TotalStakeMinor,
			&bet.TotalPayoutMinor, &bet.NetWinMinor, &bet.OddsSnapshot, &bet.Status,
			&bet.Source, &bet.PluginVersion, &bet.PlacedAt, &bet.SettledAt,
		); err != nil {
			return page, fmt.Errorf("game: list bets: scan: %w", err)
		}
		page.Bets = append(page.Bets, bet)
	}
	if err := rows.Err(); err != nil {
		return page, fmt.Errorf("game: list bets: iterate: %w", err)
	}
	if len(page.Bets) == limit && len(page.Bets) > 0 {
		last := page.Bets[len(page.Bets)-1]
		page.NextCursor = encodeBetCursor(last.PlacedAt, last.ID)
	}
	return page, nil
}

// GetBet returns one tenant-scoped bet and its items.
func (s *Store) GetBet(ctx context.Context, tenantID, betID string) (BetDetail, error) {
	var detail BetDetail
	err := s.pool.QueryRow(ctx, `
		SELECT id, tenant_id, user_id, round_id, round_kind, game_id, table_id, currency,
		       total_stake_minor, total_payout_minor, net_win_minor, odds_snapshot,
		       status, source, plugin_version, placed_at, settled_at
		FROM bets WHERE id = $1 AND tenant_id = $2`, betID, tenantID).Scan(
		&detail.Bet.ID, &detail.Bet.TenantID, &detail.Bet.UserID, &detail.Bet.RoundID,
		&detail.Bet.RoundKind, &detail.Bet.GameID, &detail.Bet.TableID, &detail.Bet.Currency,
		&detail.Bet.TotalStakeMinor, &detail.Bet.TotalPayoutMinor, &detail.Bet.NetWinMinor,
		&detail.Bet.OddsSnapshot, &detail.Bet.Status, &detail.Bet.Source,
		&detail.Bet.PluginVersion, &detail.Bet.PlacedAt, &detail.Bet.SettledAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return detail, ErrBetNotFound
	}
	if err != nil {
		return detail, fmt.Errorf("game: get bet: %w", err)
	}

	rows, err := s.pool.Query(ctx, `
		SELECT bet_id, item_no, placed_at, bet_type, selection, stake_minor,
		       odds_snapshot, status, payout_minor, prize_tier
		FROM bet_items WHERE bet_id = $1 ORDER BY item_no`, betID)
	if err != nil {
		return detail, fmt.Errorf("game: get bet: items: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item BetItem
		if err := rows.Scan(
			&item.BetID, &item.ItemNo, &item.PlacedAt, &item.BetType, &item.Selection,
			&item.StakeMinor, &item.OddsSnapshot, &item.Status, &item.PayoutMinor, &item.PrizeTier,
		); err != nil {
			return detail, fmt.Errorf("game: get bet: scan item: %w", err)
		}
		detail.Items = append(detail.Items, item)
	}
	if err := rows.Err(); err != nil {
		return detail, fmt.Errorf("game: get bet: iterate items: %w", err)
	}
	return detail, nil
}

func encodeBetCursor(placedAt time.Time, id string) string {
	raw := placedAt.UTC().Format(time.RFC3339Nano) + "|" + id
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeBetCursor(cursor string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", ErrInvalidBetCursor
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 || parts[1] == "" {
		return time.Time{}, "", ErrInvalidBetCursor
	}
	placedAt, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", ErrInvalidBetCursor
	}
	return placedAt, parts[1], nil
}
