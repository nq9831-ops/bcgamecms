package game

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCurrentRoundReturnsActiveRoundAndNoRound(t *testing.T) {
	s, _ := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, TableStatusOpen)

	if _, err := s.CurrentRound(ctx, "t1", "table-1"); !errors.Is(err, ErrNoRound) {
		t.Fatalf("current round without rounds = %v, want ErrNoRound", err)
	}
	spec := testRoundSpec("round-current")
	spec.DrawAt = spec.LockAt.Add(10 * time.Second)
	if err := s.CreateRound(ctx, spec); err != nil {
		t.Fatalf("create round: %v", err)
	}
	if err := s.OpenRound(ctx, "t1", spec.ID); err != nil {
		t.Fatalf("open round: %v", err)
	}
	round, err := s.CurrentRound(ctx, "t1", "table-1")
	if err != nil {
		t.Fatalf("current round: %v", err)
	}
	if round.ID != spec.ID || round.TableID != spec.TableID || round.Status != RoundStatusOpen ||
		!round.LockAt.Equal(spec.LockAt) || round.DrawAt == nil || !round.DrawAt.Equal(spec.DrawAt) {
		t.Fatalf("current round = %+v", round)
	}
	if _, err := s.CurrentRound(ctx, "t2", "table-1"); !errors.Is(err, ErrNoRound) {
		t.Fatalf("other tenant current round = %v, want ErrNoRound", err)
	}
}

func TestOrchestratorRoundLifecycleAndIdempotency(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, TableStatusOpen)

	now := time.Now().UTC().Truncate(time.Second)
	drawCalls := 0
	o := Orchestrator{
		Store:  s,
		Ledger: lg,
		Now:    func() time.Time { return now },
		Draw: func(tableID, roundID string) (string, map[string]string, error) {
			drawCalls++
			if tableID != "table-1" || roundID == "" {
				t.Fatalf("draw args = %q, %q", tableID, roundID)
			}
			return "4,3,4", map[string]string{"dice_1": "4", "dice_2": "3", "dice_3": "4"}, nil
		},
		Schedules: []TableSchedule{{
			TableID: "table-1", GameID: "dice.sicbo",
			RoundInterval: 30 * time.Second, BettingWindow: 20 * time.Second,
		}},
	}

	if err := o.Step(ctx, "t1"); err != nil {
		t.Fatalf("create/open step: %v", err)
	}
	round, err := s.CurrentRound(ctx, "t1", "table-1")
	if err != nil {
		t.Fatalf("current round: %v", err)
	}
	if round.Status != RoundStatusOpen {
		t.Fatalf("status = %d, want open", round.Status)
	}
	wantRoundNo, err := strconv.ParseInt(now.Format("20060102150405"), 10, 64)
	if err != nil {
		t.Fatalf("parse round no: %v", err)
	}
	if round.RoundNo != wantRoundNo {
		t.Fatalf("round_no = %d, want %d", round.RoundNo, wantRoundNo)
	}
	if !round.LockAt.Equal(now.Add(20*time.Second)) || round.DrawAt == nil || !round.DrawAt.Equal(now.Add(30*time.Second)) {
		t.Fatalf("schedule times = lock %v draw %v", round.LockAt, round.DrawAt)
	}
	if err := o.Step(ctx, "t1"); err != nil {
		t.Fatalf("repeat step: %v", err)
	}
	if got := countRows(t, s, `SELECT count(*) FROM rounds WHERE table_id = 'table-1'`); got != 1 {
		t.Fatalf("round count after repeat = %d, want 1", got)
	}

	now = round.LockAt
	if err := o.Step(ctx, "t1"); err != nil {
		t.Fatalf("lock step: %v", err)
	}
	round, err = s.CurrentRound(ctx, "t1", "table-1")
	if err != nil || round.Status != RoundStatusLocked {
		t.Fatalf("locked round = %+v, err = %v", round, err)
	}
	now = round.LockAt.Add(time.Second)
	if err := o.Step(ctx, "t1"); err != nil {
		t.Fatalf("early step: %v", err)
	}
	if got := roundStatus(t, s, round.ID); got != RoundStatusLocked {
		t.Fatalf("early status = %d, want locked", got)
	}

	scheduledDrawAt := *round.DrawAt
	now = scheduledDrawAt
	if err := o.Step(ctx, "t1"); err != nil {
		t.Fatalf("draw step: %v", err)
	}
	round, err = s.CurrentRound(ctx, "t1", "table-1")
	if err != nil || round.Status != RoundStatusDrawing {
		t.Fatalf("drawing round = %+v, err = %v", round, err)
	}
	if round.DrawAt == nil || !round.DrawAt.Equal(scheduledDrawAt) {
		t.Fatalf("draw_at = %v, want scheduled %v", round.DrawAt, scheduledDrawAt)
	}
	if drawCalls != 1 || round.ResultCode != "4,3,4" {
		t.Fatalf("draw result = calls %d code %q", drawCalls, round.ResultCode)
	}
	var meta map[string]string
	if err := json.Unmarshal(round.ResultMeta, &meta); err != nil {
		t.Fatalf("decode result meta: %v", err)
	}
	if meta["dice_1"] != "4" || meta["dice_2"] != "3" || meta["dice_3"] != "4" {
		t.Fatalf("result meta = %v", meta)
	}

	now = round.DrawAt.Add(4 * time.Second)
	if err := o.Step(ctx, "t1"); err != nil {
		t.Fatalf("early settle step: %v", err)
	}
	if got := roundStatus(t, s, round.ID); got != RoundStatusDrawing {
		t.Fatalf("early settle status = %d, want drawing", got)
	}
	now = round.DrawAt.Add(5 * time.Second)
	if err := o.Step(ctx, "t1"); err != nil {
		t.Fatalf("settle step: %v", err)
	}
	if got := roundStatus(t, s, round.ID); got != RoundStatusSettled {
		t.Fatalf("settled status = %d, want settled", got)
	}
	if _, err := s.CurrentRound(ctx, "t1", "table-1"); !errors.Is(err, ErrNoRound) {
		t.Fatalf("current round after settle = %v, want ErrNoRound", err)
	}

	var endedAt time.Time
	if err := s.pool.QueryRow(ctx, `SELECT ended_at FROM rounds WHERE id = $1`, round.ID).Scan(&endedAt); err != nil {
		t.Fatalf("read ended_at: %v", err)
	}
	if endedAt.IsZero() {
		t.Fatalf("ended_at = %v, want populated", endedAt)
	}
	now = endedAt.Add(30 * time.Second)
	if err := o.Step(ctx, "t1"); err != nil {
		t.Fatalf("next round step: %v", err)
	}
	next, err := s.CurrentRound(ctx, "t1", "table-1")
	if err != nil {
		t.Fatalf("next current round: %v", err)
	}
	if next.ID == round.ID || next.Status != RoundStatusOpen || next.RoundNo == round.RoundNo {
		t.Fatalf("next round = %+v, previous = %+v", next, round)
	}
}

