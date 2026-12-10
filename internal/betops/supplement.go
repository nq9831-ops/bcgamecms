package betops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

// validSupplementReasons are the W0-registered BOB_* reason codes permitted
// for a supplement (BOB-023/024: supplier-miss / system-fault / confirmed-ticket).
// Free text is rejected.
var validSupplementReasons = map[string]bool{
	"BOB_SUPP_SUPPLIER_MISS": true,
	"BOB_SUPP_SYSTEM_FAULT":  true,
	"BOB_SUPP_TICKET":        true,
}

// nextAdjustSeq atomically increments and returns bets.adjust_seq (BOB §4.4
// hard rule 1: never compute max(seq)+1 in the application).
func (s *Store) nextAdjustSeq(ctx context.Context, tx pgx.Tx, tenantID, betID string) (int16, error) {
	var seq int16
	err := tx.QueryRow(ctx, `UPDATE bets SET adjust_seq = adjust_seq + 1
		WHERE id=$1 AND tenant_id=$2 RETURNING adjust_seq`, betID, tenantID).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, &Violation{Code: "BOB_BET_NOT_FOUND", HTTPStatus: 404}
	}
	return seq, err
}

// roundOddsSnapshot returns the authoritative odds snapshot for a (round,
// bet_type, selection) from an existing source=1 bet on that round. A
// supplement may never invent odds (BOB-023/024); if the round has no
// authoritative snapshot the request is rejected.
func (s *Store) roundOddsSnapshot(ctx context.Context, tx pgx.Tx, tenantID, roundID, betType, selection string) (json.RawMessage, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT i.odds_snapshot FROM bet_items i
		JOIN bets b ON b.id = i.bet_id
		WHERE b.tenant_id=$1 AND b.round_id=$2 AND b.source=1
		  AND i.bet_type=$3 AND i.selection=$4
		ORDER BY i.placed_at LIMIT 1`, tenantID, roundID, betType, selection).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &Violation{Code: "BOB_SUPP_NO_ODDS_SNAPSHOT", HTTPStatus: 422,
			Detail: "no authoritative odds snapshot for this round/selection"}
	}
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

// Supplement performs a manual bet backfill with a single net ledger entry
// (BOB-020~026). Money path:
//
//  1. BEGIN; insert adjustment PENDING (intent) — holds the unique claim;
//  2. COMMIT intent; ledger.Post(journal=bob-supplement:<id>) — idempotent;
//  3. BEGIN; insert source=2 bet + items, set adjustment EXECUTED,
//     journal_no and bets.last_adjust_id — COMMIT atomically.
//
// A crash between (2) and (3) is recovered by RecoverPending: the committed
// journal is the source of truth and the idempotent Post never double-charges.
func (s *Store) Supplement(ctx context.Context, req SupplementRequest) (Adjustment, error) {
	var zero Adjustment
	if s.ledger == nil {
		return zero, &Violation{Code: "BOB_LEDGER_UNAVAILABLE", HTTPStatus: 503, Detail: "ledger not configured"}
	}
	if err := s.validateSupplement(req); err != nil {
		return zero, err
	}

	// Idempotency by ticket: an executed supplement for this ticket returns the
	// original adjustment rather than creating a second bet.
	if req.TicketID != "" {
		if existing, err := s.findSupplementByTicket(ctx, req.TenantID, req.TicketID); err != nil {
			return zero, err
		} else if existing != nil {
			return *existing, nil
		}
	}

	// Phase 1: insert the intent row with adjust_seq from the atomic increment.
	adjustID := "adj-" + ulid.Make().String()
	betID := req.BetID
	if betID == "" {
		betID = "bet-" + ulid.Make().String()
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return zero, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// A fresh synthetic bet has no prior row to increment (seq 0); an
	// existing bet being reconciled gets the atomic increment. Decide by an
	// explicit EXISTS rather than matching error strings on a money path.
	var betExists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM bets WHERE id=$1 AND tenant_id=$2)`,
		betID, req.TenantID).Scan(&betExists); err != nil {
		return zero, err
	}
	var seq int16
	if betExists {
		seq, err = s.nextAdjustSeq(ctx, tx, req.TenantID, betID)
		if err != nil {
			return zero, err
		}
	}

	odds, err := s.roundOddsSnapshot(ctx, tx, req.TenantID, req.RoundID, req.BetType, req.Selection)
	if err != nil {
		return zero, err
	}

	if _, err := tx.Exec(ctx, `INSERT INTO bet_adjustments
		(id,tenant_id,bet_id,adjust_seq,type,reason_code,reason_note,diff_minor,status,requested_by,related_ticket,created_at)
		VALUES ($1,$2,$3,$4,'supplement',$5,$6,$7,$8,$9,$10,now())`,
		adjustID, req.TenantID, betID, seq, req.ReasonCode, nullableString(req.ReasonNote),
		req.AmountMinor, AdjustmentPending, req.OperatorID, nullableString(req.TicketID)); err != nil {
		return zero, fmt.Errorf("betops: supplement intent: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, err
	}

	// Phase 2: the single net ledger entry. available down, platform revenue up.
	// No Hold/frozen bucket — a supplement is not an expected bet.
	revenueID, err := s.ensureRevenueAccount(ctx, req.TenantID, req.Currency)
	if err != nil {
		return zero, err
	}
	journalNo := "bob-supplement:" + adjustID
	if _, err := s.ledger.Post(ctx, req.TenantID, journalNo, "bob_supplement", adjustID,
		req.Currency, req.OperatorID, "BOB supplement "+req.ReasonCode, []LedgerEntry{
			{AccountID: req.WalletAccountID, Bucket: 1, Direction: "D", Amount: req.AmountMinor},
			{AccountID: revenueID, Bucket: 1, Direction: "C", Amount: req.AmountMinor},
		}); err != nil {
		return zero, fmt.Errorf("betops: supplement ledger: %w", err)
	}

	// Phase 3: build the bet + items and finalize the adjustment atomically.
	tx2, err := s.pool.Begin(ctx)
	if err != nil {
		return zero, err
	}
	defer func() { _ = tx2.Rollback(ctx) }()
	if err := s.insertSupplementBet(ctx, tx2, req, betID, odds); err != nil {
		return zero, err
	}
	if _, err := tx2.Exec(ctx, `UPDATE bet_adjustments SET status=$1, journal_no=$2, executed_at=now()
		WHERE id=$3 AND tenant_id=$4`, AdjustmentExecuted, journalNo, adjustID, req.TenantID); err != nil {
		return zero, err
	}
	if _, err := tx2.Exec(ctx, `UPDATE bets SET last_adjust_id=$1 WHERE id=$2 AND tenant_id=$3`, adjustID, betID, req.TenantID); err != nil {
		return zero, err
	}
	if err := tx2.Commit(ctx); err != nil {
		return zero, err
	}

	adj, err := s.GetAdjustment(ctx, req.TenantID, adjustID)
	if err != nil {
		return zero, err
	}
	s.audit(ctx, req.TenantID, req.OperatorID, "bob.supplement", "bet", betID, nil, adj)
	return adj, nil
}

