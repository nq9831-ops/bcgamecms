package gateway

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"bcgame/internal/auth"
	"bcgame/internal/game"
)

// Sentinel errors shared by the read stores; handlers map them onto 404/400.
var (
	errSessionNotFound = errors.New("gateway: session not found")
	errNotFound        = errors.New("gateway: not found")
	errInvalidCursor   = errors.New("gateway: invalid cursor")
)

// Pinger is any dependency the readiness probe checks.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Session is the authenticated view of an auth-domain session row.
type Session struct {
	UserID     string
	TenantID   string
	UserStatus int16
}

// SessionStore validates access tokens through the auth domain and loads the
// owning user's current status for gateway authorization.
type SessionStore struct {
	pool    *pgxpool.Pool
	service *auth.Service
}

// NewSessionStore returns a SessionStore backed by the auth schema pool.
func NewSessionStore(pool *pgxpool.Pool) *SessionStore {
	return &SessionStore{pool: pool, service: auth.NewService(auth.NewStore(pool))}
}

// Validate accepts only live, unrevoked access tokens. Refresh tokens and
// legacy session refresh hashes are deliberately rejected.
func (s *SessionStore) Validate(ctx context.Context, token string) (Session, error) {
	userID, err := s.service.ValidateAccessToken(ctx, token)
	if err != nil {
		if errors.Is(err, auth.ErrSessionInvalid) || errors.Is(err, auth.ErrSessionRevoked) || errors.Is(err, auth.ErrSessionExpired) {
			return Session{}, errSessionNotFound
		}
		return Session{}, fmt.Errorf("gateway: validate access token: %w", err)
	}
	var sess Session
	sess.UserID = userID
	if err := s.pool.QueryRow(ctx, `SELECT tenant_id, status FROM users WHERE id = $1`, userID).
		Scan(&sess.TenantID, &sess.UserStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Session{}, errSessionNotFound
		}
		return Session{}, fmt.Errorf("gateway: session user lookup: %w", err)
	}
	return sess, nil
}

// User is the profile view returned by /v1/me.
type User struct {
	ID       string
	TenantID string
	Username string
	Status   int16
	KYCLevel int16
	VIPLevel int16
	Locale   string
	Currency string
	// Country is the ISO 3166-1 alpha-2 code of the profile, or empty when the
	// player never supplied one. It selects the responsible-gambling help
	// resources by region.
	Country      string
	RegisteredAt time.Time
}

// UserStore reads the auth domain's users table.
type UserStore struct {
	pool *pgxpool.Pool
}

// NewUserStore returns a UserStore backed by the auth schema pool.
func NewUserStore(pool *pgxpool.Pool) *UserStore {
	return &UserStore{pool: pool}
}

// Get loads one user by id.
func (s *UserStore) Get(ctx context.Context, userID string) (User, error) {
	var u User
	var username, country *string
	err := s.pool.QueryRow(ctx, `
		SELECT id, tenant_id, username, status, kyc_level, vip_level, locale, currency, country, registered_at
		FROM users WHERE id = $1`, userID).
		Scan(&u.ID, &u.TenantID, &username, &u.Status, &u.KYCLevel, &u.VIPLevel, &u.Locale, &u.Currency, &country, &u.RegisteredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, errNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("gateway: get user: %w", err)
	}
	if username != nil {
		u.Username = *username
	}
	if country != nil {
		u.Country = strings.TrimSpace(*country)
	}
	return u, nil
}

// Wallet is one currency wallet with all four balance buckets.
type Wallet struct {
	Currency    string
	Scale       int16
	Available   int64
	Frozen      int64
	Pending     int64
	BonusLocked int64
}

// WalletStore reads the ledger domain's account balances.
type WalletStore struct {
	pool *pgxpool.Pool
}

// NewWalletStore returns a WalletStore backed by the ledger schema pool.
func NewWalletStore(pool *pgxpool.Pool) *WalletStore {
	return &WalletStore{pool: pool}
}

