package gateway

import (
	"fmt"
	"strconv"
	"time"

	"bcgame/internal/api"
)

const (
	defaultTenant   = "t1"
	defaultCurrency = "CNY"
)

// Environment variables overriding the L1 rate-limit defaults (06: parameters
// come from deployment configuration, code only carries fallbacks).
const (
	envTenantRate  = "GATEWAY_RATE_TENANT_PER_SECOND"
	envTenantBurst = "GATEWAY_RATE_TENANT_BURST"
	envUserRate    = "GATEWAY_RATE_USER_PER_SECOND"
	envUserBurst   = "GATEWAY_RATE_USER_BURST"
	envIPRate      = "GATEWAY_RATE_IP_PER_SECOND"
	envIPBurst     = "GATEWAY_RATE_IP_BURST"
)

// Config carries the gateway's deployment parameters. Data-source locations
// stay with the command that opens the pools.
type Config struct {
	// DefaultTenant applies when a public request omits tenant_id.
	DefaultTenant string
	// DefaultCurrency is used for the lazily created primary wallet.
	DefaultCurrency string
	// RateLimits are the token-bucket parameters checked on every request.
	RateLimits api.RateLimitConfig
	// AuthRateLimit is the stricter per-IP bucket for login and refresh.
	AuthRateLimit api.RateLimit
	// AdminToken and AdminActor configure the existing admin Bearer guard.
	AdminToken string
	AdminActor string
	// WithdrawStepUpThresholdMinor requires an unused TOTP code from users
	// with active TOTP when amount_minor reaches this threshold. Zero always
	// requires step-up for those users.
	WithdrawStepUpThresholdMinor int64
	// ChainReadyScanMaxAge and ChainReadySweepMaxAge bound how stale the chain
	// scan and sweep heartbeats may be before the gateway stops issuing
	// collection addresses. Both must be positive.
	ChainReadyScanMaxAge  time.Duration
	ChainReadySweepMaxAge time.Duration
}

// DefaultChainReadyMaxAge is the fallback window for both chain readiness
// heartbeats (deployment overrides via CHAIN_READY_SCAN_MAX_AGE /
// CHAIN_READY_SWEEP_MAX_AGE).
const DefaultChainReadyMaxAge = 10 * time.Minute

// DefaultConfig returns the code-level L1 defaults.
func DefaultConfig() Config {
	return Config{
		DefaultTenant:   defaultTenant,
		DefaultCurrency: defaultCurrency,
		RateLimits: api.RateLimitConfig{
			Tenant: api.RateLimit{RatePerSecond: 200, Burst: 400},
			User:   api.RateLimit{RatePerSecond: 20, Burst: 40},
			IP:     api.RateLimit{RatePerSecond: 100, Burst: 200},
		},
		AuthRateLimit: api.RateLimit{RatePerSecond: 5, Burst: 10},
		AdminActor:    "gateway-admin",

		ChainReadyScanMaxAge:  DefaultChainReadyMaxAge,
		ChainReadySweepMaxAge: DefaultChainReadyMaxAge,
	}
}

// RateLimitsFromEnv overlays the GATEWAY_RATE_* environment variables on the
// defaults and validates the result.
func RateLimitsFromEnv(getenv func(string) string) (api.RateLimitConfig, error) {
	cfg := DefaultConfig().RateLimits
	limits := []struct {
		rateVar, burstVar string
		limit             *api.RateLimit
	}{
		{envTenantRate, envTenantBurst, &cfg.Tenant},
		{envUserRate, envUserBurst, &cfg.User},
		{envIPRate, envIPBurst, &cfg.IP},
	}
	for _, l := range limits {
		if raw := getenv(l.rateVar); raw != "" {
			value, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				return api.RateLimitConfig{}, fmt.Errorf("gateway: %s: %w", l.rateVar, err)
			}
			l.limit.RatePerSecond = value
		}
		if raw := getenv(l.burstVar); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil {
				return api.RateLimitConfig{}, fmt.Errorf("gateway: %s: %w", l.burstVar, err)
			}
			l.limit.Burst = value
		}
	}
	if err := cfg.Validate(); err != nil {
		return api.RateLimitConfig{}, err
	}
	return cfg, nil
}
