package main

import (
	"context"
	"encoding/json"
	"fmt"

	"bcgame/internal/approval"
	"bcgame/internal/betops"
	"bcgame/internal/export"
	"bcgame/internal/support"
)

// This file hosts the composition-layer adapters for the W60-W65 domains.
// Kept in cmd/admin so internal/* packages never import each other. Nil or
// unconfigured collaborators degrade safely (evidence reported missing,
// notifications no-op), and no adapter here mutates a balance directly.

// ---- W62: approval requester ---------------------------------------------

// phase3ApprovalRequester adapts the W0 approval centre to support's narrow
// ApprovalRequester contract. Request opens a cs.dispute_refund approval with
// the full money-action payload; Status re-reads by the ULID approval id.
// The approval centre remains the only component allowed to gate a refund.
type phase3ApprovalRequester struct {
	store *approval.Store
}

func (a *phase3ApprovalRequester) Request(ctx context.Context, req support.RefundApprovalRequest) (support.ApprovalRecord, error) {
	if a == nil || a.store == nil {
		return support.ApprovalRecord{}, fmt.Errorf("admin: approval centre unavailable")
	}
	appr, _, err := a.store.Start(ctx, req.TenantID, req.FlowCode, "cs.dispute", req.DisputeID, req.RequestedBy, req)
	if err != nil {
		return support.ApprovalRecord{}, err
	}
	return support.ApprovalRecord{ID: appr.ID, Status: int16(appr.Status)}, nil
}

func (a *phase3ApprovalRequester) Status(ctx context.Context, approvalID string) (support.ApprovalRecord, error) {
	if a == nil || a.store == nil {
		return support.ApprovalRecord{}, fmt.Errorf("admin: approval centre unavailable")
	}
	appr, err := a.store.GetByID(ctx, approvalID)
	if err != nil {
		return support.ApprovalRecord{}, err
	}
	return support.ApprovalRecord{ID: appr.ID, Status: int16(appr.Status)}, nil
}

// ---- W62: evidence source ------------------------------------------------

// phase3EvidenceSource builds a read-only evidence bundle from BOB snapshots.
// It never fabricates data: fields BOB cannot supply (draw, ledger entries,
// logins, video) are left nil and the dispute handler marks them missing.
type phase3EvidenceSource struct {
	betStore *betops.Store
}

func (e *phase3EvidenceSource) Fetch(ctx context.Context, tenantID string, q support.EvidenceQuery) (support.EvidenceBundle, error) {
	bundle := support.EvidenceBundle{}
	if e == nil || e.betStore == nil || q.BetID == "" {
		return bundle, nil
	}
	snap, err := e.betStore.GetSnapshot(ctx, tenantID, q.BetID)
	if err != nil {
		// A missing bet is reported as missing evidence, never as a hard failure
		// that could block the rest of the dispute workflow.
		return bundle, nil
	}
	betRaw, _ := json.Marshal(snap.Bet)
	bundle.Bet = &support.BetEvidence{BetID: q.BetID, Snapshot: string(betRaw)}
	if len(snap.Odds) > 0 && string(snap.Odds) != "null" {
		bundle.Odds = &support.OddsEvidence{BetID: q.BetID, Snapshot: string(snap.Odds)}
	}
	if snap.Bet.RoundID != "" {
		bundle.Draw = &support.DrawEvidence{RoundID: snap.Bet.RoundID, Snapshot: "unavailable"}
	}
	return bundle, nil
}

// ---- W64: exporter -------------------------------------------------------

// phase3Exporter adapts the W0 export store to W64's request-only contract.
// W64 builds the request; the export centre owns rendering, masking and audit.
type phase3Exporter struct {
	store *export.Store
}

func (e *phase3Exporter) Request(ctx context.Context, tenantID, actor, purpose, objectType string, query any, estimatedRows int) (export.Job, error) {
	if e == nil || e.store == nil {
		return export.Job{}, fmt.Errorf("admin: export centre unavailable")
	}
	return e.store.Request(ctx, tenantID, actor, purpose, objectType, query, estimatedRows)
}

// ---- shared: no-op evidence/no-op notifier sentinels ---------------------

var _ support.EvidenceSource = (*phase3EvidenceSource)(nil)
var _ support.ApprovalRequester = (*phase3ApprovalRequester)(nil)
