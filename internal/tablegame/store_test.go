package tablegame

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"bcgame/internal/gamecatalog"
	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

func tableGameTestDatabaseURL(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("TEST_DATABASE_URL is required; use the isolated bcgame_test_perf database")
	}
	return dsn
}

type tableFixture struct {
	store      *Store
	pool       *pgxpool.Pool
	ledgerPool *pgxpool.Pool
	lg         *ledger.Store
	catalog    *gamecatalog.Store
}

func setupTableGame(t *testing.T) tableFixture {
	t.Helper()
	return setupTableGameWithMaxConns(t, 0)
}

func setupTableGameWithMaxConns(t *testing.T, maxConns int32) tableFixture {
	t.Helper()
	ctx := context.Background()
	suffix := fmt.Sprintf("%d_%d", os.Getpid(), time.Now().UnixNano())
	gameSchema := "tablegame_test_" + suffix
	ledgerSchema := "tablegame_ledger_test_" + suffix
	gp := openTestPool(t, tableGameTestDatabaseURL(t), gameSchema, maxConns)
	lp := openTestPool(t, tableGameTestDatabaseURL(t), ledgerSchema, 0)
	t.Cleanup(func() {
		_, _ = lp.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+ledgerSchema+" CASCADE")
		_, _ = gp.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+gameSchema+" CASCADE")
		lp.Close()
		gp.Close()
	})

	if _, err := gp.Exec(ctx, "DROP SCHEMA IF EXISTS "+gameSchema+" CASCADE; CREATE SCHEMA "+gameSchema+";"); err != nil {
		t.Fatalf("reset tablegame schema: %v", err)
	}
	for _, migration := range []string{
		"001_init.sql", "002_settlements.sql", "003_tables.sql",
		"004_active_round_unique.sql", "005_table_names.sql", "006_recon_indexes.sql", "007_game_catalog.sql", "008_table_rounds.sql",
		"010_draws.sql", "011_tablegame_recovery.sql",
	} {
		applyTableMigration(t, gp, "../../db/game/migrations/"+migration)
	}
	if _, err := lp.Exec(ctx, "DROP SCHEMA IF EXISTS "+ledgerSchema+" CASCADE; CREATE SCHEMA "+ledgerSchema+";"); err != nil {
		t.Fatalf("reset ledger schema: %v", err)
	}
	applyTableMigration(t, lp, "../../db/ledger/migrations/001_init.sql")
	if _, err := lp.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1','tablegame','CNY')`); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	catalog, err := gamecatalog.NewStore(gp, gamecatalog.Config{Schema: gameSchema})
	if err != nil {
		t.Fatalf("new game catalog: %v", err)
	}
	return tableFixture{store: NewStore(gp, WithGameCatalog(catalog)), pool: gp, ledgerPool: lp, lg: ledger.NewStore(lp), catalog: catalog}
}

func openTestPool(t *testing.T, dsn, schema string, maxConns int32) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse postgres config: %v", err)
	}
	if maxConns > 0 {
		cfg.MaxConns = maxConns
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("postgres pool: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("postgres unreachable: %v", err)
	}
	return pool
}

func applyTableMigration(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration %s: %v", path, err)
	}
	if _, err := pool.Exec(context.Background(), string(raw)); err != nil {
		t.Fatalf("apply migration %s: %v", path, err)
	}
}

func (f tableFixture) seedTable(t *testing.T, tableID, gameID string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `
		INSERT INTO game_catalog (tenant_id, game_id, name, category, rule_version, asset_key, sort_order)
		VALUES ('t1', $1, $1, 'table', '1.0.0', $1, 1)
		ON CONFLICT (tenant_id, game_id) DO NOTHING`, gameID); err != nil {
		t.Fatalf("seed catalog: %v", err)
	}
	_, err := f.pool.Exec(context.Background(), `
		INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor, status, odds_config)
		VALUES ($1, 't1', $2, 'CNY', 100, 1000000, 1, '{}'::jsonb)`, tableID, gameID)
	if err != nil {
		t.Fatalf("seed table: %v", err)
	}
}

