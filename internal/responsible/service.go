package responsible

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// defaultLimitIncreaseDelay is the fixed cooling-off window applied to limit
// increases and removals when Config.LimitIncreaseDelay is unset.
const defaultLimitIncreaseDelay = 24 * time.Hour

// Duration limits are expressed in seconds and must stay inside the range the
// player API documents.
const (
	minDurationLimitSeconds int64 = 300
	maxDurationLimitSeconds int64 = 86400
)

// Sentinel errors returned by the limit API. Callers use errors.Is to map them
// onto HTTP responses.
var (
	// ErrInvalidLimit reports a structurally invalid limit request: unknown
	// kind/period, out-of-range value, blank identifiers or a removal without an
	// existing setting.
	ErrInvalidLimit = errors.New("responsible: invalid limit")
	// ErrLimitChangeNotFound reports a pending limit change that does not exist
	// for the given tenant and user.
	ErrLimitChangeNotFound = errors.New("responsible: limit change not found")
)

// Clock supplies the current time. All limit timestamps and comparisons use it
// so tests can move time without touching the database clock.
type Clock interface {
	Now() time.Time
}

// systemClock is the default Clock.
type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now().UTC() }

// Option customises a Service during construction.
type Option func(*Service)

// WithClock replaces the service clock.
func WithClock(clock Clock) Option {
	return func(s *Service) {
		if clock != nil {
			s.clock = clock
		}
	}
}

// Service implements responsible-gambling limit management. The three pools map
// to the responsible, game and deposit schemas; gamePool and depositPool are
// stored for later statistics and enforcement work.
type Service struct {
	pool        *pgxpool.Pool
	gamePool    *pgxpool.Pool
	depositPool *pgxpool.Pool
	cfg         Config
	clock       Clock
}

// NewService builds a limit service. Only the responsible pool is required to
// be non-nil; a non-positive LimitIncreaseDelay falls back to 24h.
func NewService(pool, gamePool, depositPool *pgxpool.Pool, cfg Config, opts ...Option) (*Service, error) {
	if pool == nil {
		return nil, errors.New("responsible: nil pool")
	}
	if cfg.LimitIncreaseDelay <= 0 {
		cfg.LimitIncreaseDelay = defaultLimitIncreaseDelay
	}
	s := &Service{
		pool:        pool,
		gamePool:    gamePool,
		depositPool: depositPool,
		cfg:         cfg,
		clock:       systemClock{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s, nil
}

// now returns the current service time in UTC.
func (s *Service) now() time.Time { return s.clock.Now().UTC() }

// invalidLimit builds an ErrInvalidLimit error with a human-readable reason.
func invalidLimit(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidLimit, fmt.Sprintf(format, args...))
}

// validateLimit checks that kind and period form a supported pair and that the
// value is inside its range. A nil value (removal) is accepted here; whether a
// removal is possible depends on the current setting.
func validateLimit(kind Kind, period Period, value *int64) error {
	switch kind {
	case KindDeposit, KindLoss, KindWager:
		if period < PeriodDay || period > PeriodMonth {
			return invalidLimit("kind %d does not support period %d", kind, period)
		}
	case KindSessionDuration:
		if period != PeriodSession {
			return invalidLimit("kind %d requires period %d", kind, PeriodSession)
		}
	case KindDailyDuration:
		if period != PeriodDay {
			return invalidLimit("kind %d requires period %d", kind, PeriodDay)
		}
	default:
		return invalidLimit("unknown kind %d", kind)
	}

	if value == nil {
		return nil
	}
	switch kind {
	case KindDeposit, KindLoss, KindWager:
		if *value < 0 {
			return invalidLimit("amount %d must be >= 0", *value)
		}
	default:
		if *value < minDurationLimitSeconds || *value > maxDurationLimitSeconds {
			return invalidLimit("duration %d must be between %d and %d seconds",
				*value, minDurationLimitSeconds, maxDurationLimitSeconds)
		}
	}
	return nil
}

// validateIdentity rejects blank tenant, user or currency identifiers.
func validateIdentity(tenantID, userID, currency string) error {
	switch {
	case strings.TrimSpace(tenantID) == "":
		return invalidLimit("tenant id is required")
	case strings.TrimSpace(userID) == "":
		return invalidLimit("user id is required")
	case strings.TrimSpace(currency) == "":
		return invalidLimit("currency is required")
	}
	return nil
}

// validateActor rejects a blank audit actor.
func validateActor(actor string) error {
	if strings.TrimSpace(actor) == "" {
		return invalidLimit("actor is required")
	}
	return nil
}

// lockUser takes the per-user advisory lock serialising every limit write for a
// tenant and user. SetLimit, CancelLimitChange, AdminSetLimit and the due-change
// applier all take it, so a player decrease and the scheduler can never observe
// and act on the same pending row in conflicting orders.
func lockUser(ctx context.Context, tx pgx.Tx, tenantID, userID string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, tenantID+":"+userID); err != nil {
		return fmt.Errorf("responsible: lock user: %w", err)
	}
	return nil
}

// withUserTx runs fn inside a transaction that holds the per-user advisory lock,
// serialising concurrent limit changes for the same tenant and user.
func (s *Service) withUserTx(ctx context.Context, tenantID, userID string, fn func(pgx.Tx) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("responsible: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockUser(ctx, tx, tenantID, userID); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("responsible: commit: %w", err)
	}
	return nil
}

// restrictionActive is the violation returned when a limit change conflicts
// with an existing pending change or restriction.
func restrictionActive(detail string) error {
	return &Violation{Code: "RG_RESTRICTION_ACTIVE", HTTPStatus: http.StatusConflict, Detail: detail}
}
