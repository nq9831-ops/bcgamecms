package admin_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"bcgame/internal/admin"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	adminTestDSN       = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable"
	depositTestSchema  = "adm_admin_deposit"
	withdrawTestSchema = "adm_admin_withdraw"
	gameTestSchema     = "adm_admin_game"
	authTestSchema     = "adm_admin_auth"
	auditTestSchema    = "adm_admin_report"
	rbacTestSchema     = "adm_admin_rbac"
	adminTestToken     = "secret-token"
	adminTestActor     = "admin-7"
)

type testEnv struct {
	pool  *pgxpool.Pool
	store *admin.Store
}

type depositItem struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"tenant_id"`
	UserID        string    `json:"user_id"`
	AmountMinor   int64     `json:"amount_minor"`
	CreditedMinor *int64    `json:"credited_minor"`
	Currency      string    `json:"currency"`
	Status        int16     `json:"status"`
	CreatedAt     time.Time `json:"created_at"`
}

type withdrawalItem struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	UserID      string    `json:"user_id"`
	AmountMinor int64     `json:"amount_minor"`
	FeeMinor    int64     `json:"fee_minor"`
	Currency    string    `json:"currency"`
	Status      int16     `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
}

type betItem struct {
	ID               string    `json:"id"`
	TenantID         string    `json:"tenant_id"`
	UserID           string    `json:"user_id"`
	GameID           string    `json:"game_id"`
	TotalStakeMinor  int64     `json:"total_stake_minor"`
	TotalPayoutMinor *int64    `json:"total_payout_minor"`
	Status           int16     `json:"status"`
	PlacedAt         time.Time `json:"placed_at"`
}

type diffItem struct {
	ID        int64     `json:"id"`
	TenantID  string    `json:"tenant_id"`
	OrderID   *string   `json:"order_id"`
	UserID    *string   `json:"user_id"`
	Type      int16     `json:"type"`
	Status    int16     `json:"status"`
	DiffMinor int64     `json:"diff_minor"`
	Currency  *string   `json:"currency"`
	CreatedAt time.Time `json:"created_at"`
}

type userItem struct {
	ID           string    `json:"id"`
	TenantID     string    `json:"tenant_id"`
	Username     *string   `json:"username"`
	Status       int16     `json:"status"`
	KYCLevel     int16     `json:"kyc_level"`
	VIPLevel     int16     `json:"vip_level"`
	Country      *string   `json:"country"`
	Currency     string    `json:"currency"`
	RegisteredAt time.Time `json:"registered_at"`
	CreatedAt    time.Time `json:"created_at"`
}

type page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor"`
}

