package deposit

import (
	"context"
	"errors"
	"fmt"
	"strings"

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

// ScanChain sequentially records solid USDT Transfer events for bound addresses.
// A pre-provisioned (height, hash) checkpoint is required; never infer a starting
// height from the current head. Facts and the cursor commit together per block.
// A solid chain mismatch stops scanning without attempting to undo credits or
// rewrite facts. Crediting remains on the existing ProcessCallback path.
func (s *Store) ScanChain(ctx context.Context, tenantID, chain string, source ChainSource, usdtContractHex string, maxBlocks int) (ChainScanStats, error) {
	var stats ChainScanStats
	if maxBlocks <= 0 {
		maxBlocks = 50
	}
	contract := strings.ToLower(strings.TrimSpace(usdtContractHex))
	if _, err := TronHexToBase58(contract); err != nil {
		return stats, fmt.Errorf("deposit: invalid scanner contract: %w", err)
	}

	var lastBlock int64
	var cursorHash string
	err := s.pool.QueryRow(ctx, `
		SELECT last_block, COALESCE(last_block_hash, '') FROM chain_scan_cursors
		WHERE tenant_id = $1 AND chain = $2`, tenantID, chain).Scan(&lastBlock, &cursorHash)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (lastBlock < 0 || strings.TrimSpace(cursorHash) == "")) {
		return stats, errors.New("deposit: chain scan needs a verified height and hash checkpoint")
	}
	if err != nil {
		return stats, fmt.Errorf("deposit: load chain cursor: %w", err)
	}

	head, err := source.SolidHead(ctx)
	if err != nil {
		return stats, fmt.Errorf("deposit: read solid head: %w", err)
	}
	if head < lastBlock {
		stats.Errors++
		return stats, fmt.Errorf("deposit: solid head %d is behind checkpoint %d", head, lastBlock)
	}

	for lastBlock < head && stats.Scanned < maxBlocks {
		number := lastBlock + 1
		block, err := source.BlockByNumber(ctx, number)
		if err != nil {
			stats.Errors++
			return stats, fmt.Errorf("deposit: read solid block %d: %w", number, err)
		}
		if block.Number != number || strings.TrimSpace(block.Hash) == "" || strings.TrimSpace(block.ParentHash) == "" {
			stats.Errors++
			return stats, fmt.Errorf("deposit: invalid identity for solid block %d", number)
		}
		stats.Scanned++
		if !strings.EqualFold(block.ParentHash, cursorHash) {
			stats.Reorgs++
			return stats, fmt.Errorf("deposit: solid block %d parent %q does not match checkpoint %q", number, block.ParentHash, cursorHash)
		}

		transfers, skipped, err := solidTransfers(ctx, source, block, contract)
		if err != nil {
			stats.Errors++
			return stats, err
		}
		recorded, unmatched, advanced, err := s.commitScanBlock(ctx, tenantID, chain, lastBlock, cursorHash, block, contract, transfers)
		if err != nil {
			stats.Errors++
			return stats, err
		}
		if !advanced {
			// Another worker changed the checkpoint while this block was fetched.
			// Reload on the next pass rather than publishing a stale block.
			return stats, nil
		}
		stats.Recorded += recorded
		stats.Skipped += skipped + unmatched
		lastBlock, cursorHash = block.Number, block.Hash
	}
	return stats, nil
}

func solidTransfers(ctx context.Context, source ChainSource, block ChainBlock, contract string) ([]USDSTransfer, int, error) {
	var transfers []USDSTransfer
	skipped := 0
	for _, tx := range block.Txs {
		// Calls through routers and contract creation can also emit USDT logs.
		// Never pre-filter by the callee, selector, calldata or caller address.
		switch tx.Type {
		case "TriggerSmartContract", "CreateSmartContract":
		default:
			skipped++
			continue
		}
		receipt, err := source.Receipt(ctx, tx.TxID, block.Number)
		if err != nil {
			return nil, 0, fmt.Errorf("deposit: solid receipt for tx %q at block %d: %w", tx.TxID, block.Number, err)
		}
		if !receipt.Success {
			skipped++
			continue
		}
		for index, log := range receipt.Logs {
			transfer, ok, err := decodeTransferLog(log, contract, strings.ToLower(tx.TxID), index)
			if err != nil {
				return nil, 0, fmt.Errorf("deposit: decode solid tx %q log %d: %w", tx.TxID, index, err)
			}
			if !ok {
				skipped++
				continue
			}
			transfers = append(transfers, transfer)
		}
	}
	return transfers, skipped, nil
}

