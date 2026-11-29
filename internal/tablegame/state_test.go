package tablegame

import "testing"

func TestRoundStatusTransitions(t *testing.T) {
	tests := []struct {
		from RoundStatus
		to   RoundStatus
		want bool
	}{
		{from: StatusScheduled, to: StatusOpen, want: true},
		{from: StatusOpen, to: StatusLocked, want: true},
		{from: StatusLocked, to: StatusDrawing, want: true},
		{from: StatusDrawing, to: StatusSettled, want: true},
		{from: StatusSettled, to: StatusVoided, want: true},
		{from: StatusScheduled, to: StatusVoided, want: true},
		{from: StatusOpen, to: StatusVoided, want: true},
		{from: StatusLocked, to: StatusVoided, want: true},
		{from: StatusDrawing, to: StatusVoided, want: true},
		{from: StatusScheduled, to: StatusLocked, want: false},
		{from: StatusOpen, to: StatusDrawing, want: false},
		{from: StatusLocked, to: StatusSettled, want: false},
		{from: StatusDrawing, to: StatusLocked, want: false},
		{from: StatusSettled, to: StatusDrawing, want: false},
		{from: StatusVoided, to: StatusOpen, want: false},
		{from: RoundStatus("unknown"), to: StatusOpen, want: false},
	}
	for _, tt := range tests {
		if got := tt.from.CanTransitionTo(tt.to); got != tt.want {
			t.Fatalf("%s -> %s = %v, want %v", tt.from, tt.to, got, tt.want)
		}
	}
}

func TestRoundStatusValidity(t *testing.T) {
	for _, status := range []RoundStatus{
		StatusScheduled, StatusOpen, StatusLocked, StatusDrawing, StatusSettled, StatusVoided,
	} {
		if !status.Valid() {
			t.Fatalf("%s must be valid", status)
		}
	}
	if (RoundStatus("cancelled")).Valid() {
		t.Fatal("cancelled is not a table-round state")
	}
}
