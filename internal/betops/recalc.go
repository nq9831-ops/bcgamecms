package betops

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

var validRecalcReasons = map[string]bool{
	"BOB_RECALC_ODDS_WRONG":   true,
	"BOB_RECALC_RULE_VERSION": true,
	"BOB_RECALC_DRAW_CORRECT": true,
	"BOB_RECALC_PROVIDER":     true,
}

// Recalc recomputes one settled bet against a corrected payout (BOB-040~045).
// Hard rules:
//   - a valid reason is mandatory;
//   - if the result is unchanged, NO adjustment is created (idempotency);
//   - only a DIFF journal is posted — original journal/entries are untouched;
//   - a shortfall (追回不足) is parked in the reconciliation diff pool.
func (s *Store) Recalc(ctx context.Context, req RecalcRequest) (RecalcResult, error) {
	var out RecalcResult
	if s.ledger == nil {
		return out, &Violation{Code: "BOB_LEDGER_UNAVAILABLE", HTTPStatus: 503, Detail: "ledger not configured"}
	}
	if req.TenantID == "" || req.BetID == "" {
		return out, &Violation{Code: "BOB_RECALC_INVALID", HTTPStatus: 422, Detail: "tenant and bet are required"}
	}
	if !validRecalcReasons[req.ReasonCode] {
		return out, &Violation{Code: "BOB_RECALC_INVALID_REASON", HTTPStatus: 422, Detail: "invalid reason_code"}
	}
	if req.RuleVersion == "" {
		return out, &Violation{Code: "BOB_RECALC_RULE_REQUIRED", HTTPStatus: 422, Detail: "rule_version is required"}
	}
	if req.CorrectedPayoutMinor < 0 {
		return out, &Violation{Code: "BOB_RECALC_INVALID", HTTPStatus: 422, Detail: "payout must be >= 0"}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Load the settled bet and its original payout, locked.
	var status int16
	var oldPayout *int64
	var currency string
	if err := tx.QueryRow(ctx, `SELECT b.status, b.total_payout_minor, b.currency
		FROM bets b WHERE b.id=$1 AND b.tenant_id=$2 FOR UPDATE`, req.BetID, req.TenantID).
		Scan(&status, &oldPayout, &currency); errors.Is(err, pgx.ErrNoRows) {
		return out, &Violation{Code: "BOB_BET_NOT_FOUND", HTTPStatus: 404}
	} else if err != nil {
		return out, err
	}
	if status != 4 {
		return out, &Violation{Code: "BOB_BET_NOT_SETTLED", HTTPStatus: 409, Detail: "recalc requires a settled bet"}
	}
	old := int64(0)
	if oldPayout != nil {
		old = *oldPayout
	}
	out.BetID, out.OldPayout, out.NewPayout = req.BetID, old, req.CorrectedPayoutMinor

	// Result identical to original payout → no adjustment at all (BOB-042/043
	// idempotency: "结果一致不生成调整"). No journal, no adjustment row.
	if req.CorrectedPayoutMinor == old {
		out.NoChange = true
		return out, nil
	}

	// Idempotency: same bet already adjusted for this reason+version+result →
	// no new adjustment. Guard on an existing recalc adjustment with matching
	// diff and reason_note (rule_version encoded there).
	var existing string
	err = tx.QueryRow(ctx, `SELECT id FROM bet_adjustments
		WHERE tenant_id=$1 AND bet_id=$2 AND type='recalc' AND reason_code=$3
		  AND diff_minor=$4 AND COALESCE(reason_note,'')=$5
		ORDER BY created_at DESC LIMIT 1`,
		req.TenantID, req.BetID, req.ReasonCode, req.CorrectedPayoutMinor-old, req.RuleVersion).Scan(&existing)
	if err == nil {
		out.NoChange = true
		out.AdjustmentID = existing
		return out, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}

	seq, err := s.nextAdjustSeq(ctx, tx, req.TenantID, req.BetID)
	if err != nil {
		return out, err
	}
	diff := req.CorrectedPayoutMinor - old
	adjustID := "adj-" + ulid.Make().String()
	out.AdjustmentID = adjustID
	out.Diff = diff

	// Record the intent PENDING with before/after amounts, in the same tx as
	// the seq increment. reason_note carries the rule_version for idempotency.
	if _, err := tx.Exec(ctx, `INSERT INTO bet_adjustments
		(id,tenant_id,bet_id,adjust_seq,type,reason_code,reason_note,before_amount,after_amount,diff_minor,status,requested_by,created_at)
		VALUES ($1,$2,$3,$4,'recalc',$5,$6,$7,$8,$9,$10,$11,now())`,
		adjustID, req.TenantID, req.BetID, seq, req.ReasonCode, req.RuleVersion,
		old, req.CorrectedPayoutMinor, diff, AdjustmentPending, req.OperatorID); err != nil {
		return out, fmt.Errorf("betops: recalc intent: %w", err)
	}
	// last_adjust_id + rule_version updated atomically with the intent.
	if _, err := tx.Exec(ctx, `UPDATE bets SET last_adjust_id=$1, rule_version=$2 WHERE id=$3 AND tenant_id=$4`,
		adjustID, req.RuleVersion, req.BetID, req.TenantID); err != nil {
		return out, err
	}
	if err := tx.Commit(ctx); err != nil {
		return out, err
	}

	// Post the DIFF only. Positive diff → credit player extra; negative →
	// recover from player (available D). Never touch the original journal.
	journalNo := "bob-recalc:" + adjustID
	if diff != 0 {
		if req.WalletAccountID <= 0 {
			return out, &Violation{Code: "BOB_RECALC_NO_WALLET", HTTPStatus: 422, Detail: "wallet account missing for diff"}
		}
		revID, err := s.ensureRevenueAccount(ctx, req.TenantID, currency)
		if err != nil {
			return out, err
		}
		dir, revDir := "C", "D" // payout shortfall: player credited, revenue debited
		if diff < 0 {
			dir, revDir = "D", "C" // recovery: player debited, revenue credited
		}
		amount := diff
		if amount < 0 {
			amount = -amount
		}
		if _, err := s.ledger.Post(ctx, req.TenantID, journalNo, "bob_recalc", adjustID,
			currency, req.OperatorID, "BOB recalc "+req.ReasonCode, []LedgerEntry{
				{AccountID: req.WalletAccountID, Bucket: 1, Direction: dir, Amount: amount},
				{AccountID: revID, Bucket: 1, Direction: revDir, Amount: amount},
			}); err != nil {
			return out, fmt.Errorf("betops: recalc ledger: %w", err)
		}
	} else {
		// No money movement; still mark the intent executed below.
		journalNo = ""
	}

	// Finalize the adjustment. A shortfall (payout reduction larger than the
	// player's available balance) is parked via the diff sink. Here we assume
	// the ledger accepted the D entry; recovery shortfalls are surfaced by the
	// ledger layer. We record a diff-pool row when corrected < 0 and the sink
	// is configured for the operator to reconcile.
	if diff < 0 && s.diffSink != nil {
		if err := s.diffSink.OpenDiff(ctx, req.TenantID, "bob_recalc", adjustID, currency, -diff,
			"recalc recovery "+req.ReasonCode); err != nil {
			return out, fmt.Errorf("betops: recalc diff sink: %w", err)
		}
		out.Shorted = true
	}

	tx2, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx2.Rollback(ctx) }()
	if _, err := tx2.Exec(ctx, `UPDATE bet_adjustments SET status=$1, journal_no=$2, executed_at=now() WHERE id=$3`,
		AdjustmentExecuted, nullableString(journalNo), adjustID); err != nil {
		return out, err
	}
	if err := tx2.Commit(ctx); err != nil {
		return out, err
	}

	before := map[string]any{"payout": old, "rule_version": ""}
	after := map[string]any{"payout": req.CorrectedPayoutMinor, "rule_version": req.RuleVersion}
	s.audit(ctx, req.TenantID, req.OperatorID, "bob.recalc", "bet", req.BetID, before, after)
	return out, nil
}

