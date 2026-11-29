package game

import (
	"context"
	"errors"
	"testing"
	"time"
)

func testRoundSpec(roundID string) RoundSpec {
	opened := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	return RoundSpec{
		ID:            roundID,
		TenantID:      "t1",
		TableID:       "table-1",
		Kind:          RoundKindInstant,
		RoundNo:       1,
		OpenedAt:      opened,
		LockAt:        opened.Add(time.Hour),
		PluginVersion: "v1",
	}
}

func seedRoundStatus(t *testing.T, s *Store, roundID string, status int16) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `
		INSERT INTO rounds (id, tenant_id, table_id, kind, round_no, status, opened_at, lock_at, result_code)
		VALUES ($1, 't1', 'table-1', 1, 1, $2::smallint, now(), now() + interval '1 hour', CASE WHEN $2::smallint >= 4 THEN '4,3,4' ELSE NULL END)`,
		roundID, status); err != nil {
		t.Fatalf("seed round status %d: %v", status, err)
	}
}

func roundStatus(t *testing.T, s *Store, roundID string) int16 {
	t.Helper()
	var status int16
	if err := s.pool.QueryRow(context.Background(), `SELECT status FROM rounds WHERE id = $1`, roundID).Scan(&status); err != nil {
		t.Fatalf("query round status: %v", err)
	}
	return status
}

func TestRoundLifecycleAndDiceSettlement(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, 1)

	if err := s.CreateRound(ctx, testRoundSpec("dice.sicbo:table-1:1")); err != nil {
		t.Fatalf("create round: %v", err)
	}
	if got := roundStatus(t, s, "dice.sicbo:table-1:1"); got != RoundStatusScheduled {
		t.Fatalf("created status = %d, want 1", got)
	}
	if err := s.OpenRound(ctx, "t1", "dice.sicbo:table-1:1"); err != nil {
		t.Fatalf("open round: %v", err)
	}
	betID, err := s.PlaceBet(ctx, lg, "t1", "u1", "dice.sicbo:table-1:1", "dice.sicbo", "table-1", "CNY", 1000, "2.00", "main.big", "big", "round-lifecycle")
	if err != nil {
		t.Fatalf("place bet: %v", err)
	}
	if err := s.LockRound(ctx, "t1", "dice.sicbo:table-1:1"); err != nil {
		t.Fatalf("lock round: %v", err)
	}
	if _, err := s.PlaceBet(ctx, lg, "t1", "u1", "dice.sicbo:table-1:1", "dice.sicbo", "table-1", "CNY", 1000, "2.00", "main.big", "big", "after-lock"); err == nil {
		t.Fatal("PlaceBet after lock must be rejected")
	}
	if err := s.DrawRound(ctx, "t1", "dice.sicbo:table-1:1", "4,3,4", map[string]string{"source": "test"}); err != nil {
		t.Fatalf("draw round: %v", err)
	}
	stats, err := s.SettleRound(ctx, lg, "t1", "dice.sicbo:table-1:1")
	if err != nil {
		t.Fatalf("settle round: %v", err)
	}
	if stats.Scanned != 1 || stats.Settled != 1 || stats.Errors != 0 {
		t.Fatalf("settle stats = %+v, want scanned 1 settled 1 errors 0", stats)
	}
	if got := roundStatus(t, s, "dice.sicbo:table-1:1"); got != RoundStatusSettled {
		t.Fatalf("settled status = %d, want 6", got)
	}
	var drawAt, settledAt time.Time
	var resultCode string
	if err := s.pool.QueryRow(ctx, `SELECT draw_at, settled_at, result_code FROM rounds WHERE id = $1`, "dice.sicbo:table-1:1").Scan(&drawAt, &settledAt, &resultCode); err != nil {
		t.Fatalf("query round timestamps: %v", err)
	}
	if drawAt.IsZero() || settledAt.IsZero() || resultCode != "4,3,4" {
		t.Fatalf("round result = draw %v settle %v code %q, want populated timestamps and result", drawAt, settledAt, resultCode)
	}
	if got := betStatusOf(t, s, betID); got != BetStatusSettled {
		t.Fatalf("bet status = %d, want 4", got)
	}
	wantBalance(t, lg, walletID, 11000, 0)
}

