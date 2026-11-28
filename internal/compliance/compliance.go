// Package compliance enforces the pre-withdrawal rule chain: KYC level,
// two-factor authentication, outstanding wagering, amount/frequency limits
// and risk screening. It is a read-only policy gate: it never mutates the
// withdrawal domain, so callers may re-run it safely.
package compliance

import (
	"context"
	"fmt"
	"strings"
	"time"

	"bcgame/internal/risk"
)

// Violation codes returned by the withdrawal compliance chain.
const (
	CodeKYCRequired         = "KYC_REQUIRED"
	CodeTOTPRequired        = "TOTP_REQUIRED"
	CodeWageringUnfulfilled = "WAGERING_UNFULFILLED"
	CodeLimitExceeded       = "LIMIT_EXCEEDED"
	CodeTooFrequent         = "TOO_FREQUENT"
	CodeRiskDenied          = "RISK_DENIED"
	CodeRiskReview          = "RISK_REVIEW"
)

// Config holds policy thresholds. Zero thresholds disable the rule so an
// unconfigured deployment degrades to "no extra restrictions" instead of
// blocking every withdrawal.
type Config struct {
	MinKYCLevel   int16         // below this level → KYC_REQUIRED; 0 disables the check
	Require2FA    bool          // enabled 2FA required → TOTP_REQUIRED
	MaxPerTxMinor int64         // per-withdrawal cap; applies when > 0
	MaxDailyMinor int64         // rolling 24h cap; applies when > 0
	MaxPerWindow  int           // withdrawal count cap inside Window; 0 disables
	Window        time.Duration // frequency window, defaults to 24h
}

// KYCSource reports the user's verified KYC level.
type KYCSource interface {
	GetKYCStatus(ctx context.Context, userID string) (int16, error)
}

// TwoFASource reports whether the user has an active second factor.
type TwoFASource interface {
	Get2FAStatus(ctx context.Context, tenantID, userID string) (enabled bool, err error)
}

// WageringSource reports the turnover still required before a bonus becomes
// withdrawable (W13 promo contract). A positive value blocks withdrawal.
type WageringSource interface {
	OutstandingWagering(ctx context.Context, tenantID, userID, currency string) (int64, error)
}

// RiskEvaluator is the subset of the risk engine used by the chain.
type RiskEvaluator interface {
	Evaluate(ctx context.Context, req risk.Request) (risk.Decision, error)
}

// Sources bundles the external lookups required by Check. A nil entry skips
// the corresponding rule; deployments must wire every configured rule.
type Sources struct {
	KYC      KYCSource
	TwoFA    TwoFASource
	Wagering WageringSource
	Risk     RiskEvaluator
}

// Request describes one withdrawal attempt under evaluation.
type Request struct {
	TenantID    string
	UserID      string
	Currency    string
	AmountMinor int64
	IP          string
	DeviceID    string
}

// Violation is a policy rejection carrying the stable API error code and the
// HTTP status the gateway should use. It implements error.
type Violation struct {
	Code       string
	HTTPStatus int
}

// Error renders the violation as "compliance: <code>".
func (v *Violation) Error() string {
	return fmt.Sprintf("compliance: %s", v.Code)
}

func validateRequest(req Request) error {
	if strings.TrimSpace(req.TenantID) == "" {
		return fmt.Errorf("compliance: tenant_id is required")
	}
	if strings.TrimSpace(req.UserID) == "" {
		return fmt.Errorf("compliance: user_id is required")
	}
	if strings.TrimSpace(req.Currency) == "" {
		return fmt.Errorf("compliance: currency is required")
	}
	if req.AmountMinor <= 0 {
		return fmt.Errorf("compliance: amount_minor must be positive")
	}
	return nil
}
