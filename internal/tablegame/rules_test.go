package tablegame

import (
	"crypto/rand"
	"errors"
	"testing"
)

func TestGenerateDrawProducesRuleValidCards(t *testing.T) {
	for _, tc := range []struct {
		game     GameType
		minCards int
		maxCards int
	}{
		{game: GameBaccarat, minCards: 4, maxCards: 6},
		{game: GameDragonTiger, minCards: 2, maxCards: 2},
	} {
		t.Run(string(tc.game), func(t *testing.T) {
			draw, err := GenerateDraw(tc.game, rand.Reader)
			if err != nil {
				t.Fatalf("GenerateDraw: %v", err)
			}
			if len(draw.Cards) < tc.minCards || len(draw.Cards) > tc.maxCards {
				t.Fatalf("cards = %d, want %d..%d", len(draw.Cards), tc.minCards, tc.maxCards)
			}
			engine, err := NewEngine(tc.game)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := engine.Outcome(draw); err != nil {
				t.Fatalf("generated draw is not rule-valid: %v", err)
			}
		})
	}
	if _, err := GenerateDraw(GameType("roulette"), rand.Reader); err == nil {
		t.Fatal("GenerateDraw must reject unsupported games")
	}
}

func TestResolveGameReusesBaccaratEngineForAllSkins(t *testing.T) {
	for _, gameID := range []string{"baccarat", "speed-baccarat", "classic-baccarat", "lucky-baccarat"} {
		got, err := ResolveGame(gameID)
		if err != nil {
			t.Fatalf("ResolveGame(%q): %v", gameID, err)
		}
		if got != GameBaccarat {
			t.Fatalf("ResolveGame(%q) = %q, want %q", gameID, got, GameBaccarat)
		}
	}
	for _, gameID := range []string{"dragon-tiger", "sicbo"} {
		got, err := ResolveGame(gameID)
		if err != nil || got != GameType(gameID) {
			t.Fatalf("ResolveGame(%q) = %q, %v", gameID, got, err)
		}
	}
	if _, err := ResolveGame("roulette"); err == nil {
		t.Fatal("ResolveGame must reject unsupported games")
	}
}

func TestBaccaratScoresAndStandardPayouts(t *testing.T) {
	engine, err := NewEngine(GameBaccarat)
	if err != nil {
		t.Fatal(err)
	}
	draw := Draw{Cards: []Card{
		{Rank: "5", Suit: "C"}, {Rank: "9", Suit: "D"},
		{Rank: "4", Suit: "H"}, {Rank: "7", Suit: "S"},
	}}
	outcome, err := engine.Outcome(draw)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Winner != "player" || outcome.PlayerScore != 9 || outcome.BankerScore != 6 {
		t.Fatalf("outcome = %+v, want player 9:6", outcome)
	}

	tests := []struct {
		selection string
		want      Evaluation
	}{
		{selection: "banker", want: Evaluation{Won: false}},
		{selection: "player", want: Evaluation{Won: true, PayoutMultiplier: 200}},
		{selection: "tie", want: Evaluation{Won: false}},
	}
	for _, tt := range tests {
		got, err := engine.Evaluate(draw, tt.selection)
		if err != nil {
			t.Fatalf("Evaluate(%q): %v", tt.selection, err)
		}
		if got != tt.want {
			t.Fatalf("Evaluate(%q) = %+v, want %+v", tt.selection, got, tt.want)
		}
	}

	bankerDraw := Draw{Cards: []Card{
		{Rank: "5", Suit: "C"}, {Rank: "9", Suit: "D"},
		{Rank: "K", Suit: "H"}, {Rank: "7", Suit: "S"},
	}}
	got, err := engine.Evaluate(bankerDraw, "banker")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Won || got.PayoutMultiplier != 195 {
		t.Fatalf("banker evaluation = %+v, want total-return multiplier 195 per 100 staked", got)
	}
}

func TestBaccaratTiePaysTieAndPushesOtherSides(t *testing.T) {
	engine, _ := NewEngine(GameBaccarat)
	draw := Draw{Cards: []Card{
		{Rank: "5", Suit: "C"}, {Rank: "9", Suit: "D"},
		{Rank: "4", Suit: "H"}, {Rank: "K", Suit: "S"},
	}}
	for selection, want := range map[string]Evaluation{
		"tie":    {Won: true, PayoutMultiplier: 900},
		"banker": {Push: true, PayoutMultiplier: 100},
		"player": {Push: true, PayoutMultiplier: 100},
	} {
		got, err := engine.Evaluate(draw, selection)
		if err != nil {
			t.Fatalf("Evaluate(%q): %v", selection, err)
		}
		if got != want {
			t.Fatalf("Evaluate(%q) = %+v, want %+v", selection, got, want)
		}
	}
}

func TestBaccaratThirdCardRules(t *testing.T) {
	// Player 5+2 draws an 8. Banker 4+9=3 must stand against a player third card 8.
	shoe := Shoe{Cards: []Card{
		{Rank: "5", Suit: "C"}, {Rank: "4", Suit: "D"},
		{Rank: "2", Suit: "H"}, {Rank: "9", Suit: "S"},
		{Rank: "8", Suit: "C"}, {Rank: "3", Suit: "D"},
	}}
	draw, err := dealBaccarat(&shoe)
	if err != nil {
		t.Fatal(err)
	}
	if len(draw.Cards) != 5 || shoe.Position != 5 {
		t.Fatalf("draw cards = %d, shoe position = %d; want 5 and 5", len(draw.Cards), shoe.Position)
	}
	if draw.Cards[4].Rank != "8" {
		t.Fatalf("player third card = %+v, want 8", draw.Cards[4])
	}
}

