package responsible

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

// RestrictionKind identifies the kind of a responsible-gambling restriction.
type RestrictionKind int16

const (
	// RestrictionCooling is a temporary cooling-off period (rg_restrictions.kind 1).
	RestrictionCooling RestrictionKind = RestrictionKind(restrictionCoolingOff)
	// RestrictionSelfExclusion is a self-exclusion period (rg_restrictions.kind 2).
	// A nil EndsAt marks a permanent exclusion.
	RestrictionSelfExclusion RestrictionKind = RestrictionKind(restrictionSelfExclude)
)

// rg_restrictions.source values written by the restriction API.
const (
	restrictionSourcePlayer int16 = 1
	restrictionSourceAdmin  int16 = 2
)

// actionRestrictionCreate is the rg_events action recorded for every new
// restriction.
const actionRestrictionCreate = "restriction.create"

// Allowed cooling-off durations.
const (
	coolingOff24Hours  = 24 * time.Hour
	coolingOff7Days    = 7 * 24 * time.Hour
	coolingOff30Days   = 30 * 24 * time.Hour
	selfExclusion6Mo   = 6 * 30 * 24 * time.Hour
	selfExclusion1Year = 365 * 24 * time.Hour
)

// ErrInvalidRestriction reports a structurally invalid restriction request:
// blank identifiers, an unknown kind, a duration outside the whitelist or a
// missing admin reason.
var ErrInvalidRestriction = errors.New("responsible: invalid restriction")

// Restriction is an active or historical cooling-off / self-exclusion record.
// EndsAt is nil for a permanent self-exclusion and marshals as null.
type Restriction struct {
	ID       string          `json:"id"`
	Kind     RestrictionKind `json:"kind"`
	StartsAt time.Time       `json:"starts_at"`
	EndsAt   *time.Time      `json:"ends_at"`
	Reason   string          `json:"reason"`
}

// restrictionQuerier is satisfied by both *pgxpool.Pool and pgx.Tx, so
// restriction, usage and limit reads can run inside a locked transaction or on
// their own.
type restrictionQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// invalidRestriction builds an ErrInvalidRestriction error with a reason.
func invalidRestriction(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidRestriction, fmt.Sprintf(format, args...))
}

// validateRestrictionIDs rejects blank tenant or user identifiers.
func validateRestrictionIDs(tenantID, userID string) error {
	switch {
	case strings.TrimSpace(tenantID) == "":
		return invalidRestriction("tenant id is required")
	case strings.TrimSpace(userID) == "":
		return invalidRestriction("user id is required")
	}
	return nil
}

// restrictionDurationValid reports whether duration is on the whitelist of kind.
func restrictionDurationValid(kind RestrictionKind, duration time.Duration) bool {
	switch kind {
	case RestrictionCooling:
		switch duration {
		case coolingOff24Hours, coolingOff7Days, coolingOff30Days:
			return true
		}
	case RestrictionSelfExclusion:
		switch duration {
		case 0, selfExclusion6Mo, selfExclusion1Year:
			return true
		}
	}
	return false
}

// validateRestrictionDuration rejects a duration outside the whitelist of kind.
func validateRestrictionDuration(kind RestrictionKind, duration time.Duration) error {
	if restrictionDurationValid(kind, duration) {
		return nil
	}
	switch kind {
	case RestrictionCooling:
		return invalidRestriction("cooling-off duration %s must be 24h, 168h or 720h", duration)
	case RestrictionSelfExclusion:
		return invalidRestriction("self-exclusion duration %s must be 6 months, 1 year or permanent", duration)
	default:
		return invalidRestriction("unknown restriction kind %d", kind)
	}
}

// restrictionEndsAt validates duration against the whitelist of kind and
// returns ends_at relative to now. A nil result means permanent (self-exclusion
// only). Calendar durations use AddDate so 6 months and 1 year follow the
// calendar, not a fixed day count. now must be the instant read inside the
// per-user lock.
func restrictionEndsAt(now time.Time, kind RestrictionKind, duration time.Duration) (*time.Time, error) {
	if err := validateRestrictionDuration(kind, duration); err != nil {
		return nil, err
	}
	switch kind {
	case RestrictionCooling:
		end := now.Add(duration)
		return &end, nil
	case RestrictionSelfExclusion:
		if duration == 0 {
			return nil, nil
		}
		var end time.Time
		if duration == selfExclusion6Mo {
			end = now.AddDate(0, 6, 0)
		} else {
			end = now.AddDate(1, 0, 0)
		}
		return &end, nil
	default:
		return nil, invalidRestriction("unknown restriction kind %d", kind)
	}
}

