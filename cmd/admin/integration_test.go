package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	depositSchema  = "adm_cmd_deposit"
	withdrawSchema = "adm_cmd_withdraw"
	gameSchema     = "adm_cmd_game"
	authSchema     = "adm_cmd_auth"
	reportSchema   = "adm_cmd_report"
	supportSchema  = "adm_cmd_support"
	adminToken     = "admin-command-test-token"
)

type requestCase struct {
	name          string
	method        string
	target        string
	body          string
	authorization string
	wantStatus    int
	wantActor     string
}

func TestAdminCommandIntegration(t *testing.T) {
	clearAdminEnv(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, defaultDatabaseURL)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}

	schemas := []string{depositSchema, withdrawSchema, gameSchema, authSchema, reportSchema, supportSchema}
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

	migrations := []struct{ schema, path string }{
		{depositSchema, "../../db/deposit/migrations/001_init.sql"},
		{depositSchema, "../../db/deposit/migrations/002_diffs.sql"},
		{withdrawSchema, "../../db/withdraw/migrations/001_init.sql"},
		{withdrawSchema, "../../db/withdraw/migrations/002_payout.sql"},
		{withdrawSchema, "../../db/withdraw/migrations/003_payee_display.sql"},
		{withdrawSchema, "../../db/withdraw/migrations/004_payee_verifications.sql"},
		{gameSchema, "../../db/game/migrations/001_init.sql"},
		{gameSchema, "../../db/game/migrations/002_settlements.sql"},
		{gameSchema, "../../db/game/migrations/003_tables.sql"},
		{gameSchema, "../../db/game/migrations/004_active_round_unique.sql"},
		{gameSchema, "../../db/game/migrations/007_game_catalog.sql"},
		{gameSchema, "../../db/game/migrations/012_normalize_sicbo_game_id.sql"},
		{authSchema, "../../db/auth/migrations/001_init.sql"},
		{authSchema, "../../db/auth/migrations/002_kyc.sql"},
		{authSchema, "../../db/auth/migrations/003_security.sql"},
		{authSchema, "../../db/auth/migrations/004_kyc_files.sql"},
		{authSchema, "../../db/auth/migrations/005_kyc_liveness.sql"},
		{authSchema, "../../db/auth/migrations/006_kyc_index_hmac.sql"},
		{reportSchema, "../../db/report/migrations/001_admin_audit_logs.sql"},
		{reportSchema, "../../db/report/migrations/002_metric_definitions.sql"},
		{supportSchema, "../../db/support/migrations/001_tickets.sql"},
	}
	for _, migration := range migrations {
		applyCommandMigration(t, migration.schema, migration.path)
	}

	execCommandSQL(t, depositSchema, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('channel-1', 't1', 'channel-1', 'bank', 'CNY', 1, 100000000);
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, credited_minor, currency, status, idempotency_key, expires_at, credited_at)
		VALUES ('d1', 't1', 'u1', 'channel-1', 1000, 1000, 'CNY', 4, 'd1', '2026-01-02T00:00:00Z', '2026-01-01T00:00:01Z');`)
	execCommandSQL(t, withdrawSchema, `
		INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash, verified)
		VALUES ('payee-1', 't1', 'u1', '\x00', '\x01', true);
		INSERT INTO withdrawal_orders
			(id, tenant_id, user_id, payee_id, amount_minor, fee_minor, currency, status, idempotency_key, paid_at)
		VALUES ('w1', 't1', 'u1', 'payee-1', 200, 0, 'CNY', 5, 'w1', '2026-01-01T00:00:02Z');`)
	execCommandSQL(t, gameSchema, `
		INSERT INTO bets
			(id, tenant_id, user_id, round_id, game_id, table_id, currency, total_stake_minor, total_payout_minor, odds_snapshot, status, placed_at, settled_at)
		VALUES ('b1', 't1', 'u1', 'r1', 'g1', 'table-1', 'CNY', 500, 300, '{}', 4, '2026-01-01T00:00:03Z', '2026-01-01T00:00:04Z');`)

	execCommandSQL(t, authSchema, `
		INSERT INTO users (id, tenant_id, username, status, currency)
		VALUES ('u1', 't1', 'alice', 1, 'CNY');`)

	cfg := serviceConfig{
		Version: 1, ListenAddress: "127.0.0.1:18080", AdminToken: adminToken, AdminActor: "ops-7",
		DatabaseURL: defaultDatabaseURL,
		Schemas:     schemaConfig{Deposit: depositSchema, Withdraw: withdrawSchema, Game: gameSchema, Auth: authSchema, Report: reportSchema, Risk: "adm_cmd_risk", Support: supportSchema},
	}
	handler, err := newHandler(cfg, pool)
	if err != nil {
		t.Fatalf("newHandler: %v", err)
	}

	cases := []requestCase{
		{"unauthorized", http.MethodGet, "/v1/admin/deposits", "", "", http.StatusUnauthorized, "anonymous"},
		{"deposits", http.MethodGet, "/v1/admin/deposits?tenant_id=t1", "", "Bearer " + adminToken, http.StatusOK, "ops-7"},
		{"withdrawals", http.MethodGet, "/v1/admin/withdrawals?tenant_id=t1", "", "Bearer " + adminToken, http.StatusOK, "ops-7"},
		{"bets", http.MethodGet, "/v1/admin/bets?tenant_id=t1", "", "Bearer " + adminToken, http.StatusOK, "ops-7"},
		{"diffs", http.MethodGet, "/v1/admin/diffs?tenant_id=t1", "", "Bearer " + adminToken, http.StatusOK, "ops-7"},
		{"users", http.MethodGet, "/v1/admin/users?tenant_id=t1", "", "Bearer " + adminToken, http.StatusOK, "ops-7"},
		{"game catalog", http.MethodGet, "/v1/admin/games?tenant_id=t1", "", "Bearer " + adminToken, http.StatusOK, "ops-7"},
		{"hide game", http.MethodPatch, "/v1/admin/games/speed-baccarat/display", `{"tenant_id":"t1","enabled":false}`, "Bearer " + adminToken, http.StatusOK, "ops-7"},
		{"daily report", http.MethodGet, "/v1/admin/reports/daily?tenant_id=t1&date=2026-01-01&currency=CNY", "", "Bearer " + adminToken, http.StatusOK, "ops-7"},
		{"metrics", http.MethodGet, "/v1/admin/metrics", "", "Bearer " + adminToken, http.StatusOK, "ops-7"},
		{"create ticket", http.MethodPost, "/v1/admin/tickets", `{"tenant_id":"t1","user_id":"u1","type":"deposit","subject":"Help","description":"Deposit missing"}`, "Bearer " + adminToken, http.StatusCreated, "ops-7"},
		{"list tickets", http.MethodGet, "/v1/admin/tickets?tenant_id=t1", "", "Bearer " + adminToken, http.StatusOK, "ops-7"},
	}
	ticketID := ""
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveCommandRequest(t, handler, tc)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			switch tc.name {
			case "daily report":
				var summary struct {
					DepositAmountMinor      int64 `json:"deposit_amount_minor"`
					WithdrawalAmountMinor   int64 `json:"withdrawal_amount_minor"`
					StakeAmountMinor        int64 `json:"stake_amount_minor"`
					SettledStakeAmountMinor int64 `json:"settled_stake_amount_minor"`
					PayoutAmountMinor       int64 `json:"payout_amount_minor"`
					GGRMinor                int64 `json:"ggr_minor"`
					NetDepositMinor         int64 `json:"net_deposit_minor"`
				}
				decodeCommandJSON(t, rec, &summary)
				if summary.DepositAmountMinor != 1000 || summary.WithdrawalAmountMinor != 200 || summary.StakeAmountMinor != 500 || summary.SettledStakeAmountMinor != 500 || summary.PayoutAmountMinor != 300 || summary.GGRMinor != 200 || summary.NetDepositMinor != 800 {
					t.Fatalf("unexpected daily report: %+v", summary)
				}
			case "metrics":
				var metrics []struct {
					Code string `json:"code"`
				}
				decodeCommandJSON(t, rec, &metrics)
				if len(metrics) != 9 || metrics[0].Code != "deposit_amount" {
					t.Fatalf("unexpected metrics: %+v", metrics)
				}
			case "create ticket":
				var ticket struct {
					ID string `json:"id"`
				}
				decodeCommandJSON(t, rec, &ticket)
				if ticket.ID == "" {
					t.Fatal("created ticket has no id")
				}
				ticketID = ticket.ID
			case "list tickets":
				var page struct {
					Items []struct {
						ID string `json:"id"`
					} `json:"items"`
				}
				decodeCommandJSON(t, rec, &page)
				if len(page.Items) != 1 || page.Items[0].ID != ticketID {
					t.Fatalf("tickets = %+v, want created ticket %q", page.Items, ticketID)
				}
			}
			assertCommandAudit(t, pool, i+1, tc)
		})
	}

	var count int
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %q.admin_audit_logs`, reportSchema)).Scan(&count); err != nil {
		t.Fatalf("count audits: %v", err)
	}
	if count != len(cases) {
		t.Fatalf("audit count = %d, want %d", count, len(cases))
	}

	cfg.Schemas.Support = "bad-schema"
	if _, err := newHandler(cfg, pool); err == nil || !strings.HasPrefix(err.Error(), "admin:") {
		t.Fatalf("newHandler invalid schema error = %v, want admin: prefix", err)
	}
}

