package game

import (
	"context"
	"errors"
	"testing"
)

func TestGetTableAndListTables(t *testing.T) {
	s, _ := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, TableStatusOpen)
	seedGameTable(t, s, "t1", "table-2", "dice.sicbo", "CNY", 200, 6000, TableStatusMaint)
	seedGameTable(t, s, "t2", "table-other", "dice.sicbo", "CNY", 100, 5000, TableStatusOpen)

	table, err := s.GetTable(ctx, "t1", "table-1")
	if err != nil {
		t.Fatalf("get table: %v", err)
	}
	if table.ID != "table-1" || table.GameID != "dice.sicbo" || table.Currency != "CNY" ||
		table.MinBetMinor != 100 || table.MaxBetMinor != 5000 || table.Status != TableStatusOpen {
		t.Fatalf("table = %+v", table)
	}
	if string(table.OddsConfig) != "{}" {
		t.Fatalf("odds config = %s, want {}", table.OddsConfig)
	}

	if _, err := s.GetTable(ctx, "t1", "missing"); !errors.Is(err, ErrTableNotFound) {
		t.Fatalf("get missing table = %v, want ErrTableNotFound", err)
	}

	tables, err := s.ListTables(ctx, "t1")
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	if len(tables) != 2 || tables[0].ID != "table-1" || tables[1].ID != "table-2" {
		t.Fatalf("tables = %+v, want table-1 and table-2 ordered", tables)
	}
	if tables[1].Status != TableStatusMaint {
		t.Fatalf("table-2 status = %d, want %d", tables[1].Status, TableStatusMaint)
	}
}

func TestSetTableStatusLegalTransitions(t *testing.T) {
	tests := []struct {
		name string
		from int16
		to   int16
	}{
		{name: "open to locked", from: TableStatusOpen, to: TableStatusLocked},
		{name: "locked to open", from: TableStatusLocked, to: TableStatusOpen},
		{name: "open to maintenance", from: TableStatusOpen, to: TableStatusMaint},
		{name: "locked to maintenance", from: TableStatusLocked, to: TableStatusMaint},
		{name: "maintenance to maintenance", from: TableStatusMaint, to: TableStatusMaint},
		{name: "maintenance to open", from: TableStatusMaint, to: TableStatusOpen},
		{name: "open to closed", from: TableStatusOpen, to: TableStatusClosed},
		{name: "locked to closed", from: TableStatusLocked, to: TableStatusClosed},
		{name: "maintenance to closed", from: TableStatusMaint, to: TableStatusClosed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := setupGame(t)
			ctx := context.Background()
			seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, tt.from)
			if err := s.SetTableStatus(ctx, "t1", "table-1", tt.from, tt.to); err != nil {
				t.Fatalf("transition %d -> %d: %v", tt.from, tt.to, err)
			}
			table, err := s.GetTable(ctx, "t1", "table-1")
			if err != nil {
				t.Fatalf("get table: %v", err)
			}
			if table.Status != tt.to {
				t.Fatalf("status = %d, want %d", table.Status, tt.to)
			}
		})
	}
}

func TestSetTableStatusIllegalTransitions(t *testing.T) {
	tests := []struct {
		name string
		from int16
		to   int16
	}{
		{name: "open to open", from: TableStatusOpen, to: TableStatusOpen},
		{name: "locked to locked", from: TableStatusLocked, to: TableStatusLocked},
		{name: "maintenance to locked", from: TableStatusMaint, to: TableStatusLocked},
		{name: "closed to open", from: TableStatusClosed, to: TableStatusOpen},
		{name: "closed to locked", from: TableStatusClosed, to: TableStatusLocked},
		{name: "closed to maintenance", from: TableStatusClosed, to: TableStatusMaint},
		{name: "closed to closed", from: TableStatusClosed, to: TableStatusClosed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := setupGame(t)
			ctx := context.Background()
			seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, tt.from)
			err := s.SetTableStatus(ctx, "t1", "table-1", tt.from, tt.to)
			if !errors.Is(err, ErrInvalidTableTransition) {
				t.Fatalf("transition %d -> %d = %v, want ErrInvalidTableTransition", tt.from, tt.to, err)
			}
			table, err := s.GetTable(ctx, "t1", "table-1")
			if err != nil {
				t.Fatalf("get table: %v", err)
			}
			if table.Status != tt.from {
				t.Fatalf("status = %d, want unchanged %d", table.Status, tt.from)
			}
		})
	}
}

func TestSetTableStatusRejectsStaleFrom(t *testing.T) {
	s, _ := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, TableStatusOpen)

	// The caller believes the table is locked, the row is still open: no write.
	if err := s.SetTableStatus(ctx, "t1", "table-1", TableStatusLocked, TableStatusClosed); !errors.Is(err, ErrInvalidTableTransition) {
		t.Fatalf("stale from = %v, want ErrInvalidTableTransition", err)
	}
	table, err := s.GetTable(ctx, "t1", "table-1")
	if err != nil {
		t.Fatalf("get table: %v", err)
	}
	if table.Status != TableStatusOpen {
		t.Fatalf("status = %d, want unchanged %d", table.Status, TableStatusOpen)
	}
}

func TestSetTableStatusMissingTable(t *testing.T) {
	s, _ := setupGame(t)
	if err := s.SetTableStatus(context.Background(), "t1", "missing", TableStatusOpen, TableStatusLocked); !errors.Is(err, ErrTableNotFound) {
		t.Fatalf("missing table = %v, want ErrTableNotFound", err)
	}
}

// Concurrent identical transitions: the conditional update lets exactly one
// caller win; the loser observes ErrInvalidTableTransition.
func TestSetTableStatusConcurrentSingleWinner(t *testing.T) {
	s, _ := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, TableStatusOpen)

	const workers = 4
	start := make(chan struct{})
	results := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			<-start
			results <- s.SetTableStatus(ctx, "t1", "table-1", TableStatusOpen, TableStatusLocked)
		}()
	}
	close(start)

	var wins, transitions int
	for i := 0; i < workers; i++ {
		switch err := <-results; {
		case err == nil:
			wins++
		case errors.Is(err, ErrInvalidTableTransition):
			transitions++
		default:
			t.Fatalf("unexpected concurrent error: %v", err)
		}
	}
	if wins != 1 || transitions != workers-1 {
		t.Fatalf("wins = %d transitions = %d, want 1 and %d", wins, transitions, workers-1)
	}
	table, err := s.GetTable(ctx, "t1", "table-1")
	if err != nil {
		t.Fatalf("get table: %v", err)
	}
	if table.Status != TableStatusLocked {
		t.Fatalf("status = %d, want %d", table.Status, TableStatusLocked)
	}
}

func TestSetTableStatusRejectsCloseWithActiveRound(t *testing.T) {
	s, _ := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, TableStatusOpen)
	spec := testRoundSpec("round-block-close")
	if err := s.CreateRound(ctx, spec); err != nil {
		t.Fatalf("create round: %v", err)
	}
	if err := s.OpenRound(ctx, "t1", spec.ID); err != nil {
		t.Fatalf("open round: %v", err)
	}
	if err := s.SetTableStatus(ctx, "t1", "table-1", TableStatusOpen, TableStatusClosed); !errors.Is(err, ErrInvalidTableTransition) {
		t.Fatalf("close with active round = %v, want ErrInvalidTableTransition", err)
	}
	table, err := s.GetTable(ctx, "t1", "table-1")
	if err != nil {
		t.Fatalf("get table: %v", err)
	}
	if table.Status != TableStatusOpen {
		t.Fatalf("status = %d, want open", table.Status)
	}
}