func (f tableFixture) createOpenRound(t *testing.T, id, tableID, gameID string) Round {
	t.Helper()
	f.seedTable(t, tableID, gameID)
	now := time.Now().UTC()
	round, err := f.store.CreateRound(context.Background(), RoundSpec{
		ID: id, TenantID: "t1", TableID: tableID, GameID: gameID,
		RoundNo: time.Now().UnixNano(), OpenedAt: now, LockAt: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("create round: %v", err)
	}
	round, err = f.store.OpenRound(context.Background(), "t1", id)
	if err != nil {
		t.Fatalf("open round: %v", err)
	}
	if _, err := f.pool.Exec(context.Background(), `
		INSERT INTO draws
			(id, tenant_id, game_id, table_id, period_no, round_no, status, commitment,
			 betting_opens_at, betting_closes_at, draw_at)
		VALUES ($1,'t1',$2,$3,$4,$4,'betting_open',repeat('a',64),$5,$6,$6)`,
		id, gameID, tableID, round.RoundNo, round.OpenedAt, round.LockAt); err != nil {
		t.Fatalf("seed betting draw: %v", err)
	}
	return round
}

func (f tableFixture) wallet(t *testing.T, userID string, available int64) int64 {
	t.Helper()
	ctx := context.Background()
	walletID, err := f.lg.CreateAccount(ctx, "t1", userID, "CNY")
	if err != nil {
		t.Fatalf("create wallet: %v", err)
	}
	if available > 0 {
		transit, err := f.lg.EnsurePlatformAccount(ctx, "t1", "CHANNEL_IN_TRANSIT", "CNY")
		if err != nil {
			t.Fatalf("transit account: %v", err)
		}
		_, err = f.lg.Post(ctx, ledger.PostParams{
			TenantID: "t1", JournalNo: "seed:" + userID, BizType: "adjust", BizRef: userID, Currency: "CNY",
			OperatorType: 1, OperatorID: "test",
			Entries: []ledger.Entry{
				{AccountID: transit, Bucket: 1, Direction: "D", Amount: available},
				{AccountID: walletID, Bucket: 1, Direction: "C", Amount: available},
			},
		})
		if err != nil {
			t.Fatalf("seed wallet: %v", err)
		}
	}
	return walletID
}

func (f tableFixture) bet(t *testing.T, roundID, userID, selection, key string, stake int64) string {
	t.Helper()
	id, err := f.store.PlaceBet(context.Background(), f.lg, "t1", roundID, BetRequest{
		UserID: userID, Selection: selection, StakeMinor: stake, IdempotencyKey: key,
	})
	if err != nil {
		t.Fatalf("place bet: %v", err)
	}
	return id
}

func (f tableFixture) balance(t *testing.T, walletID, available, frozen int64) {
	t.Helper()
	av, fr, _, _, err := f.lg.GetBalance(context.Background(), walletID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if av != available || fr != frozen {
		t.Fatalf("balance = %d/%d, want %d/%d", av, fr, available, frozen)
	}
}

func TestPlaceBetIdempotencyConflictWrapsSentinel(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "bet-conflict", "table-bet-conflict", "speed-baccarat")
	walletID := f.wallet(t, "u1", 10000)
	request := BetRequest{UserID: "u1", Selection: "player", StakeMinor: 1000, IdempotencyKey: "bet-conflict-key"}
	betID, err := f.store.PlaceBet(ctx, f.lg, "t1", "bet-conflict", request)
	if err != nil {
		t.Fatalf("place original bet: %v", err)
	}
	request.StakeMinor = 500
	_, err = f.store.PlaceBet(ctx, f.lg, "t1", "bet-conflict", request)
	if !errors.Is(err, ErrBetIdempotencyConflict) {
		t.Fatalf("conflicting retry error = %v, want ErrBetIdempotencyConflict", err)
	}
	if err.Error() != "tablegame: idempotency key reused with a different bet request" {
		t.Fatalf("conflicting retry error = %q, want tablegame: idempotency key reused with a different bet request", err)
	}
	var bets int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM bets WHERE id = $1`, betID).Scan(&bets); err != nil {
		t.Fatal(err)
	}
	if bets != 1 {
		t.Fatalf("bets = %d, want 1", bets)
	}
	f.balance(t, walletID, 9000, 1000)
}

func TestTableRoundFreezesBettingAndSealsServerDraw(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "baccarat-1", "table-baccarat", "speed-baccarat")
	walletID := f.wallet(t, "u1", 10000)
	betID := f.bet(t, "baccarat-1", "u1", "player", "bet-1", 1000)
	f.balance(t, walletID, 9000, 1000)
	if again := f.bet(t, "baccarat-1", "u1", "player", "bet-1", 1000); again != betID {
		t.Fatalf("idempotent bet = %q, want %q", again, betID)
	}
	f.balance(t, walletID, 9000, 1000)

	if _, err := f.store.LockRound(ctx, "t1", "baccarat-1"); err != nil {
		t.Fatalf("lock: %v", err)
	}
	if _, err := f.store.PlaceBet(ctx, f.lg, "t1", "baccarat-1", BetRequest{
		UserID: "u1", Selection: "player", StakeMinor: 1000, IdempotencyKey: "late-bet",
	}); !errors.Is(err, ErrBetClosed) {
		t.Fatalf("late bet error = %v, want ErrBetClosed", err)
	}

	round, err := f.store.DrawRound(ctx, "t1", "baccarat-1")
	if err != nil {
		t.Fatalf("draw: %v", err)
	}
	if round.Status != StatusDrawing || round.Result == nil || len(round.Result.Draw.Cards) < 4 {
		t.Fatalf("drawn round = %+v", round)
	}
	if round.Result.Hash == "" || round.Result.SealedAt.IsZero() {
		t.Fatalf("sealed result metadata = %+v", round.Result)
	}
	if _, err := f.store.DrawRound(ctx, "t1", "baccarat-1"); !errors.Is(err, ErrResultImmutable) {
		t.Fatalf("second draw error = %v, want ErrResultImmutable", err)
	}
}

func TestPlaceBetRequiresBettingOpenDraw(t *testing.T) {
	for _, drawStatus := range []string{"", "upcoming", "betting_closed"} {
		name := drawStatus
		if name == "" {
			name = "missing"
		}
		t.Run(name, func(t *testing.T) {
			f := setupTableGame(t)
			ctx := context.Background()
			f.createOpenRound(t, "draw-gate-"+name, "table-draw-gate-"+name, "speed-baccarat")
			if drawStatus == "" {
				if _, err := f.pool.Exec(ctx, `DELETE FROM draws WHERE id = $1`, "draw-gate-"+name); err != nil {
					t.Fatalf("remove draw: %v", err)
				}
			} else if _, err := f.pool.Exec(ctx, `UPDATE draws SET status = $2 WHERE id = $1`, "draw-gate-"+name, drawStatus); err != nil {
				t.Fatalf("set draw status: %v", err)
			}
			walletID := f.wallet(t, "u1", 10000)
			if _, err := f.store.PlaceBet(ctx, f.lg, "t1", "draw-gate-"+name, BetRequest{
				UserID: "u1", Selection: "player", StakeMinor: 1000, IdempotencyKey: "draw-gate-bet-" + name,
			}); !errors.Is(err, ErrBetClosed) {
				t.Fatalf("bet with draw status %q error = %v, want ErrBetClosed", drawStatus, err)
			}
			f.balance(t, walletID, 10000, 0)
			var bets int
			if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM bets WHERE round_id = $1`, "draw-gate-"+name).Scan(&bets); err != nil {
				t.Fatal(err)
			}
			if bets != 0 {
				t.Fatalf("bets with draw status %q = %d, want 0", drawStatus, bets)
			}
		})
	}
}