func setupAdmin(t *testing.T) testEnv {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, adminTestDSN)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping postgres: %v", err)
	}
	t.Cleanup(pool.Close)

	schemas := []string{depositTestSchema, withdrawTestSchema, gameTestSchema, authTestSchema, auditTestSchema}
	for _, schema := range schemas {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
			t.Fatalf("reset schema %s: %v", schema, err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range schemas {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema)); err != nil {
				t.Errorf("drop schema %s: %v", schema, err)
			}
		}
	})

	applyMigration(t, depositTestSchema, "../../db/deposit/migrations/001_init.sql")
	applyMigration(t, depositTestSchema, "../../db/deposit/migrations/002_diffs.sql")
	applyMigration(t, withdrawTestSchema, "../../db/withdraw/migrations/001_init.sql")
	applyMigration(t, withdrawTestSchema, "../../db/withdraw/migrations/002_payout.sql")
	applyMigration(t, withdrawTestSchema, "../../db/withdraw/migrations/003_payee_display.sql")
	applyMigration(t, withdrawTestSchema, "../../db/withdraw/migrations/004_payee_verifications.sql")
	applyMigration(t, gameTestSchema, "../../db/game/migrations/001_init.sql")
	applyMigration(t, gameTestSchema, "../../db/game/migrations/002_settlements.sql")
	applyMigration(t, gameTestSchema, "../../db/game/migrations/003_tables.sql")
	applyMigration(t, gameTestSchema, "../../db/game/migrations/004_active_round_unique.sql")
	applyMigration(t, gameTestSchema, "../../db/game/migrations/007_game_catalog.sql")
	applyMigration(t, gameTestSchema, "../../db/game/migrations/012_normalize_sicbo_game_id.sql")
	applyMigration(t, authTestSchema, "../../db/auth/migrations/001_init.sql")
	applyMigration(t, authTestSchema, "../../db/auth/migrations/002_kyc.sql")
	applyMigration(t, authTestSchema, "../../db/auth/migrations/003_security.sql")
	applyMigration(t, authTestSchema, "../../db/auth/migrations/004_kyc_files.sql")
	applyMigration(t, authTestSchema, "../../db/auth/migrations/005_kyc_liveness.sql")
	applyMigration(t, authTestSchema, "../../db/auth/migrations/006_kyc_index_hmac.sql")
	applyMigration(t, auditTestSchema, "../../db/report/migrations/001_admin_audit_logs.sql")

	execInSchema(t, depositTestSchema, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('channel-1', 't1', 'channel-1', 'bank', 'CNY', 1, 100000000);
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, credited_minor, currency, status, idempotency_key, expires_at, created_at)
		VALUES
			('d01', 't1', 'u1', 'channel-1', 1000, NULL, 'CNY', 1, 'd01', '2026-01-02T00:00:00Z', '2026-01-01T00:00:01Z'),
			('d02', 't1', 'u1', 'channel-1', 2000, 2000, 'CNY', 4, 'd02', '2026-01-02T00:00:00Z', '2026-01-01T00:00:03Z'),
			('d03', 't1', 'u2', 'channel-1', 3000, 3000, 'CNY', 4, 'd03', '2026-01-02T00:00:00Z', '2026-01-01T00:00:03Z'),
			('d04', 't2', 'u3', 'channel-1', 4000, 4000, 'CNY', 4, 'd04', '2026-01-02T00:00:00Z', '2026-01-01T00:00:04Z');
	`)
	execInSchema(t, withdrawTestSchema, `
		INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash, verified)
		VALUES ('payee-1', 't1', 'u1', '\x00', '\x01', true);
		INSERT INTO withdrawal_orders
			(id, tenant_id, user_id, payee_id, amount_minor, fee_minor, currency, status, idempotency_key, created_at)
		VALUES
			('w01', 't1', 'u1', 'payee-1', 1000, 10, 'CNY', 1, 'w01', '2026-01-01T00:00:01Z'),
			('w02', 't1', 'u1', 'payee-1', 2000, 20, 'CNY', 5, 'w02', '2026-01-01T00:00:03Z'),
			('w03', 't1', 'u2', 'payee-1', 3000, 30, 'CNY', 5, 'w03', '2026-01-01T00:00:03Z'),
			('w04', 't2', 'u3', 'payee-1', 4000, 40, 'CNY', 5, 'w04', '2026-01-01T00:00:04Z');
	`)
	execInSchema(t, gameTestSchema, `
		INSERT INTO bets
			(id, tenant_id, user_id, round_id, game_id, table_id, currency, total_stake_minor, total_payout_minor, odds_snapshot, status, placed_at)
		VALUES
			('b01', 't1', 'u1', 'r1', 'game-1', 'table-1', 'CNY', 1000, NULL, '{}', 1, '2026-01-01T00:00:01Z'),
			('b02', 't1', 'u1', 'r2', 'game-1', 'table-1', 'CNY', 2000, 3500, '{}', 4, '2026-01-01T00:00:03Z'),
			('b03', 't1', 'u2', 'r3', 'game-2', 'table-2', 'CNY', 3000, 0, '{}', 4, '2026-01-01T00:00:03Z'),
			('b04', 't2', 'u3', 'r4', 'game-3', 'table-3', 'CNY', 4000, 8000, '{}', 4, '2026-01-01T00:00:04Z');
	`)
	execInSchema(t, depositTestSchema, `
		INSERT INTO deposit_diffs (id, tenant_id, order_id, user_id, type, diff_minor, currency, status, created_at)
		VALUES
			(1, 't1', 'd01', 'u1', 1, -100, 'CNY', 1, '2026-01-01T00:00:01Z'),
			(2, 't1', 'd02', 'u1', 1, 100, 'CNY', 3, '2026-01-01T00:00:03Z'),
			(3, 't1', 'd03', 'u2', 2, 300, 'CNY', 3, '2026-01-01T00:00:03Z'),
			(4, 't2', 'd04', 'u3', 1, 400, 'CNY', 3, '2026-01-01T00:00:04Z');
	`)

	execInSchema(t, authTestSchema, `
		INSERT INTO users (id, tenant_id, username, status, kyc_level, vip_level, country, currency, registered_at, created_at)
		VALUES
			('u1', 't1', 'alice', 1, 2, 3, 'CN', 'CNY', '2026-01-01T00:00:01Z', '2026-01-01T00:00:01Z'),
			('u2', 't1', 'bob', 3, 1, 0, 'US', 'USD', '2026-01-01T00:00:03Z', '2026-01-01T00:00:03Z'),
			('u3', 't2', 'carol', 1, 0, 0, NULL, 'CNY', '2026-01-01T00:00:04Z', '2026-01-01T00:00:04Z');
	`)

	store, err := admin.NewStore(pool, admin.Config{
		DepositSchema:  depositTestSchema,
		WithdrawSchema: withdrawTestSchema,
		GameSchema:     gameTestSchema,
		AuthSchema:     authTestSchema,
		AuditSchema:    auditTestSchema,
	})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return testEnv{pool: pool, store: store}
}

func applyMigration(t *testing.T, schema, path string) {
	t.Helper()
	migration, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	cfg, err := pgxpool.ParseConfig(adminTestDSN)
	if err != nil {
		t.Fatalf("parse postgres config: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("connect postgres for %s: %v", schema, err)
	}
	defer pool.Close()
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatalf("ping postgres for %s: %v", schema, err)
	}
	if _, err := pool.Exec(context.Background(), string(migration)); err != nil {
		t.Fatalf("apply migration %s: %v", path, err)
	}
}

func execInSchema(t *testing.T, schema, sql string) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(adminTestDSN)
	if err != nil {
		t.Fatalf("parse postgres config: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("connect postgres for %s: %v", schema, err)
	}
	defer pool.Close()
	if _, err := pool.Exec(context.Background(), sql); err != nil {
		t.Fatalf("seed %s: %v", schema, err)
	}
}

func authenticatedHandler(store *admin.Store) http.Handler {
	return store.NewHandler(adminTestToken, adminTestActor)
}

func auditedHandler(store *admin.Store, next http.Handler) http.Handler {
	return store.NewHandler(adminTestToken, adminTestActor, func(mux *http.ServeMux) {
		mux.Handle("/", next)
	})
}

func serveRequest(t *testing.T, handler http.Handler, target, authorization string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.RemoteAddr = "203.0.113.9:12345"
	req.Header.Set("User-Agent", "admin-test/1.0")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodePage[T any](t *testing.T, rec *httptest.ResponseRecorder) page[T] {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got page[T]
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v; body=%s", err, rec.Body.String())
	}
	if got.Items == nil {
		t.Fatal("items must be a JSON array, not null")
	}
	return got
}

func TestUsersPaginationFilteringAndPrivacy(t *testing.T) {
	env := setupAdmin(t)
	handler := authenticatedHandler(env.store)
	first := decodePage[userItem](t, serveRequest(t, handler,
		"/v1/admin/users?tenant_id=t1&limit=1", "Bearer "+adminTestToken))
	if len(first.Items) != 1 || first.Items[0].ID != "u2" || first.NextCursor == "" {
		t.Fatalf("first page = %+v", first)
	}
	second := decodePage[userItem](t, serveRequest(t, handler,
		"/v1/admin/users?tenant_id=t1&limit=1&cursor="+url.QueryEscape(first.NextCursor), "Bearer "+adminTestToken))
	if len(second.Items) != 1 || second.Items[0].ID != "u1" || second.NextCursor != "" {
		t.Fatalf("second page = %+v", second)
	}
	filtered := decodePage[userItem](t, serveRequest(t, handler,
		"/v1/admin/users?tenant_id=t1&status=1", "Bearer "+adminTestToken))
	if len(filtered.Items) != 1 || filtered.Items[0].ID != "u1" {
		t.Fatalf("filtered page = %+v", filtered)
	}
	raw := serveRequest(t, handler, "/v1/admin/users?tenant_id=t1", "Bearer "+adminTestToken)
	for _, field := range []string{"phone", "email", "password", "totp", "recovery"} {
		if strings.Contains(raw.Body.String(), field) {
			t.Fatalf("user response exposes sensitive field %q", field)
		}
	}
	if rec := serveRequest(t, handler, "/v1/admin/users?tenant_id=t1&status=6", "Bearer "+adminTestToken); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid status = %d, want 400", rec.Code)
	}
}

func TestDepositsPaginationAndFiltering(t *testing.T) {
	env := setupAdmin(t)
	handler := authenticatedHandler(env.store)

	first := decodePage[depositItem](t, serveRequest(t, handler,
		"/v1/admin/deposits?tenant_id=t1&limit=2", "Bearer "+adminTestToken))
	if got, want := depositIDs(first.Items), []string{"d03", "d02"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("first page ids = %v, want %v", got, want)
	}
	if first.NextCursor == "" {
		t.Fatal("first page next_cursor is empty")
	}
	if first.Items[0].AmountMinor != 3000 || first.Items[0].CreditedMinor == nil || *first.Items[0].CreditedMinor != 3000 {
		t.Fatalf("deposit fields not decoded: %+v", first.Items[0])
	}
	if first.Items[0].CreatedAt.IsZero() || first.Items[0].TenantID != "t1" {
		t.Fatalf("deposit metadata not decoded: %+v", first.Items[0])
	}

	second := decodePage[depositItem](t, serveRequest(t, handler,
		"/v1/admin/deposits?tenant_id=t1&limit=2&cursor="+url.QueryEscape(first.NextCursor), "Bearer "+adminTestToken))
	if got, want := depositIDs(second.Items), []string{"d01"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("second page ids = %v, want %v", got, want)
	}
	if second.NextCursor != "" {
		t.Fatalf("last page next_cursor = %q, want empty", second.NextCursor)
	}

	filtered := decodePage[depositItem](t, serveRequest(t, handler,
		"/v1/admin/deposits?tenant_id=t1&status=4&limit=1", "Bearer "+adminTestToken))
	if got, want := depositIDs(filtered.Items), []string{"d03"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("filtered ids = %v, want %v", got, want)
	}
	otherTenant := decodePage[depositItem](t, serveRequest(t, handler,
		"/v1/admin/deposits?tenant_id=t2", "Bearer "+adminTestToken))
	if got, want := depositIDs(otherTenant.Items), []string{"d04"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tenant ids = %v, want %v", got, want)
	}

	raw, err := base64.RawURLEncoding.DecodeString(first.NextCursor)
	if err != nil {
		t.Fatalf("decode cursor: %v", err)
	}
	var cursor struct {
		CreatedAt time.Time `json:"created_at"`
		ID        string    `json:"id"`
	}
	if err := json.Unmarshal(raw, &cursor); err != nil {
		t.Fatalf("decode cursor json: %v", err)
	}
	if cursor.ID != "d02" || !cursor.CreatedAt.Equal(time.Date(2026, 1, 1, 0, 0, 3, 0, time.UTC)) {
		t.Fatalf("cursor = %+v, want last returned row d02", cursor)
	}
}

func TestWithdrawalsPaginationAndFiltering(t *testing.T) {
	env := setupAdmin(t)
	handler := authenticatedHandler(env.store)
	first := decodePage[withdrawalItem](t, serveRequest(t, handler,
		"/v1/admin/withdrawals?tenant_id=t1&limit=2", "Bearer "+adminTestToken))
	if got, want := withdrawalIDs(first.Items), []string{"w03", "w02"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("first page ids = %v, want %v", got, want)
	}
	if first.Items[0].FeeMinor != 30 || first.Items[0].AmountMinor != 3000 {
		t.Fatalf("withdrawal amounts not decoded: %+v", first.Items[0])
	}
	second := decodePage[withdrawalItem](t, serveRequest(t, handler,
		"/v1/admin/withdrawals?tenant_id=t1&limit=2&cursor="+url.QueryEscape(first.NextCursor), "Bearer "+adminTestToken))
	if got, want := withdrawalIDs(second.Items), []string{"w01"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("second page ids = %v, want %v", got, want)
	}
	if second.NextCursor != "" {
		t.Fatalf("last page next_cursor = %q, want empty", second.NextCursor)
	}
	filtered := decodePage[withdrawalItem](t, serveRequest(t, handler,
		"/v1/admin/withdrawals?tenant_id=t1&status=5", "Bearer "+adminTestToken))
	if got, want := withdrawalIDs(filtered.Items), []string{"w03", "w02"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("filtered ids = %v, want %v", got, want)
	}
	otherTenant := decodePage[withdrawalItem](t, serveRequest(t, handler,
		"/v1/admin/withdrawals?tenant_id=t2", "Bearer "+adminTestToken))
	if got, want := withdrawalIDs(otherTenant.Items), []string{"w04"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tenant ids = %v, want %v", got, want)
	}
}

func TestBetsPaginationAndFiltering(t *testing.T) {
	env := setupAdmin(t)
	handler := authenticatedHandler(env.store)
	first := decodePage[betItem](t, serveRequest(t, handler,
		"/v1/admin/bets?tenant_id=t1&limit=2", "Bearer "+adminTestToken))
	if got, want := betIDs(first.Items), []string{"b03", "b02"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("first page ids = %v, want %v", got, want)
	}
	if first.Items[0].GameID != "game-2" || first.Items[0].TotalStakeMinor != 3000 || first.Items[0].TotalPayoutMinor == nil || *first.Items[0].TotalPayoutMinor != 0 {
		t.Fatalf("bet fields not decoded: %+v", first.Items[0])
	}
	second := decodePage[betItem](t, serveRequest(t, handler,
		"/v1/admin/bets?tenant_id=t1&limit=2&cursor="+url.QueryEscape(first.NextCursor), "Bearer "+adminTestToken))
	if got, want := betIDs(second.Items), []string{"b01"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("second page ids = %v, want %v", got, want)
	}
	if second.NextCursor != "" {
		t.Fatalf("last page next_cursor = %q, want empty", second.NextCursor)
	}
	filtered := decodePage[betItem](t, serveRequest(t, handler,
		"/v1/admin/bets?tenant_id=t1&status=4", "Bearer "+adminTestToken))
	if got, want := betIDs(filtered.Items), []string{"b03", "b02"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("filtered ids = %v, want %v", got, want)
	}
	otherTenant := decodePage[betItem](t, serveRequest(t, handler,
		"/v1/admin/bets?tenant_id=t2", "Bearer "+adminTestToken))
	if got, want := betIDs(otherTenant.Items), []string{"b04"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tenant ids = %v, want %v", got, want)
	}
}

func TestDiffsPaginationAndFiltering(t *testing.T) {
	env := setupAdmin(t)
	handler := authenticatedHandler(env.store)
	first := decodePage[diffItem](t, serveRequest(t, handler,
		"/v1/admin/diffs?tenant_id=t1&limit=2", "Bearer "+adminTestToken))
	if got, want := diffIDs(first.Items), []int64{3, 2}; !reflect.DeepEqual(got, want) {
		t.Fatalf("first page ids = %v, want %v", got, want)
	}
	if first.Items[0].OrderID == nil || *first.Items[0].OrderID != "d03" || first.Items[0].DiffMinor != 300 {
		t.Fatalf("diff fields not decoded: %+v", first.Items[0])
	}
	second := decodePage[diffItem](t, serveRequest(t, handler,
		"/v1/admin/diffs?tenant_id=t1&limit=2&cursor="+url.QueryEscape(first.NextCursor), "Bearer "+adminTestToken))
	if got, want := diffIDs(second.Items), []int64{1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("second page ids = %v, want %v", got, want)
	}
	if second.NextCursor != "" {
		t.Fatalf("last page next_cursor = %q, want empty", second.NextCursor)
	}
	filtered := decodePage[diffItem](t, serveRequest(t, handler,
		"/v1/admin/diffs?tenant_id=t1&status=3", "Bearer "+adminTestToken))
	if got, want := diffIDs(filtered.Items), []int64{3, 2}; !reflect.DeepEqual(got, want) {
		t.Fatalf("filtered ids = %v, want %v", got, want)
	}
	otherTenant := decodePage[diffItem](t, serveRequest(t, handler,
		"/v1/admin/diffs?tenant_id=t2", "Bearer "+adminTestToken))
	if got, want := diffIDs(otherTenant.Items), []int64{4}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tenant ids = %v, want %v", got, want)
	}
}

func TestListValidation(t *testing.T) {
	env := setupAdmin(t)
	handler := authenticatedHandler(env.store)
	badCursor := base64.RawURLEncoding.EncodeToString([]byte("not-json"))
	endpoints := []string{"deposits", "withdrawals", "bets", "diffs"}
	queries := []string{
		"?limit=1",
		"?tenant_id=t1&limit=nope",
		"?tenant_id=t1&limit=0",
		"?tenant_id=t1&limit=201",
		"?tenant_id=t1&cursor=***",
		"?tenant_id=t1&cursor=" + url.QueryEscape(badCursor),
		"?tenant_id=t1&status=999",
		"?tenant_id=t1&status=abc",
	}
	for _, endpoint := range endpoints {
		for _, query := range queries {
			t.Run(endpoint+query, func(t *testing.T) {
				rec := serveRequest(t, handler, "/v1/admin/"+endpoint+query, "Bearer "+adminTestToken)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
				}
			})
		}
	}
}

func TestAuthenticateStrictBearer(t *testing.T) {
	handler := admin.Authenticate(adminTestToken, adminTestActor, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	invalid := []struct {
		name   string
		values []string
	}{
		{name: "missing"},
		{name: "wrong scheme", values: []string{"Basic " + adminTestToken}},
		{name: "lowercase scheme", values: []string{"bearer " + adminTestToken}},
		{name: "no token", values: []string{"Bearer "}},
		{name: "double space", values: []string{"Bearer  " + adminTestToken}},
		{name: "extra part", values: []string{"Bearer " + adminTestToken + " extra"}},
		{name: "wrong token", values: []string{"Bearer wrong-token"}},
		{name: "multiple headers", values: []string{"Bearer " + adminTestToken, "Bearer " + adminTestToken}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/admin/deposits?tenant_id=t1", nil)
			for _, value := range tc.values {
				req.Header.Add("Authorization", value)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
		})
	}

	rec := serveRequest(t, handler, "/v1/admin/deposits?tenant_id=t1", "Bearer "+adminTestToken)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("valid token status = %d, want 204", rec.Code)
	}
}

func TestAuditLogsAuthenticatedAndUnauthenticatedRequests(t *testing.T) {
	env := setupAdmin(t)
	handler := env.store.NewHandler(adminTestToken, adminTestActor)

	unauthorized := serveRequest(t, handler, "/v1/admin/deposits?tenant_id=t1&limit=1", "")
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d, want 401", unauthorized.Code)
	}
	authorized := serveRequest(t, handler, "/v1/admin/bets?tenant_id=t1&status=4&limit=1", "Bearer "+adminTestToken)
	if authorized.Code != http.StatusOK {
		t.Fatalf("authorized status = %d, want 200; body=%s", authorized.Code, authorized.Body.String())
	}

	type auditRow struct {
		Actor      string
		Method     string
		Path       string
		Params     []byte
		StatusCode int
		IP         string
		UserAgent  string
		CreatedAt  time.Time
	}
	rows, err := env.pool.Query(context.Background(), `
		SELECT actor, method, path, params_summary, status_code, ip, user_agent, created_at
		FROM adm_admin_report.admin_audit_logs ORDER BY id`)
	if err != nil {
		t.Fatalf("query audit logs: %v", err)
	}
	defer rows.Close()
	var got []auditRow
	for rows.Next() {
		var row auditRow
		if err := rows.Scan(&row.Actor, &row.Method, &row.Path, &row.Params, &row.StatusCode, &row.IP, &row.UserAgent, &row.CreatedAt); err != nil {
			t.Fatalf("scan audit log: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate audit logs: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("audit row count = %d, want 2", len(got))
	}
	if got[0].Actor != "anonymous" || got[0].Method != http.MethodGet || got[0].Path != "/v1/admin/deposits" || got[0].StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized audit row = %+v", got[0])
	}
	if got[0].IP != "203.0.113.9" || got[0].UserAgent != "admin-test/1.0" || got[0].CreatedAt.IsZero() {
		t.Fatalf("unauthorized audit metadata = %+v", got[0])
	}
	var firstParams map[string][]string
	if err := json.Unmarshal(got[0].Params, &firstParams); err != nil {
		t.Fatalf("decode first params_summary: %v", err)
	}
	if !reflect.DeepEqual(firstParams["tenant_id"], []string{"t1"}) || !reflect.DeepEqual(firstParams["limit"], []string{"1"}) {
		t.Fatalf("first params_summary = %v", firstParams)
	}
	if got[1].Actor != adminTestActor || got[1].Path != "/v1/admin/bets" || got[1].StatusCode != http.StatusOK {
		t.Fatalf("authorized audit row = %+v", got[1])
	}
}

func TestNewHandlerRequiresAuthenticationForAllRoutes(t *testing.T) {
	env := setupAdmin(t)
	var extraCalls int
	handler := env.store.NewHandler(adminTestToken, adminTestActor, func(mux *http.ServeMux) {
		mux.HandleFunc("GET /v1/admin/extra", func(w http.ResponseWriter, r *http.Request) {
			extraCalls++
			w.WriteHeader(http.StatusNoContent)
		})
	})

	for _, path := range []string{
		"/v1/admin/deposits?tenant_id=t1",
		"/v1/admin/rbac/users?tenant_id=t1",
		"/v1/admin/rbac/roles?tenant_id=t1",
		"/v1/admin/rbac/permissions",
		"/v1/admin/extra",
	} {
		rec := serveRequest(t, handler, path, "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s status = %d, want 401", path, rec.Code)
		}
	}
	if extraCalls != 0 {
		t.Fatalf("unauthenticated extra handler called %d times", extraCalls)
	}
	if rec := serveRequest(t, handler, "/v1/admin/extra", "Bearer "+adminTestToken); rec.Code != http.StatusNoContent {
		t.Fatalf("authenticated extra status = %d, want 204", rec.Code)
	}
	if extraCalls != 1 {
		t.Fatalf("authenticated extra handler calls = %d, want 1", extraCalls)
	}
}

func TestAuditAllowsLargeValidResponse(t *testing.T) {
	env := setupAdmin(t)
	payload := bytes.Repeat([]byte("x"), 2<<20)
	handler := env.store.NewHandler(adminTestToken, adminTestActor, func(mux *http.ServeMux) {
		mux.HandleFunc("GET /v1/admin/extra", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(payload)
		})
	})
	rec := serveRequest(t, handler, "/v1/admin/extra", "Bearer "+adminTestToken)
	if rec.Code != http.StatusOK || rec.Body.Len() != len(payload) {
		t.Fatalf("status=%d bytes=%d, want 200 and %d", rec.Code, rec.Body.Len(), len(payload))
	}
}

func TestAuditIncludesSafeMutationParameters(t *testing.T) {
	env := setupAdmin(t)
	handler := env.store.NewHandler(adminTestToken, adminTestActor, func(mux *http.ServeMux) {
		mux.HandleFunc("POST /v1/admin/extra", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusCreated)
		})
	})
	body := `{"tenant_id":"t1","user_id":"u1","type":"deposit","status":2,"sender_id":"alice@example.com","body":"do-not-log","subject":"do-not-log","description":"do-not-log-description"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/extra?limit=1", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+adminTestToken)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}
	var summary map[string][]string
	if err := env.pool.QueryRow(context.Background(), `SELECT params_summary FROM adm_admin_report.admin_audit_logs`).Scan(&summary); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	for _, key := range []string{"body.tenant_id", "body.user_id", "body.type", "body.status"} {
		if len(summary[key]) != 1 {
			t.Fatalf("audit summary missing %s: %v", key, summary)
		}
	}
	if _, ok := summary["body.sender_id"]; ok {
		t.Fatalf("audit summary leaked invalid body sender_id: %v", summary)
	}
	if strings.Contains(fmt.Sprint(summary), "do-not-log") || strings.Contains(fmt.Sprint(summary), "alice@example.com") {
		t.Fatalf("audit summary leaked sensitive body: %v", summary)
	}
}

