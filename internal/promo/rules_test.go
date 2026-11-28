package promo

import (
	"math"
	"testing"
)

func TestPercentRewardUsesFloorAndCap(t *testing.T) {
	rules, err := parseRules(2, []byte(`{
        "trigger":{"min_amount_minor":1},
        "reward":{"calc":"percent","percent_bp":3333,"max_reward_minor":100},
        "constraint":{"turnover_multiple":2,"expire_seconds":60}
    }`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := rewardMinor(101, rules)
	if err != nil {
		t.Fatal(err)
	}
	if got != 33 {
		t.Fatalf("reward=%d want 33", got)
	}
	got, err = rewardMinor(1000, rules)
	if err != nil {
		t.Fatal(err)
	}
	if got != 100 {
		t.Fatalf("capped reward=%d want 100", got)
	}
}

func TestCouponRejectsPercentReward(t *testing.T) {
	_, err := parseRules(3, []byte(`{
        "reward":{"calc":"percent","percent_bp":1000,"max_reward_minor":100},
        "constraint":{"turnover_multiple":1,"expire_seconds":60}
    }`))
	if err == nil {
		t.Fatal("coupon percent reward must fail")
	}
}

func TestFixedReward(t *testing.T) {
	rules, err := parseRules(2, []byte(`{
        "trigger":{"min_amount_minor":1},
        "reward":{"calc":"fixed","fixed_minor":25,"max_reward_minor":100},
        "constraint":{"turnover_multiple":1,"expire_seconds":60}
    }`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := rewardMinor(1, rules)
	if err != nil {
		t.Fatal(err)
	}
	if got != 25 {
		t.Fatalf("reward=%d want 25", got)
	}
}

func TestRewardAndWageringOverflowRejected(t *testing.T) {
	rules, err := parseRules(2, []byte(`{
        "trigger":{"min_amount_minor":1},
        "reward":{"calc":"percent","percent_bp":10000,"max_reward_minor":9223372036854775807},
        "constraint":{"turnover_multiple":2,"expire_seconds":60}
    }`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rewardMinor(9223372036854775807, rules); err == nil {
		t.Fatal("reward overflow must fail")
	}
	rules.Reward.Calc = "fixed"
	rules.Reward.FixedMinor = 9223372036854775807
	rules.Reward.PercentBP = 0
	if _, err := wageringRequired(9223372036854775807, rules); err == nil {
		t.Fatal("wagering overflow must fail")
	}
}

func TestParseRulesRejectsMalformedRules(t *testing.T) {
	tests := []struct {
		name         string
		campaignType int16
		raw          string
	}{
		{"malformed JSON", 2, `{"reward":`},
		{"null document", 2, `null`},
		{"array document", 2, `[]`},
		{"trailing document", 2, `{} {}`},
		{"wrong field type", 2, `{"reward":{"calc":"percent","percent_bp":"1000","max_reward_minor":100},"constraint":{"expire_seconds":60}}`},
		{"unknown campaign type", 0, `{"reward":{"calc":"fixed","fixed_minor":25,"max_reward_minor":100},"constraint":{"expire_seconds":60}}`},
		{"campaign type above range", 4, `{"reward":{"calc":"fixed","fixed_minor":25,"max_reward_minor":100},"constraint":{"expire_seconds":60}}`},
		{"missing calc", 2, `{"reward":{"fixed_minor":25,"max_reward_minor":100},"constraint":{"expire_seconds":60}}`},
		{"unknown calc", 2, `{"reward":{"calc":"tiered","fixed_minor":25,"max_reward_minor":100},"constraint":{"expire_seconds":60}}`},
		{"mutually exclusive rewards", 2, `{"reward":{"calc":"fixed","fixed_minor":25,"percent_bp":1000,"max_reward_minor":100},"constraint":{"expire_seconds":60}}`},
		{"missing reward value", 2, `{"reward":{"calc":"fixed","max_reward_minor":100},"constraint":{"expire_seconds":60}}`},
		{"percent below range", 2, `{"reward":{"calc":"percent","percent_bp":0,"max_reward_minor":100},"constraint":{"expire_seconds":60}}`},
		{"percent above range", 2, `{"reward":{"calc":"percent","percent_bp":10001,"max_reward_minor":100},"constraint":{"expire_seconds":60}}`},
		{"zero fixed reward", 2, `{"reward":{"calc":"fixed","fixed_minor":0,"max_reward_minor":100},"constraint":{"expire_seconds":60}}`},
		{"negative fixed reward", 2, `{"reward":{"calc":"fixed","fixed_minor":-1,"max_reward_minor":100},"constraint":{"expire_seconds":60}}`},
		{"zero reward cap", 2, `{"reward":{"calc":"fixed","fixed_minor":25,"max_reward_minor":0},"constraint":{"expire_seconds":60}}`},
		{"negative reward cap", 2, `{"reward":{"calc":"fixed","fixed_minor":25,"max_reward_minor":-1},"constraint":{"expire_seconds":60}}`},
		{"zero expiry", 2, `{"reward":{"calc":"fixed","fixed_minor":25,"max_reward_minor":100},"constraint":{"expire_seconds":0}}`},
		{"negative expiry", 2, `{"reward":{"calc":"fixed","fixed_minor":25,"max_reward_minor":100},"constraint":{"expire_seconds":-1}}`},
		{"negative turnover", 2, `{"reward":{"calc":"fixed","fixed_minor":25,"max_reward_minor":100},"constraint":{"turnover_multiple":-1,"expire_seconds":60}}`},
		{"minimum above maximum", 2, `{"trigger":{"min_amount_minor":101,"max_amount_minor":100},"reward":{"calc":"fixed","fixed_minor":25,"max_reward_minor":100},"constraint":{"expire_seconds":60}}`},
		{"negative minimum", 2, `{"trigger":{"min_amount_minor":-1},"reward":{"calc":"fixed","fixed_minor":25,"max_reward_minor":100},"constraint":{"expire_seconds":60}}`},
		{"negative maximum", 2, `{"trigger":{"max_amount_minor":-1},"reward":{"calc":"fixed","fixed_minor":25,"max_reward_minor":100},"constraint":{"expire_seconds":60}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseRules(tt.campaignType, []byte(tt.raw)); err == nil {
				t.Fatal("malformed rules must fail")
			}
		})
	}
}

func TestParseRulesAcceptsValidBoundaries(t *testing.T) {
	tests := []struct {
		name         string
		campaignType int16
		raw          string
	}{
		{"first deposit one basis point", 1, `{"trigger":{"min_amount_minor":1},"reward":{"calc":"percent","percent_bp":1,"max_reward_minor":100},"constraint":{"turnover_multiple":0,"expire_seconds":1}}`},
		{"reload one hundred percent", 2, `{"trigger":{"max_amount_minor":1},"reward":{"calc":"percent","percent_bp":10000,"max_reward_minor":100},"constraint":{"expire_seconds":1}}`},
		{"coupon fixed without deposit trigger", 3, `{"reward":{"calc":"fixed","fixed_minor":1,"max_reward_minor":1},"constraint":{"expire_seconds":1}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseRules(tt.campaignType, []byte(tt.raw)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPercentRewardFlooringToZeroRejected(t *testing.T) {
	rules, err := parseRules(2, []byte(`{
        "trigger":{"min_amount_minor":1},
        "reward":{"calc":"percent","percent_bp":1,"max_reward_minor":100},
        "constraint":{"turnover_multiple":1,"expire_seconds":60}
    }`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := rewardMinor(1, rules)
	if err == nil {
		t.Fatalf("reward=%d want zero reward to fail rather than issue a grant", got)
	}
	if got != 0 {
		t.Fatalf("reward=%d want 0 on error", got)
	}
}

func TestFixedRewardCapAndInvalidBase(t *testing.T) {
	rules, err := parseRules(2, []byte(`{
        "reward":{"calc":"fixed","fixed_minor":150,"max_reward_minor":100},
        "constraint":{"expire_seconds":60}
    }`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := rewardMinor(1, rules)
	if err != nil {
		t.Fatal(err)
	}
	if got != 100 {
		t.Fatalf("capped fixed reward=%d want 100", got)
	}
	if got, err := rewardMinor(-1, rules); err == nil || got != 0 {
		t.Fatalf("negative base reward=%d err=%v want error", got, err)
	}
}

func TestPercentRewardOverflowBoundary(t *testing.T) {
	rules, err := parseRules(2, []byte(`{
        "reward":{"calc":"percent","percent_bp":10000,"max_reward_minor":100},
        "constraint":{"expire_seconds":60}
    }`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rewardMinor(math.MaxInt64/10000, rules); err != nil {
		t.Fatalf("largest non-overflowing base must succeed: %v", err)
	}
	if got, err := rewardMinor(math.MaxInt64/10000+1, rules); err == nil || got != 0 {
		t.Fatalf("overflow reward=%d err=%v want error", got, err)
	}
}

func TestWageringRequired(t *testing.T) {
	rules := campaignRules{}
	rules.Constraint.TurnoverMultiple = 2
	got, err := wageringRequired(25, rules)
	if err != nil {
		t.Fatal(err)
	}
	if got != 50 {
		t.Fatalf("wagering=%d want 50", got)
	}
	rules.Constraint.TurnoverMultiple = 0
	got, err = wageringRequired(math.MaxInt64, rules)
	if err != nil || got != 0 {
		t.Fatalf("zero turnover wagering=%d err=%v want 0, nil", got, err)
	}
	rules.Constraint.TurnoverMultiple = -1
	if _, err := wageringRequired(1, rules); err == nil {
		t.Fatal("negative turnover must fail")
	}
	rules.Constraint.TurnoverMultiple = 1
	if _, err := wageringRequired(-1, rules); err == nil {
		t.Fatal("negative reward must fail")
	}
}