// StartBatchRecalc creates or resumes a bounded batch recalc job (BOB-045).
// The progress cursor is persisted so an interrupted run resumes from the
// last processed bet; SetCancel flags it for graceful stop.
func (s *Store) StartBatchRecalc(ctx context.Context, batch BatchRecalcRequest) (BatchRecalcProgress, error) {
	if batch.TenantID == "" || batch.RoundID == "" || batch.BatchID == "" {
		return BatchRecalcProgress{}, &Violation{Code: "BOB_BATCH_INVALID", HTTPStatus: 422, Detail: "tenant, round and batch_id are required"}
	}
	if !validRecalcReasons[batch.ReasonCode] {
		return BatchRecalcProgress{}, &Violation{Code: "BOB_RECALC_INVALID_REASON", HTTPStatus: 422, Detail: "invalid reason_code"}
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO recalc_batch_progress (batch_id,tenant_id,round_id,reason_code,rule_version)
		VALUES ($1,$2,$3,$4,$5) ON CONFLICT (batch_id) DO NOTHING`,
		batch.BatchID, batch.TenantID, batch.RoundID, batch.ReasonCode, batch.RuleVersion)
	if err != nil {
		return BatchRecalcProgress{}, err
	}
	return s.getBatchProgress(ctx, batch.TenantID, batch.BatchID)
}

// RunBatchChunk processes up to Config.RecalcBatchSize settled bets of a
// round from the persisted cursor. Each bet uses the single-bet Recalc path
// (idempotent), so a crash mid-chunk simply reprocesses from the last saved
// cursor — no bet is double-adjusted. Returns progress after the chunk.
func (s *Store) RunBatchChunk(ctx context.Context, tenantID, batchID string) (BatchRecalcProgress, int, error) {
	prog, err := s.getBatchProgress(ctx, tenantID, batchID)
	if err != nil {
		return prog, 0, err
	}
	if prog.Done || prog.Canceled {
		return prog, 0, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT id FROM bets
		WHERE tenant_id=$1 AND round_id=$2 AND status=4 AND id>$3
		ORDER BY id LIMIT $4`, tenantID, prog.RoundID, prog.LastBetID, s.cfg.RecalcBatchSize)
	if err != nil {
		return prog, 0, err
	}
	var betIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return prog, 0, err
		}
		betIDs = append(betIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return prog, 0, err
	}
	if len(betIDs) == 0 {
		_, err = s.pool.Exec(ctx, `UPDATE recalc_batch_progress SET done=true, updated_at=now() WHERE batch_id=$1 AND tenant_id=$2`, batchID, tenantID)
		if err != nil {
			return prog, 0, err
		}
		prog.Done = true
		return prog, 0, nil
	}
	processed := 0
	for _, id := range betIDs {
		// Each bet's corrected payout is provided by the operator's rules engine
		// at merge time via a resolver. For the frozen skeleton we use the
		// injected CorrectedPayout resolver; nil means skip (no authoritative
		// corrected value).
		payout, ok, err := s.correctedPayout(ctx, tenantID, id, prog.RoundID)
		if err != nil {
			return prog, processed, err
		}
		if ok {
			_, err = s.Recalc(ctx, RecalcRequest{
				TenantID: tenantID, BetID: id, ReasonCode: prog.ReasonCode,
				RuleVersion: prog.RuleVersion, CorrectedPayoutMinor: payout,
				OperatorID: "batch:" + batchID,
			})
			if err != nil {
				return prog, processed, err
			}
		}
		processed++
		last := id
		if _, err := s.pool.Exec(ctx, `UPDATE recalc_batch_progress
			SET last_bet_id=$1, processed=processed+$2, updated_at=now()
			WHERE batch_id=$3 AND tenant_id=$4`, last, 1, batchID, tenantID); err != nil {
			return prog, processed, err
		}
	}
	final, err := s.getBatchProgress(ctx, tenantID, batchID)
	return final, processed, err
}