func TestOrchestratorConcurrentStepsCreateSingleRound(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, TableStatusOpen)
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	o := Orchestrator{
		Store: s, Ledger: lg, Now: func() time.Time { return now },
		Draw:      func(string, string) (string, map[string]string, error) { return "1,2,3", nil, nil },
		Schedules: []TableSchedule{{TableID: "table-1", GameID: "dice.sicbo", RoundInterval: 30 * time.Second, BettingWindow: 20 * time.Second}},
	}

	const workers = 4
	start := make(chan struct{})
	results := make(chan error, workers)
	var ready sync.WaitGroup
	ready.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			ready.Done()
			<-start
			results <- o.Step(ctx, "t1")
		}()
	}
	ready.Wait()
	close(start)
	for i := 0; i < workers; i++ {
		if err := waitError(t, results); err != nil {
			t.Fatalf("concurrent step %d: %v", i, err)
		}
	}
	if got := countRows(t, s, `SELECT count(*) FROM rounds`); got != 1 {
		t.Fatalf("concurrent steps created %d rounds, want 1", got)
	}
	round, err := s.CurrentRound(ctx, "t1", "table-1")
	if err != nil || round.Status != RoundStatusOpen {
		t.Fatalf("current round = %+v, err = %v", round, err)
	}
}

func TestOrchestratorConcurrentStepsWithSingleConnection(t *testing.T) {
	s, lg := setupGame(t)
	poolConfig, err := pgxpool.ParseConfig(testGameDSN())
	if err != nil {
		t.Fatalf("parse game pool config: %v", err)
	}
	poolConfig.MaxConns = 1
	poolConfig.MinConns = 0
	pool, err := pgxpool.NewWithConfig(context.Background(), poolConfig)
	if err != nil {
		t.Fatalf("create single-connection pool: %v", err)
	}
	s.pool.Close()
	s.pool = pool
	t.Cleanup(pool.Close)
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, TableStatusOpen)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	o := Orchestrator{
		Store: s, Ledger: lg, Now: func() time.Time { return now },
		Draw:      func(string, string) (string, map[string]string, error) { return "1,2,3", nil, nil },
		Schedules: []TableSchedule{{TableID: "table-1", GameID: "dice.sicbo", RoundInterval: 30 * time.Second, BettingWindow: 20 * time.Second}},
	}
	const workers = 2
	start := make(chan struct{})
	results := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			<-start
			results <- o.Step(ctx, "t1")
		}()
	}
	close(start)
	for i := 0; i < workers; i++ {
		if err := waitError(t, results); err != nil {
			t.Fatalf("single-connection step %d: %v", i, err)
		}
	}
	if got := countRows(t, s, `SELECT count(*) FROM rounds`); got != 1 {
		t.Fatalf("single-connection steps created %d rounds, want 1", got)
	}
}

