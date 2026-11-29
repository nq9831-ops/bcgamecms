package slot

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestDefaultConfigsAreOriginalAndValid(t *testing.T) {
	for _, gameID := range []string{FruitMachineGameID, MahjongGameID} {
		t.Run(gameID, func(t *testing.T) {
			cfg, err := DefaultConfig(gameID)
			if err != nil {
				t.Fatal(err)
			}
			report, err := ValidateConfig(cfg)
			if err != nil {
				t.Fatalf("default config must be valid: %v", err)
			}
			if report.RTPBps < 9000 || report.RTPBps > 9800 {
				t.Fatalf("RTP %.4f bps outside 9000..9800", report.RTPBps)
			}
			if report.HitBps < 100 || report.HitBps > 8000 {
				t.Fatalf("hit %.4f bps outside 100..8000", report.HitBps)
			}
			if len(cfg.Symbols) != 8 {
				t.Fatalf("symbols = %d, want 8 original symbols", len(cfg.Symbols))
			}
			seen := map[string]bool{}
			for _, symbol := range cfg.Symbols {
				if seen[symbol.ID] {
					t.Fatalf("duplicate symbol %q", symbol.ID)
				}
				seen[symbol.ID] = true
				if strings.Contains(symbol.ID, "commercial") {
					t.Fatalf("unexpected commercial symbol identifier %q", symbol.ID)
				}
			}
		})
	}
}

func TestValidateConfigRejectsBoundsAndMathMismatch(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"rtp below 90%", func(c *Config) { c.TargetRTPBps = 8999 }, "target_rtp_bps"},
		{"rtp above 98%", func(c *Config) { c.TargetRTPBps = 9801 }, "target_rtp_bps"},
		{"hit below 1%", func(c *Config) { c.TargetHitBps = 99 }, "target_hit_bps"},
		{"hit above 80%", func(c *Config) { c.TargetHitBps = 8001 }, "target_hit_bps"},
		{"unknown game", func(c *Config) { c.GameID = "other" }, "game_id"},
		{"bad volatility", func(c *Config) { c.Volatility = "extreme" }, "volatility"},
		{"duplicate symbol", func(c *Config) { c.Symbols[1].ID = c.Symbols[0].ID }, "duplicate symbol"},
		{"zero weight", func(c *Config) { c.Symbols[0].Weight = 0 }, "weight"},
		{"non-positive paytable", func(c *Config) { c.Symbols[0].TripleMultiplierBps = 10000 }, "multiplier"},
		{"empty prize pool", func(c *Config) { c.PrizePoolMinor = 0 }, "prize_pool_minor"},
		{"weight sum overflow", func(c *Config) {
			c.Symbols[0].Weight = int(^uint(0) >> 1)
			c.Symbols[1].Weight = int(^uint(0) >> 1)
			c.Symbols[2].Weight = 3
		}, "weight"},
		{"target does not match paytable", func(c *Config) { c.TargetRTPBps = 9500 }, "rtp mismatch"},
		{"hit target does not match reels", func(c *Config) { c.TargetHitBps = 300 }, "hit mismatch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := DefaultConfig(FruitMachineGameID)
			if err != nil {
				t.Fatal(err)
			}
			tt.mutate(&cfg)
			if _, err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ValidateConfig error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func configWithStakeUnit(t *testing.T, cfg Config, unit int64) Config {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	fields["stake_unit_minor"] = unit
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var configured Config
	if err := json.Unmarshal(raw, &configured); err != nil {
		t.Fatal(err)
	}
	return configured
}

func TestValidateConfigEnforcesIntegerPayoutStakeUnit(t *testing.T) {
	for _, unit := range []int64{-10_000, 0, 1, 9_999, 10_001} {
		cfg, err := DefaultConfig(FruitMachineGameID)
		if err != nil {
			t.Fatal(err)
		}
		cfg = configWithStakeUnit(t, cfg, unit)
		if _, err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "stake_unit_minor") {
			t.Fatalf("stake unit %d error = %v, want stake_unit_minor rejection", unit, err)
		}
	}
	for _, unit := range []int64{10_000, 20_000, 30_000} {
		cfg, err := DefaultConfig(FruitMachineGameID)
		if err != nil {
			t.Fatal(err)
		}
		cfg = configWithStakeUnit(t, cfg, unit)
		report, err := ValidateConfig(cfg)
		if err != nil {
			t.Fatalf("valid stake unit %d rejected: %v", unit, err)
		}
		if math.Abs(report.RTPBps-9590) > 2 || math.Abs(report.HitBps-712) > 2 {
			t.Fatalf("stake unit %d changed exact math: %+v", unit, report)
		}
	}
}

func TestStakeOneRoundingGapIsRejected(t *testing.T) {
	for _, gameID := range []string{FruitMachineGameID, MahjongGameID} {
		t.Run(gameID, func(t *testing.T) {
			cfg, err := DefaultConfig(gameID)
			if err != nil {
				t.Fatal(err)
			}
			totalWeight := 0
			for _, symbol := range cfg.Symbols {
				totalWeight += symbol.Weight
			}
			// At stake=1 each winning line pays floor(multiplier_bps / 10000),
			// not the continuous multiplier used by the old Analyze formula.
			roundedRTP := 0.0
			for _, symbol := range cfg.Symbols {
				probability := float64(symbol.Weight*symbol.Weight*symbol.Weight) / float64(totalWeight*totalWeight*totalWeight)
				linePayout := symbol.TripleMultiplierBps / 10_000
				roundedRTP += 3 * probability * float64(linePayout)
			}
			if err := validateStakeForPool(cfg, 1); err == nil {
				t.Fatalf("stake=1 must be rejected: integer RTP %.8f vs target %.8f", roundedRTP, float64(cfg.TargetRTPBps)/10_000)
			}
			t.Logf("%s stake=1 integer RTP=%.8f (%.4f bps), declared=%d bps", gameID, roundedRTP, roundedRTP*10_000, cfg.TargetRTPBps)
		})
	}
}

func TestValidateStakeForPoolUsesActualWorstCasePrize(t *testing.T) {
	cfg, err := DefaultConfig(FruitMachineGameID)
	if err != nil {
		t.Fatal(err)
	}
	const stake int64 = 1_000_000
	const maxMultiplier int64 = 599255
	cfg.PrizePoolMinor = 3 * stake * maxMultiplier / 10_000
	if err := validateStakeForPool(cfg, stake); err != nil {
		t.Fatalf("stake whose three maximum lines exactly fit the pool must pass: %v", err)
	}
	if err := validateStakeForPool(cfg, stake+10_000); err == nil {
		t.Fatal("next allowed stake whose three maximum lines exceed the pool must fail")
	}
}

func TestVolatilityMustMatchPaytableSpread(t *testing.T) {
	cfg, _ := DefaultConfig(MahjongGameID)
	cfg.Volatility = "low"
	if _, err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "volatility") {
		t.Fatalf("high-spread paytable labelled low must fail, got %v", err)
	}
}
