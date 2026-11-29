package slot

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
)

// WinningLine is one paid horizontal payline in a sealed result.
type WinningLine struct {
	Line          int    `json:"line"`
	Symbol        string `json:"symbol"`
	MultiplierBps int64  `json:"multiplier_bps"`
	PayoutMinor   int64  `json:"payout_minor"`
}

// SealedResult is the immutable payload covered by result_hash.
type SealedResult struct {
	Grid        [][]string    `json:"grid"`
	Lines       []WinningLine `json:"lines"`
	PayoutMinor int64         `json:"payout_minor"`
}

func generateResult(cfg Config, stake int64, random io.Reader) (SealedResult, error) {
	if random == nil {
		return SealedResult{}, errors.New("slot: CSPRNG reader is required")
	}
	grid, err := generateGrid(cfg, random)
	if err != nil {
		return SealedResult{}, err
	}
	return evaluateGrid(cfg, grid, stake)
}

func generateGrid(cfg Config, random io.Reader) ([][]string, error) {
	totalWeight := 0
	for _, symbol := range cfg.Symbols {
		totalWeight += symbol.Weight
	}
	if totalWeight <= 0 {
		return nil, errors.New("slot: total symbol weight must be positive")
	}
	grid := make([][]string, 3)
	var buf [72]byte
	if _, err := io.ReadFull(random, buf[:]); err != nil {
		return nil, fmt.Errorf("slot: CSPRNG read: %w", err)
	}
	for row := 0; row < 3; row++ {
		grid[row] = make([]string, 3)
		for reel := 0; reel < 3; reel++ {
			index, err := weightedIndex(cfg.Symbols, totalWeight, binary.BigEndian.Uint64(buf[(row*3+reel)*8:]), random, &buf)
			if err != nil {
				return nil, err
			}
			grid[row][reel] = cfg.Symbols[index].ID
		}
	}
	return grid, nil
}

func weightedIndex(symbols []SymbolConfig, totalWeight int, value uint64, random io.Reader, buf *[72]byte) (int, error) {
	bound := uint64(totalWeight)
	// Rejection sampling removes modulo bias. The cutoff is 2^64 mod bound.
	cutoff := -bound % bound
	for value < cutoff {
		if _, err := io.ReadFull(random, buf[:8]); err != nil {
			return 0, fmt.Errorf("slot: CSPRNG rejection read: %w", err)
		}
		value = binary.BigEndian.Uint64(buf[:8])
	}
	remaining := value % bound
	for i, symbol := range symbols {
		if remaining < uint64(symbol.Weight) {
			return i, nil
		}
		remaining -= uint64(symbol.Weight)
	}
	return 0, errors.New("slot: weighted symbol selection failed")
}

func evaluateGrid(cfg Config, grid [][]string, stake int64) (SealedResult, error) {
	if err := validateStakeUnit(cfg, stake); err != nil {
		return SealedResult{}, err
	}
	if len(grid) != 3 {
		return SealedResult{}, errors.New("slot: grid must have three rows")
	}
	byID := make(map[string]SymbolConfig, len(cfg.Symbols))
	for _, symbol := range cfg.Symbols {
		byID[symbol.ID] = symbol
	}
	result := SealedResult{Grid: grid, Lines: []WinningLine{}}
	for row := 0; row < 3; row++ {
		if len(grid[row]) != 3 {
			return SealedResult{}, errors.New("slot: grid must have three reels")
		}
		first, ok := byID[grid[row][0]]
		if !ok {
			return SealedResult{}, fmt.Errorf("slot: unknown symbol %q", grid[row][0])
		}
		if grid[row][1] != first.ID || grid[row][2] != first.ID {
			continue
		}
		payout, err := multiplyStake(stake, first.TripleMultiplierBps)
		if err != nil {
			return SealedResult{}, err
		}
		if result.PayoutMinor > math.MaxInt64-payout {
			return SealedResult{}, errors.New("slot: aggregate payout overflow")
		}
		result.PayoutMinor += payout
		result.Lines = append(result.Lines, WinningLine{
			Line: row + 1, Symbol: first.ID, MultiplierBps: first.TripleMultiplierBps, PayoutMinor: payout,
		})
	}
	return result, nil
}

func multiplyStake(stake int64, multiplierBps int64) (int64, error) {
	if stake <= 0 || multiplierBps <= 0 {
		return 0, errors.New("slot: invalid payout inputs")
	}
	if stake > math.MaxInt64/multiplierBps {
		return 0, errors.New("slot: payout overflow")
	}
	return stake * multiplierBps / payoutScaleBps, nil
}

func hashResult(result SealedResult) (string, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return "", fmt.Errorf("slot: encode sealed result: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// Simulate runs independent spins through the production generator/evaluator.
// It is intended for mathematical acceptance tests and never touches wallets.
func Simulate(cfg Config, spins int, random io.Reader) (SimulationReport, error) {
	if spins <= 0 {
		return SimulationReport{}, errors.New("slot: simulation spins must be positive")
	}
	if _, err := ValidateConfig(cfg); err != nil {
		return SimulationReport{}, err
	}
	stake := cfg.StakeUnitMinor
	if int64(spins) > math.MaxInt64/stake {
		return SimulationReport{}, errors.New("slot: simulation stake total overflows int64")
	}
	report := SimulationReport{GameID: cfg.GameID, Spins: spins, StakeMinor: stake * int64(spins)}
	var mean, m2 float64
	for i := 1; i <= spins; i++ {
		result, err := generateResult(cfg, stake, random)
		if err != nil {
			return SimulationReport{}, fmt.Errorf("slot: simulation spin %d: %w", i, err)
		}
		rtp := float64(result.PayoutMinor) / float64(stake)
		delta := rtp - mean
		mean += delta / float64(i)
		m2 += delta * (rtp - mean)
		if len(result.Lines) > 0 {
			report.Hits++
		}
		if report.PayoutMinor > math.MaxInt64-result.PayoutMinor {
			return SimulationReport{}, errors.New("slot: simulation payout total overflows int64")
		}
		report.PayoutMinor += result.PayoutMinor
	}
	report.RTP = float64(report.PayoutMinor) / float64(report.StakeMinor)
	report.HitFrequency = float64(report.Hits) / float64(spins)
	if spins > 1 {
		variance := m2 / float64(spins-1)
		report.RTPStdErr = math.Sqrt(variance / float64(spins))
		p := report.HitFrequency
		report.HitStdErr = math.Sqrt(p * (1 - p) / float64(spins))
	}
	return report, nil
}
