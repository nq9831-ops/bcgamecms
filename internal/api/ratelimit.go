package api

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// RateLimit is one token bucket: sustained RatePerSecond with Burst capacity.
type RateLimit struct {
	RatePerSecond float64 `json:"ratePerSecond"`
	Burst         int     `json:"burst"`
}

func (r RateLimit) validate(dim string) error {
	if r.RatePerSecond <= 0 {
		return fmt.Errorf("api: rate limit %s.ratePerSecond must be positive", dim)
	}
	if r.Burst < 1 {
		return fmt.Errorf("api: rate limit %s.burst must be >= 1", dim)
	}
	return nil
}

// RateLimitConfig holds the three dimensions from 08 §6.3: tenant, user and
// IP. Every dimension is checked independently; a request is rejected when any
// bucket is empty.
type RateLimitConfig struct {
	Tenant RateLimit `json:"tenant"`
	User   RateLimit `json:"user"`
	IP     RateLimit `json:"ip"`
}

// Validate rejects configurations that could disable a dimension by accident.
func (c RateLimitConfig) Validate() error {
	if err := c.Tenant.validate("tenant"); err != nil {
		return err
	}
	if err := c.User.validate("user"); err != nil {
		return err
	}
	return c.IP.validate("ip")
}

// Decision is the outcome of a limiter check.
type Decision struct {
	Allowed    bool
	Limit      int
	Remaining  int
	RetryAfter time.Duration
	Reset      time.Time
}

type bucketKey struct {
	dim string
	key string
}

type bucket struct {
	tokens float64
	last   time.Time
}

const (
	limiterSweepEvery = 4096
	limiterIdleTTL    = 10 * time.Minute
)

// Limiter is a process-local token-bucket limiter. The 08 design syncs local
// buckets with Redis in production; this in-memory version is the local half
// and needs no external dependency.
type Limiter struct {
	cfg     RateLimitConfig
	now     func() time.Time
	mu      sync.Mutex
	buckets map[bucketKey]*bucket
	calls   int
}

// NewLimiter builds a limiter. Invalid dimensions are treated as disabled;
// callers validate the config at startup (RateLimitConfig.Validate).
func NewLimiter(cfg RateLimitConfig) *Limiter {
	return &Limiter{
		cfg:     cfg,
		now:     time.Now,
		buckets: make(map[bucketKey]*bucket),
	}
}

// Allow consumes one token from every resolvable dimension.
func (l *Limiter) Allow(tenantID, userID, ip string) Decision {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	l.sweep(now)

	dims := [3]struct {
		name  string
		key   string
		limit RateLimit
	}{
		{"tenant", tenantID, l.cfg.Tenant},
		{"user", userID, l.cfg.User},
		{"ip", ip, l.cfg.IP},
	}
	for _, d := range dims {
		if d.key == "" || d.limit.RatePerSecond <= 0 || d.limit.Burst < 1 {
			continue
		}
		if ok, retry := l.take(d.name, d.key, d.limit, now); !ok {
			return Decision{
				Allowed:    false,
				Limit:      d.limit.Burst,
				Remaining:  0,
				RetryAfter: retry,
				Reset:      now.Add(retry),
			}
		}
	}
	return Decision{Allowed: true}
}

func (l *Limiter) take(dim, key string, limit RateLimit, now time.Time) (bool, time.Duration) {
	bk := bucketKey{dim: dim, key: key}
	b, ok := l.buckets[bk]
	if !ok {
		b = &bucket{tokens: float64(limit.Burst), last: now}
		l.buckets[bk] = b
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = math.Min(float64(limit.Burst), b.tokens+elapsed*limit.RatePerSecond)
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	retry := time.Duration((1 - b.tokens) / limit.RatePerSecond * float64(time.Second))
	if retry < time.Second {
		retry = time.Second
	}
	return false, retry
}

// sweep drops buckets that have been idle long enough to be indistinguishable
// from new ones, keeping memory bounded under IP churn.
func (l *Limiter) sweep(now time.Time) {
	l.calls++
	if l.calls%limiterSweepEvery != 0 {
		return
	}
	for k, b := range l.buckets {
		var burst int
		switch k.dim {
		case "tenant":
			burst = l.cfg.Tenant.Burst
		case "user":
			burst = l.cfg.User.Burst
		default:
			burst = l.cfg.IP.Burst
		}
		if now.Sub(b.last) > limiterIdleTTL && b.tokens >= float64(burst) {
			delete(l.buckets, k)
		}
	}
}

// Middleware rejects requests over any dimension with a 429 envelope and the
// retry headers from 08 §6.5.
func (l *Limiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identity, _ := IdentityFromContext(r.Context())
		d := l.Allow(identity.TenantID, identity.UserID, ClientIP(r))
		if !d.Allowed {
			retrySeconds := int(math.Ceil(d.RetryAfter.Seconds()))
			if retrySeconds < 1 {
				retrySeconds = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(retrySeconds))
			w.Header().Set("X-RateLimit-Limit", strconv.Itoa(d.Limit))
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(d.Reset.Unix(), 10))
			WriteError(w, r, http.StatusTooManyRequests, CodeRateLimited, "too many requests")
			return
		}
		next.ServeHTTP(w, r)
	})
}