func TestDragonTigerStandardPayoutsAndTiePush(t *testing.T) {
	// These are the product-approved odds, not a generic 1:1 / 8:1 shortcut:
	// dragon/tiger return 195% of stake and tie returns 900% of stake.
	engine, err := NewEngine(GameDragonTiger)
	if err != nil {
		t.Fatal(err)
	}
	draw := Draw{Cards: []Card{{Rank: "K", Suit: "C"}, {Rank: "9", Suit: "D"}}}
	for selection, want := range map[string]Evaluation{
		"dragon": {Won: true, PayoutMultiplier: 195},
		"tiger":  {},
		"tie":    {},
	} {
		got, err := engine.Evaluate(draw, selection)
		if err != nil || got != want {
			t.Fatalf("Evaluate(%q) = %+v, %v; want %+v", selection, got, err, want)
		}
	}

	tie := Draw{Cards: []Card{{Rank: "A", Suit: "C"}, {Rank: "A", Suit: "D"}}}
	for selection, want := range map[string]Evaluation{
		"tie":    {Won: true, PayoutMultiplier: 900},
		"dragon": {Push: true, PayoutMultiplier: 100},
		"tiger":  {Push: true, PayoutMultiplier: 100},
	} {
		got, err := engine.Evaluate(tie, selection)
		if err != nil || got != want {
			t.Fatalf("tie Evaluate(%q) = %+v, %v; want %+v", selection, got, err, want)
		}
	}
}

func TestSicBoUsesExistingEvenMoneyRules(t *testing.T) {
	engine, err := NewEngine(GameSicBo)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		dice      [3]int
		selection string
		want      Evaluation
	}{
		{dice: [3]int{4, 3, 4}, selection: "big", want: Evaluation{Won: true, PayoutMultiplier: 200}},
		{dice: [3]int{2, 3, 4}, selection: "small", want: Evaluation{Won: true, PayoutMultiplier: 200}},
		{dice: [3]int{1, 2, 4}, selection: "odd", want: Evaluation{Won: true, PayoutMultiplier: 200}},
		{dice: [3]int{1, 2, 3}, selection: "even", want: Evaluation{Won: true, PayoutMultiplier: 200}},
		{dice: [3]int{6, 6, 6}, selection: "big", want: Evaluation{}},
		{dice: [3]int{1, 1, 1}, selection: "odd", want: Evaluation{}},
	}
	for _, tt := range tests {
		got, err := engine.Evaluate(Draw{Dice: tt.dice}, tt.selection)
		if err != nil || got != tt.want {
			t.Fatalf("dice %v %q = %+v, %v; want %+v", tt.dice, tt.selection, got, err, tt.want)
		}
	}
}

func TestEnginesRejectMalformedDrawsAndSelections(t *testing.T) {
	for _, game := range []GameType{GameBaccarat, GameDragonTiger, GameSicBo} {
		engine, err := NewEngine(game)
		if err != nil {
			t.Fatal(err)
		}
		if err := engine.ValidateSelection("not-a-selection"); err == nil {
			t.Fatalf("%s accepted invalid selection", game)
		}
		if _, err := engine.Evaluate(Draw{}, "not-a-selection"); err == nil {
			t.Fatalf("%s evaluated invalid selection", game)
		}
		if _, err := engine.Outcome(Draw{}); err == nil {
			t.Fatalf("%s accepted empty draw", game)
		}
	}
	if _, err := NewEngine(GameType("roulette")); err == nil {
		t.Fatal("NewEngine must reject unsupported game")
	}
	if !errors.Is(engineErrorForTest(), ErrInvalidDraw) {
		t.Fatal("invalid draw errors must wrap ErrInvalidDraw")
	}
}

func engineErrorForTest() error {
	engine, _ := NewEngine(GameSicBo)
	_, err := engine.Outcome(Draw{})
	return err
}

func TestShoeContainsEightDecksAndDealsWithoutReplacement(t *testing.T) {
	shoe, err := NewShoe(8, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(shoe.Cards) != 416 || shoe.Position != 0 {
		t.Fatalf("shoe cards = %d, position = %d; want 416 and 0", len(shoe.Cards), shoe.Position)
	}
	counts := make(map[Card]int)
	for _, card := range shoe.Cards {
		counts[card]++
	}
	if len(counts) != 52 {
		t.Fatalf("unique cards = %d, want 52", len(counts))
	}
	for card, count := range counts {
		if count != 8 {
			t.Fatalf("card %+v count = %d, want 8", card, count)
		}
	}
	draw, err := dealBaccarat(&shoe)
	if err != nil {
		t.Fatal(err)
	}
	if len(draw.Cards) < 4 || len(draw.Cards) > 6 || shoe.Position != len(draw.Cards) {
		t.Fatalf("dealt = %d, position = %d", len(draw.Cards), shoe.Position)
	}
}