func TestAuditQuerySummaryWhitelistsAndRedacts(t *testing.T) {
	env := setupAdmin(t)
	handler := env.store.NewHandler(adminTestToken, adminTestActor, func(mux *http.ServeMux) {
		mux.HandleFunc("GET /v1/admin/extra", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
	})
	query := url.Values{
		"tenant_id":      {"t1", "alice@example.com"},
		"status":         {"2", "alice@example.com"},
		"limit":          {"1"},
		"date":           {"2026-01-15", "private-date"},
		"currency":       {"CNY"},
		"message_limit":  {"2"},
		"cursor":         {"private-cursor"},
		"message_cursor": {"private-message-cursor"},
		"email":          {"alice@example.com"},
		"token":          {"top-secret"},
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/admin/extra?"+query.Encode(), nil)
	req.Header.Set("Authorization", "Bearer "+adminTestToken)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var summary map[string][]string
	if err := env.pool.QueryRow(context.Background(), `SELECT params_summary FROM adm_admin_report.admin_audit_logs`).Scan(&summary); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	for _, key := range []string{"tenant_id", "status", "limit", "date", "currency", "message_limit"} {
		if len(summary[key]) != 1 {
			t.Fatalf("audit summary missing safe query parameter %s: %v", key, summary)
		}
	}
	for _, key := range []string{"cursor", "message_cursor"} {
		if !reflect.DeepEqual(summary[key], []string{"[redacted]"}) {
			t.Fatalf("audit summary %s = %v, want redacted", key, summary[key])
		}
	}
	for _, key := range []string{"email", "token"} {
		if _, ok := summary[key]; ok {
			t.Fatalf("audit summary leaked disallowed query parameter %s: %v", key, summary)
		}
	}
	for _, marker := range []string{"alice@example.com", "top-secret", "private-cursor", "private-message-cursor"} {
		if strings.Contains(fmt.Sprint(summary), marker) {
			t.Fatalf("audit summary leaked %q: %v", marker, summary)
		}
	}
}

func TestAuditRejectsOversizedResponse(t *testing.T) {
	env := setupAdmin(t)
	businessMarker := "business-response-must-not-leak"
	payload := append([]byte(businessMarker), bytes.Repeat([]byte("x"), (5<<20+64<<10)+1)...)
	var writeErr error
	handler := env.store.NewHandler(adminTestToken, adminTestActor, func(mux *http.ServeMux) {
		mux.HandleFunc("GET /v1/admin/extra", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Business", "must-not-leak")
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusCreated)
			_, writeErr = w.Write(payload)
		})
	})

	rec := serveRequest(t, handler, "/v1/admin/extra", "Bearer "+adminTestToken)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; response bytes=%d", rec.Code, rec.Body.Len())
	}
	if strings.Contains(rec.Body.String(), businessMarker) {
		t.Fatal("oversized business response body leaked to client")
	}
	if rec.Header().Get("X-Business") != "" || rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("business response headers leaked to client: %v", rec.Header())
	}
	if !strings.Contains(rec.Body.String(), "response too large") {
		t.Fatalf("body = %q, want response too large", rec.Body.String())
	}
	if writeErr == nil {
		t.Fatal("oversized response write succeeded, want error")
	}

	var statusCode int
	if err := env.pool.QueryRow(context.Background(), `
		SELECT status_code FROM adm_admin_report.admin_audit_logs WHERE path = '/v1/admin/extra'`).Scan(&statusCode); err != nil {
		t.Fatalf("query audit log: %v", err)
	}
	if statusCode != http.StatusInternalServerError {
		t.Fatalf("audited status_code = %d, want 500", statusCode)
	}
}

