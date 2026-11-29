package slot

import (
	"math"
	"math/rand"
	"testing"
)

func TestAnalyzeMatchesConfiguredTargets(t *testing.T) {
	for _, gameID := range []string{FruitMachineGameID, MahjongGameID} {
		t.Run(gameID, func(t *testing.T) {
			cfg, err := DefaultConfig(gameID)
			if err != nil {
				t.Fatal(err)
			}
			report, err := Analyze(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if math.Abs(report.RTPBps-float64(cfg.TargetRTPBps)) > 2 {
				t.Fatalf("RTP = %.6f bps, target %d", report.RTPBps, cfg.TargetRTPBps)
			}
			if math.Abs(report.HitBps-float64(cfg.TargetHitBps)) > 2 {
				t.Fatalf("hit = %.6f bps, target %d", report.HitBps, cfg.TargetHitBps)
			}
			if report.Paylines != 3 || report.SymbolOutcomes != 512 {
				t.Fatalf("unexpected exact enumeration dimensions: %+v", report)
			}
		})
	}
}

func TestAnalyzeUsesIntegerPayoutsAtAllowedStakeUnits(t *testing.T) {
	for _, unit := range []int64{10_000, 20_000, 30_000} {
		cfg, err := DefaultConfig(FruitMachineGameID)
		if err != nil {
			t.Fatal(err)
		}
		cfg = configWithStakeUnit(t, cfg, unit)
		report, err := Analyze(cfg)
		if err != nil {
			t.Fatal(err)
		}
		totalWeight := 0
		for _, symbol := range cfg.Symbols {
			totalWeight += symbol.Weight
		}
		expectedRTP := 0.0
		tripleProbability := 0.0
		for _, symbol := range cfg.Symbols {
			probability := float64(symbol.Weight*symbol.Weight*symbol.Weight) / float64(totalWeight*totalWeight*totalWeight)
			// An allowed unit is a multiple of 10000, so the production floor
			// division is exact: (unit / 10000) * multiplier_bps.
			linePayout := (unit / 10_000) * symbol.TripleMultiplierBps
			expectedRTP += 3 * probability * float64(linePayout) / float64(unit)
			tripleProbability += probability
		}
		expectedHit := 1 - math.Pow(1-tripleProbability, 3)
		if math.Abs(report.RTP-expectedRTP) > 1e-14 || math.Abs(report.HitFrequency-expectedHit) > 1e-14 {
			t.Fatalf("unit %d report = %.12f/%.12f, integer payout math = %.12f/%.12f", unit, report.RTP, report.HitFrequency, expectedRTP, expectedHit)
		}
	}
}

func TestEvaluateGridRejectsStakeOutsideConfiguredUnit(t *testing.T) {
	cfg, err := DefaultConfig(FruitMachineGameID)
	if err != nil {
		t.Fatal(err)
	}
	grid := [][]string{
		{cfg.Symbols[0].ID, cfg.Symbols[0].ID, cfg.Symbols[0].ID},
		{cfg.Symbols[0].ID, cfg.Symbols[0].ID, cfg.Symbols[0].ID},
		{cfg.Symbols[0].ID, cfg.Symbols[0].ID, cfg.Symbols[0].ID},
	}
	for _, stake := range []int64{1, 9_999, 10_001, 15_000} {
		if _, err := evaluateGrid(cfg, grid, stake); err == nil {
			t.Fatalf("stake %d outside configured unit must be rejected", stake)
		}
	}
	for _, unit := range []int64{1, 2, 3} {
		result, err := evaluateGrid(cfg, grid, unit*10_000)
		if err != nil {
			t.Fatalf("allowed stake unit %d: %v", unit, err)
		}
		if want := int64(3 * 599_255 * unit); result.PayoutMinor != want {
			t.Fatalf("stake unit %d payout = %d, want %d", unit, result.PayoutMinor, want)
		}
	}
}

func TestTenMillionSpinSimulationConvergesToExactMath(t *testing.T) {
	for _, gameID := range []string{FruitMachineGameID, MahjongGameID} {
		t.Run(gameID, func(t *testing.T) {
			cfg, err := DefaultConfig(gameID)
			if err != nil {
				t.Fatal(err)
			}
			exact, err := Analyze(cfg)
			if err != nil {
				t.Fatal(err)
			}
			const spins = 10_000_000
			sim, err := Simulate(cfg, spins, rand.New(rand.NewSource(45)))
			if err != nil {
				t.Fatal(err)
			}
			if sim.Spins != spins {
				t.Fatalf("simulated spins = %d, want %d", sim.Spins, spins)
			}
			t.Logf("before acceptance: %s exact RTP=%.8f hit=%.8f; %d spins RTP=%.8f±%.8f hit=%.8f±%.8f", gameID, exact.RTP, exact.HitFrequency, spins, sim.RTP, sim.RTPStdErr, sim.HitFrequency, sim.HitStdErr)
			rtpTolerance := 6*sim.RTPStdErr + 0.0005
			hitTolerance := 6*sim.HitStdErr + 0.00002
			if math.Abs(sim.RTP-exact.RTP) > rtpTolerance {
				t.Fatalf("simulated RTP %.8f, exact %.8f, tolerance %.8f", sim.RTP, exact.RTP, rtpTolerance)
			}
			if math.Abs(sim.HitFrequency-exact.HitFrequency) > hitTolerance {
				t.Fatalf("simulated hit %.8f, exact %.8f, tolerance %.8f", sim.HitFrequency, exact.HitFrequency, hitTolerance)
			}
			t.Logf("%s exact RTP=%.8f hit=%.8f; %d spins RTP=%.8f±%.8f hit=%.8f±%.8f", gameID, exact.RTP, exact.HitFrequency, spins, sim.RTP, sim.RTPStdErr, sim.HitFrequency, sim.HitStdErr)
		})
	}
}
