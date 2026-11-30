package agent

import (
	"errors"
	"math/big"
	"time"
)

const (
	// basisPoints converts a basis-point rate into a fraction of 10,000.
	basisPoints = 10_000
	// BasisTurnover calculates commission from valid turnover.
	BasisTurnover int16 = 1
	// BasisNGR calculates commission from net gaming revenue.
	BasisNGR int16 = 2
)

// Plan is a commission rate snapshot for one hierarchy level and basis.
type Plan struct {
	Level         int16
	Basis         int16
	RateBP        int16
	EffectiveFrom time.Time
	EffectiveTo   time.Time
}

// Calculation contains the reproducible inputs and result of a commission calculation.
type Calculation struct {
	BaseMinor     int64
	CarryInMinor  int64
	CarryOutMinor int64
	AmountMinor   int64
	RateBP        int16
}

// CalculateCommission applies a plan to one period without database or ledger access.
func CalculateCommission(totals PeriodTotals, plan Plan, carryInMinor int64) (Calculation, error) {
	if plan.Basis != BasisTurnover && plan.Basis != BasisNGR {
		return Calculation{}, errors.New("agent: unknown commission basis")
	}
	if plan.RateBP < 0 || plan.RateBP > basisPoints {
		return Calculation{}, errors.New("agent: commission rate must be between 0 and 10000 bp")
	}
	if totals.TurnoverMinor < 0 {
		return Calculation{}, errors.New("agent: turnover must not be negative")
	}
	if carryInMinor > 0 {
		return Calculation{}, errors.New("agent: carried commission base must not be positive")
	}
	if plan.Basis == BasisTurnover && carryInMinor != 0 {
		return Calculation{}, errors.New("agent: turnover commission cannot use NGR carry")
	}

	base := totals.TurnoverMinor
	if plan.Basis == BasisNGR {
		base = totals.NGRMinor
	}
	carry := int64(0)
	if plan.Basis == BasisNGR {
		carry = carryInMinor
	}
	effective := new(big.Int).Add(big.NewInt(base), big.NewInt(carry))
	if !effective.IsInt64() {
		return Calculation{}, errors.New("agent: commission base overflows int64")
	}
	calculation := Calculation{
		BaseMinor:     base,
		CarryInMinor:  carry,
		RateBP:        plan.RateBP,
		CarryOutMinor: 0,
	}
	if effective.Sign() <= 0 {
		calculation.CarryOutMinor = effective.Int64()
		return calculation, nil
	}

	amount := new(big.Int).Mul(effective, big.NewInt(int64(plan.RateBP)))
	amount.Quo(amount, big.NewInt(basisPoints))
	if !amount.IsInt64() {
		return Calculation{}, errors.New("agent: commission amount overflows int64")
	}
	calculation.AmountMinor = amount.Int64()
	return calculation, nil
}

// CommissionRecord is an immutable calculation snapshot with settlement state.
type CommissionRecord struct {
	ID            string
	AgentID       string
	Period        string
	Currency      string
	Basis         int16
	RateBP        int16
	Status        int16
	BaseMinor     int64
	CarryInMinor  int64
	CarryOutMinor int64
	AmountMinor   int64
	JournalNo     string
}
