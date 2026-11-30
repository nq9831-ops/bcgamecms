package deposit

import (
	"context"
	"errors"
	"testing"
)

func setupChainDeposit(t *testing.T) *Store {
	t.Helper()
	s := setupAddressPool(t)
	if _, err := s.pool.Exec(context.Background(), `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor) VALUES
			('usdt_trc20', 't1', 'usdt_trc20', 'crypto', 'USDT', 1, 1000000000),
			('bank_cn_01', 't1', 'bank_cn_01', 'bank', 'CNY', 1, 100000000)`); err != nil {
		t.Fatalf("seed channels: %v", err)
	}
	return s
}

func TestCreateChainDepositOrderBindsAddress(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	if _, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TAddr1"}, "batch-1"); err != nil {
		t.Fatalf("import: %v", err)
	}

	orderID, address, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 10000000, "chain-key-1")
	if err != nil {
		t.Fatalf("CreateChainDepositOrder: %v", err)
	}
	if orderID == "" || address != "TAddr1" {
		t.Fatalf("order=%q address=%q, want non-empty order and TAddr1", orderID, address)
	}
	var status int16
	var boundOrder string
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id=$1`, orderID).Scan(&status); err != nil {
		t.Fatalf("read order: %v", err)
	}
	if status != 1 {
		t.Fatalf("order status = %d, want 1 (待支付)", status)
	}
	if err := s.pool.QueryRow(ctx, `SELECT order_id FROM deposit_addresses WHERE address='TAddr1'`).Scan(&boundOrder); err != nil {
		t.Fatalf("read bound address: %v", err)
	}
	if boundOrder != orderID {
		t.Fatalf("address bound to %q, want %q", boundOrder, orderID)
	}
}

func TestCreateChainDepositOrderReplayReturnsSameAddress(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	if _, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TAddr1", "TAddr2"}, "batch-1"); err != nil {
		t.Fatalf("import: %v", err)
	}

	firstOrder, firstAddress, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 10000000, "chain-key-1")
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	secondOrder, secondAddress, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 10000000, "chain-key-1")
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if firstOrder != secondOrder || firstAddress != secondAddress {
		t.Fatalf("replay changed order/address: %q/%q vs %q/%q", firstOrder, firstAddress, secondOrder, secondAddress)
	}
	var orders, bound int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_orders`).Scan(&orders); err != nil {
		t.Fatalf("count orders: %v", err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_addresses WHERE order_id IS NOT NULL`).Scan(&bound); err != nil {
		t.Fatalf("count bound: %v", err)
	}
	if orders != 1 || bound != 1 {
		t.Fatalf("orders=%d bound=%d, want 1/1", orders, bound)
	}
}

func TestCreateChainDepositOrderRejectsNonCryptoChannel(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	if _, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TAddr1"}, "batch-1"); err != nil {
		t.Fatalf("import: %v", err)
	}

	if _, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "bank_cn_01", "CNY", 1000, "chain-key-1"); err == nil {
		t.Fatal("bank channel must be rejected by the chain deposit path")
	}
	var orders int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_orders`).Scan(&orders); err != nil {
		t.Fatalf("count orders: %v", err)
	}
	if orders != 0 {
		t.Fatalf("rejected channel created %d orders, want 0", orders)
	}
}

func TestCreateChainDepositOrderClosesOrderWhenPoolEmpty(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()

	orderID, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 10000000, "chain-key-1")
	if !errors.Is(err, ErrNoAddress) {
		t.Fatalf("empty pool err = %v, want ErrNoAddress", err)
	}
	if orderID != "" {
		t.Fatalf("order id = %q, want empty on rejection", orderID)
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE idempotency_key='chain-key-1'`).Scan(&status); err != nil {
		t.Fatalf("read order: %v", err)
	}
	if status != 6 {
		t.Fatalf("order status = %d, want 6 (关闭), no address-less zombie left pending", status)
	}
}

func TestCreateChainDepositOrderRejectsIdempotencyPayloadConflict(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	if _, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TAddr1", "TAddr2"}, "batch-1"); err != nil {
		t.Fatalf("import: %v", err)
	}
	if _, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 10000000, "chain-key-1"); err != nil {
		t.Fatalf("first create: %v", err)
	}

	if _, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 20000000, "chain-key-1"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed amount err = %v, want ErrIdempotencyConflict", err)
	}
}