func TestPlaceBetRejectsDrawForDifferentTable(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "draw-mismatch", "table-draw-mismatch", "speed-baccarat")
	if _, err := f.pool.Exec(ctx, `UPDATE draws SET table_id = 'other-table' WHERE id = 'draw-mismatch'`); err == nil {
		t.Fatal("draw identity mutation must be rejected")
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM draws WHERE id = 'draw-mismatch'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO draws
			(id, tenant_id, game_id, table_id, period_no, round_no, status, commitment,
			 betting_opens_at, betting_closes_at, draw_at)
		SELECT id, tenant_id, game_id, 'other-table', round_no, round_no, 'betting_open', repeat('a',64),
		       opened_at, lock_at, lock_at
		FROM table_rounds WHERE id = 'draw-mismatch'`); err != nil {
		t.Fatalf("seed mismatched draw: %v", err)
	}
	walletID := f.wallet(t, "u1", 10000)
	if _, err := f.store.PlaceBet(ctx, f.lg, "t1", "draw-mismatch", BetRequest{
		UserID: "u1", Selection: "player", StakeMinor: 1000, IdempotencyKey: "draw-mismatch-bet",
	}); !errors.Is(err, ErrBetClosed) {
		t.Fatalf("bet with mismatched draw error = %v, want ErrBetClosed", err)
	}
	f.balance(t, walletID, 10000, 0)
}

func TestCreateRoundAcceptsSicBoAliases(t *testing.T) {
	f := setupTableGame(t)
	f.seedTable(t, "table-sicbo-alias", "dice.sicbo")
	now := time.Now().UTC()
	if _, err := f.store.CreateRound(context.Background(), RoundSpec{
		ID: "sicbo-alias-round", TenantID: "t1", TableID: "table-sicbo-alias", GameID: "sicbo",
		RoundNo: 1, OpenedAt: now, LockAt: now.Add(time.Minute),
	}); err != nil {
		t.Fatalf("create round through Sic Bo alias: %v", err)
	}
}

func TestSealedResultCannotBeChangedOrDeletedInPostgres(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "sicbo-1", "table-sicbo", "sicbo")
	if _, err := f.store.LockRound(ctx, "t1", "sicbo-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DrawRound(ctx, "t1", "sicbo-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE table_rounds SET result = '{"dice":[1,2,3]}'::jsonb WHERE id = 'sicbo-1'`); err == nil {
		t.Fatal("direct SQL result update must be rejected")
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM table_rounds WHERE id = 'sicbo-1'`); err == nil {
		t.Fatal("direct SQL delete of a sealed result must be rejected")
	}
}

func TestResultCannotBeInjectedBeforeDrawing(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "open-round", "table-sicbo", "sicbo")
	if _, err := f.pool.Exec(ctx, `
		UPDATE table_rounds SET result = '{"dice":[1,2,3]}'::jsonb,
			result_hash = repeat('a',64), sealed_at = now() WHERE id = 'open-round'`); err == nil {
		t.Fatal("SQL must not inject a result while the round is open")
	}
}

func TestSettlementPaysStandardOddsAndIsIdempotent(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "baccarat-settle", "table-baccarat", "classic-baccarat")
	walletID := f.wallet(t, "u1", 10000)
	f.bet(t, "baccarat-settle", "u1", "player", "player-bet", 1000)
	if _, err := f.store.LockRound(ctx, "t1", "baccarat-settle"); err != nil {
		t.Fatal(err)
	}
	draw := Draw{Cards: []Card{
		{Rank: "5", Suit: "C"}, {Rank: "9", Suit: "D"},
		{Rank: "4", Suit: "H"}, {Rank: "7", Suit: "S"},
	}}
	if _, err := f.store.sealDraw(ctx, "t1", "baccarat-settle", draw); err != nil {
		t.Fatal(err)
	}
	stats, err := f.store.SettleRound(ctx, f.lg, "t1", "baccarat-settle")
	if err != nil {
		t.Fatalf("settle: %v", err)
	}
	if stats.Scanned != 1 || stats.Settled != 1 || stats.Errors != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	f.balance(t, walletID, 11000, 0)
	stats, err = f.store.SettleRound(ctx, f.lg, "t1", "baccarat-settle")
	if err != nil || stats.Scanned != 0 || stats.Settled != 0 {
		t.Fatalf("second settle = %+v, %v", stats, err)
	}
	f.balance(t, walletID, 11000, 0)
}

func TestTiePushesNonTieBets(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "baccarat-tie", "table-baccarat", "lucky-baccarat")
	walletID := f.wallet(t, "u1", 10000)
	f.bet(t, "baccarat-tie", "u1", "banker", "banker-bet", 1000)
	if _, err := f.store.LockRound(ctx, "t1", "baccarat-tie"); err != nil {
		t.Fatal(err)
	}
	draw := Draw{Cards: []Card{
		{Rank: "5", Suit: "C"}, {Rank: "9", Suit: "D"},
		{Rank: "4", Suit: "H"}, {Rank: "K", Suit: "S"},
	}}
	if _, err := f.store.sealDraw(ctx, "t1", "baccarat-tie", draw); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SettleRound(ctx, f.lg, "t1", "baccarat-tie"); err != nil {
		t.Fatal(err)
	}
	f.balance(t, walletID, 10000, 0)
	var status int16
	if err := f.pool.QueryRow(ctx, `SELECT status FROM bet_items WHERE bet_id IN (SELECT id FROM bets WHERE round_id = 'baccarat-tie')`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != 4 {
		t.Fatalf("tie item status = %d, want 4 (push)", status)
	}
}

func TestVoidRefundsAcceptedBetsIdempotently(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "dragon-void", "table-dragon", "dragon-tiger")
	walletID := f.wallet(t, "u1", 10000)
	f.bet(t, "dragon-void", "u1", "dragon", "dragon-bet", 1000)
	stats, err := f.store.VoidRound(ctx, f.lg, "t1", "dragon-void")
	if err != nil {
		t.Fatalf("void: %v", err)
	}
	if stats.Scanned != 1 || stats.Refunded != 1 || stats.Errors != 0 {
		t.Fatalf("void stats = %+v", stats)
	}
	f.balance(t, walletID, 10000, 0)
	stats, err = f.store.VoidRound(ctx, f.lg, "t1", "dragon-void")
	if err != nil || stats.Scanned != 0 || stats.Refunded != 0 {
		t.Fatalf("second void = %+v, %v", stats, err)
	}
	f.balance(t, walletID, 10000, 0)
}

func TestBankerAndDragonTigerPayStandardOdds(t *testing.T) {
	t.Run("banker", func(t *testing.T) {
		f := setupTableGame(t)
		ctx := context.Background()
		f.createOpenRound(t, "banker-odds", "table-baccarat", "speed-baccarat")
		walletID := f.wallet(t, "u1", 10000)
		f.bet(t, "banker-odds", "u1", "banker", "banker-bet", 1000)
		if _, err := f.store.LockRound(ctx, "t1", "banker-odds"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.sealDraw(ctx, "t1", "banker-odds", Draw{Cards: []Card{
			{Rank: "5", Suit: "C"}, {Rank: "9", Suit: "D"}, {Rank: "K", Suit: "H"}, {Rank: "7", Suit: "S"},
		}}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.SettleRound(ctx, f.lg, "t1", "banker-odds"); err != nil {
			t.Fatal(err)
		}
		f.balance(t, walletID, 10950, 0)
	})
	t.Run("dragon", func(t *testing.T) {
		f := setupTableGame(t)
		ctx := context.Background()
		f.createOpenRound(t, "dragon-odds", "table-dragon", "dragon-tiger")
		walletID := f.wallet(t, "u1", 10000)
		f.bet(t, "dragon-odds", "u1", "dragon", "dragon-bet", 1000)
		if _, err := f.store.LockRound(ctx, "t1", "dragon-odds"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.sealDraw(ctx, "t1", "dragon-odds", Draw{Cards: []Card{
			{Rank: "K", Suit: "C"}, {Rank: "9", Suit: "D"},
		}}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.SettleRound(ctx, f.lg, "t1", "dragon-odds"); err != nil {
			t.Fatal(err)
		}
		f.balance(t, walletID, 10950, 0)
	})
}

func TestVoidReversesSettledPayoutIdempotently(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "settled-void", "table-baccarat", "classic-baccarat")
	walletID := f.wallet(t, "u1", 10000)
	betID := f.bet(t, "settled-void", "u1", "player", "settled-player", 1000)
	if _, err := f.store.LockRound(ctx, "t1", "settled-void"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.sealDraw(ctx, "t1", "settled-void", Draw{Cards: []Card{
		{Rank: "5", Suit: "C"}, {Rank: "9", Suit: "D"}, {Rank: "4", Suit: "H"}, {Rank: "7", Suit: "S"},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SettleRound(ctx, f.lg, "t1", "settled-void"); err != nil {
		t.Fatal(err)
	}
	f.balance(t, walletID, 11000, 0)
	stats, err := f.store.VoidRound(ctx, f.lg, "t1", "settled-void")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Scanned != 1 || stats.Reversed != 1 || stats.Errors != 0 {
		t.Fatalf("void stats = %+v", stats)
	}
	f.balance(t, walletID, 10000, 0)
	var status int16
	if err := f.pool.QueryRow(ctx, `SELECT status FROM bets WHERE id = $1`, betID).Scan(&status); err != nil || status != 6 {
		t.Fatalf("voided bet status = %d, %v", status, err)
	}
	stats, err = f.store.VoidRound(ctx, f.lg, "t1", "settled-void")
	if err != nil || stats.Scanned != 0 || stats.Reversed != 0 {
		t.Fatalf("second void = %+v, %v", stats, err)
	}
	f.balance(t, walletID, 10000, 0)
}

func TestVoidSettledRoundRetriesLedgerJournalAfterGameUpdateFailure(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "void-recovery", "table-void-recovery", "speed-baccarat")
	walletID := f.wallet(t, "u1", 10000)
	f.bet(t, "void-recovery", "u1", "player", "void-recovery-bet", 1000)
	if _, err := f.store.LockRound(ctx, "t1", "void-recovery"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.sealDraw(ctx, "t1", "void-recovery", Draw{Cards: []Card{
		{Rank: "5", Suit: "C"}, {Rank: "9", Suit: "D"},
		{Rank: "4", Suit: "H"}, {Rank: "7", Suit: "S"},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SettleRound(ctx, f.lg, "t1", "void-recovery"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `
		CREATE FUNCTION reject_table_void_update() RETURNS trigger
		LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.status = 6 THEN
				RAISE EXCEPTION 'injected void update failure';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER reject_table_void_update BEFORE UPDATE ON bets
		FOR EACH ROW EXECUTE FUNCTION reject_table_void_update();`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.VoidRound(ctx, f.lg, "t1", "void-recovery"); err == nil {
		t.Fatal("void game update must fail")
	}
	f.balance(t, walletID, 10000, 0)
	var betStatus int16
	if err := f.pool.QueryRow(ctx, `SELECT status FROM bets WHERE round_id = 'void-recovery'`).Scan(&betStatus); err != nil {
		t.Fatal(err)
	}
	if betStatus != 4 {
		t.Fatalf("bet status after rolled-back void = %d, want 4", betStatus)
	}
	if _, err := f.pool.Exec(ctx, `DROP TRIGGER reject_table_void_update ON bets; DROP FUNCTION reject_table_void_update();`); err != nil {
		t.Fatal(err)
	}
	stats, err := f.store.VoidRound(ctx, f.lg, "t1", "void-recovery")
	if err != nil || stats.Reversed != 1 {
		t.Fatalf("retry void = %+v, %v", stats, err)
	}
	f.balance(t, walletID, 10000, 0)
	var journals int
	if err := f.lgJournalCount(ctx, "tablegame:void:%", &journals); err != nil {
		t.Fatal(err)
	}
	if journals != 1 {
		t.Fatalf("void journals after retry = %d, want 1", journals)
	}
}

func TestResultAndRoadQueryDTOs(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "sicbo-result", "table-sicbo", "sicbo")
	if _, err := f.store.LockRound(ctx, "t1", "sicbo-result"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.sealDraw(ctx, "t1", "sicbo-result", Draw{Dice: [3]int{4, 3, 4}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SettleRound(ctx, f.lg, "t1", "sicbo-result"); err != nil {
		t.Fatal(err)
	}
	page, err := f.store.ListResults(ctx, "t1", "table-sicbo", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Results) != 1 || page.Results[0].Result.Outcome.Sum != 11 {
		t.Fatalf("results = %+v", page)
	}
	road, err := f.store.GetRoad(ctx, "t1", "table-sicbo", 10)
	if err != nil {
		t.Fatal(err)
	}
	if road.Game != GameSicBo || len(road.Points) != 1 || road.Points[0].Winner != "big" {
		t.Fatalf("road = %+v", road)
	}
	raw, err := json.Marshal(page)
	if err != nil || len(raw) == 0 {
		t.Fatalf("result DTO JSON = %s, %v", raw, err)
	}
}

func TestConcurrentSettlementPostsOnce(t *testing.T) {
	// Mirror CI runner pools (default MaxConns = max(4, NumCPU)): with fewer
	// free connections than settlers, any second-connection acquisition while
	// the round row lock is held deadlocks.
	f := setupTableGameWithMaxConns(t, 4)
	ctx := context.Background()
	f.createOpenRound(t, "sicbo-concurrent", "table-sicbo", "sicbo")
	walletID := f.wallet(t, "u1", 10000)
	f.bet(t, "sicbo-concurrent", "u1", "big", "big-bet", 1000)
	if _, err := f.store.LockRound(ctx, "t1", "sicbo-concurrent"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.sealDraw(ctx, "t1", "sicbo-concurrent", Draw{Dice: [3]int{4, 3, 4}}); err != nil {
		t.Fatal(err)
	}
	const workers = 4
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.store.SettleRound(ctx, f.lg, "t1", "sicbo-concurrent")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent settle: %v", err)
		}
	}
	f.balance(t, walletID, 11000, 0)
	var journals int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM bets WHERE round_id = 'sicbo-concurrent' AND status = 4`).Scan(&journals); err != nil || journals != 1 {
		t.Fatalf("settled bets = %d, %v", journals, err)
	}
}