func TestSettleRoundUsesPluginEvaluatorForNonDiceGame(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedGameTable(t, s, "t1", "table-1", "custom.game", "CNY", 100, 5000, TableStatusOpen)
	if err := s.CreateRound(ctx, testRoundSpec("custom-round")); err != nil {
		t.Fatal(err)
	}
	if err := s.OpenRound(ctx, "t1", "custom-round"); err != nil {
		t.Fatal(err)
	}
	betID, err := s.PlaceBet(ctx, lg, "t1", "u1", "custom-round", "custom.game", "table-1", "CNY", 1000, "3.00", "color", "red", "custom-bet")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LockRound(ctx, "t1", "custom-round"); err != nil {
		t.Fatal(err)
	}
	if err := s.DrawRound(ctx, "t1", "custom-round", "red", nil); err != nil {
		t.Fatal(err)
	}
	called := false
	stats, err := s.SettleRoundWithEvaluator(ctx, lg, "t1", "custom-round", func(gameID, selection, resultCode string, stake int64) (bool, int64, error) {
		called = true
		if gameID != "custom.game" || selection != "red" || resultCode != "red" || stake != 1000 {
			t.Fatalf("evaluator input = %q %q %q %d", gameID, selection, resultCode, stake)
		}
		return true, 3000, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !called || stats.Scanned != 1 || stats.Settled != 1 || stats.Errors != 0 {
		t.Fatalf("called=%v stats=%+v", called, stats)
	}
	if got := betStatusOf(t, s, betID); got != BetStatusSettled {
		t.Fatalf("bet status = %d, want settled", got)
	}
	wantBalance(t, lg, walletID, 12000, 0)
}

func TestCreateRoundMissingTableUsesSentinel(t *testing.T) {
	s, _ := setupGame(t)
	spec := testRoundSpec("round-missing-table")
	spec.TableID = "missing"
	if err := s.CreateRound(context.Background(), spec); !errors.Is(err, ErrTableNotFound) {
		t.Fatalf("create round on missing table = %v, want ErrTableNotFound", err)
	}
}

func TestCancelRoundRecordsEndedAt(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, TableStatusOpen)
	spec := testRoundSpec("round-cancel-ended")
	if err := s.CreateRound(ctx, spec); err != nil {
		t.Fatalf("create round: %v", err)
	}
	if err := s.OpenRound(ctx, "t1", spec.ID); err != nil {
		t.Fatalf("open round: %v", err)
	}
	if _, err := s.CancelRound(ctx, lg, "t1", spec.ID); err != nil {
		t.Fatalf("cancel round: %v", err)
	}
	var endedAt time.Time
	if err := s.pool.QueryRow(ctx, `SELECT COALESCE(ended_at, 'epoch'::timestamptz) FROM rounds WHERE id = $1`, spec.ID).Scan(&endedAt); err != nil {
		t.Fatalf("read ended_at: %v", err)
	}
	if endedAt.IsZero() || endedAt.Unix() == 0 {
		t.Fatalf("ended_at = %v, want populated", endedAt)
	}
}

func TestVoidRoundRecordsEndedAt(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, TableStatusOpen)
	seedRoundStatus(t, s, "round-void-ended", RoundStatusSettled)
	if _, err := s.VoidRound(ctx, lg, "t1", "round-void-ended"); err != nil {
		t.Fatalf("void round: %v", err)
	}
	var endedAt time.Time
	if err := s.pool.QueryRow(ctx, `SELECT COALESCE(ended_at, 'epoch'::timestamptz) FROM rounds WHERE id = $1`, "round-void-ended").Scan(&endedAt); err != nil {
		t.Fatalf("read ended_at: %v", err)
	}
	if endedAt.IsZero() || endedAt.Unix() == 0 {
		t.Fatalf("ended_at = %v, want populated", endedAt)
	}
}

func TestOpenRoundRejectsClosedTable(t *testing.T) {
	s, _ := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, 1)
	if err := s.CreateRound(ctx, testRoundSpec("closed-table-round")); err != nil {
		t.Fatalf("create round: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE game_tables SET status = 4 WHERE id = 'table-1'`); err != nil {
		t.Fatalf("close table: %v", err)
	}
	if err := s.OpenRound(ctx, "t1", "closed-table-round"); err == nil {
		t.Fatal("OpenRound must reject a closed table")
	}
	if got := roundStatus(t, s, "closed-table-round"); got != RoundStatusScheduled {
		t.Fatalf("round status = %d, want %d", got, RoundStatusScheduled)
	}
}