func TestOrchestratorSkipsNonOpenTables(t *testing.T) {
	for _, status := range []int16{TableStatusLocked, TableStatusMaint, TableStatusClosed} {
		t.Run(strconv.Itoa(int(status)), func(t *testing.T) {
			s, lg := setupGame(t)
			seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, status)
			o := Orchestrator{
				Store: s, Ledger: lg, Now: time.Now,
				Draw:      func(string, string) (string, map[string]string, error) { return "1,2,3", nil, nil },
				Schedules: []TableSchedule{{TableID: "table-1", GameID: "dice.sicbo", RoundInterval: 30 * time.Second, BettingWindow: 20 * time.Second}},
			}
			if err := o.Step(context.Background(), "t1"); err != nil {
				t.Fatalf("step: %v", err)
			}
			if got := countRows(t, s, `SELECT count(*) FROM rounds`); got != 0 {
				t.Fatalf("round count = %d, want 0", got)
			}
		})
	}
}

func TestOrchestratorContinuesAfterTableFailure(t *testing.T) {
	s, lg := setupGame(t)
	seedGameTable(t, s, "t1", "table-good", "dice.sicbo", "CNY", 100, 5000, TableStatusOpen)
	o := Orchestrator{
		Store: s, Ledger: lg, Now: time.Now,
		Draw: func(string, string) (string, map[string]string, error) { return "1,2,3", nil, nil },
		Schedules: []TableSchedule{
			{TableID: "table-missing", GameID: "dice.sicbo", RoundInterval: 30 * time.Second, BettingWindow: 20 * time.Second},
			{TableID: "table-good", GameID: "dice.sicbo", RoundInterval: 30 * time.Second, BettingWindow: 20 * time.Second},
		},
	}
	if err := o.Step(context.Background(), "t1"); err == nil {
		t.Fatal("step must report the missing table")
	}
	round, err := s.CurrentRound(context.Background(), "t1", "table-good")
	if err != nil || round.Status != RoundStatusOpen {
		t.Fatalf("good table round = %+v, err = %v", round, err)
	}
}

func TestOrchestratorResumesScheduledAndSettlingRounds(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, TableStatusOpen)
	now := time.Now().UTC()
	spec := testRoundSpec("round-scheduled")
	spec.DrawAt = now.Add(30 * time.Second)
	if err := s.CreateRound(ctx, spec); err != nil {
		t.Fatalf("create scheduled round: %v", err)
	}
	o := Orchestrator{
		Store: s, Ledger: lg, Now: func() time.Time { return now },
		Draw:      func(string, string) (string, map[string]string, error) { return "1,2,3", nil, nil },
		Schedules: []TableSchedule{{TableID: "table-1", GameID: "dice.sicbo", RoundInterval: 30 * time.Second, BettingWindow: 20 * time.Second}},
	}
	if err := o.Step(ctx, "t1"); err != nil {
		t.Fatalf("resume scheduled: %v", err)
	}
	if got := roundStatus(t, s, spec.ID); got != RoundStatusOpen {
		t.Fatalf("scheduled resume status = %d, want open", got)
	}

	if err := s.LockRound(ctx, "t1", spec.ID); err != nil {
		t.Fatalf("lock: %v", err)
	}
	if err := s.DrawRound(ctx, "t1", spec.ID, "1,2,3", nil); err != nil {
		t.Fatalf("draw: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE rounds SET status = $2 WHERE id = $1`, spec.ID, RoundStatusSettling); err != nil {
		t.Fatalf("seed settling crash state: %v", err)
	}
	if err := o.Step(ctx, "t1"); err != nil {
		t.Fatalf("resume settling: %v", err)
	}
	if got := roundStatus(t, s, spec.ID); got != RoundStatusSettled {
		t.Fatalf("settling resume status = %d, want settled", got)
	}
}

func TestOrchestratorBackfillsMissingDrawAt(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, TableStatusOpen)
	spec := testRoundSpec("round-legacy-locked")
	if err := s.CreateRound(ctx, spec); err != nil {
		t.Fatalf("create round: %v", err)
	}
	if err := s.OpenRound(ctx, "t1", spec.ID); err != nil {
		t.Fatalf("open round: %v", err)
	}
	if err := s.LockRound(ctx, "t1", spec.ID); err != nil {
		t.Fatalf("lock round: %v", err)
	}
	wantDrawAt := spec.LockAt.Add(10 * time.Second)
	now := wantDrawAt.Add(10 * time.Second)
	o := Orchestrator{
		Store: s, Ledger: lg, Now: func() time.Time { return now },
		Draw:      func(string, string) (string, map[string]string, error) { return "1,2,3", nil, nil },
		Schedules: []TableSchedule{{TableID: "table-1", GameID: "dice.sicbo", RoundInterval: 30 * time.Second, BettingWindow: 20 * time.Second}},
	}
	if err := o.Step(ctx, "t1"); err != nil {
		t.Fatalf("draw legacy round: %v", err)
	}
	round, err := s.CurrentRound(ctx, "t1", "table-1")
	if err != nil {
		t.Fatalf("current round: %v", err)
	}
	if round.Status != RoundStatusDrawing || round.DrawAt == nil || !round.DrawAt.Equal(wantDrawAt) {
		t.Fatalf("legacy round = %+v, want drawing at %v", round, wantDrawAt)
	}
}
