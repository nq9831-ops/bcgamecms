package withdraw

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestListPayoutPendingFiltersStatusChannelAndTenant(t *testing.T) {
	s, _ := setupWithdraw(t)
	ctx := context.Background()
	payeeT1 := seedPayee(t, s, "t1", "u1")
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO payee_accounts (id, tenant_id, user_id, name_hash, account_no_hash, verified)
		VALUES ('payee-2', 't2', 'u2', 'bob', 'acct-2', true)`); err != nil {
		t.Fatalf("seed t2 payee: %v", err)
	}
	payeeT2 := "payee-2"
	older := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	newer := older.Add(time.Hour)
	rows := []struct {
		id, tenant, payee, channel string
		status                     int16
		ref                        *string
		createdAt                  time.Time
	}{
		{id: "pay-new", tenant: "t1", payee: payeeT1, channel: "wallet", status: 4, ref: textPointer("wallet-ref"), createdAt: newer},
		{id: "no-channel", tenant: "t1", payee: payeeT1, status: 4, createdAt: older},
		{id: "approved", tenant: "t1", payee: payeeT1, channel: "bank", status: 3, createdAt: older},
		{id: "pay-old", tenant: "t1", payee: payeeT1, channel: "bank", status: 4, ref: textPointer("bank-ref"), createdAt: older},
		{id: "paid", tenant: "t1", payee: payeeT1, channel: "bank", status: 5, createdAt: older},
		{id: "empty-channel", tenant: "t1", payee: payeeT1, channel: "", status: 4, createdAt: older},
		{id: "blank-channel", tenant: "t1", payee: payeeT1, channel: "  ", status: 4, createdAt: older},
		{id: "refunded", tenant: "t1", payee: payeeT1, channel: "bank", status: 7, createdAt: older},
		{id: "other-tenant", tenant: "t2", payee: payeeT2, channel: "bank", status: 4, createdAt: older},
	}
	for _, row := range rows {
		_, err := s.pool.Exec(ctx, `
			INSERT INTO withdrawal_orders
				(id, tenant_id, user_id, payee_id, amount_minor, fee_minor, currency, status, idempotency_key, payout_channel, payout_ref, created_at)
			VALUES ($1, $2, $3, $4, 1000, 20, 'CNY', $5, $1, NULLIF($6, ''), $7, $8)`,
			row.id, row.tenant, map[string]string{"t1": "u1", "t2": "u2"}[row.tenant], row.payee,
			row.status, row.channel, row.ref, row.createdAt)
		if err != nil {
			t.Fatalf("seed %s: %v", row.id, err)
		}
	}

	items, err := s.ListPayoutPending(ctx, "t1", 0)
	if err != nil {
		t.Fatalf("list t1: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("items = %+v, want two paying orders with channels", items)
	}
	if items[0].ID != "pay-old" || items[0].TenantID != "t1" || items[0].Channel != "bank" ||
		items[0].Currency != "CNY" || items[0].AmountMinor != 1000 || items[0].FeeMinor != 20 ||
		items[0].PayoutRef != "bank-ref" || !items[0].CreatedAt.Equal(older) {
		t.Fatalf("first item = %+v", items[0])
	}
	if items[1].ID != "pay-new" || items[1].Channel != "wallet" || items[1].PayoutRef != "wallet-ref" ||
		!items[1].CreatedAt.Equal(newer) {
		t.Fatalf("second item = %+v", items[1])
	}

	items, err = s.ListPayoutPending(ctx, "t2", 100)
	if err != nil || len(items) != 1 || items[0].ID != "other-tenant" || items[0].TenantID != "t2" {
		t.Fatalf("t2 items = %+v, err=%v", items, err)
	}
	items, err = s.ListPayoutPending(ctx, "missing", 100)
	if err != nil || items == nil || len(items) != 0 {
		t.Fatalf("missing tenant items = %+v, err=%v; want non-nil empty slice", items, err)
	}
	if _, err := s.ListPayoutPending(ctx, " ", 100); err == nil {
		t.Fatal("blank tenant must fail")
	}
}

func TestListPayoutPendingDefaultsAndCapsLimit(t *testing.T) {
	s, _ := setupWithdraw(t)
	ctx := context.Background()
	payeeID := seedPayee(t, s, "t1", "u1")
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO withdrawal_orders
			(id, tenant_id, user_id, payee_id, amount_minor, fee_minor, currency, status, idempotency_key, payout_channel, created_at)
		SELECT 'bulk-' || lpad(g::text, 3, '0'), 't1', 'u1', $1, 100, 0, 'CNY', 4,
			'bulk-' || g::text, 'bank', timestamptz '2026-01-01 00:00:00+00' + g * interval '1 second'
		FROM generate_series(1, 505) AS g`, payeeID); err != nil {
		t.Fatalf("seed pending orders: %v", err)
	}

	for _, tc := range []struct {
		limit int
		want  int
		last  string
	}{
		{limit: 0, want: 100, last: "bulk-100"},
		{limit: -10, want: 100, last: "bulk-100"},
		{limit: 501, want: 500, last: "bulk-500"},
		{limit: 1, want: 1, last: "bulk-001"},
	} {
		t.Run(fmt.Sprintf("limit_%d", tc.limit), func(t *testing.T) {
			items, err := s.ListPayoutPending(ctx, "t1", tc.limit)
			if err != nil || len(items) != tc.want {
				t.Fatalf("limit %d returned %d items, err=%v; want %d", tc.limit, len(items), err, tc.want)
			}
			if items[0].ID != "bulk-001" || items[len(items)-1].ID != tc.last {
				t.Fatalf("limit %d first/last = %s/%s, want bulk-001/%s", tc.limit, items[0].ID, items[len(items)-1].ID, tc.last)
			}
		})
	}
}

func textPointer(value string) *string { return &value }
