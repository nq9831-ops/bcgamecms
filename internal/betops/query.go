package betops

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

// indexedFilter reports whether at least one indexed predicate is present.
// BOB-003 requires an indexed condition so the admin query can never trigger a
// full-table scan: one of bet id / round / user / device is mandatory (the
// tenant_id predicate is always added and does not count).
func indexedFilter(f BetFilter) bool {
	return f.BetID != "" || f.RoundID != "" || f.UserID != "" || f.DeviceID != "" || f.GameID != "" || f.TableID != ""
}

// validateQuery enforces the operator safety rules from BOB-001~003:
//   - at least one indexed predicate (no unbounded scans);
//   - a time window that exists and is within QueryMaxRangeDays;
//   - limit within 1..500.
func (s *Store) validateQuery(f BetFilter) error {
	if !indexedFilter(f) {
		return &Violation{Code: "BOB_QUERY_NO_INDEX", HTTPStatus: 422,
			Detail: "one of bet_id, round_id, user_id, device_id, game_id, table_id is required"}
	}
	if f.From.IsZero() || f.To.IsZero() {
		return &Violation{Code: "BOB_QUERY_TIME_REQUIRED", HTTPStatus: 422,
			Detail: "from and to are required"}
	}
	if f.To.Before(f.From) {
		return &Violation{Code: "BOB_QUERY_TIME_INVALID", HTTPStatus: 422,
			Detail: "to must not be before from"}
	}
	maxRange := time.Duration(s.cfg.QueryMaxRangeDays) * 24 * time.Hour
	if f.To.Sub(f.From) > maxRange {
		return &Violation{Code: "BOB_QUERY_RANGE_TOO_WIDE", HTTPStatus: 422,
			Detail: "time range exceeds " + strconv.Itoa(s.cfg.QueryMaxRangeDays) + " days"}
	}
	if f.Limit < 0 || f.Limit > 500 {
		return &Violation{Code: "BOB_QUERY_INVALID_LIMIT", HTTPStatus: 422,
			Detail: "limit must be 0..500"}
	}
	return nil
}

