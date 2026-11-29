package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bcgame/internal/deposit"
	"bcgame/internal/recon"
)

type depositStatementFetcher struct {
	statement recon.Statement
	err       error
}

func (f depositStatementFetcher) Fetch(context.Context, recon.Source) (recon.Statement, error) {
	return f.statement, f.err
}

func TestLoadReconSources(t *testing.T) {
	valid := `[{"name":"bank","url":"https://channel.invalid/statement","tenant_id":"t1","channel_id":"ch1","kind":"deposit","format":"csv","headers":{"Authorization":"Bearer secret"}}]`
	sources, err := loadReconSources(valid)
	if err != nil || len(sources) != 1 || sources[0].Name != "bank" || sources[0].Headers["Authorization"] != "Bearer secret" {
		t.Fatalf("sources = %+v, %v", sources, err)
	}
	if empty, err := loadReconSources(""); err != nil || len(empty) != 0 {
		t.Fatalf("empty sources = %+v, %v", empty, err)
	}
	for _, raw := range []string{
		`not-json`,
		`[{"name":"bad","url":"file:///etc/passwd","tenant_id":"t1","channel_id":"ch1","kind":"deposit","format":"csv"}]`,
		`[{"name":"bad","url":"https://channel.invalid","tenant_id":"t1","channel_id":"ch1","kind":"deposit","format":"csv","unknown":true}]`,
		`[{"name":"bad","url":"https://channel.invalid","tenant_id":"t1","channel_id":"ch1","kind":"deposit","format":"csv"},{"name":"bad","url":"https://channel.invalid/2","tenant_id":"t1","channel_id":"ch1","kind":"deposit","format":"csv"}]`,
	} {
		if _, err := loadReconSources(raw); err == nil || strings.Contains(err.Error(), "Authorization") {
			t.Fatalf("invalid config %s error = %v", raw, err)
		}
	}
}

func TestInternalReconRunEndpoint(t *testing.T) {
	base, pool := setupHandlerWithPool(t, map[string]deposit.Adapter{})
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO deposit_orders
		(id, tenant_id, user_id, channel_id, amount_minor, currency, status, channel_order_id, idempotency_key, expires_at, paid_at)
		VALUES ('wd-source-order', 't1', 'u1', 'ch1', 100, 'CNY', 4, 'channel-source', 'source-key', now()+interval '1 day', '2026-01-10T01:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	statement := recon.Statement{Format: "csv", Body: []byte("channel_order_id,merchant_order_id,amount_minor,currency,status,occurred_at,direction\nchannel-source,wd-source-order,100,CNY,SUCCESS,2026-01-10T01:00:00Z,in\n")}
	runner, err := recon.NewStatementRunner(nil, depositStatementFetcher{statement: statement}, []recon.Source{{Name: "deposit", URL: "https://channel.invalid", TenantID: "t1", ChannelID: "ch1", Kind: "deposit", Format: "csv"}}, nil)
	if !errors.Is(err, recon.ErrInvalidSource) || runner != nil {
		t.Fatalf("nil store runner = %+v, %v", runner, err)
	}
	// Reuse the store owned by the existing handler to exercise the real route.
	baseHandler := base.(*handler)
	runner, err = recon.NewStatementRunner(baseHandler.recon, depositStatementFetcher{statement: statement}, []recon.Source{{Name: "deposit", URL: "https://channel.invalid", TenantID: "t1", ChannelID: "ch1", Kind: "deposit", Format: "csv"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	baseHandler.reconRunner = runner

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/internal/recon/run", strings.NewReader(`{"source":"deposit","biz_date":"2026-01-10","operator_id":"attacker"}`))
	req.Header.Set("Authorization", "Bearer "+cmdAdminToken)
	base.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("run = %d %s", rec.Code, rec.Body.String())
	}
	var report recon.RunReport
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil || report.Imported != 1 {
		t.Fatalf("report = %+v, %v body=%s", report, err, rec.Body.String())
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM deposit_orders WHERE status=4`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("run changed order state: count=%d err=%v", count, err)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/internal/recon/run", strings.NewReader(`{"source":"deposit","biz_date":"2026-01-10"}`))
	base.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated run = %d", rec.Code)
	}

	baseHandler.reconRunner, err = recon.NewStatementRunner(baseHandler.recon, depositStatementFetcher{err: recon.ErrStatementRejected}, []recon.Source{{Name: "deposit", URL: "https://channel.invalid?token=secret", TenantID: "t1", ChannelID: "ch1", Kind: "deposit", Format: "csv"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/internal/recon/run", strings.NewReader(`{"source":"deposit","biz_date":"2026-01-10"}`))
	req.Header.Set("Authorization", "Bearer "+cmdAdminToken)
	base.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("failed run = %d %s", rec.Code, rec.Body.String())
	}
}
