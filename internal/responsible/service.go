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

// Defaults applied by NewService when the matching Config field is zero or
// negative. A zero Config must not silently disable duration limits.
const (
	defaultLimitIncreaseDelay  = 24 * time.Hour
	defaultSessionActiveWindow = 5 * time.Minute
	defaultHeartbeatMaxGap     = 2 * time.Minute
)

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
// be non-nil. A non-positive LimitIncreaseDelay, SessionActiveWindow or
// HeartbeatMaxGap falls back to its default (24h, 5m, 2m), so a zero Config
// cannot disable duration enforcement.
func NewService(pool, gamePool, depositPool *pgxpool.Pool, cfg Config, opts ...Option) (*Service, error) {
	if pool == nil {
		return nil, errors.New("responsible: nil pool")
	}
	if cfg.LimitIncreaseDelay <= 0 {
		cfg.LimitIncreaseDelay = defaultLimitIncreaseDelay
	}
	if cfg.SessionActiveWindow <= 0 {
		cfg.SessionActiveWindow = defaultSessionActiveWindow
	}
	if cfg.HeartbeatMaxGap <= 0 {
		cfg.HeartbeatMaxGap = defaultHeartbeatMaxGap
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

// adminRelaxForbidden is the violation returned when an operator tries to
// relax protection through AdminSetLimit: raising the active value of a limit
// or removing it. Operators may only add a first limit or lower an active one
// (spec §1; the admin API maps this code onto its own error envelope, the
// player gateway never sees it).
func adminRelaxForbidden(format string, args ...any) error {
	return &Violation{Code: "RG_ADMIN_RELAX_FORBIDDEN", HTTPStatus: http.StatusConflict,
		Detail: fmt.Sprintf(format, args...)}
}

// usageSum sums the amount a user already consumed for one currency since the
// start of a period. depositsSince, wagersSince and lossSince implement it.
type usageSum func(ctx context.Context, tenantID, userID, currency string, start time.Time) (int64, error)

// CheckDeposit enforces the responsible-gambling policy for one deposit: an
// active restriction blocks it, then every configured deposit limit of the
// currency is compared with the amount already deposited inside its period.
//
// A limit of zero allows no deposit. Any database error is returned to the
// caller (fail-closed) instead of letting the deposit through.
func (s *Service) CheckDeposit(ctx context.Context, tenantID, userID, currency string, amountMinor int64) error {
	if err := validateIdentity(tenantID, userID, currency); err != nil {
		return err
	}
	if amountMinor < 0 {
		return invalidLimit("deposit amount %d must be >= 0", amountMinor)
	}
	if err := s.checkRestriction(ctx, tenantID, userID); err != nil {
		return err
	}
	return s.checkMoneyLimits(ctx, tenantID, userID, currency, KindDeposit, amountMinor, s.depositsSince)
}

// CheckBet enforces the responsible-gambling policy for one bet. The checks run
// in the spec's order: active restriction, session duration, daily duration,
// wager limits, then loss limits. Duration and loss limits reject once their
// threshold is reached; deposit and wager limits reject only when the new amount
// would overshoot.
//
// Any database error is returned to the caller (fail-closed).
func (s *Service) CheckBet(ctx context.Context, tenantID, userID, currency string, stakeMinor int64) error {
	if err := validateIdentity(tenantID, userID, currency); err != nil {
		return err
	}
	if stakeMinor < 0 {
		return invalidLimit("stake %d must be >= 0", stakeMinor)
	}
	if err := s.checkRestriction(ctx, tenantID, userID); err != nil {
		return err
	}
	now := s.now()
	if err := s.checkDurationLimits(ctx, tenantID, userID, now); err != nil {
		return err
	}
	if err := s.checkMoneyLimits(ctx, tenantID, userID, currency, KindWager, stakeMinor, s.wagersSince); err != nil {
		return err
	}
	return s.checkMoneyLimits(ctx, tenantID, userID, currency, KindLoss, 0, s.lossSince)
}

// CheckPromotionClaim rejects a campaign claim while a cooling-off or
// self-exclusion is active (CMP-027).
func (s *Service) CheckPromotionClaim(ctx context.Context, tenantID, userID string) error {
	if err := validateRestrictionIDs(tenantID, userID); err != nil {
		return err
	}
	return s.checkRestriction(ctx, tenantID, userID)
}

// checkDurationLimits rejects a bet when the active session or the current UTC
// day has reached its duration limit. Time limits are a per-user semantic, not
// a per-currency one: every row of the user is considered and the strictest
// value wins, so a limit set under one currency blocks play in all of them.
func (s *Service) checkDurationLimits(ctx context.Context, tenantID, userID string, now time.Time) error {
	threshold, ok, err := s.durationLimit(ctx, tenantID, userID, KindSessionDuration, PeriodSession)
	if err != nil {
		return err
	}
	if ok {
		seconds, err := s.currentSessionSeconds(ctx, tenantID, userID, now)
		if err != nil {
			return err
		}
		if seconds >= threshold {
			return &Violation{
				Code: "RG_SESSION_LIMIT", HTTPStatus: http.StatusForbidden,
				Detail: "your session duration limit is reached",
			}
		}
	}

	threshold, ok, err = s.durationLimit(ctx, tenantID, userID, KindDailyDuration, PeriodDay)
	if err != nil {
		return err
	}
	if ok {
		seconds, err := s.dailyOnlineSeconds(ctx, tenantID, userID, now)
		if err != nil {
			return err
		}
		if seconds >= threshold {
			return &Violation{
				Code: "RG_DAILY_DURATION_LIMIT", HTTPStatus: http.StatusForbidden,
				Detail: "your daily play time limit is reached",
			}
		}
	}
	return nil
}

// durationLimit returns the strictest duration limit the user configured for
// kind, across every currency, and whether one exists at all.
func (s *Service) durationLimit(ctx context.Context, tenantID, userID string, kind Kind, period Period) (int64, bool, error) {
	var threshold *int64
	err := s.pool.QueryRow(ctx, `SELECT MIN(value) FROM rg_limit_settings
		WHERE tenant_id=$1 AND user_id=$2 AND kind=$3 AND period=$4`,
		tenantID, userID, int16(kind), int16(period)).Scan(&threshold)
	if err != nil {
		return 0, false, fmt.Errorf("responsible: select duration limit: %w", err)
	}
	if threshold == nil {
		return 0, false, nil
	}
	return *threshold, true, nil
}

// checkMoneyLimits rejects a spend of amountMinor when a configured limit of
// kind would be exceeded in any period. Deposit and wager limits are budgets: a
// limit reached exactly allows the spend only while used+amount stays within it.
// The loss limit is a threshold: it rejects as soon as the settled loss reaches
// it, because amountMinor is always zero for that check.
func (s *Service) checkMoneyLimits(ctx context.Context, tenantID, userID, currency string, kind Kind, amountMinor int64, used usageSum) error {
	limits, err := s.configuredLimits(ctx, tenantID, userID, currency, kind)
	if err != nil {
		return err
	}
	if len(limits) == 0 {
		return nil
	}
	now := s.now()
	for _, period := range []Period{PeriodDay, PeriodWeek, PeriodMonth} {
		limit, ok := limits[period]
		if !ok {
			continue
		}
		start, err := periodStart(now, period)
		if err != nil {
			return err
		}
		spent, err := used(ctx, tenantID, userID, currency, start)
		if err != nil {
			return err
		}
		// A loss limit is a threshold, not a budget: only settled wagers count
		// towards it, so once the settled loss reaches the cap every further bet
		// is refused - otherwise a player sitting exactly at the cap could place
		// unlimited unsettled bets that can all lose. Deposit and wager limits
		// stay budgets: the transaction landing exactly on them is legitimate.
		// The subtraction form avoids overflowing on huge amounts.
		if kind == KindLoss {
			if spent >= limit {
				return limitExceededViolation(kind)
			}
			continue
		}
		if limit < spent || amountMinor > limit-spent {
			return limitExceededViolation(kind)
		}
	}
	return nil
}

// configuredLimits reads the effective values of one limit kind for a currency,
// keyed by period.
func (s *Service) configuredLimits(ctx context.Context, tenantID, userID, currency string, kind Kind) (map[Period]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT period, value FROM rg_limit_settings
		WHERE tenant_id=$1 AND user_id=$2 AND currency=$3 AND kind=$4`,
		tenantID, userID, currency, int16(kind))
	if err != nil {
		return nil, fmt.Errorf("responsible: select limits: %w", err)
	}
	defer rows.Close()
	limits := map[Period]int64{}
	for rows.Next() {
		var (
			period Period
			value  int64
		)
		if err := rows.Scan(&period, &value); err != nil {
			return nil, fmt.Errorf("responsible: scan limit: %w", err)
		}
		limits[period] = value
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("responsible: iterate limits: %w", err)
	}
	return limits, nil
}

// limitExceededViolation is the neutral 422 rejection for a breached money
// limit. The detail deliberately hides the configured amount and the usage.
func limitExceededViolation(kind Kind) *Violation {
	detail := "your responsible gambling limit is exceeded"
	switch kind {
	case KindDeposit:
		detail = "this deposit exceeds your deposit limit"
	case KindWager:
		detail = "this bet exceeds your wagering limit"
	case KindLoss:
		detail = "your net loss has reached your loss limit"
	}
	return &Violation{Code: "RG_LIMIT_EXCEEDED", HTTPStatus: http.StatusUnprocessableEntity, Detail: detail}
}
