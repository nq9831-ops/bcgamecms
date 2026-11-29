// Package slot implements the shared, server-authoritative slot engine used by
// fruit-machine and mahjong. It deliberately has no player, round or spin input
// in outcome generation: the only random input is crypto/rand after bet acceptance.
package slot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	FruitMachineGameID = "fruit-machine"
	MahjongGameID      = "mahjong"

	minRTPBps        = 9000
	maxRTPBps        = 9800
	minHitBps        = 100
	maxHitBps        = 8000
	mathToleranceBps = 2.0
	payoutScaleBps   = 10_000
	defaultStakeUnit = 10_000
)

// SymbolConfig is an original symbol and its weighted three-of-a-kind prize.
// Weight is the relative CSPRNG weight on each of the three reels.
type SymbolConfig struct {
	ID                  string `json:"id"`
	Label               string `json:"label"`
	Weight              int    `json:"weight"`
	TripleMultiplierBps int64  `json:"triple_multiplier_bps"`
	Jackpot             bool   `json:"jackpot"`
}

// Config is one immutable rule version. PrizePoolMinor is the maximum aggregate
// prize budget for a single spin; stakes whose worst-case prize exceeds it are
// rejected before acceptance, so the cap never changes the configured RTP.
// StakeUnitMinor is a positive multiple of 10000, making every allowed per-line
// stake * multiplier_bps / 10000 payout exact rather than rounded down.
type Config struct {
	GameID         string         `json:"game_id"`
	TargetRTPBps   int            `json:"target_rtp_bps"`
	TargetHitBps   int            `json:"target_hit_bps"`
	Volatility     string         `json:"volatility"`
	Enabled        bool           `json:"enabled"`
	Displayed      bool           `json:"displayed"`
	PrizePoolMinor int64          `json:"prize_pool_minor"`
	StakeUnitMinor int64          `json:"stake_unit_minor"`
	Symbols        []SymbolConfig `json:"symbols"`
}

// VersionedConfig is the persisted representation of an append-only rule version.
type VersionedConfig struct {
	ID         string    `json:"id"`
	TenantID   string    `json:"tenant_id"`
	Version    int64     `json:"version"`
	ConfigHash string    `json:"config_hash"`
	CreatedAt  time.Time `json:"created_at"`
	Config
}

// MathReport is an exact enumeration over the three-reel probability model.
type MathReport struct {
	GameID           string  `json:"game_id"`
	ConfigHash       string  `json:"config_hash"`
	RTP              float64 `json:"rtp"`
	RTPBps           float64 `json:"rtp_bps"`
	HitFrequency     float64 `json:"hit_frequency"`
	HitBps           float64 `json:"hit_bps"`
	TargetRTPBps     int     `json:"target_rtp_bps"`
	TargetHitBps     int     `json:"target_hit_bps"`
	StakeUnitMinor   int64   `json:"stake_unit_minor"`
	Paylines         int     `json:"paylines"`
	SymbolOutcomes   int     `json:"symbol_outcomes"`
	MaxMinMultiplier float64 `json:"max_min_multiplier"`
	Volatility       string  `json:"volatility"`
}

// SimulationReport summarizes independent spins using the same generator and
// evaluator as production. Standard errors make convergence testable rather
// than relying on a fixed, flaky percentage band.
type SimulationReport struct {
	GameID       string  `json:"game_id"`
	Spins        int     `json:"spins"`
	RTP          float64 `json:"rtp"`
	RTPStdErr    float64 `json:"rtp_std_err"`
	HitFrequency float64 `json:"hit_frequency"`
	HitStdErr    float64 `json:"hit_std_err"`
	Hits         int64   `json:"hits"`
	PayoutMinor  int64   `json:"payout_minor"`
	StakeMinor   int64   `json:"stake_minor"`
}