// Regression: SettleRound called the pool-backed GetRound while holding its
// transaction and round row lock, demanding a second pool connection. With
// CI-sized pools (default MaxConns=max(4,NumCPU)) concurrent settlers
// self-deadlocked; settle must run on the transaction connection alone.
func TestSettleRoundNeedsNoSecondPoolConnection(t *testing.T) {
	f := setupTableGameWithMaxConns(t, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f.createOpenRound(t, "sicbo-one-conn", "table-sicbo", "sicbo")
	f.wallet(t, "u1", 10000)
	f.bet(t, "sicbo-one-conn", "u1", "big", "big-bet", 1000)
	if _, err := f.store.LockRound(ctx, "t1", "sicbo-one-conn"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.sealDraw(ctx, "t1", "sicbo-one-conn", Draw{Dice: [3]int{4, 3, 4}}); err != nil {
		t.Fatal(err)
	}
	held, err := f.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	if _, err := f.store.SettleRound(ctx, f.lg, "t1", "sicbo-one-conn"); err != nil {
		t.Fatalf("settle with one free connection: %v", err)
	}
}

// Regression: sealDrawTx read the round through the pool while the caller's
// transaction already held a connection; seal must also stay on the tx.
func TestSealDrawNeedsNoSecondPoolConnection(t *testing.T) {
	f := setupTableGameWithMaxConns(t, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f.createOpenRound(t, "sicbo-seal-one-conn", "table-sicbo", "sicbo")
	if _, err := f.store.LockRound(ctx, "t1", "sicbo-seal-one-conn"); err != nil {
		t.Fatal(err)
	}
	held, err := f.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	if _, err := f.store.sealDraw(ctx, "t1", "sicbo-seal-one-conn", Draw{Dice: [3]int{4, 3, 4}}); err != nil {
		t.Fatalf("seal with one free connection: %v", err)
	}
}

func TestSealPreparedRoundUsesRevealedResultAndReplaysIdempotently(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "prepared-sicbo", "table-prepared", "sicbo")
	if _, err := f.store.LockRound(ctx, "t1", "prepared-sicbo"); err != nil {
		t.Fatal(err)
	}
	prepared, ok := any(f.store).(interface {
		SealPreparedRound(context.Context, string, string, string) (Round, error)
	})
	if !ok {
		t.Fatal("Store must expose SealPreparedRound to persist the W43 committed reveal")
	}
	round, err := prepared.SealPreparedRound(ctx, "t1", "prepared-sicbo", `{"dice":[4,3,4]}`)
	if err != nil {
		t.Fatalf("seal prepared result: %v", err)
	}
	if round.Status != StatusDrawing || round.Result == nil || round.Result.Draw.Dice != [3]int{4, 3, 4} {
		t.Fatalf("prepared round = %+v", round)
	}
	again, err := prepared.SealPreparedRound(ctx, "t1", "prepared-sicbo", `{ "dice": [4, 3, 4] }`)
	if err != nil || again.Result.Hash != round.Result.Hash {
		t.Fatalf("prepared replay = %+v, %v; want identical sealed hash", again, err)
	}
	if _, err := prepared.SealPreparedRound(ctx, "t1", "prepared-sicbo", `{"dice":[1,1,1]}`); !errors.Is(err, ErrResultImmutable) {
		t.Fatalf("different prepared result error = %v, want ErrResultImmutable", err)
	}
	if _, err := f.store.SettleRound(ctx, f.lg, "t1", "prepared-sicbo"); err != nil {
		t.Fatalf("settle prepared result: %v", err)
	}
}

func TestResultHashMatchesSealedPayload(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "hash-round", "table-dragon", "dragon-tiger")
	if _, err := f.store.LockRound(ctx, "t1", "hash-round"); err != nil {
		t.Fatal(err)
	}
	draw := Draw{Cards: []Card{{Rank: "K", Suit: "C"}, {Rank: "9", Suit: "D"}}}
	round, err := f.store.sealDraw(ctx, "t1", "hash-round", draw)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(draw)
	sum := sha256.Sum256(payload)
	if round.Result.Hash != hex.EncodeToString(sum[:]) {
		t.Fatalf("hash = %q, want %q", round.Result.Hash, hex.EncodeToString(sum[:]))
	}
}

func TestCurrentRoundReturnsNewestTableRound(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	first := f.createOpenRound(t, "current-1", "table-current", "speed-baccarat")
	if _, err := f.store.VoidRound(ctx, f.lg, "t1", "current-1"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := f.store.CreateRound(ctx, RoundSpec{
		ID: "current-2", TenantID: "t1", TableID: "table-current", GameID: "speed-baccarat",
		RoundNo: first.RoundNo + 1, OpenedAt: now, LockAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	round, err := f.store.CurrentRound(ctx, "t1", "table-current")
	if err != nil {
		t.Fatalf("CurrentRound: %v", err)
	}
	if round.ID != "current-2" || round.Status != StatusScheduled {
		t.Fatalf("current round = %+v, want current-2 scheduled", round)
	}
}

func TestSealPreparedRoundStoresCommittedDrawOnce(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "prepared-seal", "table-prepared", "dragon-tiger")
	if _, err := f.store.SealPreparedDraw(ctx, "t1", "prepared-seal", Draw{Cards: []Card{
		{Rank: "K", Suit: "C"}, {Rank: "9", Suit: "D"},
	}}); !errors.Is(err, ErrInvalidRoundState) {
		t.Fatalf("seal open round error = %v, want ErrInvalidRoundState", err)
	}
	if _, err := f.store.LockRound(ctx, "t1", "prepared-seal"); err != nil {
		t.Fatal(err)
	}
	draw := Draw{Cards: []Card{{Rank: "K", Suit: "C"}, {Rank: "9", Suit: "D"}}}
	round, err := f.store.SealPreparedDraw(ctx, "t1", "prepared-seal", draw)
	if err != nil {
		t.Fatalf("SealPreparedRound: %v", err)
	}
	if round.Status != StatusDrawing || round.Result == nil || round.Result.Outcome.Winner != "dragon" {
		t.Fatalf("sealed round = %+v", round)
	}
	if _, err := f.store.SealPreparedDraw(ctx, "t1", "prepared-seal", Draw{Cards: []Card{
		{Rank: "A", Suit: "C"}, {Rank: "2", Suit: "D"},
	}}); !errors.Is(err, ErrResultImmutable) {
		t.Fatalf("second seal error = %v, want ErrResultImmutable", err)
	}
}

func TestRoundNotFoundSentinel(t *testing.T) {
	f := setupTableGame(t)
	_, err := f.store.GetRound(context.Background(), "t1", "missing")
	if !errors.Is(err, ErrRoundNotFound) {
		t.Fatalf("GetRound missing = %v", err)
	}
}

func TestPlaceBetRefundsOrphanFreezeAfterInsertFailure(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "orphan-freeze", "table-orphan", "speed-baccarat")
	walletID := f.wallet(t, "u1", 10000)
	if _, err := f.pool.Exec(ctx, `
		CREATE FUNCTION reject_table_bet_insert() RETURNS trigger
		LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'injected bet insert failure';
		END;
		$$;
		CREATE TRIGGER reject_table_bet_insert BEFORE INSERT ON bets
		FOR EACH ROW EXECUTE FUNCTION reject_table_bet_insert();`); err != nil {
		t.Fatalf("install failing trigger: %v", err)
	}

	request := BetRequest{UserID: "u1", Selection: "player", StakeMinor: 1000, IdempotencyKey: "orphan-key"}
	if _, err := f.store.PlaceBet(ctx, f.lg, "t1", "orphan-freeze", request); err == nil {
		t.Fatal("bet insert must fail")
	}
	f.balance(t, walletID, 10000, 0)
	var claimStatus string
	if err := f.pool.QueryRow(ctx, `
		SELECT status FROM bet_idempotency WHERE tenant_id = 't1' AND idempotency_key = 'orphan-key'`).Scan(&claimStatus); err != nil {
		t.Fatalf("load claim: %v", err)
	}
	if claimStatus != "refunded" {
		t.Fatalf("claim status = %q, want refunded", claimStatus)
	}

	if _, err := f.pool.Exec(ctx, `DROP TRIGGER reject_table_bet_insert ON bets; DROP FUNCTION reject_table_bet_insert();`); err != nil {
		t.Fatalf("remove failing trigger: %v", err)
	}
	if _, err := f.store.PlaceBet(ctx, f.lg, "t1", "orphan-freeze", request); !errors.Is(err, ErrBetRefunded) {
		t.Fatalf("retry of a refunded claim = %v, want ErrBetRefunded", err)
	}
	var bets int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM bets WHERE round_id = 'orphan-freeze'`).Scan(&bets); err != nil {
		t.Fatal(err)
	}
	if bets != 0 {
		t.Fatalf("refunded retry created %d bets, want 0", bets)
	}
	f.balance(t, walletID, 10000, 0)
}

func TestPlaceBetRefundsOrphanFreezeAfterCommitFailure(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "orphan-commit", "table-orphan-commit", "speed-baccarat")
	walletID := f.wallet(t, "u1", 10000)
	if _, err := f.pool.Exec(ctx, `
		CREATE FUNCTION reject_table_bet_commit() RETURNS trigger
		LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'injected bet commit failure';
		END;
		$$;
		CREATE CONSTRAINT TRIGGER reject_table_bet_commit AFTER INSERT ON bets
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_table_bet_commit();`); err != nil {
		t.Fatalf("install failing commit trigger: %v", err)
	}

	request := BetRequest{UserID: "u1", Selection: "player", StakeMinor: 1000, IdempotencyKey: "orphan-commit-key"}
	if _, err := f.store.PlaceBet(ctx, f.lg, "t1", "orphan-commit", request); err == nil {
		t.Fatal("bet commit must fail")
	}
	f.balance(t, walletID, 10000, 0)
	var bets int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM bets WHERE round_id = 'orphan-commit'`).Scan(&bets); err != nil {
		t.Fatal(err)
	}
	if bets != 0 {
		t.Fatalf("failed commit left %d bets, want 0", bets)
	}
	var claimStatus string
	if err := f.pool.QueryRow(ctx, `
		SELECT status FROM bet_idempotency WHERE tenant_id = 't1' AND idempotency_key = 'orphan-commit-key'`).Scan(&claimStatus); err != nil {
		t.Fatal(err)
	}
	if claimStatus != "refunded" {
		t.Fatalf("claim status = %q, want refunded", claimStatus)
	}

	if _, err := f.pool.Exec(ctx, `DROP TRIGGER reject_table_bet_commit ON bets; DROP FUNCTION reject_table_bet_commit();`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.PlaceBet(ctx, f.lg, "t1", "orphan-commit", request); !errors.Is(err, ErrBetRefunded) {
		t.Fatalf("retry after refunded commit failure = %v, want ErrBetRefunded", err)
	}
	f.balance(t, walletID, 10000, 0)
}

func seedRecoveryClaim(t *testing.T, f tableFixture, key, betID, status string, request tableBetRequest) {
	t.Helper()
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if _, err := f.pool.Exec(context.Background(), `
		INSERT INTO bet_idempotency (tenant_id, idempotency_key, bet_id, request_json, request_hash, status)
		VALUES ('t1',$1,$2,$3::jsonb,$4,$5)`, key, betID, string(raw), hex.EncodeToString(sum[:]), status); err != nil {
		t.Fatalf("seed recovery claim: %v", err)
	}
}

func freezeRecoveryStake(t *testing.T, f tableFixture, walletID int64, userID, betID string, stake int64) {
	t.Helper()
	if _, err := f.lg.Post(context.Background(), ledger.PostParams{
		TenantID: "t1", JournalNo: "tablegame:bet:" + betID, BizType: "bet", BizRef: betID, Currency: "CNY",
		OperatorType: 2, OperatorID: userID,
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 1, Direction: "D", Amount: stake},
			{AccountID: walletID, Bucket: 2, Direction: "C", Amount: stake},
		},
	}); err != nil {
		t.Fatalf("seed recovery freeze: %v", err)
	}
}

