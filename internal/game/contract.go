package game

import (
	"fmt"
	"strings"
)

// This file formalizes the M2 subset of the 02 game plugin contract (v2.2):
// status numbering, round kinds and the three-axis capability manifest.
// Status values follow 28 §7.3 (rounds) and §7.4 (bets).

// RoundKind mirrors 02 §6.2. The M2 subset only implements instant rounds
// (A1); hand and tick kinds are declared for contract completeness.
type RoundKind int16

const (
	RoundKindInstant RoundKind = 1 // A1
	RoundKindHand    RoundKind = 2 // A3 的一盘
	RoundKindTick    RoundKind = 3 // A4 的时间片
)

// rounds.status values (28 §7.3).
const (
	RoundStatusScheduled int16 = 1 // 排期
	RoundStatusOpen      int16 = 2 // 可下注
	RoundStatusLocked    int16 = 3 // 封盘
	RoundStatusDrawing   int16 = 4 // 开奖中
	RoundStatusSettling  int16 = 5 // 结算中
	RoundStatusSettled   int16 = 6 // 已结算
	RoundStatusCancelled int16 = 7 // 取消
	RoundStatusVoided    int16 = 8 // 作废
)

// bets.status values (28 §7.4).
const (
	BetStatusPending   int16 = 1 // 待确认
	BetStatusAccepted  int16 = 2 // 已接受
	BetStatusRejected  int16 = 3 // 拒绝
	BetStatusSettled   int16 = 4 // 已结算
	BetStatusCancelled int16 = 5 // 已取消
	BetStatusReversed  int16 = 6 // 已冲正
)

// game_tables.status values (28 §7.2).
const (
	TableStatusOpen   int16 = 1 // 开台
	TableStatusLocked int16 = 2 // 封盘
	TableStatusMaint  int16 = 3 // 维护
	TableStatusClosed int16 = 4 // 关台
)

var (
	validLifecycles     = map[string]bool{"A1": true, "A2": true, "A3": true, "A4": true}
	validSettlements    = map[string]bool{"B1": true, "B2": true, "B3": true, "B4": true, "B5": true, "B6": true}
	validParticipations = map[string]bool{"C1": true, "C2": true, "C3": true}
)

// Family is the three-axis classification from 02 §2.6.
type Family struct {
	Lifecycle     string   `json:"lifecycle"`
	Settlement    []string `json:"settlement"`
	Participation string   `json:"participation"`
}

// Manifest is a plugin capability declaration (02 §2.6, M2 subset).
type Manifest struct {
	GameID       string   `json:"game_id"`
	Family       Family   `json:"family"`
	Capabilities []string `json:"capabilities"`
}

// Validate enforces the mandatory capabilities of the 02 §2.6 table:
//
//	A2 -> issue.schedule, issue.settle
//	A3 -> table.join, table.leave, hand.actions, hand.snapshot
//	A4 -> tick.settle
//	B2 -> paytable.evaluate
//	B6 -> jackpot.contribute
//
// C2 mandates buy-in/stack validation and forbids per-bet debiting, but 02
// gives no capability name for it, so no extra capability is required here.
func (m Manifest) Validate() error {
	if m.GameID == "" {
		return fmt.Errorf("game: manifest: game_id is required")
	}
	if !validLifecycles[m.Family.Lifecycle] {
		return fmt.Errorf("game: manifest: unknown lifecycle %q", m.Family.Lifecycle)
	}
	if !validParticipations[m.Family.Participation] {
		return fmt.Errorf("game: manifest: unknown participation %q", m.Family.Participation)
	}
	if len(m.Family.Settlement) == 0 {
		return fmt.Errorf("game: manifest: settlement must not be empty")
	}
	hasSettlement := make(map[string]bool, len(m.Family.Settlement))
	for _, s := range m.Family.Settlement {
		if !validSettlements[s] {
			return fmt.Errorf("game: manifest: unknown settlement %q", s)
		}
		if hasSettlement[s] {
			return fmt.Errorf("game: manifest: duplicate settlement %q", s)
		}
		hasSettlement[s] = true
	}

	switch m.Family.Lifecycle {
	case "A2":
		if err := m.requireCaps("lifecycle A2", "issue.schedule", "issue.settle"); err != nil {
			return err
		}
	case "A3":
		if err := m.requireCaps("lifecycle A3", "table.join", "table.leave", "hand.actions", "hand.snapshot"); err != nil {
			return err
		}
	case "A4":
		if err := m.requireCaps("lifecycle A4", "tick.settle"); err != nil {
			return err
		}
	}
	if hasSettlement["B2"] {
		if err := m.requireCaps("settlement B2", "paytable.evaluate"); err != nil {
			return err
		}
	}
	if hasSettlement["B6"] {
		if err := m.requireCaps("settlement B6", "jackpot.contribute"); err != nil {
			return err
		}
	}
	return nil
}

// requireCaps reports every missing capability by name in a single error.
func (m Manifest) requireCaps(reason string, names ...string) error {
	have := make(map[string]bool, len(m.Capabilities))
	for _, c := range m.Capabilities {
		have[c] = true
	}
	var missing []string
	for _, name := range names {
		if !have[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("game: manifest: %s requires capabilities: %s", reason, strings.Join(missing, ", "))
	}
	return nil
}
