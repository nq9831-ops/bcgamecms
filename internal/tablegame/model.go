package tablegame

import (
	"context"
	"io"
	"time"

	"bcgame/internal/ledger"
)

// RoundSpec describes a scheduled table round.
type RoundSpec struct {
	ID       string
	TenantID string
	TableID  string
	GameID   string
	RoundNo  int64
	OpenedAt time.Time
	LockAt   time.Time
	DrawAt   time.Time
}

// SealedResult is immutable once written. Draw is the authoritative payload;
// Outcome is derived from it by the rule engine.
type SealedResult struct {
	Draw         Draw      `json:"draw"`
	Outcome      Outcome   `json:"outcome"`
	Hash         string    `json:"hash"`
	SealedAt     time.Time `json:"sealed_at"`
	ShoeID       string    `json:"shoe_id,omitempty"`
	ShoePosition int       `json:"shoe_position"`
}

// Round is the table-round DTO returned by lifecycle and query APIs.
type Round struct {
	ID           string        `json:"id"`
	TenantID     string        `json:"tenant_id"`
	TableID      string        `json:"table_id"`
	GameID       string        `json:"game_id"`
	RoundNo      int64         `json:"round_no"`
	Status       RoundStatus   `json:"status"`
	OpenedAt     time.Time     `json:"opened_at"`
	LockAt       time.Time     `json:"lock_at"`
	DrawAt       *time.Time    `json:"draw_at,omitempty"`
	SealedAt     *time.Time    `json:"sealed_at,omitempty"`
	SettledAt    *time.Time    `json:"settled_at,omitempty"`
	VoidedAt     *time.Time    `json:"voided_at,omitempty"`
	Result       *SealedResult `json:"result,omitempty"`
	ShoeID       string        `json:"shoe_id,omitempty"`
	ShoePosition int           `json:"shoe_position"`
}

// BetRequest is the client-controlled portion of a table bet. Odds and game
// identity are always derived server-side from the round.
type BetRequest struct {
	UserID         string
	Selection      string
	StakeMinor     int64
	IdempotencyKey string
}

// SettleStats summarizes one settlement attempt.
type SettleStats struct {
	Scanned int
	Settled int
	Errors  int
}

// VoidStats summarizes one void/refund attempt.
type VoidStats struct {
	Scanned  int
	Refunded int
	Reversed int
	Errors   int
}

// ResultPage is a newest-first result query DTO.
type ResultPage struct {
	Results []Round `json:"results"`
}

// RoadDTO is the bead-road query DTO.
type RoadDTO struct {
	Game   GameType    `json:"game"`
	Points []RoadPoint `json:"points"`
}

// DrawLifecycle is the W43 integration seam. W43 owns scheduling and invokes
// these methods; tablegame owns RNG, sealing, betting closure, and settlement.
type DrawLifecycle interface {
	OpenRound(ctx context.Context, tenantID, roundID string) (Round, error)
	LockRound(ctx context.Context, tenantID, roundID string) (Round, error)
	DrawRound(ctx context.Context, tenantID, roundID string) (Round, error)
	SettleRound(ctx context.Context, lg *ledger.Store, tenantID, roundID string) (SettleStats, error)
	VoidRound(ctx context.Context, lg *ledger.Store, tenantID, roundID string) (VoidStats, error)
}

// DrawProvider is an optional pre-draw hook for W43. It cannot provide or
// mutate the result; the built-in server RNG remains authoritative.
type DrawProvider interface {
	BeforeDraw(ctx context.Context, round Round) error
}

// BetPolicy gates new bets. The responsible-gambling service satisfies it; it
// runs after idempotent replay resolution and before the claim/freeze, so a
// same-key retry returns the original bet even if a limit was added since.
type BetPolicy interface {
	CheckBet(ctx context.Context, tenantID, userID, currency string, stakeMinor int64) error
}

// Option configures a Store.
type Option func(*Store)

// WithBetPolicy installs the responsible-gambling gate used by PlaceBet.
func WithBetPolicy(policy BetPolicy) Option {
	return func(s *Store) { s.betPolicy = policy }
}

// WithGameCatalog installs the catalog gate used by PlaceBet.
func WithGameCatalog(catalog AcceptanceCatalog) Option {
	return func(s *Store) { s.catalog = catalog }
}

// WithRandom injects the server-side random source. Production uses the
// default crypto/rand.Reader; tests use it only to make draws reproducible.
func WithRandom(r io.Reader) Option {
	return func(s *Store) {
		if r != nil {
			s.random = r
		}
	}
}

// WithDrawProvider installs the W43 pre-draw hook.
func WithDrawProvider(provider DrawProvider) Option {
	return func(s *Store) { s.drawProvider = provider }
}
