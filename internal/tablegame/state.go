package tablegame

import "fmt"

// RoundStatus is the table-round lifecycle. It intentionally excludes the M2
// instant-round settling/cancelled states so W43 has one deterministic path.
type RoundStatus string

const (
	StatusScheduled RoundStatus = "scheduled"
	StatusOpen      RoundStatus = "open"
	StatusLocked    RoundStatus = "locked"
	StatusDrawing   RoundStatus = "drawing"
	StatusSettled   RoundStatus = "settled"
	StatusVoided    RoundStatus = "voided"
)

func (s RoundStatus) Valid() bool {
	switch s {
	case StatusScheduled, StatusOpen, StatusLocked, StatusDrawing, StatusSettled, StatusVoided:
		return true
	default:
		return false
	}
}

func (s RoundStatus) CanTransitionTo(to RoundStatus) bool {
	if !s.Valid() || !to.Valid() {
		return false
	}
	switch s {
	case StatusScheduled:
		return to == StatusOpen || to == StatusVoided
	case StatusOpen:
		return to == StatusLocked || to == StatusVoided
	case StatusLocked:
		return to == StatusDrawing || to == StatusVoided
	case StatusDrawing:
		return to == StatusSettled || to == StatusVoided
	case StatusSettled:
		return to == StatusVoided
	default:
		return false
	}
}

func invalidTransition(from, to RoundStatus) error {
	return fmt.Errorf("%w: %s -> %s", ErrInvalidRoundState, from, to)
}
