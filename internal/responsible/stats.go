package responsible

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Usage is the responsible-gambling usage a player has accumulated for one
// currency. Money fields are in minor units; Deposits, Wagers, NetMinor and
// LossMinor cover the current UTC day.
type Usage struct {
	Deposits       int64 `json:"deposits"`
	Wagers         int64 `json:"wagers"`
	NetMinor       int64 `json:"net_minor"`
	LossMinor      int64 `json:"loss_minor"`
	SessionSeconds int64 `json:"session_seconds"`
	DailySeconds   int64 `json:"daily_seconds"`
}

// Status is the player-facing snapshot of restrictions, limits, usage and
// reminders for one currency.
type Status struct {
	Currency         string         `json:"currency"`
	Restrictions     []Restriction  `json:"restrictions"`
	Limits           []Limit        `json:"limits"`
	Pending          []PendingLimit `json:"pending"`
	Usage            Usage          `json:"usage"`
	Reminders        []Reminder     `json:"reminders"`
	MarketingBlocked bool           `json:"marketing_blocked"`
	Help             []HelpResource `json:"help"`
}

// PeriodStats is the deposit, wager and net/loss total of one period.
type PeriodStats struct {
	Deposits  int64 `json:"deposits"`
	Wagers    int64 `json:"wagers"`
	NetMinor  int64 `json:"net_minor"`
	LossMinor int64 `json:"loss_minor"`
}

// Stats is the day, week and month summary a player can inspect.
type Stats struct {
	Day   PeriodStats `json:"day"`
	Week  PeriodStats `json:"week"`
	Month PeriodStats `json:"month"`
}

// periodStart returns the first instant of the UTC period containing now. The
// day starts at 00:00, the ISO week on Monday 00:00 and the calendar month on
// the 1st at 00:00. Periods without a calendar window (the session period) are
// rejected.
func periodStart(now time.Time, p Period) (time.Time, error) {
	now = now.UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	switch p {
	case PeriodDay:
		return day, nil
	case PeriodWeek:
		// (weekday + 6) % 7 maps Monday to 0 and Sunday to 6.
		back := (int(now.Weekday()) + 6) % 7
		return day.AddDate(0, 0, -back), nil
	case PeriodMonth:
		return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), nil
	default:
		return time.Time{}, fmt.Errorf("responsible: period %d has no calendar start", p)
	}
}

// lossFromNet returns the loss implied by a net result, never negative:
// max(-net, 0).
func lossFromNet(net int64) int64 {
	if net < 0 {
		return -net
	}
	return 0
}

// depositsSince sums the deposit orders of the counted statuses (1,2,3,4,7)
// created at or after start.
func (s *Service) depositsSince(ctx context.Context, tenantID, userID, currency string, start time.Time) (int64, error) {
	if s.depositPool == nil {
		return 0, errors.New("responsible: deposit pool is not configured")
	}
	var total int64
	if err := s.depositPool.QueryRow(ctx, `SELECT COALESCE(SUM(amount_minor), 0)
		FROM deposit_orders
		WHERE tenant_id=$1 AND user_id=$2 AND currency=$3 AND created_at >= $4
		  AND status IN (1,2,3,4,7)`,
		tenantID, userID, currency, start).Scan(&total); err != nil {
		return 0, fmt.Errorf("responsible: sum deposits: %w", err)
	}
	return total, nil
}

// wagersSince sums the counted stakes placed at or after start.
func (s *Service) wagersSince(ctx context.Context, tenantID, userID, currency string, start time.Time) (int64, error) {
	if s.gamePool == nil {
		return 0, errors.New("responsible: game pool is not configured")
	}
	var total int64
	if err := s.gamePool.QueryRow(ctx, `SELECT COALESCE(SUM(stake_minor), 0)
		FROM rg_wager_facts
		WHERE tenant_id=$1 AND user_id=$2 AND currency=$3 AND counted AND placed_at >= $4`,
		tenantID, userID, currency, start).Scan(&total); err != nil {
		return 0, fmt.Errorf("responsible: sum wagers: %w", err)
	}
	return total, nil
}

