package support

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Evidence kinds are fixed so a chain can be compared against a complete
// contract. Video is always required and always marked missing until a real
// supplier is integrated; nothing is synthesised in its place.
const (
	EvidenceBet    = "bet_snapshot"
	EvidenceOdds   = "odds"
	EvidenceDraw   = "draw_result"
	EvidenceLedger = "ledger_entries"
	EvidenceLogin  = "login_ip"
	EvidenceVideo  = "video_index"
)

const (
	EvidencePresent = "present"
	EvidenceMissing = "missing"
)

var requiredEvidence = []string{
	EvidenceBet, EvidenceOdds, EvidenceDraw, EvidenceLedger, EvidenceLogin, EvidenceVideo,
}

// EvidenceSource is a read-only adapter supplied by the composition layer.
// It may wrap betops.GetSnapshot, draw/ledger/login queries; support never
// imports those packages directly.
type EvidenceSource interface {
	Fetch(ctx context.Context, tenantID string, q EvidenceQuery) (EvidenceBundle, error)
}

// EvidenceQuery scopes every cross-domain read to one tenant and one incident.
type EvidenceQuery struct {
	UserID    string
	BetID     string
	RoundID   string
	From      time.Time
	To        time.Time
	DisputeID string
}

// EvidenceBundle holds read-only snapshots. Nil pointers and empty slices are
// reported as missing rather than invented.
type EvidenceBundle struct {
	Bet    *BetEvidence
	Odds   *OddsEvidence
	Draw   *DrawEvidence
	Ledger []LedgerEvidence
	Logins []LoginEvidence
}

type BetEvidence struct {
	BetID    string `json:"bet_id"`
	Snapshot string `json:"snapshot"`
}

type OddsEvidence struct {
	BetID    string `json:"bet_id"`
	Snapshot string `json:"snapshot"`
}

type DrawEvidence struct {
	RoundID  string `json:"round_id"`
	Snapshot string `json:"snapshot"`
}

type LedgerEvidence struct {
	EntryID     string `json:"entry_id"`
	AmountMinor int64  `json:"amount_minor"`
}

type LoginEvidence struct {
	IP       string    `json:"ip"`
	LoggedAt time.Time `json:"logged_at,omitempty"`
}

// EvidenceChain is the persisted completeness report for one dispute.
type EvidenceChain struct {
	DisputeID    string         `json:"dispute_id"`
	TenantID     string         `json:"tenant_id"`
	Items        []EvidenceItem `json:"items"`
	Required     []string       `json:"required"`
	Missing      []string       `json:"missing"`
	Complete     bool           `json:"complete"`
	Completeness float64        `json:"completeness"`
	CollectedAt  time.Time      `json:"collected_at"`
}