func TestRoundRejectsIllegalTransitions(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, 1)

	tests := []struct {
		name   string
		status int16
		run    func(string) error
	}{
		{name: "open from open", status: RoundStatusOpen, run: func(id string) error { return s.OpenRound(ctx, "t1", id) }},
		{name: "open from locked", status: RoundStatusLocked, run: func(id string) error { return s.OpenRound(ctx, "t1", id) }},
		{name: "lock from scheduled", status: RoundStatusScheduled, run: func(id string) error { return s.LockRound(ctx, "t1", id) }},
		{name: "lock from drawing", status: RoundStatusDrawing, run: func(id string) error { return s.LockRound(ctx, "t1", id) }},
		{name: "draw from scheduled", status: RoundStatusScheduled, run: func(id string) error { return s.DrawRound(ctx, "t1", id, "1,2,3", nil) }},
		{name: "draw from open", status: RoundStatusOpen, run: func(id string) error { return s.DrawRound(ctx, "t1", id, "1,2,3", nil) }},
		{name: "draw from settled", status: RoundStatusSettled, run: func(id string) error { return s.DrawRound(ctx, "t1", id, "1,2,3", nil) }},
		{name: "settle from scheduled", status: RoundStatusScheduled, run: func(id string) error { _, err := s.SettleRound(ctx, lg, "t1", id); return err }},
		{name: "settle from open", status: RoundStatusOpen, run: func(id string) error { _, err := s.SettleRound(ctx, lg, "t1", id); return err }},
		{name: "settle from locked", status: RoundStatusLocked, run: func(id string) error { _, err := s.SettleRound(ctx, lg, "t1", id); return err }},
		{name: "cancel from drawing", status: RoundStatusDrawing, run: func(id string) error { _, err := s.CancelRound(ctx, lg, "t1", id); return err }},
		{name: "cancel from settling", status: RoundStatusSettling, run: func(id string) error { _, err := s.CancelRound(ctx, lg, "t1", id); return err }},
		{name: "cancel from settled", status: RoundStatusSettled, run: func(id string) error { _, err := s.CancelRound(ctx, lg, "t1", id); return err }},
		{name: "void from scheduled", status: RoundStatusScheduled, run: func(id string) error { _, err := s.VoidRound(ctx, lg, "t1", id); return err }},
		{name: "void from open", status: RoundStatusOpen, run: func(id string) error { _, err := s.VoidRound(ctx, lg, "t1", id); return err }},
		{name: "void from locked", status: RoundStatusLocked, run: func(id string) error { _, err := s.VoidRound(ctx, lg, "t1", id); return err }},
		{name: "void from drawing", status: RoundStatusDrawing, run: func(id string) error { _, err := s.VoidRound(ctx, lg, "t1", id); return err }},
		{name: "void from settling", status: RoundStatusSettling, run: func(id string) error { _, err := s.VoidRound(ctx, lg, "t1", id); return err }},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id := "illegal-" + string(rune('a'+i))
			seedRoundStatus(t, s, id, tt.status)
			t.Cleanup(func() {
				if _, err := s.pool.Exec(context.Background(), `DELETE FROM rounds WHERE id = $1`, id); err != nil {
					t.Errorf("clean illegal-transition round: %v", err)
				}
			})
			if err := tt.run(id); err == nil {
				t.Fatal("illegal transition must be rejected")
			}
		})
	}
}

func TestCancelRoundRefundsAndIsIdempotent(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedGameTable(t, s, "t1", "table-1", "game-1", "CNY", 100, 5000, 1)
	seedRound(t, s, "t1", "round-1")
	betID := mustPlaceBet(t, s, lg, "cancel-refund")

	stats, err := s.CancelRound(ctx, lg, "t1", "round-1")
	if err != nil {
		t.Fatalf("cancel round: %v", err)
	}
	if stats.Scanned != 1 || stats.Refunded != 1 || stats.Errors != 0 {
		t.Fatalf("cancel stats = %+v, want scanned 1 refunded 1 errors 0", stats)
	}
	if got := roundStatus(t, s, "round-1"); got != RoundStatusCancelled {
		t.Fatalf("round status = %d, want 7", got)
	}
	if got := betStatusOf(t, s, betID); got != BetStatusCancelled {
		t.Fatalf("bet status = %d, want 5", got)
	}
	if got := countRows(t, s, `SELECT count(*) FROM bet_items WHERE bet_id = $1 AND status = 5`, betID); got != 1 {
		t.Fatalf("cancelled items = %d, want 1", got)
	}
	wantBalance(t, lg, walletID, 10000, 0)
	refunded, err := lg.JournalExists(ctx, "refund:"+betID)
	if err != nil || !refunded {
		t.Fatalf("refund journal exists = %v, err = %v", refunded, err)
	}

	stats, err = s.CancelRound(ctx, lg, "t1", "round-1")
	if err != nil {
		t.Fatalf("retry cancel round: %v", err)
	}
	if stats.Scanned != 0 || stats.Refunded != 0 || stats.Errors != 0 {
		t.Fatalf("retry stats = %+v, want all zero", stats)
	}
	wantBalance(t, lg, walletID, 10000, 0)
}