// Get returns a wallet only when it belongs to the tenant and user.
func (s *WalletStore) Get(ctx context.Context, tenantID, userID string, walletID int64) (Wallet, error) {
	var wallet Wallet
	err := s.pool.QueryRow(ctx, `
		SELECT a.currency, c.scale, b.available_minor, b.frozen_minor, b.pending_minor, b.bonus_locked_minor
		FROM ledger_accounts a
		JOIN account_balances b ON b.account_id = a.id
		JOIN currencies c ON c.code = a.currency
		WHERE a.id = $1 AND a.tenant_id = $2 AND a.user_id = $3 AND a.owner_type = 1`,
		walletID, tenantID, userID).Scan(&wallet.Currency, &wallet.Scale, &wallet.Available,
		&wallet.Frozen, &wallet.Pending, &wallet.BonusLocked)
	if errors.Is(err, pgx.ErrNoRows) {
		return Wallet{}, errNotFound
	}
	if err != nil {
		return Wallet{}, fmt.Errorf("gateway: get wallet: %w", err)
	}
	return wallet, nil
}

// BalanceAfter reconstructs the available balance at a posting when the ledger
// row has no materialized balance_after snapshot.
func (s *WalletStore) BalanceAfter(ctx context.Context, tenantID, userID, currency string, at time.Time, postingID int64) (int64, error) {
	var balance int64
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(CASE p.direction WHEN 'C' THEN p.amount_minor ELSE -p.amount_minor END),0)
		FROM ledger_postings p
		JOIN ledger_accounts a ON a.id = p.account_id
		WHERE a.tenant_id = $1 AND a.user_id = $2 AND a.currency = $3 AND a.owner_type = 1
		  AND p.bucket = 1 AND (p.created_at, p.id) <= ($4, $5)`,
		tenantID, userID, currency, at, postingID).Scan(&balance)
	if err != nil {
		return 0, fmt.Errorf("gateway: transaction balance: %w", err)
	}
	return balance, nil
}

// GetByCurrency returns the authenticated user's wallet in currency.
func (s *WalletStore) GetByCurrency(ctx context.Context, tenantID, userID, currency string) (Wallet, error) {
	var wallet Wallet
	err := s.pool.QueryRow(ctx, `
		SELECT a.currency, c.scale, b.available_minor, b.frozen_minor, b.pending_minor, b.bonus_locked_minor
		FROM ledger_accounts a
		JOIN account_balances b ON b.account_id = a.id
		JOIN currencies c ON c.code = a.currency
		WHERE a.tenant_id = $1 AND a.user_id = $2 AND a.currency = $3 AND a.owner_type = 1`,
		tenantID, userID, currency).Scan(&wallet.Currency, &wallet.Scale, &wallet.Available,
		&wallet.Frozen, &wallet.Pending, &wallet.BonusLocked)
	if errors.Is(err, pgx.ErrNoRows) {
		return Wallet{}, errNotFound
	}
	if err != nil {
		return Wallet{}, fmt.Errorf("gateway: get wallet by currency: %w", err)
	}
	return wallet, nil
}

// List returns the user's wallets ordered by account id (creation order).
func (s *WalletStore) List(ctx context.Context, tenantID, userID string) ([]Wallet, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.currency, c.scale, b.available_minor, b.frozen_minor, b.pending_minor, b.bonus_locked_minor
		FROM ledger_accounts a
		JOIN account_balances b ON b.account_id = a.id
		JOIN currencies c ON c.code = a.currency
		WHERE a.tenant_id = $1 AND a.user_id = $2 AND a.owner_type = 1
		ORDER BY a.id`, tenantID, userID)
	if err != nil {
		return nil, fmt.Errorf("gateway: list wallets: %w", err)
	}
	defer rows.Close()

	wallets := make([]Wallet, 0, 2)
	for rows.Next() {
		var w Wallet
		if err := rows.Scan(&w.Currency, &w.Scale, &w.Available, &w.Frozen, &w.Pending, &w.BonusLocked); err != nil {
			return nil, fmt.Errorf("gateway: scan wallet: %w", err)
		}
		wallets = append(wallets, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("gateway: iterate wallets: %w", err)
	}
	return wallets, nil
}

// Round is one game round from the game domain.
type Round struct {
	ID         string
	TableID    string
	RoundNo    int64
	Status     int16
	OpenedAt   time.Time
	LockAt     time.Time
	DrawAt     *time.Time
	SettledAt  *time.Time
	ResultCode *string
}

// RoundStore reads the game domain's rounds table.
type RoundStore struct {
	pool *pgxpool.Pool
}

// NewRoundStore returns a RoundStore backed by the game schema pool.
func NewRoundStore(pool *pgxpool.Pool) *RoundStore {
	return &RoundStore{pool: pool}
}

const roundColumns = `id, table_id, round_no, status, opened_at, lock_at, draw_at, settled_at, result_code`

