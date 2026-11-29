package plugin

import (
	"crypto/rand"
	"fmt"
	"math"
	"math/big"

	"bcgame/internal/game"
)

type diceNative struct{}

// NewDiceNative returns the native Sic Bo plugin.
func NewDiceNative() Native {
	return diceNative{}
}

func (diceNative) ID() string {
	return "dice.sicbo"
}

func (diceNative) Manifest() game.Manifest {
	return game.Manifest{
		GameID: "dice.sicbo",
		Family: game.Family{
			Lifecycle:     "A1",
			Settlement:    []string{"B1"},
			Participation: "C1",
		},
		Capabilities: []string{"round.lifecycle", "bet.validate"},
	}
}

func (diceNative) ValidateBet(selection string) error {
	return game.ValidateDiceSelection(selection)
}

func (diceNative) EvaluateBet(selection, resultCode string, stake int64) (bool, int64, error) {
	if stake <= 0 {
		return false, 0, fmt.Errorf("plugin: stake must be positive")
	}
	if err := game.ValidateDiceSelection(selection); err != nil {
		return false, 0, err
	}
	if err := game.ValidateDiceResult(resultCode); err != nil {
		return false, 0, err
	}
	win, multiplier := game.Evaluate(selection, resultCode)
	if !win {
		return false, 0, nil
	}
	if multiplier > 0 && stake > math.MaxInt64/multiplier {
		return false, 0, fmt.Errorf("plugin: payout overflow")
	}
	return true, stake * multiplier, nil
}

func (diceNative) Draw(_ string) (string, map[string]string, error) {
	var dice [3]int
	for i := range dice {
		value, err := rand.Int(rand.Reader, big.NewInt(6))
		if err != nil {
			return "", nil, fmt.Errorf("plugin: draw dice: %w", err)
		}
		dice[i] = int(value.Int64()) + 1
	}
	code := fmt.Sprintf("%d,%d,%d", dice[0], dice[1], dice[2])
	meta := map[string]string{
		"dice_1": fmt.Sprintf("%d", dice[0]),
		"dice_2": fmt.Sprintf("%d", dice[1]),
		"dice_3": fmt.Sprintf("%d", dice[2]),
	}
	return code, meta, nil
}
