package deposit

import (
	"context"
	"testing"
)

func setupAddressPool(t *testing.T) *Store {
	t.Helper()
	return NewStore(setupChainSchema(t))
}

func TestImportAddressesStoresFreeAddresses(t *testing.T) {
	s := setupAddressPool(t)
	ctx := context.Background()

	imported, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TAddr1", "TAddr2"}, "batch-1")
	if err != nil {
		t.Fatalf("ImportAddresses: %v", err)
	}
	if imported != 2 {
		t.Fatalf("imported = %d, want 2", imported)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT address, status, order_id, source_ref FROM deposit_addresses
		WHERE tenant_id = 't1' ORDER BY address`)
	if err != nil {
		t.Fatalf("query addresses: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var address, sourceRef string
		var status int16
		var orderID *string
		if err := rows.Scan(&address, &status, &orderID, &sourceRef); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if status != 1 || orderID != nil || sourceRef != "batch-1" {
			t.Fatalf("address %s stored as status=%d order=%v ref=%q, want free/unbound/batch-1", address, status, orderID, sourceRef)
		}
		got = append(got, address)
	}
	if len(got) != 2 || got[0] != "TAddr1" || got[1] != "TAddr2" {
		t.Fatalf("stored addresses = %v", got)
	}
}

func TestImportAddressesSkipsDuplicates(t *testing.T) {
	s := setupAddressPool(t)
	ctx := context.Background()

	if _, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TAddr1", "TAddr2"}, "batch-1"); err != nil {
		t.Fatalf("first import: %v", err)
	}
	imported, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TAddr1", "TAddr2", "TAddr3"}, "batch-2")
	if err != nil {
		t.Fatalf("second import must not fail on duplicates: %v", err)
	}
	if imported != 1 {
		t.Fatalf("imported = %d, want 1 (only the new address)", imported)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_addresses WHERE tenant_id='t1'`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 3 {
		t.Fatalf("row count = %d, want 3", count)
	}
}

func TestImportAddressesNormalizesNetworkWithoutFoldingAddressCase(t *testing.T) {
	s := setupAddressPool(t)
	ctx := context.Background()
	if n, err := s.ImportAddresses(ctx, "t1", " TRC20\t", []string{"\tTAddr1 "}, "original"); err != nil || n != 1 {
		t.Fatalf("first import = %d, %v", n, err)
	}
	if n, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TAddr1", "Taddr1"}, "replay"); err != nil || n != 1 {
		t.Fatalf("reimport = %d, %v; only the case-distinct address is new", n, err)
	}
	var source string
	if err := s.pool.QueryRow(ctx, `SELECT source_ref FROM deposit_addresses WHERE chain='trc20' AND address='TAddr1'`).Scan(&source); err != nil || source != "original" {
		t.Fatalf("canonical address source = %q, %v; want original", source, err)
	}
}

func TestImportAddressesRejectsWholeBatchOnCrossTenantConflict(t *testing.T) {
	s := setupAddressPool(t)
	ctx := context.Background()
	if _, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TShared"}, "batch-1"); err != nil {
		t.Fatalf("tenant t1 import: %v", err)
	}
	if n, err := s.ImportAddresses(ctx, "t2", " TRC20 ", []string{"TNew", " TShared "}, "batch-2"); err == nil || n != 0 {
		t.Fatalf("cross-tenant batch = %d, %v; want zero and error", n, err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_addresses WHERE tenant_id='t2'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("cross-tenant batch left %d rows: %v", count, err)
	}
}

func TestImportAddressesConcurrentTenantsHaveOneOwner(t *testing.T) {
	s := setupAddressPool(t)
	ctx := context.Background()
	type result struct {
		n   int
		err error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for i, tenant := range []string{"t1", "t2"} {
		addresses := [][]string{{"TAddr1", "TAddr2"}, {"TAddr2", "TAddr1"}}[i]
		go func() {
			<-start
			n, err := s.ImportAddresses(ctx, tenant, "trc20", addresses, "batch")
			results <- result{n, err}
		}()
	}
	close(start)
	winners := 0
	for range 2 {
		r := <-results
		if r.n == 2 && r.err == nil {
			winners++
		} else if r.n != 0 || r.err == nil {
			t.Errorf("unexpected concurrent import: %+v", r)
		}
	}
	var count, owners int
	if err := s.pool.QueryRow(ctx, `SELECT count(*), count(DISTINCT tenant_id) FROM deposit_addresses`).Scan(&count, &owners); err != nil || count != 2 || owners != 1 || winners != 1 {
		t.Fatalf("rows=%d owners=%d winners=%d, want 2/1/1: %v", count, owners, winners, err)
	}
}

func TestImportAddressesRejectsBlankChainOrAddress(t *testing.T) {
	s := setupAddressPool(t)
	ctx := context.Background()

	if _, err := s.ImportAddresses(ctx, "t1", "  ", []string{"TAddr1"}, "batch-1"); err == nil {
		t.Fatal("blank chain must be rejected")
	}
	if _, err := s.ImportAddresses(ctx, "t1", "trc20", []string{"TAddr1", "   "}, "batch-1"); err == nil {
		t.Fatal("blank address must be rejected")
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_addresses`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatalf("rejected import stored %d rows, want 0", count)
	}
}