func scanRound(row pgx.Row) (Round, error) {
	var r Round
	err := row.Scan(&r.ID, &r.TableID, &r.RoundNo, &r.Status, &r.OpenedAt, &r.LockAt, &r.DrawAt, &r.SettledAt, &r.ResultCode)
	return r, err
}

// Current returns the latest round of a table.
func (s *RoundStore) Current(ctx context.Context, tenantID, tableID string) (Round, error) {
	round, err := scanRound(s.pool.QueryRow(ctx, `
		SELECT `+roundColumns+` FROM rounds
		WHERE tenant_id = $1 AND table_id = $2
		ORDER BY round_no DESC LIMIT 1`, tenantID, tableID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Round{}, errNotFound
	}
	if err != nil {
		return Round{}, fmt.Errorf("gateway: current round: %w", err)
	}
	return round, nil
}

// List returns rounds newest-first. The cursor is the last round_no of the
// previous page; next is non-empty when more rows exist.
func (s *RoundStore) List(ctx context.Context, tenantID, tableID, cursor string, limit int) (rounds []Round, next string, hasMore bool, err error) {
	args := []any{tenantID, tableID}
	query := `SELECT ` + roundColumns + ` FROM rounds WHERE tenant_id = $1 AND table_id = $2`
	if cursor != "" {
		after, perr := strconv.ParseInt(cursor, 10, 64)
		if perr != nil || after <= 0 {
			return nil, "", false, errInvalidCursor
		}
		args = append(args, after)
		query += ` AND round_no < $3`
	}
	args = append(args, limit+1)
	query += fmt.Sprintf(` ORDER BY round_no DESC LIMIT $%d`, len(args))

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, "", false, fmt.Errorf("gateway: list rounds: %w", err)
	}
	defer rows.Close()

	rounds = make([]Round, 0, limit)
	for rows.Next() {
		var r Round
		if err := rows.Scan(&r.ID, &r.TableID, &r.RoundNo, &r.Status, &r.OpenedAt, &r.LockAt, &r.DrawAt, &r.SettledAt, &r.ResultCode); err != nil {
			return nil, "", false, fmt.Errorf("gateway: scan round: %w", err)
		}
		rounds = append(rounds, r)
	}
	if err := rows.Err(); err != nil {
		return nil, "", false, fmt.Errorf("gateway: iterate rounds: %w", err)
	}
	if len(rounds) > limit {
		hasMore = true
		rounds = rounds[:limit]
		next = strconv.FormatInt(rounds[len(rounds)-1].RoundNo, 10)
	}
	return rounds, next, hasMore, nil
}

// Settlement is the recorded settlement intent of a bet.
type Settlement struct {
	Win         bool
	PayoutMinor int64
}

// Bet is one bet row joined with its settlement when present.
type Bet struct {
	ID           string
	Status       int16
	StakeMinor   int64
	PayoutMinor  *int64
	NetWinMinor  *int64
	Currency     string
	RoundID      string
	GameID       string
	TableID      string
	TableName    string
	Market       string
	Odds         string
	OddsSnapshot string
	PlacedAt     time.Time
	SettledAt    *time.Time
	Settlement   *Settlement
}

// BetStore reads the game domain's bets and settlements.
type BetStore struct {
	pool *pgxpool.Pool
}

// NewBetStore returns a BetStore backed by the game schema pool.
func NewBetStore(pool *pgxpool.Pool) *BetStore {
	return &BetStore{pool: pool}
}

