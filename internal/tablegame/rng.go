package tablegame

import (
	"crypto/rand"
	"fmt"
	"io"
	"math/big"
)

var cardSuits = []string{"C", "D", "H", "S"}
var cardRanks = []string{"A", "2", "3", "4", "5", "6", "7", "8", "9", "10", "J", "Q", "K"}

// Shoe is a shuffled multi-deck card shoe. Position is the next card to deal.
type Shoe struct {
	ID       string `json:"id"`
	Cards    []Card `json:"-"`
	Position int    `json:"position"`
	Decks    int    `json:"decks"`
}

// GenerateDraw creates a rule-valid draw with server-side randomness. It is
// used when a draw must be committed before betting closes; the resulting draw
// can later be sealed into a locked round with Store.SealPreparedRound.
func GenerateDraw(game GameType, r io.Reader) (Draw, error) {
	if r == nil {
		return Draw{}, fmt.Errorf("tablegame: random source is required")
	}
	switch game {
	case GameBaccarat, GameDragonTiger, GameSicBo:
	default:
		return Draw{}, fmt.Errorf("%w: %q", ErrUnsupportedGame, game)
	}
	if game == GameSicBo {
		var draw Draw
		for i := 0; i < 3; i++ {
			die, err := rollDie(r)
			if err != nil {
				return Draw{}, err
			}
			draw.Dice[i] = die
		}
		return draw, nil
	}
	shoe, err := NewShoe(8, r)
	if err != nil {
		return Draw{}, err
	}
	if game == GameBaccarat {
		return dealBaccarat(&shoe)
	}
	return dealDragonTiger(&shoe)
}

// NewShoe builds and cryptographically shuffles a shoe using r. Production
// callers pass crypto/rand.Reader; tests may inject a deterministic reader.
func NewShoe(decks int, r io.Reader) (Shoe, error) {
	if decks < 1 || decks > 8 {
		return Shoe{}, fmt.Errorf("tablegame: decks must be between 1 and 8")
	}
	if r == nil {
		return Shoe{}, fmt.Errorf("tablegame: random source is required")
	}
	shoe := Shoe{Cards: make([]Card, 0, decks*52), Decks: decks}
	for deck := 0; deck < decks; deck++ {
		for _, suit := range cardSuits {
			for _, rank := range cardRanks {
				shoe.Cards = append(shoe.Cards, Card{Rank: rank, Suit: suit})
			}
		}
	}
	for i := len(shoe.Cards) - 1; i > 0; i-- {
		j, err := randomInt(r, i+1)
		if err != nil {
			return Shoe{}, fmt.Errorf("tablegame: shuffle shoe: %w", err)
		}
		shoe.Cards[i], shoe.Cards[j] = shoe.Cards[j], shoe.Cards[i]
	}
	return shoe, nil
}

func randomInt(r io.Reader, max int) (int, error) {
	if max <= 0 {
		return 0, fmt.Errorf("tablegame: random bound must be positive")
	}
	n, err := rand.Int(r, big.NewInt(int64(max)))
	if err != nil {
		return 0, err
	}
	return int(n.Int64()), nil
}

func (s *Shoe) take() (Card, error) {
	if s == nil || s.Position < 0 || s.Position >= len(s.Cards) {
		return Card{}, invalidDraw("shoe exhausted")
	}
	card := s.Cards[s.Position]
	s.Position++
	return card, nil
}

func rollDie(r io.Reader) (int, error) {
	n, err := randomInt(r, 6)
	if err != nil {
		return 0, fmt.Errorf("tablegame: roll die: %w", err)
	}
	return n + 1, nil
}
