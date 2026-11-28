package agent

import (
	"context"
	"errors"
	"fmt"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
)

// SettleCommission pays a pending commission once and heals an already committed journal.
func (s *Store) SettleCommission(ctx context.Context, lg *ledger.Store, recordID string) (CommissionRecord, error) {
	if recordID == "" {
		return CommissionRecord{}, errors.New("agent: commission record id is required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CommissionRecord{}, fmt.Errorf("agent: begin settlement: %w", err)
	}
	defer tx.Rollback(ctx)

	record, err := scanCommissionRecord(tx.QueryRow(ctx, `
		SELECT id, agent_id, period, currency, basis, rate_bp, status, base_minor,
		       carry_in_minor, carry_out_minor, amount_minor, COALESCE(journal_no, '')
		FROM commission_records WHERE tenant_id=$1 AND id=$2 FOR UPDATE`,
		s.tenantID, recordID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CommissionRecord{}, errors.New("agent: commission record not found")
		}
		return CommissionRecord{}, fmt.Errorf("agent: lock commission record: %w", err)
	}
	if record.Status == StatusSettled {
		if err := tx.Commit(ctx); err != nil {
			return CommissionRecord{}, fmt.Errorf("agent: commit settled commission: %w", err)
		}
		return record, nil
	}
	if record.Status != StatusPending {
		return CommissionRecord{}, errors.New("agent: commission record is not pending")
	}

	journalNo := "commission:" + record.ID
	if record.JournalNo != "" && record.JournalNo != journalNo {
		return CommissionRecord{}, errors.New("agent: commission journal number mismatch")
	}
	if record.AmountMinor > 0 {
		posted, err := lg.JournalExists(ctx, journalNo)
		if err != nil {
			return CommissionRecord{}, fmt.Errorf("agent: check commission journal: %w", err)
		}
		if !posted {
			walletID, err := lg.CreateAccount(ctx, s.tenantID, record.AgentID, record.Currency)
			if err != nil {
				return CommissionRecord{}, fmt.Errorf("agent: create commission wallet: %w", err)
			}
			platformID, err := lg.EnsurePlatformAccount(ctx, s.tenantID, "PLATFORM_REVENUE", record.Currency)
			if err != nil {
				return CommissionRecord{}, fmt.Errorf("agent: ensure commission platform account: %w", err)
			}
			_, err = lg.Post(ctx, ledger.PostParams{
				TenantID:     s.tenantID,
				JournalNo:    journalNo,
				BizType:      "commission",
				BizRef:       record.ID,
				Currency:     record.Currency,
				OperatorType: 1,
				OperatorID:   "system",
				Entries: []ledger.Entry{
					{AccountID: platformID, Bucket: 1, Direction: "D", Amount: record.AmountMinor},
					{AccountID: walletID, Bucket: 1, Direction: "C", Amount: record.AmountMinor},
				},
			})
			if err != nil {
				committed, checkErr := lg.JournalExists(ctx, journalNo)
				if checkErr != nil {
					return CommissionRecord{}, fmt.Errorf("agent: post commission: %v (journal state unknown: %v)", err, checkErr)
				}
				if !committed {
					return CommissionRecord{}, fmt.Errorf("agent: post commission: %w", err)
				}
			}
		}
	}

	tag, err := tx.Exec(ctx, `
		UPDATE commission_records SET status=$2, journal_no=$3, updated_at=now()
		WHERE tenant_id=$1 AND id=$4 AND status=$5`,
		s.tenantID, StatusSettled, journalNo, record.ID, StatusPending)
	if err != nil {
		return CommissionRecord{}, fmt.Errorf("agent: mark commission settled: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return CommissionRecord{}, errors.New("agent: commission state changed during settlement")
	}
	if err := tx.Commit(ctx); err != nil {
		return CommissionRecord{}, fmt.Errorf("agent: commit settlement: %w", err)
	}
	record.Status = StatusSettled
	record.JournalNo = journalNo
	return record, nil
}