// Get loads a bet owned by the user. Bets of other users are indistinguishable
// from missing ones (404, no existence leak).
func (s *BetStore) Get(ctx context.Context, tenantID, userID, betID string) (Bet, error) {
	var b Bet
	var settlementWin *bool
	var settlementPayout *int64
	var selection, itemOdds *string
	err := s.pool.QueryRow(ctx, `
		SELECT b.id, b.status, b.total_stake_minor, b.total_payout_minor, b.net_win_minor, b.currency,
		       b.round_id, b.game_id, b.table_id, COALESCE(to_jsonb(gt)->>'name', gt.id, b.table_id), b.odds_snapshot, b.placed_at, b.settled_at,
		       i.selection, i.odds_snapshot, st.win, st.payout_minor
		FROM bets b
		LEFT JOIN game_tables gt ON gt.id = b.table_id AND gt.tenant_id = b.tenant_id
		LEFT JOIN LATERAL (
			SELECT selection,odds_snapshot FROM bet_items WHERE bet_id=b.id
			ORDER BY item_no,placed_at LIMIT 1
		) i ON TRUE
		LEFT JOIN bet_settlements st ON st.bet_id = b.id
		WHERE b.id = $1 AND b.tenant_id = $2 AND b.user_id = $3`,
		betID, tenantID, userID).
		Scan(&b.ID, &b.Status, &b.StakeMinor, &b.PayoutMinor, &b.NetWinMinor, &b.Currency,
			&b.RoundID, &b.GameID, &b.TableID, &b.TableName, &b.OddsSnapshot, &b.PlacedAt, &b.SettledAt,
			&selection, &itemOdds, &settlementWin, &settlementPayout)
	if errors.Is(err, pgx.ErrNoRows) {
		return Bet{}, errNotFound
	}
	if err != nil {
		return Bet{}, fmt.Errorf("gateway: get bet: %w", err)
	}
	if selection != nil {
		b.Market = *selection
	}
	if itemOdds != nil {
		b.Odds = *itemOdds
	}
	if settlementWin != nil && settlementPayout != nil {
		b.Settlement = &Settlement{Win: *settlementWin, PayoutMinor: *settlementPayout}
	}
	return b, nil
}

// Enrich adds each bet's first selection and odds without issuing one query per
// list row. Missing items remain empty so the handler can apply wire fallbacks.
func (s *BetStore) Enrich(ctx context.Context, tenantID string, bets []Bet) error {
	if len(bets) == 0 {
		return nil
	}
	ids := make([]string, 0, len(bets))
	for _, bet := range bets {
		ids = append(ids, bet.ID)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT b.id,i.selection,i.odds_snapshot,COALESCE(to_jsonb(gt)->>'name', gt.id, b.table_id)
		FROM bets b
		LEFT JOIN game_tables gt ON gt.id = b.table_id AND gt.tenant_id = b.tenant_id
		LEFT JOIN LATERAL (
			SELECT selection,odds_snapshot FROM bet_items WHERE bet_id=b.id
			ORDER BY item_no,placed_at LIMIT 1
		) i ON TRUE
		WHERE b.tenant_id=$1 AND b.id=ANY($2::text[])`, tenantID, ids)
	if err != nil {
		return fmt.Errorf("gateway: enrich bets: %w", err)
	}
	defer rows.Close()
	type selection struct {
		market, odds, tableName string
	}
	selections := make(map[string]selection, len(bets))
	for rows.Next() {
		var id string
		var market, odds, tableName *string
		if err := rows.Scan(&id, &market, &odds, &tableName); err != nil {
			return fmt.Errorf("gateway: scan bet selection: %w", err)
		}
		item := selection{}
		if market != nil {
			item.market = *market
		}
		if odds != nil {
			item.odds = *odds
		}
		if tableName != nil {
			item.tableName = *tableName
		}
		selections[id] = item
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("gateway: iterate bet selections: %w", err)
	}
	for i := range bets {
		item := selections[bets[i].ID]
		bets[i].Market = item.market
		bets[i].Odds = item.odds
		bets[i].TableName = item.tableName
	}
	return nil
}

type betListPage struct {
	Bets       []Bet
	NextCursor string
	HasMore    bool
}

// ListBets applies the player-facing status in SQL before cursor pagination.
// SETTLED remains the aggregate status=4 query; WON and LOST additionally use
// the same settlement/payout precedence as wireBetStatus.
func (s *BetStore) ListBets(ctx context.Context, tenantID string, filter game.BetFilter, wireStatus string) (betListPage, error) {
	var page betListPage
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	args := []any{tenantID}
	where := []string{"b.tenant_id = $1"}
	add := func(condition string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf(condition, len(args)))
	}
	if filter.RoundID != "" {
		add("b.round_id = $%d", filter.RoundID)
	}
	if filter.UserID != "" {
		add("b.user_id = $%d", filter.UserID)
	}
	if filter.GameID != "" {
		add("b.game_id = $%d", filter.GameID)
	}
	if filter.TableID != "" {
		add("b.table_id = $%d", filter.TableID)
	}
	if filter.Status != 0 {
		add("b.status = $%d", filter.Status)
	}
	switch wireStatus {
	case "PENDING":
		where = append(where, "b.status IN (1,2)")
	case "VOID":
		where = append(where, "b.status IN (3,5,6)")
	case "WON":
		where = append(where, "b.status = 4 AND COALESCE(st.win, COALESCE(b.total_payout_minor,0) > 0)")
	case "LOST":
		where = append(where, "b.status = 4 AND NOT COALESCE(st.win, COALESCE(b.total_payout_minor,0) > 0)")
	}
	if !filter.From.IsZero() {
		add("b.placed_at >= $%d", filter.From)
	}
	if !filter.To.IsZero() {
		add("b.placed_at <= $%d", filter.To)
	}
	if filter.Cursor != "" {
		cursorTime, cursorID, err := decodeGatewayBetCursor(filter.Cursor)
		if err != nil {
			return page, err
		}
		args = append(args, cursorTime, cursorID)
		where = append(where, fmt.Sprintf("(b.placed_at, b.id) < ($%d::timestamptz, $%d::text)", len(args)-1, len(args)))
	}
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, `
		SELECT b.id, b.status, b.total_stake_minor, b.total_payout_minor, b.net_win_minor, b.currency,
		       b.round_id, b.game_id, b.table_id, b.odds_snapshot, b.placed_at, b.settled_at,
		       st.win, st.payout_minor
		FROM bets b
		LEFT JOIN bet_settlements st ON st.bet_id = b.id
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY b.placed_at DESC, b.id DESC
		LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return page, fmt.Errorf("gateway: list bets: %w", err)
	}
	defer rows.Close()
	page.Bets = make([]Bet, 0, limit)
	for rows.Next() {
		var bet Bet
		var settlementWin *bool
		var settlementPayout *int64
		if err := rows.Scan(
			&bet.ID, &bet.Status, &bet.StakeMinor, &bet.PayoutMinor, &bet.NetWinMinor, &bet.Currency,
			&bet.RoundID, &bet.GameID, &bet.TableID, &bet.OddsSnapshot, &bet.PlacedAt, &bet.SettledAt,
			&settlementWin, &settlementPayout,
		); err != nil {
			return page, fmt.Errorf("gateway: scan bet: %w", err)
		}
		if settlementWin != nil && settlementPayout != nil {
			bet.Settlement = &Settlement{Win: *settlementWin, PayoutMinor: *settlementPayout}
		}
		page.Bets = append(page.Bets, bet)
	}
	if err := rows.Err(); err != nil {
		return page, fmt.Errorf("gateway: iterate bets: %w", err)
	}
	if len(page.Bets) > limit {
		page.HasMore = true
		page.Bets = page.Bets[:limit]
		last := page.Bets[len(page.Bets)-1]
		page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(last.PlacedAt.UTC().Format(time.RFC3339Nano) + "|" + last.ID))
	}
	return page, nil
}

