package canada28

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"bcgame/internal/draw"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type settleQueryTracer struct {
	mu          sync.Mutex
	oddsQueries int
}

func (r *settleQueryTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "FROM canada28_odds") {
		r.mu.Lock()
		r.oddsQueries++
		r.mu.Unlock()
	}
	return ctx
}

func (r *settleQueryTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *settleQueryTracer) countOddsQueries() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.oddsQueries
}

func tracedCanadaService(t *testing.T, env *testEnv, tracer pgx.QueryTracer) *Service {
	t.Helper()
	cfg := env.pool.Config().Copy()
	cfg.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	service := NewService(pool, env.games, env.ledger)
	t.Cleanup(service.Close)
	return service
}

func seedSettlementBets(t *testing.T, env *testEnv, count int) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < count; i++ {
		snapshot := fmt.Sprintf(`{"game_id":"canada28","selection":"number:0","multiplier_bps":270000,"odds_version":1,"config_hash":%q}`, DefaultOdds().ConfigHash())
		if _, err := env.games.PlaceBet(ctx, env.ledger, "t1", "u1", "round-ca", GameID, "table-ca", "CNY", 1000, snapshot, "canada28.selection", "number:0", fmt.Sprintf("query-bet-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSettleLoadsPinnedOddsOnceForAllBets(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	ctx := context.Background()
	now := time.Now()
	env.seed(t, now.Add(-2*time.Hour), now.Add(-time.Hour))
	period, err := env.service.CreatePeriod(ctx, CreatePeriodInput{TenantID: "t1", RoundID: "round-ca", TableID: "table-ca", PeriodNo: 20260101001, BettingOpensAt: now.Add(-3 * time.Hour), BettingClosesAt: now.Add(-2 * time.Hour), DrawAt: now.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	seedSettlementBets(t, env, 12)
	if _, err := env.service.CloseBetting(ctx, "t1", period.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Reveal(ctx, "t1", period.ID); err != nil {
		t.Fatal(err)
	}

	tracer := &settleQueryTracer{}
	service := tracedCanadaService(t, env, tracer)
	stats, err := service.Settle(ctx, "t1", period.ID)
	if err != nil {
		t.Fatalf("Settle: %v", err)
	}
	if stats.Scanned != 12 || stats.Settled != 12 || stats.PayoutMinor != 324000 {
		t.Fatalf("Settle = %+v, want 12 scanned, 12 settled, payout 324000", stats)
	}
	if got := tracer.countOddsQueries(); got != 1 {
		t.Fatalf("settlement issued %d canada28_odds queries for 12 bets, want 1", got)
	}
	t.Logf("settlement odds queries: %d for %d bets", tracer.countOddsQueries(), stats.Scanned)
	var versionOne, versionTwo, wrongHash int
	if err := env.pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE (bi.odds_snapshot::jsonb->>'odds_version')::bigint=1),
		       count(*) FILTER (WHERE (bi.odds_snapshot::jsonb->>'odds_version')::bigint=2),
		       count(*) FILTER (WHERE bi.odds_snapshot::jsonb->>'config_hash' <> $1)
		FROM bets b JOIN bet_items bi ON bi.bet_id=b.id
		WHERE b.round_id=$2`, DefaultOdds().ConfigHash(), period.ID).Scan(&versionOne, &versionTwo, &wrongHash); err != nil {
		t.Fatal(err)
	}
	if versionOne != 12 || versionTwo != 0 || wrongHash != 0 {
		t.Fatalf("pinned versions/hashes = %d/%d/%d, want 12/0/0", versionOne, versionTwo, wrongHash)
	}
	var drawStatus string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM draws WHERE id=$1`, period.ID).Scan(&drawStatus); err != nil {
		t.Fatal(err)
	}
	if drawStatus != string(draw.StatusSettled) {
		t.Fatalf("draw status = %s, want settled", drawStatus)
	}
}

func TestSettleBatchOddsPreservesHistoricalVersions(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	ctx := context.Background()
	now := time.Now()
	env.seed(t, now.Add(-2*time.Hour), now.Add(-time.Hour))
	period, err := env.service.CreatePeriod(ctx, CreatePeriodInput{TenantID: "t1", RoundID: "round-ca", TableID: "table-ca", PeriodNo: 20260101001, BettingOpensAt: now.Add(-3 * time.Hour), BettingClosesAt: now.Add(-2 * time.Hour), DrawAt: now.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	changed := DefaultOdds()
	changed.Multipliers["number:0"] = 280000
	versionTwo, err := env.service.SaveOdds(ctx, "t1", changed)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		version, hash, multiplier := int64(1), DefaultOdds().ConfigHash(), int64(270000)
		if i%2 == 1 {
			version, hash, multiplier = versionTwo.Version, versionTwo.ConfigHash, 280000
		}
		snapshot := fmt.Sprintf(`{"game_id":"canada28","selection":"number:0","multiplier_bps":%d,"odds_version":%d,"config_hash":%q}`, multiplier, version, hash)
		if _, err := env.games.PlaceBet(ctx, env.ledger, "t1", "u1", "round-ca", GameID, "table-ca", "CNY", 1000, snapshot, "canada28.selection", "number:0", fmt.Sprintf("version-bet-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.service.CloseBetting(ctx, "t1", period.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Reveal(ctx, "t1", period.ID); err != nil {
		t.Fatal(err)
	}

	tracer := &settleQueryTracer{}
	service := tracedCanadaService(t, env, tracer)
	stats, err := service.Settle(ctx, "t1", period.ID)
	if err != nil {
		t.Fatalf("Settle: %v", err)
	}
	if stats.Scanned != 12 || stats.Settled != 12 || stats.PayoutMinor != 330000 {
		t.Fatalf("Settle = %+v, want 12 scanned/settled and historical-version payout 330000", stats)
	}
	if got := tracer.countOddsQueries(); got != 1 {
		t.Fatalf("settlement issued %d canada28_odds queries across two versions, want 1", got)
	}
	t.Logf("settlement odds queries: %d for %d bets across two versions", tracer.countOddsQueries(), stats.Scanned)
	var pinned int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM bets b JOIN bet_items bi ON bi.bet_id=b.id WHERE b.round_id=$1 AND (bi.odds_snapshot::jsonb->>'odds_version')::bigint IN (1,2)`, period.ID).Scan(&pinned); err != nil {
		t.Fatal(err)
	}
	if pinned != 12 {
		t.Fatalf("bets pinned to historical versions = %d, want 12", pinned)
	}
}

func TestSettleBatchOddsRejectsSnapshotIntegrityMismatch(t *testing.T) {
	for _, tc := range []struct {
		name, path, value, wantError string
	}{
		{"config hash", "{config_hash}", `"0000000000000000000000000000000000000000000000000000000000000000"`, "odds integrity"},
		{"multiplier", "{multiplier_bps}", "1", "odds mismatch"},
		{"game", "{game_id}", `"other"`, "invalid pinned odds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
			ctx := context.Background()
			now := time.Now()
			env.seed(t, now.Add(-2*time.Hour), now.Add(-time.Hour))
			period, err := env.service.CreatePeriod(ctx, CreatePeriodInput{TenantID: "t1", RoundID: "round-ca", TableID: "table-ca", PeriodNo: 20260101001, BettingOpensAt: now.Add(-3 * time.Hour), BettingClosesAt: now.Add(-2 * time.Hour), DrawAt: now.Add(-time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			seedSettlementBets(t, env, 2)
			if _, err := env.pool.Exec(ctx, `UPDATE bet_items SET odds_snapshot=jsonb_set(odds_snapshot::jsonb,$1::text[],$2::jsonb)::text WHERE item_no=1`, tc.path, tc.value); err != nil {
				t.Fatal(err)
			}
			if _, err := env.service.CloseBetting(ctx, "t1", period.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := env.service.Reveal(ctx, "t1", period.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := env.service.Settle(ctx, "t1", period.ID); err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("Settle error = %v, want %q", err, tc.wantError)
			}
			var accepted, settled int
			if err := env.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status=2),count(*) FILTER (WHERE status=4) FROM bets WHERE round_id=$1`, period.ID).Scan(&accepted, &settled); err != nil {
				t.Fatal(err)
			}
			if accepted != 2 || settled != 0 {
				t.Fatalf("failed settlement bet statuses = %d accepted, %d settled", accepted, settled)
			}
		})
	}
}

func TestSettleBatchOddsRejectsMissingVersionWithoutPartialSettlement(t *testing.T) {
	env := setup(t, strings.NewReader(strings.Repeat("\x00", 4096)))
	ctx := context.Background()
	now := time.Now()
	env.seed(t, now.Add(-2*time.Hour), now.Add(-time.Hour))
	period, err := env.service.CreatePeriod(ctx, CreatePeriodInput{TenantID: "t1", RoundID: "round-ca", TableID: "table-ca", PeriodNo: 20260101001, BettingOpensAt: now.Add(-3 * time.Hour), BettingClosesAt: now.Add(-2 * time.Hour), DrawAt: now.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	seedSettlementBets(t, env, 2)
	if _, err := env.pool.Exec(ctx, `UPDATE bet_items SET odds_snapshot=jsonb_set(odds_snapshot::jsonb,'{odds_version}','99'::jsonb)::text WHERE item_no=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.CloseBetting(ctx, "t1", period.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Reveal(ctx, "t1", period.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Settle(ctx, "t1", period.ID); err == nil {
		t.Fatal("Settle accepted a missing historical odds version")
	}
	var status string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM draws WHERE id=$1`, period.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != string(draw.StatusResultPublished) {
		t.Fatalf("failed settlement draw status = %s, want result_published", status)
	}
	var accepted, settled int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status=2),count(*) FILTER (WHERE status=4) FROM bets WHERE round_id=$1`, period.ID).Scan(&accepted, &settled); err != nil {
		t.Fatal(err)
	}
	if accepted != 2 || settled != 0 {
		t.Fatalf("failed settlement bet statuses = %d accepted, %d settled", accepted, settled)
	}
}