func TestAuditWriteFailureReturnsInternalServerError(t *testing.T) {
	env := setupAdmin(t)
	if _, err := env.pool.Exec(context.Background(), `DROP TABLE adm_admin_report.admin_audit_logs`); err != nil {
		t.Fatalf("drop audit table: %v", err)
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	handler := env.store.NewHandler(adminTestToken, adminTestActor, func(mux *http.ServeMux) {
		mux.HandleFunc("GET /v1/admin/extra", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Business", "must-not-leak")
			w.WriteHeader(http.StatusNoContent)
			_, _ = w.Write([]byte("business-response"))
		})
	})

	for _, tc := range []struct {
		name          string
		path          string
		authorization string
	}{
		{name: "authenticated", path: "/v1/admin/extra", authorization: "Bearer " + adminTestToken},
		{name: "unauthenticated", path: "/v1/admin/deposits?tenant_id=t1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveRequest(t, handler, tc.path, tc.authorization)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "business-response") || rec.Header().Get("X-Business") != "" {
				t.Fatalf("business response leaked after audit failure: headers=%v body=%s", rec.Header(), rec.Body.String())
			}
		})
	}
	if !strings.Contains(logs.String(), "write admin audit log") {
		t.Fatalf("audit failure was not logged: %s", logs.String())
	}
}

