// Package export implements the data-export job lifecycle: an operator requests
// an export, the request is linked to the approval centre, and the resulting job
// record carries the query scope that a later render step will consume.
package export

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"

	"bcgame/internal/approval"
)

var identifierRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// flowCode is the approval flow every export job is submitted to.
const flowCode = "export.job"

// approvalObjectType ties an approvals row back to an export_jobs row.
const approvalObjectType = "export_job"

// Status is the export job lifecycle state, mirroring export_jobs.status.
type Status int16

const (
	JobPending   Status = 1
	JobApproved  Status = 2
	JobRendering Status = 3
	JobReady     Status = 4
	JobRejected  Status = 5
	JobExpired   Status = 6
	JobConsumed  Status = 7
)

// Config configures a Store. Schema qualifies the export tables, ApprovalSchema
// the approval tables the linkage is checked against.
type Config struct {
	Schema         string
	ApprovalSchema string
	MaxRows        int
	RateLimit      int
	LinkTTL        time.Duration
	SigningKey     []byte
}

// Violation is a business-rule rejection carrying the HTTP status the admin
// layer should answer with, so callers never inspect error strings.
type Violation struct {
	Code       string
	HTTPStatus int
	Detail     string
}

func (v *Violation) Error() string { return v.Code }

func (v *Violation) Message() string {
	if v.Detail != "" {
		return v.Detail
	}
	return v.Code
}

// Job is a single export request. Query holds the operator-supplied scope as
// stored; RowCount/FileID/ExpiresAt are filled by later lifecycle stages.
type Job struct {
	ID          string          `json:"id"`
	TenantID    string          `json:"tenant_id"`
	RequestedBy string          `json:"requested_by"`
	Purpose     string          `json:"purpose"`
	ObjectType  string          `json:"object_type"`
	Query       json.RawMessage `json:"query"`
	RowCount    *int            `json:"row_count"`
	FileID      *string         `json:"file_id"`
	Status      Status          `json:"status"`
	ExpiresAt   *time.Time      `json:"expires_at"`
	CreatedAt   time.Time       `json:"created_at"`
}

// Store persists export jobs and links each one to the approval centre.
// source, masker and files are injected collaborators used by Render; they are
// nil until wired so a mis-configured render fails loudly instead of silently
// exporting empty data.
type Store struct {
	pool      *pgxpool.Pool
	cfg       Config
	approvals *approval.Store
	tables    tableNames
	source    DataSource
	masker    Masker
	files     FileStore
}

// tableNames holds the schema-qualified relations built once in NewStore so no
// caller input ever reaches the SQL text.
type tableNames struct {
	jobs      string
	approvals string
}

// NewStore validates the configuration, confirms the approval schema is the one
// the supplied approval store actually reads, and returns a ready store.
func NewStore(pool *pgxpool.Pool, cfg Config, approvals *approval.Store) (*Store, error) {
	if pool == nil {
		return nil, fmt.Errorf("export: nil pool")
	}
	if approvals == nil {
		return nil, fmt.Errorf("export: nil approval store")
	}
	if len(cfg.Schema) > 63 || !identifierRE.MatchString(cfg.Schema) {
		return nil, fmt.Errorf("export: invalid schema identifier %q", cfg.Schema)
	}
	if len(cfg.ApprovalSchema) > 63 || !identifierRE.MatchString(cfg.ApprovalSchema) {
		return nil, fmt.Errorf("export: invalid approval schema identifier %q", cfg.ApprovalSchema)
	}
	if len(cfg.SigningKey) < 32 {
		return nil, fmt.Errorf("export: signing key must be at least 32 bytes")
	}
	if cfg.MaxRows <= 0 {
		cfg.MaxRows = 50000
	}
	if cfg.RateLimit <= 0 {
		cfg.RateLimit = 10
	}
	if cfg.LinkTTL <= 0 {
		cfg.LinkTTL = 24 * time.Hour
	}
	s := &Store{
		pool:      pool,
		cfg:       cfg,
		approvals: approvals,
		tables: tableNames{
			jobs:      pgx.Identifier{cfg.Schema}.Sanitize() + ".export_jobs",
			approvals: pgx.Identifier{cfg.ApprovalSchema}.Sanitize() + ".approvals",
		},
	}
	// The linkage is only usable when the configured approval schema really is
	// the relation the approval store writes to; fail at wiring time instead of
	// silently creating jobs nobody can approve.
	var regclass *string
	if err := pool.QueryRow(context.Background(),
		`SELECT to_regclass($1)::text`, s.tables.approvals).Scan(&regclass); err != nil {
		return nil, fmt.Errorf("export: check approval schema: %w", err)
	}
	if regclass == nil {
		return nil, fmt.Errorf("export: approvals not found in schema %q", cfg.ApprovalSchema)
	}
	return s, nil
}

