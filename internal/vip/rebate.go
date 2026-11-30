package vip

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5"
)

const (
	// basisPoints converts a basis-point rate into a fraction of 10,000.
	basisPoints         = 10_000
	RebatePending int16 = 1
	RebateSettled int16 = 2
)

// RebateRecord is an immutable per-bet rebate snapshot with settlement state.
type RebateRecord struct {
	BetID       string
	UserID      string
	Currency    string
	JournalNo   string
	StakeMinor  int64
	RateBP      int16
	AmountMinor int64
	Status      int16
}

// CalculateRebate applies a basis-point rate to a settled stake using floor.
func CalculateRebate(stakeMinor int64, rateBP int16) (int64, error) {
	if stakeMinor <= 0 {
		return 0, errors.New("vip: stake must be positive")
	}
	if rateBP < 0 || rateBP > basisPoints {
		return 0, errors.New("vip: rebate rate must be between 0 and 10000 bp")
	}
	amount := new(big.Int).Mul(big.NewInt(stakeMinor), big.NewInt(int64(rateBP)))
	amount.Quo(amount, big.NewInt(basisPoints))
	return amount.Int64(), nil
}

// Rebate snapshots the member's current rate and credits a settled bet once.
// betID must be the globally unique game bets.id used by rebate:<betID>.
// An optional currency must match the member currency.
func (s *Store) Rebate(ctx context.Context, lg *ledger.Store, userID string, stakeMinor int64, betID string, currencies ...string) (RebateRecord, error) {
	if userID == "" || betID == "" {
		return RebateRecord{}, errors.New("vip: user id and bet id are required")
	}
	if stakeMinor <= 0 {
		return RebateRecord{}, errors.New("vip: stake must be positive")
	}
	if len(currencies) > 1 {
		return RebateRecord{}, errors.New("vip: at most one rebate currency is allowed")
	}
	if len(currencies) == 1 {
		if err := validateVIPCurrency(currencies[0]); err != nil {
			return RebateRecord{}, err
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RebateRecord{}, fmt.Errorf("vip: begin rebate: %w", err)
	}
	defer tx.Rollback(ctx)

	var currency string
	var rateBP int16
	var amountMinor int64
	if err := tx.QueryRow(ctx, `
		SELECT m.currency, t.rebate_bp
		FROM vip_members m JOIN vip_tiers t ON t.tenant_id=m.tenant_id AND t.level=m.level
		WHERE m.tenant_id=$1 AND m.user_id=$2 FOR UPDATE OF m`, s.tenantID, userID).
		Scan(&currency, &rateBP); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RebateRecord{}, errors.New("vip: member is not enrolled")
		}
		return RebateRecord{}, fmt.Errorf("vip: load member rate: %w", err)
	}
	amountMinor, err = CalculateRebate(stakeMinor, rateBP)
	if err != nil {
		return RebateRecord{}, err
	}
	if len(currencies) == 1 && currencies[0] != currency {
		return RebateRecord{}, errors.New("vip: bet currency does not match member currency")
	}
	journalNo := "rebate:" + betID
	if _, err := tx.Exec(ctx, `
		INSERT INTO rebate_records
			(tenant_id,bet_id,user_id,currency,stake_minor,rate_bp,amount_minor,journal_no)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (tenant_id,bet_id) DO NOTHING`,
		s.tenantID, betID, userID, currency, stakeMinor, rateBP, amountMinor, journalNo); err != nil {
		return RebateRecord{}, fmt.Errorf("vip: insert rebate record: %w", err)
	}

	record, err := scanRebate(tx.QueryRow(ctx, `
		SELECT bet_id,user_id,currency,journal_no,stake_minor,rate_bp,amount_minor,status
		FROM rebate_records WHERE tenant_id=$1 AND bet_id=$2 FOR UPDATE`, s.tenantID, betID))
	if err != nil {
		return RebateRecord{}, fmt.Errorf("vip: lock rebate record: %w", err)
	}
	if record.UserID != userID || record.Currency != currency || record.StakeMinor != stakeMinor {
		return RebateRecord{}, errors.New("vip: bet id already used with different rebate inputs")
	}
	if record.Status == RebateSettled {
		if err := tx.Commit(ctx); err != nil {
			return RebateRecord{}, fmt.Errorf("vip: commit rebate replay: %w", err)
		}
		return record, nil
	}
	if record.Status != RebatePending {
		return RebateRecord{}, errors.New("vip: rebate is not pending")
	}

	if err := tx.Commit(ctx); err != nil {
		return RebateRecord{}, fmt.Errorf("vip: commit rebate claim: %w", err)
	}
	settleTx, err := s.pool.Begin(ctx)
	if err != nil {
		return RebateRecord{}, fmt.Errorf("vip: begin rebate settlement: %w", err)
	}
	defer settleTx.Rollback(ctx)
	record, err = scanRebate(settleTx.QueryRow(ctx, `
		SELECT bet_id,user_id,currency,journal_no,stake_minor,rate_bp,amount_minor,status
		FROM rebate_records WHERE tenant_id=$1 AND bet_id=$2 FOR UPDATE`, s.tenantID, betID))
	if err != nil {
		return RebateRecord{}, fmt.Errorf("vip: lock rebate settlement: %w", err)
	}
	if record.Status == RebateSettled {
		if err := settleTx.Commit(ctx); err != nil {
			return RebateRecord{}, fmt.Errorf("vip: commit rebate settlement replay: %w", err)
		}
		return record, nil
	}
	if record.Status != RebatePending {
		return RebateRecord{}, errors.New("vip: rebate is not pending")
	}

	if record.AmountMinor > 0 {
		exists, err := lg.JournalExists(ctx, journalNo)
		if err != nil {
			return RebateRecord{}, fmt.Errorf("vip: check rebate journal: %w", err)
		}
		if !exists {
			walletID, err := lg.CreateAccount(ctx, s.tenantID, userID, record.Currency)
			if err != nil {
				return RebateRecord{}, fmt.Errorf("vip: create rebate wallet: %w", err)
			}
			platformID, err := lg.EnsurePlatformAccount(ctx, s.tenantID, "PLATFORM_REVENUE", record.Currency)
			if err != nil {
				return RebateRecord{}, fmt.Errorf("vip: ensure rebate revenue account: %w", err)
			}
			_, err = lg.Post(ctx, ledger.PostParams{
				TenantID:     s.tenantID,
				JournalNo:    journalNo,
				BizType:      "rebate",
				BizRef:       betID,
				Currency:     record.Currency,
				OperatorType: 1,
				OperatorID:   "system",
				Entries: []ledger.Entry{
					{AccountID: platformID, Bucket: 1, Direction: "D", Amount: record.AmountMinor},
					{AccountID: walletID, Bucket: 1, Direction: "C", Amount: record.AmountMinor},
				},
			})
			if err != nil {
				exists, checkErr := lg.JournalExists(ctx, journalNo)
				if checkErr != nil || !exists {
					return RebateRecord{}, fmt.Errorf("vip: post rebate: %v; journal check: %v", err, checkErr)
				}
			}
		}
	}

	record, err = scanRebate(settleTx.QueryRow(ctx, `
		UPDATE rebate_records SET status=$3,journal_no=$4,updated_at=now()
		WHERE tenant_id=$1 AND bet_id=$2 AND status=$5
		RETURNING bet_id,user_id,currency,journal_no,stake_minor,rate_bp,amount_minor,status`,
		s.tenantID, betID, RebateSettled, journalNo, RebatePending))
	if err != nil {
		return RebateRecord{}, fmt.Errorf("vip: settle rebate record: %w", err)
	}
	if err := settleTx.Commit(ctx); err != nil {
		return RebateRecord{}, fmt.Errorf("vip: commit rebate settlement: %w", err)
	}
	return record, nil
}

func scanRebate(row pgx.Row) (RebateRecord, error) {
	var record RebateRecord
	err := row.Scan(&record.BetID, &record.UserID, &record.Currency, &record.JournalNo,
		&record.StakeMinor, &record.RateBP, &record.AmountMinor, &record.Status)
	return record, err
}