func TestParamsSummaryIsBoundedAndValidJSON(t *testing.T) {
	env := setupAdmin(t)
	handler := env.store.NewHandler(adminTestToken, adminTestActor)
	query := url.Values{"tenant_id": {"t1"}, "nul": {"\x00bad"}}
	for i := 0; i < 12; i++ {
		query["tenant_id"] = append(query["tenant_id"], fmt.Sprintf("tenant-%02d-%s", i, strings.Repeat("v", 100)))
	}
	for i := 0; i < 60; i++ {
		key := fmt.Sprintf("k%02d-%s", i, strings.Repeat("k", 300))
		query[key] = make([]string, 12)
		for j := range query[key] {
			query[key][j] = strings.Repeat("v", 600) + fmt.Sprintf("-%d", j)
		}
	}

	rec := serveRequest(t, handler, "/v1/admin/deposits?"+query.Encode(), "Bearer "+adminTestToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var params []byte
	if err := env.pool.QueryRow(context.Background(), `SELECT params_summary FROM adm_admin_report.admin_audit_logs`).Scan(&params); err != nil {
		t.Fatalf("read params_summary: %v", err)
	}
	var summary map[string]json.RawMessage
	if err := json.Unmarshal(params, &summary); err != nil {
		t.Fatalf("params_summary is not valid JSON: %v; value=%s", err, params)
	}
	var truncated bool
	if err := json.Unmarshal(summary["truncated"], &truncated); err != nil || !truncated {
		t.Fatalf("truncated marker = %s, want true; value=%s", summary["truncated"], params)
	}
	if len(summary) != 2 {
		t.Fatalf("summary key count = %d, want tenant_id plus truncated marker", len(summary))
	}
	for key, raw := range summary {
		if key == "truncated" {
			continue
		}
		if len(key) > 256 {
			t.Fatalf("summary key length = %d, want <= 256", len(key))
		}
		var values []string
		if err := json.Unmarshal(raw, &values); err != nil {
			t.Fatalf("decode summary value for %q: %v", key, err)
		}
		if len(values) > 10 {
			t.Fatalf("summary value count for %q = %d, want <= 10", key, len(values))
		}
		for _, value := range values {
			if len(value) > 512 {
				t.Fatalf("summary value length = %d, want <= 512", len(value))
			}
		}
	}
}

func TestCursorRejectsYearZero(t *testing.T) {
	env := setupAdmin(t)
	handler := env.store.NewHandler(adminTestToken, adminTestActor)
	raw, err := json.Marshal(map[string]string{"created_at": "0000-01-01T00:00:00Z", "id": "d01"})
	if err != nil {
		t.Fatalf("encode cursor: %v", err)
	}
	cursor := base64.RawURLEncoding.EncodeToString(raw)
	for _, endpoint := range []string{"deposits", "withdrawals", "bets", "diffs"} {
		rec := serveRequest(t, handler, "/v1/admin/"+endpoint+"?tenant_id=t1&cursor="+url.QueryEscape(cursor), "Bearer "+adminTestToken)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s year-zero cursor status = %d, want 400; body=%s", endpoint, rec.Code, rec.Body.String())
		}
	}
}

