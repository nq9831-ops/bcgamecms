package deposit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ChainScanStats reports one ScanChain run.
type ChainScanStats struct {
	Scanned  int `json:"scanned"`
	Recorded int `json:"recorded"`
	Skipped  int `json:"skipped"`
	Reorgs   int `json:"reorgs"`
	Errors   int `json:"errors"`
}

// ScanChain advances the chain cursor over solidified blocks and records USDT
// transfers that land on a bound collection address. It only writes facts:
// crediting stays on the existing ProcessCallback path via TRC20Adapter.
//
// Safety rules:
//   - The first run initializes the cursor at the solid head; history is never
//     replayed, so old transfers cannot be credited retroactively.
//   - A block whose parentHash differs from the stored cursor hash is a reorg:
//     the cursor rolls back, transfers from that height are unconfirmed, and the
//     run stops. Already-credited orders are never auto-reversed.
//   - A block fetch error stops the run without advancing the cursor. Skipping
//     ahead would break the parentHash chain.
//   - A transfer is recorded only when its receipt confirms internal success.
func (s *Store) ScanChain(ctx context.Context, tenantID, chain string, source ChainSource, usdtContractHex string, maxBlocks int) (ChainScanStats, error) {
	var stats ChainScanStats
	if maxBlocks <= 0 {
		maxBlocks = 50
	}

	head, err := source.SolidHead(ctx)
	if err != nil {
		return stats, fmt.Errorf("deposit: read solid head: %w", err)
	}

	var (
		lastBlock  int64
		cursorHash string
	)
	err = s.pool.QueryRow(ctx, `
		SELECT last_block, COALESCE(last_block_hash, '') FROM chain_scan_cursors
		WHERE tenant_id = $1 AND chain = $2`, tenantID, chain).Scan(&lastBlock, &cursorHash)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO chain_scan_cursors (tenant_id, chain, last_block)
			VALUES ($1, $2, $3)
			ON CONFLICT (tenant_id, chain) DO NOTHING`, tenantID, chain, head); err != nil {
			return stats, fmt.Errorf("deposit: initialize chain cursor: %w", err)
		}
		return stats, nil
	}
	if err != nil {
		return stats, fmt.Errorf("deposit: load chain cursor: %w", err)
	}

	bound, err := s.boundCollectionAddresses(ctx, tenantID, chain)
	if err != nil {
		return stats, err
	}

	for number := lastBlock + 1; number <= head && stats.Scanned < maxBlocks; number++ {
		block, err := source.BlockByNumber(ctx, number)
		if err != nil {
			stats.Errors++
			return stats, nil
		}
		stats.Scanned++

		if cursorHash != "" && block.ParentHash != cursorHash {
			stats.Reorgs++
			if err := s.rollbackChainCursor(ctx, tenantID, chain, number-1); err != nil {
				return stats, err
			}
			return stats, nil
		}

		for _, tx := range block.Txs {
			transfer, ok, err := DecodeUSDSTransfer(tx, usdtContractHex)
			if err != nil {
				stats.Errors++
				continue
			}
			if !ok || !bound[transfer.To] {
				stats.Skipped++
				continue
			}
			success, err := source.ReceiptSuccess(ctx, transfer.TxID)
			if err != nil {
				stats.Errors++
				continue
			}
			if !success {
				stats.Skipped++
				continue
			}
			tag, err := s.pool.Exec(ctx, `
				INSERT INTO chain_transfers
					(tenant_id, chain, address, txid, log_index, block_number, block_hash,
					 from_address, contract, amount_minor, currency, confirmed, confirmed_at)
				VALUES ($1, $2, $3, $4, 0, $5, $6, $7, $8, $9, 'USDT', true, now())
				ON CONFLICT (chain, txid, log_index) DO NOTHING`,
				tenantID, chain, transfer.To, transfer.TxID, block.Number, block.Hash,
				transfer.From, usdtContractHex, transfer.AmountMinor)
			if err != nil {
				stats.Errors++
				continue
			}
			if tag.RowsAffected() > 0 {
				stats.Recorded++
			}
		}

		if _, err := s.pool.Exec(ctx, `
			UPDATE chain_scan_cursors SET last_block = $3, last_block_hash = $4, updated_at = now()
			WHERE tenant_id = $1 AND chain = $2`, tenantID, chain, block.Number, block.Hash); err != nil {
			stats.Errors++
			return stats, nil
		}
		lastBlock = block.Number
		cursorHash = block.Hash
	}
	return stats, nil
}

func (s *Store) boundCollectionAddresses(ctx context.Context, tenantID, chain string) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT address FROM deposit_addresses
		WHERE tenant_id = $1 AND chain = $2 AND order_id IS NOT NULL AND status <> 4`,
		tenantID, chain)
	if err != nil {
		return nil, fmt.Errorf("deposit: load bound addresses: %w", err)
	}
	defer rows.Close()
	bound := make(map[string]bool)
	for rows.Next() {
		var address string
		if err := rows.Scan(&address); err != nil {
			return nil, fmt.Errorf("deposit: scan bound address: %w", err)
		}
		bound[address] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("deposit: iterate bound addresses: %w", err)
	}
	return bound, nil
}

// rollbackChainCursor steps the cursor back and unconfirms everything from that
// height. Credits already posted are left alone: funds only move by appending
// entries, so a reorg after crediting is a manual diff-pool case.
func (s *Store) rollbackChainCursor(ctx context.Context, tenantID, chain string, toBlock int64) error {
	if toBlock < 0 {
		toBlock = 0
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("deposit: begin reorg rollback: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		UPDATE chain_transfers SET confirmed = false, confirmed_at = NULL
		WHERE tenant_id = $1 AND chain = $2 AND block_number > $3`, tenantID, chain, toBlock); err != nil {
		return fmt.Errorf("deposit: unconfirm reorg transfers: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE chain_scan_cursors SET last_block = $3, last_block_hash = NULL, updated_at = now()
		WHERE tenant_id = $1 AND chain = $2`, tenantID, chain, toBlock); err != nil {
		return fmt.Errorf("deposit: roll back chain cursor: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("deposit: commit reorg rollback: %w", err)
	}
	return nil
}
