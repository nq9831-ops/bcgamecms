package admin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type idKind int

const (
	textID idKind = iota
	integerID
)

type cursorValue struct {
	CreatedAt time.Time
	ID        any
}

type listOptions struct {
	TenantID string
	Status   *int64
	Cursor   *cursorValue
	Limit    int
}

type scannedRow[T any] struct {
	Item      T
	CreatedAt time.Time
	ID        any
}

func (s *Store) handleDeposits(w http.ResponseWriter, r *http.Request) {
	opts, err := parseListOptions(r, textID, 7)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	items, next, err := listRows(r.Context(), s.pool, s.depositSchema+".deposit_orders", "created_at",
		"id, tenant_id, user_id, amount_minor, credited_minor, currency, status, created_at",
		opts, scanDeposit)
	if err != nil {
		http.Error(w, "query deposits", http.StatusInternalServerError)
		return
	}
	writeList(w, items, next)
}

func (s *Store) handleWithdrawals(w http.ResponseWriter, r *http.Request) {
	opts, err := parseListOptions(r, textID, 9)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	items, next, err := listRows(r.Context(), s.pool, s.withdrawSchema+".withdrawal_orders", "created_at",
		"id, tenant_id, user_id, amount_minor, fee_minor, currency, status, created_at",
		opts, scanWithdrawal)
	if err != nil {
		http.Error(w, "query withdrawals", http.StatusInternalServerError)
		return
	}
	writeList(w, items, next)
}

func (s *Store) handleBets(w http.ResponseWriter, r *http.Request) {
	opts, err := parseListOptions(r, textID, 6)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	items, next, err := listRows(r.Context(), s.pool, s.gameSchema+".bets", "placed_at",
		"id, tenant_id, user_id, game_id, total_stake_minor, total_payout_minor, status, placed_at",
		opts, scanBet)
	if err != nil {
		http.Error(w, "query bets", http.StatusInternalServerError)
		return
	}
	writeList(w, items, next)
}

func (s *Store) handleDiffs(w http.ResponseWriter, r *http.Request) {
	opts, err := parseListOptions(r, integerID, 3)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	items, next, err := listRows(r.Context(), s.pool, s.depositSchema+".deposit_diffs", "created_at",
		"id, tenant_id, order_id, user_id, type, status, diff_minor, currency, created_at",
		opts, scanDiff)
	if err != nil {
		http.Error(w, "query diffs", http.StatusInternalServerError)
		return
	}
	writeList(w, items, next)
}

func (s *Store) handleUsers(w http.ResponseWriter, r *http.Request) {
	opts, err := parseListOptions(r, textID, 5)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	items, next, err := listRows(r.Context(), s.pool, s.authSchema+".users", "created_at",
		"id, tenant_id, username, status, kyc_level, vip_level, country, currency, registered_at, created_at",
		opts, scanUser)
	if err != nil {
		http.Error(w, "query users", http.StatusInternalServerError)
		return
	}
	writeList(w, items, next)
}

func parseListOptions(r *http.Request, kind idKind, maxStatus int64) (listOptions, error) {
	query := r.URL.Query()
	opts := listOptions{TenantID: authorizedRequestTenant(r), Limit: 50}
	if opts.TenantID == "" {
		return listOptions{}, fmt.Errorf("tenant_id is required")
	}
	if raw := query.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 200 {
			return listOptions{}, fmt.Errorf("invalid limit")
		}
		opts.Limit = limit
	}
	if raw := query.Get("status"); raw != "" {
		status, err := strconv.ParseInt(raw, 10, 16)
		if err != nil || status < 1 || status > maxStatus {
			return listOptions{}, fmt.Errorf("invalid status")
		}
		opts.Status = &status
	}
	if raw := query.Get("cursor"); raw != "" {
		cursor, err := parseCursor(raw, kind)
		if err != nil {
			return listOptions{}, fmt.Errorf("invalid cursor")
		}
		opts.Cursor = cursor
	}
	return opts, nil
}

func parseCursor(raw string, kind idKind) (*cursorValue, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		decoded, err = base64.URLEncoding.DecodeString(raw)
		if err != nil {
			return nil, err
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(decoded))
	decoder.DisallowUnknownFields()
	var payload struct {
		CreatedAt time.Time       `json:"created_at"`
		ID        json.RawMessage `json:"id"`
	}
	if err := decoder.Decode(&payload); err != nil {
		return nil, err
	}
	if payload.CreatedAt.IsZero() || payload.CreatedAt.Year() < 1 || len(payload.ID) == 0 {
		return nil, fmt.Errorf("incomplete cursor")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("trailing cursor data")
	}

	cursor := &cursorValue{CreatedAt: payload.CreatedAt}
	switch kind {
	case textID:
		var id string
		if err := json.Unmarshal(payload.ID, &id); err != nil || id == "" {
			return nil, fmt.Errorf("invalid text id")
		}
		cursor.ID = id
	case integerID:
		var id int64
		if err := json.Unmarshal(payload.ID, &id); err != nil {
			return nil, fmt.Errorf("invalid integer id")
		}
		cursor.ID = id
	default:
		return nil, fmt.Errorf("unknown id kind")
	}
	return cursor, nil
}

