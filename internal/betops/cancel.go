package betops

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

var validCancelReasons = map[string]bool{
	"BOB_CANCEL_SYSTEM_FAULT": true,
	"BOB_CANCEL_ROUND_VOID":   true,
	"BOB_CANCEL_TICKET":       true,
}
var validVoidReasons = map[string]bool{
	"BOB_VOID_DUPLICATE":  true,
	"BOB_VOID_ODDS_WRONG": true,
	"BOB_VOID_TICKET":     true,
}

type adjustKind struct {
	typ       AdjustmentType
	reasons   map[string]bool
	journalFn func(string) string
	verb      string
}

var (
	cancelKind = adjustKind{AdjustCancel, validCancelReasons,
		func(id string) string { return "bob-cancel:" + id }, "cancel"}
	voidKind = adjustKind{AdjustVoid, validVoidReasons,
		func(id string) string { return "bob-void:" + id }, "void"}
)

// cancelOrVoid implements BOB-030~032. Only status=2 (accepted/unsettled) bets
// may be cancelled or voided; settled bets must go through recalc (W57).
// Money is refunded from the frozen bucket back to available via one ledger
// journal. The adjustment row and bets.last_adjust_id commit in one tx.
func (s *Store) cancelOrVoid(ctx context.Context, req CancelRequest, kind adjustKind) (Adjustment, error) {
	var zero Adjustment
	if s.ledger == nil {
		return zero, &Violation{Code: "BOB_LEDGER_UNAVAILABLE", HTTPStatus: 503, Detail: "ledger not configured"}
	}
	if req.TenantID == "" || req.BetID == "" {
		return zero, &Violation{Code: "BOB_ADJ_INVALID", HTTPStatus: 422, Detail: "tenant and bet are required"}
	}
	if !kind.reasons[req.ReasonCode] {
		return zero, &Violation{Code: "BOB_ADJ_INVALID_REASON", HTTPStatus: 422, Detail: "invalid reason_code"}
	}
	if req.WalletAccountID <= 0 || req.StakeMinor <= 0 {
		return zero, &Violation{Code: "BOB_ADJ_INVALID", HTTPStatus: 422, Detail: "wallet and stake are required"}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return zero, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var status int16
	var currency string
	if err := tx.QueryRow(ctx, `SELECT status, currency FROM bets WHERE id=$1 AND tenant_id=$2 FOR UPDATE`,
		req.BetID, req.TenantID).Scan(&status, &currency); errors.Is(err, pgx.ErrNoRows) {
		return zero, &Violation{Code: "BOB_BET_NOT_FOUND", HTTPStatus: 404}
	} else if err != nil {
		return zero, err
	}
	if status != 2 {
		return zero, &Violation{Code: "BOB_BET_STATE_INVALID", HTTPStatus: 409,
			Detail: "only accepted/unsettled bets can be " + kind.verb + "; settled bets require recalc"}
	}

	seq, err := s.nextAdjustSeq(ctx, tx, req.TenantID, req.BetID)
	if err != nil {
		return zero, err
	}
	adjustID := "adj-" + ulid.Make().String()
	journalNo := kind.journalFn(adjustID)

	// Intent row PENDING inside the same tx as the status lock.
	if _, err := tx.Exec(ctx, `INSERT INTO bet_adjustments
		(id,tenant_id,bet_id,adjust_seq,type,reason_code,reason_note,diff_minor,status,requested_by,related_ticket,created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,now())`,
		adjustID, req.TenantID, req.BetID, seq, kind.typ, req.ReasonCode, nullableString(req.ReasonNote),
		-req.StakeMinor, AdjustmentPending, req.OperatorID, nullableString(req.TicketID)); err != nil {
		return zero, fmt.Errorf("betops: %s intent: %w", kind.verb, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, err
	}

	// Refund: frozen down, available up (reverse of the bet's stake freeze).
	if _, err := s.ledger.Post(ctx, req.TenantID, journalNo, "bob_"+kind.verb, adjustID,
		currency, req.OperatorID, "BOB "+kind.verb+" "+req.ReasonCode, []LedgerEntry{
			{AccountID: req.WalletAccountID, Bucket: 2, Direction: "D", Amount: req.StakeMinor},
			{AccountID: req.WalletAccountID, Bucket: 1, Direction: "C", Amount: req.StakeMinor},
		}); err != nil {
		return zero, fmt.Errorf("betops: %s ledger: %w", kind.verb, err)
	}

	// Finalize: status=5 (cancelled) / 6 (voided via reversed), journal, last_adjust_id.
	finalStatus := int16(5)
	if kind.typ == AdjustVoid {
		finalStatus = 6
	}
	tx2, err := s.pool.Begin(ctx)
	if err != nil {
		return zero, err
	}
	defer func() { _ = tx2.Rollback(ctx) }()
	if _, err := tx2.Exec(ctx, `UPDATE bet_adjustments SET status=$1, journal_no=$2, executed_at=now() WHERE id=$3`,
		AdjustmentExecuted, journalNo, adjustID); err != nil {
		return zero, err
	}
	if _, err := tx2.Exec(ctx, `UPDATE bets SET status=$1, last_adjust_id=$2 WHERE id=$3 AND tenant_id=$4`,
		finalStatus, adjustID, req.BetID, req.TenantID); err != nil {
		return zero, err
	}
	if err := tx2.Commit(ctx); err != nil {
		return zero, err
	}

	adj, err := s.GetAdjustment(ctx, req.TenantID, adjustID)
	if err != nil {
		return zero, err
	}
	s.audit(ctx, req.TenantID, req.OperatorID, "bob."+kind.verb, "bet", req.BetID, status, finalStatus)
	// BOB-034: notify the user with the reason; failure degrades to in-app mail.
	s.notifyUser(ctx, req.TenantID, req.UserID, "BOB_"+strings.ToUpper(kind.verb),
		"注单处理通知", "您的注单 "+req.BetID+" 已"+kind.verb+"，原因："+req.ReasonCode)
	return adj, nil
}

// CancelBet cancels an accepted, unsettled bet (BOB-030/031).
func (s *Store) CancelBet(ctx context.Context, req CancelRequest) (Adjustment, error) {
	return s.cancelOrVoid(ctx, req, cancelKind)
}

// VoidBet voids a duplicate/wrong-odds bet (BOB-032).
func (s *Store) VoidBet(ctx context.Context, req CancelRequest) (Adjustment, error) {
	return s.cancelOrVoid(ctx, req, voidKind)
}

// BatchCancel cancels many bets with per-item rollback (BOB-033): a failure on
// one item is recorded and the other items still succeed; each item is itself
// atomic. Requires an approver (主管审批) recorded on the request.
func (s *Store) BatchCancel(ctx context.Context, batch BatchCancelRequest) (BatchCancelResult, error) {
	var result BatchCancelResult
	if batch.ApprovedBy == "" {
		return result, &Violation{Code: "BOB_BATCH_APPROVAL_REQUIRED", HTTPStatus: 422,
			Detail: "supervisor approval required"}
	}
	for _, item := range batch.Items {
		item.OperatorID = batch.OperatorID
		if item.TenantID == "" {
			item.TenantID = batch.TenantID
		}
		adj, err := s.CancelBet(ctx, item)
		if err != nil {
			var v *Violation
			code := "INTERNAL"
			if errors.As(err, &v) {
				code = v.Code
			}
			result.Failed = append(result.Failed, BatchItemError{BetID: item.BetID, Code: code})
			continue
		}
		result.Succeeded = append(result.Succeeded, adj)
	}
	return result, nil
}

func (s *Store) notifyUser(ctx context.Context, tenantID, userID, topic, subject, body string) {
	if s.notifier == nil || userID == "" {
		return
	}
	_ = s.notifier.Notify(ctx, tenantID, userID, topic, subject, body)
}