func (s *Store) validateSupplement(req SupplementRequest) error {
	if req.TenantID == "" || req.BetID == "" && req.RoundID == "" {
		return &Violation{Code: "BOB_SUPP_INVALID", HTTPStatus: 422, Detail: "tenant and bet/round are required"}
	}
	if !validSupplementReasons[req.ReasonCode] {
		return &Violation{Code: "BOB_SUPP_INVALID_REASON", HTTPStatus: 422, Detail: "invalid reason_code"}
	}
	if req.TicketID == "" {
		return &Violation{Code: "BOB_SUPP_TICKET_REQUIRED", HTTPStatus: 422, Detail: "ticket_id or case no is required"}
	}
	if req.AmountMinor <= 0 || req.AmountMinor > s.cfg.SupplementMaxMinor {
		return &Violation{Code: "BOB_SUPP_AMOUNT", HTTPStatus: 422, Detail: "amount out of range"}
	}
	if req.WalletAccountID <= 0 {
		return &Violation{Code: "BOB_SUPP_NO_WALLET", HTTPStatus: 422, Detail: "wallet_account_id is required"}
	}
	return nil
}

func (s *Store) insertSupplementBet(ctx context.Context, tx pgx.Tx, req SupplementRequest, betID string, odds json.RawMessage) error {
	// insert bet if it does not already exist (reconciliation vs fresh synthetic)
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM bets WHERE id=$1 AND tenant_id=$2)`, betID, req.TenantID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if _, err := tx.Exec(ctx, `INSERT INTO bets
			(id,tenant_id,user_id,round_id,game_id,table_id,currency,total_stake_minor,odds_snapshot,status,source,device_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,2,2,NULL)`,
			betID, req.TenantID, req.UserID, req.RoundID, req.GameID, req.TableID,
			req.Currency, req.AmountMinor, string(odds)); err != nil {
			return fmt.Errorf("betops: insert supplement bet: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO bet_items
		(bet_id,item_no,placed_at,bet_type,selection,stake_minor,odds_snapshot,status)
		VALUES ($1,1,now(),$2,$3,$4,$5,1)
		ON CONFLICT (bet_id,item_no,placed_at) DO NOTHING`,
		betID, req.BetType, req.Selection, req.AmountMinor, string(odds)); err != nil {
		return fmt.Errorf("betops: insert supplement bet item: %w", err)
	}
	return nil
}

