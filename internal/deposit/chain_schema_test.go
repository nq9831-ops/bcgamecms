package deposit

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// setupChainSchema resets the shared deposit schema and applies every migration
// including the USDT chain tables. The advisory lock serializes against the other
// deposit and recon test packages that reset the same schema.
func setupChainSchema(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := mustPool(t, os.Getenv("TEST_DEPOSIT_DATABASE_URL"), depositDSN)
	t.Cleanup(pool.Close)
	unlock := lockDepositSchema(t, pool)
	// Register before the migration loop: a failing migration must still release
	// the advisory lock transaction, otherwise pool.Close waits on its connection.
	t.Cleanup(unlock)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS deposit CASCADE; CREATE SCHEMA deposit;"); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	for _, name := range []string{
		"001_init.sql", "002_diffs.sql", "003_channel_metadata.sql",
		"004_refunds.sql", "005_recon_indexes.sql", "007_usdt_chain.sql",
		"010_chain_readiness.sql",
	} {
		runMigration(t, pool, "../../db/deposit/migrations/"+name)
	}
	return pool
}

func requireUniqueViolation(t *testing.T, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("expected unique violation, got %v", err)
	}
}

func TestDepositAddressUniqueAcrossTenantsPerChain(t *testing.T) {
	pool := setupChainSchema(t)
	ctx := context.Background()

	if _, err := pool.Exec(ctx, `
		INSERT INTO deposit_addresses (id, tenant_id, chain, address)
		VALUES ('a1', 't1', 'trc20', 'TAddrX')`); err != nil {
		t.Fatalf("first address: %v", err)
	}
	_, err := pool.Exec(ctx, `
		INSERT INTO deposit_addresses (id, tenant_id, chain, address)
		VALUES ('a2', 't1', 'trc20', 'TAddrX')`)
	requireUniqueViolation(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO deposit_addresses (id, tenant_id, chain, address)
		VALUES ('a3', 't2', 'trc20', 'TAddrX')`)
	requireUniqueViolation(t, err)

	if _, err := pool.Exec(ctx, `
		INSERT INTO deposit_addresses (id, tenant_id, chain, address)
		VALUES ('a4', 't2', 'other-chain', 'TAddrX')`); err != nil {
		t.Fatalf("address identity is scoped to the chain: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO deposit_addresses (id, tenant_id, chain, address)
		VALUES ('a5', 't2', E' TRC20\t', E'\nTAddrX ')`); err == nil {
		t.Fatal("noncanonical database writes must not bypass uniqueness")
	}
}

func TestDepositAddressBindsOneOrder(t *testing.T) {
	pool := setupChainSchema(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('usdt_trc20', 't1', 'usdt_trc20', 'crypto', 'USDT', 1, 1000000000)`); err != nil {
		t.Fatalf("seed channel: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, currency, status, idempotency_key, expires_at)
		VALUES ('o1', 't1', 'u1', 'usdt_trc20', 1000000, 'USDT', 1, 'chain-key-1', now() + interval '15 minutes')`); err != nil {
		t.Fatalf("seed order: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO deposit_addresses (id, tenant_id, chain, address, status, order_id, assigned_at)
		VALUES ('a1', 't1', 'trc20', 'TAddr1', 2, 'o1', now())`); err != nil {
		t.Fatalf("bind first address: %v", err)
	}
	_, err := pool.Exec(ctx, `
		INSERT INTO deposit_addresses (id, tenant_id, chain, address, status, order_id, assigned_at)
		VALUES ('a2', 't1', 'trc20', 'TAddr2', 2, 'o1', now())`)
	requireUniqueViolation(t, err)
}

func TestChainTransferUniquePerTxidLogIndex(t *testing.T) {
	pool := setupChainSchema(t)
	ctx := context.Background()

	insert := func(idAddress string) error {
		_, err := pool.Exec(ctx, `
			INSERT INTO chain_transfers
				(tenant_id, chain, address, txid, log_index, block_number, contract, amount_minor, currency)
			VALUES ('t1', 'trc20', $1, 'TTx1', 0, 100, 'TContract', 1000000, 'USDT')`, idAddress)
		return err
	}
	if err := insert("TAddr1"); err != nil {
		t.Fatalf("first transfer: %v", err)
	}
	requireUniqueViolation(t, insert("TAddr1"))
}

func TestChainTransferAllowsMultipleLogsPerTxid(t *testing.T) {
	pool := setupChainSchema(t)
	ctx := context.Background()

	for _, logIndex := range []int{0, 1} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO chain_transfers
				(tenant_id, chain, address, txid, log_index, block_number, contract, amount_minor, currency)
			VALUES ('t1', 'trc20', 'TAddr1', 'TTxMulti', $1, 100, 'TContract', 1000000, 'USDT')`, logIndex); err != nil {
			t.Fatalf("log index %d: %v", logIndex, err)
		}
	}
}

func TestChainScanCursorIsPerChain(t *testing.T) {
	pool := setupChainSchema(t)
	ctx := context.Background()

	if _, err := pool.Exec(ctx, `
		INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash)
		VALUES ('t1', 'trc20', 100, 'hash-100')`); err != nil {
		t.Fatalf("first cursor: %v", err)
	}
	_, err := pool.Exec(ctx, `
		INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash)
		VALUES ('t1', 'trc20', 101, 'hash-101')`)
	requireUniqueViolation(t, err)

	if _, err := pool.Exec(ctx, `
		INSERT INTO chain_scan_cursors (tenant_id, chain, last_block, last_block_hash)
		VALUES ('t2', 'trc20', 100, 'hash-100')`); err != nil {
		t.Fatalf("another tenant must keep its own cursor: %v", err)
	}
}