func TestCancelRoundAllowedFromScheduledOpenAndLocked(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	seedGameTable(t, s, "t1", "table-1", "game-1", "CNY", 100, 5000, 1)
	for i, status := range []int16{RoundStatusScheduled, RoundStatusOpen, RoundStatusLocked} {
		id := "cancel-allowed-" + string(rune('a'+i))
		seedRoundStatus(t, s, id, status)
		if _, err := s.CancelRound(ctx, lg, "t1", id); err != nil {
			t.Fatalf("cancel from status %d: %v", status, err)
		}
		if got := roundStatus(t, s, id); got != RoundStatusCancelled {
			t.Fatalf("status from %d = %d, want 7", status, got)
		}
	}
}

func TestSettleRoundContinuesAfterBetFailure(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, 1)
	seedRound(t, s, "t1", "round-1")
	goodID, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "dice.sicbo", "table-1", "CNY", 1000, "2.00", "main.big", "big", "good")
	if err != nil {
		t.Fatalf("place good bet: %v", err)
	}
	badID, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "dice.sicbo", "table-1", "CNY", 1000, "2.00", "main.small", "small", "bad")
	if err != nil {
		t.Fatalf("place bad bet: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE bet_items SET selection = 'invalid' WHERE bet_id = $1`, badID); err != nil {
		t.Fatalf("corrupt selection: %v", err)
	}
	if err := s.LockRound(ctx, "t1", "round-1"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	if err := s.DrawRound(ctx, "t1", "round-1", "4,3,4", nil); err != nil {
		t.Fatalf("draw: %v", err)
	}

	stats, err := s.SettleRound(ctx, lg, "t1", "round-1")
	if err == nil {
		t.Fatal("settle round must report the invalid selection")
	}
	if stats.Scanned != 2 || stats.Settled != 1 || stats.Errors != 1 {
		t.Fatalf("stats = %+v, want scanned 2 settled 1 errors 1", stats)
	}
	if got := roundStatus(t, s, "round-1"); got != RoundStatusSettling {
		t.Fatalf("round status = %d, want 5", got)
	}
	if got := betStatusOf(t, s, goodID); got != BetStatusSettled {
		t.Fatalf("good bet status = %d, want 4", got)
	}
	if got := betStatusOf(t, s, badID); got != BetStatusAccepted {
		t.Fatalf("bad bet status = %d, want 2", got)
	}

	if _, err := s.pool.Exec(ctx, `UPDATE bet_items SET selection = 'small' WHERE bet_id = $1`, badID); err != nil {
		t.Fatalf("fix selection: %v", err)
	}
	stats, err = s.SettleRound(ctx, lg, "t1", "round-1")
	if err != nil {
		t.Fatalf("retry settle round: %v", err)
	}
	if stats.Scanned != 1 || stats.Settled != 1 || stats.Errors != 0 {
		t.Fatalf("retry stats = %+v, want scanned 1 settled 1 errors 0", stats)
	}
	if got := roundStatus(t, s, "round-1"); got != RoundStatusSettled {
		t.Fatalf("round status = %d, want 6", got)
	}
	wantBalance(t, lg, walletID, 10000, 0)
}

func TestSettleRoundFailureCanBeCompletedBySweep(t *testing.T) {
	s, lg := setupGame(t)
	ctx := context.Background()
	walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
	seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, 1)
	seedRound(t, s, "t1", "round-1")
	betID, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "dice.sicbo", "table-1", "CNY", 1000, "2.00", "main.big", "big", "sweep-after-round")
	if err != nil {
		t.Fatalf("place bet: %v", err)
	}
	if err := s.LockRound(ctx, "t1", "round-1"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	if err := s.DrawRound(ctx, "t1", "round-1", "4,3,4", nil); err != nil {
		t.Fatalf("draw: %v", err)
	}

	if _, err := s.SettleRound(ctx, brokenLedgerStore(t), "t1", "round-1"); err == nil {
		t.Fatal("settle round must fail while ledger is down")
	}
	if got := roundStatus(t, s, "round-1"); got != RoundStatusSettling {
		t.Fatalf("round status = %d, want 5", got)
	}
	if got := betStatusOf(t, s, betID); got != BetStatusAccepted {
		t.Fatalf("bet status = %d, want 2", got)
	}

	sweepStats, err := s.SweepUnfinishedSettlements(ctx, lg, 0)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if sweepStats.Scanned != 1 || sweepStats.Finalized != 1 || sweepStats.Errors != 0 {
		t.Fatalf("sweep stats = %+v, want scanned 1 finalized 1 errors 0", sweepStats)
	}
	if _, err := s.SettleRound(ctx, lg, "t1", "round-1"); err != nil {
		t.Fatalf("finalize round after sweep: %v", err)
	}
	if got := roundStatus(t, s, "round-1"); got != RoundStatusSettled {
		t.Fatalf("round status = %d, want 6", got)
	}
	wantBalance(t, lg, walletID, 11000, 0)
}