func TestRecoverOrphanedBetsScansIndexedClaimsWithLimit(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "batch-recover", "table-batch-recover", "speed-baccarat")
	placedWallet := f.wallet(t, "placed-player", 10000)
	refundWallet := f.wallet(t, "refund-player", 10000)

	seedRecoveryClaim(t, f, "batch-empty", "batch-empty-bet", "pending", tableBetRequest{})
	placedID := f.bet(t, "batch-recover", "placed-player", "player", "batch-placed", 1000)
	if _, err := f.pool.Exec(ctx, `UPDATE bet_idempotency SET status='pending' WHERE tenant_id='t1' AND idempotency_key='batch-placed'`); err != nil {
		t.Fatal(err)
	}
	seedRecoveryClaim(t, f, "batch-refunding", "batch-refunding-bet", "refunding", tableBetRequest{
		RoundID: "batch-recover", UserID: "refund-player", Selection: "player", Stake: 2000, Currency: "CNY",
	})
	freezeRecoveryStake(t, f, refundWallet, "refund-player", "batch-refunding-bet", 2000)

	stats, err := f.store.RecoverOrphanedBets(ctx, f.lg, 1)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Scanned != 1 || stats.Recovered != 1 || stats.Errors != 0 {
		t.Fatalf("limited batch = %+v, want scanned/recovered/errors 1/1/0", stats)
	}
	stats, err = f.store.RecoverOrphanedBets(ctx, f.lg, 10)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Scanned != 2 || stats.Recovered != 2 || stats.Errors != 0 {
		t.Fatalf("remaining batch = %+v, want scanned/recovered/errors 2/2/0", stats)
	}
	stats, err = f.store.RecoverOrphanedBets(ctx, f.lg, 10)
	if err != nil || stats.Scanned != 0 || stats.Recovered != 0 || stats.Errors != 0 {
		t.Fatalf("converged batch = %+v, %v", stats, err)
	}

	f.balance(t, placedWallet, 9000, 1000)
	f.balance(t, refundWallet, 10000, 0)
	var status string
	if err := f.pool.QueryRow(ctx, `SELECT status FROM bet_idempotency WHERE tenant_id='t1' AND idempotency_key='batch-placed'`).Scan(&status); err != nil || status != "placed" {
		t.Fatalf("committed claim status = %q, %v", status, err)
	}
	var bets int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM bets WHERE id=$1`, placedID).Scan(&bets); err != nil || bets != 1 {
		t.Fatalf("committed bet count = %d, %v", bets, err)
	}
	var refunds, payouts int
	if err := f.ledgerPool.QueryRow(ctx, `SELECT count(*) FROM ledger_idempotency WHERE journal_no='tablegame:refund:batch-refunding-bet'`).Scan(&refunds); err != nil {
		t.Fatal(err)
	}
	if err := f.ledgerPool.QueryRow(ctx, `SELECT count(*) FROM ledger_idempotency WHERE journal_no LIKE 'tablegame:settle:%'`).Scan(&payouts); err != nil {
		t.Fatal(err)
	}
	if refunds != 1 || payouts != 0 {
		t.Fatalf("refund/payout journals = %d/%d, want 1/0", refunds, payouts)
	}
}

func TestRecoverOrphanedBetsContinuesAfterClaimError(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	walletID := f.wallet(t, "bad-refund-player", 10000)
	seedRecoveryClaim(t, f, "batch-bad", "batch-bad-bet", "refunding", tableBetRequest{
		RoundID: "deleted-round", UserID: "bad-refund-player", Selection: "player", Stake: 1000,
	})
	freezeRecoveryStake(t, f, walletID, "bad-refund-player", "batch-bad-bet", 1000)
	seedRecoveryClaim(t, f, "batch-good", "batch-good-bet", "pending", tableBetRequest{})

	stats, err := f.store.RecoverOrphanedBets(ctx, f.lg, 10)
	if err == nil {
		t.Fatal("expected malformed claim error")
	}
	if stats.Scanned != 2 || stats.Recovered != 1 || stats.Errors != 1 {
		t.Fatalf("partial batch = %+v, want scanned/recovered/errors 2/1/1", stats)
	}
	var status string
	if err := f.pool.QueryRow(ctx, `SELECT status FROM bet_idempotency WHERE tenant_id='t1' AND idempotency_key='batch-good'`).Scan(&status); err != nil || status != "refunded" {
		t.Fatalf("valid claim after error = %q, %v", status, err)
	}
	f.balance(t, walletID, 9000, 1000)
}

func TestRecoverOrphanedBetReplaysRefundAfterClaimCommitFailure(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	walletID := f.wallet(t, "crash-refund-player", 10000)
	seedRecoveryClaim(t, f, "crash-refund", "crash-refund-bet", "pending", tableBetRequest{
		RoundID: "deleted-round", UserID: "crash-refund-player", Selection: "player", Stake: 1000, Currency: "CNY",
	})
	freezeRecoveryStake(t, f, walletID, "crash-refund-player", "crash-refund-bet", 1000)
	if _, err := f.pool.Exec(ctx, `
		CREATE FUNCTION reject_refund_tombstone() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected tombstone commit failure'; END; $$;
		CREATE TRIGGER reject_refund_tombstone BEFORE UPDATE OF status ON bet_idempotency
		FOR EACH ROW WHEN (NEW.status = 'refunded') EXECUTE FUNCTION reject_refund_tombstone();`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.RecoverOrphanedBet(ctx, f.lg, "t1", "crash-refund"); err == nil {
		t.Fatal("expected injected claim commit failure")
	}
	f.balance(t, walletID, 10000, 0)
	var status string
	if err := f.pool.QueryRow(ctx, `SELECT status FROM bet_idempotency WHERE tenant_id='t1' AND idempotency_key='crash-refund'`).Scan(&status); err != nil || (status != "pending" && status != "refunding") {
		t.Fatalf("claim after rollback = %q, %v", status, err)
	}
	if _, err := f.pool.Exec(ctx, `DROP TRIGGER reject_refund_tombstone ON bet_idempotency; DROP FUNCTION reject_refund_tombstone();`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.RecoverOrphanedBet(ctx, f.lg, "t1", "crash-refund"); err != nil {
		t.Fatal(err)
	}
	f.balance(t, walletID, 10000, 0)
	var refunds int
	if err := f.ledgerPool.QueryRow(ctx, `SELECT count(*) FROM ledger_idempotency WHERE journal_no='tablegame:refund:crash-refund-bet'`).Scan(&refunds); err != nil || refunds != 1 {
		t.Fatalf("refund journals after replay = %d, %v", refunds, err)
	}
}

func TestConcurrentRecoveryAndClientRetryRefundOnce(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "concurrent-recover", "table-concurrent-recover", "speed-baccarat")
	walletID := f.wallet(t, "concurrent-player", 10000)
	request := BetRequest{UserID: "concurrent-player", Selection: "player", StakeMinor: 1000, IdempotencyKey: "concurrent-recover-key"}
	seedRecoveryClaim(t, f, request.IdempotencyKey, "concurrent-recover-bet", "pending", tableBetRequest{
		RoundID: "concurrent-recover", UserID: request.UserID, Selection: request.Selection, Stake: request.StakeMinor, Currency: "CNY",
	})
	freezeRecoveryStake(t, f, walletID, request.UserID, "concurrent-recover-bet", request.StakeMinor)

	stores := []*Store{f.store, NewStore(f.pool, WithGameCatalog(f.catalog)), NewStore(f.pool, WithGameCatalog(f.catalog))}
	start := make(chan struct{})
	errs := make(chan error, len(stores))
	for i, store := range stores {
		go func() {
			<-start
			if i == 0 {
				_, err := store.RecoverOrphanedBets(ctx, f.lg, 10)
				errs <- err
				return
			}
			_, err := store.PlaceBet(ctx, f.lg, "t1", "concurrent-recover", request)
			errs <- err
		}()
	}
	close(start)
	for range stores {
		if err := <-errs; err != nil && !errors.Is(err, ErrBetRefunded) {
			t.Fatalf("concurrent recovery/retry: %v", err)
		}
	}
	var bets, refunds int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM bets WHERE id='concurrent-recover-bet'`).Scan(&bets); err != nil {
		t.Fatal(err)
	}
	if err := f.ledgerPool.QueryRow(ctx, `SELECT count(*) FROM ledger_idempotency WHERE journal_no='tablegame:refund:concurrent-recover-bet'`).Scan(&refunds); err != nil {
		t.Fatal(err)
	}
	available, frozen, _, _, err := f.lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatal(err)
	}
	if bets == 1 && refunds == 0 && available == 9000 && frozen == 1000 {
		// The retry won the claim lock and committed a valid bet before recovery.
	} else if bets == 0 && refunds == 1 && available == 10000 && frozen == 0 {
		// Recovery won the claim lock and permanently refunded the retry.
	} else {
		t.Fatalf("concurrent bets/refunds/balance = %d/%d/%d/%d, want exactly one safe resolution", bets, refunds, available, frozen)
	}
	var claimStatus string
	if err := f.pool.QueryRow(ctx, `SELECT status FROM bet_idempotency WHERE tenant_id='t1' AND idempotency_key=$1`, request.IdempotencyKey).Scan(&claimStatus); err != nil {
		t.Fatal(err)
	}
	if (bets == 1 && claimStatus != "placed") || (bets == 0 && claimStatus != "refunded") {
		t.Fatalf("claim status = %q for bets/refunds %d/%d", claimStatus, bets, refunds)
	}
}

