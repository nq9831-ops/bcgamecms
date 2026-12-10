package support

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

const appealColumns = `id, tenant_id, dispute_id, user_id, reason, status, reviewer_id, review_note, created_at, reviewed_at`

func scanAppeal(row rowScanner) (Appeal, error) {
	var item Appeal
	var reviewer, note *string
	err := row.Scan(&item.ID, &item.TenantID, &item.DisputeID, &item.UserID, &item.Reason,
		&item.Status, &reviewer, &note, &item.CreatedAt, &item.ReviewedAt)
	item.ReviewerID, item.ReviewNote = stringValue(reviewer), stringValue(note)
	return item, err
}

// RequestAppeal allows exactly one appeal per dispute. Any second filing,
// including one after review, is rejected by the server.
func (d *DisputeStore) RequestAppeal(ctx context.Context, req DisputeAppealRequest) (Appeal, error) {
	if req.TenantID == "" || req.DisputeID == "" || req.UserID == "" || strings.TrimSpace(req.Reason) == "" {
		return Appeal{}, fmt.Errorf("%w: tenant, dispute, user and reason are required", ErrDisputeInvalid)
	}
	dispute, err := d.get(ctx, req.TenantID, req.DisputeID)
	if err != nil {
		return Appeal{}, err
	}
	var count int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM `+d.table("cs_dispute_appeals")+`
		WHERE tenant_id=$1 AND dispute_id=$2`, req.TenantID, req.DisputeID).Scan(&count); err != nil {
		return Appeal{}, fmt.Errorf("support: count appeals: %w", err)
	}
	if count > 0 {
		return Appeal{}, ErrSecondAppeal
	}
	if dispute.Status != DisputeStatusDecided && dispute.Status != DisputeStatusReviewed {
		return Appeal{}, fmt.Errorf("%w: only a decided dispute can be appealed", ErrDisputeInvalid)
	}
	now := time.Now().UTC()
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Appeal{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	appeal, err := scanAppeal(tx.QueryRow(ctx, `INSERT INTO `+d.table("cs_dispute_appeals")+`
		(`+appealColumns+`) VALUES ($1,$2,$3,$4,$5,$6,NULL,NULL,$7,NULL) RETURNING `+appealColumns,
		ulid.Make().String(), req.TenantID, req.DisputeID, req.UserID, req.Reason, AppealPending, now))
	if err != nil {
		return Appeal{}, fmt.Errorf("support: insert appeal: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE `+d.table("cs_disputes")+`
		SET status=$1, updated_at=$2 WHERE id=$3 AND tenant_id=$4`,
		DisputeStatusAppealed, now, req.DisputeID, req.TenantID); err != nil {
		return Appeal{}, fmt.Errorf("support: mark appealed: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO `+d.table("ticket_events")+`
		(tenant_id, ticket_id, event_type, actor_type, actor_id, visibility, content)
		VALUES ($1,$2,'dispute_appeal_filed',3,$3,1,$4)`,
		req.TenantID, dispute.TicketID, req.UserID, req.Reason); err != nil {
		return Appeal{}, fmt.Errorf("support: record appeal event: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO `+d.table("cs_dispute_events")+`
		(tenant_id, dispute_id, event_type, actor_id, note) VALUES ($1,$2,'appeal_filed',$3,$4)`,
		req.TenantID, req.DisputeID, req.UserID, req.Reason); err != nil {
		return Appeal{}, fmt.Errorf("support: record appeal: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Appeal{}, err
	}
	return appeal, nil
}

// ReviewAppeal is reserved for a supervisor or compliance reviewer who is
// not the original handler. Upholding a ruling requires an explanation.
func (d *DisputeStore) ReviewAppeal(ctx context.Context, req AppealReviewRequest) (Appeal, error) {
	if req.TenantID == "" || req.AppealID == "" || req.ReviewerID == "" {
		return Appeal{}, fmt.Errorf("%w: tenant, appeal and reviewer are required", ErrDisputeInvalid)
	}
	var status int16
	var disputeID, userID, reason string
	var reviewedAt *time.Time
	err := d.pool.QueryRow(ctx, `SELECT a.status, a.dispute_id, a.user_id, a.reason, a.reviewed_at
		FROM `+d.table("cs_dispute_appeals")+` a WHERE a.id=$1 AND a.tenant_id=$2`,
		req.AppealID, req.TenantID).Scan(&status, &disputeID, &userID, &reason, &reviewedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Appeal{}, ErrAppealNotFound
	}
	if err != nil {
		return Appeal{}, fmt.Errorf("support: load appeal: %w", err)
	}
	if status != AppealPending || reviewedAt != nil {
		return Appeal{}, ErrAppealAlreadyReviewed
	}
	dispute, err := d.get(ctx, req.TenantID, disputeID)
	if err != nil {
		return Appeal{}, err
	}
	if req.ReviewerID == dispute.CreatedBy || req.ReviewerID == userID {
		return Appeal{}, ErrAppealReviewer
	}
	var outcome int16
	switch req.Outcome {
	case AppealOutcomeUpheld:
		if strings.TrimSpace(req.Note) == "" {
			return Appeal{}, ErrAppealNoteRequired
		}
		outcome = AppealUpheld
	case AppealOutcomeOverturned:
		outcome = AppealOverturned
	default:
		return Appeal{}, fmt.Errorf("%w: unknown appeal outcome", ErrDisputeInvalid)
	}
	now := time.Now().UTC()
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Appeal{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	reviewed, err := scanAppeal(tx.QueryRow(ctx, `UPDATE `+d.table("cs_dispute_appeals")+`
		SET status=$1, reviewer_id=$2, review_note=$3, reviewed_at=$4
		WHERE id=$5 AND tenant_id=$6 AND status=$7 RETURNING `+appealColumns,
		outcome, req.ReviewerID, req.Note, now, req.AppealID, req.TenantID, AppealPending))
	if err != nil {
		return Appeal{}, fmt.Errorf("support: record appeal review: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE `+d.table("cs_disputes")+`
		SET status=$1, updated_at=$2 WHERE id=$3 AND tenant_id=$4`,
		DisputeStatusReviewed, now, disputeID, req.TenantID); err != nil {
		return Appeal{}, fmt.Errorf("support: mark reviewed: %w", err)
	}
	verb := "维持原判"
	if outcome == AppealOverturned {
		verb = "改判"
	}
	body := fmt.Sprintf("申诉复核: %s; 说明: %s", verb, req.Note)
	if _, err := tx.Exec(ctx, `INSERT INTO `+d.table("ticket_messages")+`
		(ticket_id, sender_type, sender_id, body, is_internal) VALUES ($1,2,$2,$3,true)`,
		dispute.TicketID, req.ReviewerID, body); err != nil {
		return Appeal{}, fmt.Errorf("support: write appeal review to ticket: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO `+d.table("ticket_events")+`
		(tenant_id, ticket_id, event_type, actor_type, actor_id, visibility, content)
		VALUES ($1,$2,'dispute_appeal_reviewed',2,$3,1,$4)`,
		req.TenantID, dispute.TicketID, req.ReviewerID, body); err != nil {
		return Appeal{}, fmt.Errorf("support: record appeal review event: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO `+d.table("cs_dispute_events")+`
		(tenant_id, dispute_id, event_type, actor_id, note) VALUES ($1,$2,'appeal_reviewed',$3,$4)`,
		req.TenantID, disputeID, req.ReviewerID, body); err != nil {
		return Appeal{}, fmt.Errorf("support: record appeal review: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Appeal{}, err
	}
	return reviewed, nil
}

func (d *DisputeStore) handleAppeal(w http.ResponseWriter, r *http.Request) {
	var req DisputeAppealRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	req.DisputeID = r.PathValue("id")
	appeal, err := d.RequestAppeal(r.Context(), req)
	if err != nil {
		writeDisputeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, appeal)
}

func (d *DisputeStore) handleAppealReview(w http.ResponseWriter, r *http.Request) {
	var req AppealReviewRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	req.AppealID = r.PathValue("appeal_id")
	appeal, err := d.ReviewAppeal(r.Context(), req)
	if err != nil {
		writeDisputeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, appeal)
}