func (s *Store) ensureRevenueAccount(ctx context.Context, tenantID, currency string) (int64, error) {
	// The PLATFORM_REVENUE account is created on demand through the ledger's
	// own helper at merge time; here we resolve it from the ledger pool via the
	// injected poster only for the user side. For the revenue side we require a
	// configured account id via a typed hook.
	if s.revenueAccount == nil {
		return 0, &Violation{Code: "BOB_REVENUE_UNAVAILABLE", HTTPStatus: 503, Detail: "revenue account resolver not configured"}
	}
	return s.revenueAccount(ctx, tenantID, currency)
}

func (s *Store) findSupplementByTicket(ctx context.Context, tenantID, ticket string) (*Adjustment, error) {
	var a Adjustment
	err := s.pool.QueryRow(ctx, `SELECT id,tenant_id,bet_id,adjust_seq,type,reason_code,
		COALESCE(reason_note,''),diff_minor,journal_no,status,requested_by,related_ticket,created_at,executed_at
		FROM bet_adjustments WHERE tenant_id=$1 AND related_ticket=$2 AND type='supplement' AND status=$3
		ORDER BY created_at DESC LIMIT 1`, tenantID, ticket, AdjustmentExecuted).
		Scan(&a.ID, &a.TenantID, &a.BetID, &a.AdjustSeq, &a.Type, &a.ReasonCode, &a.ReasonNote,
			&a.DiffMinor, &a.JournalNo, &a.Status, &a.RequestedBy, &a.RelatedTicket, &a.CreatedAt, &a.ExecutedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// GetAdjustment returns one adjustment by id.
func (s *Store) GetAdjustment(ctx context.Context, tenantID, id string) (Adjustment, error) {
	var a Adjustment
	err := s.pool.QueryRow(ctx, `SELECT id,tenant_id,bet_id,adjust_seq,type,reason_code,
		COALESCE(reason_note,''),before_amount,after_amount,diff_minor,journal_no,status,requested_by,
		approved_at,related_ticket,created_at,executed_at
		FROM bet_adjustments WHERE id=$1 AND tenant_id=$2`, id, tenantID).
		Scan(&a.ID, &a.TenantID, &a.BetID, &a.AdjustSeq, &a.Type, &a.ReasonCode, &a.ReasonNote,
			&a.BeforeAmount, &a.AfterAmount, &a.DiffMinor, &a.JournalNo, &a.Status, &a.RequestedBy,
			&a.ApprovedAt, &a.RelatedTicket, &a.CreatedAt, &a.ExecutedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, &Violation{Code: "BOB_ADJ_NOT_FOUND", HTTPStatus: 404}
	}
	return a, err
}

// ListPendingAdjustments surfaces adjustments stuck in PENDING (the crash
// window between the ledger post and the final state commit). The real ledger
// is the source of truth via JournalExists; recovery is intentionally a
// reconciliation *report*, not an auto-finalize, so no money is ever moved by
// a heuristic. The operator decides per row whether to retry or reverse.
func (s *Store) ListPendingAdjustments(ctx context.Context, tenantID string) ([]Adjustment, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,tenant_id,bet_id,adjust_seq,type,reason_code,
		COALESCE(reason_note,''),before_amount,after_amount,diff_minor,journal_no,status,requested_by,
		approved_at,related_ticket,created_at,executed_at FROM bet_adjustments
		WHERE tenant_id=$1 AND status=$2 ORDER BY created_at`, tenantID, AdjustmentPending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Adjustment
	for rows.Next() {
		var a Adjustment
		if err := rows.Scan(&a.ID, &a.TenantID, &a.BetID, &a.AdjustSeq, &a.Type, &a.ReasonCode, &a.ReasonNote,
			&a.BeforeAmount, &a.AfterAmount, &a.DiffMinor, &a.JournalNo, &a.Status, &a.RequestedBy,
			&a.ApprovedAt, &a.RelatedTicket, &a.CreatedAt, &a.ExecutedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if out == nil {
		out = []Adjustment{}
	}
	return out, rows.Err()
}

func nullableString(v string) any {
	if v == "" {
		return nil
	}
	return v
}
