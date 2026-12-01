package deposit

import (
	"context"
	"errors"
	"sync/atomic"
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

	orderID, address, createdStatus, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 10000000, "chain-key-1")
	if err != nil {
		t.Fatalf("CreateChainDepositOrder: %v", err)
	}
	if orderID == "" || address != "TAddr1" {
		t.Fatalf("order=%q address=%q, want non-empty order and TAddr1", orderID, address)
	}
	if createdStatus != 1 {
		t.Fatalf("created status = %d, want 1 (待支付)", createdStatus)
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

	firstOrder, firstAddress, firstStatus, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 10000000, "chain-key-1")
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	// Closing a bound order does not release its address or allocate a new one.
	if _, err := s.pool.Exec(ctx, `UPDATE deposit_orders SET status=6 WHERE id=$1`, firstOrder); err != nil {
		t.Fatal(err)
	}
	s.WithCreatePolicy(&fakePolicy{err: errors.New("RG now blocks new orders")})
	secondOrder, secondAddress, secondStatus, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 10000000, "chain-key-1")
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if firstOrder != secondOrder || firstAddress != secondAddress {
		t.Fatalf("replay changed order/address: %q/%q vs %q/%q", firstOrder, firstAddress, secondOrder, secondAddress)
	}
	// The replay reports the order's true status, not the creation default.
	if firstStatus != 1 || secondStatus != 6 {
		t.Fatalf("statuses = %d/%d, want 1 (created) and 6 (replayed closed order)", firstStatus, secondStatus)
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

	if _, _, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "bank_cn_01", "CNY", 1000, "chain-key-1"); err == nil {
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

func TestCreateChainDepositOrderRollsBackWhenPoolEmpty(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	policy := &fakePolicy{}
	s.WithCreatePolicy(policy)
	create := func() (string, string, int16, error) {
		return s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 10000000, "chain-key-1")
	}
	if id, address, _, err := create(); !errors.Is(err, ErrNoAddress) || id != "" || address != "" {
		t.Fatalf("empty pool = %q/%q, %v; want ErrNoAddress with no order/address", id, address, err)
	}
	if _, err := s.ImportAddresses(ctx, "t1", ChainTRC20, []string{"TAddr1"}, "batch-1"); err != nil {
		t.Fatal(err)
	}
	denied := errors.New("RG blocked")
	policy.err = denied
	if _, _, _, err := create(); !errors.Is(err, denied) {
		t.Errorf("same-key retry after refill = %v; want RG denial", err)
	}
	var orders, bound int
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM deposit_orders), (SELECT count(order_id) FROM deposit_addresses)`).Scan(&orders, &bound); err != nil || orders != 0 || bound != 0 {
		t.Fatalf("orders=%d bound=%d, want 0/0: %v", orders, bound, err)
	}
	policy.err = nil
	if id, address, createdStatus, err := create(); err != nil || id == "" || address != "TAddr1" || createdStatus != 1 {
		t.Fatalf("allowed retry = %q/%q status %d, %v", id, address, createdStatus, err)
	}
}

func TestCreateChainDepositOrderDoesNotBindLegacyUnboundOrders(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{{"pending", 1}, {"closed", 6}} {
		t.Run(tc.name, func(t *testing.T) {
			s := setupChainDeposit(t)
			ctx := context.Background()
			id, err := s.CreateDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 1000000, "legacy")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.pool.Exec(ctx, `UPDATE deposit_orders SET status=$1 WHERE id=$2`, tc.status, id); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ImportAddresses(ctx, "t1", ChainTRC20, []string{"TAddr1"}, "batch-1"); err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 1000000, "legacy"); !errors.Is(err, ErrNoAddress) {
				t.Errorf("unbound replay = %v; want ErrNoAddress", err)
			}
			var status, bound int
			if err := s.pool.QueryRow(ctx, `SELECT status, (SELECT count(order_id) FROM deposit_addresses) FROM deposit_orders WHERE id=$1`, id).Scan(&status, &bound); err != nil || status != tc.status || bound != 0 {
				t.Fatalf("legacy status=%d bound=%d, want %d/0: %v", status, bound, tc.status, err)
			}
		})
	}
}

func TestCreateChainDepositOrderRejectsNonUSDT(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `UPDATE payment_channels SET currency='USDC' WHERE id='usdt_trc20'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImportAddresses(ctx, "t1", ChainTRC20, []string{"TAddr1"}, "batch-1"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDC", 1000000, "usdc"); err == nil {
		t.Fatal("chain deposit accepted a configured non-USDT amount")
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_orders`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rejected order left %d rows: %v", count, err)
	}
}

type countingChainPolicy struct{ calls atomic.Int32 }

func (p *countingChainPolicy) CheckDeposit(context.Context, string, string, string, int64) error {
	p.calls.Add(1)
	return nil
}

func TestCreateChainDepositOrderConcurrentSameKey(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	policy := &countingChainPolicy{}
	s.WithCreatePolicy(policy)
	if _, err := s.ImportAddresses(ctx, "t1", ChainTRC20, []string{"TAddr1"}, "batch-1"); err != nil {
		t.Fatal(err)
	}
	type result struct {
		id, address string
		err         error
	}
	const callers = 12
	start := make(chan struct{})
	results := make(chan result, callers)
	for range callers {
		go func() {
			<-start
			id, address, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 1000000, "same-key")
			results <- result{id, address, err}
		}()
	}
	close(start)
	first := <-results
	if first.err != nil || first.id == "" || first.address != "TAddr1" {
		t.Errorf("first result = %+v", first)
	}
	for range callers - 1 {
		if r := <-results; r.err != nil || r.id != first.id || r.address != first.address {
			t.Errorf("concurrent result = %+v, want %+v", r, first)
		}
	}
	var orders, bound int
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM deposit_orders), (SELECT count(order_id) FROM deposit_addresses)`).Scan(&orders, &bound); err != nil || orders != 1 || bound != 1 || policy.calls.Load() != 1 {
		t.Fatalf("orders=%d bound=%d RG checks=%d, want 1/1/1: %v", orders, bound, policy.calls.Load(), err)
	}
}

func TestCreateChainDepositOrderRejectsIdempotencyPayloadConflict(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	if _, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TAddr1", "TAddr2"}, "batch-1"); err != nil {
		t.Fatalf("import: %v", err)
	}
	if _, _, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 10000000, "chain-key-1"); err != nil {
		t.Fatalf("first create: %v", err)
	}

	if _, _, _, err := s.CreateChainDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 20000000, "chain-key-1"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed amount err = %v, want ErrIdempotencyConflict", err)
	}
}