// SetBatchCancel flags a batch for graceful stop after the current chunk.
func (s *Store) SetBatchCancel(ctx context.Context, tenantID, batchID string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE recalc_batch_progress SET canceled=true, updated_at=now()
		WHERE batch_id=$1 AND tenant_id=$2 AND done=false`, batchID, tenantID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return &Violation{Code: "BOB_BATCH_NOT_FOUND", HTTPStatus: 404}
	}
	return nil
}

func (s *Store) getBatchProgress(ctx context.Context, tenantID, batchID string) (BatchRecalcProgress, error) {
	var p BatchRecalcProgress
	var updated string
	err := s.pool.QueryRow(ctx, `SELECT batch_id,tenant_id,round_id,reason_code,rule_version,last_bet_id,processed,canceled,done,updated_at::text
		FROM recalc_batch_progress WHERE batch_id=$1 AND tenant_id=$2`, batchID, tenantID).
		Scan(&p.BatchID, &p.TenantID, &p.RoundID, &p.ReasonCode, &p.RuleVersion, &p.LastBetID,
			&p.Processed, &p.Canceled, &p.Done, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, &Violation{Code: "BOB_BATCH_NOT_FOUND", HTTPStatus: 404}
	}
	p.UpdatedAt = updated
	return p, err
}

// correctedPayout is injected at merge time from the rules engine. A nil
// resolver means no authoritative corrected value is available, so the batch
// skips the bet rather than guessing (money safety default).
func (s *Store) correctedPayout(ctx context.Context, tenantID, betID, roundID string) (int64, bool, error) {
	if s.correctedResolver == nil {
		return 0, false, nil
	}
	return s.correctedResolver(ctx, tenantID, betID, roundID)
}
