// Package tablegame implements the shared table-round rules and persistence
// foundation for baccarat, dragon-tiger, and sic-bo.
package tablegame

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"bcgame/internal/gamecatalog"
)

// GameType identifies one rule engine. Presentation-only baccarat skins resolve
// to GameBaccarat and therefore share exactly the same rules.
type GameType string

const (
	GameBaccarat    GameType = "baccarat"
	GameDragonTiger GameType = "dragon-tiger"
	GameSicBo       GameType = "sicbo"
)

var (
	ErrInvalidDraw              = errors.New("tablegame: invalid draw")
	ErrInvalidSelection         = errors.New("tablegame: invalid selection")
	ErrUnsupportedGame          = errors.New("tablegame: unsupported game")
	ErrInvalidRoundState        = errors.New("tablegame: invalid round state")
	ErrRoundNotFound            = errors.New("tablegame: round not found")
	ErrResultImmutable          = errors.New("tablegame: result is immutable")
	ErrBetClosed                = errors.New("tablegame: betting is closed")
	ErrBetRefunded              = errors.New("tablegame: bet claim was refunded")
	ErrVoidInsufficientBalance  = errors.New("tablegame: insufficient balance to void settled round")
	ErrGameCatalogNotConfigured = errors.New("tablegame: game catalog is not configured")
)

// AcceptanceCatalog is the transactional betting-switch gate. Implementations
// must lock the catalog row through the caller's transaction.
type AcceptanceCatalog interface {
	CheckAccepting(context.Context, gamecatalog.Querier, string, string) error
}

// Card is one playing card. Rank is A, 2-10, J, Q, or K.
type Card struct {
	Rank string `json:"rank"`
	Suit string `json:"suit"`
}

// Draw is the sealed server-generated result. Card games use Cards; sic-bo uses
// Dice. The opposing field stays empty.
type Draw struct {
	Cards []Card `json:"cards,omitempty"`
	Dice  [3]int `json:"dice,omitempty"`
}

// Outcome is the rule-derived, JSON-safe result DTO.
type Outcome struct {
	Winner      string `json:"winner"`
	PlayerScore int    `json:"player_score,omitempty"`
	BankerScore int    `json:"banker_score,omitempty"`
	DragonCard  *Card  `json:"dragon_card,omitempty"`
	TigerCard   *Card  `json:"tiger_card,omitempty"`
	Sum         int    `json:"sum,omitempty"`
	Big         bool   `json:"big,omitempty"`
	Small       bool   `json:"small,omitempty"`
	Odd         bool   `json:"odd,omitempty"`
	Even        bool   `json:"even,omitempty"`
	Triple      bool   `json:"triple,omitempty"`
}

// Evaluation describes total return per 100 minor units staked. For example,
// 195 means a winning banker bet returns 195 (stake plus 95 profit), 200 is an
// even-money win, 900 is an 8:1 win, and 1 is a push.
type Evaluation struct {
	Won              bool
	Push             bool
	PayoutMultiplier int64
}

// RoadPoint is one immutable result entry consumed by bead-road UIs.
type RoadPoint struct {
	RoundID     string `json:"round_id"`
	Winner      string `json:"winner"`
	PlayerScore int    `json:"player_score,omitempty"`
	BankerScore int    `json:"banker_score,omitempty"`
	Sum         int    `json:"sum,omitempty"`
	Triple      bool   `json:"triple,omitempty"`
}

// RuleEngine is the complete rule boundary used by the table service.
type RuleEngine interface {
	Game() GameType
	ValidateSelection(selection string) error
	Outcome(draw Draw) (Outcome, error)
	Evaluate(draw Draw, selection string) (Evaluation, error)
	RoadPoint(draw Draw, roundID string) (RoadPoint, error)
}

// ResolveGame maps lobby game IDs to their shared rule engine.
func ResolveGame(gameID string) (GameType, error) {
	switch strings.ToLower(strings.TrimSpace(gameID)) {
	case "baccarat", "speed-baccarat", "classic-baccarat", "lucky-baccarat":
		return GameBaccarat, nil
	case "dragon-tiger":
		return GameDragonTiger, nil
	case "sicbo", "dice.sicbo", "dice":
		return GameSicBo, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnsupportedGame, gameID)
	}
}

// NewEngine returns the shared rule engine for game.
func NewEngine(game GameType) (RuleEngine, error) {
	switch game {
	case GameBaccarat:
		return baccaratEngine{}, nil
	case GameDragonTiger:
		return dragonTigerEngine{}, nil
	case GameSicBo:
		return sicBoEngine{}, nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedGame, game)
	}
}

func invalidDraw(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidDraw, fmt.Sprintf(format, args...))
}

func normalizeSelection(selection string, aliases map[string]string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(selection))
	if canonical, ok := aliases[normalized]; ok {
		return canonical, nil
	}
	return "", fmt.Errorf("%w: %q", ErrInvalidSelection, selection)
}