// QueryBets returns a tenant-scoped cursor page of bets for the operator
// console. The cursor is an opaque (placed_at,id) tuple; deep offsets are
// never used. BOB-001~003.
func (s *Store) QueryBets(ctx context.Context, tenantID string, f BetFilter) (BetSearchPage, error) {
	var page BetSearchPage
	if err := s.validateQuery(f); err != nil {
		return page, err
	}
	limit := f.Limit
	if limit == 0 {
		limit = 100
	}

	args := []any{tenantID}
	where := []string{"tenant_id = $1"}
	add := func(cond string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.BetID != "" {
		add("id = $%d", f.BetID)
	}
	if f.RoundID != "" {
		add("round_id = $%d", f.RoundID)
	}
	if f.UserID != "" {
		add("user_id = $%d", f.UserID)
	}
	if f.GameID != "" {
		add("game_id = $%d", f.GameID)
	}
	if f.TableID != "" {
		add("table_id = $%d", f.TableID)
	}
	if f.DeviceID != "" {
		add("device_id = $%d", f.DeviceID)
	}
	if f.ClientIP != "" {
		add("client_ip::text = $%d", f.ClientIP)
	}
	if f.Status != 0 {
		add("status = $%d", f.Status)
	}
	add("placed_at >= $%d", f.From)
	add("placed_at <= $%d", f.To)
	if f.MinAmount > 0 {
		add("total_stake_minor >= $%d", f.MinAmount)
	}
	if f.MaxAmount > 0 {
		add("total_stake_minor <= $%d", f.MaxAmount)
	}
	if f.Cursor != "" {
		placedAt, id, err := decodeBetCursor(f.Cursor)
		if err != nil {
			return page, &Violation{Code: "BOB_QUERY_INVALID_CURSOR", HTTPStatus: 422, Detail: "invalid cursor"}
		}
		args = append(args, placedAt, id)
		where = append(where, fmt.Sprintf("(placed_at, id) < ($%d::timestamptz, $%d::text)", len(args)-1, len(args)))
	}
	args = append(args, limit+1)
	query := `SELECT id, tenant_id, user_id, round_id, game_id, table_id, currency,
		total_stake_minor, odds_snapshot, status, source, rule_version, device_id,
		client_ip::text, last_adjust_id, placed_at, settled_at
		FROM bets WHERE ` + strings.Join(where, " AND ") +
		` ORDER BY placed_at DESC, id DESC LIMIT $` + strconv.Itoa(len(args))

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return page, fmt.Errorf("betops: query bets: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var b BetSearchHit
		if err := rows.Scan(&b.ID, &b.TenantID, &b.UserID, &b.RoundID, &b.GameID, &b.TableID,
			&b.Currency, &b.TotalStakeMinor, &b.OddsSnapshot, &b.Status, &b.Source,
			&b.RuleVersion, &b.DeviceID, &b.ClientIP, &b.LastAdjustID, &b.PlacedAt, &b.SettledAt); err != nil {
			return page, fmt.Errorf("betops: query bets scan: %w", err)
		}
		page.Bets = append(page.Bets, b)
	}
	if err := rows.Err(); err != nil {
		return page, fmt.Errorf("betops: query bets iterate: %w", err)
	}
	if len(page.Bets) > limit {
		page.Bets = page.Bets[:limit]
		last := page.Bets[len(page.Bets)-1]
		page.NextCursor = encodeBetCursor(last.PlacedAt, last.ID)
		page.HasMore = true
	}
	return page, nil
}

// GetSnapshot returns BOB-004~005: the bet, its items, and an explicit list of
// missing optional fields. Cross-domain correlated data (round, draw result,
// ledger lines, risk decision, ticket) is guarded by the caller's permission
// and intentionally not joined here; the operator console fetches it through
// the respective domain endpoints.
func (s *Store) GetSnapshot(ctx context.Context, tenantID, betID string) (BetSnapshot, error) {
	var snap BetSnapshot
	var b BetSearchHit
	err := s.pool.QueryRow(ctx, `SELECT id, tenant_id, user_id, round_id, game_id, table_id, currency,
		total_stake_minor, odds_snapshot, status, source, rule_version, device_id,
		client_ip::text, last_adjust_id, placed_at, settled_at
		FROM bets WHERE id=$1 AND tenant_id=$2`, betID, tenantID).Scan(
		&b.ID, &b.TenantID, &b.UserID, &b.RoundID, &b.GameID, &b.TableID,
		&b.Currency, &b.TotalStakeMinor, &b.OddsSnapshot, &b.Status, &b.Source,
		&b.RuleVersion, &b.DeviceID, &b.ClientIP, &b.LastAdjustID, &b.PlacedAt, &b.SettledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return snap, &Violation{Code: "BOB_BET_NOT_FOUND", HTTPStatus: 404}
	}
	if err != nil {
		return snap, fmt.Errorf("betops: get bet: %w", err)
	}
	snap.Bet = b
	snap.Odds = b.OddsSnapshot

	if b.RuleVersion == nil {
		snap.Missing = append(snap.Missing, "rule_version")
	}
	if b.DeviceID == nil {
		snap.Missing = append(snap.Missing, "device_id")
	}
	if b.ClientIP == nil {
		snap.Missing = append(snap.Missing, "client_ip")
	}

	rows, err := s.pool.Query(ctx, `SELECT bet_id, item_no, bet_type, selection, stake_minor, odds_snapshot, payout_minor
		FROM bet_items WHERE bet_id=$1 ORDER BY item_no`, betID)
	if err != nil {
		return snap, fmt.Errorf("betops: get bet items: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var it BetItem
		if err := rows.Scan(&it.BetID, &it.ItemNo, &it.BetType, &it.Selection, &it.StakeMinor,
			&it.OddsSnapshot, &it.PayoutMinor); err != nil {
			return snap, fmt.Errorf("betops: scan bet item: %w", err)
		}
		snap.Items = append(snap.Items, it)
	}
	if err := rows.Err(); err != nil {
		return snap, fmt.Errorf("betops: iterate bet items: %w", err)
	}
	if snap.Items == nil {
		snap.Items = []BetItem{}
	}
	return snap, nil
}

// RecordSearch persists the search criteria only (BOB-006). It never stores
// result values or amounts. Called by the handler after a successful query.
func (s *Store) RecordSearch(ctx context.Context, tenantID, actorID string, criteria any, resultCount int) error {
	if tenantID == "" || actorID == "" {
		return &Violation{Code: "BOB_SEARCH_INVALID_ACTOR", HTTPStatus: 422, Detail: "tenant and actor are required"}
	}
	raw, err := json.Marshal(criteria)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO bet_search_history (tenant_id, actor_id, criteria, result_count)
		VALUES ($1,$2,$3::jsonb,$4)`, tenantID, actorID, string(raw), resultCount)
	if err != nil {
		return fmt.Errorf("betops: record search: %w", err)
	}
	return nil
}

// ListSearchHistory returns an actor's recent search criteria for audit.
func (s *Store) ListSearchHistory(ctx context.Context, tenantID, actorID string, limit int) ([]SearchHistoryRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `SELECT id, tenant_id, actor_id, criteria::text, result_count, created_at
		FROM bet_search_history WHERE tenant_id=$1 AND actor_id=$2 ORDER BY created_at DESC, id DESC LIMIT $3`,
		tenantID, actorID, limit)
	if err != nil {
		return nil, fmt.Errorf("betops: list search history: %w", err)
	}
	defer rows.Close()
	var out []SearchHistoryRecord
	for rows.Next() {
		var rec SearchHistoryRecord
		if err := rows.Scan(&rec.ID, &rec.TenantID, &rec.ActorID, &rec.Criteria, &rec.ResultCount, &rec.CreatedAt); err != nil {
			return nil, fmt.Errorf("betops: scan search history: %w", err)
		}
		out = append(out, rec)
	}
	if out == nil {
		out = []SearchHistoryRecord{}
	}
	return out, rows.Err()
}

type betCursor struct {
	PlacedAt time.Time `json:"t"`
	ID       string    `json:"i"`
}

func encodeBetCursor(placedAt time.Time, id string) string {
	raw, _ := json.Marshal(betCursor{PlacedAt: placedAt.UTC(), ID: id})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeBetCursor(token string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return time.Time{}, "", err
	}
	var c betCursor
	if err := json.Unmarshal(raw, &c); err != nil || c.ID == "" || c.PlacedAt.IsZero() {
		return time.Time{}, "", errors.New("invalid cursor payload")
	}
	return c.PlacedAt, c.ID, nil
}
