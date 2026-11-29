package tablegame

type sicBoEngine struct{}

func (sicBoEngine) Game() GameType { return GameSicBo }

func (sicBoEngine) ValidateSelection(selection string) error {
	_, err := normalizeSelection(selection, map[string]string{
		"big": "big", "大": "big",
		"small": "small", "小": "small",
		"odd": "odd", "单": "odd", "單": "odd",
		"even": "even", "双": "even", "雙": "even",
	})
	return err
}

func (sicBoEngine) Outcome(draw Draw) (Outcome, error) {
	if len(draw.Cards) != 0 || draw.Dice == [3]int{} {
		return Outcome{}, invalidDraw("sic-bo requires three dice")
	}
	for _, die := range draw.Dice {
		if die < 1 || die > 6 {
			return Outcome{}, invalidDraw("die %d is outside 1..6", die)
		}
	}
	sum := draw.Dice[0] + draw.Dice[1] + draw.Dice[2]
	triple := draw.Dice[0] == draw.Dice[1] && draw.Dice[1] == draw.Dice[2]
	return Outcome{
		Sum: sum, Big: sum >= 11, Small: sum <= 10,
		Odd: sum%2 == 1, Even: sum%2 == 0, Triple: triple,
		Winner: map[bool]string{true: "big", false: "small"}[sum >= 11],
	}, nil
}

func (sicBoEngine) Evaluate(draw Draw, selection string) (Evaluation, error) {
	if err := (sicBoEngine{}).ValidateSelection(selection); err != nil {
		return Evaluation{}, err
	}
	selection, _ = normalizeSelection(selection, map[string]string{
		"big": "big", "大": "big",
		"small": "small", "小": "small",
		"odd": "odd", "单": "odd", "單": "odd",
		"even": "even", "双": "even", "雙": "even",
	})
	outcome, err := (sicBoEngine{}).Outcome(draw)
	if err != nil {
		return Evaluation{}, err
	}
	// The existing sic-bo rule voids all even-money selections on any triple.
	if outcome.Triple {
		return Evaluation{}, nil
	}
	won := false
	switch selection {
	case "big":
		won = outcome.Big
	case "small":
		won = outcome.Small
	case "odd":
		won = outcome.Odd
	case "even":
		won = outcome.Even
	}
	if !won {
		return Evaluation{}, nil
	}
	return Evaluation{Won: true, PayoutMultiplier: 200}, nil
}

func (sicBoEngine) RoadPoint(draw Draw, roundID string) (RoadPoint, error) {
	outcome, err := (sicBoEngine{}).Outcome(draw)
	if err != nil {
		return RoadPoint{}, err
	}
	return RoadPoint{RoundID: roundID, Winner: outcome.Winner, Sum: outcome.Sum, Triple: outcome.Triple}, nil
}