func TestRecoverOrphanedBetsRejectsInvalidInput(t *testing.T) {
	f := setupTableGame(t)
	if _, err := f.store.RecoverOrphanedBets(context.Background(), f.lg, 0); err == nil {
		t.Fatal("zero limit must fail")
	}
	if _, err := f.store.RecoverOrphanedBets(context.Background(), nil, 10); err == nil {
		t.Fatal("nil ledger must fail")
	}
	if _, err := f.store.RecoverOrphanedBets(context.Background(), f.lg, -1); err == nil {
		t.Fatal("negative limit must fail")
	}
}

func TestRecoverOrphanedBetFreezeUsesIdempotencyClaim(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "recover-freeze", "table-recover", "speed-baccarat")
	walletID := f.wallet(t, "u1", 10000)
	request := BetRequest{UserID: "u1", Selection: "player", StakeMinor: 1000, IdempotencyKey: "recover-key"}
	raw, err := json.Marshal(map[string]any{
		"round_id": "recover-freeze", "user_id": request.UserID, "selection": request.Selection,
		"stake_minor": request.StakeMinor, "currency": "CNY",
	})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO bet_idempotency (tenant_id, idempotency_key, bet_id, request_json, request_hash, status)
		VALUES ('t1','recover-key','orphan-bet',$1::jsonb,$2,'pending')`, string(raw), hex.EncodeToString(sum[:])); err != nil {
		t.Fatalf("seed orphan claim: %v", err)
	}
	if _, err := f.lg.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: "tablegame:bet:orphan-bet", BizType: "bet", BizRef: "orphan-bet", Currency: "CNY",
		OperatorType: 2, OperatorID: "u1",
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 1, Direction: "D", Amount: 1000},
			{AccountID: walletID, Bucket: 2, Direction: "C", Amount: 1000},
		},
	}); err != nil {
		t.Fatalf("seed orphan freeze: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM table_rounds WHERE id = 'recover-freeze'`); err != nil {
		t.Fatalf("delete round before recovery: %v", err)
	}

	recoverer, ok := any(f.store).(interface {
		RecoverOrphanedBet(context.Context, *ledger.Store, string, string) (string, error)
	})
	if !ok {
		t.Fatal("Store must expose RecoverOrphanedBet for crash recovery")
	}
	betID, err := recoverer.RecoverOrphanedBet(ctx, f.lg, "t1", "recover-key")
	if err != nil || betID != "orphan-bet" {
		t.Fatalf("recover orphan = %q, %v", betID, err)
	}
	if again, err := recoverer.RecoverOrphanedBet(ctx, f.lg, "t1", "recover-key"); err != nil || again != betID {
		t.Fatalf("idempotent recover = %q, %v", again, err)
	}
	f.balance(t, walletID, 10000, 0)
	if _, err := f.store.PlaceBet(ctx, f.lg, "t1", "recover-freeze", request); err == nil {
		t.Fatal("recovered refund must remain a tombstone on retry")
	}
	f.balance(t, walletID, 10000, 0)
}