func TestVoidRoundReversesSettledBets(t *testing.T) {
	tests := []struct {
		name            string
		selection       string
		result          string
		wantAfterSettle int64
	}{
		{name: "win claws back profit", selection: "big", result: "4,3,4", wantAfterSettle: 11000},
		{name: "loss refunds stake", selection: "small", result: "4,3,4", wantAfterSettle: 9000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, lg := setupGame(t)
			ctx := context.Background()
			walletID := seedWallet(t, lg, "t1", "u1", "CNY", 10000)
			seedGameTable(t, s, "t1", "table-1", "dice.sicbo", "CNY", 100, 5000, 1)
			seedRound(t, s, "t1", "round-1")
			betID, err := s.PlaceBet(ctx, lg, "t1", "u1", "round-1", "dice.sicbo", "table-1", "CNY", 1000, "2.00", "main.selection", tt.selection, "void")
			if err != nil {
				t.Fatalf("place bet: %v", err)
			}
			if err := s.LockRound(ctx, "t1", "round-1"); err != nil {
				t.Fatalf("lock: %v", err)
			}
			if err := s.DrawRound(ctx, "t1", "round-1", tt.result, nil); err != nil {
				t.Fatalf("draw: %v", err)
			}
			if _, err := s.SettleRound(ctx, lg, "t1", "round-1"); err != nil {
				t.Fatalf("settle: %v", err)
			}
			wantBalance(t, lg, walletID, tt.wantAfterSettle, 0)

			stats, err := s.VoidRound(ctx, lg, "t1", "round-1")
			if err != nil {
				t.Fatalf("void round: %v", err)
			}
			if stats.Scanned != 1 || stats.Refunded != 1 || stats.Errors != 0 {
				t.Fatalf("void stats = %+v, want scanned 1 refunded 1 errors 0", stats)
			}
			if got := roundStatus(t, s, "round-1"); got != RoundStatusVoided {
				t.Fatalf("round status = %d, want 8", got)
			}
			if got := betStatusOf(t, s, betID); got != BetStatusReversed {
				t.Fatalf("bet status = %d, want 6", got)
			}
			wantBalance(t, lg, walletID, 10000, 0)
			voided, err := lg.JournalExists(ctx, "void:"+betID)
			if err != nil || !voided {
				t.Fatalf("void journal exists = %v, err = %v", voided, err)
			}

			stats, err = s.VoidRound(ctx, lg, "t1", "round-1")
			if err != nil {
				t.Fatalf("retry void: %v", err)
			}
			if stats.Scanned != 0 || stats.Refunded != 0 || stats.Errors != 0 {
				t.Fatalf("retry stats = %+v, want all zero", stats)
			}
			wantBalance(t, lg, walletID, 10000, 0)
		})
	}
}

func TestRoundNotFoundErrorsAreExplicit(t *testing.T) {
	s, lg := setupGame(t)
	err := s.OpenRound(context.Background(), "t1", "missing")
	if err == nil || !errors.Is(err, ErrRoundNotFound) {
		t.Fatalf("OpenRound missing = %v, want ErrRoundNotFound", err)
	}
	if _, err := s.CancelRound(context.Background(), lg, "t1", "missing"); !errors.Is(err, ErrRoundNotFound) {
		t.Fatalf("CancelRound missing = %v, want ErrRoundNotFound", err)
	}
}
