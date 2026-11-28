package plugin

import (
	"crypto/rand"
	"fmt"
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
