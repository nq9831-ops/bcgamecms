package deposit

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestAllocateAddressBindsFreeAddress(t *testing.T) {
	s := setupAddressPool(t)
	ctx := context.Background()
	if _, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TAddr1", "TAddr2"}, "batch-1"); err != nil {
		t.Fatalf("import: %v", err)
	}

	address, err := s.AllocateAddress(ctx, "t1", "trc20", "o1")
	if err != nil {
		t.Fatalf("AllocateAddress: %v", err)
	}
	if address != "TAddr1" && address != "TAddr2" {
		t.Fatalf("allocated %q, want one of the imported addresses", address)
	}

	var status int16
	var orderID string
	var assignedAtIsNull bool
	if err := s.pool.QueryRow(ctx, `
		SELECT status, order_id, assigned_at IS NULL FROM deposit_addresses
		WHERE tenant_id='t1' AND address=$1`, address).Scan(&status, &orderID, &assignedAtIsNull); err != nil {
		t.Fatalf("read bound address: %v", err)
	}
	if status != 2 || orderID != "o1" || assignedAtIsNull {
		t.Fatalf("bound row status=%d order=%q assigned_at_null=%v, want 2/o1/false", status, orderID, assignedAtIsNull)
	}
	var free int
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM deposit_addresses WHERE tenant_id='t1' AND status=1 AND order_id IS NULL`).Scan(&free); err != nil {
		t.Fatalf("count free: %v", err)
	}
	if free != 1 {
		t.Fatalf("free addresses = %d, want 1", free)
	}
}

func TestAllocateAddressIsIdempotentPerOrder(t *testing.T) {
	s := setupAddressPool(t)
	ctx := context.Background()
	if _, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TAddr1", "TAddr2"}, "batch-1"); err != nil {
		t.Fatalf("import: %v", err)
	}

	first, err := s.AllocateAddress(ctx, "t1", "trc20", "o1")
	if err != nil {
		t.Fatalf("first allocate: %v", err)
	}
	second, err := s.AllocateAddress(ctx, "t1", "trc20", "o1")
	if err != nil {
		t.Fatalf("second allocate: %v", err)
	}
	if first != second {
		t.Fatalf("same order got different addresses: %q vs %q", first, second)
	}
	var bound int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_addresses WHERE order_id IS NOT NULL`).Scan(&bound); err != nil {
		t.Fatalf("count bound: %v", err)
	}
	if bound != 1 {
		t.Fatalf("bound addresses = %d, want 1", bound)
	}
}

func TestAllocateAddressReturnsErrNoAddressWhenPoolEmpty(t *testing.T) {
	s := setupAddressPool(t)
	ctx := context.Background()

	if _, err := s.AllocateAddress(ctx, "t1", "trc20", "o1"); !errors.Is(err, ErrNoAddress) {
		t.Fatalf("empty pool err = %v, want ErrNoAddress", err)
	}
}

func TestAllocateAddressSkipsDisabledAddresses(t *testing.T) {
	s := setupAddressPool(t)
	ctx := context.Background()
	if _, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TAddr1"}, "batch-1"); err != nil {
		t.Fatalf("import: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE deposit_addresses SET status=4 WHERE address='TAddr1'`); err != nil {
		t.Fatalf("disable address: %v", err)
	}

	if _, err := s.AllocateAddress(ctx, "t1", "trc20", "o1"); !errors.Is(err, ErrNoAddress) {
		t.Fatalf("disabled pool err = %v, want ErrNoAddress", err)
	}
}

func TestAllocateAddressIsolatesTenants(t *testing.T) {
	s := setupAddressPool(t)
	ctx := context.Background()
	if _, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TAddr1"}, "batch-1"); err != nil {
		t.Fatalf("import: %v", err)
	}

	if _, err := s.AllocateAddress(ctx, "t2", "trc20", "o1"); !errors.Is(err, ErrNoAddress) {
		t.Fatalf("other tenant err = %v, want ErrNoAddress", err)
	}
	var status int16
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposit_addresses WHERE tenant_id='t1'`).Scan(&status); err != nil {
		t.Fatalf("read t1 address: %v", err)
	}
	if status != 1 {
		t.Fatalf("t1 address status = %d, want still free (1)", status)
	}
}

func TestAllocateAddressOnlyBindsSelectedNetwork(t *testing.T) {
	s := setupAddressPool(t)
	ctx := context.Background()
	for _, chain := range []string{"trc20", "other-chain"} {
		if _, err := s.ImportAddresses(ctx, "t1", chain, []string{"TAddr1"}, "batch-1"); err != nil {
			t.Fatal(err)
		}
	}
	if address, err := s.AllocateAddress(ctx, "t1", " TRC20 ", "o1"); err != nil || address != "TAddr1" {
		t.Fatalf("allocation = %q, %v", address, err)
	}
	var free bool
	if err := s.pool.QueryRow(ctx, `SELECT status=1 AND order_id IS NULL FROM deposit_addresses WHERE chain='other-chain'`).Scan(&free); err != nil || !free {
		t.Fatalf("other network free = %t, %v", free, err)
	}
}

func TestAllocateAddressDoesNotBindClosedOrder(t *testing.T) {
	s := setupChainDeposit(t)
	ctx := context.Background()
	id, err := s.CreateDepositOrder(ctx, "t1", "u1", "usdt_trc20", "USDT", 1000000, "closed")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE deposit_orders SET status=6 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImportAddresses(ctx, "t1", ChainTRC20, []string{"TAddr1"}, "batch-1"); err != nil {
		t.Fatal(err)
	}
	if address, err := s.AllocateAddress(ctx, "t1", ChainTRC20, id); !errors.Is(err, ErrNoAddress) || address != "" {
		t.Fatalf("closed allocation = %q, %v; want ErrNoAddress", address, err)
	}
}

func TestAllocateAddressConcurrentNeverDoubleBinds(t *testing.T) {
	s := setupAddressPool(t)
	ctx := context.Background()
	const poolSize = 5
	const callers = 20
	addresses := make([]string, poolSize)
	for i := range addresses {
		addresses[i] = "TAddr" + string(rune('A'+i))
	}
	if _, err := s.ImportAddresses(ctx, "t1", "trc20", addresses, "batch-1"); err != nil {
		t.Fatalf("import: %v", err)
	}

	var (
		mu      sync.Mutex
		granted []string
		empty   int
		wg      sync.WaitGroup
	)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(orderID string) {
			defer wg.Done()
			address, err := s.AllocateAddress(ctx, "t1", "trc20", orderID)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				granted = append(granted, address)
			case errors.Is(err, ErrNoAddress):
				empty++
			default:
				t.Errorf("allocate %s: unexpected error %v", orderID, err)
			}
		}("order-" + string(rune('a'+i)))
	}
	wg.Wait()

	if len(granted) != poolSize {
		t.Fatalf("granted %d addresses, want exactly %d", len(granted), poolSize)
	}
	if empty != callers-poolSize {
		t.Fatalf("ErrNoAddress count = %d, want %d", empty, callers-poolSize)
	}
	seen := make(map[string]bool, len(granted))
	for _, address := range granted {
		if seen[address] {
			t.Fatalf("address %q bound to more than one order", address)
		}
		seen[address] = true
	}
}