// Request records a pending export job and opens its approval in one step. The
// declared scope (purpose, object type, estimated rows) is handed to the
// approval centre as the approval payload so approvers see what they are
// signing off. If the approval cannot be opened the job row is removed again,
// leaving no unlinked job behind.
func (s *Store) Request(ctx context.Context, tenantID, actor, purpose, objectType string, query any, estimatedRows int) (Job, error) {
	if purpose == "" {
		return Job{}, &Violation{Code: "EXP_PURPOSE_REQUIRED", HTTPStatus: 422}
	}
	if objectType == "" || actor == "" || tenantID == "" {
		return Job{}, &Violation{Code: "EXP_PURPOSE_REQUIRED", HTTPStatus: 422, Detail: "missing actor/object_type"}
	}
	if estimatedRows > s.cfg.MaxRows {
		return Job{}, &Violation{Code: "EXP_SCOPE_TOO_LARGE", HTTPStatus: 422, Detail: "estimated rows exceed limit"}
	}
	var recent int
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s
		WHERE tenant_id=$1 AND requested_by=$2 AND created_at > now() - interval '1 minute'`, s.tables.jobs),
		tenantID, actor).Scan(&recent); err != nil {
		return Job{}, err
	}
	if recent >= s.cfg.RateLimit {
		return Job{}, &Violation{Code: "EXP_RATE_LIMITED", HTTPStatus: 429}
	}
	body, err := json.Marshal(query)
	if err != nil {
		return Job{}, fmt.Errorf("export: marshal query: %w", err)
	}
	if query == nil {
		body = []byte("{}")
	}
	job := Job{
		ID: ulid.Make().String(), TenantID: tenantID, RequestedBy: actor,
		Purpose: purpose, ObjectType: objectType, Query: body, Status: JobPending,
	}
	if _, err := s.pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (id,tenant_id,requested_by,purpose,object_type,query,status)
		VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7)`, s.tables.jobs),
		job.ID, job.TenantID, job.RequestedBy, job.Purpose, job.ObjectType, string(body), job.Status); err != nil {
		return Job{}, err
	}
	if _, _, err := s.approvals.Start(ctx, tenantID, flowCode, approvalObjectType, job.ID, actor, map[string]any{
		"purpose": purpose, "object_type": objectType, "estimated_rows": estimatedRows,
	}); err != nil {
		if _, delErr := s.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE id=$1`, s.tables.jobs), job.ID); delErr != nil {
			return Job{}, fmt.Errorf("export: approval failed (%v) and job rollback failed: %w", err, delErr)
		}
		return Job{}, err
	}
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT created_at FROM %s WHERE id=$1`, s.tables.jobs), job.ID).Scan(&job.CreatedAt); err != nil {
		return Job{}, err
	}
	return job, nil
}

// Get returns one job scoped to its tenant; a foreign or missing id surfaces
// as EXP_NOT_FOUND so the caller cannot probe other tenants' jobs.
func (s *Store) Get(ctx context.Context, tenantID, id string) (Job, error) {
	var job Job
	var query string
	err := s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT id, tenant_id, requested_by, purpose, object_type, query::text, row_count, file_id, status, expires_at, created_at
		FROM %s WHERE id=$1 AND tenant_id=$2`, s.tables.jobs), id, tenantID).
		Scan(&job.ID, &job.TenantID, &job.RequestedBy, &job.Purpose, &job.ObjectType, &query,
			&job.RowCount, &job.FileID, &job.Status, &job.ExpiresAt, &job.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, &Violation{Code: "EXP_NOT_FOUND", HTTPStatus: 404}
	}
	if err != nil {
		return Job{}, err
	}
	job.Query = json.RawMessage(query)
	return job, nil
}
