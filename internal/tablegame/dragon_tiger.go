package tablegame

import "strconv"

type dragonTigerEngine struct{}

func (dragonTigerEngine) Game() GameType { return GameDragonTiger }

func (dragonTigerEngine) ValidateSelection(selection string) error {
	_, err := normalizeSelection(selection, map[string]string{
		"dragon": "dragon", "龙": "dragon", "龍": "dragon",
		"tiger": "tiger", "虎": "tiger",
		"tie": "tie", "和": "tie",
	})
	return err
}

func (dragonTigerEngine) Outcome(draw Draw) (Outcome, error) {
	if len(draw.Cards) != 2 || draw.Dice != [3]int{} {
		return Outcome{}, invalidDraw("dragon-tiger requires exactly two cards")
	}
	for _, card := range draw.Cards {
		if !validCard(card) {
			return Outcome{}, invalidDraw("invalid card %+v", card)
		}
	}
	dragon, tiger := draw.Cards[0], draw.Cards[1]
	winner := "tie"
	if dragonTigerRank(dragon) > dragonTigerRank(tiger) {
		winner = "dragon"
	} else if dragonTigerRank(tiger) > dragonTigerRank(dragon) {
		winner = "tiger"
	}
	dragonCopy, tigerCopy := dragon, tiger
	return Outcome{Winner: winner, DragonCard: &dragonCopy, TigerCard: &tigerCopy}, nil
}

func (dragonTigerEngine) Evaluate(draw Draw, selection string) (Evaluation, error) {
	if err := (dragonTigerEngine{}).ValidateSelection(selection); err != nil {
		return Evaluation{}, err
	}
	selection, _ = normalizeSelection(selection, map[string]string{
		"dragon": "dragon", "龙": "dragon", "龍": "dragon",
		"tiger": "tiger", "虎": "tiger",
		"tie": "tie", "和": "tie",
	})
	outcome, err := (dragonTigerEngine{}).Outcome(draw)
	if err != nil {
		return Evaluation{}, err
	}
	if outcome.Winner == "tie" && selection != "tie" {
		return Evaluation{Push: true, PayoutMultiplier: 100}, nil
	}
	if selection != outcome.Winner {
		return Evaluation{}, nil
	}
	if selection == "tie" {
		// Product-approved dragon/tiger odds: tie pays 8:1 (900% total return).
		return Evaluation{Won: true, PayoutMultiplier: 900}, nil
	}
	// Product-approved dragon/tiger odds: dragon and tiger pay 0.95:1
	// (195% total return, including the returned stake).
	return Evaluation{Won: true, PayoutMultiplier: 195}, nil
}

func (dragonTigerEngine) RoadPoint(draw Draw, roundID string) (RoadPoint, error) {
	outcome, err := (dragonTigerEngine{}).Outcome(draw)
	if err != nil {
		return RoadPoint{}, err
	}
	return RoadPoint{RoundID: roundID, Winner: outcome.Winner}, nil
}

func dragonTigerRank(card Card) int {
	switch card.Rank {
	case "A":
		return 1
	case "J":
		return 11
	case "Q":
		return 12
	case "K":
		return 13
	default:
		rank, _ := strconv.Atoi(card.Rank)
		return rank
	}
}