// DefaultConfig returns the original fruit-machine or mahjong rule set. The
// identifiers and labels are theme names only; no commercial game assets or
// commercial symbol artwork are embedded or referenced.
func DefaultConfig(gameID string) (Config, error) {
	switch gameID {
	case FruitMachineGameID:
		return Config{
			GameID: gameID, TargetRTPBps: 9590, TargetHitBps: 712,
			Volatility: "medium", Enabled: true, Displayed: true, PrizePoolMinor: 1_000_000_000_000, StakeUnitMinor: defaultStakeUnit,
			Symbols: []SymbolConfig{
				{ID: "comet_seven", Label: "Comet Seven", Weight: 3, TripleMultiplierBps: 599255, Jackpot: true},
				{ID: "citrus_sun", Label: "Citrus Sun", Weight: 3, TripleMultiplierBps: 234084},
				{ID: "melon_bell", Label: "Melon Bell", Weight: 4, TripleMultiplierBps: 276994},
				{ID: "berry_crown", Label: "Berry Crown", Weight: 5, TripleMultiplierBps: 243361},
				{ID: "plum_lantern", Label: "Plum Lantern", Weight: 2, TripleMultiplierBps: 294739},
				{ID: "star_fruit", Label: "Star Fruit", Weight: 8, TripleMultiplierBps: 66115},
				{ID: "leaf_ribbon", Label: "Leaf Ribbon", Weight: 5, TripleMultiplierBps: 184275},
				{ID: "moon_berry", Label: "Moon Berry", Weight: 7, TripleMultiplierBps: 93375},
			},
		}, nil
	case MahjongGameID:
		return Config{
			GameID: gameID, TargetRTPBps: 9600, TargetHitBps: 712,
			Volatility: "high", Enabled: true, Displayed: true, PrizePoolMinor: 1_000_000_000_000, StakeUnitMinor: defaultStakeUnit,
			Symbols: []SymbolConfig{
				{ID: "orchid_tile", Label: "Orchid Tile", Weight: 2, TripleMultiplierBps: 2691286, Jackpot: true},
				{ID: "east_wind", Label: "East Wind", Weight: 2, TripleMultiplierBps: 148328},
				{ID: "bamboo_knot", Label: "Bamboo Knot", Weight: 6, TripleMultiplierBps: 135730},
				{ID: "red_dragon", Label: "Red Dragon", Weight: 7, TripleMultiplierBps: 153640},
				{ID: "green_dragon", Label: "Green Dragon", Weight: 5, TripleMultiplierBps: 58719},
				{ID: "south_wind", Label: "South Wind", Weight: 3, TripleMultiplierBps: 195453},
				{ID: "north_wind", Label: "North Wind", Weight: 4, TripleMultiplierBps: 140068},
				{ID: "white_tile", Label: "White Tile", Weight: 7, TripleMultiplierBps: 66962},
			},
		}, nil
	default:
		return Config{}, fmt.Errorf("slot: unsupported game_id %q", gameID)
	}
}

// Analyze computes exact RTP and hit frequency using the same integer per-line
// payout as evaluateGrid at the configuration's minimum allowed stake. The three
// horizontal paylines use disjoint cells, so RTP is linear and the no-hit
// probability is the product of the three independent no-triple probabilities.
func Analyze(cfg Config) (MathReport, error) {
	if err := validateShape(cfg); err != nil {
		return MathReport{}, err
	}
	totalWeight := 0
	for _, symbol := range cfg.Symbols {
		totalWeight += symbol.Weight
	}
	if totalWeight <= 0 {
		return MathReport{}, errors.New("slot: total symbol weight must be positive")
	}
	var rtp float64
	tripleProbability := 0.0
	minMultiplier := math.Inf(1)
	maxMultiplier := 0.0
	outcomes := 1
	for i := 0; i < 3; i++ {
		outcomes *= len(cfg.Symbols)
	}
	for _, symbol := range cfg.Symbols {
		probability := math.Pow(float64(symbol.Weight)/float64(totalWeight), 3)
		linePayout, err := multiplyStake(cfg.StakeUnitMinor, symbol.TripleMultiplierBps)
		if err != nil {
			return MathReport{}, fmt.Errorf("slot: analyze symbol %q payout: %w", symbol.ID, err)
		}
		rtp += 3 * probability * float64(linePayout) / float64(cfg.StakeUnitMinor)
		tripleProbability += probability
		multiplier := float64(symbol.TripleMultiplierBps)
		minMultiplier = math.Min(minMultiplier, multiplier)
		maxMultiplier = math.Max(maxMultiplier, multiplier)
	}
	rowNoHit := 1 - tripleProbability
	return MathReport{
		GameID: cfg.GameID, ConfigHash: ConfigHash(cfg), RTP: rtp, RTPBps: rtp * 10_000,
		HitFrequency: 1 - math.Pow(rowNoHit, 3), HitBps: (1 - math.Pow(rowNoHit, 3)) * 10_000,
		TargetRTPBps: cfg.TargetRTPBps, TargetHitBps: cfg.TargetHitBps, StakeUnitMinor: cfg.StakeUnitMinor,
		Paylines: 3, SymbolOutcomes: outcomes, MaxMinMultiplier: maxMultiplier / minMultiplier,
		Volatility: cfg.Volatility,
	}, nil
}