func TestNewStoreValidatesSchemaIdentifiers(t *testing.T) {
	env := setupAdmin(t)
	valid := admin.Config{
		DepositSchema:  depositTestSchema,
		WithdrawSchema: withdrawTestSchema,
		GameSchema:     gameTestSchema,
		AuthSchema:     authTestSchema,
		AuditSchema:    auditTestSchema,
	}
	if _, err := admin.NewStore(env.pool, valid); err != nil {
		t.Fatalf("valid config: %v", err)
	}

	mutations := []struct {
		name   string
		mutate func(*admin.Config)
	}{
		{name: "empty", mutate: func(c *admin.Config) { c.DepositSchema = "" }},
		{name: "dash", mutate: func(c *admin.Config) { c.DepositSchema = "bad-schema" }},
		{name: "digit prefix", mutate: func(c *admin.Config) { c.WithdrawSchema = "1bad" }},
		{name: "sql", mutate: func(c *admin.Config) { c.GameSchema = `game"; DROP SCHEMA public CASCADE; --` }},
		{name: "auth schema", mutate: func(c *admin.Config) { c.AuthSchema = "bad-auth" }},
		{name: "admin schema", mutate: func(c *admin.Config) { c.AdminSchema = "bad-admin" }},
		{name: "admin schema sql", mutate: func(c *admin.Config) { c.AdminSchema = `admin"; DROP SCHEMA public CASCADE; --` }},
		{name: "too long", mutate: func(c *admin.Config) { c.AuditSchema = strings.Repeat("a", 64) }},
	}
	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.mutate(&cfg)
			if _, err := admin.NewStore(env.pool, cfg); err == nil {
				t.Fatal("NewStore accepted invalid schema identifier")
			}
		})
	}
}

func depositIDs(items []depositItem) []string {
	ids := make([]string, len(items))
	for i := range items {
		ids[i] = items[i].ID
	}
	return ids
}

func withdrawalIDs(items []withdrawalItem) []string {
	ids := make([]string, len(items))
	for i := range items {
		ids[i] = items[i].ID
	}
	return ids
}

func betIDs(items []betItem) []string {
	ids := make([]string, len(items))
	for i := range items {
		ids[i] = items[i].ID
	}
	return ids
}

func diffIDs(items []diffItem) []int64 {
	ids := make([]int64, len(items))
	for i := range items {
		ids[i] = items[i].ID
	}
	return ids
}
