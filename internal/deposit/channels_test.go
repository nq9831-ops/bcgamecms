package deposit

import (
	"context"
	"os"
	"reflect"
	"testing"
)

func TestListChannelsFiltersTenantStatusAndCurrency(t *testing.T) {
	s := setupW12Channels(t)
	ctx := context.Background()
	got, err := s.ListChannels(ctx, "t1", "")
	if err != nil {
		t.Fatal(err)
	}
	want := []Channel{
		{ID: "ch_bank_cny", Code: "bank_cny", Name: "bank_cny", Type: "bank", Currency: "CNY", Status: 1, FeeBP: 50, MinMinor: 100, MaxMinor: 100000},
		{ID: "ch_bank_usd", Code: "bank_usd", Name: "bank_usd", Type: "bank", Currency: "USD", Status: 1, FeeBP: 25, MinMinor: 100, MaxMinor: 200000},
		{ID: "ch_usdt_cny", Code: "usdt_cny", Name: "usdt_cny", Type: "crypto", Currency: "CNY", Status: 1, FeeBP: 0, MinMinor: 1000, MaxMinor: 500000},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ListChannels = %+v, want %+v", got, want)
	}
	got, err = s.ListChannels(ctx, "t1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "ch_bank_cny" || got[1].ID != "ch_usdt_cny" {
		t.Fatalf("CNY channels = %+v", got)
	}
	got, err = s.ListChannels(ctx, "t1", "USD")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "ch_bank_usd" {
		t.Fatalf("USD channels = %+v", got)
	}
	got, err = s.ListChannels(ctx, "t1", "EUR")
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("unknown currency = %+v, %v; want empty non-nil slice", got, err)
	}
	got, err = s.ListChannels(ctx, "t2", "")
	if err != nil || len(got) != 1 || got[0].ID != "other_tenant" {
		t.Fatalf("other tenant channels = %+v, %v", got, err)
	}
	got, err = s.ListChannels(ctx, "unknown", "")
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("unknown tenant channels = %+v, %v", got, err)
	}
}

func TestListChannelsUsesStoredDisplayNameWhenAvailable(t *testing.T) {
	s := setupW12Channels(t)
	ctx := context.Background()
	migration, err := os.ReadFile("../../db/deposit/migrations/003_channel_metadata.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, string(migration)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE payment_channels SET name = 'Bank CNY', eta_minutes = 30 WHERE id = 'ch_bank_cny';
		UPDATE payment_channels SET name = 'USDT CNY', eta_minutes = 5 WHERE id = 'ch_usdt_cny';`); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListChannels(ctx, "t1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "Bank CNY" || got[1].Name != "USDT CNY" || got[0].ETAMinutes != 30 || got[1].ETAMinutes != 5 {
		t.Fatalf("CNY channel metadata = %+v, want stored names and ETA", got)
	}
}

func setupW12Channels(t *testing.T) *Store {
	t.Helper()
	const dsn = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=w12_channels"
	pool := mustPool(t, os.Getenv("TEST_DEPOSIT_DATABASE_URL"), dsn)
	t.Cleanup(pool.Close)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS w12_channels CASCADE; CREATE SCHEMA w12_channels; SET search_path = w12_channels;"); err != nil {
		t.Fatalf("reset w12_channels: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS w12_channels CASCADE") })
	b, err := os.ReadFile("../../db/deposit/migrations/001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(b)); err != nil {
		t.Fatalf("apply 001 migration: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, status, fee_bp, min_minor, max_minor) VALUES
		('ch_bank_cny', 't1', 'bank_cny', 'bank', 'CNY', 1, 50, 100, 100000),
		('ch_usdt_cny', 't1', 'usdt_cny', 'crypto', 'CNY', 1, 0, 1000, 500000),
		('ch_bank_usd', 't1', 'bank_usd', 'bank', 'USD', 1, 25, 100, 200000),
		('disabled', 't1', 'disabled', 'bank', 'CNY', 2, 0, 100, 100000),
		('maintenance', 't1', 'maintenance', 'bank', 'CNY', 3, 0, 100, 100000),
		('other_tenant', 't2', 'bank_cny', 'bank', 'CNY', 1, 50, 100, 100000)`); err != nil {
		t.Fatalf("seed channels: %v", err)
	}
	return NewStore(pool)
}