// netSince sums payout minus stake over wagers settled at or after start. Wins
// are positive, losses negative.
func (s *Service) netSince(ctx context.Context, tenantID, userID, currency string, start time.Time) (int64, error) {
	if s.gamePool == nil {
		return 0, errors.New("responsible: game pool is not configured")
	}
	var net int64
	if err := s.gamePool.QueryRow(ctx, `SELECT COALESCE(SUM(payout_minor - stake_minor), 0)
		FROM rg_wager_facts
		WHERE tenant_id=$1 AND user_id=$2 AND currency=$3 AND settled AND settled_at >= $4`,
		tenantID, userID, currency, start).Scan(&net); err != nil {
		return 0, fmt.Errorf("responsible: sum net winnings: %w", err)
	}
	return net, nil
}

// lossSince returns max(-net, 0) over the wagers settled at or after start.
func (s *Service) lossSince(ctx context.Context, tenantID, userID, currency string, start time.Time) (int64, error) {
	net, err := s.netSince(ctx, tenantID, userID, currency, start)
	if err != nil {
		return 0, err
	}
	return lossFromNet(net), nil
}

// limitUsage returns the usage counted against one money limit, using the same
// queries as enforcement (depositsSince/wagersSince/lossSince). The day window
// reuses the already-aggregated day stats; week and month windows are queried
// from their UTC period start. Duration kinds are handled by the caller from
// the session/daily seconds.
func (s *Service) limitUsage(ctx context.Context, tenantID, userID, currency string, kind Kind, period Period, now time.Time, day PeriodStats) (int64, error) {
	var sum usageSum
	switch kind {
	case KindDeposit:
		if period == PeriodDay {
			return day.Deposits, nil
		}
		sum = s.depositsSince
	case KindWager:
		if period == PeriodDay {
			return day.Wagers, nil
		}
		sum = s.wagersSince
	case KindLoss:
		if period == PeriodDay {
			return day.LossMinor, nil
		}
		sum = s.lossSince
	default:
		return 0, fmt.Errorf("responsible: kind %d is not a money limit", kind)
	}
	start, err := periodStart(now, period)
	if err != nil {
		return 0, err
	}
	return sum(ctx, tenantID, userID, currency, start)
}

// periodStats aggregates one period's deposits, wagers, net and loss.
func (s *Service) periodStats(ctx context.Context, tenantID, userID, currency string, start time.Time) (PeriodStats, error) {
	deposits, err := s.depositsSince(ctx, tenantID, userID, currency, start)
	if err != nil {
		return PeriodStats{}, err
	}
	wagers, err := s.wagersSince(ctx, tenantID, userID, currency, start)
	if err != nil {
		return PeriodStats{}, err
	}
	net, err := s.netSince(ctx, tenantID, userID, currency, start)
	if err != nil {
		return PeriodStats{}, err
	}
	return PeriodStats{Deposits: deposits, Wagers: wagers, NetMinor: net, LossMinor: lossFromNet(net)}, nil
}

// Stats returns the day, ISO week and calendar month totals of one currency.
func (s *Service) Stats(ctx context.Context, tenantID, userID, currency string) (Stats, error) {
	if err := validateIdentity(tenantID, userID, currency); err != nil {
		return Stats{}, err
	}
	now := s.now()
	var stats Stats
	for _, p := range []Period{PeriodDay, PeriodWeek, PeriodMonth} {
		start, err := periodStart(now, p)
		if err != nil {
			return Stats{}, err
		}
		period, err := s.periodStats(ctx, tenantID, userID, currency, start)
		if err != nil {
			return Stats{}, err
		}
		switch p {
		case PeriodDay:
			stats.Day = period
		case PeriodWeek:
			stats.Week = period
		case PeriodMonth:
			stats.Month = period
		}
	}
	return stats, nil
}

