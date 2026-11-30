package main

import (
	"context"
	"os"
	"testing"
	"time"

	"bcgame/internal/game"
	"bcgame/internal/gamecatalog"
	"bcgame/internal/ledger"
)

func TestSchedulerExistingJobsUseConfiguredSchemas(t *testing.T) {
	const databaseURL = "postgres://postgres@127.0.0.1:54329/bcgame_test_game?sslmode=disable"
	ctx := context.Background()
	admin, err := newSchedulerPool(databaseURL, "public")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)

	schemas := Schemas{
		Deposit: "sched_deposit", Withdraw: "sched_withdraw", Game: "sched_game",
		Notify: "sched_notify", Recon: "sched_recon", Ledger: "sched_ledger", Promo: "sched_promo",
	}
	allSchemas := []string{
		schemas.Ledger, schemas.Deposit, schemas.Withdraw,
		schemas.Game, schemas.Notify, schemas.Recon, schemas.Promo,
	}
	for _, schema := range allSchemas {
		if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
			t.Fatalf("reset %s: %v", schema, err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range allSchemas {
			if _, err := admin.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
				t.Errorf("cleanup %s: %v", schema, err)
			}
		}
	})

	migrations := map[string][]string{
		schemas.Ledger:   {"001_init.sql", "002_platform_subjects.sql"},
		schemas.Deposit:  {"001_init.sql", "002_diffs.sql", "005_recon_indexes.sql"},
		schemas.Withdraw: {"001_init.sql", "002_payout.sql", "003_payee_display.sql", "006_recon_indexes.sql"},
		schemas.Game:     {"001_init.sql", "002_settlements.sql", "003_tables.sql", "004_active_round_unique.sql", "005_table_names.sql", "006_recon_indexes.sql", "007_game_catalog.sql", "008_table_rounds.sql", "009_slots.sql", "010_draws.sql", "011_tablegame_recovery.sql", "012_normalize_sicbo_game_id.sql", "013_canada28.sql", "014_aviator_racing.sql", "015_draws_table_queries.sql"},
		schemas.Notify:   {"001_init.sql", "002_dispatch_lease.sql", "003_fanout_dedupe.sql"},
		schemas.Recon:    {"001_init.sql", "002_integrity.sql"},
		schemas.Promo:    {"001_init.sql", "002_turnover_events.sql", "003_campaign_metadata.sql"},
	}
	for schema, files := range migrations {
		pool, err := newSchedulerPool(databaseURL, schema)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			sql, err := os.ReadFile("../../db/" + map[string]string{
				schemas.Ledger: "ledger", schemas.Deposit: "deposit", schemas.Withdraw: "withdraw",
				schemas.Game: "game", schemas.Notify: "notify", schemas.Recon: "recon", schemas.Promo: "promo",
			}[schema] + "/migrations/" + file)
			if err != nil {
				pool.Close()
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, string(sql)); err != nil {
				pool.Close()
				t.Fatalf("apply %s/%s: %v", schema, file, err)
			}
		}
		pool.Close()
	}

	jobs, closePools, err := newJobs(ctx, Config{
		Version: 1, DatabaseURL: databaseURL, Schemas: schemas, Tenants: []string{"t1"},
		Intervals: Intervals{
			DepositRetry: time.Minute, SettlementSweep: time.Minute,
			BetRecovery: 5 * time.Second, SlotRecovery: 45 * time.Second, RoundAdvance: 20 * time.Second,
			NotifyDispatch: time.Minute, NotifyFanout: time.Minute, Integrity: time.Hour,
		},
	}, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer closePools()

	depositPool, err := newSchedulerPool(databaseURL, schemas.Deposit)
	if err != nil {
		t.Fatal(err)
	}
	defer depositPool.Close()
	ledgerPool, err := newSchedulerPool(databaseURL, schemas.Ledger)
	if err != nil {
		t.Fatal(err)
	}
	defer ledgerPool.Close()
	gamePool, err := newSchedulerPool(databaseURL, schemas.Game)
	if err != nil {
		t.Fatal(err)
	}
	defer gamePool.Close()
	notifyPool, err := newSchedulerPool(databaseURL, schemas.Notify)
	if err != nil {
		t.Fatal(err)
	}
	defer notifyPool.Close()
	at := time.Now().UTC()
	if _, err := depositPool.Exec(ctx, `
		INSERT INTO payment_channels (id, tenant_id, code, type, currency, min_minor, max_minor)
		VALUES ('sched-channel', 't1', 'card', 'bank', 'CNY', 1, 1000000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := depositPool.Exec(ctx, `
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, currency, status,
			 idempotency_key, expires_at, credited_at, created_at)
		VALUES ('sched-deposit', 't1', 'sched-user', 'sched-channel', 123, 'CNY', 4,
			'sched-key', $1, $1, $1)`, at); err != nil {
		t.Fatal(err)
	}
	if _, err := depositPool.Exec(ctx, `
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, currency, status,
			 idempotency_key, expires_at, paid_at, created_at)
		VALUES ('sched-uncredited', 't1', 'sched-retry-user', 'sched-channel', 456, 'CNY', 3,
			'sched-retry-key', $1, $1, $1)`, at); err != nil {
		t.Fatal(err)
	}

	ledgerStore := ledger.NewStore(ledgerPool)
	if _, err := ledgerPool.Exec(ctx, `INSERT INTO tenants (id, name, base_currency) VALUES ('t1', 'scheduler-test', 'CNY') ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	walletID, err := ledgerStore.CreateAccount(ctx, "t1", "sched-player", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	transitID, err := ledgerStore.EnsurePlatformAccount(ctx, "t1", "CHANNEL_IN_TRANSIT", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledgerStore.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: "scheduler:seed:wallet", BizType: "deposit", BizRef: "scheduler-seed",
		Currency: "CNY", OperatorType: 1, OperatorID: "system",
		Entries: []ledger.Entry{
			{AccountID: transitID, Bucket: 1, Direction: "D", Amount: 10_000},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: 10_000},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := gamePool.Exec(ctx, `
		INSERT INTO game_tables (id, tenant_id, game_id, currency, min_bet_minor, max_bet_minor)
		VALUES ('sched-table', 't1', 'sched-game', 'CNY', 1, 10000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := gamePool.Exec(ctx, `
		INSERT INTO rounds (id, tenant_id, table_id, round_no, status, opened_at, lock_at)
		VALUES ('sched-round', 't1', 'sched-table', 1, 2, $1, $2)`, at, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	catalog, err := gamecatalog.NewStore(gamePool, gamecatalog.Config{Schema: schemas.Game})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gamePool.Exec(ctx, `
		INSERT INTO game_catalog (tenant_id, game_id, name, category, rule_version, asset_key, sort_order)
		VALUES ('t1', 'sched-game', 'Scheduler Game', 'test', '1.0.0', 'sched-game', 1000)`); err != nil {
		t.Fatal(err)
	}
	gameStore := game.NewStore(gamePool, catalog)
	betID, err := gameStore.PlaceBet(ctx, ledgerStore, "t1", "sched-player", "sched-round", "sched-game", "sched-table", "CNY", 100, "2.00", "main.winner", "home", "sched-bet-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gamePool.Exec(ctx, `
		INSERT INTO bet_settlements (bet_id, tenant_id, win, payout_minor)
		VALUES ($1, 't1', false, 0)`, betID); err != nil {
		t.Fatal(err)
	}

	if _, err := gamePool.Exec(ctx, `
		INSERT INTO bet_idempotency (tenant_id, idempotency_key, bet_id, request_json, request_hash, status)
		VALUES ('t1', 'sched-orphan-key', 'sched-orphan-bet',
		        '{"round_id":"sched-round","user_id":"sched-player","selection":"home","stake_minor":200,"currency":"CNY"}'::jsonb,
		        'sched-orphan-hash', 'pending')`); err != nil {
		t.Fatal(err)
	}
	if _, err := ledgerStore.Post(ctx, ledger.PostParams{
		TenantID: "t1", JournalNo: "tablegame:bet:sched-orphan-bet", BizType: "bet", BizRef: "sched-orphan-bet", Currency: "CNY",
		OperatorType: 2, OperatorID: "sched-player",
		Entries: []ledger.Entry{
			{AccountID: walletID, Bucket: 1, Direction: "D", Amount: 200},
			{AccountID: walletID, Bucket: 2, Direction: "C", Amount: 200},
		},
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := gamePool.Exec(ctx, `
		INSERT INTO table_rounds (id, tenant_id, table_id, game_id, round_no, status, opened_at, lock_at)
		VALUES ('sched-interrupted-round', 't1', 'sched-table', 'sched-game', 2, 'scheduled', $1, $2)`, at, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := gamePool.Exec(ctx, `
		INSERT INTO draws (id, tenant_id, game_id, table_id, period_no, round_no, status, commitment,
		                   betting_opens_at, betting_closes_at, draw_at)
		VALUES ('sched-interrupted-round','t1','sched-game','sched-table',2,2,'betting_open',repeat('b',64),
		        $1,$2,$3)`, at, at.Add(time.Hour), at.Add(time.Hour+time.Second)); err != nil {
		t.Fatal(err)
	}

	byName := make(map[string]Job, len(jobs))
	for _, job := range jobs {
		byName[job.Name()] = job
	}
	for _, name := range []string{"depositRetry", "settlementSweep", "betRecovery", "roundRecovery", "roundAdvance", "slotRecovery", "notifyDispatch", "notifyFanout", "integrity"} {
		if byName[name] == nil {
			t.Fatalf("missing job %s", name)
		}
	}
	if got := byName["roundAdvance"].(intervalJob).Interval(); got != 20*time.Second {
		t.Fatalf("round advance interval = %v, want 20s", got)
	}
	if err := byName["roundAdvance"].Run(ctx); err != nil {
		t.Fatalf("round advance job without due periods: %v", err)
	}
	if err := byName["roundRecovery"].Run(ctx); err != nil {
		t.Fatalf("round recovery job without traffic: %v", err)
	}
	if err := byName["roundRecovery"].Run(ctx); err != nil {
		t.Fatalf("round recovery replay: %v", err)
	}
	var interruptedStatus, interruptedDrawStatus string
	if err := gamePool.QueryRow(ctx, `SELECT status FROM table_rounds WHERE id='sched-interrupted-round'`).Scan(&interruptedStatus); err != nil {
		t.Fatal(err)
	}
	if err := gamePool.QueryRow(ctx, `SELECT status FROM draws WHERE id='sched-interrupted-round'`).Scan(&interruptedDrawStatus); err != nil {
		t.Fatal(err)
	}
	if interruptedStatus != "open" || interruptedDrawStatus != "betting_open" {
		t.Fatalf("round recovery state = %s/%s, want open/betting_open", interruptedStatus, interruptedDrawStatus)
	}
	if err := byName["betRecovery"].Run(ctx); err != nil {
		t.Fatalf("bet recovery job: %v", err)
	}
	if err := byName["betRecovery"].Run(ctx); err != nil {
		t.Fatalf("bet recovery replay: %v", err)
	}
	var claimStatus string
	var refundJournals int
	if err := gamePool.QueryRow(ctx, `SELECT status FROM bet_idempotency WHERE tenant_id='t1' AND idempotency_key='sched-orphan-key'`).Scan(&claimStatus); err != nil || claimStatus != "refunded" {
		t.Fatalf("recovered claim status = %q, %v", claimStatus, err)
	}
	if err := ledgerPool.QueryRow(ctx, `SELECT count(*) FROM ledger_idempotency WHERE journal_no='tablegame:refund:sched-orphan-bet'`).Scan(&refundJournals); err != nil || refundJournals != 1 {
		t.Fatalf("recovery refund journals = %d, %v", refundJournals, err)
	}
	available, frozen, _, _, err := ledgerStore.GetBalance(ctx, walletID)
	if err != nil || available != 9900 || frozen != 100 {
		t.Fatalf("balance after recovery = %d/%d, %v, want 9900/100", available, frozen, err)
	}
	if got := byName["slotRecovery"].(intervalJob).Interval(); got != 45*time.Second {
		t.Fatalf("slot recovery interval = %v, want 45s", got)
	}
	if err := byName["slotRecovery"].Run(ctx); err != nil {
		t.Fatalf("empty slot recovery job: %v", err)
	}
	if err := byName["depositRetry"].Run(ctx); err != nil {
		t.Fatalf("deposit retry job: %v", err)
	}
	var depositStatus int16
	var creditedMinor int64
	if err := depositPool.QueryRow(ctx, `
		SELECT status, credited_minor FROM deposit_orders WHERE id='sched-uncredited'`).Scan(&depositStatus, &creditedMinor); err != nil {
		t.Fatal(err)
	}
	if depositStatus != 4 || creditedMinor != 456 {
		t.Fatalf("retried deposit status/credited = %d/%d, want 4/456", depositStatus, creditedMinor)
	}
	if posted, err := ledgerStore.JournalExists(ctx, "deposit:sched-uncredited"); err != nil || !posted {
		t.Fatalf("retried deposit journal posted=%v err=%v", posted, err)
	}

	if err := byName["settlementSweep"].Run(ctx); err != nil {
		t.Fatalf("settlement sweep job: %v", err)
	}
	var betStatus int16
	if err := gamePool.QueryRow(ctx, `SELECT status FROM bets WHERE id=$1`, betID).Scan(&betStatus); err != nil {
		t.Fatal(err)
	}
	if betStatus != 4 {
		t.Fatalf("swept bet status = %d, want 4", betStatus)
	}
	if posted, err := ledgerStore.JournalExists(ctx, "settle:"+betID); err != nil || !posted {
		t.Fatalf("settlement journal posted=%v err=%v", posted, err)
	}

	if err := byName["notifyFanout"].Run(ctx); err != nil {
		t.Fatalf("fanout job: %v", err)
	}
	if err := byName["notifyFanout"].Run(ctx); err != nil {
		t.Fatalf("fanout replay: %v", err)
	}
	var messages int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM sched_notify.inapp_messages WHERE tenant_id='t1' AND event_id='deposit:sched-deposit:credited'").Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if messages != 1 {
		t.Fatalf("fanout messages=%d, want 1", messages)
	}
	var totalBeforeBulk int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM sched_notify.inapp_messages WHERE tenant_id='t1'`).Scan(&totalBeforeBulk); err != nil {
		t.Fatal(err)
	}
	const fanoutRows = 1000
	if _, err := depositPool.Exec(ctx, `
		INSERT INTO deposit_orders
			(id, tenant_id, user_id, channel_id, amount_minor, currency, status,
			 idempotency_key, expires_at, credited_at, created_at)
		SELECT 'sched-fanout-' || n, 't1', 'sched-fanout-user', 'sched-channel', 100, 'CNY', 4,
		       'sched-fanout-key-' || n, now() + interval '1 day', now(), now()
		FROM generate_series(1, $1::int) AS n`, fanoutRows); err != nil {
		t.Fatal(err)
	}
	if err := byName["notifyFanout"].Run(ctx); err != nil {
		t.Fatalf("fanout 1k events: %v", err)
	}
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM sched_notify.inapp_messages WHERE tenant_id='t1'`).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if messages != totalBeforeBulk+fanoutRows {
		t.Fatalf("fanout messages after 1k events=%d, want %d", messages, totalBeforeBulk+fanoutRows)
	}
	if err := byName["notifyFanout"].Run(ctx); err != nil {
		t.Fatalf("fanout 1k replay: %v", err)
	}
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM sched_notify.inapp_messages WHERE tenant_id='t1'`).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if messages != totalBeforeBulk+fanoutRows {
		t.Fatalf("fanout replay changed messages=%d, want %d", messages, totalBeforeBulk+fanoutRows)
	}
	if err := byName["notifyDispatch"].Run(ctx); err != nil {
		t.Fatalf("notify dispatch job: %v", err)
	}

	if err := byName["integrity"].Run(ctx); err != nil {
		t.Fatalf("integrity job: %v", err)
	}
	var findings int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM sched_recon.recon_integrity_findings WHERE tenant_id='t1' AND kind='deposit_missing_journal'").Scan(&findings); err != nil {
		t.Fatal(err)
	}
	if findings != fanoutRows+1 {
		t.Fatalf("integrity findings=%d, want %d", findings, fanoutRows+1)
	}
}
