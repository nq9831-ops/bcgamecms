package promo

import (
	"encoding/json"
	"fmt"
	"math"
)

// basisPoints converts a basis-point rate into a fraction of 10,000.
const basisPoints = 10_000

type campaignRules struct {
	Trigger struct {
		MinAmountMinor int64 `json:"min_amount_minor"`
		MaxAmountMinor int64 `json:"max_amount_minor"`
	} `json:"trigger"`
	Reward struct {
		Calc           string `json:"calc"`
		PercentBP      int64  `json:"percent_bp"`
		FixedMinor     int64  `json:"fixed_minor"`
		MaxRewardMinor int64  `json:"max_reward_minor"`
	} `json:"reward"`
	Constraint struct {
		TurnoverMultiple int64 `json:"turnover_multiple"`
		ExpireSeconds    int64 `json:"expire_seconds"`
	} `json:"constraint"`
}

func parseRules(campaignType int16, raw []byte) (campaignRules, error) {
	var parsed *campaignRules
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return campaignRules{}, fmt.Errorf("promo: parse campaign rules: %w", err)
	}
	if parsed == nil {
		return campaignRules{}, fmt.Errorf("promo: campaign rules must be a JSON object")
	}
	rules := *parsed

	if campaignType < 1 || campaignType > 3 {
		return campaignRules{}, fmt.Errorf("promo: invalid campaign type %d", campaignType)
	}
	if rules.Trigger.MinAmountMinor < 0 {
		return campaignRules{}, fmt.Errorf("promo: minimum amount must be nonnegative")
	}
	if rules.Trigger.MaxAmountMinor < 0 {
		return campaignRules{}, fmt.Errorf("promo: maximum amount must be nonnegative")
	}
	if rules.Trigger.MaxAmountMinor != 0 && rules.Trigger.MaxAmountMinor < rules.Trigger.MinAmountMinor {
		return campaignRules{}, fmt.Errorf("promo: maximum amount must not be less than minimum amount")
	}

	calc := rules.Reward.Calc
	if calc != "fixed" && calc != "percent" {
		return campaignRules{}, fmt.Errorf("promo: invalid reward calc %q", calc)
	}
	hasFixed := rules.Reward.FixedMinor != 0
	hasPercent := rules.Reward.PercentBP != 0
	if hasFixed == hasPercent {
		return campaignRules{}, fmt.Errorf("promo: reward must specify exactly one of fixed_minor or percent_bp")
	}
	switch calc {
	case "fixed":
		if hasPercent {
			return campaignRules{}, fmt.Errorf("promo: fixed reward must not specify percent_bp")
		}
		if rules.Reward.FixedMinor <= 0 {
			return campaignRules{}, fmt.Errorf("promo: fixed reward must be positive")
		}
	case "percent":
		if hasFixed {
			return campaignRules{}, fmt.Errorf("promo: percent reward must not specify fixed_minor")
		}
		if rules.Reward.PercentBP < 1 || rules.Reward.PercentBP > basisPoints {
			return campaignRules{}, fmt.Errorf("promo: percent_bp must be between 1 and 10000")
		}
		if campaignType == 3 {
			return campaignRules{}, fmt.Errorf("promo: coupon campaigns only support fixed rewards")
		}
	}
	if rules.Reward.MaxRewardMinor <= 0 {
		return campaignRules{}, fmt.Errorf("promo: maximum reward must be positive")
	}
	if rules.Constraint.TurnoverMultiple < 0 {
		return campaignRules{}, fmt.Errorf("promo: turnover multiple must be nonnegative")
	}
	if rules.Constraint.ExpireSeconds <= 0 {
		return campaignRules{}, fmt.Errorf("promo: expiry must be positive")
	}

	return rules, nil
}

func rewardMinor(base int64, rules campaignRules) (int64, error) {
	if base < 0 {
		return 0, fmt.Errorf("promo: reward base must be nonnegative")
	}
	if rules.Reward.MaxRewardMinor <= 0 {
		return 0, fmt.Errorf("promo: maximum reward must be positive")
	}

	var reward int64
	switch rules.Reward.Calc {
	case "fixed":
		if rules.Reward.FixedMinor <= 0 {
			return 0, fmt.Errorf("promo: fixed reward must be positive")
		}
		reward = rules.Reward.FixedMinor
	case "percent":
		percentBP := rules.Reward.PercentBP
		if percentBP < 1 || percentBP > 10000 {
			return 0, fmt.Errorf("promo: percent_bp must be between 1 and 10000")
		}
		if base > math.MaxInt64/percentBP {
			return 0, fmt.Errorf("promo: reward calculation overflows int64")
		}
		reward = base * percentBP / 10000
	default:
		return 0, fmt.Errorf("promo: invalid reward calc %q", rules.Reward.Calc)
	}

	if reward > rules.Reward.MaxRewardMinor {
		reward = rules.Reward.MaxRewardMinor
	}
	if reward <= 0 {
		return 0, fmt.Errorf("promo: final reward must be positive")
	}
	return reward, nil
}

func wageringRequired(reward int64, rules campaignRules) (int64, error) {
	if reward < 0 {
		return 0, fmt.Errorf("promo: reward must be nonnegative")
	}
	multiple := rules.Constraint.TurnoverMultiple
	if multiple < 0 {
		return 0, fmt.Errorf("promo: turnover multiple must be nonnegative")
	}
	if multiple > 0 && reward > math.MaxInt64/multiple {
		return 0, fmt.Errorf("promo: wagering calculation overflows int64")
	}
	return reward * multiple, nil
}