// Status returns the restriction, limit, usage and reminder snapshot of one
// currency plus the marketing flag and the help resources of country (falling
// back to the "default" region). Money limits are scoped to currency, duration
// limits are per-user and surfaced whatever currency they were stored under.
// Every list is returned empty rather than nil so it marshals as [].
func (s *Service) Status(ctx context.Context, tenantID, userID, currency, country string) (Status, error) {
	if err := validateIdentity(tenantID, userID, currency); err != nil {
		return Status{}, err
	}
	now := s.now()

	restrictions, err := activeRestrictions(ctx, s.pool, tenantID, userID, now)
	if err != nil {
		return Status{}, err
	}
	limits, err := loadLimits(ctx, s.pool, tenantID, userID, currency)
	if err != nil {
		return Status{}, err
	}
	pending, err := loadPendingLimits(ctx, s.pool, tenantID, userID, currency)
	if err != nil {
		return Status{}, err
	}

	dayStart, err := periodStart(now, PeriodDay)
	if err != nil {
		return Status{}, err
	}
	day, err := s.periodStats(ctx, tenantID, userID, currency, dayStart)
	if err != nil {
		return Status{}, err
	}
	sessionSeconds, err := s.currentSessionSeconds(ctx, tenantID, userID, now)
	if err != nil {
		return Status{}, err
	}
	dailySeconds, err := s.dailyOnlineSeconds(ctx, tenantID, userID, now)
	if err != nil {
		return Status{}, err
	}
	// Per-limit remaining quota (spec §4): value - used, computed with the same
	// usage queries as enforcement. Money limits read their own calendar window;
	// duration limits use the session/daily seconds read above. The true value is
	// kept (negative when over the limit) so a breach stays visible to the player.
	for i := range limits {
		l := &limits[i]
		var used int64
		switch l.Kind {
		case KindSessionDuration:
			used = sessionSeconds
		case KindDailyDuration:
			used = dailySeconds
		default:
			used, err = s.limitUsage(ctx, tenantID, userID, currency, l.Kind, l.Period, now, day)
			if err != nil {
				return Status{}, err
			}
		}
		remaining := l.Value - used
		l.Remaining = &remaining
	}
	reminders, err := queryUnackedReminders(ctx, s.pool, tenantID, userID)
	if err != nil {
		return Status{}, err
	}

	blocked := false
	for _, r := range restrictions {
		if r.Kind == RestrictionSelfExclusion {
			blocked = true
			break
		}
	}

	return Status{
		Currency:     currency,
		Restrictions: nonNil(restrictions),
		Limits:       nonNil(limits),
		Pending:      nonNil(pending),
		Usage: Usage{
			Deposits:       day.Deposits,
			Wagers:         day.Wagers,
			NetMinor:       day.NetMinor,
			LossMinor:      day.LossMinor,
			SessionSeconds: sessionSeconds,
			DailySeconds:   dailySeconds,
		},
		Reminders:        nonNil(reminders),
		MarketingBlocked: blocked,
		Help:             nonNil(s.helpResources(country)),
	}, nil
}

// nonNil replaces a nil slice with an empty one so JSON clients always receive
// an array instead of null.
func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

// MarketingBlocked reports whether the user is under an active self-exclusion
// and must receive no marketing or campaign listing.
func (s *Service) MarketingBlocked(ctx context.Context, tenantID, userID string) (bool, error) {
	if err := validateRestrictionIDs(tenantID, userID); err != nil {
		return false, err
	}
	return selfExclusionActive(ctx, s.pool, tenantID, userID, s.now())
}

// helpResources returns the resources configured for country, falling back to
// the "default" region when the country has none.
func (s *Service) helpResources(country string) []HelpResource {
	if len(s.cfg.HelpResources) == 0 {
		return nil
	}
	if list := s.cfg.HelpResources[country]; len(list) > 0 {
		return list
	}
	if list := s.cfg.HelpResources["default"]; len(list) > 0 {
		return list
	}
	return nil
}

// activeRestrictions lists every restriction covering now, oldest first.
func activeRestrictions(ctx context.Context, q restrictionQuerier, tenantID, userID string, now time.Time) ([]Restriction, error) {
	rows, err := q.Query(ctx, `SELECT id, kind, starts_at, ends_at, reason
		FROM rg_restrictions
		WHERE tenant_id=$1 AND user_id=$2
		  AND starts_at <= $3 AND (ends_at IS NULL OR ends_at > $3)
		ORDER BY starts_at, id`, tenantID, userID, now)
	if err != nil {
		return nil, fmt.Errorf("responsible: select active restrictions: %w", err)
	}
	defer rows.Close()
	var list []Restriction
	for rows.Next() {
		var (
			r    Restriction
			kind int16
		)
		if err := rows.Scan(&r.ID, &kind, &r.StartsAt, &r.EndsAt, &r.Reason); err != nil {
			return nil, fmt.Errorf("responsible: scan active restriction: %w", err)
		}
		r.Kind = RestrictionKind(kind)
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("responsible: iterate active restrictions: %w", err)
	}
	return list, nil
}