func TestPlaceBetRejectsAfterLockAtWhileRoundIsStillOpen(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "time-sealed", "table-time", "dragon-tiger")
	walletID := f.wallet(t, "u1", 10000)
	if _, err := f.pool.Exec(ctx, `
		UPDATE table_rounds SET lock_at = clock_timestamp() - interval '1 millisecond'
		WHERE id = 'time-sealed'`); err != nil {
		t.Fatal(err)
	}
	_, err := f.store.PlaceBet(ctx, f.lg, "t1", "time-sealed", BetRequest{
		UserID: "u1", Selection: "dragon", StakeMinor: 1000, IdempotencyKey: "too-late",
	})
	if !errors.Is(err, ErrBetClosed) {
		t.Fatalf("bet after lock_at = %v, want ErrBetClosed", err)
	}
	f.balance(t, walletID, 10000, 0)
}

func TestVoidSettledRoundPreflightsAllBalancesBeforeReversing(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	f.createOpenRound(t, "void-preflight", "table-void", "speed-baccarat")
	wallet1 := f.wallet(t, "u1", 10000)
	wallet2 := f.wallet(t, "u2", 10000)
	f.bet(t, "void-preflight", "u1", "player", "void-u1", 1000)
	f.bet(t, "void-preflight", "u2", "player", "void-u2", 1000)
	if _, err := f.store.LockRound(ctx, "t1", "void-preflight"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.sealDraw(ctx, "t1", "void-preflight", Draw{Cards: []Card{
		{Rank: "5", Suit: "C"}, {Rank: "9", Suit: "D"},
		{Rank: "4", Suit: "H"}, {Rank: "7", Suit: "S"},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SettleRound(ctx, f.lg, "t1", "void-preflight"); err != nil {
		t.Fatal(err)
	}
	revenueID, err := f.lg.EnsurePlatformAccount(ctx, "t1", "PLATFORM_REVENUE", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.lg.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: "test:drain-u2", BizType: "adjust", BizRef: "u2", Currency: "CNY",
		OperatorType: 1, OperatorID: "test",
		Entries: []ledger.Entry{
			{AccountID: wallet2, Bucket: 1, Direction: "D", Amount: 10500},
			{AccountID: revenueID, Bucket: 1, Direction: "C", Amount: 10500},
		},
	}); err != nil {
		t.Fatal(err)
	}

	stats, err := f.store.VoidRound(ctx, f.lg, "t1", "void-preflight")
	if !errors.Is(err, ErrVoidInsufficientBalance) {
		t.Fatalf("void error = %v, want ErrVoidInsufficientBalance", err)
	}
	if stats.Scanned != 2 || stats.Reversed != 0 || stats.Errors != 1 {
		t.Fatalf("failed void stats = %+v, want scanned 2 reversed 0 errors 1", stats)
	}
	var voidJournals int
	if err := f.lgJournalCount(ctx, "tablegame:void:%", &voidJournals); err != nil {
		t.Fatal(err)
	}
	if voidJournals != 0 {
		t.Fatalf("failed void partially posted %d journals, want 0", voidJournals)
	}
	var settledBets int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM bets WHERE round_id = 'void-preflight' AND status = 4`).Scan(&settledBets); err != nil {
		t.Fatal(err)
	}
	if settledBets != 2 {
		t.Fatalf("settled bets after failed void = %d, want 2", settledBets)
	}
	f.balance(t, wallet1, 11000, 0)
	f.balance(t, wallet2, 500, 0)

	if _, err := f.lg.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: "test:restore-u2", BizType: "adjust", BizRef: "u2", Currency: "CNY",
		OperatorType: 1, OperatorID: "test",
		Entries: []ledger.Entry{
			{AccountID: revenueID, Bucket: 1, Direction: "D", Amount: 1000},
			{AccountID: wallet2, Bucket: 1, Direction: "C", Amount: 1000},
		},
	}); err != nil {
		t.Fatal(err)
	}
	stats, err = f.store.VoidRound(ctx, f.lg, "t1", "void-preflight")
	if err != nil || stats.Reversed != 2 {
		t.Fatalf("retry void = %+v, %v", stats, err)
	}
	f.balance(t, wallet1, 10000, 0)
	f.balance(t, wallet2, 500, 0)
}

func (f tableFixture) lgJournalCount(ctx context.Context, pattern string, count *int) error {
	return f.ledgerPool.QueryRow(ctx, `SELECT count(*) FROM ledger_idempotency WHERE journal_no LIKE $1`, pattern).Scan(count)
}

func TestConcurrentDrawRoundAcrossStoresSealsAndAdvancesOnce(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	round := f.createOpenRound(t, "shoe-concurrent", "table-shoe-concurrent", "dragon-tiger")
	if _, err := f.store.LockRound(ctx, "t1", round.ID); err != nil {
		t.Fatal(err)
	}
	other := NewStore(f.pool)
	stores := []*Store{f.store, other}
	errs := make(chan error, len(stores))
	for _, store := range stores {
		go func(store *Store) {
			_, err := store.DrawRound(ctx, "t1", round.ID)
			errs <- err
		}(store)
	}
	var successes, immutable int
	for range stores {
		err := <-errs
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrResultImmutable):
			immutable++
		default:
			t.Fatalf("concurrent draw: %v", err)
		}
	}
	if successes != 1 || immutable != 1 {
		t.Fatalf("concurrent draw successes=%d immutable=%d, want 1/1", successes, immutable)
	}
	var position int
	if err := f.pool.QueryRow(ctx, `SELECT position FROM table_shoes WHERE tenant_id = 't1' AND table_id = $1`, round.TableID).Scan(&position); err != nil {
		t.Fatal(err)
	}
	if position != 2 {
		t.Fatalf("concurrent draws advanced shoe to %d, want 2", position)
	}
}

func TestDrawRoundContinuesPersistentShoeAcrossStoreInstances(t *testing.T) {
	f := setupTableGame(t)
	ctx := context.Background()
	firstRound := f.createOpenRound(t, "shoe-round-1", "table-shoe", "dragon-tiger")
	if _, err := f.store.LockRound(ctx, "t1", firstRound.ID); err != nil {
		t.Fatal(err)
	}
	first, err := f.store.DrawRound(ctx, "t1", firstRound.ID)
	if err != nil {
		t.Fatal(err)
	}
	var persistedCards []byte
	if err := f.pool.QueryRow(ctx, `SELECT cards FROM table_shoes WHERE tenant_id = 't1' AND table_id = $1`, firstRound.TableID).Scan(&persistedCards); err != nil {
		t.Fatal(err)
	}
	var cards []Card
	if err := json.Unmarshal(persistedCards, &cards); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SettleRound(ctx, f.lg, "t1", firstRound.ID); err != nil {
		t.Fatal(err)
	}

	restarted := NewStore(f.pool)
	spec := RoundSpec{
		ID: "shoe-round-2", TenantID: "t1", TableID: firstRound.TableID, GameID: firstRound.GameID,
		RoundNo: firstRound.RoundNo + 1, OpenedAt: time.Now().UTC(), LockAt: time.Now().UTC().Add(time.Hour),
	}
	if _, err := restarted.CreateRound(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.OpenRound(ctx, "t1", spec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.LockRound(ctx, "t1", spec.ID); err != nil {
		t.Fatal(err)
	}
	second, err := restarted.DrawRound(ctx, "t1", spec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.ShoeID == "" || second.ShoeID != first.ShoeID {
		t.Fatalf("shoe ids = %q then %q, want persistent id", first.ShoeID, second.ShoeID)
	}
	if second.ShoePosition != first.ShoePosition+2 {
		t.Fatalf("shoe positions = %d then %d, want continuous dealing", first.ShoePosition, second.ShoePosition)
	}
	if len(cards) < second.ShoePosition || second.Result.Draw.Cards[0] != cards[first.ShoePosition] || second.Result.Draw.Cards[1] != cards[first.ShoePosition+1] {
		t.Fatalf("second draw did not continue the persisted shoe: draw=%+v position=%d", second.Result.Draw, first.ShoePosition)
	}
}