// StartCoolingOff starts a player cooling-off period. Cooling-off durations are
// limited to 24h, 7 days and 30 days. An active self-exclusion or cooling-off
// rejects the request with RG_RESTRICTION_ACTIVE.
func (s *Service) StartCoolingOff(ctx context.Context, tenantID, userID string, duration time.Duration, actor string) (Restriction, error) {
	return s.startPlayerRestriction(ctx, tenantID, userID, RestrictionCooling, duration, actor)
}

// StartSelfExclusion starts a player self-exclusion for 6 calendar months, 1
// calendar year or permanent (duration 0). An active self-exclusion rejects any
// new restriction; an active cooling-off may be upgraded to self-exclusion.
func (s *Service) StartSelfExclusion(ctx context.Context, tenantID, userID string, duration time.Duration, actor string) (Restriction, error) {
	return s.startPlayerRestriction(ctx, tenantID, userID, RestrictionSelfExclusion, duration, actor)
}

// startPlayerRestriction is the shared player path for both kinds.
func (s *Service) startPlayerRestriction(ctx context.Context, tenantID, userID string, kind RestrictionKind, duration time.Duration, actor string) (Restriction, error) {
	if err := validateRestrictionIDs(tenantID, userID); err != nil {
		return Restriction{}, err
	}
	if err := validateActor(actor); err != nil {
		return Restriction{}, err
	}
	if err := validateRestrictionDuration(kind, duration); err != nil {
		return Restriction{}, err
	}
	return s.createRestriction(ctx, restrictionWrite{
		tenantID: tenantID, userID: userID, kind: kind, duration: duration,
		source: restrictionSourcePlayer,
		reason: "", actor: actor, role: actorRolePlayer,
	}, playerRestrictionConflict(kind))
}

// playerRestrictionConflict rejects a new player restriction that cannot
// coexist with active. A cooling-off may be upgraded to a self-exclusion; every
// other overlap is a conflict.
func playerRestrictionConflict(kind RestrictionKind) restrictionConflict {
	return func(active *Restriction, _ *time.Time) error {
		if active == nil {
			return nil
		}
		if active.Kind == RestrictionSelfExclusion {
			return restrictionActive("user is self-excluded; restrictions cannot be changed")
		}
		if kind == RestrictionCooling {
			return restrictionActive("a cooling-off period is already active")
		}
		return nil
	}
}

// AdminForceCoolingOff applies an operator cooling-off period. The reason is
// mandatory, the audit row is attributed to the admin role with the client IP,
// and an active restriction may only be extended: forcing a shorter or equal
// cooling-off, or overriding a self-exclusion, returns RG_RESTRICTION_ACTIVE.
func (s *Service) AdminForceCoolingOff(ctx context.Context, tenantID, userID string, duration time.Duration, reason, actor, ip string) (Restriction, error) {
	if err := validateRestrictionIDs(tenantID, userID); err != nil {
		return Restriction{}, err
	}
	if err := validateActor(actor); err != nil {
		return Restriction{}, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return Restriction{}, invalidRestriction("admin cooling-off requires a reason")
	}
	if err := validateRestrictionDuration(RestrictionCooling, duration); err != nil {
		return Restriction{}, err
	}
	return s.createRestriction(ctx, restrictionWrite{
		tenantID: tenantID, userID: userID, kind: RestrictionCooling, duration: duration,
		source: restrictionSourceAdmin,
		reason: reason, actor: actor, role: actorRoleAdmin, ip: ip,
	}, func(active *Restriction, endsAt *time.Time) error {
		if active == nil {
			return nil
		}
		if active.Kind == RestrictionSelfExclusion {
			return restrictionActive("user is self-excluded; restrictions cannot be changed")
		}
		if active.EndsAt == nil || endsAt == nil || !endsAt.After(*active.EndsAt) {
			return restrictionActive("an active restriction cannot be shortened or lifted")
		}
		return nil
	})
}

// restrictionWrite carries one append-only rg_restrictions insert and its audit
// event. starts_at and ends_at are derived from the clock read inside the
// per-user lock, so the struct carries the duration instead of timestamps.
type restrictionWrite struct {
	tenantID, userID string
	kind             RestrictionKind
	duration         time.Duration
	source           int16
	reason           string
	actor, role, ip  string
}

// restrictionConflict decides whether a new restriction may be written next to
// the currently active one. It receives the ends_at derived from the post-lock
// clock, which the admin "strictly longer" rule compares against.
type restrictionConflict func(active *Restriction, endsAt *time.Time) error