func (s *Store) commitScanBlock(ctx context.Context, tenantID, chain string, lastBlock int64, cursorHash string, block ChainBlock, contract string, transfers []USDSTransfer) (recorded, unmatched int, advanced bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, 0, false, fmt.Errorf("deposit: begin solid block %d: %w", block.Number, err)
	}
	defer tx.Rollback(ctx)

	// The compare-and-set locks this checkpoint until commit. A stale worker
	// cannot publish facts or overwrite a newer checkpoint, and an insert error
	// rolls back the cursor update with the rest of the block.
	tag, err := tx.Exec(ctx, `
		UPDATE chain_scan_cursors SET last_block = $5, last_block_hash = $6, updated_at = now()
		WHERE tenant_id = $1 AND chain = $2 AND last_block = $3 AND last_block_hash = $4`,
		tenantID, chain, lastBlock, cursorHash, block.Number, block.Hash)
	if err != nil {
		return 0, 0, false, fmt.Errorf("deposit: advance chain cursor at block %d: %w", block.Number, err)
	}
	if tag.RowsAffected() == 0 {
		return 0, 0, false, nil
	}
	for _, transfer := range transfers {
		// Resolve the binding at persistence time, not from a batch snapshot
		// taken before RPC. An address is assigned once and never recycled.
		var bound bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM deposit_addresses
			WHERE tenant_id = $1 AND chain = $2 AND address = $3 AND order_id IS NOT NULL AND status <> 4)`,
			tenantID, chain, transfer.To).Scan(&bound); err != nil {
			return 0, 0, false, fmt.Errorf("deposit: resolve collection binding: %w", err)
		}
		if !bound {
			unmatched++
			continue
		}
		args := []any{tenantID, chain, transfer.To, transfer.TxID, transfer.LogIndex, block.Number, block.Hash,
			transfer.From, contract, transfer.AmountMinor}
		tag, err := tx.Exec(ctx, `
			INSERT INTO chain_transfers
				(tenant_id, chain, address, txid, log_index, block_number, block_hash,
				 from_address, contract, amount_minor, currency, confirmed, confirmed_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'USDT', true, now())
			ON CONFLICT (chain, txid, log_index) DO NOTHING`, args...)
		if err != nil {
			return 0, 0, false, fmt.Errorf("deposit: store solid tx %q log %d: %w", transfer.TxID, transfer.LogIndex, err)
		}
		if tag.RowsAffected() > 0 {
			recorded++
			continue
		}
		// Only an identical confirmed fact is an idempotent replay. Legacy or
		// conflicting facts need reconciliation rather than silent acceptance.
		var identical bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM chain_transfers
			WHERE tenant_id = $1 AND chain = $2 AND address = $3 AND txid = $4 AND log_index = $5
			  AND block_number = $6 AND block_hash = $7 AND from_address = $8
			  AND contract = $9 AND amount_minor = $10 AND currency = 'USDT' AND confirmed)`, args...).Scan(&identical); err != nil {
			return 0, 0, false, fmt.Errorf("deposit: verify replayed chain fact: %w", err)
		}
		if !identical {
			return 0, 0, false, fmt.Errorf("deposit: conflicting chain fact for tx %q log %d", transfer.TxID, transfer.LogIndex)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, false, fmt.Errorf("deposit: commit solid block %d: %w", block.Number, err)
	}
	return recorded, unmatched, true, nil
}