func decodeGatewayBetCursor(cursor string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", game.ErrInvalidBetCursor
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 || parts[1] == "" {
		return time.Time{}, "", game.ErrInvalidBetCursor
	}
	placedAt, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", game.ErrInvalidBetCursor
	}
	return placedAt, parts[1], nil
}

// Withdrawal is the player-facing view of a withdrawal order.
type Withdrawal struct {
	ID          string
	PayeeID     string
	Status      int16
	AmountMinor int64
	FeeMinor    int64
	Currency    string
	CreatedAt   time.Time
}

// WithdrawalStore reads the withdraw domain's orders.
type WithdrawalStore struct {
	pool *pgxpool.Pool
}

// NewWithdrawalStore returns a WithdrawalStore backed by the withdraw schema
// pool.
func NewWithdrawalStore(pool *pgxpool.Pool) *WithdrawalStore {
	return &WithdrawalStore{pool: pool}
}

// Get loads a withdrawal owned by the user.
func (s *WithdrawalStore) Get(ctx context.Context, tenantID, userID, orderID string) (Withdrawal, error) {
	var w Withdrawal
	err := s.pool.QueryRow(ctx, `
		SELECT id, payee_id, status, amount_minor, fee_minor, currency, created_at
		FROM withdrawal_orders WHERE id = $1 AND tenant_id = $2 AND user_id = $3`,
		orderID, tenantID, userID).
		Scan(&w.ID, &w.PayeeID, &w.Status, &w.AmountMinor, &w.FeeMinor, &w.Currency, &w.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Withdrawal{}, errNotFound
	}
	if err != nil {
		return Withdrawal{}, fmt.Errorf("gateway: get withdrawal: %w", err)
	}
	return w, nil
}