func encodeCursor(createdAt time.Time, id any) (string, error) {
	payload := struct {
		CreatedAt time.Time `json:"created_at"`
		ID        any       `json:"id"`
	}{CreatedAt: createdAt.UTC(), ID: id}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

func listRows[T any](
	ctx context.Context,
	pool *pgxpool.Pool,
	table string,
	timeColumn string,
	columns string,
	opts listOptions,
	scan func(pgx.Row) (T, time.Time, any, error),
) ([]T, string, error) {
	query := `SELECT ` + columns + ` FROM ` + table + ` WHERE tenant_id = $1`
	args := []any{opts.TenantID}
	if opts.Status != nil {
		args = append(args, *opts.Status)
		query += fmt.Sprintf(` AND status = $%d`, len(args))
	}
	if opts.Cursor != nil {
		args = append(args, opts.Cursor.CreatedAt, opts.Cursor.ID)
		query += fmt.Sprintf(` AND (%s < $%d OR (%s = $%d AND id < $%d))`,
			timeColumn, len(args)-1, timeColumn, len(args)-1, len(args))
	}
	args = append(args, opts.Limit+1)
	query += fmt.Sprintf(` ORDER BY %s DESC, id DESC LIMIT $%d`, timeColumn, len(args))

	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	scanned := make([]scannedRow[T], 0, opts.Limit+1)
	for rows.Next() {
		item, createdAt, id, err := scan(rows)
		if err != nil {
			return nil, "", err
		}
		scanned = append(scanned, scannedRow[T]{Item: item, CreatedAt: createdAt, ID: id})
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}

	count := len(scanned)
	if count > opts.Limit {
		count = opts.Limit
	}
	items := make([]T, count)
	for i := 0; i < count; i++ {
		items[i] = scanned[i].Item
	}
	if len(scanned) <= opts.Limit {
		return items, "", nil
	}
	last := scanned[count-1]
	next, err := encodeCursor(last.CreatedAt, last.ID)
	if err != nil {
		return nil, "", err
	}
	return items, next, nil
}

func scanDeposit(row pgx.Row) (depositItem, time.Time, any, error) {
	var item depositItem
	err := row.Scan(&item.ID, &item.TenantID, &item.UserID, &item.AmountMinor, &item.CreditedMinor,
		&item.Currency, &item.Status, &item.CreatedAt)
	return item, item.CreatedAt, item.ID, err
}

func scanWithdrawal(row pgx.Row) (withdrawalItem, time.Time, any, error) {
	var item withdrawalItem
	err := row.Scan(&item.ID, &item.TenantID, &item.UserID, &item.AmountMinor, &item.FeeMinor,
		&item.Currency, &item.Status, &item.CreatedAt)
	return item, item.CreatedAt, item.ID, err
}

func scanBet(row pgx.Row) (betItem, time.Time, any, error) {
	var item betItem
	err := row.Scan(&item.ID, &item.TenantID, &item.UserID, &item.GameID, &item.TotalStakeMinor,
		&item.TotalPayoutMinor, &item.Status, &item.PlacedAt)
	return item, item.PlacedAt, item.ID, err
}

func scanDiff(row pgx.Row) (diffItem, time.Time, any, error) {
	var item diffItem
	err := row.Scan(&item.ID, &item.TenantID, &item.OrderID, &item.UserID, &item.Type, &item.Status,
		&item.DiffMinor, &item.Currency, &item.CreatedAt)
	return item, item.CreatedAt, item.ID, err
}

func scanUser(row pgx.Row) (userItem, time.Time, any, error) {
	var item userItem
	err := row.Scan(&item.ID, &item.TenantID, &item.Username, &item.Status, &item.KYCLevel,
		&item.VIPLevel, &item.Country, &item.Currency, &item.RegisteredAt, &item.CreatedAt)
	return item, item.CreatedAt, item.ID, err
}

func writeList[T any](w http.ResponseWriter, items []T, nextCursor string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(listResponse[T]{Items: items, NextCursor: nextCursor})
}
