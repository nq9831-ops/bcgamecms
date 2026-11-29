package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bcgame/internal/deposit"
)

func TestHTTPAdaptersSweepCreditsAndClosesPostgresOrders(t *testing.T) {
	channel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channel/orders/p-http-paid":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "paid", "channel_order_id": "channel-paid", "paid_minor": 1000,
			})
		case "/channel/orders/p-http-failed":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "failed"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer channel.Close()
	t.Setenv("DEPOSIT_CHANNELS", "ch1")
	t.Setenv("DEPOSIT_CHANNEL_CONFIG", `{"ch1":{"base_url":"`+channel.URL+`/channel","token":"secret","timeout":"1s"}}`)

	depositPool := mustPool(t, cmdDepositDSN)
	ledgerPool := mustPool(t, cmdLedgerDSN)
	t.Cleanup(func() {
		depositPool.Close()
		ledgerPool.Close()
	})
	// Use the command's isolated schemas and migrations, serialized by the
	// existing setup helper's advisory lock (no t.Parallel in this package).
	adapters, err := loadDepositAdapters(depositPool)
	if err != nil {
		t.Fatalf("load adapters: %v", err)
	}
	// Obtain freshly migrated isolated stores without replacing the pool used
	// by the sandbox resolver or HTTP registration.
	h, pool := setupHandlerWithPool(t, adapters)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, currency, status, idempotency_key, expires_at)
		VALUES
			('p-http-paid', 't1', 'u1', 'ch1', 1000, 'CNY', 1, 'p-http-paid', now() + interval '15 minutes'),
			('p-http-failed', 't1', 'u2', 'ch1', 2000, 'CNY', 2, 'p-http-failed', now() + interval '15 minutes')`); err != nil {
		t.Fatalf("seed open orders: %v", err)
	}

	rec := postBody(t, h, "/internal/sweep-deposits", `{"limit":10}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("sweep status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var stats deposit.SweepStats
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatalf("decode sweep stats: %v", err)
	}
	if stats.Scanned != 2 || stats.Queried != 2 || stats.Paid != 1 || stats.Closed != 1 || stats.Errors != 0 {
		t.Fatalf("sweep stats = %+v, want scanned=2 queried=2 paid=1 closed=1 errors=0", stats)
	}

	for orderID, wantStatus := range map[string]int16{"p-http-paid": 4, "p-http-failed": 6} {
		var status int16
		if err := pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
			t.Fatalf("query order %s: %v", orderID, err)
		}
		if status != wantStatus {
			t.Fatalf("order %s status = %d, want %d", orderID, status, wantStatus)
		}
	}
	var available int64
	if err := ledgerPool.QueryRow(ctx, `
		SELECT b.available_minor FROM account_balances b
		JOIN ledger_accounts a ON a.id = b.account_id
		WHERE a.tenant_id = 't1' AND a.user_id = 'u1' AND a.currency = 'CNY'`).Scan(&available); err != nil {
		t.Fatalf("query wallet balance: %v", err)
	}
	if available != 1000 {
		t.Fatalf("wallet available = %d, want 1000", available)
	}
	var callbacks int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM payment_callbacks WHERE order_id = 'p-http-paid'`).Scan(&callbacks); err != nil {
		t.Fatalf("count callbacks: %v", err)
	}
	if callbacks != 1 {
		t.Fatalf("paid callbacks = %d, want 1", callbacks)
	}

	rec = postBody(t, h, "/internal/sweep-deposits", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("second sweep status = %d, body=%s", rec.Code, rec.Body.String())
	}
	stats = deposit.SweepStats{}
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatalf("decode second stats: %v", err)
	}
	if stats.Scanned != 0 {
		t.Fatalf("second sweep stats = %+v, want no open orders", stats)
	}
}

func TestLoadDepositAdaptersDefaultsToSandbox(t *testing.T) {
	t.Setenv("DEPOSIT_CHANNELS", "")
	t.Setenv("DEPOSIT_CHANNEL_CONFIG", "")
	adapters, err := loadDepositAdapters(nil)
	if err != nil {
		t.Fatalf("load adapters: %v", err)
	}
	if len(adapters) != 1 {
		t.Fatalf("adapters = %v, want only sandbox", adapters)
	}
	if _, ok := adapters["sandbox"].(*deposit.SandboxAdapter); !ok {
		t.Fatalf("sandbox adapter type = %T, want *deposit.SandboxAdapter", adapters["sandbox"])
	}
}

func TestLoadDepositAdaptersRegistersHTTPAdapter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/channel/orders/order-1" {
			t.Errorf("request = %s %s, want GET /channel/orders/order-1", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("Authorization = %q, want Bearer secret", got)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": "paid", "channel_order_id": "channel-order-1", "paid_minor": 500,
		})
	}))
	defer server.Close()
	t.Setenv("DEPOSIT_CHANNELS", " sandbox, bank_cn_01 ")
	t.Setenv("DEPOSIT_CHANNEL_CONFIG", `{"bank_cn_01":{"base_url":"`+server.URL+`/channel","token":"secret","timeout":"1s"}}`)

	adapters, err := loadDepositAdapters(nil)
	if err != nil {
		t.Fatalf("load adapters: %v", err)
	}
	if len(adapters) != 2 {
		t.Fatalf("adapter count = %d, want 2", len(adapters))
	}
	got, err := adapters["bank_cn_01"].QueryOrder(context.Background(), "bank_cn_01", "order-1")
	if err != nil {
		t.Fatalf("query registered adapter: %v", err)
	}
	want := deposit.QueryResult{State: deposit.ChannelOrderPaid, ChannelOrderID: "channel-order-1", PaidMinor: 500}
	if got != want {
		t.Fatalf("query result = %+v, want %+v", got, want)
	}
}

func TestLoadDepositAdaptersRejectsUnknownConfiguration(t *testing.T) {
	tests := []struct {
		name       string
		channels   string
		configJSON string
		wantErr    string
	}{
		{name: "malformed JSON", channels: "sandbox", configJSON: `{`, wantErr: "DEPOSIT_CHANNEL_CONFIG JSON"},
		{name: "trailing JSON", channels: "sandbox", configJSON: `{} {}`, wantErr: "DEPOSIT_CHANNEL_CONFIG JSON"},
		{name: "null config", channels: "sandbox", configJSON: `null`, wantErr: "must be an object"},
		{name: "unknown field", channels: "ch1", configJSON: `{"ch1":{"base_url":"http://localhost","token":"secret","typo":1}}`, wantErr: "unknown field"},
		{name: "selected HTTP channel missing config", channels: "sandbox,ch1", configJSON: `{}`, wantErr: "no adapter configuration"},
		{name: "configured channel not selected", channels: "sandbox", configJSON: `{"ch1":{"base_url":"http://localhost","token":"secret"}}`, wantErr: "not selected"},
		{name: "empty channel entry", channels: "sandbox,,ch1", configJSON: `{}`, wantErr: "empty channel id"},
		{name: "sandbox cannot be overridden", channels: "sandbox", configJSON: `{"sandbox":{"base_url":"http://localhost","token":"secret"}}`, wantErr: "reserved"},
		{name: "empty channel config id", channels: "ch1", configJSON: `{" ch1 ":{"base_url":"http://localhost","token":"secret"}}`, wantErr: "channel id"},
		{name: "missing base URL", channels: "ch1", configJSON: `{"ch1":{"token":"secret","timeout":"1s"}}`, wantErr: "base URL"},
		{name: "missing token", channels: "ch1", configJSON: `{"ch1":{"base_url":"http://localhost","timeout":"1s"}}`, wantErr: "token is required"},
		{name: "missing timeout", channels: "ch1", configJSON: `{"ch1":{"base_url":"http://localhost","token":"secret"}}`, wantErr: "timeout is required"},
		{name: "zero timeout", channels: "ch1", configJSON: `{"ch1":{"base_url":"http://localhost","token":"secret","timeout":"0s"}}`, wantErr: "timeout must be positive"},
		{name: "invalid URL", channels: "ch1", configJSON: `{"ch1":{"base_url":"localhost","token":"secret","timeout":"1s"}}`, wantErr: "base URL"},
		{name: "invalid timeout", channels: "ch1", configJSON: `{"ch1":{"base_url":"http://localhost","token":"secret","timeout":"later"}}`, wantErr: "invalid timeout"},
		{name: "negative timeout", channels: "ch1", configJSON: `{"ch1":{"base_url":"http://localhost","token":"secret","timeout":"-1s"}}`, wantErr: "timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DEPOSIT_CHANNELS", tt.channels)
			t.Setenv("DEPOSIT_CHANNEL_CONFIG", tt.configJSON)
			adapters, err := loadDepositAdapters(nil)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("load adapters = %v, %v; want error containing %q", adapters, err, tt.wantErr)
			}
		})
	}
}
