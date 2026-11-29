package tablegame

import (
	"fmt"
	"strings"
)

type baccaratEngine struct{}

func (baccaratEngine) Game() GameType { return GameBaccarat }

func (baccaratEngine) ValidateSelection(selection string) error {
	_, err := normalizeSelection(selection, map[string]string{
		"banker": "banker", "庄": "banker", "莊": "banker",
		"player": "player", "闲": "player", "閑": "player",
		"tie": "tie", "和": "tie",
	})
	return err
}

func (baccaratEngine) Outcome(draw Draw) (Outcome, error) {
	if len(draw.Cards) < 4 || len(draw.Cards) > 6 || len(draw.Dice) != 0 && draw.Dice != [3]int{} {
		return Outcome{}, invalidDraw("baccarat requires four to six cards")
	}
	for _, card := range draw.Cards {
		if !validCard(card) {
			return Outcome{}, invalidDraw("invalid card %+v", card)
		}
	}
	player := baccaratTotal(draw.Cards[0], draw.Cards[2])
	banker := baccaratTotal(draw.Cards[1], draw.Cards[3])
	winner := "tie"
	switch {
	case player > banker:
		winner = "player"
	case banker > player:
		winner = "banker"
	}
	return Outcome{Winner: winner, PlayerScore: player, BankerScore: banker}, nil
}

func (baccaratEngine) Evaluate(draw Draw, selection string) (Evaluation, error) {
	if err := (baccaratEngine{}).ValidateSelection(selection); err != nil {
		return Evaluation{}, err
	}
	selection, _ = normalizeSelection(selection, map[string]string{
		"banker": "banker", "庄": "banker", "莊": "banker",
		"player": "player", "闲": "player", "閑": "player",
		"tie": "tie", "和": "tie",
	})
	outcome, err := (baccaratEngine{}).Outcome(draw)
	if err != nil {
		return Evaluation{}, err
	}
	if outcome.Winner == "tie" && selection != "tie" {
		return Evaluation{Push: true, PayoutMultiplier: 100}, nil
	}
	if selection != outcome.Winner {
		return Evaluation{}, nil
	}
	switch selection {
	case "banker":
		return Evaluation{Won: true, PayoutMultiplier: 195}, nil
	case "player":
		return Evaluation{Won: true, PayoutMultiplier: 200}, nil
	default:
		return Evaluation{Won: true, PayoutMultiplier: 900}, nil
	}
}

func (baccaratEngine) RoadPoint(draw Draw, roundID string) (RoadPoint, error) {
	outcome, err := (baccaratEngine{}).Outcome(draw)
	if err != nil {
		return RoadPoint{}, err
	}
	return RoadPoint{
		RoundID: roundID, Winner: outcome.Winner,
		PlayerScore: outcome.PlayerScore, BankerScore: outcome.BankerScore,
	}, nil
}

func dealBaccarat(shoe *Shoe) (Draw, error) {
	if shoe == nil {
		return Draw{}, invalidDraw("shoe is required")
	}
	draw := Draw{}
	deal := func() error {
		card, err := shoe.take()
		if err != nil {
			return err
		}
		draw.Cards = append(draw.Cards, card)
		return nil
	}
	for i := 0; i < 4; i++ {
		if err := deal(); err != nil {
			return Draw{}, err
		}
	}
	player := baccaratTotal(draw.Cards[0], draw.Cards[2])
	banker := baccaratTotal(draw.Cards[1], draw.Cards[3])
	if player >= 8 || banker >= 8 {
		return draw, nil
	}

	playerThird := false
	if player <= 5 {
		if err := deal(); err != nil {
			return Draw{}, err
		}
		playerThird = true
	}
	if bankerShouldDraw(draw.Cards, playerThird) {
		if err := deal(); err != nil {
			return Draw{}, err
		}
	}
	return draw, nil
}

func bankerShouldDraw(cards []Card, playerDrew bool) bool {
	banker := baccaratTotal(cards[1], cards[3])
	if !playerDrew {
		return banker <= 5
	}
	third := baccaratCardValue(cards[4])
	switch {
	case banker <= 2:
		return true
	case banker == 3:
		return third != 8
	case banker == 4:
		return third >= 2 && third <= 7
	case banker == 5:
		return third >= 4 && third <= 7
	case banker == 6:
		return third >= 6 && third <= 7
	default:
		return false
	}
}

func baccaratTotal(cards ...Card) int {
	total := 0
	for _, card := range cards {
		total += baccaratCardValue(card)
	}
	return total % 10
}

func baccaratCardValue(card Card) int {
	switch strings.ToUpper(card.Rank) {
	case "A":
		return 1
	case "10", "J", "Q", "K":
		return 0
	default:
		var value int
		_, _ = fmt.Sscanf(card.Rank, "%d", &value)
		return value
	}
}

func validCard(card Card) bool {
	if card.Suit != "C" && card.Suit != "D" && card.Suit != "H" && card.Suit != "S" {
		return false
	}
	for _, rank := range cardRanks {
		if card.Rank == rank {
			return true
		}
	}
	return false
}
