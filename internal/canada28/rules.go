// Package canada28 implements the Canada28 draw game on the shared draw
// lifecycle, immutable result vault, bet store and double-entry ledger.
package canada28

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const GameID = "canada28"

var (
	ErrInvalidSelection = errors.New("canada28: invalid selection")
	ErrInvalidOdds      = errors.New("canada28: invalid odds table")
	ErrOddsNotFound     = errors.New("canada28: odds version not found")
	ErrPeriodNotFound   = errors.New("canada28: period not found")
	ErrBetNotFound      = errors.New("canada28: bet not found")
	ErrBettingClosed    = errors.New("canada28: betting is closed")
)

// Odds uses inclusive payout multipliers in basis points (10000 = 1x total
// payout, including the returned stake). Server-side validation is mandatory.
type Odds struct {
	GameID      string           `json:"game_id"`
	Multipliers map[string]int64 `json:"multipliers"`
}

type VersionedOdds struct {
	TenantID   string `json:"tenant_id"`
	Version    int64  `json:"version"`
	ConfigHash string `json:"config_hash"`
	Odds       Odds   `json:"odds"`
}

func DefaultOdds() Odds {
	multipliers := map[string]int64{"big": 19500, "small": 19500, "odd": 19500, "even": 19500}
	for n := 0; n <= 27; n++ {
		multipliers[fmt.Sprintf("number:%d", n)] = 270000
	}
	return Odds{GameID: GameID, Multipliers: multipliers}
}

func (o Odds) Validate() error {
	if o.GameID != GameID {
		return ErrInvalidOdds
	}
	for _, key := range []string{"big", "small", "odd", "even"} {
		if o.Multipliers[key] < 10000 {
			return ErrInvalidOdds
		}
	}
	for n := 0; n <= 27; n++ {
		if o.Multipliers[fmt.Sprintf("number:%d", n)] < 10000 {
			return ErrInvalidOdds
		}
	}
	for selection, multiplier := range o.Multipliers {
		if err := validateSelection(selection); err != nil || multiplier < 10000 {
			return ErrInvalidOdds
		}
	}
	return nil
}

func (o Odds) ConfigHash() string {
	raw, _ := json.Marshal(o)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (o Odds) multiplier(selection string) (int64, error) {
	if err := validateSelection(selection); err != nil {
		return 0, err
	}
	multiplier, ok := o.Multipliers[selection]
	if !ok || multiplier <= 0 {
		return 0, ErrInvalidSelection
	}
	return multiplier, nil
}

// Evaluate reports whether a validated selection wins. Result 0 is even and
// small; there are no pushes in Canada28.
func (o Odds) Evaluate(selection string, digits Digits) (bool, error) {
	if _, err := ParseResult(fmt.Sprintf("%d,%d,%d", digits[0], digits[1], digits[2])); err != nil {
		return false, err
	}
	if _, err := o.multiplier(selection); err != nil {
		return false, err
	}
	result := digits.Sum()
	switch {
	case selection == "big":
		return result >= 14, nil
	case selection == "small":
		return result < 14, nil
	case selection == "odd":
		return result%2 == 1, nil
	case selection == "even":
		return result%2 == 0, nil
	default:
		n, _ := strconv.Atoi(strings.TrimPrefix(selection, "number:"))
		return result == n, nil
	}
}

func validateSelection(selection string) error {
	switch selection {
	case "big", "small", "odd", "even":
		return nil
	}
	if !strings.HasPrefix(selection, "number:") {
		return ErrInvalidSelection
	}
	raw := strings.TrimPrefix(selection, "number:")
	if raw == "" || (len(raw) > 1 && raw[0] == '0') {
		return ErrInvalidSelection
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return ErrInvalidSelection
		}
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 || n > 27 {
		return ErrInvalidSelection
	}
	return nil
}

func (d Digits) Sum() int { return d[0] + d[1] + d[2] }

type Digits [3]int

func (d Digits) String() string { return fmt.Sprintf("%d,%d,%d", d[0], d[1], d[2]) }

// GenerateDigits performs independent rejection-sampled uniform draws. Bytes
// 250..255 are discarded instead of reduced modulo 10, avoiding modulo bias.
func GenerateDigits(random io.Reader) (Digits, error) {
	if random == nil {
		return Digits{}, errors.New("canada28: random source is required")
	}
	var digits Digits
	buf := make([]byte, 1)
	for i := range digits {
		for {
			if _, err := io.ReadFull(random, buf); err != nil {
				return Digits{}, fmt.Errorf("canada28: random digit: %w", err)
			}
			if buf[0] < 250 {
				digits[i] = int(buf[0] % 10)
				break
			}
		}
	}
	return digits, nil
}

func ParseResult(raw string) (Digits, error) {
	parts := strings.Split(raw, ",")
	if len(parts) != 3 {
		return Digits{}, ErrInvalidSelection
	}
	var digits Digits
	for i, part := range parts {
		if len(part) != 1 || part[0] < '0' || part[0] > '9' {
			return Digits{}, ErrInvalidSelection
		}
		digits[i] = int(part[0] - '0')
	}
	return digits, nil
}

func payoutMinor(stake, multiplier int64) (int64, error) {
	if stake <= 0 || multiplier <= 0 || stake > int64(^uint64(0)>>1)/multiplier {
		return 0, errors.New("canada28: payout overflow")
	}
	return stake * multiplier / 10000, nil
}

func verifyOddsHash(o Odds, expected string) bool {
	actual := o.ConfigHash()
	return len(actual) == len(expected) && subtle.ConstantTimeCompare([]byte(actual), []byte(expected)) == 1
}