func applyCommandMigration(t *testing.T, schema, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	conn, err := pgxpool.ParseConfig(defaultDatabaseURL)
	if err != nil {
		t.Fatalf("parse postgres config: %v", err)
	}
	conn.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), conn)
	if err != nil {
		t.Fatalf("connect postgres for %s: %v", schema, err)
	}
	defer pool.Close()
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatalf("ping postgres for %s: %v", schema, err)
	}
	if _, err := pool.Exec(context.Background(), string(data)); err != nil {
		t.Fatalf("apply migration %s: %v", path, err)
	}
}

func execCommandSQL(t *testing.T, schema, query string) {
	t.Helper()
	conn, err := pgxpool.ParseConfig(defaultDatabaseURL)
	if err != nil {
		t.Fatalf("parse postgres config: %v", err)
	}
	conn.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), conn)
	if err != nil {
		t.Fatalf("connect postgres for %s: %v", schema, err)
	}
	defer pool.Close()
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatalf("ping postgres for %s: %v", schema, err)
	}
	if _, err := pool.Exec(context.Background(), query); err != nil {
		t.Fatalf("seed %s: %v", schema, err)
	}
}

func serveCommandRequest(t *testing.T, handler http.Handler, tc requestCase) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(tc.method, tc.target, strings.NewReader(tc.body))
	req.RemoteAddr = "203.0.113.10:4321"
	req.Header.Set("User-Agent", "admin-command-test/1.0")
	if tc.authorization != "" {
		req.Header.Set("Authorization", tc.authorization)
	}
	if tc.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertCommandAudit(t *testing.T, pool *pgxpool.Pool, id int, tc requestCase) {
	t.Helper()
	var actor, method, path string
	var status int
	var params []byte
	err := pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT actor, method, path, status_code, params_summary FROM %q.admin_audit_logs WHERE id = $1`, reportSchema),
		id).Scan(&actor, &method, &path, &status, &params)
	if err != nil {
		t.Fatalf("read audit %d: %v", id, err)
	}
	wantPath := strings.SplitN(tc.target, "?", 2)[0]
	if actor != tc.wantActor || method != tc.method || path != wantPath || status != tc.wantStatus {
		t.Fatalf("audit = (%q, %q, %q, %d), want (%q, %q, %q, %d)", actor, method, path, status, tc.wantActor, tc.method, wantPath, tc.wantStatus)
	}
	if !json.Valid(params) {
		t.Fatalf("audit params are not JSON: %s", params)
	}
	if tc.name == "daily report" && !bytes.Contains(params, []byte(`"tenant_id"`)) {
		t.Fatalf("audit params missing tenant_id: %s", params)
	}
}

func decodeCommandJSON(t *testing.T, rec *httptest.ResponseRecorder, dest any) {
	t.Helper()
	decoder := json.NewDecoder(io.Reader(rec.Body))
	if err := decoder.Decode(dest); err != nil {
		t.Fatalf("decode response: %v; body=%s", err, rec.Body.String())
	}
}
