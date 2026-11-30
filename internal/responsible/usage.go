package responsible

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// maxSessionIDLen bounds the client-generated session identifier accepted by
// RecordActivity.
const maxSessionIDLen = 64

// ErrInvalidSession reports a malformed client session identifier: empty,
// longer than maxSessionIDLen bytes or containing characters outside
// [A-Za-z0-9_-].
var ErrInvalidSession = errors.New("responsible: invalid session id")

// validateSessionID checks the player heartbeat session identifier. The
// character set is restricted because the identifier is echoed back in the
// reminder period key and used in the advisory lock key.
func validateSessionID(sessionID string) error {
	if sessionID == "" {
		return fmt.Errorf("%w: session id is required", ErrInvalidSession)
	}
	if len(sessionID) > maxSessionIDLen {
		return fmt.Errorf("%w: session id is longer than %d bytes", ErrInvalidSession, maxSessionIDLen)
	}
	for i := 0; i < len(sessionID); i++ {
		c := sessionID[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return fmt.Errorf("%w: session id contains %q", ErrInvalidSession, c)
		}
	}
	return nil
}

// RecordActivity applies one client heartbeat and returns the user's
// unacknowledged reminders ordered by creation time.
//
// The heartbeat adds the time elapsed since the previous counted heartbeat to
// both the session and the UTC day counters. A gap longer than
// Config.SessionActiveWindow restarts the session counter at zero (the day
// counter keeps its total); a gap longer than Config.HeartbeatMaxGap adds
// nothing. The first heartbeat of a session records zero seconds. Once the
// session reaches Config.OnlineReminder a single 'online_time' reminder is
// written per session; later heartbeats never duplicate it.
//
// Heartbeats are serialised per tenant, user and session with an advisory lock
// so concurrent retries of the same beat cannot count the interval twice.
func (s *Service) RecordActivity(ctx context.Context, tenantID, userID, sessionID string) ([]Reminder, error) {
	if err := validateRestrictionIDs(tenantID, userID); err != nil {
		return nil, err
	}
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}

	err := s.withSessionTx(ctx, tenantID, userID, sessionID, func(tx pgx.Tx) error {
		// The clock is read after the lock: a caller that waited must observe
		// the heartbeat committed by the caller it waited for, so the gap it
		// counts starts after that heartbeat.
		now := s.now()

		session, found, err := s.readUsageSession(ctx, tx, tenantID, userID, sessionID, now)
		if err != nil {
			return err
		}
		if !found {
			// First heartbeat: nothing has elapsed yet, but last_counted_at is
			// armed with now so the next heartbeat counts its own gap.
			if _, err := tx.Exec(ctx, `INSERT INTO rg_usage_sessions
					(tenant_id, user_id, client_session_id, online_seconds, last_heartbeat_at, last_counted_at)
				VALUES ($1, $2, $3, 0, $4, $4)`, tenantID, userID, sessionID, now); err != nil {
				return fmt.Errorf("responsible: insert usage session: %w", err)
			}
			session.onlineSeconds = 0
		} else {
			session.onlineSeconds += session.delta
			if _, err := tx.Exec(ctx, `UPDATE rg_usage_sessions
					SET online_seconds=$4, last_heartbeat_at=$5, last_counted_at=$5
				WHERE tenant_id=$1 AND user_id=$2 AND client_session_id=$3`,
				tenantID, userID, sessionID, session.onlineSeconds, now); err != nil {
				return fmt.Errorf("responsible: update usage session: %w", err)
			}
		}

		if _, err := tx.Exec(ctx, `INSERT INTO rg_usage_daily
				(tenant_id, user_id, usage_date, online_seconds, last_heartbeat_at)
			VALUES ($1, $2, $3::date, $4, $5)
			ON CONFLICT (tenant_id, user_id, usage_date) DO UPDATE
			SET online_seconds = rg_usage_daily.online_seconds + EXCLUDED.online_seconds,
			    last_heartbeat_at = EXCLUDED.last_heartbeat_at`,
			tenantID, userID, now.Format("2006-01-02"), session.delta, now); err != nil {
			return fmt.Errorf("responsible: upsert daily usage: %w", err)
		}

		if s.cfg.OnlineReminder > 0 && session.onlineSeconds >= int64(s.cfg.OnlineReminder/time.Second) {
			if _, err := insertReminder(ctx, tx, tenantID, userID,
				reminderKindOnlineTime, onlinePeriodKey(sessionID), now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return queryUnackedReminders(ctx, s.pool, tenantID, userID)
}

// usageSession is the heartbeat state of one client session after the current
// heartbeat has been applied.
type usageSession struct {
	onlineSeconds int64
	delta         int64
}

// readUsageSession loads and locks one session row and computes what the
// heartbeat at now adds. found is false when the session does not exist yet.
func (s *Service) readUsageSession(ctx context.Context, tx pgx.Tx, tenantID, userID, sessionID string, now time.Time) (usageSession, bool, error) {
	var (
		online      int64
		lastBeat    time.Time
		lastCounted *time.Time
	)
	err := tx.QueryRow(ctx, `SELECT online_seconds, last_heartbeat_at, last_counted_at
		FROM rg_usage_sessions
		WHERE tenant_id=$1 AND user_id=$2 AND client_session_id=$3
		FOR UPDATE`, tenantID, userID, sessionID).
		Scan(&online, &lastBeat, &lastCounted)
	if errors.Is(err, pgx.ErrNoRows) {
		return usageSession{}, false, nil
	}
	if err != nil {
		return usageSession{}, false, fmt.Errorf("responsible: read usage session: %w", err)
	}

	delta, restarted := heartbeatDelta(now, lastBeat, lastCounted, s.cfg)
	if restarted {
		// An idle session starts a new count; the daily total is unaffected.
		online = 0
	}
	return usageSession{onlineSeconds: online, delta: delta}, true, nil
}

// heartbeatDelta returns how many whole seconds the heartbeat at now adds to the
// session and whether the session restarted because it was idle for longer than
// the active window.
func heartbeatDelta(now, lastBeat time.Time, lastCounted *time.Time, cfg Config) (delta int64, restarted bool) {
	gap := now.Sub(lastBeat)
	if gap > cfg.SessionActiveWindow {
		return 0, true
	}
	if lastCounted == nil {
		return 0, false
	}
	counted := now.Sub(*lastCounted)
	if counted <= 0 || counted > cfg.HeartbeatMaxGap {
		return 0, false
	}
	return int64(counted / time.Second), false
}

// sessionLockKey builds the advisory-lock key of one tenant, user and session.
// The identifiers are length-prefixed so no combination of them can produce the
// same key as another combination.
func sessionLockKey(tenantID, userID, sessionID string) string {
	return fmt.Sprintf("rg-session:%d:%s:%d:%s:%s", len(tenantID), tenantID, len(userID), userID, sessionID)
}

// withSessionTx runs fn inside a transaction holding the advisory lock for one
// tenant, user and client session.
func (s *Service) withSessionTx(ctx context.Context, tenantID, userID, sessionID string, fn func(pgx.Tx) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("responsible: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		sessionLockKey(tenantID, userID, sessionID)); err != nil {
		return fmt.Errorf("responsible: lock session: %w", err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("responsible: commit: %w", err)
	}
	return nil
}
