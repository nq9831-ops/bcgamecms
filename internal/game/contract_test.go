package game

import (
	"strings"
	"testing"
)

// validManifest is the M2 baseline: instant round, fixed odds, single player.
func validManifest() Manifest {
	return Manifest{
		GameID: "dice",
		Family: Family{
			Lifecycle:     "A1",
			Settlement:    []string{"B1"},
			Participation: "C1",
		},
		Capabilities: []string{"round.lifecycle", "bet.validate"},
	}
}

func TestManifestA1Valid(t *testing.T) {
	m := validManifest()
	if err := m.Validate(); err != nil {
		t.Fatalf("valid A1/B1/C1 manifest rejected: %v", err)
	}
}

func TestManifestUnknownLifecycle(t *testing.T) {
	m := validManifest()
	m.Family.Lifecycle = "A9"
	if err := m.Validate(); err == nil {
		t.Fatal("unknown lifecycle must be rejected")
	}
}

func TestManifestA2RequiresIssueCaps(t *testing.T) {
	m := validManifest()
	m.Family.Lifecycle = "A2"
	err := m.Validate()
	if err == nil || !strings.Contains(err.Error(), "issue.settle") {
		t.Fatalf("A2 without issue caps: err = %v, want mention of issue.settle", err)
	}

	m.Capabilities = append(m.Capabilities, "issue.schedule", "issue.settle")
	if err := m.Validate(); err != nil {
		t.Fatalf("A2 with issue caps rejected: %v", err)
	}
}

func TestManifestA3RequiresHandCaps(t *testing.T) {
	m := validManifest()
	m.Family.Lifecycle = "A3"
	m.Capabilities = append(m.Capabilities, "table.join", "table.leave", "hand.actions")
	err := m.Validate()
	if err == nil || !strings.Contains(err.Error(), "hand.snapshot") {
		t.Fatalf("A3 without hand.snapshot: err = %v, want mention of hand.snapshot", err)
	}

	m.Capabilities = append(m.Capabilities, "hand.snapshot")
	if err := m.Validate(); err != nil {
		t.Fatalf("A3 with hand caps rejected: %v", err)
	}
}

func TestManifestA4RequiresTickSettle(t *testing.T) {
	m := validManifest()
	m.Family.Lifecycle = "A4"
	err := m.Validate()
	if err == nil || !strings.Contains(err.Error(), "tick.settle") {
		t.Fatalf("A4 without tick.settle: err = %v, want mention of tick.settle", err)
	}

	m.Capabilities = append(m.Capabilities, "tick.settle")
	if err := m.Validate(); err != nil {
		t.Fatalf("A4 with tick.settle rejected: %v", err)
	}
}

func TestManifestB2AndB6RequireCaps(t *testing.T) {
	m := validManifest()
	m.Family.Settlement = []string{"B1", "B2"}
	err := m.Validate()
	if err == nil || !strings.Contains(err.Error(), "paytable.evaluate") {
		t.Fatalf("B2 without paytable.evaluate: err = %v, want mention of paytable.evaluate", err)
	}

	m.Capabilities = append(m.Capabilities, "paytable.evaluate")
	if err := m.Validate(); err != nil {
		t.Fatalf("B2 with paytable.evaluate rejected: %v", err)
	}

	m.Family.Settlement = []string{"B1", "B6"}
	err = m.Validate()
	if err == nil || !strings.Contains(err.Error(), "jackpot.contribute") {
		t.Fatalf("B6 without jackpot.contribute: err = %v, want mention of jackpot.contribute", err)
	}

	m.Capabilities = append(m.Capabilities, "jackpot.contribute")
	if err := m.Validate(); err != nil {
		t.Fatalf("B6 with jackpot.contribute rejected: %v", err)
	}
}

func TestManifestRejectsMalformedFamily(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Manifest)
	}{
		{"empty game id", func(m *Manifest) { m.GameID = "" }},
		{"unknown participation", func(m *Manifest) { m.Family.Participation = "C9" }},
		{"empty settlement", func(m *Manifest) { m.Family.Settlement = nil }},
		{"unknown settlement", func(m *Manifest) { m.Family.Settlement = []string{"B9"} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := validManifest()
			tc.mutate(&m)
			if err := m.Validate(); err == nil {
				t.Fatalf("%s: manifest must be rejected", tc.name)
			}
		})
	}
}
