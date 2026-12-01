package deposit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Heartbeat service identifiers for the cross-process readiness gate. The
// scanner (scheduler chainScan) records HeartbeatScan after a clean pass and
// the settlement sweep records HeartbeatSweep after a chain-healthy round; the
// gateway requires both to be fresh before it issues a collection address.
const (
	HeartbeatScan  = "scan"
	HeartbeatSweep = "sweep"
)

// ChainReadyReasonReady is returned by ChainReady when every gate passed.
const ChainReadyReasonReady = "ready"

// ErrHeartbeatService is returned for a service name outside the registry.
var ErrHeartbeatService = errors.New("deposit: unknown chain heartbeat service")

// RecordChainHeartbeat upserts the tenant's last successful round for one
// service. Writers call it only after a fully healthy pass; a failed write must
// be surfaced by the caller (it means the next gate check will go stale).
// The stored last_success_at is clamped to the database clock, so a writer with
// a clock ahead of PostgreSQL cannot leave a never-aging future row.
func (s *Store) RecordChainHeartbeat(ctx context.Context, tenantID, service string, at time.Time, detail string) error {
	if strings.TrimSpace(tenantID) == "" {
		return errors.New("deposit: chain heartbeat needs a tenant")
	}
	if service != HeartbeatScan && service != HeartbeatSweep {
		return fmt.Errorf("%w: %q", ErrHeartbeatService, service)
	}
	if at.IsZero() {
		return errors.New("deposit: chain heartbeat needs a timestamp")
	}
	// The database clock is the gate's only trusted clock: a writer whose clock
	// runs ahead must not park a fresh-looking future row. `at` acts as an
	// upper bound; detail keeps the caller's original text.
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO chain_service_heartbeats (tenant_id, service, last_success_at, detail, updated_at)
		VALUES ($1, $2, LEAST($3::timestamptz, now()), NULLIF($4, ''), now())
		ON CONFLICT (tenant_id, service)
		DO UPDATE SET last_success_at = LEAST(EXCLUDED.last_success_at, now()), detail = EXCLUDED.detail, updated_at = now()`,
		tenantID, service, at.UTC(), detail); err != nil {
		return fmt.Errorf("deposit: record chain heartbeat: %w", err)
	}
	return nil
}

// ChainReady reports whether the tenant may receive collection addresses: the
// trc20 scan cursor must exist with a non-empty last_block_hash and both the
// scan and the sweep heartbeat must be inside their own max age. The reason
// names the first failed gate for operational logs. Any database error is
// returned (fail-closed): callers must treat an error as "not ready".
func (s *Store) ChainReady(ctx context.Context, tenantID string, scanMaxAge, sweepMaxAge time.Duration) (bool, string, error) {
	if strings.TrimSpace(tenantID) == "" {
		return false, "", errors.New("deposit: chain readiness needs a tenant")
	}
	if scanMaxAge <= 0 || sweepMaxAge <= 0 {
		return false, "", errors.New("deposit: chain readiness needs positive max ages")
	}
	var cursorHash string
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(last_block_hash, '') FROM chain_scan_cursors
		WHERE tenant_id = $1 AND chain = $2`, tenantID, ChainTRC20).Scan(&cursorHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "scan cursor missing", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("deposit: read chain scan cursor: %w", err)
	}
	if strings.TrimSpace(cursorHash) == "" {
		return false, "scan cursor has no verified hash", nil
	}
	for _, gate := range []struct {
		service string
		maxAge  time.Duration
	}{
		{HeartbeatScan, scanMaxAge},
		{HeartbeatSweep, sweepMaxAge},
	} {
		var ageSeconds float64
		err := s.pool.QueryRow(ctx, `
			SELECT EXTRACT(EPOCH FROM (now() - last_success_at))::float8
			FROM chain_service_heartbeats WHERE tenant_id = $1 AND service = $2`,
			tenantID, gate.service).Scan(&ageSeconds)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, gate.service + " heartbeat missing", nil
		}
		if err != nil {
			return false, "", fmt.Errorf("deposit: read chain %s heartbeat: %w", gate.service, err)
		}
		if ageSeconds < 0 {
			// Defensive for rows written before the database-clock clamp existed:
			// a future last_success_at is a clock artifact, not freshness.
			return false, fmt.Sprintf("%s heartbeat clock skew (last_success_at %.0fs ahead of the database clock)",
				gate.service, -ageSeconds), nil
		}
		if ageSeconds > gate.maxAge.Seconds() {
			return false, fmt.Sprintf("%s heartbeat stale (%.0fs old, max %.0fs)",
				gate.service, ageSeconds, gate.maxAge.Seconds()), nil
		}
	}
	return true, ChainReadyReasonReady, nil
}
