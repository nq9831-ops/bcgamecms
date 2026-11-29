package game

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	DiceSelectionBig   = "big"
	DiceSelectionSmall = "small"
	DiceSelectionOdd   = "odd"
	DiceSelectionEven  = "even"

	// DiceEvenMoneyPayoutMultiplier returns stake plus the 1:1 net win.
	DiceEvenMoneyPayoutMultiplier int64 = 2
)

// Evaluate evaluates a Sic Bo even-money selection against a three-dice result.
// The returned payout is a total-return multiplier: 2 means stake plus 1:1
// profit, while 0 means no payout. Malformed input is a losing evaluation.
func Evaluate(selection, resultCode string) (bool, int64) {
	dice, ok := parseDiceResult(resultCode)
	if !ok || dice[0] == dice[1] && dice[1] == dice[2] {
		return false, 0
	}
	sum := dice[0] + dice[1] + dice[2]
	var win bool
	switch normalizeDiceSelection(selection) {
	case DiceSelectionBig:
		win = sum >= 11
	case DiceSelectionSmall:
		win = sum <= 10
	case DiceSelectionOdd:
		win = sum%2 == 1
	case DiceSelectionEven:
		win = sum%2 == 0
	default:
		return false, 0
	}
	if !win {
		return false, 0
	}
	return true, DiceEvenMoneyPayoutMultiplier
}

func parseDiceResult(resultCode string) ([3]int, bool) {
	var dice [3]int
	parts := strings.FieldsFunc(strings.TrimSpace(resultCode), func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	})
	if len(parts) == 1 && len(parts[0]) == 3 {
		parts = []string{parts[0][0:1], parts[0][1:2], parts[0][2:3]}
	}
	if len(parts) != 3 {
		return dice, false
	}
	for i, part := range parts {
		value, err := strconv.Atoi(part)
		if err != nil || value < 1 || value > 6 {
			return dice, false
		}
		dice[i] = value
	}
	return dice, true
}

func normalizeDiceSelection(selection string) string {
	switch strings.TrimSpace(selection) {
	case "大":
		return DiceSelectionBig
	case "小":
		return DiceSelectionSmall
	case "单":
		return DiceSelectionOdd
	case "双":
		return DiceSelectionEven
	default:
		return strings.ToLower(strings.TrimSpace(selection))
	}
}

func isDiceGame(gameID string) bool {
	return gameID == "dice.sicbo" || gameID == "dice"
}

func validateDiceSelection(selection string) error {
	switch normalizeDiceSelection(selection) {
	case DiceSelectionBig, DiceSelectionSmall, DiceSelectionOdd, DiceSelectionEven:
		return nil
	default:
		return fmt.Errorf("game: invalid dice selection %q", selection)
	}
}

// ValidateDiceSelection checks the selection values accepted by the Sic Bo plugin.
func ValidateDiceSelection(selection string) error {
	return validateDiceSelection(selection)
}

// ValidateDiceResult checks the result format accepted by DrawRound.
func ValidateDiceResult(resultCode string) error {
	return validateDiceResult(resultCode)
}

func validateDiceResult(resultCode string) error {
	if _, ok := parseDiceResult(resultCode); !ok {
		return fmt.Errorf("game: invalid dice result %q", resultCode)
	}
	return nil
}