// ValidateConfig rejects out-of-policy targets and paytables whose exact math
// does not match the declared targets within two basis points.
func ValidateConfig(cfg Config) (MathReport, error) {
	report, err := Analyze(cfg)
	if err != nil {
		return MathReport{}, err
	}
	if math.Abs(report.RTPBps-float64(cfg.TargetRTPBps)) > mathToleranceBps {
		return MathReport{}, fmt.Errorf("slot: rtp mismatch: exact %.6f bps, target %d", report.RTPBps, cfg.TargetRTPBps)
	}
	if math.Abs(report.HitBps-float64(cfg.TargetHitBps)) > mathToleranceBps {
		return MathReport{}, fmt.Errorf("slot: hit mismatch: exact %.6f bps, target %d", report.HitBps, cfg.TargetHitBps)
	}
	var maxSpread float64
	switch cfg.Volatility {
	case "low":
		maxSpread = 2
	case "medium":
		maxSpread = 10
	case "high":
		maxSpread = 1000
	}
	if report.MaxMinMultiplier > maxSpread {
		return MathReport{}, fmt.Errorf("slot: volatility %q cannot describe multiplier spread %.4f", cfg.Volatility, report.MaxMinMultiplier)
	}
	return report, nil
}

func validateShape(cfg Config) error {
	if cfg.GameID != FruitMachineGameID && cfg.GameID != MahjongGameID {
		return fmt.Errorf("slot: unsupported game_id %q", cfg.GameID)
	}
	if cfg.TargetRTPBps < minRTPBps || cfg.TargetRTPBps > maxRTPBps {
		return fmt.Errorf("slot: target_rtp_bps must be between %d and %d", minRTPBps, maxRTPBps)
	}
	if cfg.TargetHitBps < minHitBps || cfg.TargetHitBps > maxHitBps {
		return fmt.Errorf("slot: target_hit_bps must be between %d and %d", minHitBps, maxHitBps)
	}
	if cfg.Volatility != "low" && cfg.Volatility != "medium" && cfg.Volatility != "high" {
		return fmt.Errorf("slot: volatility must be low, medium or high")
	}
	if cfg.PrizePoolMinor <= 0 {
		return errors.New("slot: prize_pool_minor must be positive")
	}
	if err := validateStakeUnit(cfg, cfg.StakeUnitMinor); err != nil {
		return err
	}
	if len(cfg.Symbols) < 2 || len(cfg.Symbols) > 32 {
		return errors.New("slot: symbols must contain between 2 and 32 entries")
	}
	seen := make(map[string]bool, len(cfg.Symbols))
	jackpots := 0
	totalWeight := 0
	maxInt := int(^uint(0) >> 1)
	for _, symbol := range cfg.Symbols {
		if symbol.ID == "" || strings.TrimSpace(symbol.ID) != symbol.ID {
			return errors.New("slot: symbol id must be non-empty and trimmed")
		}
		if seen[symbol.ID] {
			return fmt.Errorf("slot: duplicate symbol %q", symbol.ID)
		}
		seen[symbol.ID] = true
		if strings.TrimSpace(symbol.Label) == "" {
			return fmt.Errorf("slot: symbol %q label is required", symbol.ID)
		}
		if symbol.Weight <= 0 {
			return fmt.Errorf("slot: symbol %q weight must be positive", symbol.ID)
		}
		if symbol.Weight > maxInt-totalWeight {
			return errors.New("slot: total symbol weight overflows int")
		}
		totalWeight += symbol.Weight
		if symbol.TripleMultiplierBps <= 10_000 {
			return fmt.Errorf("slot: symbol %q multiplier must be greater than 1x", symbol.ID)
		}
		if symbol.Jackpot {
			jackpots++
		}
	}
	if jackpots == 0 {
		return errors.New("slot: at least one jackpot symbol is required")
	}
	return nil
}

func validateStakeUnit(cfg Config, stake int64) error {
	if cfg.StakeUnitMinor <= 0 || cfg.StakeUnitMinor%payoutScaleBps != 0 {
		return errors.New("slot: stake_unit_minor must be a positive multiple of 10000")
	}
	if stake <= 0 {
		return errors.New("slot: stake must be positive")
	}
	if stake%cfg.StakeUnitMinor != 0 {
		return fmt.Errorf("slot: stake %d must be a multiple of stake_unit_minor %d", stake, cfg.StakeUnitMinor)
	}
	return nil
}

// ConfigHash hashes the canonical JSON representation of a rule version.
func ConfigHash(cfg Config) string {
	raw, _ := json.Marshal(cfg)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