type EvidenceItem struct {
	Kind    string          `json:"kind"`
	Status  string          `json:"status"`
	Source  string          `json:"source,omitempty"`
	Note    string          `json:"note,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// ApprovalAuditSink writes approval lifecycle events to admin_audit_logs and
// optionally fans out an in-app message. It satisfies approval.AuditSink at
// wiring time without making the approval package depend on notify.
// AuditSink is defined in dispute.go with the approval event type.

// NewApprovalAuditSink validates the target schema identifier. The audit table
// belongs to the report/admin schema in production, so it is injected rather
// than assumed to live in the support schema.
func NewApprovalAuditSink(pool *pgxpool.Pool, schema string, notifier notifySender) (*ApprovalAuditSink, error) {
	if pool == nil {
		return nil, errors.New("support: nil pool")
	}
	if !validSchemaIdentifier(schema) {
		return nil, fmt.Errorf("support: invalid schema identifier %q", schema)
	}
	return &ApprovalAuditSink{
		pool:     pool,
		table:    pgx.Identifier{schema, "admin_audit_logs"}.Sanitize(),
		notifier: notifier,
	}, nil
}

// CollectEvidence gathers every available source, marks every gap explicitly
// and persists the resulting chain. Cross-domain failures degrade to missing
// items; they never abort intake or fabricate data.
func (d *DisputeStore) CollectEvidence(ctx context.Context, tenantID, disputeID string) (EvidenceChain, error) {
	var userID, relatedID, category string
	var incidentAt time.Time
	err := d.pool.QueryRow(ctx, `SELECT user_id, coalesce(related_id,''), category, incident_at
		FROM `+d.table("cs_disputes")+` WHERE id=$1 AND tenant_id=$2`, disputeID, tenantID).Scan(
		&userID, &relatedID, &category, &incidentAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return EvidenceChain{}, ErrDisputeNotFound
	}
	if err != nil {
		return EvidenceChain{}, fmt.Errorf("support: load dispute for evidence: %w", err)
	}
	query := EvidenceQuery{
		UserID: userID, BetID: relatedID, RoundID: relatedID,
		From: incidentAt.Add(-24 * time.Hour), To: incidentAt.Add(24 * time.Hour),
		DisputeID: disputeID,
	}
	var bundle EvidenceBundle
	if d.deps.Evidence != nil {
		bundle, err = d.deps.Evidence.Fetch(ctx, tenantID, query)
		if err != nil {
			bundle = EvidenceBundle{}
		}
	}
	items := make([]EvidenceItem, 0, len(requiredEvidence))
	add := func(kind, status, source, note, payload string) {
		items = append(items, EvidenceItem{
			Kind: kind, Status: status, Source: source, Note: note,
			Payload: jsonPayload(payload),
		})
	}
	if bundle.Bet != nil {
		add(EvidenceBet, EvidencePresent, "betops", "", bundle.Bet.Snapshot)
	} else {
		add(EvidenceBet, EvidenceMissing, "betops", "BOB 注单详情缺失", "")
	}
	if bundle.Odds != nil {
		add(EvidenceOdds, EvidencePresent, "betops", "", bundle.Odds.Snapshot)
	} else {
		add(EvidenceOdds, EvidenceMissing, "betops", "赔率快照缺失", "")
	}
	if bundle.Draw != nil {
		add(EvidenceDraw, EvidencePresent, "draw", "", bundle.Draw.Snapshot)
	} else {
		add(EvidenceDraw, EvidenceMissing, "draw", "开奖记录未提供", "")
	}
	if len(bundle.Ledger) > 0 {
		raw, _ := json.Marshal(bundle.Ledger)
		add(EvidenceLedger, EvidencePresent, "ledger", "", string(raw))
	} else {
		add(EvidenceLedger, EvidenceMissing, "ledger", "账本分录未提供", "")
	}
	if len(bundle.Logins) > 0 {
		raw, _ := json.Marshal(bundle.Logins)
		add(EvidenceLogin, EvidencePresent, "auth", "", string(raw))
	} else {
		add(EvidenceLogin, EvidenceMissing, "auth", "登录/IP 记录未提供", "")
	}
	// No real video supplier is configured in this deployment. Record the gap
	// explicitly instead of generating a placeholder that could be mistaken
	// for evidence.
	add(EvidenceVideo, EvidenceMissing, "video", "录像索引缺失：未配置真实供应商，未生成伪造证据", "")

	chain := EvidenceChain{
		DisputeID: disputeID, TenantID: tenantID, Items: items,
		Required:    append([]string(nil), requiredEvidence...),
		CollectedAt: time.Now().UTC(),
	}
	present := 0
	for _, item := range items {
		if item.Status == EvidencePresent {
			present++
			continue
		}
		chain.Missing = append(chain.Missing, item.Kind)
	}
	chain.Completeness = float64(present) / float64(len(requiredEvidence))
	chain.Complete = len(chain.Missing) == 0
	for _, item := range items {
		_, err := d.pool.Exec(ctx, `INSERT INTO `+d.table("cs_dispute_evidence")+`
			(tenant_id, dispute_id, kind, status, source, note, payload, collected_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb,$8)
			ON CONFLICT (tenant_id, dispute_id, kind) DO UPDATE SET
				status=EXCLUDED.status, source=EXCLUDED.source, note=EXCLUDED.note,
				payload=EXCLUDED.payload, collected_at=EXCLUDED.collected_at`,
			tenantID, disputeID, item.Kind, item.Status, item.Source, item.Note,
			string(item.Payload), chain.CollectedAt)
		if err != nil {
			return EvidenceChain{}, fmt.Errorf("support: persist evidence: %w", err)
		}
	}
	meta, _ := json.Marshal(map[string]any{"completeness": chain.Completeness, "missing": chain.Missing})
	if _, err := d.pool.Exec(ctx, `INSERT INTO `+d.table("cs_dispute_events")+`
		(tenant_id, dispute_id, event_type, actor_id, note, meta)
		VALUES ($1,$2,'evidence_collected',$3,$4,$5::jsonb)`,
		tenantID, disputeID, "system", fmt.Sprintf("证据完整度 %.2f", chain.Completeness), string(meta)); err != nil {
		return EvidenceChain{}, fmt.Errorf("support: record evidence event: %w", err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE `+d.table("cs_disputes")+`
		SET status=$1, updated_at=$2 WHERE id=$3 AND tenant_id=$4 AND status=$5`,
		DisputeStatusEvidence, chain.CollectedAt, disputeID, tenantID, DisputeStatusReceived); err != nil {
		return EvidenceChain{}, fmt.Errorf("support: mark evidence collected: %w", err)
	}
	return chain, nil
}

func jsonPayload(raw string) json.RawMessage {
	if raw == "" {
		return json.RawMessage(`{}`)
	}
	if json.Valid([]byte(raw)) {
		return json.RawMessage(raw)
	}
	return json.RawMessage(`{}`)
}