// loadLimits reads the effective limits a player sees for currency: the money
// limits of that currency plus the duration limits of every currency, because
// time limits are a per-user semantic. Rows are grouped by kind and period, so
// several currencies setting the same duration are reported once with the
// strictest (minimum) value.
func loadLimits(ctx context.Context, q restrictionQuerier, tenantID, userID, currency string) ([]Limit, error) {
	rows, err := q.Query(ctx, `SELECT kind, period, MIN(value)
		FROM rg_limit_settings
		WHERE tenant_id=$1 AND user_id=$2
		  AND (currency=$3 OR kind IN ($4, $5))
		GROUP BY kind, period
		ORDER BY kind, period`,
		tenantID, userID, currency, int16(KindSessionDuration), int16(KindDailyDuration))
	if err != nil {
		return nil, fmt.Errorf("responsible: select limit settings: %w", err)
	}
	defer rows.Close()
	var limits []Limit
	for rows.Next() {
		var l Limit
		if err := rows.Scan(&l.Kind, &l.Period, &l.Value); err != nil {
			return nil, fmt.Errorf("responsible: scan limit setting: %w", err)
		}
		limits = append(limits, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("responsible: iterate limit settings: %w", err)
	}
	return limits, nil
}

// loadPendingLimits reads the pending limit changes a player sees for currency
// in due order. It mirrors loadLimits' predicate: the money changes of that
// currency plus the duration changes of every currency, because time limits are
// a per-user semantic and a pending duration increase already blocks play in
// every currency once it applies.
func loadPendingLimits(ctx context.Context, q restrictionQuerier, tenantID, userID, currency string) ([]PendingLimit, error) {
	rows, err := q.Query(ctx, `SELECT id, kind, period, value, effective_at
		FROM rg_limit_changes
		WHERE tenant_id=$1 AND user_id=$2 AND status=$4
		  AND (currency=$3 OR kind IN ($5, $6))
		ORDER BY effective_at, id`,
		tenantID, userID, currency, limitChangePending, int16(KindSessionDuration), int16(KindDailyDuration))
	if err != nil {
		return nil, fmt.Errorf("responsible: select pending limit changes: %w", err)
	}
	defer rows.Close()
	var pending []PendingLimit
	for rows.Next() {
		var p PendingLimit
		if err := rows.Scan(&p.ID, &p.Kind, &p.Period, &p.Value, &p.EffectiveAt); err != nil {
			return nil, fmt.Errorf("responsible: scan pending limit change: %w", err)
		}
		pending = append(pending, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("responsible: iterate pending limit changes: %w", err)
	}
	return pending, nil
}

// currentSessionSeconds returns the online seconds of the most recently active
// client session. A session whose last heartbeat is older than
// Config.SessionActiveWindow no longer counts as online and reports zero.
func (s *Service) currentSessionSeconds(ctx context.Context, tenantID, userID string, now time.Time) (int64, error) {
	var (
		seconds       int64
		lastHeartbeat time.Time
	)
	err := s.pool.QueryRow(ctx, `SELECT online_seconds, last_heartbeat_at
		FROM rg_usage_sessions
		WHERE tenant_id=$1 AND user_id=$2
		ORDER BY last_heartbeat_at DESC, client_session_id DESC
		LIMIT 1`, tenantID, userID).Scan(&seconds, &lastHeartbeat)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("responsible: read current session: %w", err)
	}
	if now.Sub(lastHeartbeat) > s.cfg.SessionActiveWindow {
		return 0, nil
	}
	return seconds, nil
}

// dailyOnlineSeconds returns the online seconds accumulated today (UTC).
func (s *Service) dailyOnlineSeconds(ctx context.Context, tenantID, userID string, now time.Time) (int64, error) {
	var seconds int64
	err := s.pool.QueryRow(ctx, `SELECT online_seconds FROM rg_usage_daily
		WHERE tenant_id=$1 AND user_id=$2 AND usage_date=$3::date`,
		tenantID, userID, now.Format("2006-01-02")).Scan(&seconds)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("responsible: read daily usage: %w", err)
	}
	return seconds, nil
}
