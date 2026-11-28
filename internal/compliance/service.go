package compliance

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"bcgame/internal/risk"
)

// Clock supplies the current time for withdrawal windows.
type Clock interface {
	Now() time.Time
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// Option configures a Service.
type Option func(*Service)

// WithClock overrides the wall clock used to evaluate withdrawal windows.
func WithClock(clock Clock) Option {
	return func(s *Service) { s.clock = clock }
}

// Service evaluates the read-only pre-withdrawal compliance chain.
type Service struct {
	pool    *pgxpool.Pool
	cfg     Config
	sources Sources
	clock   Clock
}

// NewService constructs a withdrawal compliance service.
func NewService(pool *pgxpool.Pool, cfg Config, sources Sources, opts ...Option) *Service {
	if cfg.Window <= 0 {
		cfg.Window = 24 * time.Hour
	}
	s := &Service{pool: pool, cfg: cfg, sources: sources, clock: systemClock{}}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *Service) now() time.Time {
	return s.clock.Now().UTC()
}

// Check rejects a withdrawal at the first violated rule.
func (s *Service) Check(ctx context.Context, req Request) error {
	if err := validateRequest(req); err != nil {
		return err
	}
	if s.cfg.MinKYCLevel > 0 && s.sources.KYC != nil {
		level, err := s.sources.KYC.GetKYCStatus(ctx, req.UserID)
		if err != nil {
			return fmt.Errorf("compliance: get KYC status: %w", err)
		}
		if level < s.cfg.MinKYCLevel {
			return &Violation{Code: CodeKYCRequired, HTTPStatus: http.StatusUnprocessableEntity}
		}
	}
	if s.cfg.Require2FA && s.sources.TwoFA != nil {
		enabled, err := s.sources.TwoFA.Get2FAStatus(ctx, req.TenantID, req.UserID)
		if err != nil {
			return fmt.Errorf("compliance: get 2FA status: %w", err)
		}
		if !enabled {
			return &Violation{Code: CodeTOTPRequired, HTTPStatus: http.StatusUnprocessableEntity}
		}
	}
	if s.sources.Wagering != nil {
		outstanding, err := s.sources.Wagering.OutstandingWagering(ctx, req.TenantID, req.UserID, req.Currency)
		if err != nil {
			return fmt.Errorf("compliance: get outstanding wagering: %w", err)
		}
		if outstanding > 0 {
			return &Violation{Code: CodeWageringUnfulfilled, HTTPStatus: http.StatusUnprocessableEntity}
		}
	}
	if s.cfg.MaxPerTxMinor > 0 && req.AmountMinor > s.cfg.MaxPerTxMinor {
		return &Violation{Code: CodeLimitExceeded, HTTPStatus: http.StatusUnprocessableEntity}
	}
	if s.cfg.MaxDailyMinor > 0 || s.cfg.MaxPerWindow > 0 {
		if s.pool == nil {
			return fmt.Errorf("compliance: database pool is required for withdrawal limits")
		}
		now := s.now()
		if s.cfg.MaxDailyMinor > 0 {
			var dailyTotal int64
			if err := s.pool.QueryRow(ctx, `
				SELECT COALESCE(SUM(amount_minor), 0)
				FROM withdrawal_orders
				WHERE tenant_id = $1 AND user_id = $2 AND currency = $3
				  AND status IN (1, 2, 3, 4, 5)
				  AND created_at >= $4`,
				req.TenantID, req.UserID, req.Currency, now.Add(-24*time.Hour)).Scan(&dailyTotal); err != nil {
				return fmt.Errorf("compliance: sum daily withdrawals: %w", err)
			}
			if dailyTotal > s.cfg.MaxDailyMinor-req.AmountMinor {
				return &Violation{Code: CodeLimitExceeded, HTTPStatus: http.StatusUnprocessableEntity}
			}
		}
		if s.cfg.MaxPerWindow > 0 {
			var windowCount int64
			if err := s.pool.QueryRow(ctx, `
				SELECT COUNT(*)
				FROM withdrawal_orders
				WHERE tenant_id = $1 AND user_id = $2 AND currency = $3
				  AND status IN (1, 2, 3, 4, 5)
				  AND created_at >= $4`,
				req.TenantID, req.UserID, req.Currency, now.Add(-s.cfg.Window)).Scan(&windowCount); err != nil {
				return fmt.Errorf("compliance: count window withdrawals: %w", err)
			}
			if windowCount >= int64(s.cfg.MaxPerWindow) {
				return &Violation{Code: CodeTooFrequent, HTTPStatus: http.StatusTooManyRequests}
			}
		}
	}
	if s.sources.Risk != nil {
		decision, err := s.sources.Risk.Evaluate(ctx, risk.Request{
			TenantID: req.TenantID, UserID: req.UserID, IP: req.IP, DeviceID: req.DeviceID,
			Scene: "withdraw", AmountMinor: req.AmountMinor, Currency: req.Currency,
		})
		if err != nil {
			return fmt.Errorf("compliance: evaluate withdrawal risk: %w", err)
		}
		switch decision.Action {
		case risk.Deny:
			return &Violation{Code: CodeRiskDenied, HTTPStatus: http.StatusForbidden}
		case risk.Review:
			return &Violation{Code: CodeRiskReview, HTTPStatus: http.StatusForbidden}
		}
	}
	return nil
}