// createRestriction serialises the change with the per-user advisory lock,
// applies the caller's conflict rule against the active restriction and appends
// the restriction plus its audit event in one transaction.
//
// The clock is read only after the lock is held: a caller that waited for the
// lock must observe every row committed by the callers that held it before, so
// the conflict predicate, starts_at, ends_at and the audit created_at all use
// the same post-lock instant. Sampling the clock before the lock would let a
// waiter insert a second, overlapping restriction.
func (s *Service) createRestriction(ctx context.Context, w restrictionWrite, conflict restrictionConflict) (Restriction, error) {
	var result Restriction
	err := s.withUserTx(ctx, w.tenantID, w.userID, func(tx pgx.Tx) error {
		now := s.now()
		endsAt, err := restrictionEndsAt(now, w.kind, w.duration)
		if err != nil {
			return err
		}
		active, err := activeRestriction(ctx, tx, w.tenantID, w.userID, now)
		if err != nil {
			return err
		}
		if err := conflict(active, endsAt); err != nil {
			return err
		}
		result = Restriction{
			ID: ulid.Make().String(), Kind: w.kind, StartsAt: now,
			EndsAt: endsAt, Reason: w.reason,
		}
		if _, err := tx.Exec(ctx, `INSERT INTO rg_restrictions
				(id, tenant_id, user_id, kind, starts_at, ends_at, source, reason, created_by, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
			result.ID, w.tenantID, w.userID, int16(w.kind), now, endsAt,
			w.source, w.reason, w.actor, now); err != nil {
			return fmt.Errorf("responsible: insert restriction: %w", err)
		}
		return auditLimit(ctx, tx, w.tenantID, w.userID, actionRestrictionCreate,
			w.actor, w.role, w.ip, now, map[string]any{
				"kind": int16(w.kind), "starts_at": now, "ends_at": endsAt,
				"source": w.source, "reason": w.reason,
			})
	})
	if err != nil {
		return Restriction{}, err
	}
	return result, nil
}

// ActiveRestriction returns the restriction covering s.now() for the tenant and
// user, or nil when none is active. When several rows overlap the most
// protective one wins: self-exclusion over cooling-off, then the latest end,
// then the newest start.
func (s *Service) ActiveRestriction(ctx context.Context, tenantID, userID string) (*Restriction, error) {
	if err := validateRestrictionIDs(tenantID, userID); err != nil {
		return nil, err
	}
	return activeRestriction(ctx, s.pool, tenantID, userID, s.now())
}

// activeRestriction reads the most protective restriction covering now.
func activeRestriction(ctx context.Context, q restrictionQuerier, tenantID, userID string, now time.Time) (*Restriction, error) {
	var (
		r    Restriction
		kind int16
	)
	err := q.QueryRow(ctx, `SELECT id, kind, starts_at, ends_at, reason
		FROM rg_restrictions
		WHERE tenant_id=$1 AND user_id=$2
		  AND starts_at <= $3 AND (ends_at IS NULL OR ends_at > $3)
		ORDER BY kind DESC, ends_at DESC NULLS FIRST, starts_at DESC, id DESC
		LIMIT 1`, tenantID, userID, now).
		Scan(&r.ID, &kind, &r.StartsAt, &r.EndsAt, &r.Reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("responsible: read active restriction: %w", err)
	}
	r.Kind = RestrictionKind(kind)
	return &r, nil
}

// checkRestriction returns the violation that blocks deposits, bets and
// promotion claims while a restriction is active, or nil. Task 5's domain gates
// call it before freezing funds or placing a bet.
func (s *Service) checkRestriction(ctx context.Context, tenantID, userID string) error {
	active, err := s.ActiveRestriction(ctx, tenantID, userID)
	if err != nil {
		return err
	}
	if active == nil {
		return nil
	}
	return restrictionViolation(active.Kind)
}

// restrictionViolation maps a restriction kind onto the player-facing 403 code.
func restrictionViolation(kind RestrictionKind) *Violation {
	switch kind {
	case RestrictionSelfExclusion:
		return &Violation{
			Code: "RG_SELF_EXCLUDED", HTTPStatus: http.StatusForbidden,
			Detail: "your account is self-excluded",
		}
	case RestrictionCooling:
		return &Violation{
			Code: "RG_COOLING_OFF", HTTPStatus: http.StatusForbidden,
			Detail: "a cooling-off period is active",
		}
	default:
		return nil
	}
}
